package datasource

import (
	"strings"

	"finance/internal/domain"
)

// DetectMarket infers the exchange market from a ticker symbol.
// Examples: "600519.SH", "000858.SZ" -> CN; "0700.HK" -> HK; "AAPL", "GOOGL" -> US.
func DetectMarket(symbol string) domain.Market {
	upper := strings.ToUpper(strings.TrimSpace(symbol))
	switch {
	case strings.HasSuffix(upper, ".SH") || strings.HasSuffix(upper, ".SZ") || strings.HasSuffix(upper, ".SS") || strings.HasSuffix(upper, ".BJ"):
		return domain.MarketCN
	case strings.HasSuffix(upper, ".HK"):
		return domain.MarketHK
	default:
		if len(upper) == 6 && isAllDigits(upper) {
			return domain.MarketCN
		}
		return domain.MarketUS
	}
}

// NormalizeSymbol standardizes ticker formatting (e.g. "600519" -> "600519.SH", "aapl" -> "AAPL").
func NormalizeSymbol(symbol string) string {
	upper := strings.ToUpper(strings.TrimSpace(symbol))
	if strings.HasSuffix(upper, ".SS") {
		return strings.TrimSuffix(upper, ".SS") + ".SH"
	}
	if len(upper) == 6 && isAllDigits(upper) {
		if strings.HasPrefix(upper, "6") {
			return upper + ".SH"
		}
		return upper + ".SZ"
	}
	return upper
}

func isAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}
