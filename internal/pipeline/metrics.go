package pipeline

import (
	"math"
	"sort"
	"strings"

	"finance/internal/domain"
)

// MetricSet maps canonical metric names to computed values for one company.
type MetricSet map[string]float64

var quoteMetrics = map[string]bool{
	"market_cap":              true,
	"price":                   true,
	"pe":                      true,
	"pb":                      true,
	"fcf_yield":               true,
	"dividend_yield":          true,
	"dividend_yield_3y_avg":   true,
	"buyback_yield":           true,
	"total_shareholder_yield": true,
	"peg":                     true,
}

var supportedMetrics = map[string]bool{
	// Scale & history
	"years_count":          true,
	"revenue":              true,
	"raw_net_income":       true,
	"net_income":           true,
	"operating_cash_flow":  true,
	"free_cash_flow":       true,
	"total_assets":         true,
	"shareholders_equity":  true,
	"profitable_ratio":     true,
	"positive_ocf_ratio":   true,
	"positive_fcf_ratio":   true,

	// Balance sheet health & forensic red flags
	"debt_to_assets":                true,
	"debt_to_equity":                true,
	"net_debt_to_ebitda":            true,
	"current_ratio":                 true,
	"interest_coverage":             true,
	"ocf_to_ni":                     true,
	"ocf_to_ni_3y":                  true,
	"fcf_to_ni_3y":                  true,
	"deduct_ni_ratio":               true,
	"goodwill_to_equity":            true,
	"goodwill_to_assets":            true,
	"cash_debt_anomaly":             true,
	"ar_to_revenue":                 true,
	"ar_growth_excess":              true,
	"inventory_to_assets":           true,
	"inventory_growth_excess":       true,
	"annual_dilution_rate":          true,
	"sbc_to_revenue":                true,
	"sbc_to_ocf":                    true,
	"consecutive_rev_decline_years": true,
	"gross_margin_drop":             true,

	// Profitability, moat & capital-light efficiency
	"roe":                 true,
	"roe_3y_avg":          true,
	"roe_5y_avg":          true,
	"roe_min":             true,
	"roe_std":             true,
	"roic":                true,
	"roic_3y_avg":         true,
	"roa":                 true,
	"gross_margin":        true,
	"gross_margin_3y_avg": true,
	"gross_margin_std":    true,
	"operating_margin":    true,
	"net_margin":          true,
	"fcf_margin":          true,
	"fcf_margin_3y_avg":   true,
	"capex_to_revenue":    true,
	"capex_to_ocf":        true,
	"asset_turnover":      true,

	// Cash cow & shareholder return
	"dividend_streak_years": true,
	"dividend_growth_years": true,
	"payout_ratio":          true,
	"payout_ratio_3y_avg":   true,
	"fcf_payout_ratio":      true,
	"dividend_cagr_3y":      true,
	"dividend_cagr_5y":      true,

	// Growth & future expansion
	"revenue_yoy":            true,
	"revenue_cagr_3y":        true,
	"revenue_cagr_5y":        true,
	"gross_profit_cagr_3y":   true,
	"net_income_yoy":         true,
	"net_income_cagr_3y":     true,
	"ocf_cagr_3y":            true,
	"revenue_acceleration":   true,
	"operating_margin_delta": true,

	// Optional market quote / valuation metrics
	"market_cap":              true,
	"price":                   true,
	"pe":                      true,
	"pb":                      true,
	"fcf_yield":               true,
	"dividend_yield":          true,
	"dividend_yield_3y_avg":   true,
	"buyback_yield":           true,
	"total_shareholder_yield": true,
	"peg":                     true,
}

// IsSupportedMetric reports whether `name` is a known metric in the pipeline dictionary.
func IsSupportedMetric(name string) bool {
	return supportedMetrics[strings.TrimSpace(name)]
}

// IsQuoteMetric reports whether `name` requires a QuoteSnapshot (price / market cap).
func IsQuoteMetric(name string) bool {
	return quoteMetrics[strings.TrimSpace(name)]
}

// IsFinancialStock detects banks, insurers, securities brokers, and diversified financial institutions.
func IsFinancialStock(stock domain.Stock) bool {
	s := strings.ToLower(stock.Sector + " " + stock.Industry + " " + stock.Name)
	for _, kw := range []string{
		"bank", "insurance", "financial", "capital markets", "broker", "thrift", "savings",
		"银行", "保险", "证券", "多元金融", "信托", "金融",
	} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

// IsCyclicalStock identifies heavy commodity / shipping / cyclical extraction industries.
func IsCyclicalStock(stock domain.Stock) bool {
	s := strings.ToLower(stock.Sector + " " + stock.Industry)
	for _, kw := range []string{
		"oil", "gas", "coal", "mining", "steel", "aluminum", "copper", "gold", "silver",
		"shipping", "marine", "airline", "fertilizer", "paper", "lumber", "drilling", "refining",
		"煤炭", "石油", "炼化", "油气", "采掘", "钢铁", "普钢", "特钢", "有色", "工业金属", "贵金属", "小金属", "能源金属",
		"黄金", "航运", "航空", "水泥", "玻璃", "造纸", "养殖", "房地产开发",
	} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

// FilterAnnualReports extracts clean chronological FY reports from a company's statement history.
func FilterAnnualReports(reports []domain.FinancialReport) []domain.FinancialReport {
	out := make([]domain.FinancialReport, 0, len(reports))
	for _, r := range reports {
		if r.PeriodType == "TTM" {
			continue
		}
		if r.Revenue <= 0 || r.SharesOutstanding <= 0 {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].FiscalYear < out[j].FiscalYear
	})
	// Deduplicate same fiscal year keeping latest entry
	dedup := make([]domain.FinancialReport, 0, len(out))
	for _, r := range out {
		if len(dedup) > 0 && dedup[len(dedup)-1].FiscalYear == r.FiscalYear {
			dedup[len(dedup)-1] = r
			continue
		}
		dedup = append(dedup, r)
	}
	return dedup
}

func effectiveNetIncome(market domain.Market, r domain.FinancialReport, preferDeduct bool) float64 {
	if preferDeduct && market == domain.MarketCN && r.DeductNetIncome != 0 {
		return r.DeductNetIncome
	}
	return r.NetIncome
}

func effectiveFreeCashFlow(r domain.FinancialReport, deductSBC bool) float64 {
	fcf := r.FreeCashFlow
	if fcf == 0 && r.OperatingCashFlow != 0 {
		fcf = r.OperatingCashFlow - math.Abs(r.CapitalExpenditure)
	}
	if deductSBC && r.StockBasedComp > 0 {
		fcf -= r.StockBasedComp
	}
	return fcf
}

func effectiveEBIT(market domain.Market, r domain.FinancialReport) float64 {
	if market == domain.MarketCN && r.PretaxIncome != 0 {
		// PRC-GAAP: OperatingIncome already deducted finance expense; PretaxIncome + InterestExpense restores EBIT
		return r.PretaxIncome + math.Abs(r.InterestExpense)
	}
	if r.OperatingIncome != 0 {
		return r.OperatingIncome
	}
	if r.PretaxIncome != 0 {
		return r.PretaxIncome + math.Abs(r.InterestExpense)
	}
	return r.NetIncome + math.Abs(r.InterestExpense)
}

func effectiveGrossMargin(r domain.FinancialReport) float64 {
	if r.Revenue <= 0 {
		return 0
	}
	if r.GrossProfit > 0 {
		return clamp(r.GrossProfit/r.Revenue, -1.0, 1.0)
	}
	// Conservative lower bound when US XBRL service/payment companies omit separate COGS/GrossProfit tags
	if r.OperatingIncome > 0 {
		return clamp(r.OperatingIncome/r.Revenue, -1.0, 1.0)
	}
	return 0
}

func computeAnnualROE(market domain.Market, prev *domain.FinancialReport, curr domain.FinancialReport, preferDeduct bool, isFin bool) float64 {
	ni := effectiveNetIncome(market, curr, preferDeduct)
	eq := curr.ShareholdersEquity
	if prev != nil && prev.ShareholdersEquity > 0 && curr.ShareholdersEquity > 0 {
		eq = 0.5 * (prev.ShareholdersEquity + curr.ShareholdersEquity)
	}
	// Prevent tiny-equity high-leverage companies from inflating ROE artificially
	if !isFin && curr.TotalAssets > 0 {
		minDenom := 0.10 * curr.TotalAssets
		if eq > 0 && eq < minDenom {
			eq = minDenom
		}
	}
	if eq <= 0 {
		if ni <= 0 {
			return -0.50
		}
		// US share-cannibal companies with negative book equity due to buybacks: approximate with ROIC-like asset return
		if curr.TotalAssets > 0 {
			return clamp(ni/(0.25*curr.TotalAssets), -1.0, 1.5)
		}
		return 0
	}
	return clamp(ni/eq, -1.0, 1.5)
}

func computeAnnualROIC(market domain.Market, r domain.FinancialReport) float64 {
	ebit := effectiveEBIT(market, r)
	taxRate := 0.21
	if market == domain.MarketCN {
		taxRate = 0.25
	}
	nopat := ebit * (1.0 - taxRate)
	if ebit < 0 {
		nopat = ebit
	}

	operatingCash := 0.10 * r.Revenue
	excessCash := math.Max(0, r.CashAndEquivalents-operatingCash)
	grossCap := math.Max(0, r.ShareholdersEquity) + math.Max(0, r.TotalDebt) + math.Max(0, r.MinorityEquity)
	// Floor invested capital so ultra-cash-rich businesses don't get near-zero denominator explosions
	invCap := grossCap - math.Min(excessCash, 0.65*grossCap)
	if r.TotalAssets > 0 {
		invCap = math.Max(invCap, 0.15*r.TotalAssets)
	}
	if invCap <= 0 {
		return 0
	}
	return clamp(nopat/invCap, -1.0, 1.5)
}

// ComputeMetrics calculates the full dictionary of three-statement and optional quote metrics for a company.
func ComputeMetrics(comp domain.CompanyRecord, preferDeductNI, deductSBC bool) MetricSet {
	m := make(MetricSet, 64)
	annual := FilterAnnualReports(comp.Reports)
	n := len(annual)
	m["years_count"] = float64(n)
	if n == 0 {
		return m
	}

	market := comp.Stock.Market
	isFin := IsFinancialStock(comp.Stock)
	latest := annual[n-1]
	var prev *domain.FinancialReport
	if n >= 2 {
		prev = &annual[n-2]
	}

	effNI := effectiveNetIncome(market, latest, preferDeductNI)
	effFCF := effectiveFreeCashFlow(latest, deductSBC)
	ebit := effectiveEBIT(market, latest)
	ebitda := ebit + math.Abs(latest.Depreciation)

	m["revenue"] = latest.Revenue
	m["raw_net_income"] = latest.NetIncome
	m["net_income"] = effNI
	m["operating_cash_flow"] = latest.OperatingCashFlow
	m["free_cash_flow"] = effFCF
	m["total_assets"] = latest.TotalAssets
	m["shareholders_equity"] = latest.ShareholdersEquity

	// Multi-year profitability & cash-flow ratios
	profCnt, ocfCnt, fcfCnt := 0, 0, 0
	for _, r := range annual {
		if effectiveNetIncome(market, r, preferDeductNI) > 0 && r.NetIncome > 0 {
			profCnt++
		}
		if r.OperatingCashFlow > 0 {
			ocfCnt++
		}
		if effectiveFreeCashFlow(r, deductSBC) > 0 {
			fcfCnt++
		}
	}
	m["profitable_ratio"] = float64(profCnt) / float64(n)
	m["positive_ocf_ratio"] = float64(ocfCnt) / float64(n)
	m["positive_fcf_ratio"] = float64(fcfCnt) / float64(n)

	// Solvency & balance sheet ratios
	if latest.TotalAssets > 0 {
		m["debt_to_assets"] = latest.TotalLiabilities / latest.TotalAssets
		m["roa"] = effNI / latest.TotalAssets
		m["asset_turnover"] = latest.Revenue / latest.TotalAssets
		m["goodwill_to_assets"] = math.Max(0, latest.Goodwill) / latest.TotalAssets
		m["inventory_to_assets"] = math.Max(0, latest.Inventory) / latest.TotalAssets
	}
	if latest.ShareholdersEquity > 0 {
		m["debt_to_equity"] = math.Max(0, latest.TotalDebt) / latest.ShareholdersEquity
		m["goodwill_to_equity"] = math.Max(0, latest.Goodwill) / latest.ShareholdersEquity
	} else {
		if latest.TotalDebt > 0 {
			m["debt_to_equity"] = 99.0
		}
		if latest.Goodwill > 0 {
			m["goodwill_to_equity"] = 99.0
		}
	}

	netDebt := math.Max(0, latest.TotalDebt) - math.Max(0, latest.CashAndEquivalents)
	if netDebt <= 0 {
		m["net_debt_to_ebitda"] = 0
	} else if ebitda > 0 {
		m["net_debt_to_ebitda"] = netDebt / ebitda
	} else {
		m["net_debt_to_ebitda"] = 99.0
	}

	if latest.CurrentLiabilities > 0 {
		m["current_ratio"] = latest.CurrentAssets / latest.CurrentLiabilities
	} else {
		m["current_ratio"] = 2.0 // Unclassified balance sheet or debt-free current liabilities
	}

	intExp := math.Abs(latest.InterestExpense)
	if intExp <= 0 {
		m["interest_coverage"] = 100.0
	} else {
		m["interest_coverage"] = ebit / intExp
	}

	// Cash conversion & forensic checks
	if effNI > 0 {
		m["ocf_to_ni"] = latest.OperatingCashFlow / effNI
	} else {
		m["ocf_to_ni"] = 0
	}

	win3 := annual
	if len(win3) > 3 {
		win3 = annual[len(annual)-3:]
	}
	var sumOCF3, sumNI3, sumFCF3, sumCapEx3, sumRev3, sumDiv3 float64
	for _, r := range win3 {
		sumOCF3 += r.OperatingCashFlow
		sumNI3 += effectiveNetIncome(market, r, preferDeductNI)
		sumFCF3 += effectiveFreeCashFlow(r, deductSBC)
		sumCapEx3 += math.Abs(r.CapitalExpenditure)
		sumRev3 += r.Revenue
		sumDiv3 += math.Abs(r.DividendsPaid)
	}
	if sumNI3 > 0 {
		m["ocf_to_ni_3y"] = clamp(sumOCF3/sumNI3, -5.0, 5.0)
		m["fcf_to_ni_3y"] = clamp(sumFCF3/sumNI3, -5.0, 5.0)
		m["payout_ratio_3y_avg"] = clamp(sumDiv3/sumNI3, 0.0, 5.0)
	}
	if sumRev3 > 0 {
		m["capex_to_revenue"] = sumCapEx3 / sumRev3
		m["fcf_margin_3y_avg"] = sumFCF3 / sumRev3
	}
	if sumOCF3 > 0 {
		m["capex_to_ocf"] = sumCapEx3 / sumOCF3
	} else {
		m["capex_to_ocf"] = 9.9
	}

	// CN recurring profit ratio
	if market == domain.MarketCN && latest.NetIncome > 0 && latest.DeductNetIncome != 0 {
		m["deduct_ni_ratio"] = latest.DeductNetIncome / latest.NetIncome
	} else {
		m["deduct_ni_ratio"] = 1.0
	}

	// CN cash-debt fraud anomaly (存贷双高且利息收益率极低)
	if !isFin && !strings.Contains(comp.Stock.Industry, "建筑") && latest.TotalAssets > 0 {
		cashRatio := latest.CashAndEquivalents / latest.TotalAssets
		debtRatio := latest.TotalDebt / latest.TotalAssets
		if cashRatio > 0.20 && debtRatio > 0.20 && latest.InterestIncome > 0 && latest.CashAndEquivalents > 0 {
			if (latest.InterestIncome / latest.CashAndEquivalents) < 0.008 {
				m["cash_debt_anomaly"] = 1.0
			}
		}
	}

	// Receivables & inventory bloat checks
	if latest.Revenue > 0 {
		m["ar_to_revenue"] = math.Max(0, latest.AccountsReceivable) / latest.Revenue
		m["sbc_to_revenue"] = math.Max(0, latest.StockBasedComp) / latest.Revenue
		m["operating_margin"] = ebit / latest.Revenue
		m["net_margin"] = effNI / latest.Revenue
		m["fcf_margin"] = effFCF / latest.Revenue
	}
	if latest.OperatingCashFlow > 0 {
		m["sbc_to_ocf"] = math.Max(0, latest.StockBasedComp) / latest.OperatingCashFlow
	} else if latest.StockBasedComp > 0 {
		m["sbc_to_ocf"] = 9.9
	}

	if prev != nil && prev.Revenue > 0 && latest.Revenue > 0 {
		revGrowth := (latest.Revenue / prev.Revenue) - 1.0
		m["revenue_yoy"] = revGrowth
		if prev.AccountsReceivable > 0 && latest.AccountsReceivable > 0 {
			arGrowth := (latest.AccountsReceivable / prev.AccountsReceivable) - 1.0
			m["ar_growth_excess"] = arGrowth - revGrowth
		}
		if prev.Inventory > 0 && latest.Inventory > 0 {
			invGrowth := (latest.Inventory / prev.Inventory) - 1.0
			m["inventory_growth_excess"] = invGrowth - revGrowth
		}
		m["gross_margin_drop"] = math.Max(0, effectiveGrossMargin(*prev)-effectiveGrossMargin(latest))
	}

	// Consecutive revenue decline streak
	revDecline := 0
	for i := n - 1; i >= 1; i-- {
		if annual[i].Revenue < annual[i-1].Revenue {
			revDecline++
		} else {
			break
		}
	}
	m["consecutive_rev_decline_years"] = float64(revDecline)

	// Organic share dilution rate (normalizing out stock splits / A-share 送转股)
	m["annual_dilution_rate"] = computeOrganicDilutionRate(annual)

	// Multi-year ROE, ROIC & Gross Margin series
	win5Start := 0
	if n > 5 {
		win5Start = n - 5
	}
	var roeSeries, roicSeries, gmSeries []float64
	for i := win5Start; i < n; i++ {
		var p *domain.FinancialReport
		if i > 0 {
			p = &annual[i-1]
		}
		roeSeries = append(roeSeries, computeAnnualROE(market, p, annual[i], preferDeductNI, isFin))
		if isFin {
			roicSeries = append(roicSeries, computeAnnualROE(market, p, annual[i], preferDeductNI, isFin))
		} else {
			roicSeries = append(roicSeries, computeAnnualROIC(market, annual[i]))
		}
		gmSeries = append(gmSeries, effectiveGrossMargin(annual[i]))
	}

	m["roe"] = roeSeries[len(roeSeries)-1]
	m["roe_5y_avg"] = mean(roeSeries)
	m["roe_3y_avg"] = mean(tailSlice(roeSeries, 3))
	m["roe_min"] = minSlice(roeSeries)
	m["roe_std"] = stdDev(roeSeries)

	m["roic"] = roicSeries[len(roicSeries)-1]
	m["roic_3y_avg"] = mean(tailSlice(roicSeries, 3))

	m["gross_margin"] = gmSeries[len(gmSeries)-1]
	m["gross_margin_3y_avg"] = mean(tailSlice(gmSeries, 3))
	m["gross_margin_std"] = stdDev(gmSeries)

	// Dividend & Cash Cow metrics
	divStreak := 0
	for i := n - 1; i >= 0; i-- {
		if math.Abs(annual[i].DividendsPaid) > 0 {
			divStreak++
		} else {
			break
		}
	}
	m["dividend_streak_years"] = float64(divStreak)

	divGrowthStreak := 0
	for i := n - 1; i >= 1; i-- {
		currDiv := math.Abs(annual[i].DividendsPaid)
		prevDiv := math.Abs(annual[i-1].DividendsPaid)
		if currDiv > 0 && prevDiv > 0 && currDiv >= prevDiv*0.97 {
			divGrowthStreak++
		} else {
			break
		}
	}
	m["dividend_growth_years"] = float64(divGrowthStreak)

	latestDiv := math.Abs(latest.DividendsPaid)
	if effNI > 0 {
		m["payout_ratio"] = latestDiv / effNI
	}
	if isFin {
		m["fcf_payout_ratio"] = m["payout_ratio_3y_avg"]
	} else if sumFCF3 > 0 {
		m["fcf_payout_ratio"] = sumDiv3 / sumFCF3
	} else if sumDiv3 > 0 {
		m["fcf_payout_ratio"] = 99.0 // Paying dividends with negative 3Y cumulative FCF
	}

	if n >= 4 {
		m["dividend_cagr_3y"] = cagr(math.Abs(annual[n-4].DividendsPaid), latestDiv, 3)
	}
	if n >= 2 {
		span := n - 1
		if span > 5 {
			span = 5
		}
		m["dividend_cagr_5y"] = cagr(math.Abs(annual[n-1-span].DividendsPaid), latestDiv, span)
	}

	// Growth & Future Expansion metrics
	if prev != nil {
		prevNI := effectiveNetIncome(market, *prev, preferDeductNI)
		if prevNI > 0 && effNI > 0 {
			m["net_income_yoy"] = (effNI / prevNI) - 1.0
		}
	}
	if n >= 4 {
		rBase := annual[n-4]
		m["revenue_cagr_3y"] = cagr(rBase.Revenue, latest.Revenue, 3)
		gpBase := rBase.GrossProfit
		gpCurr := latest.GrossProfit
		if gpBase <= 0 || gpCurr <= 0 {
			gpBase = effectiveEBIT(market, rBase)
			gpCurr = ebit
		}
		m["gross_profit_cagr_3y"] = cagr(gpBase, gpCurr, 3)
		m["net_income_cagr_3y"] = cagr(effectiveNetIncome(market, rBase, preferDeductNI), effNI, 3)
		m["ocf_cagr_3y"] = cagr(rBase.OperatingCashFlow, latest.OperatingCashFlow, 3)
		m["revenue_acceleration"] = m["revenue_yoy"] - m["revenue_cagr_3y"]
		if rBase.Revenue > 0 && latest.Revenue > 0 {
			baseOpMargin := math.Max(0, effectiveEBIT(market, rBase)/rBase.Revenue)
			m["operating_margin_delta"] = (ebit / latest.Revenue) - baseOpMargin
		}
	} else if n >= 2 {
		span := n - 1
		rBase := annual[0]
		m["revenue_cagr_3y"] = cagr(rBase.Revenue, latest.Revenue, span)
		m["net_income_cagr_3y"] = cagr(effectiveNetIncome(market, rBase, preferDeductNI), effNI, span)
		m["ocf_cagr_3y"] = cagr(rBase.OperatingCashFlow, latest.OperatingCashFlow, span)
	}
	if n >= 2 {
		span := n - 1
		if span > 5 {
			span = 5
		}
		m["revenue_cagr_5y"] = cagr(annual[n-1-span].Revenue, latest.Revenue, span)
	}

	// Optional market quote / valuation metrics
	if comp.Quote != nil && comp.Quote.MarketCap > 0 {
		mktCap := comp.Quote.MarketCap
		m["market_cap"] = mktCap
		m["price"] = comp.Quote.Price
		if effNI > 0 {
			m["pe"] = mktCap / effNI
		} else if comp.Quote.PE > 0 {
			m["pe"] = comp.Quote.PE
		}
		if latest.ShareholdersEquity > 0 {
			m["pb"] = mktCap / latest.ShareholdersEquity
		} else if comp.Quote.PB > 0 {
			m["pb"] = comp.Quote.PB
		}
		m["fcf_yield"] = effFCF / mktCap
		m["dividend_yield"] = latestDiv / mktCap
		if len(win3) > 0 {
			m["dividend_yield_3y_avg"] = (sumDiv3 / float64(len(win3))) / mktCap
		}
		netBuyback := math.Max(0, math.Abs(latest.ShareRepurchases)-math.Max(0, latest.StockBasedComp))
		m["buyback_yield"] = netBuyback / mktCap
		m["total_shareholder_yield"] = m["dividend_yield"] + m["buyback_yield"]
		if m["pe"] > 0 && m["net_income_cagr_3y"] > 0.01 {
			m["peg"] = m["pe"] / (m["net_income_cagr_3y"] * 100.0)
		}
	}

	// Sanitize any NaN/Inf just in case
	for k, v := range m {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			m[k] = 0
		}
	}
	return m
}

func computeOrganicDilutionRate(annual []domain.FinancialReport) float64 {
	n := len(annual)
	if n < 2 {
		return 0
	}
	startIdx := 0
	if n > 4 {
		startIdx = n - 4 // Trailing 3-year span
	}
	cumFactor := 1.0
	years := 0
	for i := startIdx + 1; i < n; i++ {
		s0 := annual[i-1].SharesOutstanding
		s1 := annual[i].SharesOutstanding
		if s0 <= 0 || s1 <= 0 {
			continue
		}
		ratio := s1 / s0
		// Normalize out stock splits / A-share 资本公积转增股本 (share count jumps >= 18% without matching equity raise)
		if ratio >= 1.18 && annual[i-1].ShareholdersEquity > 0 && annual[i].ShareholdersEquity > 0 {
			eqRatio := annual[i].ShareholdersEquity / annual[i-1].ShareholdersEquity
			if eqRatio < ratio*0.92 {
				ratio = 1.0
			}
		}
		cumFactor *= ratio
		years++
	}
	if years == 0 || cumFactor <= 0 {
		return 0
	}
	return clamp(math.Pow(cumFactor, 1.0/float64(years))-1.0, -0.50, 1.00)
}

func cagr(startVal, endVal float64, years int) float64 {
	if startVal <= 0 || endVal <= 0 || years <= 0 {
		return 0
	}
	return clamp(math.Pow(endVal/startVal, 1.0/float64(years))-1.0, -0.80, 3.00)
}

func tailSlice(vals []float64, k int) []float64 {
	if len(vals) <= k {
		return vals
	}
	return vals[len(vals)-k:]
}

func mean(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	s := 0.0
	for _, v := range vals {
		s += v
	}
	return s / float64(len(vals))
}

func minSlice(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	m := vals[0]
	for _, v := range vals[1:] {
		if v < m {
			m = v
		}
	}
	return m
}

func stdDev(vals []float64) float64 {
	if len(vals) < 2 {
		return 0
	}
	mu := mean(vals)
	var sumSq float64
	for _, v := range vals {
		d := v - mu
		sumSq += d * d
	}
	return math.Sqrt(sumSq / float64(len(vals)))
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
