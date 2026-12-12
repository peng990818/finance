package collector

import (
	"context"
	"fmt"
	"strings"
	"time"

	"finance/internal/domain"
)

// MockCollector is an in-memory MarketCollector implementing all 6 data modules for unit tests.
type MockCollector struct {
	market    domain.Market
	name      string
	companies []domain.CompanyRecord
	years     []int
}

// NewMockCollector builds an in-memory collector from synthetic or fixture companies.
func NewMockCollector(market domain.Market, companies []domain.CompanyRecord, years []int) *MockCollector {
	return &MockCollector{
		market:    market,
		name:      fmt.Sprintf("MockCollector(%s)", market),
		companies: companies,
		years:     years,
	}
}

func (m *MockCollector) Market() domain.Market { return m.market }
func (m *MockCollector) Name() string          { return m.name }

func (m *MockCollector) find(symbol string) (domain.CompanyRecord, error) {
	target := strings.ToUpper(strings.TrimSpace(symbol))
	for _, c := range m.companies {
		if strings.ToUpper(c.Stock.Symbol) == target {
			return c, nil
		}
	}
	return domain.CompanyRecord{}, fmt.Errorf("symbol %s not found in mock collector", symbol)
}

func (m *MockCollector) FetchIncomeStatement(_ context.Context, symbol string) ([]DatedIncomeStatement, error) {
	c, err := m.find(symbol)
	if err != nil {
		return nil, err
	}
	inc, _, _ := splitStatements(c.Reports)
	return inc, nil
}

func (m *MockCollector) FetchBalanceSheet(_ context.Context, symbol string) ([]DatedBalanceSheet, error) {
	c, err := m.find(symbol)
	if err != nil {
		return nil, err
	}
	_, bal, _ := splitStatements(c.Reports)
	return bal, nil
}

func (m *MockCollector) FetchCashFlowStatement(_ context.Context, symbol string) ([]DatedCashFlowStatement, error) {
	c, err := m.find(symbol)
	if err != nil {
		return nil, err
	}
	_, _, cf := splitStatements(c.Reports)
	return cf, nil
}

func (m *MockCollector) FetchDividendBuybackRecords(_ context.Context, symbol string) ([]domain.DividendBuybackRecord, error) {
	c, err := m.find(symbol)
	if err != nil {
		return nil, err
	}
	return ExtractDividendBuybackHistory(c.Reports), nil
}

func (m *MockCollector) FetchCompanyRecord(_ context.Context, symbol string) (domain.CompanyRecord, error) {
	c, err := m.find(symbol)
	if err != nil {
		return domain.CompanyRecord{}, err
	}
	c.DividendsHistory = ExtractDividendBuybackHistory(c.Reports)
	return c, nil
}

func (m *MockCollector) SyncAnnualDataset(_ context.Context, year int, outDir string) (domain.MarketDatasetSummary, error) {
	return domain.MarketDatasetSummary{
		Market:               m.market,
		FiscalYear:           year,
		Source:               m.name,
		DownloadedAt:         time.Now().UTC(),
		TotalMatchedStocks:   len(m.companies),
		CompleteReportsCount: len(m.companies),
		JSONPath:             outDir,
	}, nil
}

func (m *MockCollector) LoadLocalCompanies(_ string) ([]domain.CompanyRecord, []int, error) {
	out := make([]domain.CompanyRecord, len(m.companies))
	for i, c := range m.companies {
		c.DividendsHistory = ExtractDividendBuybackHistory(c.Reports)
		out[i] = c
	}
	return out, m.years, nil
}

func (m *MockCollector) FetchQuotes(_ context.Context, companies []domain.CompanyRecord, _ string, _ bool, _ int) (map[string]domain.QuoteSnapshot, error) {
	out := make(map[string]domain.QuoteSnapshot)
	for _, c := range companies {
		if c.Quote != nil {
			out[c.Stock.Symbol] = *c.Quote
		}
	}
	return out, nil
}

func (m *MockCollector) FetchPriceActions(_ context.Context, symbols []string, _ string, _ bool, _ int) (map[string]domain.PriceActionInfo, error) {
	out := make(map[string]domain.PriceActionInfo)
	for _, sym := range symbols {
		if c, err := m.find(sym); err == nil && c.PriceInfo != nil {
			out[sym] = *c.PriceInfo
		}
	}
	return out, nil
}

func (m *MockCollector) EnrichCompanyProfile(_ context.Context, stock domain.Stock, _ string, _ bool) domain.Stock {
	return stock
}
