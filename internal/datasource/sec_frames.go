package datasource

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"finance/internal/domain"
)

// SECFrameResponse represents the JSON payload returned by SEC EDGAR XBRL Frames API.
// Endpoint pattern: https://data.sec.gov/api/xbrl/frames/{taxonomy}/{tag}/{unit}/{frame}.json
type SECFrameResponse struct {
	Taxonomy string         `json:"taxonomy"`
	Tag      string         `json:"tag"`
	CCP      string         `json:"ccp"`
	UOM      string         `json:"uom"`
	Label    string         `json:"label"`
	Pts      int            `json:"pts"`
	Data     []SECFrameItem `json:"data"`
}

// SECFrameItem is one company's reported fact inside an SEC XBRL Frame.
type SECFrameItem struct {
	Accn       string  `json:"accn"`
	CIK        int     `json:"cik"`
	EntityName string  `json:"entityName"`
	Loc        string  `json:"loc"`
	End        string  `json:"end"`
	Val        float64 `json:"val"`
}

// USCompanyAnnualRecord combines a listed US company's metadata with its annual financial statement.
type USCompanyAnnualRecord struct {
	CIK        int                    `json:"cik"`
	Stock      domain.Stock           `json:"stock"`
	Report     domain.FinancialReport `json:"report"`
	FilingEnd  string                 `json:"filing_end"`
	FieldCount int                    `json:"field_count"` // how many core statement fields were populated
}

// USDatasetCoverage tracks key table/field coverage across the US bulk snapshot.
type USDatasetCoverage struct {
	BalanceSheetPct float64 `json:"balance_sheet_pct"`
	CashFlowPct     float64 `json:"cash_flow_pct"`
	CapExPct        float64 `json:"capex_pct"`
	DebtPct         float64 `json:"debt_pct"`
}

// USMarketFinancialDataset is the persisted output of a full-market annual download.
type USMarketFinancialDataset struct {
	FiscalYear           int                     `json:"fiscal_year"`
	Source               string                  `json:"source"`
	DownloadedAt         time.Time               `json:"downloaded_at"`
	TotalSECTickers      int                     `json:"total_sec_tickers"`
	TotalMatchedStocks   int                     `json:"total_matched_stocks"`
	CompleteReportsCount int                     `json:"complete_reports_count"`
	Coverage             USDatasetCoverage       `json:"coverage"`
	Records              []USCompanyAnnualRecord `json:"records"`
}

type frameSpec struct {
	field    string
	taxonomy string
	tag      string
	unit     string
	instant  bool // true -> CY{year}Q4I, false -> CY{year}
}

// SECBulkDownloader downloads 1-year public financial statements for ALL US listed stocks
// via SEC EDGAR's official XBRL Frames API (~29 lightweight HTTP calls total).
type SECBulkDownloader struct {
	httpClient *http.Client
	userAgent  string
	baseURL    string
	tickerURL  string
	minDelay   time.Duration

	cachedTickers     map[int]secTickerEntry
	cachedTickerTotal int
}

// NewSECBulkDownloader constructs a bulk downloader compliant with SEC EDGAR fair-access guidelines.
func NewSECBulkDownloader(userAgent string) *SECBulkDownloader {
	if strings.TrimSpace(userAgent) == "" {
		userAgent = "FinanceValueRadar/1.0 (research@example.com)"
	}
	return &SECBulkDownloader{
		httpClient: NewHTTPClient(45 * time.Second),
		userAgent:  userAgent,
		baseURL:    "https://data.sec.gov/api/xbrl/frames",
		tickerURL:  "https://www.sec.gov/files/company_tickers.json",
		minDelay:   200 * time.Millisecond, // sequential polite pacing compliant with SEC WAF
	}
}

// SetHTTPClient overrides the HTTP client (useful for tests).
func (d *SECBulkDownloader) SetHTTPClient(c *http.Client) {
	if c != nil {
		d.httpClient = c
	}
}

// SetMinDelay overrides the inter-request throttle delay.
func (d *SECBulkDownloader) SetMinDelay(delay time.Duration) {
	d.minDelay = delay
}

// DownloadAllUSAnnual downloads one full fiscal year of financial statements for all US stocks.
func (d *SECBulkDownloader) DownloadAllUSAnnual(ctx context.Context, year int) (*USMarketFinancialDataset, error) {
	if year < 2015 || year > 2030 {
		return nil, fmt.Errorf("invalid fiscal year: %d", year)
	}

	log.Printf("[SEC-BULK] 1/3 Fetching full US ticker-to-CIK directory from SEC EDGAR...")
	cikToTicker, totalTickers, err := d.fetchTickerDirectory(ctx)
	if err != nil {
		return nil, fmt.Errorf("fetch SEC ticker directory: %w", err)
	}
	log.Printf("[SEC-BULK] Loaded %d US tickers (%d unique CIKs)", totalTickers, len(cikToTicker))

	specs := []frameSpec{
		// Income Statement (Duration: CY{year})
		{field: "revenue", taxonomy: "us-gaap", tag: "RevenueFromContractWithCustomerExcludingAssessedTax", unit: "USD", instant: false},
		{field: "revenue", taxonomy: "us-gaap", tag: "Revenues", unit: "USD", instant: false},
		{field: "revenue", taxonomy: "us-gaap", tag: "SalesRevenueNet", unit: "USD", instant: false},
		{field: "gross_profit", taxonomy: "us-gaap", tag: "GrossProfit", unit: "USD", instant: false},
		{field: "cost_of_rev", taxonomy: "us-gaap", tag: "CostOfGoodsAndServicesSold", unit: "USD", instant: false},
		{field: "cost_of_rev", taxonomy: "us-gaap", tag: "CostOfRevenue", unit: "USD", instant: false},
		{field: "operating_income", taxonomy: "us-gaap", tag: "OperatingIncomeLoss", unit: "USD", instant: false},
		{field: "pretax_income", taxonomy: "us-gaap", tag: "IncomeLossFromContinuingOperationsBeforeIncomeTaxesExtraordinaryItemsNoncontrollingInterest", unit: "USD", instant: false},
		{field: "net_income", taxonomy: "us-gaap", tag: "NetIncomeLoss", unit: "USD", instant: false},
		{field: "net_income", taxonomy: "us-gaap", tag: "ProfitLoss", unit: "USD", instant: false},
		{field: "interest_expense", taxonomy: "us-gaap", tag: "InterestExpense", unit: "USD", instant: false},
		{field: "interest_expense", taxonomy: "us-gaap", tag: "InterestExpenseDebt", unit: "USD", instant: false},
		{field: "interest_expense", taxonomy: "us-gaap", tag: "InterestExpenseNonoperating", unit: "USD", instant: false},
		{field: "depreciation", taxonomy: "us-gaap", tag: "DepreciationDepletionAndAmortization", unit: "USD", instant: false},
		{field: "depreciation", taxonomy: "us-gaap", tag: "DepreciationAndAmortization", unit: "USD", instant: false},

		// Cash Flow Statement (Duration: CY{year})
		{field: "ocf", taxonomy: "us-gaap", tag: "NetCashProvidedByUsedInOperatingActivities", unit: "USD", instant: false},
		{field: "capex", taxonomy: "us-gaap", tag: "PaymentsToAcquirePropertyPlantAndEquipment", unit: "USD", instant: false},
		{field: "capex", taxonomy: "us-gaap", tag: "PaymentsToAcquireProductiveAssets", unit: "USD", instant: false},
		{field: "dividends", taxonomy: "us-gaap", tag: "PaymentsOfDividendsCommonStock", unit: "USD", instant: false},
		{field: "dividends", taxonomy: "us-gaap", tag: "PaymentsOfDividends", unit: "USD", instant: false},
		{field: "share_repurchases", taxonomy: "us-gaap", tag: "PaymentsForRepurchaseOfCommonStock", unit: "USD", instant: false},
		{field: "sbc", taxonomy: "us-gaap", tag: "ShareBasedCompensation", unit: "USD", instant: false},
		{field: "sbc", taxonomy: "us-gaap", tag: "AllocatedShareBasedCompensationExpense", unit: "USD", instant: false},

		// Balance Sheet (Instant: CY{year}Q4I)
		{field: "total_assets", taxonomy: "us-gaap", tag: "Assets", unit: "USD", instant: true},
		{field: "current_assets", taxonomy: "us-gaap", tag: "AssetsCurrent", unit: "USD", instant: true},
		{field: "goodwill", taxonomy: "us-gaap", tag: "Goodwill", unit: "USD", instant: true},
		{field: "cash_only", taxonomy: "us-gaap", tag: "CashAndCashEquivalentsAtCarryingValue", unit: "USD", instant: true},
		{field: "cash_combined", taxonomy: "us-gaap", tag: "CashCashEquivalentsAndShortTermInvestments", unit: "USD", instant: true},
		{field: "short_investments", taxonomy: "us-gaap", tag: "MarketableSecuritiesCurrent", unit: "USD", instant: true},
		{field: "total_liabilities", taxonomy: "us-gaap", tag: "Liabilities", unit: "USD", instant: true},
		{field: "current_liabilities", taxonomy: "us-gaap", tag: "LiabilitiesCurrent", unit: "USD", instant: true},
		// Separate non-current vs combined LT debt and short-term vs current-portion LT debt to prevent double-counting
		{field: "long_debt_noncurrent", taxonomy: "us-gaap", tag: "LongTermDebtNoncurrent", unit: "USD", instant: true},
		{field: "long_debt_combined", taxonomy: "us-gaap", tag: "LongTermDebt", unit: "USD", instant: true},
		{field: "short_debt_excl", taxonomy: "us-gaap", tag: "ShortTermBorrowings", unit: "USD", instant: true},
		{field: "long_debt_current", taxonomy: "us-gaap", tag: "LongTermDebtCurrent", unit: "USD", instant: true},
		{field: "equity", taxonomy: "us-gaap", tag: "StockholdersEquity", unit: "USD", instant: true},
		{field: "equity", taxonomy: "us-gaap", tag: "StockholdersEquityIncludingPortionAttributableToNoncontrollingInterest", unit: "USD", instant: true},
		{field: "minority_equity", taxonomy: "us-gaap", tag: "MinorityInterest", unit: "USD", instant: true},
		{field: "retained_earnings", taxonomy: "us-gaap", tag: "RetainedEarningsAccumulatedDeficit", unit: "USD", instant: true},

		// Shares Outstanding
		{field: "shares", taxonomy: "us-gaap", tag: "CommonStockSharesOutstanding", unit: "shares", instant: true},
		{field: "shares", taxonomy: "dei", tag: "EntityCommonStockSharesOutstanding", unit: "shares", instant: true},
		{field: "shares", taxonomy: "us-gaap", tag: "WeightedAverageNumberOfDilutedSharesOutstanding", unit: "shares", instant: false},
	}

	type rawCompany struct {
		cik        int
		entityName string
		endDate    string
		fields     map[string]float64
	}
	companies := make(map[int]*rawCompany, len(cikToTicker))

	log.Printf("[SEC-BULK] 2/3 Downloading %d XBRL annual frames for CY%d...", len(specs), year)
	for idx, sp := range specs {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("download CY%d aborted due to context error: %w", year, ctx.Err())
		}
		framePeriod := fmt.Sprintf("CY%d", year)
		if sp.instant {
			framePeriod = fmt.Sprintf("CY%dQ4I", year)
		}

		frame, err := d.fetchFrame(ctx, sp.taxonomy, sp.tag, sp.unit, framePeriod)
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("download CY%d aborted at frame %s: %w", year, sp.tag, ctx.Err())
			}
			log.Printf("[SEC-BULK]   (%2d/%d) WARN %s/%s (%s): %v", idx+1, len(specs), sp.taxonomy, sp.tag, framePeriod, err)
			continue
		}
		log.Printf("[SEC-BULK]   (%2d/%d) OK   %-52s %s -> %d companies", idx+1, len(specs), sp.tag, framePeriod, len(frame.Data))

		for _, item := range frame.Data {
			rc, ok := companies[item.CIK]
			if !ok {
				rc = &rawCompany{
					cik:        item.CIK,
					entityName: item.EntityName,
					endDate:    item.End,
					fields:     make(map[string]float64, 16),
				}
				companies[item.CIK] = rc
			}
			if rc.entityName == "" && item.EntityName != "" {
				rc.entityName = item.EntityName
			}
			if item.End > rc.endDate {
				rc.endDate = item.End
			}
			// Priority order: first alias tag that populates this field wins
			if _, exists := rc.fields[sp.field]; !exists {
				rc.fields[sp.field] = item.Val
			}
		}

		if d.minDelay > 0 && idx < len(specs)-1 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(d.minDelay):
			}
		}
	}

	log.Printf("[SEC-BULK] 3/3 Assembling structured financial statements for listed US stocks...")
	records := make([]USCompanyAnnualRecord, 0, len(companies))
	completeCount := 0
	balCount := 0
	cfCount := 0
	capexCount := 0
	debtCount := 0

	for cik, rc := range companies {
		tickerEntry, isListed := cikToTicker[cik]
		if !isListed {
			continue // skip non-listed / delisted filers without active ticker
		}

		f := rc.fields
		rev := f["revenue"]
		netInc := f["net_income"]
		ocf := f["ocf"]
		capex := math.Abs(f["capex"])
		assets := f["total_assets"]
		equity := f["equity"]
		minorityEq := positiveVal(f["minority_equity"])
		liab := f["total_liabilities"]
		if liab == 0 && assets > 0 && equity != 0 {
			liab = assets - equity - minorityEq
		}

		grossProfit := f["gross_profit"]
		if grossProfit == 0 && rev > 0 && f["cost_of_rev"] > 0 && rev > f["cost_of_rev"] {
			grossProfit = rev - f["cost_of_rev"]
		}

		// Compute TotalDebt without double-counting current portion of long-term debt
		var totalDebt float64
		if f["long_debt_noncurrent"] > 0 {
			totalDebt = math.Abs(f["long_debt_noncurrent"]) + math.Abs(f["short_debt_excl"]) + math.Abs(f["long_debt_current"])
		} else if f["long_debt_combined"] > 0 {
			totalDebt = math.Abs(f["long_debt_combined"]) + math.Abs(f["short_debt_excl"])
		} else {
			totalDebt = math.Abs(f["short_debt_excl"]) + math.Abs(f["long_debt_current"])
		}

		cash := f["cash_combined"]
		if cash == 0 {
			cash = f["cash_only"] + positiveVal(f["short_investments"])
		}

		periodEnd := time.Date(year, 12, 31, 0, 0, 0, 0, time.UTC)
		if t, err := time.Parse("2006-01-02", rc.endDate); err == nil {
			periodEnd = t
		}

		report := domain.FinancialReport{
			FiscalYear: year,
			PeriodEnd:  periodEnd,
			PeriodType: "FY",
			IncomeStatement: domain.IncomeStatement{
				Revenue:         rev,
				GrossProfit:     grossProfit,
				OperatingIncome: f["operating_income"],
				PretaxIncome:    f["pretax_income"],
				NetIncome:       netInc,
				InterestExpense: math.Abs(f["interest_expense"]),
				Depreciation:    math.Abs(f["depreciation"]),
			},
			CashFlowStatement: domain.CashFlowStatement{
				OperatingCashFlow:  ocf,
				CapitalExpenditure: capex,
				FreeCashFlow:       ocf - capex,
				DividendsPaid:      math.Abs(f["dividends"]),
				ShareRepurchases:   math.Abs(f["share_repurchases"]),
				StockBasedComp:     positiveVal(f["sbc"]),
			},
			BalanceSheet: domain.BalanceSheet{
				HasBalanceSheet:    assets > 0,
				TotalAssets:        assets,
				CurrentAssets:      f["current_assets"],
				CashAndEquivalents: cash,
				Goodwill:           positiveVal(f["goodwill"]),
				TotalLiabilities:   liab,
				CurrentLiabilities: f["current_liabilities"],
				TotalDebt:          totalDebt,
				ShareholdersEquity: equity,
				MinorityEquity:     minorityEq,
				RetainedEarnings:   f["retained_earnings"],
				SharesOutstanding:  f["shares"],
			},
		}

		if assets > 0 {
			balCount++
		}
		if ocf != 0 {
			cfCount++
		}
		if capex > 0 {
			capexCount++
		}
		if totalDebt > 0 {
			debtCount++
		}

		name := tickerEntry.Title
		if name == "" {
			name = rc.entityName
		}

		// A "complete" core statement has Revenue + Assets + Equity + Shares
		if rev > 0 && assets > 0 && equity != 0 && f["shares"] > 0 {
			completeCount++
		}

		records = append(records, USCompanyAnnualRecord{
			CIK: cik,
			Stock: domain.Stock{
				Symbol:   strings.ToUpper(tickerEntry.Ticker),
				Name:     name,
				Market:   domain.MarketUS,
				Sector:   "US Equity",
				Industry: "SEC Listed",
				Currency: "USD",
			},
			Report:     report,
			FilingEnd:  rc.endDate,
			FieldCount: len(f),
		})
	}

	nRec := len(records)
	var cov USDatasetCoverage
	if nRec > 0 {
		cov = USDatasetCoverage{
			BalanceSheetPct: math.Round(float64(balCount)/float64(nRec)*1000) / 10,
			CashFlowPct:     math.Round(float64(cfCount)/float64(nRec)*1000) / 10,
			CapExPct:        math.Round(float64(capexCount)/float64(nRec)*1000) / 10,
			DebtPct:         math.Round(float64(debtCount)/float64(nRec)*1000) / 10,
		}
	}
	if nRec >= 100 && (cov.BalanceSheetPct < 60.0 || cov.CashFlowPct < 50.0) {
		return nil, fmt.Errorf(
			"US FY%d data integrity gate failed (n=%d): balance=%.1f%% cashflow=%.1f%%",
			year, nRec, cov.BalanceSheetPct, cov.CashFlowPct,
		)
	}

	// Sort by Revenue descending so the largest public companies appear first
	sort.Slice(records, func(i, j int) bool {
		if records[i].Report.Revenue != records[j].Report.Revenue {
			return records[i].Report.Revenue > records[j].Report.Revenue
		}
		return records[i].Stock.Symbol < records[j].Stock.Symbol
	})

	return &USMarketFinancialDataset{
		FiscalYear:           year,
		Source:               "SEC EDGAR XBRL Frames API",
		DownloadedAt:         time.Now().UTC(),
		TotalSECTickers:      totalTickers,
		TotalMatchedStocks:   len(records),
		CompleteReportsCount: completeCount,
		Coverage:             cov,
		Records:              records,
	}, nil
}

func (d *SECBulkDownloader) fetchTickerDirectory(ctx context.Context) (map[int]secTickerEntry, int, error) {
	if len(d.cachedTickers) > 0 {
		return d.cachedTickers, d.cachedTickerTotal, nil
	}
	var raw map[string]secTickerEntry
	if err := d.getJSON(ctx, d.tickerURL, &raw); err != nil {
		return nil, 0, err
	}
	byCIK := make(map[int]secTickerEntry, len(raw))
	for _, entry := range raw {
		// If a CIK has multiple share classes (e.g. GOOGL / GOOG), prefer the shorter/primary ticker
		if prev, exists := byCIK[entry.CIK]; !exists || len(entry.Ticker) < len(prev.Ticker) {
			byCIK[entry.CIK] = entry
		}
	}
	d.cachedTickers = byCIK
	d.cachedTickerTotal = len(raw)
	return byCIK, len(raw), nil
}

func (d *SECBulkDownloader) fetchFrame(ctx context.Context, taxonomy, tag, unit, period string) (*SECFrameResponse, error) {
	url := fmt.Sprintf("%s/%s/%s/%s/%s.json", d.baseURL, taxonomy, tag, unit, period)
	var resp SECFrameResponse
	if err := d.getJSON(ctx, url, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (d *SECBulkDownloader) getJSON(ctx context.Context, url string, dst interface{}) error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 800 * time.Millisecond):
			}
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", d.userAgent)
		req.Header.Set("Accept", "application/json")

		resp, err := d.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}

		if resp.StatusCode == http.StatusNotFound {
			resp.Body.Close()
			return fmt.Errorf("HTTP 404 (not available)")
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
			resp.Body.Close()
			lastErr = fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
			resp.Body.Close()
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}

		decErr := json.NewDecoder(resp.Body).Decode(dst)
		resp.Body.Close()
		if decErr != nil {
			return fmt.Errorf("decode JSON: %w", decErr)
		}
		return nil
	}
	return lastErr
}

// SaveDataset writes the downloaded dataset to both JSON and CSV files inside outDir.
func SaveDataset(dataset *USMarketFinancialDataset, outDir string) (string, string, error) {
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return "", "", fmt.Errorf("create output dir: %w", err)
	}

	jsonPath := filepath.Join(outDir, fmt.Sprintf("us_financials_%d.json", dataset.FiscalYear))
	csvPath := filepath.Join(outDir, fmt.Sprintf("us_financials_%d.csv", dataset.FiscalYear))

	// Atomic JSON write
	jsonBytes, err := json.MarshalIndent(dataset, "", "  ")
	if err != nil {
		return "", "", err
	}
	if err := os.WriteFile(jsonPath+".tmp", jsonBytes, 0644); err != nil {
		return "", "", err
	}
	if err := os.Rename(jsonPath+".tmp", jsonPath); err != nil {
		return "", "", err
	}

	// CSV write for quick spreadsheet/script inspection
	f, err := os.Create(csvPath + ".tmp")
	if err != nil {
		return "", "", err
	}
	w := csv.NewWriter(f)
	header := []string{
		"symbol", "cik", "name", "fiscal_year", "filing_end", "field_count",
		"revenue", "gross_profit", "operating_income", "net_income",
		"operating_cash_flow", "capex", "free_cash_flow", "dividends_paid",
		"total_assets", "current_assets", "cash", "total_liabilities",
		"current_liabilities", "total_debt", "shareholders_equity", "shares_outstanding",
	}
	if err := w.Write(header); err != nil {
		f.Close()
		return "", "", err
	}
	for _, rec := range dataset.Records {
		r := rec.Report
		row := []string{
			rec.Stock.Symbol,
			strconv.Itoa(rec.CIK),
			rec.Stock.Name,
			strconv.Itoa(r.FiscalYear),
			rec.FilingEnd,
			strconv.Itoa(rec.FieldCount),
			fmtFloat(r.Revenue),
			fmtFloat(r.GrossProfit),
			fmtFloat(r.OperatingIncome),
			fmtFloat(r.NetIncome),
			fmtFloat(r.OperatingCashFlow),
			fmtFloat(r.CapitalExpenditure),
			fmtFloat(r.FreeCashFlow),
			fmtFloat(r.DividendsPaid),
			fmtFloat(r.TotalAssets),
			fmtFloat(r.CurrentAssets),
			fmtFloat(r.CashAndEquivalents),
			fmtFloat(r.TotalLiabilities),
			fmtFloat(r.CurrentLiabilities),
			fmtFloat(r.TotalDebt),
			fmtFloat(r.ShareholdersEquity),
			fmtFloat(r.SharesOutstanding),
		}
		if err := w.Write(row); err != nil {
			f.Close()
			return "", "", err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		f.Close()
		return "", "", err
	}
	if err := f.Close(); err != nil {
		return "", "", err
	}
	if err := os.Rename(csvPath+".tmp", csvPath); err != nil {
		return "", "", err
	}

	return jsonPath, csvPath, nil
}

// LoadDataset reads a previously saved USMarketFinancialDataset JSON file from disk.
func LoadDataset(jsonPath string) (*USMarketFinancialDataset, error) {
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		return nil, fmt.Errorf("read dataset %s: %w", jsonPath, err)
	}
	var ds USMarketFinancialDataset
	if err := json.Unmarshal(raw, &ds); err != nil {
		return nil, fmt.Errorf("decode dataset %s: %w", jsonPath, err)
	}
	return &ds, nil
}

func fmtFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', 2, 64)
}
