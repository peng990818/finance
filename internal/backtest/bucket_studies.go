package backtest

import (
	"math"
	"sort"

	"finance/internal/domain"
)

// BucketBacktest is the equal-weight bucket performance vs benchmark.
type BucketBacktest struct {
	BucketID    string       `json:"bucket_id"`
	BucketName  string       `json:"bucket_name"`
	Symbols     []string     `json:"symbols"`
	Missing     []string     `json:"missing_symbols,omitempty"`
	Stats       PerfStats    `json:"stats"`
	Regimes     []RegimePerf `json:"regimes"`
	BearWinRate float64      `json:"bear_win_rate_pct"`
}

// ---------------------------------------------------------------- Cash cow

// CashCowStock holds drawdown defense and dividend continuity evidence for one stock.
type CashCowStock struct {
	Symbol        string  `json:"symbol"`
	Name          string  `json:"name"`
	CAGR          float64 `json:"cagr"`
	MaxDD         float64 `json:"max_drawdown"`
	BenchMaxDD    float64 `json:"bench_max_drawdown"`
	DownCapture   float64 `json:"down_capture_pct"`
	WorstBearRet  float64 `json:"worst_bear_return"`
	WorstBearBnch float64 `json:"worst_bear_bench_return"`
	BearWinRate   float64 `json:"bear_win_rate_pct"`

	FiscalYears       int     `json:"fiscal_years"`
	DividendYears     int     `json:"dividend_paid_years"`
	PositiveFCFYears  int     `json:"positive_fcf_years"`
	BearYearsTotal    int     `json:"bear_years_total"`
	BearYearsMaintain int     `json:"bear_years_maintained"`
	BearAvgDivGrowth  float64 `json:"bear_years_avg_div_growth_pct"`
	FCFCoverage       float64 `json:"ten_year_fcf_coverage_x"`
	DividendCAGR      float64 `json:"dividend_cagr"`
	CumCashRecovered  float64 `json:"cumulative_cash_recovered_pct"`
	YieldOnCost       float64 `json:"latest_yield_on_cost_pct"`
}

// CashCowStudy aggregates the cash-cow bucket evidence.
type CashCowStudy struct {
	Stocks            []CashCowStock `json:"stocks"`
	AvgDownCapture    float64        `json:"avg_down_capture_pct"`
	AvgBearMaintain   float64        `json:"avg_bear_year_dividend_maintain_pct"`
	AvgFCFCoverage    float64        `json:"avg_fcf_coverage_x"`
	AllSelfFunded     bool           `json:"all_self_funded"`
	BearFiscalYearSet []int          `json:"bear_fiscal_years"`
}

func bearFiscalYears(m domain.Market) []int {
	if m == domain.MarketCN {
		return []int{2018, 2021, 2022, 2023}
	}
	return []int{2018, 2020, 2022}
}

// RunCashCowStudy evaluates drawdown defense and dividend/FCF continuity.
func RunCashCowStudy(m domain.Market, recs []domain.CompanyRecord, dates []string, bars map[string][]domain.PriceBar, bench Series) CashCowStudy {
	regs := RegimesFor(m)
	rf := RiskFreeRate(m)
	study := CashCowStudy{BearFiscalYearSet: bearFiscalYears(m), AllSelfFunded: true}
	bearSet := map[int]bool{}
	for _, y := range study.BearFiscalYearSet {
		bearSet[y] = true
	}
	var dc, bm, fc []float64
	for _, rec := range recs {
		sym := rec.Stock.Symbol
		b, ok := bars[sym]
		if !ok {
			continue
		}
		aligned := AlignPrices(dates, b)
		s := NormalizedSeries(dates, aligned)
		st := ComputeStats(s, rf)
		_, down := CaptureRatios(s, bench)
		table, winRate := RegimeTable(s, bench, regs)
		cs := CashCowStock{
			Symbol: sym, Name: rec.Stock.Name, CAGR: st.CAGR, MaxDD: st.MaxDrawdown,
			BenchMaxDD: maxDrawdown(bench.NAV), DownCapture: down, BearWinRate: winRate,
		}
		worst := 0.0
		first := true
		for _, rp := range table {
			if rp.Kind == "BEAR" && (first || rp.PortRet < worst) {
				worst, cs.WorstBearBnch = rp.PortRet, rp.BenchRet
				first = false
			}
		}
		cs.WorstBearRet = worst

		// dividend & FCF continuity from FY reports
		fys := map[int]domain.FinancialReport{}
		for _, r := range rec.Reports {
			if r.PeriodType == "TTM" {
				continue
			}
			fys[r.FiscalYear] = r
		}
		var years []int
		for y := range fys {
			years = append(years, y)
		}
		sort.Ints(years)
		cs.FiscalYears = len(years)
		var sumFCF, sumDiv float64
		var bearGrowth []float64
		for i, y := range years {
			r := fys[y]
			div := math.Abs(r.DividendsPaid)
			if div > 0 {
				cs.DividendYears++
			}
			if r.FreeCashFlow > 0 {
				cs.PositiveFCFYears++
			}
			sumFCF += r.FreeCashFlow
			sumDiv += div
			if bearSet[y] && i > 0 && years[i-1] == y-1 {
				prevDiv := math.Abs(fys[years[i-1]].DividendsPaid)
				cs.BearYearsTotal++
				if prevDiv > 0 {
					bearGrowth = append(bearGrowth, (div/prevDiv-1)*100)
					if div >= 0.95*prevDiv {
						cs.BearYearsMaintain++
					}
				}
			}
		}
		cs.BearAvgDivGrowth = mean(bearGrowth)
		if sumDiv > 0 {
			cs.FCFCoverage = sumFCF / sumDiv
		}
		if cs.FCFCoverage < 1 {
			study.AllSelfFunded = false
		}
		if len(years) >= 2 {
			d0 := math.Abs(fys[years[0]].DividendsPaid)
			d1 := math.Abs(fys[years[len(years)-1]].DividendsPaid)
			if d0 > 0 && d1 > 0 {
				cs.DividendCAGR = math.Pow(d1/d0, 1/float64(years[len(years)-1]-years[0])) - 1
			}
		}
		// Yield-on-cost estimate: use ex-dividend Close on Yahoo split-adjusted bars so dividend reinvestment doesn't deflate entryCap,
		// and fall back to AdjClose ratio on Eastmoney fqt=2 cached bars.
		if rec.Quote != nil && rec.Quote.MarketCap > 0 && len(aligned) > 0 && len(b) > 0 && len(years) > 0 {
			var a0, a1 float64
			for _, v := range aligned {
				if v > 0 {
					a0 = v
					break
				}
			}
			a1 = aligned[len(aligned)-1]
			b0 := b[0]
			for _, bar := range b {
				if DateStr(bar.Date) >= dates[0] {
					b0 = bar
					break
				}
			}
			b1 := b[len(b)-1]
			ratio := 0.0
			if b0.Close > 0 && b1.Close > 0 && math.Abs(AdjClose(b1)-b1.Close)/b1.Close < 0.02 {
				ratio = b0.Close / b1.Close
			} else if a0 > 0 && a1 > 0 {
				ratio = a0 / a1
			}
			if ratio > 0 {
				entryCap := rec.Quote.MarketCap * ratio
				var cum float64
				for _, y := range years {
					if y >= 2017 {
						cum += math.Abs(fys[y].DividendsPaid)
					}
				}
				cs.CumCashRecovered = cum / entryCap * 100
				cs.YieldOnCost = math.Abs(fys[years[len(years)-1]].DividendsPaid) / entryCap * 100
			}
		}
		study.Stocks = append(study.Stocks, cs)
		dc = append(dc, cs.DownCapture)
		if cs.BearYearsTotal > 0 {
			bm = append(bm, float64(cs.BearYearsMaintain)/float64(cs.BearYearsTotal)*100)
		}
		fc = append(fc, cs.FCFCoverage)
	}
	study.AvgDownCapture = mean(dc)
	study.AvgBearMaintain = mean(bm)
	study.AvgFCFCoverage = mean(fc)
	return study
}

// ---------------------------------------------------------------- High moat

// HighMoatStock is the recovery profile of one stock.
type HighMoatStock struct {
	Symbol string        `json:"symbol"`
	Name   string        `json:"name"`
	Stats  RecoveryStats `json:"recovery"`
}

// HighMoatStudy is the recovery study with portfolio and benchmark comparison.
type HighMoatStudy struct {
	Stocks    []HighMoatStock `json:"stocks"`
	Portfolio RecoveryStats   `json:"portfolio"`
	Benchmark RecoveryStats   `json:"benchmark"`
}

func bearTroughDates(regs []RegimeWindow) []string {
	var out []string
	for _, r := range regs {
		if r.Kind == "BEAR" {
			out = append(out, r.End)
		}
	}
	return out
}

// RunHighMoatRecoveryStudy measures drawdown self-repair speed.
func RunHighMoatRecoveryStudy(m domain.Market, names map[string]string, syms []string, dates []string, bars map[string][]domain.PriceBar, port, bench Series) HighMoatStudy {
	rf := RiskFreeRate(m)
	troughs := bearTroughDates(RegimesFor(m))
	study := HighMoatStudy{
		Portfolio: ComputeRecoveryStats(port, rf, troughs),
		Benchmark: ComputeRecoveryStats(bench, rf, troughs),
	}
	for _, sym := range syms {
		b, ok := bars[sym]
		if !ok {
			continue
		}
		s := NormalizedSeries(dates, AlignPrices(dates, b))
		study.Stocks = append(study.Stocks, HighMoatStock{Symbol: sym, Name: names[sym], Stats: ComputeRecoveryStats(s, rf, troughs)})
	}
	return study
}

// ---------------------------------------------------------------- High growth

// StopRuleResult is the portfolio-level outcome of one stop rule.
type StopRuleResult struct {
	Rule       StopRule  `json:"rule"`
	Stats      PerfStats `json:"stats"`
	Exits      int       `json:"exits"`
	WhipsawPct float64   `json:"whipsaw_pct"`
	Efficiency float64   `json:"efficiency_score"`
}

// StockBestRule is the best rule for one stock.
type StockBestRule struct {
	Symbol  string  `json:"symbol"`
	Name    string  `json:"name"`
	BestID  string  `json:"best_rule_id"`
	BestLbl string  `json:"best_rule_label"`
	BHCAGR  float64 `json:"buy_hold_cagr"`
	BHMDD   float64 `json:"buy_hold_max_dd"`
	BestCAG float64 `json:"best_cagr"`
	BestMDD float64 `json:"best_max_dd"`
}

// HighGrowthStudy is the stop-loss grid search output.
type HighGrowthStudy struct {
	Rules     []StopRuleResult `json:"rules"`
	BestID    string           `json:"best_rule_id"`
	BestLabel string           `json:"best_rule_label"`
	PerStock  []StockBestRule  `json:"per_stock"`
}

func efficiency(st PerfStats) float64 {
	return 0.55*st.Calmar + 0.45*st.Sortino
}

// RunHighGrowthStopLossStudy grid-searches the best stop-loss rule.
func RunHighGrowthStopLossStudy(m domain.Market, names map[string]string, syms []string, dates []string, bars map[string][]domain.PriceBar) HighGrowthStudy {
	rf := RiskFreeRate(m)
	n := len(dates)
	paths := map[string]StockPath{}
	var have []string
	for _, sym := range syms {
		b, ok := bars[sym]
		if !ok {
			continue
		}
		closeA := AlignPrices(dates, b)
		openMap := map[string]float64{}
		for _, bar := range b {
			openMap[DateStr(bar.Date)] = AdjOpen(bar)
		}
		openA := make([]float64, n)
		for i, d := range dates {
			if v, ok := openMap[d]; ok && v > 0 {
				openA[i] = v
			} else {
				openA[i] = closeA[i]
			}
		}
		paths[sym] = StockPath{Close: closeA, Open: openA}
		have = append(have, sym)
	}
	study := HighGrowthStudy{}
	rules := StopRules()
	var bhCAGR float64
	perStockSims := map[string]map[string]StopSimResult{}
	for _, sym := range have {
		perStockSims[sym] = map[string]StopSimResult{}
	}
	for _, rule := range rules {
		var aligned [][]float64
		exits, whips := 0, 0
		for _, sym := range have {
			sim := SimulateStockStopLoss(paths[sym], rule, rf)
			perStockSims[sym][rule.ID] = sim
			aligned = append(aligned, sim.NAV)
			exits += sim.Exits
			whips += sim.Whipsaws
		}
		port := BuildEqualWeightNAV(dates, aligned)
		st := ComputeStats(port, rf)
		rr := StopRuleResult{Rule: rule, Stats: st, Exits: exits}
		if exits > 0 {
			rr.WhipsawPct = float64(whips) / float64(exits) * 100
		}
		if rule.ID == "NONE" {
			bhCAGR = st.CAGR
		}
		rr.Efficiency = efficiency(st)
		study.Rules = append(study.Rules, rr)
	}
	bestIdx, bestScore := 0, math.Inf(-1)
	for i := range study.Rules {
		sc := study.Rules[i].Efficiency
		if study.Rules[i].Rule.ID != "NONE" && study.Rules[i].Stats.CAGR < 0.5*bhCAGR {
			sc -= 100
			study.Rules[i].Efficiency = sc
		}
		if sc > bestScore {
			bestScore, bestIdx = sc, i
		}
	}
	study.BestID = study.Rules[bestIdx].Rule.ID
	study.BestLabel = study.Rules[bestIdx].Rule.Label

	for _, sym := range have {
		var bh StopSimResult = perStockSims[sym]["NONE"]
		slice := func(sim StopSimResult) Series {
			return Series{Dates: dates[sim.Start:], NAV: sim.NAV[sim.Start:]}
		}
		bhStats := ComputeStats(slice(bh), rf)
		best := StockBestRule{Symbol: sym, Name: names[sym], BHCAGR: bhStats.CAGR, BHMDD: bhStats.MaxDrawdown}
		bScore := math.Inf(-1)
		for _, rule := range rules {
			st := ComputeStats(slice(perStockSims[sym][rule.ID]), rf)
			sc := efficiency(st)
			if rule.ID != "NONE" && st.CAGR < 0.5*bhStats.CAGR {
				sc -= 100
			}
			if sc > bScore {
				bScore = sc
				best.BestID, best.BestLbl, best.BestCAG, best.BestMDD = rule.ID, rule.Label, st.CAGR, st.MaxDrawdown
			}
		}
		study.PerStock = append(study.PerStock, best)
	}
	return study
}
