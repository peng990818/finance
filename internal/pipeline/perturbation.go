package pipeline

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"
	"time"

	"finance/internal/domain"
)

// PerturbScenario summarizes one global strictness shift (e.g. -20% looser, Baseline 0%, +20% stricter).
type PerturbScenario struct {
	Label            string                       `json:"label"`
	StrictnessDelta  float64                      `json:"strictness_delta"` // e.g. -0.20, 0.0, +0.20
	SurvivedHardRej  int                          `json:"survived_hard_reject"`
	BucketPoolCounts map[string]int               `json:"bucket_pool_counts"`
	BucketTopSymbols map[string][]string          `json:"bucket_top_symbols"`
	TopOverlapPct    map[string]float64           `json:"top_overlap_pct"`  // Overlap % vs Baseline Top-N (0..100)
	JaccardPct       map[string]float64           `json:"jaccard_pct"`      // Jaccard similarity vs Baseline Top-N (0..100)
}

// ParameterSensitivity measures the impact of perturbing ONE threshold by ±20% while holding all others fixed (OAT).
type ParameterSensitivity struct {
	ScopeBucket     string  `json:"scope_bucket"` // "hard_reject" or bucket ID
	RuleID          string  `json:"rule_id"`
	Metric          string  `json:"metric"`
	Operator        string  `json:"operator"`
	BaseValue       float64 `json:"base_value"`
	StrictValue     float64 `json:"strict_value"`      // +20% stricter threshold
	LooseValue      float64 `json:"loose_value"`       // -20% looser threshold
	BasePool        int     `json:"base_pool"`         // Baseline survivor/qualified count
	StrictPool      int     `json:"strict_pool"`       // Survivor/qualified count at +20% strictness
	LoosePool       int     `json:"loose_pool"`        // Survivor/qualified count at -20% strictness
	PoolSwingPct    float64 `json:"pool_swing_pct"`    // (LoosePool - StrictPool) / max(1, BasePool) * 100
	StrictTopRetain float64 `json:"strict_top_retain"` // % of baseline Top-N retained under +20% strictness
	LooseTopRetain  float64 `json:"loose_top_retain"`  // % of baseline Top-N retained under -20% strictness
	MinTopRetain    float64 `json:"min_top_retain"`    // min(StrictTopRetain, LooseTopRetain)
}

// MonteCarloStockStability tracks how consistently a stock stays in Top N across M random ±20% joint perturbations.
type MonteCarloStockStability struct {
	Symbol              string  `json:"symbol"`
	Name                string  `json:"name"`
	Industry            string  `json:"industry"`
	InBaselineTopN      bool    `json:"in_baseline_top_n"`
	BaselinePos         int     `json:"baseline_pos,omitempty"` // 1..TopN if in baseline, else 0
	ThresholdHitRatePct float64 `json:"threshold_hit_rate_pct"` // % of MC threshold-perturbed runs in Top N
	WeightHitRatePct    float64 `json:"weight_hit_rate_pct"`    // % of MC ±20% factor-weight jitter runs in Top N
	LOFORetentionPct    float64 `json:"lofo_retention_pct"`     // % of Leave-One-Factor-Out runs in Top N
	MeanPosWhenInTop    float64 `json:"mean_pos_when_in_top"`
	PoolQualifyRatePct  float64 `json:"pool_qualify_rate_pct"`  // % of MC runs where stock qualified into bucket
}

// BucketStabilitySummary aggregates all perturbation diagnostics for one Business Model Bucket.
type BucketStabilitySummary struct {
	BucketID           string                     `json:"bucket_id"`
	BucketName         string                     `json:"bucket_name"`
	BasePoolCount      int                        `json:"base_pool_count"`
	MCPoolMin          int                        `json:"mc_pool_min"`
	MCPoolMax          int                        `json:"mc_pool_max"`
	MCPoolMean         float64                    `json:"mc_pool_mean"`
	BaseTopSymbols     []string                   `json:"base_top_symbols"`
	AvgMCTopOverlapPct float64                    `json:"avg_mc_top_overlap_pct"`
	AvgWtTopOverlapPct float64                    `json:"avg_weight_jitter_overlap_pct"`
	MinLOFOOverlapPct  float64                    `json:"min_lofo_overlap_pct"`
	LOFODetails        map[string][]string        `json:"lofo_dropped_factor_top_symbols"`
	StockStabilities   []MonteCarloStockStability `json:"stock_stabilities"`
}

// MarketSensitivityReport is the complete ±20% perturbation verification output for one market.
type MarketSensitivityReport struct {
	Market           domain.Market            `json:"market"`
	GeneratedAt      time.Time                `json:"generated_at"`
	DeltaPct         float64                  `json:"delta_pct"` // 0.20 (±20%)
	MonteCarloTrials int                      `json:"monte_carlo_trials"`
	TotalCompanies   int                      `json:"total_companies"`
	GlobalScenarios  []PerturbScenario        `json:"global_scenarios"`
	OATParameters    []ParameterSensitivity   `json:"oat_parameters"` // Sorted most sensitive first
	Buckets          []BucketStabilitySummary `json:"buckets"`
}

// RunSensitivity executes the 4-part ±20% stability verification suite on a market:
//  1. Global directional shifts (-20% Looser, -10%, Baseline 0%, +10%, +20% Stricter)
//  2. One-At-A-Time (OAT) ±20% single-parameter sensitivity scan
//  3. Monte Carlo joint random ±20% threshold perturbation (M trials)
//  4. Zero-Weight Ranking ±20% factor-weight jitter & Leave-One-Factor-Out (LOFO) test
func (e *Engine) RunSensitivity(
	ctx context.Context,
	market domain.Market,
	dataDir string,
	delta float64,
	mcTrials int,
) (*MarketSensitivityReport, error) {
	if delta <= 0 {
		delta = 0.20
	}
	if mcTrials <= 0 {
		mcTrials = 200
	}

	mc, err := e.registry.Get(market)
	if err != nil {
		return nil, err
	}
	baseCfg, ok := e.cfg.ForMarket(mc.Market())
	if !ok {
		return nil, fmt.Errorf("no config suite found for market %s", mc.Market())
	}

	// Preload all companies + offline/cached quotes once so 200+ simulations run purely in memory
	companies, _, err := mc.LoadLocalCompanies(dataDir)
	if err != nil {
		return nil, err
	}
	quotes, _ := mc.FetchQuotes(ctx, companies, dataDir, true, 1)
	quotesAvailable := len(quotes) > 0

	precomputed := make([]Candidate, 0, len(companies))
	nameBySym := make(map[string]string, len(companies))
	indBySym := make(map[string]string, len(companies))

	for _, comp := range companies {
		if q, found := quotes[comp.Stock.Symbol]; found && q.MarketCap > 0 {
			qCopy := q
			comp.Quote = &qCopy
		}
		nameBySym[comp.Stock.Symbol] = comp.Stock.Name
		indBySym[comp.Stock.Symbol] = comp.Stock.Industry
		m := ComputeMetrics(comp, baseCfg.HardReject.PreferDeductNetIncome, baseCfg.HardReject.DeductSBCFromFCF)
		precomputed = append(precomputed, Candidate{
			Company:     comp,
			Metrics:     m,
			IsFinancial: IsFinancialStock(comp.Stock),
			IsCyclical:  IsCyclicalStock(comp.Stock),
		})
	}

	// Evaluate baseline
	baseSurv, basePools, baseTop := evalFastConfig(precomputed, baseCfg, quotesAvailable)

	// =========================================================================
	// 1. Global Directional Perturbation Scenarios (-20%, -10%, 0%, +10%, +20%)
	// =========================================================================
	shifts := []struct {
		label string
		d     float64
	}{
		{LabelForShift(-delta), -delta},
		{LabelForShift(-delta / 2), -delta / 2},
		{"Baseline (0%)", 0.0},
		{LabelForShift(+delta / 2), +delta / 2},
		{LabelForShift(+delta), +delta},
	}

	scenarios := make([]PerturbScenario, 0, len(shifts))
	for _, sh := range shifts {
		pCfg := perturbMarketConfigUniform(baseCfg, sh.d)
		surv, pools, tops := evalFastConfig(precomputed, pCfg, quotesAvailable)
		ovMap := make(map[string]float64)
		jacMap := make(map[string]float64)
		for _, b := range baseCfg.Buckets {
			ov, jac := overlapAndJaccard(baseTop[b.ID], tops[b.ID])
			ovMap[b.ID] = ov
			jacMap[b.ID] = jac
		}
		scenarios = append(scenarios, PerturbScenario{
			Label:            sh.label,
			StrictnessDelta:  sh.d,
			SurvivedHardRej:  surv,
			BucketPoolCounts: pools,
			BucketTopSymbols: tops,
			TopOverlapPct:    ovMap,
			JaccardPct:       jacMap,
		})
	}

	// =========================================================================
	// 2. One-At-A-Time (OAT) Single Parameter ±20% Scan
	// =========================================================================
	var oatList []ParameterSensitivity

	// 2a. HardReject MinYearsHistory
	if baseCfg.HardReject.MinYearsHistory > 0 {
		strictCfg := cloneMarketConfig(baseCfg)
		strictCfg.HardReject.MinYearsHistory = perturbIntStrictness(baseCfg.HardReject.MinYearsHistory, +delta)
		looseCfg := cloneMarketConfig(baseCfg)
		looseCfg.HardReject.MinYearsHistory = perturbIntStrictness(baseCfg.HardReject.MinYearsHistory, -delta)

		sSurv, _, sTop := evalFastConfig(precomputed, strictCfg, quotesAvailable)
		lSurv, _, lTop := evalFastConfig(precomputed, looseCfg, quotesAvailable)
		sRet := avgAcrossBucketsOverlap(baseCfg.Buckets, baseTop, sTop)
		lRet := avgAcrossBucketsOverlap(baseCfg.Buckets, baseTop, lTop)

		oatList = append(oatList, ParameterSensitivity{
			ScopeBucket:     "hard_reject",
			RuleID:          "min_years_history",
			Metric:          "years_count",
			Operator:        "<",
			BaseValue:       float64(baseCfg.HardReject.MinYearsHistory),
			StrictValue:     float64(strictCfg.HardReject.MinYearsHistory),
			LooseValue:      float64(looseCfg.HardReject.MinYearsHistory),
			BasePool:        baseSurv,
			StrictPool:      sSurv,
			LoosePool:       lSurv,
			PoolSwingPct:    round2(math.Abs(float64(lSurv-sSurv)) / math.Max(1, float64(baseSurv)) * 100),
			StrictTopRetain: sRet,
			LooseTopRetain:  lRet,
			MinTopRetain:    math.Min(sRet, lRet),
		})
	}

	// 2b. HardReject individual metric rules
	for rIdx, rule := range baseCfg.HardReject.Rules {
		if !isPerturbableThreshold(rule.Metric, rule.Value) {
			continue
		}
		strictCfg := cloneMarketConfig(baseCfg)
		strictVal := perturbHardRejectValue(rule, +delta)
		strictCfg.HardReject.Rules[rIdx].Value = strictVal

		looseCfg := cloneMarketConfig(baseCfg)
		looseVal := perturbHardRejectValue(rule, -delta)
		looseCfg.HardReject.Rules[rIdx].Value = looseVal

		sSurv, _, sTop := evalFastConfig(precomputed, strictCfg, quotesAvailable)
		lSurv, _, lTop := evalFastConfig(precomputed, looseCfg, quotesAvailable)
		sRet := avgAcrossBucketsOverlap(baseCfg.Buckets, baseTop, sTop)
		lRet := avgAcrossBucketsOverlap(baseCfg.Buckets, baseTop, lTop)

		oatList = append(oatList, ParameterSensitivity{
			ScopeBucket:     "hard_reject",
			RuleID:          rule.ID,
			Metric:          rule.Metric,
			Operator:        "reject " + rule.RejectIf,
			BaseValue:       rule.Value,
			StrictValue:     strictVal,
			LooseValue:      looseVal,
			BasePool:        baseSurv,
			StrictPool:      sSurv,
			LoosePool:       lSurv,
			PoolSwingPct:    round2(math.Abs(float64(lSurv-sSurv)) / math.Max(1, float64(baseSurv)) * 100),
			StrictTopRetain: sRet,
			LooseTopRetain:  lRet,
			MinTopRetain:    math.Min(sRet, lRet),
		})
	}

	// 2c. Bucket individual conditions
	for bIdx, b := range baseCfg.Buckets {
		for cIdx, cond := range b.Conditions {
			if !isPerturbableThreshold(cond.Metric, cond.Value) {
				continue
			}
			if IsQuoteMetric(cond.Metric) && !quotesAvailable {
				continue
			}
			strictCfg := cloneMarketConfig(baseCfg)
			strictVal := perturbBucketConditionValue(cond, +delta)
			strictCfg.Buckets[bIdx].Conditions[cIdx].Value = strictVal

			looseCfg := cloneMarketConfig(baseCfg)
			looseVal := perturbBucketConditionValue(cond, -delta)
			looseCfg.Buckets[bIdx].Conditions[cIdx].Value = looseVal

			_, sPools, sTop := evalFastConfig(precomputed, strictCfg, quotesAvailable)
			_, lPools, lTop := evalFastConfig(precomputed, looseCfg, quotesAvailable)
			sRet, _ := overlapAndJaccard(baseTop[b.ID], sTop[b.ID])
			lRet, _ := overlapAndJaccard(baseTop[b.ID], lTop[b.ID])
			bPool := basePools[b.ID]

			oatList = append(oatList, ParameterSensitivity{
				ScopeBucket:     b.ID,
				RuleID:          cond.ID,
				Metric:          cond.Metric,
				Operator:        cond.Op,
				BaseValue:       cond.Value,
				StrictValue:     strictVal,
				LooseValue:      looseVal,
				BasePool:        bPool,
				StrictPool:      sPools[b.ID],
				LoosePool:       lPools[b.ID],
				PoolSwingPct:    round2(math.Abs(float64(lPools[b.ID]-sPools[b.ID])) / math.Max(1, float64(bPool)) * 100),
				StrictTopRetain: sRet,
				LooseTopRetain:  lRet,
				MinTopRetain:    math.Min(sRet, lRet),
			})
		}
	}

	// Sort OAT parameters: lowest MinTopRetain first (most disruptive to Top 5), then largest PoolSwingPct
	sort.SliceStable(oatList, func(i, j int) bool {
		if math.Abs(oatList[i].MinTopRetain-oatList[j].MinTopRetain) > 1e-6 {
			return oatList[i].MinTopRetain < oatList[j].MinTopRetain
		}
		return oatList[i].PoolSwingPct > oatList[j].PoolSwingPct
	})

	// =========================================================================
	// 3. Monte Carlo Random Joint ±20% Perturbation + Factor Weight Jitter + LOFO
	// =========================================================================
	rng := rand.New(rand.NewSource(20261207))

	type mcAccum struct {
		poolMin     int
		poolMax     int
		poolSum     int
		overlapSum  float64
		qualifyHits map[string]int
		topHits     map[string]int
		posSum      map[string]int
	}
	accByBucket := make(map[string]*mcAccum, len(baseCfg.Buckets))
	for _, b := range baseCfg.Buckets {
		accByBucket[b.ID] = &mcAccum{
			poolMin:     999999,
			qualifyHits: make(map[string]int),
			topHits:     make(map[string]int),
			posSum:      make(map[string]int),
		}
	}

	for trial := 0; trial < mcTrials; trial++ {
		randCfg := perturbMarketConfigRandom(baseCfg, delta, rng)
		survCands := filterSurvivorsFast(precomputed, randCfg.HardReject, quotesAvailable)
		for _, b := range randCfg.Buckets {
			acc := accByBucket[b.ID]
			qual := filterBucketFast(survCands, b, quotesAvailable)
			qLen := len(qual)
			if qLen < acc.poolMin {
				acc.poolMin = qLen
			}
			if qLen > acc.poolMax {
				acc.poolMax = qLen
			}
			acc.poolSum += qLen
			for _, c := range qual {
				acc.qualifyHits[c.Company.Stock.Symbol]++
			}

			ranked := RankBucketCandidates(b, randCfg.Ranking, qual, quotesAvailable, 0)
			topSyms := make([]string, 0, len(ranked.TopStocks))
			for _, rs := range ranked.TopStocks {
				sym := rs.Stock.Symbol
				topSyms = append(topSyms, sym)
				acc.topHits[sym]++
				acc.posSum[sym] += rs.Position
			}
			ov, _ := overlapAndJaccard(baseTop[b.ID], topSyms)
			acc.overlapSum += ov
		}
	}

	// Pre-filter baseline survivors once for Stage 4 weight-jitter & LOFO tests
	baseSurvCands := filterSurvivorsFast(precomputed, baseCfg.HardReject, quotesAvailable)

	bucketSummaries := make([]BucketStabilitySummary, 0, len(baseCfg.Buckets))
	for _, b := range baseCfg.Buckets {
		acc := accByBucket[b.ID]
		baseQual := filterBucketFast(baseSurvCands, b, quotesAvailable)

		// 3b. Weight jitter (±20% random factor weights around 1.0 on fixed baseline bucket pool)
		wtHits := make(map[string]int)
		var wtOverlapSum float64
		for t := 0; t < mcTrials; t++ {
			topSyms := rankWithRandomWeights(b, baseQual, quotesAvailable, delta, rng)
			for _, sym := range topSyms {
				wtHits[sym]++
			}
			ov, _ := overlapAndJaccard(baseTop[b.ID], topSyms)
			wtOverlapSum += ov
		}

		// 3c. Leave-One-Factor-Out (LOFO: drop 1 factor at a time)
		lofoHits := make(map[string]int)
		lofoMap := make(map[string][]string)
		minLOFOOv := 100.0
		lofoCount := 0
		if len(b.RankingFactors) > 1 {
			for fIdx, dropped := range b.RankingFactors {
				if IsQuoteMetric(dropped.Metric) && !quotesAvailable {
					continue
				}
				subB := b
				subFactors := make([]RankingFactor, 0, len(b.RankingFactors)-1)
				for k, f := range b.RankingFactors {
					if k != fIdx {
						subFactors = append(subFactors, f)
					}
				}
				subB.RankingFactors = subFactors
				rSub := RankBucketCandidates(subB, baseCfg.Ranking, baseQual, quotesAvailable, 0)
				var syms []string
				for _, rs := range rSub.TopStocks {
					syms = append(syms, rs.Stock.Symbol)
					lofoHits[rs.Stock.Symbol]++
				}
				key := fmt.Sprintf("drop_%s", dropped.Metric)
				lofoMap[key] = syms
				ov, _ := overlapAndJaccard(baseTop[b.ID], syms)
				if ov < minLOFOOv {
					minLOFOOv = ov
				}
				lofoCount++
			}
		}

		// Assemble per-stock stability leaderboard (all baseline Top-N + any contender with >=15% MC hit rate)
		basePosMap := make(map[string]int)
		candidateSet := make(map[string]bool)
		for idx, sym := range baseTop[b.ID] {
			basePosMap[sym] = idx + 1
			candidateSet[sym] = true
		}
		for sym, hits := range acc.topHits {
			if float64(hits)/float64(mcTrials) >= 0.15 {
				candidateSet[sym] = true
			}
		}

		var stabilities []MonteCarloStockStability
		for sym := range candidateSet {
			tHits := acc.topHits[sym]
			meanPos := 0.0
			if tHits > 0 {
				meanPos = round2(float64(acc.posSum[sym]) / float64(tHits))
			}
			lofoPct := 100.0
			if lofoCount > 0 {
				lofoPct = round2(float64(lofoHits[sym]) / float64(lofoCount) * 100)
			}
			stabilities = append(stabilities, MonteCarloStockStability{
				Symbol:              sym,
				Name:                nameBySym[sym],
				Industry:            indBySym[sym],
				InBaselineTopN:      basePosMap[sym] > 0,
				BaselinePos:         basePosMap[sym],
				ThresholdHitRatePct: round2(float64(tHits) / float64(mcTrials) * 100),
				WeightHitRatePct:    round2(float64(wtHits[sym]) / float64(mcTrials) * 100),
				LOFORetentionPct:    lofoPct,
				MeanPosWhenInTop:    meanPos,
				PoolQualifyRatePct:  round2(float64(acc.qualifyHits[sym]) / float64(mcTrials) * 100),
			})
		}
		sort.SliceStable(stabilities, func(i, j int) bool {
			if stabilities[i].InBaselineTopN != stabilities[j].InBaselineTopN {
				return stabilities[i].InBaselineTopN
			}
			if stabilities[i].InBaselineTopN && stabilities[j].InBaselineTopN {
				return stabilities[i].BaselinePos < stabilities[j].BaselinePos
			}
			return stabilities[i].ThresholdHitRatePct > stabilities[j].ThresholdHitRatePct
		})

		if acc.poolMin == 999999 {
			acc.poolMin = 0
		}
		bucketSummaries = append(bucketSummaries, BucketStabilitySummary{
			BucketID:           b.ID,
			BucketName:         b.Name,
			BasePoolCount:      basePools[b.ID],
			MCPoolMin:          acc.poolMin,
			MCPoolMax:          acc.poolMax,
			MCPoolMean:         round2(float64(acc.poolSum) / float64(mcTrials)),
			BaseTopSymbols:     baseTop[b.ID],
			AvgMCTopOverlapPct: round2(acc.overlapSum / float64(mcTrials)),
			AvgWtTopOverlapPct: round2(wtOverlapSum / float64(mcTrials)),
			MinLOFOOverlapPct:  minLOFOOv,
			LOFODetails:        lofoMap,
			StockStabilities:   stabilities,
		})
	}

	return &MarketSensitivityReport{
		Market:           mc.Market(),
		GeneratedAt:      time.Now().UTC(),
		DeltaPct:         delta,
		MonteCarloTrials: mcTrials,
		TotalCompanies:   len(precomputed),
		GlobalScenarios:  scenarios,
		OATParameters:    oatList,
		Buckets:          bucketSummaries,
	}, nil
}

func LabelForShift(d float64) string {
	if d < 0 {
		return fmt.Sprintf("宽松 %.0f%% (Looser)", d*100)
	}
	return fmt.Sprintf("严苛 +%.0f%% (Stricter)", d*100)
}

func isPerturbableThreshold(metric string, val float64) bool {
	if val == 0 {
		return false // Structural zero boundary (profit > 0, growth >= 0)
	}
	if metric == "cash_debt_anomaly" {
		return false // Binary anomaly indicator (0 or 1)
	}
	return true
}

func isBoundedProbabilityMetric(metric string) bool {
	switch metric {
	case "profitable_ratio", "positive_ocf_ratio", "positive_fcf_ratio", "debt_to_assets":
		return true
	default:
		return false
	}
}

func isIntegerCountMetric(metric string) bool {
	switch metric {
	case "dividend_streak_years", "dividend_growth_years", "years_count", "consecutive_rev_decline_years":
		return true
	default:
		return false
	}
}

func perturbIntStrictness(base int, strictnessDelta float64) int {
	v := int(math.Round(float64(base) * (1.0 + strictnessDelta)))
	if v < 1 {
		v = 1
	}
	return v
}

// perturbHardRejectValue shifts a HardRejectRule threshold according to `strictnessDelta`:
//   strictnessDelta > 0 => MORE companies rejected (stricter filter)
//   strictnessDelta < 0 => FEWER companies rejected (looser filter)
func perturbHardRejectValue(r HardRejectRule, strictnessDelta float64) float64 {
	var v float64
	switch strings.TrimSpace(r.RejectIf) {
	case "<", "<=":
		// Rejects if actual < V => raising V rejects MORE (stricter)
		v = r.Value * (1.0 + strictnessDelta)
	case ">", ">=":
		// Rejects if actual > V => lowering V rejects MORE (stricter)
		v = r.Value * (1.0 - strictnessDelta)
	default:
		return r.Value
	}
	if isBoundedProbabilityMetric(r.Metric) && v > 1.0 {
		v = 1.0
	}
	if isIntegerCountMetric(r.Metric) {
		v = math.Max(1, math.Round(v))
	}
	return round4(v)
}

// perturbBucketConditionValue shifts a BucketCondition threshold according to `strictnessDelta`:
//   strictnessDelta > 0 => HARDER to qualify into bucket (stricter)
//   strictnessDelta < 0 => EASIER to qualify into bucket (looser)
func perturbBucketConditionValue(c BucketCondition, strictnessDelta float64) float64 {
	var v float64
	switch strings.TrimSpace(c.Op) {
	case ">", ">=":
		if c.Value >= 0 {
			v = c.Value * (1.0 + strictnessDelta)
		} else {
			v = c.Value * (1.0 - strictnessDelta)
		}
	case "<", "<=":
		if c.Value >= 0 {
			v = c.Value * (1.0 - strictnessDelta)
		} else {
			v = c.Value * (1.0 + strictnessDelta)
		}
	default:
		return c.Value
	}
	if isBoundedProbabilityMetric(c.Metric) && v > 1.0 {
		v = 1.0
	}
	if isIntegerCountMetric(c.Metric) {
		v = math.Max(1, math.Round(v))
	}
	return round4(v)
}

func cloneMarketConfig(src MarketPipelineConfig) MarketPipelineConfig {
	dst := src
	dst.HardReject.Rules = make([]HardRejectRule, len(src.HardReject.Rules))
	copy(dst.HardReject.Rules, src.HardReject.Rules)

	dst.Buckets = make([]BucketConfig, len(src.Buckets))
	for i, b := range src.Buckets {
		bCopy := b
		bCopy.Conditions = make([]BucketCondition, len(b.Conditions))
		copy(bCopy.Conditions, b.Conditions)
		bCopy.RankingFactors = make([]RankingFactor, len(b.RankingFactors))
		copy(bCopy.RankingFactors, b.RankingFactors)
		dst.Buckets[i] = bCopy
	}
	return dst
}

func perturbMarketConfigUniform(base MarketPipelineConfig, strictnessDelta float64) MarketPipelineConfig {
	cfg := cloneMarketConfig(base)
	if cfg.HardReject.MinYearsHistory > 0 && strictnessDelta != 0 {
		cfg.HardReject.MinYearsHistory = perturbIntStrictness(cfg.HardReject.MinYearsHistory, strictnessDelta)
	}
	for i, r := range cfg.HardReject.Rules {
		if isPerturbableThreshold(r.Metric, r.Value) {
			cfg.HardReject.Rules[i].Value = perturbHardRejectValue(r, strictnessDelta)
		}
	}
	for bIdx, b := range cfg.Buckets {
		for cIdx, c := range b.Conditions {
			if isPerturbableThreshold(c.Metric, c.Value) {
				cfg.Buckets[bIdx].Conditions[cIdx].Value = perturbBucketConditionValue(c, strictnessDelta)
			}
		}
	}
	return cfg
}

func perturbMarketConfigRandom(base MarketPipelineConfig, maxDelta float64, rng *rand.Rand) MarketPipelineConfig {
	cfg := cloneMarketConfig(base)
	draw := func() float64 {
		return (rng.Float64()*2.0 - 1.0) * maxDelta // Uniform[-maxDelta, +maxDelta]
	}
	if cfg.HardReject.MinYearsHistory > 0 {
		cfg.HardReject.MinYearsHistory = perturbIntStrictness(cfg.HardReject.MinYearsHistory, draw())
	}
	for i, r := range cfg.HardReject.Rules {
		if isPerturbableThreshold(r.Metric, r.Value) {
			cfg.HardReject.Rules[i].Value = perturbHardRejectValue(r, draw())
		}
	}
	for bIdx, b := range cfg.Buckets {
		for cIdx, c := range b.Conditions {
			if isPerturbableThreshold(c.Metric, c.Value) {
				cfg.Buckets[bIdx].Conditions[cIdx].Value = perturbBucketConditionValue(c, draw())
			}
		}
	}
	return cfg
}

func filterSurvivorsFast(all []Candidate, hr HardRejectConfig, quotesAvailable bool) []Candidate {
	out := make([]Candidate, 0, len(all)/2)
	for _, c := range all {
		if len(EvaluateHardReject(c.Company, c.Metrics, hr, !quotesAvailable)) == 0 {
			out = append(out, c)
		}
	}
	return out
}

func filterBucketFast(survivors []Candidate, b BucketConfig, quotesAvailable bool) []Candidate {
	out := make([]Candidate, 0, 64)
	for _, c := range survivors {
		if ok, _ := EvaluateBucket(c, b, !quotesAvailable); ok {
			out = append(out, c)
		}
	}
	return out
}

func evalFastConfig(
	all []Candidate,
	cfg MarketPipelineConfig,
	quotesAvailable bool,
) (int, map[string]int, map[string][]string) {
	surv := filterSurvivorsFast(all, cfg.HardReject, quotesAvailable)
	pools := make(map[string]int, len(cfg.Buckets))
	tops := make(map[string][]string, len(cfg.Buckets))
	for _, b := range cfg.Buckets {
		qual := filterBucketFast(surv, b, quotesAvailable)
		pools[b.ID] = len(qual)
		ranked := RankBucketCandidates(b, cfg.Ranking, qual, quotesAvailable, 0)
		syms := make([]string, 0, len(ranked.TopStocks))
		for _, rs := range ranked.TopStocks {
			syms = append(syms, rs.Stock.Symbol)
		}
		tops[b.ID] = syms
	}
	return len(surv), pools, tops
}

// rankWithRandomWeights tests sensitivity of Zero-Weight Ranking when factor weights jitter in [1-delta, 1+delta].
func rankWithRandomWeights(
	bucket BucketConfig,
	candidates []Candidate,
	quotesAvailable bool,
	delta float64,
	rng *rand.Rand,
) []string {
	n := len(candidates)
	if n == 0 {
		return nil
	}
	var active []RankingFactor
	for _, f := range bucket.RankingFactors {
		if IsQuoteMetric(f.Metric) && !quotesAvailable {
			continue
		}
		active = append(active, f)
	}
	if len(active) == 0 {
		active = bucket.RankingFactors
	}
	kCount := len(active)
	weights := make([]float64, kCount)
	var wSum float64
	for k := 0; k < kCount; k++ {
		w := 1.0 + (rng.Float64()*2.0-1.0)*delta
		weights[k] = w
		wSum += w
	}

	pctScores := make([]float64, n)
	indices := make([]int, n)

	for fIdx, factor := range active {
		for i := 0; i < n; i++ {
			indices[i] = i
		}
		desc := strings.ToLower(strings.TrimSpace(factor.Order)) != "asc"
		sort.SliceStable(indices, func(a, b int) bool {
			va := candidates[indices[a]].Metrics[factor.Metric]
			vb := candidates[indices[b]].Metrics[factor.Metric]
			if math.Abs(va-vb) <= 1e-12 {
				return candidates[indices[a]].Company.Stock.Symbol < candidates[indices[b]].Company.Stock.Symbol
			}
			if desc {
				return va > vb
			}
			return va < vb
		})

		pos := 0
		wNorm := weights[fIdx] / wSum
		for pos < n {
			end := pos + 1
			vBase := candidates[indices[pos]].Metrics[factor.Metric]
			for end < n && math.Abs(candidates[indices[end]].Metrics[factor.Metric]-vBase) <= 1e-12 {
				end++
			}
			avgRank := float64(pos+1+end) / 2.0
			pct := 100.0
			if n > 1 {
				pct = ((float64(n) - avgRank) / float64(n-1)) * 100.0
			}
			for p := pos; p < end; p++ {
				pctScores[indices[p]] += pct * wNorm
			}
			pos = end
		}
	}

	order := make([]int, n)
	for i := 0; i < n; i++ {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		if math.Abs(pctScores[order[a]]-pctScores[order[b]]) > 1e-9 {
			return pctScores[order[a]] > pctScores[order[b]]
		}
		return candidates[order[a]].Company.Stock.Symbol < candidates[order[b]].Company.Stock.Symbol
	})

	topN := bucket.EffectiveTopN(5)
	if topN > n {
		topN = n
	}
	out := make([]string, 0, topN)
	for i := 0; i < topN; i++ {
		out = append(out, candidates[order[i]].Company.Stock.Symbol)
	}
	return out
}

func overlapAndJaccard(baseSyms, testSyms []string) (float64, float64) {
	if len(baseSyms) == 0 && len(testSyms) == 0 {
		return 100.0, 100.0
	}
	if len(baseSyms) == 0 {
		return 0.0, 0.0
	}
	setB := make(map[string]bool, len(baseSyms))
	for _, s := range baseSyms {
		setB[s] = true
	}
	inter := 0
	union := len(setB)
	seenT := make(map[string]bool, len(testSyms))
	for _, s := range testSyms {
		if seenT[s] {
			continue
		}
		seenT[s] = true
		if setB[s] {
			inter++
		} else {
			union++
		}
	}
	overlap := (float64(inter) / float64(len(baseSyms))) * 100.0
	jaccard := 0.0
	if union > 0 {
		jaccard = (float64(inter) / float64(union)) * 100.0
	}
	return round2(overlap), round2(jaccard)
}

func avgAcrossBucketsOverlap(buckets []BucketConfig, baseTop, testTop map[string][]string) float64 {
	if len(buckets) == 0 {
		return 100.0
	}
	var sum float64
	for _, b := range buckets {
		ov, _ := overlapAndJaccard(baseTop[b.ID], testTop[b.ID])
		sum += ov
	}
	return round2(sum / float64(len(buckets)))
}
