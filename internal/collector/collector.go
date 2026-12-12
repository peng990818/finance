package collector

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"finance/internal/datasource"
	"finance/internal/domain"
)

// DatedIncomeStatement pairs fiscal period metadata with an Income Statement (利润表).
type DatedIncomeStatement struct {
	FiscalYear int                    `json:"fiscal_year"`
	PeriodEnd  time.Time              `json:"period_end"`
	FilingDate time.Time              `json:"filing_date,omitempty"`
	PeriodType string                 `json:"period_type"`
	Statement  domain.IncomeStatement `json:"income_statement"`
}

// DatedBalanceSheet pairs fiscal period metadata with a Balance Sheet (资产负债表).
type DatedBalanceSheet struct {
	FiscalYear int                 `json:"fiscal_year"`
	PeriodEnd  time.Time           `json:"period_end"`
	FilingDate time.Time           `json:"filing_date,omitempty"`
	PeriodType string              `json:"period_type"`
	Statement  domain.BalanceSheet `json:"balance_sheet"`
}

// DatedCashFlowStatement pairs fiscal period metadata with a Cash Flow Statement (现金流量表).
type DatedCashFlowStatement struct {
	FiscalYear int                      `json:"fiscal_year"`
	PeriodEnd  time.Time                `json:"period_end"`
	FilingDate time.Time                `json:"filing_date,omitempty"`
	PeriodType string                   `json:"period_type"`
	Statement  domain.CashFlowStatement `json:"cash_flow_statement"`
}

// MarketCollector defines the unified Go interface for Stage 1 (数据收集：A股/美股/...).
// Every market implements its own acquisition contract covering all 6 data modules:
//  1. 利润表 (IncomeStatement)
//  2. 资产负债表 (BalanceSheet)
//  3. 现金流量表 (CashFlowStatement)
//  4. 行情估值快照 (QuoteSnapshot)
//  5. 分红回购记录 (DividendBuybackRecord)
//  6. 股价相关信息 (PriceActionInfo)
type MarketCollector interface {
	Market() domain.Market
	Name() string

	// Three Core Financial Statements:
	FetchIncomeStatement(ctx context.Context, symbol string) ([]DatedIncomeStatement, error)
	FetchBalanceSheet(ctx context.Context, symbol string) ([]DatedBalanceSheet, error)
	FetchCashFlowStatement(ctx context.Context, symbol string) ([]DatedCashFlowStatement, error)

	// Dividends & Buybacks, Valuation Snapshot, and Price Action Info:
	FetchDividendBuybackRecords(ctx context.Context, symbol string) ([]domain.DividendBuybackRecord, error)
	FetchQuotes(ctx context.Context, companies []domain.CompanyRecord, dataDir string, offline bool, concurrency int) (map[string]domain.QuoteSnapshot, error)
	FetchPriceActions(ctx context.Context, symbols []string, dataDir string, offline bool, concurrency int) (map[string]domain.PriceActionInfo, error)

	// Company profile enrichment (e.g. main business description, controller, SIC industry) for LLM deep analysis:
	EnrichCompanyProfile(ctx context.Context, stock domain.Stock, dataDir string, offline bool) domain.Stock

	// Full single-company bundle & market-wide annual sync/load:
	FetchCompanyRecord(ctx context.Context, symbol string) (domain.CompanyRecord, error)
	SyncAnnualDataset(ctx context.Context, year int, outDir string) (domain.MarketDatasetSummary, error)
	LoadLocalCompanies(dataDir string) ([]domain.CompanyRecord, []int, error)
}

// Registry manages all registered MarketCollector implementations by market code.
type Registry struct {
	mu         sync.RWMutex
	collectors map[domain.Market]MarketCollector
}

// NewRegistry creates an empty collector registry.
func NewRegistry() *Registry {
	return &Registry{
		collectors: make(map[domain.Market]MarketCollector),
	}
}

// NewDefaultRegistry creates a collector registry pre-registered with CN (A-share) and US collectors.
func NewDefaultRegistry(secUserAgent string) *Registry {
	reg := NewRegistry()
	reg.Register(NewCNCollector())
	reg.Register(NewUSCollector(secUserAgent))
	return reg
}

// Register adds or replaces a MarketCollector implementation.
func (r *Registry) Register(c MarketCollector) {
	if c == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.collectors[c.Market()] = c
}

// Get retrieves the collector for a specific market (case-insensitive).
func (r *Registry) Get(market domain.Market) (MarketCollector, error) {
	norm := domain.Market(strings.ToUpper(strings.TrimSpace(string(market))))
	r.mu.RLock()
	c, ok := r.collectors[norm]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("no MarketCollector registered for market %q (available: %v)", norm, r.Markets())
	}
	return c, nil
}

// ForSymbol detects the stock's market from its ticker symbol and returns the corresponding MarketCollector.
func (r *Registry) ForSymbol(symbol string) (MarketCollector, error) {
	m := datasource.DetectMarket(symbol)
	return r.Get(m)
}

// Markets returns all registered markets in deterministic sorted order.
func (r *Registry) Markets() []domain.Market {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]domain.Market, 0, len(r.collectors))
	for m := range r.collectors {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i] < out[j]
	})
	return out
}

func splitStatements(reports []domain.FinancialReport) ([]DatedIncomeStatement, []DatedBalanceSheet, []DatedCashFlowStatement) {
	inc := make([]DatedIncomeStatement, 0, len(reports))
	bal := make([]DatedBalanceSheet, 0, len(reports))
	cf := make([]DatedCashFlowStatement, 0, len(reports))
	for _, r := range reports {
		inc = append(inc, DatedIncomeStatement{
			FiscalYear: r.FiscalYear,
			PeriodEnd:  r.PeriodEnd,
			FilingDate: r.FilingDate,
			PeriodType: r.PeriodType,
			Statement:  r.IncomeStatement,
		})
		bal = append(bal, DatedBalanceSheet{
			FiscalYear: r.FiscalYear,
			PeriodEnd:  r.PeriodEnd,
			FilingDate: r.FilingDate,
			PeriodType: r.PeriodType,
			Statement:  r.BalanceSheet,
		})
		cf = append(cf, DatedCashFlowStatement{
			FiscalYear: r.FiscalYear,
			PeriodEnd:  r.PeriodEnd,
			FilingDate: r.FilingDate,
			PeriodType: r.PeriodType,
			Statement:  r.CashFlowStatement,
		})
	}
	return inc, bal, cf
}

func dedupAndSortReports(reports []domain.FinancialReport) []domain.FinancialReport {
	if len(reports) == 0 {
		return nil
	}
	sort.Slice(reports, func(i, j int) bool {
		if reports[i].FiscalYear != reports[j].FiscalYear {
			return reports[i].FiscalYear < reports[j].FiscalYear
		}
		return reports[i].PeriodEnd.Before(reports[j].PeriodEnd)
	})
	dedup := make([]domain.FinancialReport, 0, len(reports))
	for _, r := range reports {
		if len(dedup) > 0 && dedup[len(dedup)-1].FiscalYear == r.FiscalYear && dedup[len(dedup)-1].PeriodType == r.PeriodType {
			dedup[len(dedup)-1] = r
			continue
		}
		dedup = append(dedup, r)
	}
	return dedup
}
