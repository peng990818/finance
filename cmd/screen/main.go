package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"finance/configs"
	"finance/internal/collector"
	"finance/internal/docgen"
	"finance/internal/domain"
	"finance/internal/llm"
	"finance/internal/pipeline"
)

func main() {
	marketFlag := flag.String("market", "cn", "Market to screen: cn, us, or all")
	symbolFlag := flag.String("symbol", "", "Optional single stock ticker to inspect across all stages (e.g. 600519.SH, NVDA)")
	bucketFlag := flag.String("bucket", "", "Optional single bucket ID filter (cash_cow | high_moat | high_growth)")
	topN := flag.Int("top", 0, "Override Top N per bucket (0 = use config top_n, default 5)")
	enableQuotes := flag.Bool("quotes", true, "Enable valuation & price-action enrichment")
	offlineQuotes := flag.Bool("offline", false, "Use local quote & K-line cache without live market data requests")
	enableLLM := flag.Bool("llm", true, "Run Stage 5 DeepSeek LLM analysis & position-building advice on Top-N winners")
	refreshLLM := flag.Bool("refresh-llm", false, "Bypass local LLM cache and force fresh DeepSeek API calls")
	configDir := flag.String("config-dir", "", "Pipeline configuration directory (defaults to CONFIG_DIR or ./configs)")
	dataDir := flag.String("data-dir", "", "Data directory (defaults to DATA_DIR or ./data)")
	outDir := flag.String("out", "", "Directory to write JSON & Investment Document Markdown (defaults to data-dir)")
	asJSON := flag.Bool("json", false, "Print raw JSON output to stdout")
	flag.Parse()

	cfg := configs.Load()
	if strings.TrimSpace(*configDir) != "" {
		cfg.ConfigDir = *configDir
	}
	if strings.TrimSpace(*dataDir) != "" {
		cfg.DataDir = *dataDir
	}
	targetOut := *outDir
	if strings.TrimSpace(targetOut) == "" {
		targetOut = cfg.DataDir
	}

	pipeCfg, err := pipeline.LoadPipelineConfig(cfg.ConfigDir)
	if err != nil {
		log.Fatalf("load pipeline config failed: %v", err)
	}

	reg := collector.NewDefaultRegistry(cfg.SECUserAgent)
	engine := pipeline.NewEngine(reg, pipeCfg)
	engine.SetLLMAnalyzer(llm.NewAnalyzer(cfg))

	opts := pipeline.RunOptions{
		DataDir:       cfg.DataDir,
		EnableQuotes:  *enableQuotes,
		OfflineQuotes: *offlineQuotes,
		EnableLLM:     *enableLLM,
		RefreshLLM:    *refreshLLM,
		TopNOverride:  *topN,
		BucketFilter:  *bucketFlag,
		Concurrency:   cfg.MaxConcurrency,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	// Single-stock diagnostic mode
	if strings.TrimSpace(*symbolFlag) != "" {
		insp, iErr := engine.InspectStock(ctx, *symbolFlag, opts)
		if iErr != nil {
			log.Fatalf("inspect %s failed: %v", *symbolFlag, iErr)
		}
		if *asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(insp)
			return
		}
		printStockInspection(insp)
		return
	}

	var markets []domain.Market
	if strings.EqualFold(strings.TrimSpace(*marketFlag), "all") {
		markets = reg.Markets()
	} else {
		for _, part := range strings.Split(*marketFlag, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				markets = append(markets, domain.Market(strings.ToUpper(trimmed)))
			}
		}
	}

	var allReports []*domain.ScreenReport
	for _, m := range markets {
		start := time.Now()
		rep, rErr := engine.RunMarket(ctx, m, opts)
		if rErr != nil {
			log.Fatalf("[%s] pipeline run failed: %v", m, rErr)
		}
		allReports = append(allReports, rep)

		if !*asJSON {
			printScreenReport(rep, time.Since(start))
		}
		if targetOut != "" {
			jPath, docPath, sErr := saveOutputs(rep, targetOut)
			if sErr == nil && !*asJSON {
				fmt.Printf(" [6] 投资文档已生成 : %s\n", docPath)
				fmt.Printf("     结构化数据JSON : %s\n\n", jPath)
			}
		}
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if len(allReports) == 1 {
			_ = enc.Encode(allReports[0])
		} else {
			_ = enc.Encode(allReports)
		}
	}
}

func saveOutputs(rep *domain.ScreenReport, outDir string) (string, string, error) {
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return "", "", err
	}
	mLower := strings.ToLower(string(rep.Market))
	jsonPath := filepath.Join(outDir, fmt.Sprintf("screen_result_%s.json", mLower))
	raw, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return "", "", err
	}
	if err := os.WriteFile(jsonPath+".tmp", raw, 0644); err != nil {
		return "", "", err
	}
	if err := os.Rename(jsonPath+".tmp", jsonPath); err != nil {
		return "", "", err
	}
	docPath, err := docgen.SaveInvestmentDocument(rep, outDir)
	if err != nil {
		return jsonPath, "", err
	}
	return jsonPath, docPath, nil
}

func printScreenReport(rep *domain.ScreenReport, elapsed time.Duration) {
	yearSpan := "N/A"
	if len(rep.YearsLoaded) > 0 {
		yearSpan = fmt.Sprintf("%d-%d (%d年)", rep.YearsLoaded[0], rep.YearsLoaded[len(rep.YearsLoaded)-1], len(rep.YearsLoaded))
	}
	llmInfo := "关闭"
	if rep.LLMEnabled && rep.LLMProvider != "" {
		llmInfo = fmt.Sprintf("%s (%s)", rep.LLMProvider, rep.LLMModel)
	}

	fmt.Printf("\n========================================================================================================\n")
	fmt.Printf(" [%s] 六段式商业模式分桶 · 零权重排序 · DeepSeek 建仓分析  (总耗时 %s)\n", rep.Market, elapsed.Round(time.Millisecond))
	fmt.Printf("========================================================================================================\n")
	fmt.Printf(" [1] 数据收集 : %s | 财年: %s | 覆盖公司: %d 家\n", rep.CollectorName, yearSpan, rep.TotalCollected)
	fmt.Printf(" [2] 硬剔除   : 砍掉毒药与不可比标的 %d 家 -> 存活健康底池 %d 家 (留存率 %.1f%%)\n",
		rep.HardRejectedCount, rep.SurvivedCount, safePct(rep.SurvivedCount, rep.TotalCollected))

	type kv struct {
		k string
		v int
	}
	var reasons []kv
	for k, v := range rep.RejectionBreakdown {
		reasons = append(reasons, kv{k, v})
	}
	sort.Slice(reasons, func(i, j int) bool {
		if reasons[i].v != reasons[j].v {
			return reasons[i].v > reasons[j].v
		}
		return reasons[i].k < reasons[j].k
	})
	limitR := 5
	if len(reasons) < limitR {
		limitR = len(reasons)
	}
	for i := 0; i < limitR; i++ {
		fmt.Printf("       - %-62s : %d 家\n", reasons[i].k, reasons[i].v)
	}

	if len(rep.MultiBucketStocks) > 0 {
		fmt.Printf(" [★] 多桶共振 : ")
		var parts []string
		for sym, bs := range rep.MultiBucketStocks {
			parts = append(parts, fmt.Sprintf("%s(%s)", sym, strings.Join(bs, "+")))
		}
		sort.Strings(parts)
		fmt.Printf("%s\n", strings.Join(parts, " | "))
	}
	fmt.Printf(" [5] LLM引擎  : %s\n", llmInfo)

	for idx, b := range rep.Buckets {
		fmt.Printf("\n--------------------------------------------------------------------------------------------------------\n")
		fmt.Printf(" [3.%d] 商业模式桶: 【%s】 (%s) — 入围 %d 家 -> [4] 零权重排序 Top %d\n",
			idx+1, b.Name, b.Tagline, b.QualifiedCount, b.TopN)
		fmt.Printf("--------------------------------------------------------------------------------------------------------\n")
		if len(b.TopStocks) == 0 {
			fmt.Printf("   (当前配置下暂无达标标的)\n")
			continue
		}
		for _, s := range b.TopStocks {
			own := ""
			if s.Stock.Ownership != "" {
				own = " · " + s.Stock.Ownership
			}
			pxTag := ""
			if s.Quote != nil && s.Quote.Price > 0 {
				pxTag = fmt.Sprintf(" | 现价:%.2f PE:%.1fx", s.Quote.Price, s.Metrics["pe"])
			}
			fmt.Printf("   #%d  %-10s %-14s [%s%s]  零权重分:%5.1f (均秩%.2f/%d)%s\n",
				s.Position, s.Stock.Symbol, s.Stock.Name, s.Stock.Industry, own,
				s.ZeroWeightScore, s.AvgOrdinalRank, b.QualifiedCount, pxTag)

			var factorParts []string
			for _, f := range s.Factors {
				factorParts = append(factorParts, fmt.Sprintf("%s=%s(#%.0f)", f.Label, formatMetricVal(f.Metric, f.RawValue), f.Rank))
			}
			fmt.Printf("       因子排名: %s\n", strings.Join(factorParts, " | "))

			if ai := s.LLMAnalysis; ai != nil {
				fmt.Printf("       DeepSeek: 【%s】(置信度%d%% | 仓位上限%.1f%%) 建议建仓区: [%.2f ~ %.2f]\n",
					ai.Action, ai.Conviction, ai.SuggestedMaxWeightPct, ai.IdealBuyLow, ai.IdealBuyHigh)
				fmt.Printf("       核心结论: %s\n", ai.ExecutiveSummary)
			}
		}
	}
	fmt.Println()
}

func printStockInspection(insp *domain.StockInspection) {
	fmt.Printf("\n================================================================================\n")
	fmt.Printf(" 单股六段式穿透诊断: %s %s (%s · %s)\n",
		insp.Stock.Symbol, insp.Stock.Name, insp.Stock.Market, insp.Stock.Industry)
	fmt.Printf("================================================================================\n")
	fmt.Printf(" [1] 六维数据 : 覆盖 %d 年 (最新 FY%d) | 营收=%.2f亿 净利=%.2f亿 OCF=%.2f亿 FCF=%.2f亿\n",
		insp.YearsAnalyzed, insp.LatestFiscalYear,
		insp.LatestStatements.Revenue/1e8, insp.LatestStatements.NetIncome/1e8,
		insp.LatestStatements.OperatingCashFlow/1e8, insp.LatestStatements.FreeCashFlow/1e8)
	if insp.Quote != nil && insp.Quote.MarketCap > 0 {
		fmt.Printf("     估值快照 : 现价=%.2f 总市值=%.2f亿 PE=%.1fx PB=%.2fx 股息率=%.2f%%\n",
			insp.Quote.Price, insp.Quote.MarketCap/1e8, insp.Metrics["pe"], insp.Metrics["pb"], insp.Metrics["dividend_yield"]*100)
	}
	if insp.PriceInfo != nil && insp.PriceInfo.High52W > 0 {
		fmt.Printf("     股价结构 : 52W[%.2f, %.2f] 分位=%.1f%% 回撤=%.1f%% 支撑=%.2f 趋势=%s\n",
			insp.PriceInfo.Low52W, insp.PriceInfo.High52W, insp.PriceInfo.PositionIn52W*100,
			insp.PriceInfo.DrawdownFrom52WHigh*100, insp.PriceInfo.SupportLevel, insp.PriceInfo.TrendState)
	}
	if insp.PassedHardReject {
		fmt.Printf(" [2] 硬剔除   : 通过 (非财务毒药)\n")
	} else {
		fmt.Printf(" [2] 硬剔除   : 被拦截 (%d 项)\n", len(insp.HardRejections))
		for _, f := range insp.HardRejections {
			fmt.Printf("       x %s: %s\n", f.RuleID, f.Reason)
		}
	}
	if len(insp.MatchedBuckets) > 0 {
		fmt.Printf(" [3] 命中分桶 : %s\n", strings.Join(insp.MatchedBuckets, ", "))
	} else {
		fmt.Printf(" [3] 命中分桶 : 未命中任何商业模式桶\n")
	}
	if ai := insp.LLMAnalysis; ai != nil {
		fmt.Printf(" [5] DeepSeek : 【%s】(置信度 %d%% | 建议仓位上限 %.1f%% | 建仓区间 %.2f ~ %.2f)\n",
			ai.Action, ai.Conviction, ai.SuggestedMaxWeightPct, ai.IdealBuyLow, ai.IdealBuyHigh)
		fmt.Printf("     摘要     : %s\n", ai.ExecutiveSummary)
		for _, tr := range ai.Tranches {
			fmt.Printf("     第%d批    : 触发价 %.2f (%.0f%%) — %s\n", tr.Batch, tr.TriggerPrice, tr.AllocationPct, tr.Condition)
		}
	}
	fmt.Println()
}

func formatMetricVal(metric string, val float64) string {
	switch metric {
	case "dividend_streak_years", "dividend_growth_years", "years_count", "consecutive_rev_decline_years":
		return fmt.Sprintf("%.0f年", val)
	case "ocf_to_ni", "ocf_to_ni_3y", "fcf_to_ni_3y", "debt_to_equity", "net_debt_to_ebitda",
		"current_ratio", "interest_coverage", "pe", "pb", "peg", "asset_turnover":
		return fmt.Sprintf("%.2fx", val)
	case "revenue", "net_income", "raw_net_income", "operating_cash_flow", "free_cash_flow",
		"total_assets", "shareholders_equity", "market_cap":
		return fmt.Sprintf("%.1f亿", val/1e8)
	case "price", "cash_debt_anomaly":
		return fmt.Sprintf("%.2f", val)
	default:
		return fmt.Sprintf("%.1f%%", val*100.0)
	}
}

func safePct(part, total int) float64 {
	if total <= 0 {
		return 0
	}
	return (float64(part) / float64(total)) * 100.0
}
