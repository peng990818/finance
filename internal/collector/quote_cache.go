package collector

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"finance/internal/domain"
)

func quoteCacheFile(dataDir string, market domain.Market) string {
	return filepath.Join(dataDir, fmt.Sprintf("quotes_cache_%s.json", strings.ToLower(string(market))))
}

func loadQuoteCache(dataDir string, market domain.Market) map[string]domain.QuoteSnapshot {
	out := make(map[string]domain.QuoteSnapshot)
	if strings.TrimSpace(dataDir) == "" {
		return out
	}

	// 1. Bootstrap from any legacy screened JSON snapshots if present (zero-network fallback)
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
				Valuation struct {
					CurrentPrice float64 `json:"current_price"`
					MarketCap    float64 `json:"market_cap"`
					PE           float64 `json:"pe"`
					PB           float64 `json:"pb"`
				} `json:"valuation"`
			}
			if json.Unmarshal(raw, &items) == nil {
				for _, it := range items {
					if it.Stock.Symbol != "" && it.Valuation.MarketCap > 0 {
						out[it.Stock.Symbol] = domain.QuoteSnapshot{
							Symbol:    it.Stock.Symbol,
							Price:     it.Valuation.CurrentPrice,
							MarketCap: it.Valuation.MarketCap,
							PE:        it.Valuation.PE,
							PB:        it.Valuation.PB,
							Source:    "local-bootstrap-cache",
						}
					}
				}
			}
		}
	}

	// 2. Overwrite with dedicated quotes_cache_{market}.json when available
	cachePath := quoteCacheFile(dataDir, market)
	if raw, err := os.ReadFile(cachePath); err == nil {
		var saved map[string]domain.QuoteSnapshot
		if json.Unmarshal(raw, &saved) == nil {
			for k, v := range saved {
				if v.MarketCap > 0 || v.Price > 0 {
					out[k] = v
				}
			}
		}
	}
	return out
}

func saveQuoteCache(dataDir string, market domain.Market, quotes map[string]domain.QuoteSnapshot) error {
	if strings.TrimSpace(dataDir) == "" || len(quotes) == 0 {
		return nil
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return err
	}
	cachePath := quoteCacheFile(dataDir, market)
	raw, err := json.MarshalIndent(quotes, "", "  ")
	if err != nil {
		return err
	}
	tmp := cachePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, cachePath)
}
