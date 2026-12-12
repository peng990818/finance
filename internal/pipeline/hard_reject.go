package pipeline

import (
	"strings"

	"finance/internal/domain"
)

// Candidate wraps a company that survived Stage 2 along with its precomputed three-statement metrics.
type Candidate struct {
	Company     domain.CompanyRecord
	Metrics     MetricSet
	IsFinancial bool
	IsCyclical  bool
}

// EvaluateHardReject checks one company against Stage 2 (硬剔除：砍掉有明显财务硬伤的股票).
// If quoteDependentOnly is false, quote-dependent rules are skipped when Quote is nil so Stage 2
// can pre-filter thousands of companies purely on three-statement data before fetching quotes.
func EvaluateHardReject(
	comp domain.CompanyRecord,
	metrics MetricSet,
	cfg HardRejectConfig,
	skipMissingQuotes bool,
) []domain.RuleFailure {
	var failures []domain.RuleFailure

	// 1. Built-in structural sanity checks controlled by config booleans
	if cfg.ExcludeSTAndDelisting && comp.Stock.Market == domain.MarketCN {
		upperName := strings.ToUpper(comp.Stock.Name)
		if strings.Contains(upperName, "ST") || strings.Contains(comp.Stock.Name, "退") {
			failures = append(failures, domain.RuleFailure{
				RuleID: "st_or_delisting",
				Reason: "ST / *ST 或退市整理风险警示股",
			})
		}
	}

	isFin := IsFinancialStock(comp.Stock)
	if cfg.ExcludeFinancial && isFin {
		failures = append(failures, domain.RuleFailure{
			RuleID: "exclude_financial",
			Reason: "配置排除金融业公司",
		})
	}

	annual := FilterAnnualReports(comp.Reports)
	if cfg.MinYearsHistory > 0 && len(annual) < cfg.MinYearsHistory {
		failures = append(failures, domain.RuleFailure{
			RuleID:      "insufficient_history",
			Reason:      "连续有效年报期数不足",
			Metric:      "years_count",
			Operator:    "<",
			Threshold:   float64(cfg.MinYearsHistory),
			ActualValue: float64(len(annual)),
		})
		return failures
	}
	if len(annual) == 0 {
		failures = append(failures, domain.RuleFailure{
			RuleID: "empty_statements",
			Reason: "缺失有效三表财务数据",
		})
		return failures
	}

	latest := annual[len(annual)-1]
	if cfg.RequireBalanceSheet && (!latest.HasBalanceSheet && latest.TotalAssets <= 0) {
		failures = append(failures, domain.RuleFailure{
			RuleID: "missing_balance_sheet",
			Reason: "缺失最新年度资产负债表",
		})
		return failures
	}

	// 2. Evaluate all configured metric rules
	hasQuote := comp.Quote != nil && comp.Quote.MarketCap > 0
	for _, rule := range cfg.Rules {
		if !scopeApplies(rule.Scope, isFin) {
			continue
		}
		if IsQuoteMetric(rule.Metric) && !hasQuote {
			if skipMissingQuotes {
				continue
			}
			failures = append(failures, domain.RuleFailure{
				RuleID: rule.ID,
				Reason: rule.Reason + " (缺失市值行情数据)",
				Metric: rule.Metric,
			})
			continue
		}
		val, exists := metrics[rule.Metric]
		if !exists {
			continue
		}
		if compareFloat(val, rule.RejectIf, rule.Value) {
			failures = append(failures, domain.RuleFailure{
				RuleID:      rule.ID,
				Reason:      rule.Reason,
				Metric:      rule.Metric,
				Operator:    rule.RejectIf,
				Threshold:   rule.Value,
				ActualValue: val,
			})
		}
	}

	return failures
}
