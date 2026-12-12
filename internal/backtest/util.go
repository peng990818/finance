package backtest

import (
	"math"
	"sort"
	"time"
)

func parseDate(s string) (time.Time, error) { return time.Parse("2006-01-02", s) }

func medianInts(v []int) float64 {
	if len(v) == 0 {
		return 0
	}
	c := append([]int(nil), v...)
	sort.Ints(c)
	if len(c)%2 == 1 {
		return float64(c[len(c)/2])
	}
	return float64(c[len(c)/2-1]+c[len(c)/2]) / 2
}

func mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := 0.0
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

func round2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}

func round4(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*10000) / 10000
}

// DrawdownEpisode describes one peak-to-trough-to-recovery cycle.
type DrawdownEpisode struct {
	PeakDate         string  `json:"peak_date"`
	TroughDate       string  `json:"trough_date"`
	RecoveryDate     string  `json:"recovery_date,omitempty"`
	Depth            float64 `json:"depth"`
	PeakToTrough     int     `json:"peak_to_trough_days"`
	TroughToRecovery int     `json:"trough_to_recovery_days"` // -1 if unrecovered
	Underwater       int     `json:"underwater_days"`
	Recovered        bool    `json:"recovered"`
}

// AnalyzeDrawdownEpisodes finds all drawdown episodes with depth <= threshold (negative, e.g. -0.15).
func AnalyzeDrawdownEpisodes(dates []string, nav []float64, threshold float64) []DrawdownEpisode {
	n := len(nav)
	if n < 2 {
		return nil
	}
	var eps []DrawdownEpisode
	peakVal, peakIdx := nav[0], 0
	minDD, troughIdx := 0.0, 0
	for i := 1; i < n; i++ {
		if nav[i] >= peakVal {
			if minDD <= threshold {
				eps = append(eps, DrawdownEpisode{
					PeakDate: dates[peakIdx], TroughDate: dates[troughIdx], RecoveryDate: dates[i],
					Depth: minDD, PeakToTrough: troughIdx - peakIdx, TroughToRecovery: i - troughIdx,
					Underwater: i - peakIdx, Recovered: true,
				})
			}
			peakVal, peakIdx, minDD, troughIdx = nav[i], i, 0, i
			continue
		}
		if dd := nav[i]/peakVal - 1; dd < minDD {
			minDD, troughIdx = dd, i
		}
	}
	if minDD <= threshold && nav[n-1] < peakVal {
		eps = append(eps, DrawdownEpisode{
			PeakDate: dates[peakIdx], TroughDate: dates[troughIdx],
			Depth: minDD, PeakToTrough: troughIdx - peakIdx, TroughToRecovery: -1,
			Underwater: n - 1 - peakIdx, Recovered: false,
		})
	}
	return eps
}

// RecoveryStats summarizes drawdown self-repair behavior of a NAV curve.
type RecoveryStats struct {
	Episodes15       int     `json:"episodes_15pct"`
	Recovered        int     `json:"recovered"`
	RecoveryRatePct  float64 `json:"recovery_rate_pct"`
	MedianTroughDays float64 `json:"median_trough_to_recovery_days"`
	MedianUnderwater float64 `json:"median_underwater_days"`
	MaxDDPct         float64 `json:"max_drawdown_pct"`
	MaxDDPeak        string  `json:"max_dd_peak"`
	MaxDDTrough      string  `json:"max_dd_trough"`
	MaxDDRecovery    string  `json:"max_dd_recovery"` // "未修复" if not recovered
	MaxDDRecovDays   int     `json:"max_dd_trough_to_recovery_days"`
	UlcerIndex       float64 `json:"ulcer_index"`
	Calmar           float64 `json:"calmar"`
	Rebound6M        float64 `json:"avg_rebound_6m_after_bear_trough_pct"`
	Rebound12M       float64 `json:"avg_rebound_12m_after_bear_trough_pct"`
}

// ComputeRecoveryStats evaluates a NAV series; bearTroughs are benchmark bear-market end dates.
func ComputeRecoveryStats(s Series, rf float64, bearTroughs []string) RecoveryStats {
	var rs RecoveryStats
	n := len(s.NAV)
	if n < 2 {
		return rs
	}
	eps := AnalyzeDrawdownEpisodes(s.Dates, s.NAV, -0.15)
	rs.Episodes15 = len(eps)
	var trough, under []int
	for _, e := range eps {
		if e.Recovered {
			rs.Recovered++
			trough = append(trough, e.TroughToRecovery)
			under = append(under, e.Underwater)
		}
	}
	if rs.Episodes15 > 0 {
		rs.RecoveryRatePct = float64(rs.Recovered) / float64(rs.Episodes15) * 100
	}
	rs.MedianTroughDays = medianInts(trough)
	rs.MedianUnderwater = medianInts(under)

	all := AnalyzeDrawdownEpisodes(s.Dates, s.NAV, -0.0001)
	var deepest *DrawdownEpisode
	for i := range all {
		if deepest == nil || all[i].Depth < deepest.Depth {
			deepest = &all[i]
		}
	}
	if deepest != nil {
		rs.MaxDDPct = deepest.Depth * 100
		rs.MaxDDPeak, rs.MaxDDTrough = deepest.PeakDate, deepest.TroughDate
		if deepest.Recovered {
			rs.MaxDDRecovery = deepest.RecoveryDate
			rs.MaxDDRecovDays = deepest.TroughToRecovery
		} else {
			rs.MaxDDRecovery = "未修复"
			rs.MaxDDRecovDays = -1
		}
	}
	// Ulcer index
	peak := 0.0
	var sq float64
	for _, v := range s.NAV {
		if v > peak {
			peak = v
		}
		dd := (v/peak - 1) * 100
		sq += dd * dd
	}
	rs.UlcerIndex = math.Sqrt(sq / float64(n))
	rs.Calmar = ComputeStats(s, rf).Calmar

	var r6, r12 []float64
	for _, bt := range bearTroughs {
		i := idxOnOrBefore(s.Dates, bt)
		if i < 0 {
			continue
		}
		if i+126 < n {
			r6 = append(r6, (s.NAV[i+126]/s.NAV[i]-1)*100)
		}
		if i+252 < n {
			r12 = append(r12, (s.NAV[i+252]/s.NAV[i]-1)*100)
		}
	}
	rs.Rebound6M = mean(r6)
	rs.Rebound12M = mean(r12)
	return rs
}
