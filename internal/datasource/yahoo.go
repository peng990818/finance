package datasource

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"finance/internal/domain"
)

// StockSplit represents a corporate share split or reverse split event.
type StockSplit struct {
	Date        time.Time `json:"date"`
	Numerator   float64   `json:"numerator"`
	Denominator float64   `json:"denominator"`
	Ratio       string    `json:"ratio"`
}

// Factor returns the share-count multiplier (e.g. 10.0 for a 10:1 forward split, 0.1 for 1:10 reverse split).
func (s StockSplit) Factor() float64 {
	if s.Numerator <= 0 || s.Denominator <= 0 {
		return 1.0
	}
	return s.Numerator / s.Denominator
}

// YahooFinanceClient fetches historical daily OHLCV bars and split events from Yahoo Finance's public chart endpoint.
type YahooFinanceClient struct {
	httpClient *http.Client
	limiter    *RateLimiter
}

// NewYahooFinanceClient constructs a Yahoo Finance HTTP client with rate limiting & retry.
func NewYahooFinanceClient() *YahooFinanceClient {
	return &YahooFinanceClient{
		httpClient: NewHTTPClient(35 * time.Second),
		limiter:    NewRateLimiter(120 * time.Millisecond),
	}
}

// SetHTTPClient overrides the underlying HTTP client (useful for tests).
func (c *YahooFinanceClient) SetHTTPClient(client *http.Client) {
	if client != nil {
		c.httpClient = client
	}
}

// SetMinDelay overrides the rate-limiter delay (useful for tests).
func (c *YahooFinanceClient) SetMinDelay(d time.Duration) {
	if c.limiter != nil {
		c.limiter.SetMinDelay(d)
	}
}

type yahooChartResponse struct {
	Chart struct {
		Result []struct {
			Meta struct {
				Symbol          string  `json:"symbol"`
				Currency        string  `json:"currency"`
				RegularMarketPx float64 `json:"regularMarketPrice"`
				LongName        string  `json:"longName"`
				ShortName       string  `json:"shortName"`
			} `json:"meta"`
			Timestamp []int64 `json:"timestamp"`
			Events    struct {
				Splits map[string]struct {
					Date        int64   `json:"date"`
					Numerator   float64 `json:"numerator"`
					Denominator float64 `json:"denominator"`
					SplitRatio  string  `json:"splitRatio"`
				} `json:"splits"`
			} `json:"events"`
			Indicators struct {
				Quote []struct {
					Open   []*float64 `json:"open"`
					High   []*float64 `json:"high"`
					Low    []*float64 `json:"low"`
					Close  []*float64 `json:"close"`
					Volume []*float64 `json:"volume"`
				} `json:"quote"`
				AdjClose []struct {
					AdjClose []*float64 `json:"adjclose"`
				} `json:"adjclose"`
			} `json:"indicators"`
		} `json:"result"`
		Error *struct {
			Code        string `json:"code"`
			Description string `json:"description"`
		} `json:"error"`
	} `json:"chart"`
}

// FetchDailyPrices downloads 2 years of daily OHLCV bars for a ticker.
func (c *YahooFinanceClient) FetchDailyPrices(ctx context.Context, symbol string) ([]domain.PriceBar, error) {
	bars, _, _, err := c.fetchChart(ctx, symbol, "2y", "1d")
	return bars, err
}

// FetchDailyPricesWithSplits downloads 10 years of daily OHLCV bars and corporate split events
// so 10-year historical SEC SharesOutstanding can be accurately adjusted to match post-split prices.
func (c *YahooFinanceClient) FetchDailyPricesWithSplits(ctx context.Context, symbol string) ([]domain.PriceBar, []StockSplit, error) {
	bars, splits, _, err := c.fetchChart(ctx, symbol, "10y", "1d")
	return bars, splits, err
}

// FetchQuoteAndSplits10Y downloads 10-year monthly bars + split events (lightweight ~15KB payload)
// and returns the latest regularMarketPrice (or latest close) along with all corporate split events.
func (c *YahooFinanceClient) FetchQuoteAndSplits10Y(ctx context.Context, symbol string) (float64, []StockSplit, error) {
	bars, splits, regPx, err := c.fetchChart(ctx, symbol, "10y", "1mo")
	if err != nil {
		return 0, nil, err
	}
	if regPx <= 0 && len(bars) > 0 {
		regPx = bars[len(bars)-1].Close
	}
	if regPx <= 0 {
		return 0, nil, fmt.Errorf("empty price for %s", symbol)
	}
	return regPx, splits, nil
}

func (c *YahooFinanceClient) fetchChart(ctx context.Context, symbol, rangeParam, interval string) ([]domain.PriceBar, []StockSplit, float64, error) {
	yahooSym := toYahooSymbol(symbol)
	endpoint := fmt.Sprintf(
		"https://query1.finance.yahoo.com/v8/finance/chart/%s?range=%s&interval=%s&events=splits",
		url.PathEscape(yahooSym),
		url.QueryEscape(rangeParam),
		url.QueryEscape(interval),
	)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, nil, 0, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; FinanceValueRadar/1.0)")
	req.Header.Set("Accept", "application/json")

	resp, err := DoWithRetry(ctx, c.httpClient, c.limiter, req, 3)
	if err != nil {
		return nil, nil, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, nil, 0, fmt.Errorf("Yahoo Finance HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed yahooChartResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, nil, 0, fmt.Errorf("decode Yahoo Finance response: %w", err)
	}
	if parsed.Chart.Error != nil {
		return nil, nil, 0, fmt.Errorf("Yahoo Finance error %s: %s", parsed.Chart.Error.Code, parsed.Chart.Error.Description)
	}
	if len(parsed.Chart.Result) == 0 {
		return nil, nil, 0, fmt.Errorf("no Yahoo Finance chart result for %s", symbol)
	}

	res := parsed.Chart.Result[0]
	if len(res.Indicators.Quote) == 0 {
		return nil, nil, 0, fmt.Errorf("no quote series for %s", symbol)
	}
	q := res.Indicators.Quote[0]
	var adj []float64
	if len(res.Indicators.AdjClose) > 0 {
		rawAdj := res.Indicators.AdjClose[0].AdjClose
		adj = make([]float64, len(rawAdj))
		for i, ptr := range rawAdj {
			if ptr != nil && *ptr > 0 {
				adj[i] = *ptr
			}
		}
	}
	n := len(res.Timestamp)
	bars := make([]domain.PriceBar, 0, n)

	for i := 0; i < n; i++ {
		if i >= len(q.Close) || q.Close[i] == nil || *q.Close[i] <= 0 {
			continue
		}
		closePx := *q.Close[i]
		adjPx := 0.0
		if i < len(adj) && adj[i] > 0 {
			adjPx = adj[i]
		}
		openPx := closePx
		if i < len(q.Open) && q.Open[i] != nil && *q.Open[i] > 0 {
			openPx = *q.Open[i]
		}
		highPx := closePx
		if i < len(q.High) && q.High[i] != nil && *q.High[i] > 0 {
			highPx = *q.High[i]
		}
		lowPx := closePx
		if i < len(q.Low) && q.Low[i] != nil && *q.Low[i] > 0 {
			lowPx = *q.Low[i]
		}
		vol := 0.0
		if i < len(q.Volume) && q.Volume[i] != nil {
			vol = *q.Volume[i]
		}
		bars = append(bars, domain.PriceBar{
			Date:     time.Unix(res.Timestamp[i], 0).UTC(),
			Open:     openPx,
			High:     highPx,
			Low:      lowPx,
			Close:    closePx,
			AdjClose: adjPx,
			Volume:   vol,
		})
	}

	if len(bars) == 0 {
		return nil, nil, 0, fmt.Errorf("empty price history for %s", symbol)
	}

	splits := make([]StockSplit, 0, len(res.Events.Splits))
	for _, sp := range res.Events.Splits {
		if sp.Numerator > 0 && sp.Denominator > 0 {
			splits = append(splits, StockSplit{
				Date:        time.Unix(sp.Date, 0).UTC(),
				Numerator:   sp.Numerator,
				Denominator: sp.Denominator,
				Ratio:       sp.SplitRatio,
			})
		}
	}
	sort.Slice(splits, func(i, j int) bool {
		return splits[i].Date.Before(splits[j].Date)
	})

	return bars, splits, res.Meta.RegularMarketPx, nil
}

// AdjustReportsForSplits scales historical SharesOutstanding for any stock splits occurring
// after each report's PeriodEnd so per-share valuation metrics align with split-adjusted market prices.
// It also detects if comparative-period SEC rows were already retrospectively restated for a split,
// preventing double-multiplying historical share counts.
func AdjustReportsForSplits(reports []domain.FinancialReport, splits []StockSplit) ([]domain.FinancialReport, int) {
	adjusted := make([]domain.FinancialReport, len(reports))
	copy(adjusted, reports)
	if len(splits) == 0 || len(adjusted) == 0 {
		return adjusted, 0
	}

	// Find the latest report's share count as a reference anchor for post-split scale
	latestEnd := adjusted[0].PeriodEnd
	latestShares := adjusted[0].SharesOutstanding
	for _, r := range adjusted {
		if r.SharesOutstanding > 0 && r.PeriodEnd.After(latestEnd) {
			latestEnd = r.PeriodEnd
			latestShares = r.SharesOutstanding
		}
	}

	appliedCount := 0
	for i := range adjusted {
		if adjusted[i].SharesOutstanding <= 0 || adjusted[i].PeriodEnd.IsZero() {
			continue
		}
		factor := 1.0
		for _, sp := range splits {
			if sp.Date.After(adjusted[i].PeriodEnd) {
				f := sp.Factor()
				if f == 1.0 {
					continue
				}
				// Guard against double-adjustment: if a post-split reference report exists (latestEnd >= sp.Date)
				// and adjusted[i].SharesOutstanding is already within +/- 35% of latestShares despite a >= 1.8x split
				// (or <= 0.55x reverse split), the historical filing row was already retrospectively restated by SEC XBRL.
				if latestShares > 0 && !latestEnd.Before(sp.Date) && (f >= 1.8 || f <= 0.55) {
					ratioToLatest := latestShares / (adjusted[i].SharesOutstanding * factor)
					if math.Abs(math.Log(ratioToLatest)) < 0.35 {
						// Already restated on post-split basis; skip this split factor
						continue
					}
				}
				factor *= f
			}
		}
		if factor != 1.0 {
			adjusted[i].SharesOutstanding *= factor
			appliedCount++
		}
	}
	return adjusted, appliedCount
}

func toYahooSymbol(symbol string) string {
	upper := strings.ToUpper(strings.TrimSpace(symbol))
	if strings.HasSuffix(upper, ".SH") {
		return strings.TrimSuffix(upper, ".SH") + ".SS"
	}
	return upper
}
