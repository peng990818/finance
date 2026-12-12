package pipeline

import "finance/internal/domain"

// EvaluateBucket checks whether a candidate stock qualifies for a market-specific Business Model Bucket (Stage 3).
// Each bucket acts as an independent funnel: a company can enter multiple buckets simultaneously.
func EvaluateBucket(
	cand Candidate,
	bucket BucketConfig,
	ignoreQuoteConditions bool,
) (bool, []domain.RuleFailure) {
	var unmet []domain.RuleFailure

	if bucket.ExcludeFinancial && cand.IsFinancial {
		unmet = append(unmet, domain.RuleFailure{
			RuleID: "exclude_financial",
			Reason: "该商业模式桶排除金融业资产负债表公司",
		})
		return false, unmet
	}
	if bucket.ExcludeCyclical && cand.IsCyclical {
		unmet = append(unmet, domain.RuleFailure{
			RuleID: "exclude_cyclical",
			Reason: "该商业模式桶排除强周期大宗行业",
		})
		return false, unmet
	}

	hasQuote := cand.Company.Quote != nil && cand.Company.Quote.MarketCap > 0

	for _, cond := range bucket.Conditions {
		if !scopeApplies(cond.Scope, cand.IsFinancial) {
			continue
		}
		if IsQuoteMetric(cond.Metric) {
			if ignoreQuoteConditions {
				continue
			}
			if !hasQuote {
				unmet = append(unmet, domain.RuleFailure{
					RuleID: cond.ID,
					Reason: cond.Reason + " (缺失实时/缓存市值数据)",
					Metric: cond.Metric,
				})
				continue
			}
		}

		actual, exists := cand.Metrics[cond.Metric]
		if !exists || !compareFloat(actual, cond.Op, cond.Value) {
			unmet = append(unmet, domain.RuleFailure{
				RuleID:      cond.ID,
				Reason:      cond.Reason,
				Metric:      cond.Metric,
				Operator:    cond.Op,
				Threshold:   cond.Value,
				ActualValue: actual,
			})
		}
	}

	return len(unmet) == 0, unmet
}
