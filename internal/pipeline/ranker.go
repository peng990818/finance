package pipeline

import (
	"math"
	"sort"
	"strings"

	"finance/internal/domain"
)

// RankBucketCandidates executes Stage 4 (零权重排序：对每个桶进行零权重排序筛选桶内前 N 名的股票).
//
// Algorithm (Equal-Weight Percentile / Borda Count):
//  1. For each configured factor k (1..K), rank all N candidates in the bucket from 1 (best) to N (worst)
//     according to the factor's direction ("desc" = higher is better, "asc" = lower is better).
//     Exact ties share their average ordinal rank (mid-rank).
//  2. Convert each factor rank r_{i,k} into a normalized percentile score:
//     p_{i,k} = ((N - r_{i,k}) / (N - 1)) * 100   (100.0 when N == 1).
//  3. Compute ZeroWeightScore = (1/K) * sum_k p_{i,k} with ZERO subjective human weights.
//  4. Break ties by highest minimum factor percentile (rewarding balanced excellence without short-boards),
//     then deterministically by ticker symbol.
func RankBucketCandidates(
	bucket BucketConfig,
	globalCfg GlobalRankingConfig,
	candidates []Candidate,
	quotesAvailable bool,
	topNOverride int,
) domain.BucketResult {
	topN := bucket.EffectiveTopN(globalCfg.DefaultTopN)
	if topNOverride > 0 {
		topN = topNOverride
	}

	res := domain.BucketResult{
		ID:             bucket.ID,
		Name:           bucket.Name,
		Tagline:        bucket.Tagline,
		Description:    bucket.Description,
		QualifiedCount: len(candidates),
		TopN:           topN,
	}
	if len(candidates) == 0 {
		return res
	}

	rawFactors := bucket.RankingFactors
	activeFactors := make([]RankingFactor, 0, len(rawFactors))
	for _, f := range rawFactors {
		if IsQuoteMetric(f.Metric) && !quotesAvailable {
			continue
		}
		activeFactors = append(activeFactors, f)
	}
	// Fallback if all factors happened to be quote metrics while running without quotes
	if len(activeFactors) == 0 {
		activeFactors = rawFactors
	}

	n := len(candidates)
	kCount := len(activeFactors)

	// perCandidateFactors[i][k] holds candidate i's FactorRank on factor k
	perCandFactors := make([][]domain.FactorRank, n)
	for i := range perCandFactors {
		perCandFactors[i] = make([]domain.FactorRank, kCount)
	}

	indices := make([]int, n)
	for fIdx, factor := range activeFactors {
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

		// Assign 1-based mid-ranks for exact ties and convert to [0, 100] percentiles
		pos := 0
		for pos < n {
			end := pos + 1
			vBase := candidates[indices[pos]].Metrics[factor.Metric]
			for end < n && math.Abs(candidates[indices[end]].Metrics[factor.Metric]-vBase) <= 1e-12 {
				end++
			}
			// Positions pos..end-1 correspond to 1-based ranks (pos+1)..end; average is (pos+1 + end)/2
			avgRank := float64(pos+1+end) / 2.0
			pct := 100.0
			if n > 1 {
				pct = ((float64(n) - avgRank) / float64(n-1)) * 100.0
			}
			label := factor.Label
			if label == "" {
				label = factor.Metric
			}
			orderStr := "desc"
			if !desc {
				orderStr = "asc"
			}
			for p := pos; p < end; p++ {
				candIdx := indices[p]
				perCandFactors[candIdx][fIdx] = domain.FactorRank{
					Metric:     factor.Metric,
					Label:      label,
					Order:      orderStr,
					RawValue:   round4(candidates[candIdx].Metrics[factor.Metric]),
					Rank:       round2(avgRank),
					TotalCount: n,
					Percentile: round2(pct),
				}
			}
			pos = end
		}
	}

	type scoredEntry struct {
		candIdx      int
		zwScore      float64
		avgRank      float64
		minFactorPct float64
	}
	scored := make([]scoredEntry, n)
	for i := 0; i < n; i++ {
		var sumPct, sumRank float64
		minPct := 101.0
		for fIdx := 0; fIdx < kCount; fIdx++ {
			fr := perCandFactors[i][fIdx]
			sumPct += fr.Percentile
			sumRank += fr.Rank
			if fr.Percentile < minPct {
				minPct = fr.Percentile
			}
		}
		scored[i] = scoredEntry{
			candIdx:      i,
			zwScore:      sumPct / float64(kCount),
			avgRank:      sumRank / float64(kCount),
			minFactorPct: minPct,
		}
	}

	sort.SliceStable(scored, func(i, j int) bool {
		if math.Abs(scored[i].zwScore-scored[j].zwScore) > 1e-9 {
			return scored[i].zwScore > scored[j].zwScore
		}
		if globalCfg.TieBreaker == "min_factor_percentile" && math.Abs(scored[i].minFactorPct-scored[j].minFactorPct) > 1e-9 {
			return scored[i].minFactorPct > scored[j].minFactorPct
		}
		return candidates[scored[i].candIdx].Company.Stock.Symbol < candidates[scored[j].candIdx].Company.Stock.Symbol
	})

	limit := topN
	if limit > len(scored) {
		limit = len(scored)
	}

	winners := make([]domain.RankedStock, 0, limit)
	for rankPos := 0; rankPos < limit; rankPos++ {
		sc := scored[rankPos]
		cand := candidates[sc.candIdx]
		annual := FilterAnnualReports(cand.Company.Reports)
		recent := annual
		if len(recent) > 6 {
			recent = recent[len(recent)-6:]
		}
		winners = append(winners, domain.RankedStock{
			Position:        rankPos + 1,
			Stock:           cand.Company.Stock,
			BucketID:        bucket.ID,
			BucketName:      bucket.Name,
			ZeroWeightScore: round2(sc.zwScore),
			AvgOrdinalRank:  round2(sc.avgRank),
			Factors:         perCandFactors[sc.candIdx],
			Metrics:         compactMetricsSnapshot(cand.Metrics),
			Quote:           cand.Company.Quote,
			PriceInfo:       cand.Company.PriceInfo,
			RecentReports:   recent,
		})
	}

	res.TopStocks = winners
	return res
}

func compactMetricsSnapshot(m MetricSet) map[string]float64 {
	keys := []string{
		"years_count", "revenue", "net_income", "free_cash_flow",
		"roe", "roe_3y_avg", "roe_5y_avg", "roe_min", "roe_std",
		"roic", "roic_3y_avg",
		"gross_margin", "gross_margin_3y_avg", "gross_margin_std",
		"net_margin", "fcf_margin", "fcf_margin_3y_avg",
		"ocf_to_ni_3y", "fcf_to_ni_3y", "debt_to_assets", "debt_to_equity",
		"capex_to_ocf", "capex_to_revenue",
		"dividend_streak_years", "dividend_growth_years", "payout_ratio_3y_avg", "fcf_payout_ratio", "dividend_cagr_3y",
		"revenue_yoy", "revenue_cagr_3y", "net_income_cagr_3y", "gross_profit_cagr_3y", "ocf_cagr_3y",
		"market_cap", "price", "pe", "pb", "peg", "dividend_yield", "fcf_yield", "total_shareholder_yield",
	}
	out := make(map[string]float64, len(keys))
	for _, k := range keys {
		if v, ok := m[k]; ok && v != 0 {
			out[k] = round4(v)
		}
	}
	return out
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}
