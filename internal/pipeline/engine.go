package pipeline

import (
	"context"
	"fmt"
	"log"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"finance/internal/collector"
	"finance/internal/domain"
	"finance/internal/llm"
)

// RunOptions controls runtime execution flags for a market pipeline run.
type RunOptions struct {
	DataDir       string
	EnableQuotes  bool   // Fetch/load valuation snapshots (PE/PB/MarketCap/DividendYield)
	OfflineQuotes bool   // Restrict quote & price-action lookup strictly to local cache (no network HTTP)
	EnableLLM     bool   // Run Stage 5 DeepSeek LLM analysis on bucket Top-N winners
	RefreshLLM    bool   // Bypass local LLM cache and force fresh DeepSeek API calls
	TopNOverride  int    // Override Top N per bucket (0 = use config's top_n, default 5)
	BucketFilter  string // Optional bucket ID filter (empty = run all configured buckets)
	Concurrency   int
}

// Engine orchestrates the 6-stage screening & investment research pipeline:
//   Stage 1: 数据收集     (MarketCollector Go interface: 三表 + 行情估值快照 + 分红回购记录 + 股价相关信息)
//   Stage 2: 硬剔除       (Config-driven elimination of true financial poisons & incomparable targets)
//   Stage 3: 商业模式分桶 (Config-per-bucket independent funnels; allows one stock in multiple buckets)
//   Stage 4: 零权重排序   (Config-driven equal-percentile Borda ranking -> Top 5 per bucket)
//   Stage 5: LLM大模型分析 (DeepSeek synthesizes financials, dividends, valuation & price action -> position plan)
//   Stage 6: 形成投资文档 (Rendered via docgen into structured Markdown investment document)
type Engine struct {
	registry    *collector.Registry
	cfg         *PipelineConfig
	llmAnalyzer llm.Analyzer
}

// NewEngine wires a MarketCollector registry and loaded pipeline configs.
func NewEngine(registry *collector.Registry, cfg *PipelineConfig) *Engine {
	return &Engine{
		registry:    registry,
		cfg:         cfg,
		llmAnalyzer: llm.NewHeuristicAnalyzer(),
	}
}

// SetLLMAnalyzer attaches a live LLM analyzer (e.g. DeepSeekAnalyzer) for Stage 5.
func (e *Engine) SetLLMAnalyzer(a llm.Analyzer) {
	if a != nil {
		e.llmAnalyzer = a
	}
}

// Config returns the active PipelineConfig.
func (e *Engine) Config() *PipelineConfig {
	return e.cfg
}

// Registry returns the MarketCollector registry.
func (e *Engine) Registry() *collector.Registry {
	return e.registry
}

// LLMAnalyzer returns the configured Stage 5 LLM analyzer.
func (e *Engine) LLMAnalyzer() llm.Analyzer {
	return e.llmAnalyzer
}

// RunMarket executes Stages 1 through 5 for a target market and returns the complete ScreenReport.
func (e *Engine) RunMarket(ctx context.Context, market domain.Market, opts RunOptions) (*domain.ScreenReport, error) {
	mc, err := e.registry.Get(market)
	if err != nil {
		return nil, err
	}
	mCfg, ok := e.cfg.ForMarket(mc.Market())
	if !ok {
		return nil, fmt.Errorf("no configuration suite found for market %s (expected configs/%s/)", mc.Market(), strings.ToLower(string(mc.Market())))
	}
	hrCfg := mCfg.HardReject

	// =========================================================================
	// Stage 1: 数据收集 (加载多年度三表与分红回购记录)
	// =========================================================================
	companies, years, err := mc.LoadLocalCompanies(opts.DataDir)
	if err != nil {
		return nil, err
	}

	// =========================================================================
	// Stage 2: 硬剔除 — 只砍真正的毒药和不可比较标的
	// =========================================================================
	rejectionBreakdown := make(map[string]int)
	survivors := make([]Candidate, 0, len(companies)/3)

	for _, comp := range companies {
		metrics := ComputeMetrics(comp, hrCfg.PreferDeductNetIncome, hrCfg.DeductSBCFromFCF)
		failures := EvaluateHardReject(comp, metrics, hrCfg, true)
		if len(failures) > 0 {
			for _, f := range failures {
				key := fmt.Sprintf("%s (%s)", f.RuleID, f.Reason)
				rejectionBreakdown[key]++
			}
			continue
		}
		survivors = append(survivors, Candidate{
			Company:     comp,
			Metrics:     metrics,
			IsFinancial: IsFinancialStock(comp.Stock),
			IsCyclical:  IsCyclicalStock(comp.Stock),
		})
	}

	targetBuckets := make([]BucketConfig, 0, len(mCfg.Buckets))
	filterID := strings.ToLower(strings.TrimSpace(opts.BucketFilter))
	for _, b := range mCfg.Buckets {
		if filterID != "" && strings.ToLower(b.ID) != filterID {
			continue
		}
		targetBuckets = append(targetBuckets, b)
	}
	if len(targetBuckets) == 0 {
		return nil, fmt.Errorf("no bucket matched filter %q", opts.BucketFilter)
	}

	// =========================================================================
	// Stage 1b: 按需拉取候选池「行情估值快照」(PE / PB / 总市值 / 股息率)
	// =========================================================================
	quotesUsed := false
	if opts.EnableQuotes && len(survivors) > 0 {
		needQuoteIdx := make([]int, 0, 256)
		needQuoteRecords := make([]domain.CompanyRecord, 0, 256)
		for idx, cand := range survivors {
			qualifiesAny := false
			for _, b := range targetBuckets {
				if ok, _ := EvaluateBucket(cand, b, true); ok {
					qualifiesAny = true
					break
				}
			}
			if qualifiesAny {
				needQuoteIdx = append(needQuoteIdx, idx)
				needQuoteRecords = append(needQuoteRecords, cand.Company)
			}
		}

		if len(needQuoteRecords) > 0 {
			quotes, qErr := mc.FetchQuotes(ctx, needQuoteRecords, opts.DataDir, opts.OfflineQuotes, opts.Concurrency)
			if qErr == nil && len(quotes) > 0 {
				quotesUsed = true
				for _, sIdx := range needQuoteIdx {
					sym := survivors[sIdx].Company.Stock.Symbol
					if q, found := quotes[sym]; found && q.MarketCap > 0 {
						qCopy := q
						survivors[sIdx].Company.Quote = &qCopy
						if q.Price > 0 && len(survivors[sIdx].Company.Reports) > 0 {
							reps := survivors[sIdx].Company.Reports
							if latestSh := reps[len(reps)-1].SharesOutstanding; latestSh > 0 {
								impliedSh := q.MarketCap / q.Price
								if factor := math.Round(impliedSh / latestSh); factor >= 2 && math.Abs(impliedSh/latestSh-factor)/factor < 0.03 {
									scaled := make([]domain.FinancialReport, len(reps))
									copy(scaled, reps)
									for i := range scaled {
										if scaled[i].SharesOutstanding > 0 {
											scaled[i].SharesOutstanding *= factor
										}
									}
									survivors[sIdx].Company.Reports = scaled
									survivors[sIdx].Company.DividendsHistory = collector.ExtractDividendBuybackHistory(scaled)
								}
							}
						}
						survivors[sIdx].Metrics = ComputeMetrics(
							survivors[sIdx].Company,
							hrCfg.PreferDeductNetIncome,
							hrCfg.DeductSBCFromFCF,
						)
					}
				}

				filteredSurvivors := make([]Candidate, 0, len(survivors))
				for _, cand := range survivors {
					if cand.Company.Quote != nil {
						failures := EvaluateHardReject(cand.Company, cand.Metrics, hrCfg, false)
						if len(failures) > 0 {
							for _, f := range failures {
								key := fmt.Sprintf("%s (%s)", f.RuleID, f.Reason)
								rejectionBreakdown[key]++
							}
							continue
						}
					}
					filteredSurvivors = append(filteredSurvivors, cand)
				}
				survivors = filteredSurvivors
			}
		}
	}

	// Index surviving candidates by symbol for fast enrichment
	candBySymbol := make(map[string]*Candidate, len(survivors))
	for i := range survivors {
		candBySymbol[survivors[i].Company.Stock.Symbol] = &survivors[i]
	}

	// =========================================================================
	// Stage 3 & Stage 4: 商业模式分桶 + 零权重排序筛选每桶前 5 名 (允许一标的多桶)
	// =========================================================================
	ignoreQuotesInBucket := !quotesUsed
	bucketResults := make([]domain.BucketResult, 0, len(targetBuckets))
	winnerBucketsBySym := make(map[string][]string)
	standingsBySym := make(map[string][]llm.BucketStanding)
	var uniqueWinnerSyms []string
	seenWinner := make(map[string]bool)

	for _, b := range targetBuckets {
		qualified := make([]Candidate, 0, 64)
		for _, cand := range survivors {
			if ok, _ := EvaluateBucket(cand, b, ignoreQuotesInBucket); ok {
				qualified = append(qualified, cand)
			}
		}
		rankedRes := RankBucketCandidates(
			b,
			mCfg.Ranking,
			qualified,
			quotesUsed,
			opts.TopNOverride,
		)
		for _, rs := range rankedRes.TopStocks {
			sym := rs.Stock.Symbol
			label := fmt.Sprintf("%s(#%d)", b.Name, rs.Position)
			winnerBucketsBySym[sym] = append(winnerBucketsBySym[sym], label)
			standingsBySym[sym] = append(standingsBySym[sym], llm.BucketStanding{
				BucketID:        b.ID,
				BucketName:      b.Name,
				Tagline:         b.Tagline,
				Position:        rs.Position,
				QualifiedTotal:  rankedRes.QualifiedCount,
				ZeroWeightScore: rs.ZeroWeightScore,
				Factors:         rs.Factors,
			})
			if !seenWinner[sym] {
				seenWinner[sym] = true
				uniqueWinnerSyms = append(uniqueWinnerSyms, sym)
			}
		}
		bucketResults = append(bucketResults, rankedRes)
	}
	sort.Strings(uniqueWinnerSyms)

	// Record multi-bucket resonance stocks (同时写入多个桶 Top N 的标的)
	multiBucketMap := make(map[string][]string)
	for sym, bList := range winnerBucketsBySym {
		if len(bList) > 1 {
			multiBucketMap[sym] = bList
		}
	}

	// =========================================================================
	// Enrich Top-N Winners with PriceActionInfo (股价相关信息) & Company Profile
	// =========================================================================
	if len(uniqueWinnerSyms) > 0 && opts.EnableQuotes {
		priceActions, _ := mc.FetchPriceActions(ctx, uniqueWinnerSyms, opts.DataDir, opts.OfflineQuotes, opts.Concurrency)
		for _, sym := range uniqueWinnerSyms {
			cand, ok := candBySymbol[sym]
			if !ok {
				continue
			}
			if pi, found := priceActions[sym]; found && pi.CurrentPrice > 0 {
				piCopy := pi
				cand.Company.PriceInfo = &piCopy
				// If Quote was missing earlier, backfill price/market_cap from PriceInfo
				if cand.Company.Quote == nil && len(cand.Company.Reports) > 0 {
					latest := cand.Company.Reports[len(cand.Company.Reports)-1]
					if latest.SharesOutstanding > 0 {
						cand.Company.Quote = &domain.QuoteSnapshot{
							Symbol:    sym,
							Price:     pi.CurrentPrice,
							MarketCap: pi.CurrentPrice * latest.SharesOutstanding,
							Source:    "kline-derived",
						}
						cand.Metrics = ComputeMetrics(cand.Company, hrCfg.PreferDeductNetIncome, hrCfg.DeductSBCFromFCF)
					}
				}
			}
			cand.Company.Stock = mc.EnrichCompanyProfile(ctx, cand.Company.Stock, opts.DataDir, opts.OfflineQuotes)
		}
	}

	// =========================================================================
	// Stage 5: LLM 大模型分析 (DeepSeek 综合三表+分红回购+估值+股价给出建仓建议)
	// =========================================================================
	llmMap := make(map[string]domain.LLMStockAnalysis)
	if opts.EnableLLM && e.llmAnalyzer != nil && len(uniqueWinnerSyms) > 0 {
		cache := llm.LoadAnalysisCache(opts.DataDir, mc.Market())
		conc := opts.Concurrency
		if conc <= 0 || conc > 5 {
			conc = 4 // Polite concurrency for DeepSeek reasoning API
		}
		sem := make(chan struct{}, conc)
		var mu sync.Mutex
		var wg sync.WaitGroup

		log.Printf("[%s][Stage 5] Running %s (%s) analysis on %d unique Top-N stocks...",
			mc.Market(), e.llmAnalyzer.Name(), e.llmAnalyzer.Model(), len(uniqueWinnerSyms))

		for _, sym := range uniqueWinnerSyms {
			sym := sym
			cand, exists := candBySymbol[sym]
			if !exists {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					return
				}

				latestFY := 0
				if len(cand.Company.Reports) > 0 {
					latestFY = cand.Company.Reports[len(cand.Company.Reports)-1].FiscalYear
				}

				if !opts.RefreshLLM && e.llmAnalyzer.IsLiveLLM() {
					if cachedRes, hit := cache.Get(sym, latestFY, e.llmAnalyzer.Model()); hit {
						cachedRes.MatchedBuckets = winnerBucketsBySym[sym]
						mu.Lock()
						llmMap[sym] = cachedRes
						mu.Unlock()
						log.Printf("[%s][Stage 5]   ✓ %s %s (reused cached %s analysis)",
							mc.Market(), sym, cand.Company.Stock.Name, cachedRes.Model)
						return
					}
				}

				dossier := llm.StockDossier{
					Company:        cand.Company,
					Metrics:        cand.Metrics,
					MatchedBuckets: standingsBySym[sym],
				}
				res, aErr := e.llmAnalyzer.AnalyzeStock(ctx, dossier)
				if aErr != nil {
					log.Printf("[%s][Stage 5]   ! %s (%s) LLM error: %v -> using local fallback",
						mc.Market(), sym, cand.Company.Stock.Name, aErr)
					res, _ = llm.NewHeuristicAnalyzer().AnalyzeStock(ctx, dossier)
				} else {
					log.Printf("[%s][Stage 5]   ✓ %s %-12s -> %s (置信度 %d%% | 建议区间 %.2f~%.2f)",
						mc.Market(), sym, cand.Company.Stock.Name, res.Action, res.Conviction, res.IdealBuyLow, res.IdealBuyHigh)
					if e.llmAnalyzer.IsLiveLLM() {
						cache.Put(sym, latestFY, e.llmAnalyzer.Model(), res)
					}
				}

				mu.Lock()
				llmMap[sym] = res
				mu.Unlock()
			}()
		}
		wg.Wait()
		_ = cache.Save()
	}

	// Sync enriched Stock metadata, PriceInfo, Quote, Multi-Bucket tags, and LLMAnalysis back onto BucketResults
	for bIdx := range bucketResults {
		for sIdx := range bucketResults[bIdx].TopStocks {
			rs := &bucketResults[bIdx].TopStocks[sIdx]
			sym := rs.Stock.Symbol
			if cand, ok := candBySymbol[sym]; ok {
				rs.Stock = cand.Company.Stock
				rs.Quote = cand.Company.Quote
				rs.PriceInfo = cand.Company.PriceInfo
				rs.Metrics = compactMetricsSnapshot(cand.Metrics)
			}
			if allB, ok := winnerBucketsBySym[sym]; ok && len(allB) > 1 {
				rs.AlsoInBuckets = allB
			}
			if llmRes, ok := llmMap[sym]; ok {
				copyLLM := llmRes
				rs.LLMAnalysis = &copyLLM
			}
		}
	}

	survivedCount := len(survivors)
	rep := &domain.ScreenReport{
		Market:             mc.Market(),
		CollectorName:      mc.Name(),
		GeneratedAt:        time.Now().UTC(),
		YearsLoaded:        years,
		QuotesUsed:         quotesUsed,
		LLMEnabled:         opts.EnableLLM,
		TotalCollected:     len(companies),
		HardRejectedCount:  len(companies) - survivedCount,
		SurvivedCount:      survivedCount,
		RejectionBreakdown: rejectionBreakdown,
		MultiBucketStocks:  multiBucketMap,
		Buckets:            bucketResults,
	}
	if opts.EnableLLM && e.llmAnalyzer != nil {
		rep.LLMProvider = e.llmAnalyzer.Name()
		rep.LLMModel = e.llmAnalyzer.Model()
		rep.LLMAnalysesBySymbol = llmMap
	}
	return rep, nil
}

// InspectStock runs a single-company diagnostic across all stages (including optional DeepSeek analysis).
func (e *Engine) InspectStock(ctx context.Context, symbol string, opts RunOptions) (*domain.StockInspection, error) {
	mc, err := e.registry.ForSymbol(symbol)
	if err != nil {
		return nil, err
	}
	mCfg, ok := e.cfg.ForMarket(mc.Market())
	if !ok {
		return nil, fmt.Errorf("no configuration suite for market %s", mc.Market())
	}
	hrCfg := mCfg.HardReject

	var comp domain.CompanyRecord
	foundLocal := false
	if companies, _, lErr := mc.LoadLocalCompanies(opts.DataDir); lErr == nil {
		target := strings.ToUpper(strings.TrimSpace(symbol))
		for _, c := range companies {
			if strings.ToUpper(c.Stock.Symbol) == target || strings.HasPrefix(strings.ToUpper(c.Stock.Symbol), target+".") {
				comp = c
				foundLocal = true
				break
			}
		}
	}
	if !foundLocal {
		comp, err = mc.FetchCompanyRecord(ctx, symbol)
		if err != nil {
			return nil, err
		}
	} else if opts.EnableQuotes {
		if comp.Quote == nil {
			if quotes, qErr := mc.FetchQuotes(ctx, []domain.CompanyRecord{comp}, opts.DataDir, opts.OfflineQuotes, 1); qErr == nil {
				if q, ok := quotes[comp.Stock.Symbol]; ok {
					comp.Quote = &q
				}
			}
		}
		if comp.PriceInfo == nil {
			if pis, pErr := mc.FetchPriceActions(ctx, []string{comp.Stock.Symbol}, opts.DataDir, opts.OfflineQuotes, 1); pErr == nil {
				if pi, ok := pis[comp.Stock.Symbol]; ok {
					comp.PriceInfo = &pi
				}
			}
		}
		comp.Stock = mc.EnrichCompanyProfile(ctx, comp.Stock, opts.DataDir, opts.OfflineQuotes)
	}

	annual := FilterAnnualReports(comp.Reports)
	if len(annual) == 0 {
		return nil, fmt.Errorf("no valid annual statements found for %s", symbol)
	}
	latest := annual[len(annual)-1]
	metrics := ComputeMetrics(comp, hrCfg.PreferDeductNetIncome, hrCfg.DeductSBCFromFCF)
	hasQuote := comp.Quote != nil && comp.Quote.MarketCap > 0

	hrFailures := EvaluateHardReject(comp, metrics, hrCfg, !hasQuote)
	cand := Candidate{
		Company:     comp,
		Metrics:     metrics,
		IsFinancial: IsFinancialStock(comp.Stock),
		IsCyclical:  IsCyclicalStock(comp.Stock),
	}

	matched := make([]string, 0, len(mCfg.Buckets))
	var standings []llm.BucketStanding
	unmetMap := make(map[string][]domain.RuleFailure)
	for _, b := range mCfg.Buckets {
		okBucket, unmet := EvaluateBucket(cand, b, !hasQuote)
		if okBucket {
			matched = append(matched, fmt.Sprintf("%s (%s)", b.ID, b.Name))
			standings = append(standings, llm.BucketStanding{
				BucketID:   b.ID,
				BucketName: b.Name,
				Tagline:    b.Tagline,
				Position:   1,
			})
		} else {
			unmetMap[b.ID] = unmet
		}
	}

	var llmAnalysis *domain.LLMStockAnalysis
	if opts.EnableLLM && e.llmAnalyzer != nil {
		dossier := llm.StockDossier{
			Company:        comp,
			Metrics:        metrics,
			MatchedBuckets: standings,
		}
		a, lErr := e.llmAnalyzer.AnalyzeStock(ctx, dossier)
		if lErr == nil {
			llmAnalysis = &a
		} else {
			log.Printf("[WARN] LLM analysis for %s failed: %v", comp.Stock.Symbol, lErr)
		}
	}

	return &domain.StockInspection{
		Stock:             comp.Stock,
		YearsAnalyzed:     len(annual),
		LatestFiscalYear:  latest.FiscalYear,
		LatestStatements:  latest,
		DividendsHistory:  comp.DividendsHistory,
		Quote:             comp.Quote,
		PriceInfo:         comp.PriceInfo,
		Metrics:           compactMetricsSnapshot(metrics),
		PassedHardReject:  len(hrFailures) == 0,
		HardRejections:    hrFailures,
		MatchedBuckets:    matched,
		BucketEvaluations: unmetMap,
		LLMAnalysis:       llmAnalysis,
	}, nil
}
