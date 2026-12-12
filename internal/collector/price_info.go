package collector

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"finance/internal/domain"
)

// ComputePriceActionInfo derives 52W range, drawdown, moving averages, RSI(14), support/resistance,
// annualized volatility, and recent returns from daily OHLCV K-line bars (股价相关信息).
func ComputePriceActionInfo(bars []domain.PriceBar) *domain.PriceActionInfo {
	if len(bars) == 0 {
		return nil
	}
	sorted := make([]domain.PriceBar, 0, len(bars))
	for _, b := range bars {
		if b.Close > 0 {
			sorted = append(sorted, b)
		}
	}
	if len(sorted) == 0 {
		return nil
	}
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Date.Before(sorted[j].Date)
	})
	// Keep trailing 252 trading days (~1 year)
	win := sorted
	if len(win) > 252 {
		win = win[len(win)-252:]
	}
	n := len(win)
	curr := win[n-1].Close

	high52, low52 := curr, curr
	for _, b := range win {
		h := b.High
		if h <= 0 {
			h = b.Close
		}
		l := b.Low
		if l <= 0 {
			l = b.Close
		}
		if h > high52 {
			high52 = h
		}
		if l < low52 {
			low52 = l
		}
	}

	pos52 := 0.5
	if high52 > low52 {
		pos52 = (curr - low52) / (high52 - low52)
	}
	drawdown := 0.0
	if high52 > 0 {
		drawdown = (curr - high52) / high52
	}

	ma20 := simpleMA(win, 20)
	ma60 := simpleMA(win, 60)
	ma120 := simpleMA(win, 120)
	ma200 := simpleMA(win, 200)
	rsi14 := wilderRSI(win, 14)

	// Quantile-based support & resistance
	win120 := win
	if len(win120) > 120 {
		win120 = win[len(win)-120:]
	}
	lows120 := make([]float64, 0, len(win120))
	highs120 := make([]float64, 0, len(win120))
	for _, b := range win120 {
		l := b.Low
		if l <= 0 {
			l = b.Close
		}
		h := b.High
		if h <= 0 {
			h = b.Close
		}
		lows120 = append(lows120, l)
		highs120 = append(highs120, h)
	}
	lows252 := make([]float64, 0, len(win))
	for _, b := range win {
		l := b.Low
		if l <= 0 {
			l = b.Close
		}
		lows252 = append(lows252, l)
	}
	support := quantile(lows120, 0.15)
	strongSupport := quantile(lows252, 0.05)
	resistance := quantile(highs120, 0.85)

	// Returns & Volatility
	var logRets []float64
	for i := 1; i < n; i++ {
		if win[i-1].Close > 0 && win[i].Close > 0 {
			logRets = append(logRets, math.Log(win[i].Close/win[i-1].Close))
		}
	}
	volAnn := stdDevFloat(logRets) * math.Sqrt(252)

	ret20 := trailingReturn(win, 20)
	ret60 := trailingReturn(win, 60)
	ret1Y := trailingReturn(win, n-1)

	// 20D average daily turnover
	var turnSum float64
	var turnCnt int
	start20 := n - 20
	if start20 < 0 {
		start20 = 0
	}
	for i := start20; i < n; i++ {
		if win[i].Volume > 0 && win[i].Close > 0 {
			turnSum += win[i].Close * win[i].Volume
			turnCnt++
		}
	}
	var adv20 float64
	if turnCnt > 0 {
		adv20 = turnSum / float64(turnCnt)
	}

	trend := "CONSOLIDATING"
	switch {
	case ma200 > 0 && curr > ma200 && ma20 >= ma60:
		trend = "UPTREND"
	case ma200 > 0 && curr < ma200 && ma20 < ma60 && ret60 < -0.15:
		trend = "DOWNTREND"
	case rsi14 > 0 && rsi14 < 38 && drawdown < -0.18:
		trend = "OVERSOLD_PULLBACK"
	}

	return &domain.PriceActionInfo{
		CurrentPrice:        roundPrice(curr),
		High52W:             roundPrice(high52),
		Low52W:              roundPrice(low52),
		PositionIn52W:       math.Round(pos52*1000) / 1000,
		DrawdownFrom52WHigh: math.Round(drawdown*1000) / 1000,
		MA20:                roundPrice(ma20),
		MA60:                roundPrice(ma60),
		MA120:               roundPrice(ma120),
		MA200:               roundPrice(ma200),
		RSI14:               math.Round(rsi14*10) / 10,
		SupportLevel:        roundPrice(support),
		StrongSupportLevel:  roundPrice(strongSupport),
		ResistanceLevel:     roundPrice(resistance),
		VolatilityAnnual:    math.Round(volAnn*1000) / 1000,
		Return20D:           math.Round(ret20*1000) / 1000,
		Return60D:           math.Round(ret60*1000) / 1000,
		Return1Y:            math.Round(ret1Y*1000) / 1000,
		AvgDailyTurnover20D: math.Round(adv20),
		TrendState:          trend,
		UpdatedAt:           time.Now().UTC(),
	}
}

func ExtractDividendBuybackHistory(reports []domain.FinancialReport) []domain.DividendBuybackRecord {
	sorted := dedupAndSortReports(reports)
	out := make([]domain.DividendBuybackRecord, 0, len(sorted))
	for _, r := range sorted {
		if r.PeriodType == "TTM" {
			continue
		}
		div := math.Abs(r.DividendsPaid)
		var dps, payout, fcfPayout float64
		if r.SharesOutstanding > 0 && div > 0 {
			dps = math.Round((div/r.SharesOutstanding)*1000) / 1000
		}
		if r.NetIncome > 0 && div > 0 {
			payout = math.Round((div/r.NetIncome)*1000) / 1000
		}
		if r.FreeCashFlow > 0 && div > 0 {
			fcfPayout = math.Round((div/r.FreeCashFlow)*1000) / 1000
		}
		out = append(out, domain.DividendBuybackRecord{
			FiscalYear:        r.FiscalYear,
			DividendsPaid:     div,
			DividendPerShare:  dps,
			PayoutRatio:       payout,
			FCFPayoutRatio:    fcfPayout,
			ShareRepurchases:  math.Abs(r.ShareRepurchases),
			StockBasedComp:    math.Max(0, r.StockBasedComp),
			SharesOutstanding: r.SharesOutstanding,
		})
	}
	return out
}

func priceInfoCachePath(dataDir string, market domain.Market) string {
	return filepath.Join(dataDir, fmt.Sprintf("price_info_cache_%s.json", strings.ToLower(string(market))))
}

func loadPriceInfoCache(dataDir string, market domain.Market) map[string]domain.PriceActionInfo {
	out := make(map[string]domain.PriceActionInfo)
	if strings.TrimSpace(dataDir) == "" {
		return out
	}

	// Bootstrap from any legacy screened JSON technical snapshots if present
	legacyPattern := filepath.Join(dataDir, fmt.Sprintf("%s_screened_*.json", strings.ToLower(string(market))))
	if matches, err := filepath.Glob(legacyPattern); err == nil {
		sort.Strings(matches)
		for _, fp := range matches {
			raw, rErr := os.ReadFile(fp)
			if rErr != nil {
				continue
			}
			var items []struct {
				Stock struct {
					Symbol string `json:"symbol"`
				} `json:"stock"`
				Technical domain.PriceActionInfo `json:"technical"`
			}
			if json.Unmarshal(raw, &items) == nil {
				for _, it := range items {
					if it.Stock.Symbol != "" && it.Technical.CurrentPrice > 0 {
						out[it.Stock.Symbol] = it.Technical
					}
				}
			}
		}
	}

	// Also bootstrap from backtest_prices_{market}.json if present
	btFile := filepath.Join(dataDir, fmt.Sprintf("backtest_prices_%s.json", strings.ToLower(string(market))))
	if raw, err := os.ReadFile(btFile); err == nil {
		var barsBySym map[string][]domain.PriceBar
		if json.Unmarshal(raw, &barsBySym) == nil {
			for sym, bars := range barsBySym {
				if _, exists := out[sym]; !exists {
					if pi := ComputePriceActionInfo(bars); pi != nil {
						out[sym] = *pi
					}
				}
			}
		}
	}

	// Overwrite with dedicated price_info_cache_{market}.json
	if raw, err := os.ReadFile(priceInfoCachePath(dataDir, market)); err == nil {
		var saved map[string]domain.PriceActionInfo
		if json.Unmarshal(raw, &saved) == nil {
			for k, v := range saved {
				if v.CurrentPrice > 0 {
					out[k] = v
				}
			}
		}
	}
	return out
}

func savePriceInfoCache(dataDir string, market domain.Market, m map[string]domain.PriceActionInfo) {
	if strings.TrimSpace(dataDir) == "" || len(m) == 0 {
		return
	}
	_ = os.MkdirAll(dataDir, 0755)
	p := priceInfoCachePath(dataDir, market)
	if raw, err := json.MarshalIndent(m, "", "  "); err == nil {
		if os.WriteFile(p+".tmp", raw, 0644) == nil {
			_ = os.Rename(p+".tmp", p)
		}
	}
}

func simpleMA(bars []domain.PriceBar, window int) float64 {
	if len(bars) == 0 {
		return 0
	}
	if len(bars) < window {
		window = len(bars)
	}
	var sum float64
	for i := len(bars) - window; i < len(bars); i++ {
		sum += bars[i].Close
	}
	return sum / float64(window)
}

func wilderRSI(bars []domain.PriceBar, period int) float64 {
	if len(bars) <= period {
		return 50.0
	}
	var gains, losses float64
	for i := 1; i <= period; i++ {
		diff := bars[i].Close - bars[i-1].Close
		if diff > 0 {
			gains += diff
		} else {
			losses -= diff
		}
	}
	avgGain := gains / float64(period)
	avgLoss := losses / float64(period)
	for i := period + 1; i < len(bars); i++ {
		diff := bars[i].Close - bars[i-1].Close
		g, l := 0.0, 0.0
		if diff > 0 {
			g = diff
		} else {
			l = -diff
		}
		avgGain = (avgGain*float64(period-1) + g) / float64(period)
		avgLoss = (avgLoss*float64(period-1) + l) / float64(period)
	}
	if avgLoss == 0 {
		return 100.0
	}
	rs := avgGain / avgLoss
	return 100.0 - (100.0 / (1.0 + rs))
}

func quantile(vals []float64, q float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := make([]float64, len(vals))
	copy(cp, vals)
	sort.Float64s(cp)
	idx := int(math.Round(q * float64(len(cp)-1)))
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

func trailingReturn(bars []domain.PriceBar, lookback int) float64 {
	if len(bars) < 2 || lookback <= 0 {
		return 0
	}
	idx := len(bars) - 1 - lookback
	if idx < 0 {
		idx = 0
	}
	base := bars[idx].Close
	curr := bars[len(bars)-1].Close
	if base <= 0 {
		return 0
	}
	return (curr / base) - 1.0
}

func stdDevFloat(vals []float64) float64 {
	if len(vals) < 2 {
		return 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	mu := sum / float64(len(vals))
	var sq float64
	for _, v := range vals {
		d := v - mu
		sq += d * d
	}
	return math.Sqrt(sq / float64(len(vals)))
}

func roundPrice(v float64) float64 {
	return math.Round(v*100) / 100
}
