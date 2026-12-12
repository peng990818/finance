package collector

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"finance/internal/datasource"
	"finance/internal/domain"
)

// CNCollector implements MarketCollector for China A-shares (沪深A股) via Eastmoney public endpoints.
type CNCollector struct {
	client *datasource.EastmoneyClient
	bulk   *datasource.EastmoneyBulkDownloader
	yahoo  *datasource.YahooFinanceClient
}

// NewCNCollector creates a China A-share six-dimension data collector.
func NewCNCollector() *CNCollector {
	return &CNCollector{
		client: datasource.NewEastmoneyClient(),
		bulk:   datasource.NewEastmoneyBulkDownloader(),
		yahoo:  datasource.NewYahooFinanceClient(),
	}
}

// fetchBars tries Eastmoney K-lines first and falls back to Yahoo Finance (.SS/.SZ) on failure.
func (c *CNCollector) fetchBars(ctx context.Context, sym string) []domain.PriceBar {
	if _, bars, err := c.client.FetchDailyPrices(ctx, sym); err == nil && len(bars) > 0 {
		return bars
	}
	if bars, _, err := c.yahoo.FetchDailyPricesWithSplits(ctx, sym); err == nil && len(bars) > 0 {
		return bars
	}
	return nil
}

func (c *CNCollector) Market() domain.Market {
	return domain.MarketCN
}

func (c *CNCollector) Name() string {
	return "Eastmoney A-Share Six-Dimension Collector"
}

func (c *CNCollector) FetchIncomeStatement(ctx context.Context, symbol string) ([]DatedIncomeStatement, error) {
	_, reports, err := c.client.FetchAnnualReports(ctx, datasource.NormalizeSymbol(symbol))
	if err != nil {
		return nil, err
	}
	inc, _, _ := splitStatements(reports)
	return inc, nil
}

func (c *CNCollector) FetchBalanceSheet(ctx context.Context, symbol string) ([]DatedBalanceSheet, error) {
	_, reports, err := c.client.FetchAnnualReports(ctx, datasource.NormalizeSymbol(symbol))
	if err != nil {
		return nil, err
	}
	_, bal, _ := splitStatements(reports)
	return bal, nil
}

func (c *CNCollector) FetchCashFlowStatement(ctx context.Context, symbol string) ([]DatedCashFlowStatement, error) {
	_, reports, err := c.client.FetchAnnualReports(ctx, datasource.NormalizeSymbol(symbol))
	if err != nil {
		return nil, err
	}
	_, _, cf := splitStatements(reports)
	return cf, nil
}

func (c *CNCollector) FetchDividendBuybackRecords(ctx context.Context, symbol string) ([]domain.DividendBuybackRecord, error) {
	_, reports, err := c.client.FetchAnnualReports(ctx, datasource.NormalizeSymbol(symbol))
	if err != nil {
		return nil, err
	}
	return ExtractDividendBuybackHistory(reports), nil
}

func (c *CNCollector) FetchCompanyRecord(ctx context.Context, symbol string) (domain.CompanyRecord, error) {
	norm := datasource.NormalizeSymbol(symbol)
	stock, reports, err := c.client.FetchAnnualReports(ctx, norm)
	if err != nil {
		return domain.CompanyRecord{}, err
	}
	sorted := dedupAndSortReports(reports)
	rec := domain.CompanyRecord{
		Stock:            stock,
		Reports:          sorted,
		DividendsHistory: ExtractDividendBuybackHistory(sorted),
	}
	if q, qErr := c.client.FetchQuoteSnapshot(ctx, norm); qErr == nil && q.CurrentPrice > 0 {
		if q.Name != "" {
			rec.Stock.Name = q.Name
		}
		rec.Quote = &domain.QuoteSnapshot{
			Symbol:    norm,
			Price:     q.CurrentPrice,
			MarketCap: q.TotalMktCap,
			PE:        q.PE,
			PB:        q.PB,
			Source:    "eastmoney-live",
			UpdatedAt: time.Now().UTC(),
		}
	}
	if bars := c.fetchBars(ctx, norm); len(bars) > 0 {
		rec.PriceInfo = ComputePriceActionInfo(bars)
	}
	return rec, nil
}

func (c *CNCollector) SyncAnnualDataset(ctx context.Context, year int, outDir string) (domain.MarketDatasetSummary, error) {
	ds, err := c.bulk.DownloadAllCNAnnual(ctx, year)
	if err != nil {
		return domain.MarketDatasetSummary{}, err
	}
	jsonPath, csvPath, err := datasource.SaveCNDataset(ds, outDir)
	if err != nil {
		return domain.MarketDatasetSummary{}, err
	}
	return domain.MarketDatasetSummary{
		Market:               domain.MarketCN,
		FiscalYear:           ds.FiscalYear,
		Source:               ds.Source,
		DownloadedAt:         ds.DownloadedAt,
		TotalMatchedStocks:   ds.TotalMatchedStocks,
		CompleteReportsCount: ds.CompleteReportsCount,
		JSONPath:             jsonPath,
		CSVPath:              csvPath,
	}, nil
}

func (c *CNCollector) LoadLocalCompanies(dataDir string) ([]domain.CompanyRecord, []int, error) {
	pattern := filepath.Join(dataDir, "cn_financials_*.json")
	files, err := filepath.Glob(pattern)
	if err != nil {
		return nil, nil, err
	}
	if len(files) == 0 {
		return nil, nil, fmt.Errorf("no local CN statement files found matching %s (run `sync -market cn` first)", pattern)
	}
	sort.Strings(files)

	bySymbol := make(map[string]*domain.CompanyRecord, 5500)
	var years []int

	for _, fp := range files {
		ds, lErr := datasource.LoadCNDataset(fp)
		if lErr != nil {
			return nil, nil, fmt.Errorf("load %s: %w", fp, lErr)
		}
		years = append(years, ds.FiscalYear)
		for _, rec := range ds.Records {
			comp, exists := bySymbol[rec.Stock.Symbol]
			if !exists {
				comp = &domain.CompanyRecord{Stock: rec.Stock}
				bySymbol[rec.Stock.Symbol] = comp
			}
			comp.Stock = rec.Stock
			comp.Reports = append(comp.Reports, rec.Report)
		}
	}
	sort.Ints(years)

	orgCache := datasource.NewCNOrgCache(filepath.Join(dataDir, "cn_org_cache.json"))
	companies := make([]domain.CompanyRecord, 0, len(bySymbol))
	for _, comp := range bySymbol {
		comp.Reports = dedupAndSortReports(comp.Reports)
		comp.DividendsHistory = ExtractDividendBuybackHistory(comp.Reports)
		if info, ok := orgCache.LookupCached(comp.Stock.Symbol); ok {
			comp.Stock.Ownership = info.Ownership
			soe := info.IsSOE
			comp.Stock.IsSOE = &soe
			comp.Stock.ActualController = info.ActualController
			if info.MainBusiness != "" {
				comp.Stock.MainBusiness = info.MainBusiness
			}
		}
		companies = append(companies, *comp)
	}
	sort.Slice(companies, func(i, j int) bool {
		return companies[i].Stock.Symbol < companies[j].Stock.Symbol
	})
	return companies, years, nil
}

func (c *CNCollector) FetchQuotes(
	ctx context.Context,
	companies []domain.CompanyRecord,
	dataDir string,
	offline bool,
	concurrency int,
) (map[string]domain.QuoteSnapshot, error) {
	cached := loadQuoteCache(dataDir, domain.MarketCN)
	out := make(map[string]domain.QuoteSnapshot, len(companies))

	if offline {
		for _, comp := range companies {
			if q, ok := cached[comp.Stock.Symbol]; ok {
				out[comp.Stock.Symbol] = q
			}
		}
		return out, nil
	}

	if concurrency <= 0 {
		concurrency = 6
	}
	sem := make(chan struct{}, concurrency)
	var mu sync.Mutex
	var wg sync.WaitGroup
	now := time.Now().UTC()

	for _, comp := range companies {
		comp := comp
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}

			snap, err := c.client.FetchQuoteSnapshot(ctx, comp.Stock.Symbol)
			if err != nil || snap.CurrentPrice <= 0 || snap.TotalMktCap <= 0 {
				if fallback, ok := cached[comp.Stock.Symbol]; ok {
					mu.Lock()
					out[comp.Stock.Symbol] = fallback
					mu.Unlock()
				}
				return
			}
			q := domain.QuoteSnapshot{
				Symbol:    comp.Stock.Symbol,
				Price:     snap.CurrentPrice,
				MarketCap: snap.TotalMktCap,
				PE:        snap.PE,
				PB:        snap.PB,
				Source:    "eastmoney-live",
				UpdatedAt: now,
			}
			mu.Lock()
			out[comp.Stock.Symbol] = q
			cached[comp.Stock.Symbol] = q
			mu.Unlock()
		}()
	}
	wg.Wait()

	_ = saveQuoteCache(dataDir, domain.MarketCN, cached)
	return out, nil
}

func (c *CNCollector) FetchPriceActions(
	ctx context.Context,
	symbols []string,
	dataDir string,
	offline bool,
	concurrency int,
) (map[string]domain.PriceActionInfo, error) {
	cached := loadPriceInfoCache(dataDir, domain.MarketCN)
	out := make(map[string]domain.PriceActionInfo, len(symbols))

	if offline {
		for _, sym := range symbols {
			if pi, ok := cached[sym]; ok {
				out[sym] = pi
			}
		}
		return out, nil
	}

	if concurrency <= 0 {
		concurrency = 4
	}
	sem := make(chan struct{}, concurrency)
	var mu sync.Mutex
	var wg sync.WaitGroup

	for _, sym := range symbols {
		sym := sym
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			bars := c.fetchBars(ctx, sym)
			if len(bars) > 0 {
				if pi := ComputePriceActionInfo(bars); pi != nil {
					mu.Lock()
					out[sym] = *pi
					cached[sym] = *pi
					mu.Unlock()
					return
				}
			}
			if fallback, ok := cached[sym]; ok {
				mu.Lock()
				out[sym] = fallback
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	savePriceInfoCache(dataDir, domain.MarketCN, cached)
	return out, nil
}

func (c *CNCollector) EnrichCompanyProfile(ctx context.Context, stock domain.Stock, dataDir string, offline bool) domain.Stock {
	orgCache := datasource.NewCNOrgCache(filepath.Join(dataDir, "cn_org_cache.json"))
	var info datasource.CNOrgInfo
	var ok bool
	if offline {
		info, ok = orgCache.LookupCached(stock.Symbol)
	} else {
		info, ok = orgCache.Lookup(ctx, stock.Symbol)
		_ = orgCache.Save()
	}
	if ok {
		stock.Ownership = info.Ownership
		soe := info.IsSOE
		stock.IsSOE = &soe
		stock.ActualController = info.ActualController
		if info.MainBusiness != "" {
			stock.MainBusiness = info.MainBusiness
		}
	}
	return stock
}
