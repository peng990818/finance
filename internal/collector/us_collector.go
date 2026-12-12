package collector

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"finance/internal/datasource"
	"finance/internal/domain"
)

// USCollector implements MarketCollector for US equities via SEC EDGAR XBRL & Yahoo Finance.
type USCollector struct {
	sec       *datasource.SECEdgarClient
	bulk      *datasource.SECBulkDownloader
	yahoo     *datasource.YahooFinanceClient
	userAgent string
}

// NewUSCollector creates a US six-dimension market data collector.
func NewUSCollector(secUserAgent string) *USCollector {
	if strings.TrimSpace(secUserAgent) == "" {
		secUserAgent = "FinanceScreener/3.0 (research@example.com)"
	}
	return &USCollector{
		sec:       datasource.NewSECEdgarClient(secUserAgent),
		bulk:      datasource.NewSECBulkDownloader(secUserAgent),
		yahoo:     datasource.NewYahooFinanceClient(),
		userAgent: secUserAgent,
	}
}

func (c *USCollector) Market() domain.Market {
	return domain.MarketUS
}

func (c *USCollector) Name() string {
	return "SEC EDGAR XBRL & Yahoo Six-Dimension Collector"
}

func (c *USCollector) FetchIncomeStatement(ctx context.Context, symbol string) ([]DatedIncomeStatement, error) {
	_, reports, err := c.sec.FetchAnnualReports(ctx, datasource.NormalizeSymbol(symbol))
	if err != nil {
		return nil, err
	}
	inc, _, _ := splitStatements(reports)
	return inc, nil
}

func (c *USCollector) FetchBalanceSheet(ctx context.Context, symbol string) ([]DatedBalanceSheet, error) {
	_, reports, err := c.sec.FetchAnnualReports(ctx, datasource.NormalizeSymbol(symbol))
	if err != nil {
		return nil, err
	}
	_, bal, _ := splitStatements(reports)
	return bal, nil
}

func (c *USCollector) FetchCashFlowStatement(ctx context.Context, symbol string) ([]DatedCashFlowStatement, error) {
	_, reports, err := c.sec.FetchAnnualReports(ctx, datasource.NormalizeSymbol(symbol))
	if err != nil {
		return nil, err
	}
	_, _, cf := splitStatements(reports)
	return cf, nil
}

func (c *USCollector) FetchDividendBuybackRecords(ctx context.Context, symbol string) ([]domain.DividendBuybackRecord, error) {
	_, reports, err := c.sec.FetchAnnualReports(ctx, datasource.NormalizeSymbol(symbol))
	if err != nil {
		return nil, err
	}
	return ExtractDividendBuybackHistory(reports), nil
}

func (c *USCollector) FetchCompanyRecord(ctx context.Context, symbol string) (domain.CompanyRecord, error) {
	norm := datasource.NormalizeSymbol(symbol)
	stock, reports, err := c.sec.FetchAnnualReports(ctx, norm)
	if err != nil {
		return domain.CompanyRecord{}, err
	}
	prices, splits, pErr := c.yahoo.FetchDailyPricesWithSplits(ctx, norm)
	if pErr == nil && len(splits) > 0 {
		reports, _ = datasource.AdjustReportsForSplits(reports, splits)
	}
	sorted := dedupAndSortReports(reports)
	rec := domain.CompanyRecord{
		Stock:            stock,
		Reports:          sorted,
		DividendsHistory: ExtractDividendBuybackHistory(sorted),
	}
	if pErr == nil && len(prices) > 0 {
		rec.PriceInfo = ComputePriceActionInfo(prices)
		if len(sorted) > 0 {
			px := prices[len(prices)-1].Close
			latest := sorted[len(sorted)-1]
			if px > 0 && latest.SharesOutstanding > 0 {
				mktCap := px * latest.SharesOutstanding
				var pe, pb float64
				if latest.NetIncome > 0 {
					pe = mktCap / latest.NetIncome
				}
				if latest.ShareholdersEquity > 0 {
					pb = mktCap / latest.ShareholdersEquity
				}
				rec.Quote = &domain.QuoteSnapshot{
					Symbol:    norm,
					Price:     px,
					MarketCap: mktCap,
					PE:        pe,
					PB:        pb,
					Source:    "yahoo-live",
					UpdatedAt: time.Now().UTC(),
				}
			}
		}
	}
	return rec, nil
}

func (c *USCollector) SyncAnnualDataset(ctx context.Context, year int, outDir string) (domain.MarketDatasetSummary, error) {
	ds, err := c.bulk.DownloadAllUSAnnual(ctx, year)
	if err != nil {
		return domain.MarketDatasetSummary{}, err
	}
	if ds.CompleteReportsCount < 500 {
		return domain.MarketDatasetSummary{}, fmt.Errorf("US FY%d incomplete (%d complete reports < 500)", year, ds.CompleteReportsCount)
	}
	jsonPath, csvPath, err := datasource.SaveDataset(ds, outDir)
	if err != nil {
		return domain.MarketDatasetSummary{}, err
	}
	return domain.MarketDatasetSummary{
		Market:               domain.MarketUS,
		FiscalYear:           ds.FiscalYear,
		Source:               ds.Source,
		DownloadedAt:         ds.DownloadedAt,
		TotalMatchedStocks:   ds.TotalMatchedStocks,
		CompleteReportsCount: ds.CompleteReportsCount,
		JSONPath:             jsonPath,
		CSVPath:              csvPath,
	}, nil
}

func (c *USCollector) LoadLocalCompanies(dataDir string) ([]domain.CompanyRecord, []int, error) {
	pattern := filepath.Join(dataDir, "us_financials_*.json")
	files, err := filepath.Glob(pattern)
	if err != nil {
		return nil, nil, err
	}
	if len(files) == 0 {
		return nil, nil, fmt.Errorf("no local US statement files found matching %s (run `sync -market us` first)", pattern)
	}
	sort.Strings(files)

	type cikBucket struct {
		cik int
		rec domain.CompanyRecord
	}
	byCIK := make(map[int]*cikBucket, 7000)
	var years []int

	for _, fp := range files {
		ds, lErr := datasource.LoadDataset(fp)
		if lErr != nil {
			return nil, nil, fmt.Errorf("load %s: %w", fp, lErr)
		}
		years = append(years, ds.FiscalYear)
		for _, rec := range ds.Records {
			b, exists := byCIK[rec.CIK]
			if !exists {
				b = &cikBucket{
					cik: rec.CIK,
					rec: domain.CompanyRecord{Stock: rec.Stock},
				}
				byCIK[rec.CIK] = b
			}
			b.rec.Stock = rec.Stock
			b.rec.Reports = append(b.rec.Reports, rec.Report)
		}
	}
	sort.Ints(years)

	sicCache := datasource.NewSECSICCache(filepath.Join(dataDir, "sec_sic_cache.json"), c.userAgent)
	companies := make([]domain.CompanyRecord, 0, len(byCIK))
	for _, b := range byCIK {
		if b.rec.Stock.Sector == "" || b.rec.Stock.Sector == "US Equity" {
			if sec, ind, ok := sicCache.LookupCached(b.cik); ok {
				b.rec.Stock.Sector = sec
				b.rec.Stock.Industry = ind
			}
		}
		b.rec.Reports = dedupAndSortReports(b.rec.Reports)
		b.rec.DividendsHistory = ExtractDividendBuybackHistory(b.rec.Reports)
		companies = append(companies, b.rec)
	}
	sort.Slice(companies, func(i, j int) bool {
		return companies[i].Stock.Symbol < companies[j].Stock.Symbol
	})
	return companies, years, nil
}

func (c *USCollector) FetchQuotes(
	ctx context.Context,
	companies []domain.CompanyRecord,
	dataDir string,
	offline bool,
	concurrency int,
) (map[string]domain.QuoteSnapshot, error) {
	cached := loadQuoteCache(dataDir, domain.MarketUS)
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

	priceCache := loadPriceInfoCache(dataDir, domain.MarketUS)

	for _, comp := range companies {
		comp := comp
		if len(comp.Reports) == 0 {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}

			prices, splits, err := c.yahoo.FetchDailyPricesWithSplits(ctx, comp.Stock.Symbol)
			if err != nil || len(prices) == 0 {
				if fallback, ok := cached[comp.Stock.Symbol]; ok {
					mu.Lock()
					out[comp.Stock.Symbol] = fallback
					mu.Unlock()
				}
				return
			}
			px := prices[len(prices)-1].Close
			adjustedReports := comp.Reports
			if len(splits) > 0 {
				adjustedReports, _ = datasource.AdjustReportsForSplits(comp.Reports, splits)
			}
			latest := adjustedReports[len(adjustedReports)-1]
			if px <= 0 || latest.SharesOutstanding <= 0 {
				return
			}
			mktCap := px * latest.SharesOutstanding
			var pe, pb float64
			if latest.NetIncome > 0 {
				pe = mktCap / latest.NetIncome
			}
			if latest.ShareholdersEquity > 0 {
				pb = mktCap / latest.ShareholdersEquity
			}
			q := domain.QuoteSnapshot{
				Symbol:    comp.Stock.Symbol,
				Price:     px,
				MarketCap: mktCap,
				PE:        pe,
				PB:        pb,
				Source:    "yahoo-live",
				UpdatedAt: now,
			}
			pi := ComputePriceActionInfo(prices)

			mu.Lock()
			out[comp.Stock.Symbol] = q
			cached[comp.Stock.Symbol] = q
			if pi != nil {
				priceCache[comp.Stock.Symbol] = *pi
			}
			mu.Unlock()
		}()
	}
	wg.Wait()

	_ = saveQuoteCache(dataDir, domain.MarketUS, cached)
	savePriceInfoCache(dataDir, domain.MarketUS, priceCache)
	return out, nil
}

func (c *USCollector) FetchPriceActions(
	ctx context.Context,
	symbols []string,
	dataDir string,
	offline bool,
	concurrency int,
) (map[string]domain.PriceActionInfo, error) {
	cached := loadPriceInfoCache(dataDir, domain.MarketUS)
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
		// Reuse freshly cached price info if fetched moments ago during FetchQuotes
		if pi, ok := cached[sym]; ok && time.Since(pi.UpdatedAt) < 15*time.Minute {
			mu.Lock()
			out[sym] = pi
			mu.Unlock()
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			bars, _, err := c.yahoo.FetchDailyPricesWithSplits(ctx, sym)
			if err == nil && len(bars) > 0 {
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

	savePriceInfoCache(dataDir, domain.MarketUS, cached)
	return out, nil
}

func (c *USCollector) EnrichCompanyProfile(ctx context.Context, stock domain.Stock, _ string, offline bool) domain.Stock {
	if offline || (stock.Industry != "" && stock.Industry != "SEC Listed") {
		return stock
	}
	if s, _, err := c.sec.FetchAnnualReports(ctx, stock.Symbol); err == nil && s.Industry != "" {
		stock.Sector = s.Sector
		stock.Industry = s.Industry
	}
	return stock
}
