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
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"finance/internal/domain"
)

// CNCompanyAnnualRecord holds one China A-share company's annual financial statement.
type CNCompanyAnnualRecord struct {
	Stock      domain.Stock           `json:"stock"`
	Report     domain.FinancialReport `json:"report"`
	ReportDate string                 `json:"report_date"`
	FieldCount int                    `json:"field_count"`
}

// CNDatasetCoverage summarizes table-level field coverage to guard against silent schema breakage.
type CNDatasetCoverage struct {
	BalanceSheetPct float64 `json:"balance_sheet_pct"`
	IncomeStmtPct   float64 `json:"income_stmt_pct"`
	CashFlowPct     float64 `json:"cash_flow_pct"`
	DividendPct     float64 `json:"dividend_pct"`
}

// CNMarketFinancialDataset is the persisted output of a full A-share market annual download.
type CNMarketFinancialDataset struct {
	FiscalYear           int                     `json:"fiscal_year"`
	Source               string                  `json:"source"`
	DownloadedAt         time.Time               `json:"downloaded_at"`
	TotalMatchedStocks   int                     `json:"total_matched_stocks"`
	CompleteReportsCount int                     `json:"complete_reports_count"`
	Coverage             CNDatasetCoverage       `json:"coverage"`
	Records              []CNCompanyAnnualRecord `json:"records"`
}

// EastmoneyQuoteSnapshot holds live quote + exact total market cap for an A-share.
type EastmoneyQuoteSnapshot struct {
	Symbol       string
	Name         string
	CurrentPrice float64
	TotalMktCap  float64 // Total Market Cap in CNY
	PE           float64
	PB           float64
}

// FetchQuoteSnapshot retrieves live price and exact Total Market Cap (f116) from Eastmoney.
// Using exact TotalMktCap / CurrentPrice guarantees share counts are 100% aligned after 送转股/配股.
func (c *EastmoneyClient) FetchQuoteSnapshot(ctx context.Context, symbol string) (EastmoneyQuoteSnapshot, error) {
	secID, err := toEastmoneySecID(symbol)
	if err != nil {
		return EastmoneyQuoteSnapshot{}, err
	}
	endpoint := fmt.Sprintf(
		"https://push2.eastmoney.com/api/qt/stock/get?secid=%s&fields=f43,f57,f58,f116,f162,f167",
		url.QueryEscape(secID),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return EastmoneyQuoteSnapshot{}, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; FinanceValueRadar/1.0)")
	req.Header.Set("Referer", "https://quote.eastmoney.com/")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return EastmoneyQuoteSnapshot{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return EastmoneyQuoteSnapshot{}, fmt.Errorf("Eastmoney quote HTTP %d", resp.StatusCode)
	}

	var parsed struct {
		Data map[string]interface{} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return EastmoneyQuoteSnapshot{}, err
	}
	if parsed.Data == nil {
		return EastmoneyQuoteSnapshot{}, fmt.Errorf("empty Eastmoney quote for %s", symbol)
	}

	priceRaw := mapFloat(parsed.Data, "f43")
	// Eastmoney returns price * 100 (e.g. 142500 -> 1425.00)
	price := priceRaw / 100.0
	mktCap := mapFloat(parsed.Data, "f116")
	pe := mapFloat(parsed.Data, "f162") / 100.0
	pb := mapFloat(parsed.Data, "f167") / 100.0

	return EastmoneyQuoteSnapshot{
		Symbol:       NormalizeSymbol(symbol),
		Name:         mapString(parsed.Data, "f58"),
		CurrentPrice: price,
		TotalMktCap:  mktCap,
		PE:           pe,
		PB:           pb,
	}, nil
}

// EastmoneyBulkDownloader downloads full-market China A-share annual financial statements
// via Eastmoney's public datacenter paginated JSON API (~30 lightweight calls per year).
type EastmoneyBulkDownloader struct {
	httpClient *http.Client
	minDelay   time.Duration
}

// NewEastmoneyBulkDownloader constructs a bulk downloader for all China A-shares.
func NewEastmoneyBulkDownloader() *EastmoneyBulkDownloader {
	return &EastmoneyBulkDownloader{
		httpClient: NewHTTPClient(25 * time.Second),
		minDelay:   120 * time.Millisecond,
	}
}

// SetHTTPClient overrides the HTTP client (useful for unit tests).
func (d *EastmoneyBulkDownloader) SetHTTPClient(client *http.Client) {
	if client != nil {
		d.httpClient = client
	}
}

// SetMinDelay overrides the inter-page rate-limit delay (useful for unit tests).
func (d *EastmoneyBulkDownloader) SetMinDelay(delay time.Duration) {
	d.minDelay = delay
}

type emPagedResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Result  *struct {
		Pages int                      `json:"pages"`
		Count int                      `json:"count"`
		Data  []map[string]interface{} `json:"data"`
	} `json:"result"`
}

// DownloadAllCNAnnual downloads one full fiscal year of financial statements for ALL China A-shares.
// Uses Eastmoney's full F10 three-statement tables (RPT_F10_FINANCE_G*) with bank/financial fallback
// (RPT_DMSK_FN_*) and exact cash dividend schedules (RPT_SHAREBONUS_DET), enforcing a coverage gate.
func (d *EastmoneyBulkDownloader) DownloadAllCNAnnual(ctx context.Context, year int) (*CNMarketFinancialDataset, error) {
	reportDate := fmt.Sprintf("%d-12-31", year)
	aShareFilter := fmt.Sprintf(`(REPORT_DATE='%s')(SECURITY_TYPE_CODE in ("058001001","058001008"))`, reportDate)
	log.Printf("[CN-BULK] Downloading all China A-share FY%d annual statements (report_date=%s)...", year, reportDate)

	// 1. Core performance summary (RPT_LICO_FN_CPD): Revenue, NetProfit, EPS, BPS, OCF/sh, GrossMargin, Industry
	perfRows, err := d.fetchAllPages(ctx, "RPT_LICO_FN_CPD",
		fmt.Sprintf("(REPORTDATE='%s')", reportDate),
		"SECURITY_CODE,SECURITY_NAME_ABBR,BASIC_EPS,BPS,WEIGHTAVG_ROE,TOTAL_OPERATE_INCOME,PARENT_NETPROFIT,MGJYXJJE,XSMLL,PUBLISHNAME",
	)
	if err != nil {
		return nil, fmt.Errorf("fetch RPT_LICO_FN_CPD (%d): %w", year, err)
	}
	log.Printf("[CN-BULK]   (1/6) RPT_LICO_FN_CPD (业绩总表)        -> %d rows", len(perfRows))

	// 2. Full F10 Income Statement (RPT_F10_FINANCE_GINCOME): includes OperatingProfit, TotalProfit, DeductNetIncome, InterestExpense/Income, NoticeDate
	incRows, err := d.fetchAllPages(ctx, "RPT_F10_FINANCE_GINCOME",
		aShareFilter,
		"SECURITY_CODE,NOTICE_DATE,TOTAL_OPERATE_INCOME,OPERATE_INCOME,OPERATE_COST,OPERATE_PROFIT,TOTAL_PROFIT,PARENT_NETPROFIT,DEDUCT_PARENT_NETPROFIT,FINANCE_EXPENSE,FE_INTEREST_EXPENSE,FE_INTEREST_INCOME,INTEREST_EXPENSE",
	)
	if err != nil {
		return nil, fmt.Errorf("fetch RPT_F10_FINANCE_GINCOME (%d): %w", year, err)
	}
	log.Printf("[CN-BULK]   (2/6) RPT_F10_FINANCE_GINCOME (利润表)  -> %d rows", len(incRows))

	// 3. Full F10 Balance Sheet (RPT_F10_FINANCE_GBALANCE): complete debt, current assets/liab, goodwill, AR, inventory, minority equity, retained earnings
	balRows, err := d.fetchAllPages(ctx, "RPT_F10_FINANCE_GBALANCE",
		aShareFilter,
		"SECURITY_CODE,NOTICE_DATE,TOTAL_ASSETS,TOTAL_CURRENT_ASSETS,MONETARYFUNDS,ACCOUNTS_RECE,INVENTORY,GOODWILL,TOTAL_LIABILITIES,TOTAL_CURRENT_LIAB,SHORT_LOAN,LONG_LOAN,NONCURRENT_LIAB_1YEAR,BOND_PAYABLE,LEASE_LIAB,TOTAL_EQUITY,TOTAL_PARENT_EQUITY,MINORITY_EQUITY,SURPLUS_RESERVE,UNASSIGN_RPOFIT,SHARE_CAPITAL",
	)
	if err != nil {
		return nil, fmt.Errorf("fetch RPT_F10_FINANCE_GBALANCE (%d): %w", year, err)
	}
	log.Printf("[CN-BULK]   (3/6) RPT_F10_FINANCE_GBALANCE (资产表) -> %d rows", len(balRows))

	// 4. Full F10 Cash Flow Statement (RPT_F10_FINANCE_GCASHFLOW): OCF, CapEx, Dividends+Interest, D&A
	cfRows, err := d.fetchAllPages(ctx, "RPT_F10_FINANCE_GCASHFLOW",
		aShareFilter,
		"SECURITY_CODE,NOTICE_DATE,NETCASH_OPERATE,CONSTRUCT_LONG_ASSET,ASSIGN_DIVIDEND_PORFIT,FA_IR_DEPR,IA_AMORTIZE,LPE_AMORTIZE,USERIGHT_ASSET_AMORTIZE",
	)
	if err != nil {
		return nil, fmt.Errorf("fetch RPT_F10_FINANCE_GCASHFLOW (%d): %w", year, err)
	}
	log.Printf("[CN-BULK]   (4/6) RPT_F10_FINANCE_GCASHFLOW (现金流)-> %d rows", len(cfRows))

	// 5. Summary Balance & CashFlow fallback (RPT_DMSK_FN_BALANCE/CASHFLOW) specifically to cover banks/insurers/brokers absent from G-tables
	dmskBalRows, dmskBalErr := d.fetchAllPages(ctx, "RPT_DMSK_FN_BALANCE",
		fmt.Sprintf("(REPORT_DATE='%s')", reportDate),
		"SECURITY_CODE,NOTICE_DATE,TOTAL_ASSETS,MONETARYFUNDS,TOTAL_LIABILITIES,TOTAL_EQUITY,SHORT_LOAN",
	)
	if dmskBalErr != nil {
		log.Printf("[CN-BULK]   (5/6) WARN bank fallback RPT_DMSK_FN_BALANCE (%d): %v", year, dmskBalErr)
	}
	dmskCFRows, dmskCFErr := d.fetchAllPages(ctx, "RPT_DMSK_FN_CASHFLOW",
		fmt.Sprintf("(REPORT_DATE='%s')", reportDate),
		"SECURITY_CODE,NETCASH_OPERATE,CONSTRUCT_LONG_ASSET",
	)
	if dmskCFErr != nil {
		log.Printf("[CN-BULK]   (5/6) WARN bank fallback RPT_DMSK_FN_CASHFLOW (%d): %v", year, dmskCFErr)
	}
	log.Printf("[CN-BULK]   (5/6) RPT_DMSK_FN fallback (金融补齐)   -> bal=%d cf=%d", len(dmskBalRows), len(dmskCFRows))

	// 6. Exact Cash Dividend Schedule (RPT_SHAREBONUS_DET) across the full fiscal year (sums interim + final dividends)
	divFilter := fmt.Sprintf("(REPORT_DATE>='%d-01-01')(REPORT_DATE<='%d-12-31')", year, year)
	divRows, divErr := d.fetchAllPages(ctx, "RPT_SHAREBONUS_DET",
		divFilter,
		"SECURITY_CODE,REPORT_DATE,PRETAX_BONUS_RMB,TOTAL_SHARES,ASSIGN_PROGRESS",
	)
	if divErr != nil {
		log.Printf("[CN-BULK]   (6/6) WARN RPT_SHAREBONUS_DET (%d): %v", year, divErr)
	} else {
		log.Printf("[CN-BULK]   (6/6) RPT_SHAREBONUS_DET (分红明细)   -> %d rows", len(divRows))
	}

	incMap := make(map[string]map[string]interface{}, len(incRows))
	for _, r := range incRows {
		code := mapString(r, "SECURITY_CODE")
		if code != "" {
			incMap[code] = r
		}
	}
	balMap := make(map[string]map[string]interface{}, len(balRows)+len(dmskBalRows))
	for _, r := range dmskBalRows {
		code := mapString(r, "SECURITY_CODE")
		if code != "" {
			balMap[code] = r
		}
	}
	// Full F10 G-table overwrites summary DMSK row whenever available
	for _, r := range balRows {
		code := mapString(r, "SECURITY_CODE")
		if code != "" {
			balMap[code] = r
		}
	}
	cfMap := make(map[string]map[string]interface{}, len(cfRows)+len(dmskCFRows))
	for _, r := range dmskCFRows {
		code := mapString(r, "SECURITY_CODE")
		if code != "" {
			cfMap[code] = r
		}
	}
	for _, r := range cfRows {
		code := mapString(r, "SECURITY_CODE")
		if code != "" {
			cfMap[code] = r
		}
	}

	// Sum approved/implemented cash dividends per stock for the fiscal year (PRETAX_BONUS_RMB is RMB per 10 shares)
	divTotalMap := make(map[string]float64, len(divRows))
	divSharesMap := make(map[string]float64, len(divRows))
	for _, r := range divRows {
		code := mapString(r, "SECURITY_CODE")
		if code == "" {
			continue
		}
		progress := mapString(r, "ASSIGN_PROGRESS")
		if strings.Contains(progress, "不分配") || strings.Contains(progress, "未通过") || strings.Contains(progress, "取消") {
			continue
		}
		bonusPer10 := positiveVal(mapFloat(r, "PRETAX_BONUS_RMB"))
		totSh := positiveVal(mapFloat(r, "TOTAL_SHARES"))
		if totSh > 0 {
			divSharesMap[code] = totSh
		}
		if bonusPer10 > 0 && totSh > 0 {
			divTotalMap[code] += (bonusPer10 / 10.0) * totSh
		}
	}

	periodEnd := time.Date(year, 12, 31, 0, 0, 0, 0, time.UTC)
	records := make([]CNCompanyAnnualRecord, 0, len(perfRows))
	completeCount := 0
	balPresentCount := 0
	incPresentCount := 0
	cfPresentCount := 0
	divPresentCount := 0

	for _, row := range perfRows {
		code := mapString(row, "SECURITY_CODE")
		if len(code) != 6 || !isAllDigits(code) {
			continue
		}
		// Skip BSE (Beijing Stock Exchange 8xxxxx / 4xxxxx / 92xxxx) for mainboard/ChiNext/STAR focus
		if !strings.HasPrefix(code, "6") && !strings.HasPrefix(code, "0") && !strings.HasPrefix(code, "3") {
			continue
		}
		sym := NormalizeSymbol(code)
		name := mapString(row, "SECURITY_NAME_ABBR")
		industry := mapString(row, "PUBLISHNAME")
		if industry == "" {
			industry = "A股"
		}

		inc := incMap[code]
		bal := balMap[code]
		cf := cfMap[code]

		rev := firstNonZero(inc, "TOTAL_OPERATE_INCOME", "OPERATE_INCOME")
		if rev == 0 {
			rev = mapFloat(row, "TOTAL_OPERATE_INCOME")
		}
		netInc := firstNonZero(inc, "PARENT_NETPROFIT")
		if netInc == 0 {
			netInc = mapFloat(row, "PARENT_NETPROFIT")
		}
		deductNI := mapFloat(inc, "DEDUCT_PARENT_NETPROFIT")
		eps := mapFloat(row, "BASIC_EPS")
		bps := mapFloat(row, "BPS")
		ocfPerShare := mapFloat(row, "MGJYXJJE")
		gmPct := mapFloat(row, "XSMLL") / 100.0

		// Prefer exact share count from dividend registry or EPS-implied shares (handles non-1-CNY par value like Zijin Mining 0.1 CNY par)
		var shares float64
		if math.Abs(eps) > 1e-4 && math.Abs(netInc) > 0 {
			shares = math.Abs(netInc / eps)
		}
		if shares == 0 && divSharesMap[code] > 0 {
			shares = divSharesMap[code]
		}

		totalAssets := mapFloat(bal, "TOTAL_ASSETS")
		currAssets := mapFloat(bal, "TOTAL_CURRENT_ASSETS")
		cash := mapFloat(bal, "MONETARYFUNDS")
		totalLiab := mapFloat(bal, "TOTAL_LIABILITIES")
		currLiab := mapFloat(bal, "TOTAL_CURRENT_LIAB")
		totalDebt := positiveVal(mapFloat(bal, "SHORT_LOAN")) +
			positiveVal(mapFloat(bal, "LONG_LOAN")) +
			positiveVal(mapFloat(bal, "NONCURRENT_LIAB_1YEAR")) +
			positiveVal(mapFloat(bal, "BOND_PAYABLE")) +
			positiveVal(mapFloat(bal, "LEASE_LIAB"))
		retainedEarnings := mapFloat(bal, "SURPLUS_RESERVE") + mapFloat(bal, "UNASSIGN_RPOFIT")
		minorityEquity := positiveVal(mapFloat(bal, "MINORITY_EQUITY"))

		equity := mapFloat(bal, "TOTAL_PARENT_EQUITY")
		if equity == 0 {
			totalEq := mapFloat(bal, "TOTAL_EQUITY")
			if totalEq > 0 {
				equity = totalEq - minorityEquity
			}
		}
		if equity == 0 && bps > 0 && shares > 0 {
			equity = bps * shares
		}
		if shares == 0 && bps > 0 && equity > 0 {
			shares = equity / bps
		}
		if shares == 0 {
			shares = positiveVal(mapFloat(bal, "SHARE_CAPITAL"))
		}

		ocf := mapFloat(cf, "NETCASH_OPERATE")
		if ocf == 0 && ocfPerShare != 0 && shares > 0 {
			ocf = ocfPerShare * shares
		}
		capex := math.Abs(mapFloat(cf, "CONSTRUCT_LONG_ASSET"))
		depr := positiveVal(mapFloat(cf, "FA_IR_DEPR")) +
			positiveVal(mapFloat(cf, "IA_AMORTIZE")) +
			positiveVal(mapFloat(cf, "LPE_AMORTIZE")) +
			positiveVal(mapFloat(cf, "USERIGHT_ASSET_AMORTIZE"))
		intExp := math.Abs(firstNonZero(inc, "FE_INTEREST_EXPENSE", "INTEREST_EXPENSE"))
		intInc := positiveVal(mapFloat(inc, "FE_INTEREST_INCOME"))
		arVal := positiveVal(mapFloat(bal, "ACCOUNTS_RECE"))
		invVal := positiveVal(mapFloat(bal, "INVENTORY"))
		goodwillVal := positiveVal(mapFloat(bal, "GOODWILL"))

		// Prefer exact cash dividend schedule from RPT_SHAREBONUS_DET; fallback to cash flow line minus interest
		divPaid := divTotalMap[code]
		if divPaid == 0 {
			divAndInt := math.Abs(mapFloat(cf, "ASSIGN_DIVIDEND_PORFIT"))
			if divAndInt > 0 {
				divPaid = math.Max(0, divAndInt-intExp)
			}
		}

		// Real GrossProfit, OperatingIncome & PretaxIncome from income statement (never fabricated)
		grossProfit := 0.0
		opCost := firstNonZero(inc, "OPERATE_COST")
		if rev > 0 && opCost > 0 && rev > opCost {
			grossProfit = rev - opCost
		} else if rev > 0 && gmPct > 0 && gmPct < 1.0 {
			grossProfit = rev * gmPct
		}
		opInc := firstNonZero(inc, "OPERATE_PROFIT")
		pretaxInc := firstNonZero(inc, "TOTAL_PROFIT")

		filingDate := parseCNNoticeDate(firstNonEmptyString(
			mapString(bal, "NOTICE_DATE"),
			mapString(inc, "NOTICE_DATE"),
			mapString(cf, "NOTICE_DATE"),
		))
		hasBal := totalAssets > 0

		report := domain.FinancialReport{
			FiscalYear: year,
			PeriodEnd:  periodEnd,
			FilingDate: filingDate,
			PeriodType: "FY",
			IncomeStatement: domain.IncomeStatement{
				Revenue:         rev,
				GrossProfit:     grossProfit,
				OperatingIncome: opInc,
				PretaxIncome:    pretaxInc,
				NetIncome:       netInc,
				DeductNetIncome: deductNI,
				InterestExpense: intExp,
				InterestIncome:  intInc,
				Depreciation:    depr,
			},
			CashFlowStatement: domain.CashFlowStatement{
				OperatingCashFlow:  ocf,
				CapitalExpenditure: capex,
				FreeCashFlow:       ocf - capex,
				DividendsPaid:      divPaid,
			},
			BalanceSheet: domain.BalanceSheet{
				HasBalanceSheet:    hasBal,
				TotalAssets:        totalAssets,
				CurrentAssets:      currAssets,
				CashAndEquivalents: cash,
				AccountsReceivable: arVal,
				Inventory:          invVal,
				Goodwill:           goodwillVal,
				TotalLiabilities:   totalLiab,
				CurrentLiabilities: currLiab,
				TotalDebt:          totalDebt,
				ShareholdersEquity: equity,
				MinorityEquity:     minorityEquity,
				RetainedEarnings:   retainedEarnings,
				SharesOutstanding:  shares,
			},
		}

		if hasBal {
			balPresentCount++
		}
		if inc != nil {
			incPresentCount++
		}
		if cf != nil {
			cfPresentCount++
		}
		if divPaid > 0 {
			divPresentCount++
		}

		fc := 0
		if rev > 0 {
			fc++
		}
		if netInc != 0 {
			fc++
		}
		if totalAssets > 0 {
			fc++
		}
		if equity > 0 {
			fc++
		}
		if ocf != 0 {
			fc++
		}
		if shares > 0 {
			fc++
		}
		if rev > 0 && totalAssets > 0 && equity > 0 && shares > 0 {
			completeCount++
		}

		records = append(records, CNCompanyAnnualRecord{
			Stock: domain.Stock{
				Symbol:   sym,
				Name:     name,
				Market:   domain.MarketCN,
				Sector:   industry,
				Industry: industry,
				Currency: "CNY",
			},
			Report:     report,
			ReportDate: reportDate,
			FieldCount: fc,
		})
	}

	// Table-level data integrity gate: refuse to emit corrupted datasets with broken balance sheet/income/cashflow endpoints
	nRec := len(records)
	var cov CNDatasetCoverage
	if nRec > 0 {
		cov = CNDatasetCoverage{
			BalanceSheetPct: math.Round(float64(balPresentCount)/float64(nRec)*1000) / 10,
			IncomeStmtPct:   math.Round(float64(incPresentCount)/float64(nRec)*1000) / 10,
			CashFlowPct:     math.Round(float64(cfPresentCount)/float64(nRec)*1000) / 10,
			DividendPct:     math.Round(float64(divPresentCount)/float64(nRec)*1000) / 10,
		}
	}
	if nRec >= 50 && (cov.BalanceSheetPct < 80.0 || cov.IncomeStmtPct < 80.0 || cov.CashFlowPct < 80.0) {
		return nil, fmt.Errorf(
			"CN FY%d data integrity gate failed (n=%d): balance=%.1f%% income=%.1f%% cashflow=%.1f%% (min required 80%%)",
			year, nRec, cov.BalanceSheetPct, cov.IncomeStmtPct, cov.CashFlowPct,
		)
	}

	sort.Slice(records, func(i, j int) bool {
		if records[i].Report.Revenue != records[j].Report.Revenue {
			return records[i].Report.Revenue > records[j].Report.Revenue
		}
		return records[i].Stock.Symbol < records[j].Stock.Symbol
	})

	return &CNMarketFinancialDataset{
		FiscalYear:           year,
		Source:               "Eastmoney Datacenter Public API (F10 Full Statements)",
		DownloadedAt:         time.Now().UTC(),
		TotalMatchedStocks:   len(records),
		CompleteReportsCount: completeCount,
		Coverage:             cov,
		Records:              records,
	}, nil
}

func (d *EastmoneyBulkDownloader) fetchAllPages(ctx context.Context, reportName, filter, columns string) ([]map[string]interface{}, error) {
	const pageSize = 500
	var all []map[string]interface{}

	for page := 1; page <= 60; page++ {
		endpoint := fmt.Sprintf(
			"https://datacenter-web.eastmoney.com/api/data/v1/get?reportName=%s&columns=%s&filter=%s&pageNumber=%d&pageSize=%d&sortColumns=SECURITY_CODE&sortTypes=1",
			url.QueryEscape(reportName),
			url.QueryEscape(columns),
			url.QueryEscape(filter),
			page,
			pageSize,
		)

		var parsed emPagedResponse
		if err := d.getJSONWithRetry(ctx, endpoint, &parsed); err != nil {
			if page == 1 {
				return nil, err
			}
			return all, fmt.Errorf("%s page %d failed: %w", reportName, page, err)
		}
		if !parsed.Success {
			if page == 1 {
				return nil, fmt.Errorf("eastmoney %s API error: %s", reportName, parsed.Message)
			}
			break
		}
		if parsed.Result == nil || len(parsed.Result.Data) == 0 {
			break
		}
		all = append(all, parsed.Result.Data...)
		if page >= parsed.Result.Pages {
			break
		}
		if d.minDelay > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(d.minDelay):
			}
		}
	}
	return all, nil
}

func parseCNNoticeDate(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if len(s) >= 10 {
		if t, err := time.Parse("2006-01-02", s[:10]); err == nil {
			return t
		}
	}
	return time.Time{}
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func (d *EastmoneyBulkDownloader) getJSONWithRetry(ctx context.Context, endpoint string, dst interface{}) error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 600 * time.Millisecond):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; FinanceValueRadar/1.0)")
		req.Header.Set("Referer", "https://data.eastmoney.com/")

		resp, err := d.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
			resp.Body.Close()
			lastErr = fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			continue
		}
		decErr := json.NewDecoder(resp.Body).Decode(dst)
		resp.Body.Close()
		if decErr != nil {
			lastErr = decErr
			continue
		}
		return nil
	}
	return lastErr
}

// SaveCNDataset writes a downloaded A-share dataset to JSON and CSV files.
func SaveCNDataset(dataset *CNMarketFinancialDataset, outDir string) (string, string, error) {
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return "", "", err
	}
	jsonPath := filepath.Join(outDir, fmt.Sprintf("cn_financials_%d.json", dataset.FiscalYear))
	csvPath := filepath.Join(outDir, fmt.Sprintf("cn_financials_%d.csv", dataset.FiscalYear))

	raw, err := json.MarshalIndent(dataset, "", "  ")
	if err != nil {
		return "", "", err
	}
	if err := os.WriteFile(jsonPath+".tmp", raw, 0644); err != nil {
		return "", "", err
	}
	if err := os.Rename(jsonPath+".tmp", jsonPath); err != nil {
		return "", "", err
	}

	f, err := os.Create(csvPath + ".tmp")
	if err != nil {
		return "", "", err
	}
	w := csv.NewWriter(f)
	_ = w.Write([]string{
		"symbol", "name", "industry", "fiscal_year", "report_date", "field_count",
		"revenue", "gross_profit", "net_income", "operating_cash_flow", "capex", "free_cash_flow",
		"dividends_paid", "total_assets", "current_assets", "cash", "total_liabilities",
		"current_liabilities", "total_debt", "shareholders_equity", "shares_outstanding",
	})
	for _, rec := range dataset.Records {
		r := rec.Report
		_ = w.Write([]string{
			rec.Stock.Symbol, rec.Stock.Name, rec.Stock.Industry,
			strconv.Itoa(r.FiscalYear), rec.ReportDate, strconv.Itoa(rec.FieldCount),
			fmtFloat(r.Revenue), fmtFloat(r.GrossProfit), fmtFloat(r.NetIncome),
			fmtFloat(r.OperatingCashFlow), fmtFloat(r.CapitalExpenditure), fmtFloat(r.FreeCashFlow),
			fmtFloat(r.DividendsPaid), fmtFloat(r.TotalAssets), fmtFloat(r.CurrentAssets),
			fmtFloat(r.CashAndEquivalents), fmtFloat(r.TotalLiabilities), fmtFloat(r.CurrentLiabilities),
			fmtFloat(r.TotalDebt), fmtFloat(r.ShareholdersEquity), fmtFloat(r.SharesOutstanding),
		})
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

// LoadCNDataset loads a previously saved CNMarketFinancialDataset JSON file.
func LoadCNDataset(jsonPath string) (*CNMarketFinancialDataset, error) {
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		return nil, err
	}
	var ds CNMarketFinancialDataset
	if err := json.Unmarshal(raw, &ds); err != nil {
		return nil, err
	}
	return &ds, nil
}
