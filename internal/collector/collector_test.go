package collector_test

import (
	"context"
	"testing"
	"time"

	"finance/internal/collector"
	"finance/internal/domain"
)

func TestMarketCollectorInterfaceAndRegistry(t *testing.T) {
	now := time.Date(2025, 12, 31, 0, 0, 0, 0, time.UTC)
	sample := []domain.CompanyRecord{
		{
			Stock: domain.Stock{
				Symbol:   "600519.SH",
				Name:     "贵州茅台",
				Market:   domain.MarketCN,
				Industry: "白酒Ⅱ",
				Currency: "CNY",
			},
			Reports: []domain.FinancialReport{
				{
					FiscalYear:        2025,
					PeriodEnd:         now,
					PeriodType:        "FY",
					IncomeStatement:   domain.IncomeStatement{Revenue: 170e9, GrossProfit: 156e9, NetIncome: 85e9, DeductNetIncome: 85e9},
					CashFlowStatement: domain.CashFlowStatement{OperatingCashFlow: 90e9, CapitalExpenditure: 4e9, FreeCashFlow: 86e9, DividendsPaid: 62e9},
					BalanceSheet:      domain.BalanceSheet{HasBalanceSheet: true, TotalAssets: 290e9, ShareholdersEquity: 230e9, SharesOutstanding: 1.256e9},
				},
			},
		},
	}

	reg := collector.NewRegistry()
	mockCN := collector.NewMockCollector(domain.MarketCN, sample, []int{2025})
	reg.Register(mockCN)

	mc, err := reg.ForSymbol("600519.SH")
	if err != nil {
		t.Fatalf("expected CN collector, got error: %v", err)
	}
	if mc.Market() != domain.MarketCN {
		t.Fatalf("expected market CN, got %s", mc.Market())
	}

	ctx := context.Background()
	inc, err := mc.FetchIncomeStatement(ctx, "600519.SH")
	if err != nil || len(inc) != 1 || inc[0].Statement.Revenue != 170e9 {
		t.Fatalf("unexpected income statement: %+v, err=%v", inc, err)
	}

	bal, err := mc.FetchBalanceSheet(ctx, "600519.SH")
	if err != nil || len(bal) != 1 || bal[0].Statement.TotalAssets != 290e9 {
		t.Fatalf("unexpected balance sheet: %+v, err=%v", bal, err)
	}

	cf, err := mc.FetchCashFlowStatement(ctx, "600519.SH")
	if err != nil || len(cf) != 1 || cf[0].Statement.OperatingCashFlow != 90e9 {
		t.Fatalf("unexpected cash flow statement: %+v, err=%v", cf, err)
	}
}
