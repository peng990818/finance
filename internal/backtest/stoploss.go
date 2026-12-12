package backtest

import "math"

// StopRule defines one stop-loss configuration in the grid search.
type StopRule struct {
	ID      string  `json:"id"`
	Label   string  `json:"label"`
	StopPct float64 `json:"stop_pct"` // trailing stop distance (0 = none)
	MA60    bool    `json:"ma60"`
}

// StopRules is the 8-rule grid.
func StopRules() []StopRule {
	return []StopRule{
		{"NONE", "无止损(持有)", 0, false},
		{"TRAIL_10", "移动止损 -10%", 0.10, false},
		{"TRAIL_12", "移动止损 -12%", 0.12, false},
		{"TRAIL_15", "移动止损 -15%", 0.15, false},
		{"TRAIL_20", "移动止损 -20%", 0.20, false},
		{"TRAIL_25", "移动止损 -25%", 0.25, false},
		{"TRAIL_30", "移动止损 -30%", 0.30, false},
		{"MA60_TREND", "跌破MA60趋势止损", 0, true},
	}
}

const stopTxCost = 0.0015

// StockPath holds aligned adjusted close/open arrays (0 before listing).
type StockPath struct {
	Close []float64
	Open  []float64
}

// StopSimResult is the outcome of simulating one rule on one stock.
type StopSimResult struct {
	NAV      []float64 // 0 before stock start
	Start    int
	Exits    int
	Whipsaws int
}

func movingAvg(c []float64, start, t, window int) float64 {
	lo := t - window + 1
	if lo < start {
		lo = start
	}
	if t-lo+1 < 20 {
		return 0
	}
	s := 0.0
	for i := lo; i <= t; i++ {
		s += c[i]
	}
	return s / float64(t-lo+1)
}

func highestClose(c []float64, t, window int) float64 {
	lo := t - window + 1
	if lo < 0 {
		lo = 0
	}
	h := 0.0
	for i := lo; i <= t; i++ {
		if c[i] > h {
			h = c[i]
		}
	}
	return h
}

// SimulateStockStopLoss runs a T+1-executed stop-loss/re-entry simulation on one stock.
func SimulateStockStopLoss(p StockPath, rule StopRule, rf float64) StopSimResult {
	n := len(p.Close)
	res := StopSimResult{NAV: make([]float64, n)}
	start := -1
	for i := 0; i < n; i++ {
		if p.Close[i] > 0 {
			start = i
			break
		}
	}
	if start < 0 {
		return res
	}
	res.Start = start
	res.NAV[start] = 1
	invested := true
	pendingExit, pendingEnter := false, false
	high := p.Close[start]
	exitDay := -100
	rfd := rf / 252
	for t := start + 1; t < n; t++ {
		prev := res.NAV[t-1]
		openPx := p.Open[t]
		if openPx <= 0 {
			openPx = p.Close[t]
		}
		if invested {
			if pendingExit {
				res.NAV[t] = prev * (openPx / p.Close[t-1]) * (1 - stopTxCost)
				invested = false
				pendingExit = false
				exitDay = t
				res.Exits++
				fut := t + 60
				if fut > n-1 {
					fut = n - 1
				}
				if p.Close[fut] > openPx {
					res.Whipsaws++
				}
				continue
			}
			res.NAV[t] = prev * p.Close[t] / p.Close[t-1]
			if p.Close[t] > high {
				high = p.Close[t]
			}
			if rule.StopPct > 0 && p.Close[t] <= high*(1-rule.StopPct) && t < n-1 {
				pendingExit = true
			} else if rule.MA60 {
				if ma := movingAvg(p.Close, start, t, 60); ma > 0 && p.Close[t] < ma*0.98 && t < n-1 {
					pendingExit = true
				}
			}
			continue
		}
		// in cash
		if pendingEnter {
			res.NAV[t] = prev * (p.Close[t] / openPx) * (1 - stopTxCost)
			invested = true
			pendingEnter = false
			high = math.Max(openPx, p.Close[t])
			continue
		}
		res.NAV[t] = prev * (1 + rfd)
		if t-exitDay >= 5 && t < n-1 {
			ma := movingAvg(p.Close, start, t, 60)
			if ma > 0 {
				if rule.MA60 {
					if p.Close[t] > ma*1.01 {
						pendingEnter = true
					}
				} else if p.Close[t] > ma && p.Close[t] >= highestClose(p.Close, t, 20) {
					pendingEnter = true
				}
			}
		}
	}
	return res
}
