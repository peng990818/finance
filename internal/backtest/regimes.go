package backtest

import (
	"math"
	"sort"

	"finance/internal/domain"
)

// Series is a dated NAV curve (index 0 normalized to 1.0).
type Series struct {
	Dates []string  `json:"-"`
	NAV   []float64 `json:"-"`
}

// PerfStats summarizes full-period performance.
type PerfStats struct {
	TotalReturn float64 `json:"total_return"`
	CAGR        float64 `json:"cagr"`
	Volatility  float64 `json:"volatility"`
	Sharpe      float64 `json:"sharpe"`
	Sortino     float64 `json:"sortino"`
	MaxDrawdown float64 `json:"max_drawdown"` // negative decimal
	Calmar      float64 `json:"calmar"`
	UpCapture   float64 `json:"up_capture_pct"`
	DownCapture float64 `json:"down_capture_pct"`
}

// RegimeWindow is a labeled bull/bear market phase on the benchmark.
type RegimeWindow struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"` // BULL | BEAR
	Start string `json:"start"`
	End   string `json:"end"`
}

// RegimePerf is portfolio vs benchmark performance inside one regime.
type RegimePerf struct {
	Name     string  `json:"name"`
	Kind     string  `json:"kind"`
	Start    string  `json:"start"`
	End      string  `json:"end"`
	PortRet  float64 `json:"portfolio_return"`
	BenchRet float64 `json:"benchmark_return"`
	Excess   float64 `json:"excess_return"`
	PortMDD  float64 `json:"portfolio_max_dd"`
	BenchMDD float64 `json:"benchmark_max_dd"`
}

// CNRegimes returns bull/bear phases referenced to CSI 300.
func CNRegimes() []RegimeWindow {
	return []RegimeWindow{
		{"2017白马慢牛", "BULL", "2016-12-01", "2018-01-26"},
		{"2018去杠杆与贸易摩擦熊", "BEAR", "2018-01-29", "2019-01-03"},
		{"2019-2021核心资产牛", "BULL", "2019-01-04", "2021-02-18"},
		{"2021-2024三年深度调整熊", "BEAR", "2021-02-19", "2024-02-05"},
		{"2024-2025估值修复与科技牛", "BULL", "2024-02-06", "2025-12-31"},
		{"2026震荡回撤弱市", "BEAR", "2026-01-05", "2026-12-01"},
	}
}

// USRegimes returns bull/bear phases referenced to SPY.
func USRegimes() []RegimeWindow {
	return []RegimeWindow{
		{"2017-2018税改慢牛", "BULL", "2016-12-01", "2018-09-20"},
		{"2018Q4加息缩表急跌熊", "BEAR", "2018-09-21", "2018-12-24"},
		{"2019预防降息牛", "BULL", "2018-12-26", "2020-02-19"},
		{"2020新冠流动性熔断熊", "BEAR", "2020-02-20", "2020-03-23"},
		{"2020-2021疫后宽松大牛", "BULL", "2020-03-24", "2022-01-03"},
		{"2022激进加息杀估值熊", "BEAR", "2022-01-04", "2022-10-12"},
		{"2023-2026 AI算力长牛", "BULL", "2022-10-13", "2026-12-01"},
	}
}

// RegimesFor selects the regime table for a market.
func RegimesFor(m domain.Market) []RegimeWindow {
	if m == domain.MarketCN {
		return CNRegimes()
	}
	return USRegimes()
}

// RiskFreeRate returns the annual risk-free assumption per market.
func RiskFreeRate(m domain.Market) float64 {
	if m == domain.MarketCN {
		return 0.02
	}
	return 0.035
}

// BenchDates extracts benchmark trading dates inside [WindowStart, WindowEnd].
func BenchDates(bars []domain.PriceBar) []string {
	var out []string
	for _, b := range bars {
		d := DateStr(b.Date)
		if d >= WindowStart && d <= WindowEnd {
			out = append(out, d)
		}
	}
	return out
}

// AlignPrices maps each symbol's AdjClose onto dates (0 before first trade, carry-forward after).
func AlignPrices(dates []string, bars []domain.PriceBar) []float64 {
	px := make(map[string]float64, len(bars))
	for _, b := range bars {
		px[DateStr(b.Date)] = AdjClose(b)
	}
	// last price before window for carry-in
	var prev float64
	for _, b := range bars {
		if DateStr(b.Date) < dates[0] {
			prev = AdjClose(b)
		}
	}
	out := make([]float64, len(dates))
	for i, d := range dates {
		if v, ok := px[d]; ok && v > 0 {
			prev = v
		}
		out[i] = prev
	}
	return out
}

// NormalizedSeries builds a single-stock NAV from aligned prices.
func NormalizedSeries(dates []string, aligned []float64) Series {
	nav := make([]float64, len(dates))
	base := 0.0
	for i, v := range aligned {
		if v > 0 && base == 0 {
			base = v
		}
		if base > 0 {
			nav[i] = v / base
		} else {
			nav[i] = 1
		}
	}
	return Series{Dates: dates, NAV: nav}
}

// BuildEqualWeightNAV builds an equal-weight NAV with annual rebalance and IPO-entry rebalance.
func BuildEqualWeightNAV(dates []string, aligned [][]float64) Series {
	n := len(dates)
	k := len(aligned)
	nav := make([]float64, n)
	val := make([]float64, k)
	active := make([]bool, k)
	total := 1.0
	lastYear := ""
	for t := 0; t < n; t++ {
		hadActive := false
		for i := 0; i < k; i++ {
			if active[i] {
				hadActive = true
				break
			}
		}
		if t > 0 && hadActive {
			total = 0
			for i := 0; i < k; i++ {
				if active[i] && aligned[i][t-1] > 0 && aligned[i][t] > 0 {
					val[i] *= aligned[i][t] / aligned[i][t-1]
				}
				total += val[i]
			}
		}
		needRebal := false
		year := dates[t][:4]
		if year != lastYear {
			needRebal = true
			lastYear = year
		}
		for i := 0; i < k; i++ {
			if !active[i] && aligned[i][t] > 0 {
				active[i] = true
				needRebal = true
			}
		}
		if t == 0 {
			total = 1.0
		}
		if needRebal {
			cnt := 0
			for i := 0; i < k; i++ {
				if active[i] {
					cnt++
				}
			}
			if cnt > 0 {
				for i := 0; i < k; i++ {
					if active[i] {
						val[i] = total / float64(cnt)
					}
				}
			}
		}
		nav[t] = total
		if total <= 0 {
			nav[t] = 1
		}
	}
	// normalize
	base := nav[0]
	if base <= 0 {
		base = 1
	}
	for i := range nav {
		nav[i] /= base
	}
	return Series{Dates: dates, NAV: nav}
}

func maxDrawdown(nav []float64) float64 {
	peak := 0.0
	mdd := 0.0
	for _, v := range nav {
		if v > peak {
			peak = v
		}
		if peak > 0 {
			if dd := v/peak - 1; dd < mdd {
				mdd = dd
			}
		}
	}
	return mdd
}

func dailyReturns(nav []float64) []float64 {
	r := make([]float64, 0, len(nav))
	for i := 1; i < len(nav); i++ {
		if nav[i-1] > 0 {
			r = append(r, nav[i]/nav[i-1]-1)
		}
	}
	return r
}

func yearsBetween(d0, d1 string) float64 {
	t0, e0 := parseDate(d0)
	t1, e1 := parseDate(d1)
	if e0 != nil || e1 != nil {
		return 1
	}
	y := t1.Sub(t0).Hours() / 24 / 365.25
	if y <= 0 {
		return 1
	}
	return y
}

// ComputeStats derives full-period stats for a NAV series.
func ComputeStats(s Series, rf float64) PerfStats {
	var st PerfStats
	n := len(s.NAV)
	if n < 2 {
		return st
	}
	st.TotalReturn = s.NAV[n-1]/s.NAV[0] - 1
	yrs := yearsBetween(s.Dates[0], s.Dates[n-1])
	if s.NAV[n-1] > 0 && s.NAV[0] > 0 {
		st.CAGR = math.Pow(s.NAV[n-1]/s.NAV[0], 1/yrs) - 1
	}
	rets := dailyReturns(s.NAV)
	var mean float64
	for _, r := range rets {
		mean += r
	}
	if len(rets) > 0 {
		mean /= float64(len(rets))
	}
	var sq, dsq float64
	rfd := rf / 252
	for _, r := range rets {
		sq += (r - mean) * (r - mean)
		if r < rfd {
			dsq += (r - rfd) * (r - rfd)
		}
	}
	if len(rets) > 1 {
		st.Volatility = math.Sqrt(sq/float64(len(rets)-1)) * math.Sqrt(252)
	}
	if st.Volatility > 0 {
		st.Sharpe = (mean*252 - rf) / st.Volatility
	}
	if len(rets) > 0 {
		dd := math.Sqrt(dsq/float64(len(rets))) * math.Sqrt(252)
		if dd > 0 {
			st.Sortino = (mean*252 - rf) / dd
		}
	}
	st.MaxDrawdown = maxDrawdown(s.NAV)
	if st.MaxDrawdown < 0 {
		st.Calmar = st.CAGR / math.Abs(st.MaxDrawdown)
	}
	return st
}

func monthlyReturns(s Series) (months []string, rets []float64) {
	var lastNAV float64 = s.NAV[0]
	curMonth := s.Dates[0][:7]
	endNAV := s.NAV[0]
	for i := 0; i < len(s.Dates); i++ {
		m := s.Dates[i][:7]
		if m != curMonth {
			if lastNAV > 0 {
				months = append(months, curMonth)
				rets = append(rets, endNAV/lastNAV-1)
			}
			lastNAV = endNAV
			curMonth = m
		}
		endNAV = s.NAV[i]
	}
	if lastNAV > 0 {
		months = append(months, curMonth)
		rets = append(rets, endNAV/lastNAV-1)
	}
	return
}

// CaptureRatios computes up/down capture vs the benchmark using monthly returns.
func CaptureRatios(port, bench Series) (up, down float64) {
	pm, pr := monthlyReturns(port)
	bm, br := monthlyReturns(bench)
	bmap := make(map[string]float64, len(bm))
	for i, m := range bm {
		bmap[m] = br[i]
	}
	var pu, bu, pd, bd float64
	var nu, nd int
	for i, m := range pm {
		b, ok := bmap[m]
		if !ok {
			continue
		}
		if b > 0 {
			pu += pr[i]
			bu += b
			nu++
		} else if b < 0 {
			pd += pr[i]
			bd += b
			nd++
		}
	}
	if nu > 0 && bu != 0 {
		up = (pu / float64(nu)) / (bu / float64(nu)) * 100
	}
	if nd > 0 && bd != 0 {
		down = (pd / float64(nd)) / (bd / float64(nd)) * 100
	}
	return
}

func idxOnOrBefore(dates []string, d string) int {
	i := sort.SearchStrings(dates, d)
	if i < len(dates) && dates[i] == d {
		return i
	}
	return i - 1
}

func idxOnOrAfter(dates []string, d string) int {
	return sort.SearchStrings(dates, d)
}

// RegimeReturn computes return and max drawdown of a series inside [start,end].
func RegimeReturn(s Series, start, end string) (ret, mdd float64, ok bool) {
	i1 := idxOnOrBefore(s.Dates, end)
	i0 := idxOnOrBefore(s.Dates, start) // base = last close before/at start
	if i0 < 0 {
		i0 = 0
	}
	if i1 <= i0 || i1 >= len(s.NAV) {
		return 0, 0, false
	}
	seg := s.NAV[i0 : i1+1]
	return seg[len(seg)-1]/seg[0] - 1, maxDrawdown(seg), true
}

// RegimeTable evaluates the portfolio vs benchmark across regimes and returns the bear win rate.
func RegimeTable(port, bench Series, regs []RegimeWindow) ([]RegimePerf, float64) {
	var out []RegimePerf
	bearTotal, bearWin := 0, 0
	for _, r := range regs {
		pr, pd, ok1 := RegimeReturn(port, r.Start, r.End)
		br, bd, ok2 := RegimeReturn(bench, r.Start, r.End)
		if !ok1 || !ok2 {
			continue
		}
		out = append(out, RegimePerf{
			Name: r.Name, Kind: r.Kind, Start: r.Start, End: r.End,
			PortRet: pr, BenchRet: br, Excess: pr - br, PortMDD: pd, BenchMDD: bd,
		})
		if r.Kind == "BEAR" {
			bearTotal++
			if pr > br {
				bearWin++
			}
		}
	}
	rate := 0.0
	if bearTotal > 0 {
		rate = float64(bearWin) / float64(bearTotal) * 100
	}
	return out, rate
}
