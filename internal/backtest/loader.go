package backtest

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"finance/internal/datasource"
	"finance/internal/domain"
)

const (
	WindowStart = "2016-12-01"
	WindowEnd   = "2026-12-05"
)

// HistoricalPriceStore matches the schema of data/backtest_prices_{cn,us}.json.
type HistoricalPriceStore struct {
	UpdatedAt time.Time                    `json:"updated_at"`
	Prices    map[string][]domain.PriceBar `json:"prices"`
	Splits    json.RawMessage              `json:"splits,omitempty"`
}

// BenchmarkSymbol returns the market benchmark ticker.
func BenchmarkSymbol(m domain.Market) string {
	if m == domain.MarketCN {
		return "000300.SH"
	}
	return "SPY"
}

// AdjClose returns the dividend/split-adjusted close (falls back to Close).
func AdjClose(b domain.PriceBar) float64 {
	if b.AdjClose > 0 {
		return b.AdjClose
	}
	return b.Close
}

// AdjOpen scales the raw open onto the AdjClose scale (Eastmoney stores raw OHLC with back-adjusted AdjClose).
func AdjOpen(b domain.PriceBar) float64 {
	ac := AdjClose(b)
	if b.Close > 0 && b.Open > 0 {
		return b.Open * (ac / b.Close)
	}
	return ac
}

// DateStr formats a bar date as YYYY-MM-DD (UTC).
func DateStr(t time.Time) string { return t.UTC().Format("2006-01-02") }

func storePath(dataDir string, m domain.Market) string {
	return filepath.Join(dataDir, fmt.Sprintf("backtest_prices_%s.json", strings.ToLower(string(m))))
}

func loadStore(dataDir string, m domain.Market) *HistoricalPriceStore {
	st := &HistoricalPriceStore{Prices: map[string][]domain.PriceBar{}}
	if raw, err := os.ReadFile(storePath(dataDir, m)); err == nil {
		_ = json.Unmarshal(raw, st)
		if st.Prices == nil {
			st.Prices = map[string][]domain.PriceBar{}
		}
	}
	return st
}

func saveStore(dataDir string, m domain.Market, st *HistoricalPriceStore) error {
	st.UpdatedAt = time.Now().UTC()
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	p := storePath(dataDir, m)
	if err := os.WriteFile(p+".tmp", raw, 0644); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

// CleanBars sorts, de-duplicates, and trims bars to [WindowStart-120 bars, WindowEnd].
func CleanBars(bars []domain.PriceBar) []domain.PriceBar {
	byDate := make(map[string]domain.PriceBar, len(bars))
	for _, b := range bars {
		if AdjClose(b) <= 0 {
			continue
		}
		byDate[DateStr(b.Date)] = b
	}
	out := make([]domain.PriceBar, 0, len(byDate))
	for _, b := range byDate {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Date.Before(out[j].Date) })
	// trim end
	end := 0
	for end < len(out) && DateStr(out[end].Date) <= WindowEnd {
		end++
	}
	out = out[:end]
	// keep 120 bars warm-up before WindowStart
	first := 0
	for first < len(out) && DateStr(out[first].Date) < WindowStart {
		first++
	}
	if first > 120 {
		out = out[first-120:]
	}
	return out
}

// EnsureHistoricalPrices loads cached 10Y bars and fetches any missing symbols (plus the benchmark).
func EnsureHistoricalPrices(ctx context.Context, market domain.Market, symbols []string, dataDir string, offline bool) (map[string][]domain.PriceBar, error) {
	bench := BenchmarkSymbol(market)
	want := map[string]bool{bench: true}
	for _, s := range symbols {
		want[s] = true
	}
	st := loadStore(dataDir, market)

	var missing []string
	for s := range want {
		if len(st.Prices[s]) < 200 {
			missing = append(missing, s)
		}
	}
	sort.Strings(missing)

	if len(missing) > 0 && !offline {
		yahoo := datasource.NewYahooFinanceClient()
		var em *datasource.EastmoneyClient
		if market == domain.MarketCN {
			em = datasource.NewEastmoneyClient()
		}
		sem := make(chan struct{}, 4)
		var emDown atomic.Bool
		var mu sync.Mutex
		var wg sync.WaitGroup
		for _, sym := range missing {
			sym := sym
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				var bars []domain.PriceBar
				if em != nil && !emDown.Load() {
					if b, err := em.FetchHistoricalPrices(ctx, sym, 2600); err == nil && len(b) >= 200 {
						bars = b
					} else {
						emDown.Store(true)
					}
				}
				if len(bars) == 0 {
					ysym := sym
					if sym == "000300.SH" {
						ysym = "000300.SS"
					}
					if b, _, err := yahoo.FetchDailyPricesWithSplits(ctx, ysym); err == nil {
						bars = b
					} else {
						log.Printf("[backtest] price fetch failed for %s: %v", sym, err)
					}
				}
				if len(bars) >= 200 {
					mu.Lock()
					st.Prices[sym] = bars
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if err := saveStore(dataDir, market, st); err != nil {
			log.Printf("[backtest] save price store: %v", err)
		}
	}

	out := make(map[string][]domain.PriceBar, len(want))
	for s := range want {
		if b := CleanBars(st.Prices[s]); len(b) >= 200 {
			out[s] = b
		}
	}
	if _, ok := out[bench]; !ok {
		return nil, fmt.Errorf("benchmark %s price history unavailable for %s", bench, market)
	}
	return out, nil
}
