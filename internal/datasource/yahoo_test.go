package datasource_test

import (
	"testing"
	"time"

	"finance/internal/datasource"
	"finance/internal/domain"
)

func TestAdjustReportsForSplits(t *testing.T) {
	reports := []domain.FinancialReport{
		{
			FiscalYear:   2023,
			PeriodEnd:    time.Date(2023, 12, 31, 0, 0, 0, 0, time.UTC),
			BalanceSheet: domain.BalanceSheet{SharesOutstanding: 100_000_000},
		},
		{
			FiscalYear:   2024,
			PeriodEnd:    time.Date(2024, 12, 31, 0, 0, 0, 0, time.UTC),
			BalanceSheet: domain.BalanceSheet{SharesOutstanding: 100_000_000},
		},
		{
			FiscalYear:   2025,
			PeriodEnd:    time.Date(2025, 12, 31, 0, 0, 0, 0, time.UTC),
			BalanceSheet: domain.BalanceSheet{SharesOutstanding: 1_000_000_000}, // Already reflects 2025-06-01 10:1 split
		},
	}

	splits := []datasource.StockSplit{
		{
			Date:        time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC),
			Numerator:   10,
			Denominator: 1,
			Ratio:       "10:1",
		},
	}

	adjusted, applied := datasource.AdjustReportsForSplits(reports, splits)
	if applied != 2 {
		t.Fatalf("expected 2 reports adjusted (FY2023 & FY2024), got %d", applied)
	}
	if adjusted[0].SharesOutstanding != 1_000_000_000 {
		t.Errorf("FY2023 shares expected 1e9, got %.0f", adjusted[0].SharesOutstanding)
	}
	if adjusted[1].SharesOutstanding != 1_000_000_000 {
		t.Errorf("FY2024 shares expected 1e9, got %.0f", adjusted[1].SharesOutstanding)
	}
	if adjusted[2].SharesOutstanding != 1_000_000_000 {
		t.Errorf("FY2025 shares should remain 1e9 (split was before PeriodEnd), got %.0f", adjusted[2].SharesOutstanding)
	}
}
