package backtest

import (
	"fmt"
	"math"
	"testing"
	"time"

	"finance/internal/domain"
)

func TestAdjOpenScaleInvariance(t *testing.T) {
	bar := domain.PriceBar{
		Date:     time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC),
		Open:     10.2,
		Close:    10.0,
		AdjClose: 1000.0,
	}
	if got := AdjClose(bar); math.Abs(got-1000.0) > 1e-6 {
		t.Fatalf("AdjClose = %.6f, want 1000.0", got)
	}
	if got := AdjOpen(bar); math.Abs(got-1020.0) > 1e-6 {
		t.Fatalf("AdjOpen = %.6f, want 1020.0", got)
	}
}

func TestBuildEqualWeightNAVLateIPO(t *testing.T) {
	dates := []string{"2020-01-02", "2020-01-03", "2020-01-06", "2020-01-07", "2020-01-08"}
	// Stock A active from t=0; Stock B lists at t=3
	aligned1 := [][]float64{
		{100, 110, 121, 121, 133.1},
		{0, 0, 0, 50, 55},
	}
	s1 := BuildEqualWeightNAV(dates, aligned1)
	if len(s1.NAV) != len(dates) {
		t.Fatalf("len(NAV) = %d, want %d", len(s1.NAV), len(dates))
	}
	// At t=3 (when B enters), A is 1.21, B enters seamlessly without jump, and at t=4 both +10% => 1.331
	if math.Abs(s1.NAV[2]-1.21) > 1e-6 {
		t.Fatalf("NAV[2] = %.6f, want 1.21", s1.NAV[2])
	}
	if math.Abs(s1.NAV[3]-1.21) > 1e-6 {
		t.Fatalf("NAV[3] = %.6f, want 1.21 (no jump on IPO entry)", s1.NAV[3])
	}
	if math.Abs(s1.NAV[4]-1.331) > 1e-6 {
		t.Fatalf("NAV[4] = %.6f, want 1.331", s1.NAV[4])
	}

	// Both stocks start at t=2 (before t=2, neither is active -> NAV stays 1.0)
	aligned2 := [][]float64{
		{0, 0, 100, 110, 121},
		{0, 0, 50, 55, 60.5},
	}
	s2 := BuildEqualWeightNAV(dates, aligned2)
	for i := 0; i <= 2; i++ {
		if math.Abs(s2.NAV[i]-1.0) > 1e-6 {
			t.Fatalf("s2.NAV[%d] = %.6f, want 1.0", i, s2.NAV[i])
		}
	}
	if math.Abs(s2.NAV[4]-1.21) > 1e-6 {
		t.Fatalf("s2.NAV[4] = %.6f, want 1.21", s2.NAV[4])
	}
}

func TestAnalyzeDrawdownEpisodes(t *testing.T) {
	dates := []string{
		"2020-01-01", "2020-01-02", "2020-01-03", "2020-01-04", "2020-01-05",
		"2020-01-06", "2020-01-07", "2020-01-08", "2020-01-09",
	}
	// Peak at idx 1 (100), trough at idx 3 (75 -> -25%), recovers at idx 5 (105);
	// then new peak at idx 5 (105), drops to idx 7 (84 -> -20%), ends at 90 (unrecovered).
	nav := []float64{95, 100, 85, 75, 90, 105, 95, 84, 90}
	eps := AnalyzeDrawdownEpisodes(dates, nav, -0.15)
	if len(eps) != 2 {
		t.Fatalf("got %d episodes, want 2: %+v", len(eps), eps)
	}
	e0 := eps[0]
	if !e0.Recovered || e0.PeakToTrough != 2 || e0.TroughToRecovery != 2 || e0.Underwater != 4 {
		t.Fatalf("unexpected episode 0: %+v", e0)
	}
	if math.Abs(e0.Depth-(-0.25)) > 1e-6 {
		t.Fatalf("episode 0 depth = %.4f, want -0.25", e0.Depth)
	}
	e1 := eps[1]
	if e1.Recovered || e1.TroughToRecovery != -1 || e1.PeakToTrough != 2 || e1.Underwater != 3 {
		t.Fatalf("unexpected episode 1: %+v", e1)
	}
	if math.Abs(e1.Depth-(-0.20)) > 1e-6 {
		t.Fatalf("episode 1 depth = %.4f, want -0.20", e1.Depth)
	}
}

func TestSimulateStockStopLoss(t *testing.T) {
	// Construct a 150-day path:
	// Days 0..39: steady uptrend 100 -> 160
	// Days 40..69: sharp crash 160 -> 75 (-53%)
	// Days 70..89: consolidation 75 -> 80
	// Days 90..149: recovery & breakout 80 -> 180
	n := 150
	dates := make([]string, n)
	closePx := make([]float64, n)
	openPx := make([]float64, n)
	baseDate := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		dates[i] = baseDate.AddDate(0, 0, i).Format("2006-01-02")
		var c float64
		switch {
		case i < 40:
			c = 100 + float64(i)*(60.0/39.0)
		case i < 70:
			c = 160 - float64(i-39)*(85.0/30.0)
		case i < 90:
			c = 75 + float64(i-69)*(5.0/20.0)
		default:
			c = 80 + float64(i-89)*(100.0/60.0)
		}
		closePx[i] = c
		if i > 0 {
			openPx[i] = (closePx[i-1] + c) / 2
		} else {
			openPx[i] = c
		}
	}
	path := StockPath{Close: closePx, Open: openPx}
	bh := SimulateStockStopLoss(path, StopRule{ID: "NONE"}, 0.02)
	trail20 := SimulateStockStopLoss(path, StopRule{ID: "TRAIL_20", StopPct: 0.20}, 0.02)

	if trail20.Exits < 1 {
		t.Fatalf("expected TRAIL_20 exits >= 1, got %d", trail20.Exits)
	}
	bhMDD := math.Abs(maxDrawdown(bh.NAV))
	trMDD := math.Abs(maxDrawdown(trail20.NAV))
	if trMDD >= bhMDD {
		t.Fatalf("expected TRAIL_20 MaxDD (%.2f%%) < BuyHold MaxDD (%.2f%%)", trMDD*100, bhMDD*100)
	}
	// Verify right-side re-entry allowed participation in the 80 -> 180 rally
	if trail20.NAV[n-1] <= trail20.NAV[70] {
		t.Fatalf("expected TRAIL_20 to re-enter and grow after trough: nav[70]=%.3f, nav[end]=%.3f",
			trail20.NAV[70], trail20.NAV[n-1])
	}
	_ = fmt.Sprintf("bhMDD=%.2f%% trMDD=%.2f%% endNAV=%.2f", bhMDD*100, trMDD*100, trail20.NAV[n-1])
}
