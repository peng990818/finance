package datasource

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"finance/internal/domain"
)

// EastmoneyClient fetches public China A-share daily prices and financial reports
// from Eastmoney's public JSON endpoints.
type EastmoneyClient struct {
	httpClient *http.Client
	limiter    *RateLimiter
}

// NewEastmoneyClient creates a client for Eastmoney public market data with pacing & retry.
func NewEastmoneyClient() *EastmoneyClient {
	return &EastmoneyClient{
		httpClient: NewHTTPClient(15 * time.Second),
		limiter:    NewRateLimiter(100 * time.Millisecond),
	}
}

// SetHTTPClient overrides the underlying HTTP client (useful for custom transports or tests).
func (c *EastmoneyClient) SetHTTPClient(client *http.Client) {
	if client != nil {
		c.httpClient = client
	}
}

// SetMinDelay overrides the inter-request rate limit delay (useful for tests).
func (c *EastmoneyClient) SetMinDelay(d time.Duration) {
	if c.limiter != nil {
		c.limiter.SetMinDelay(d)
	}
}

type emKlineResponse struct {
	Data *struct {
		Code   string   `json:"code"`
		Name   string   `json:"name"`
		Klines []string `json:"klines"`
	} `json:"data"`
}

// FetchDailyPrices downloads ~250 trading days of forward-adjusted daily K-line bars for an A-share.
func (c *EastmoneyClient) FetchDailyPrices(ctx context.Context, symbol string) (string, []domain.PriceBar, error) {
	return c.fetchDailyPricesWithFqt(ctx, symbol, 1, 252)
}

// FetchHistoricalPrices downloads up to `limit` trading days (e.g. 2500 = ~10 years) of daily K-lines for an A-share
// or China index (e.g. 000300.SH), storing exact unadjusted historical prices (fqt=0) in Open/High/Low/Close
// and total-return back-adjusted prices (fqt=2, dividends + splits) in AdjClose.
// This eliminates both dividend-adjustment valuation distortion and split cliffs in Point-in-Time backtesting.
func (c *EastmoneyClient) FetchHistoricalPrices(ctx context.Context, symbol string, limit int) ([]domain.PriceBar, error) {
	if limit <= 0 {
		limit = 2500
	}
	_, rawBars, err := c.fetchDailyPricesWithFqt(ctx, symbol, 0, limit)
	if err != nil {
		return nil, err
	}
	_, hfqBars, hfqErr := c.fetchDailyPricesWithFqt(ctx, symbol, 2, limit)
	if hfqErr == nil && len(hfqBars) > 0 {
		hfqByDate := make(map[string]float64, len(hfqBars))
		for _, b := range hfqBars {
			if b.Close > 0 {
				hfqByDate[b.Date.Format("2006-01-02")] = b.Close
			}
		}
		for i := range rawBars {
			if adj, ok := hfqByDate[rawBars[i].Date.Format("2006-01-02")]; ok && adj > 0 {
				rawBars[i].AdjClose = adj
			}
		}
	}
	return rawBars, nil
}

func (c *EastmoneyClient) fetchDailyPricesWithFqt(ctx context.Context, symbol string, fqt, limit int) (string, []domain.PriceBar, error) {
	secID, err := toEastmoneySecID(symbol)
	if err != nil {
		return "", nil, err
	}

	endpoint := fmt.Sprintf(
		"https://push2his.eastmoney.com/api/qt/stock/kline/get?secid=%s&fields1=f1,f2,f3,f4,f5,f6&fields2=f51,f52,f53,f54,f55,f56&klt=101&fqt=%d&end=20500101&lmt=%d",
		url.QueryEscape(secID), fqt, limit,
	)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; FinanceValueRadar/1.0)")
	req.Header.Set("Referer", "https://quote.eastmoney.com/")

	resp, err := DoWithRetry(ctx, c.httpClient, c.limiter, req, 3)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", nil, fmt.Errorf("Eastmoney kline HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed emKlineResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", nil, fmt.Errorf("decode Eastmoney kline: %w", err)
	}
	if parsed.Data == nil || len(parsed.Data.Klines) == 0 {
		return "", nil, fmt.Errorf("empty Eastmoney kline data for %s", symbol)
	}

	bars := make([]domain.PriceBar, 0, len(parsed.Data.Klines))
	for _, line := range parsed.Data.Klines {
		parts := strings.Split(line, ",")
		if len(parts) < 6 {
			continue
		}
		dt, err := time.Parse("2006-01-02", parts[0])
		if err != nil {
			continue
		}
		o, _ := strconv.ParseFloat(parts[1], 64)
		cl, _ := strconv.ParseFloat(parts[2], 64)
		hi, _ := strconv.ParseFloat(parts[3], 64)
		lo, _ := strconv.ParseFloat(parts[4], 64)
		vol, _ := strconv.ParseFloat(parts[5], 64)
		if cl <= 0 {
			continue
		}
		bars = append(bars, domain.PriceBar{
			Date:   dt,
			Open:   o,
			High:   hi,
			Low:    lo,
			Close:  cl,
			Volume: vol * 100, // Eastmoney reports lots (手), convert to shares
		})
	}
	if len(bars) == 0 {
		return "", nil, fmt.Errorf("no valid Eastmoney bars parsed for %s", symbol)
	}
	return parsed.Data.Name, bars, nil
}

type emFinanceResponse struct {
	Success *bool  `json:"success"`
	Message string `json:"message"`
	Result  *struct {
		Data []map[string]interface{} `json:"data"`
	} `json:"result"`
}

// fetchReportTable queries a specific Eastmoney datacenter financial report table for annual filings.
func (c *EastmoneyClient) fetchReportTable(ctx context.Context, reportName, secuCode string, pageSize int) ([]map[string]interface{}, error) {
	if strings.HasPrefix(reportName, "RPT_DMSK_FN_") {
		// Fetch up to 40 recent quarterly+annual rows (covers ~10 years) and keep annual (12-31) rows
		rows, err := c.fetchReportTableWithFilter(ctx, reportName, fmt.Sprintf(`(SECUCODE="%s")`, secuCode), pageSize*4)
		if err != nil {
			return nil, err
		}
		annual := make([]map[string]interface{}, 0, pageSize)
		for _, r := range rows {
			d := mapString(r, "REPORT_DATE")
			if len(d) >= 10 && strings.HasSuffix(d[:10], "-12-31") {
				annual = append(annual, r)
			}
		}
		if len(annual) == 0 {
			return nil, fmt.Errorf("no annual (12-31) rows returned from %s", reportName)
		}
		return annual, nil
	}
	return c.fetchReportTableWithFilter(ctx, reportName, fmt.Sprintf(`(SECUCODE="%s")(REPORT_TYPE="年报")`, secuCode), pageSize)
}

func (c *EastmoneyClient) fetchReportTableWithFilter(ctx context.Context, reportName, filter string, pageSize int) ([]map[string]interface{}, error) {
	return c.fetchReportTableSorted(ctx, reportName, filter, "REPORT_DATE", -1, pageSize)
}

func (c *EastmoneyClient) fetchReportTableSorted(ctx context.Context, reportName, filter, sortCol string, sortType, pageSize int) ([]map[string]interface{}, error) {
	endpoint := fmt.Sprintf(
		"https://datacenter-web.eastmoney.com/api/data/v1/get?reportName=%s&columns=ALL&filter=%s&pageNumber=1&pageSize=%d",
		url.QueryEscape(reportName),
		url.QueryEscape(filter),
		pageSize,
	)
	if sortCol != "" {
		endpoint += fmt.Sprintf("&sortColumns=%s&sortTypes=%d", url.QueryEscape(sortCol), sortType)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; FinanceValueRadar/1.0)")
	req.Header.Set("Referer", "https://emweb.securities.eastmoney.com/")

	resp, err := DoWithRetry(ctx, c.httpClient, c.limiter, req, 3)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("Eastmoney %s HTTP %d: %s", reportName, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed emFinanceResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decode Eastmoney %s: %w", reportName, err)
	}
	if parsed.Success != nil && !*parsed.Success {
		return nil, fmt.Errorf("Eastmoney %s error: %s", reportName, parsed.Message)
	}
	if parsed.Result == nil || len(parsed.Result.Data) == 0 {
		return nil, fmt.Errorf("no rows returned from %s", reportName)
	}
	return parsed.Result.Data, nil
}

// FetchAnnualReports retrieves real annual Income Statement, Balance Sheet, and Cash Flow Statement
// data for a China A-share via Eastmoney's official full F10 three-statement datacenter endpoints
// (with bank/financial fallback to RPT_F10_FINANCE_BBALANCE/BCASHFLOW and RPT_DMSK_FN_*).
// Missing line items are left at zero rather than fabricated from hardcoded ratios.
func (c *EastmoneyClient) FetchAnnualReports(ctx context.Context, symbol string) (domain.Stock, []domain.FinancialReport, error) {
	norm := NormalizeSymbol(symbol)
	secuCode := norm

	const maxYears = 10
	incRows, err := c.fetchReportTable(ctx, "RPT_F10_FINANCE_GINCOME", secuCode, maxYears)
	if err != nil {
		incRows, err = c.fetchReportTable(ctx, "RPT_DMSK_FN_INCOME", secuCode, maxYears)
		if err != nil {
			return domain.Stock{}, nil, fmt.Errorf("fetch income statement: %w", err)
		}
	}
	balRows, err := c.fetchReportTable(ctx, "RPT_F10_FINANCE_GBALANCE", secuCode, maxYears)
	if err != nil {
		balRows, err = c.fetchReportTable(ctx, "RPT_F10_FINANCE_BBALANCE", secuCode, maxYears)
		if err != nil {
			balRows, err = c.fetchReportTable(ctx, "RPT_DMSK_FN_BALANCE", secuCode, maxYears)
			if err != nil {
				return domain.Stock{}, nil, fmt.Errorf("fetch balance sheet: %w", err)
			}
		}
	}
	cfRows, err := c.fetchReportTable(ctx, "RPT_F10_FINANCE_GCASHFLOW", secuCode, maxYears)
	if err != nil {
		cfRows, err = c.fetchReportTable(ctx, "RPT_F10_FINANCE_BCASHFLOW", secuCode, maxYears)
		if err != nil {
			cfRows, err = c.fetchReportTable(ctx, "RPT_DMSK_FN_CASHFLOW", secuCode, maxYears)
			if err != nil {
				return domain.Stock{}, nil, fmt.Errorf("fetch cash flow statement: %w", err)
			}
		}
	}
	// Optional supplementary tables: main finance summary (EPS shares), industry + SOE ownership metadata, exact cash dividends
	mainRows, _ := c.fetchReportTable(ctx, "RPT_F10_FINANCE_MAINFINADATA", secuCode, maxYears)
	industryName := ""
	if metaRows, metaErr := c.fetchReportTableWithFilter(ctx, "RPT_DMSK_FN_BALANCE", fmt.Sprintf(`(SECUCODE="%s")`, secuCode), 1); metaErr == nil && len(metaRows) > 0 {
		industryName = mapString(metaRows[0], "INDUSTRY_NAME")
	}
	var ownership, actualCtrl, mainBusiness string
	var isSOEPtr *bool
	if orgRows, orgErr := c.fetchReportTableSorted(ctx, "RPT_F10_ORG_BASICINFO", fmt.Sprintf(`(SECUCODE="%s")`, secuCode), "", 0, 1); orgErr == nil && len(orgRows) > 0 {
		orgForm := strings.TrimSpace(mapString(orgRows[0], "ORG_FORM"))
		ctrlHolder := strings.TrimSpace(mapString(orgRows[0], "CONTROL_HOLDER"))
		actualCtrl = strings.TrimSpace(mapString(orgRows[0], "REAL_CONTROLER"))
		mainBusiness = strings.TrimSpace(mapString(orgRows[0], "MAIN_BUSINESS"))
		own, soe := ClassifyCNOwnership(orgForm, ctrlHolder, actualCtrl)
		ownership = own
		isSOEPtr = &soe
		if industryName == "" {
			industryName = strings.TrimSpace(mapString(orgRows[0], "BOARD_NAME_1LEVEL"))
		}
	}
	divRows, _ := c.fetchReportTableWithFilter(ctx, "RPT_SHAREBONUS_DET", fmt.Sprintf(`(SECUCODE="%s")`, secuCode), maxYears*3)
	divByFY := make(map[int]float64)
	divSharesByFY := make(map[int]float64)
	for _, r := range divRows {
		progress := mapString(r, "ASSIGN_PROGRESS")
		if strings.Contains(progress, "不分配") || strings.Contains(progress, "未通过") || strings.Contains(progress, "取消") {
			continue
		}
		d := mapString(r, "REPORT_DATE")
		if len(d) < 4 {
			continue
		}
		fy, convErr := strconv.Atoi(d[:4])
		if convErr != nil {
			continue
		}
		bonusPer10 := positiveVal(mapFloat(r, "PRETAX_BONUS_RMB"))
		totSh := positiveVal(mapFloat(r, "TOTAL_SHARES"))
		if totSh > 0 {
			divSharesByFY[fy] = totSh
		}
		if bonusPer10 > 0 && totSh > 0 {
			divByFY[fy] += (bonusPer10 / 10.0) * totSh
		}
	}

	indexByDate := func(rows []map[string]interface{}) map[string]map[string]interface{} {
		m := make(map[string]map[string]interface{}, len(rows))
		for _, r := range rows {
			d := mapString(r, "REPORT_DATE")
			if len(d) >= 10 {
				dateKey := d[:10]
				if _, exists := m[dateKey]; !exists {
					m[dateKey] = r
				}
			}
		}
		return m
	}

	incByDate := indexByDate(incRows)
	balByDate := indexByDate(balRows)
	cfByDate := indexByDate(cfRows)
	mainByDate := indexByDate(mainRows)

	var stockName string
	reports := make([]domain.FinancialReport, 0, len(incByDate))

	for dateKey, inc := range incByDate {
		bal, hasBal := balByDate[dateKey]
		cf, hasCF := cfByDate[dateKey]
		if !hasBal || !hasCF {
			continue
		}
		dt, err := time.Parse("2006-01-02", dateKey)
		if err != nil {
			continue
		}
		if stockName == "" {
			stockName = mapString(inc, "SECURITY_NAME_ABBR")
			if stockName == "" {
				stockName = mapString(bal, "SECURITY_NAME_ABBR")
			}
		}
		if industryName == "" {
			industryName = firstNonEmptyString(mapString(bal, "INDUSTRY_NAME"), mapString(inc, "INDUSTRY_NAME"))
		}

		// 1. Income Statement (利润表)
		rev := firstNonZero(inc, "TOTAL_OPERATE_INCOME", "OPERATE_INCOME")
		opCost := firstNonZero(inc, "OPERATE_COST")
		grossProfit := 0.0
		if rev > 0 && opCost > 0 && rev > opCost {
			grossProfit = rev - opCost
		}
		opInc := firstNonZero(inc, "OPERATE_PROFIT")
		pretaxInc := firstNonZero(inc, "TOTAL_PROFIT")
		netInc := firstNonZero(inc, "PARENT_NETPROFIT", "NETPROFIT")
		deductNI := mapFloat(inc, "DEDUCT_PARENT_NETPROFIT")
		intExp := math.Abs(firstNonZero(inc, "FE_INTEREST_EXPENSE", "INTEREST_EXPENSE"))
		intInc := positiveVal(mapFloat(inc, "FE_INTEREST_INCOME"))

		// 2. Balance Sheet (资产负债表)
		totalAssets := firstNonZero(bal, "TOTAL_ASSETS")
		currAssets := firstNonZero(bal, "TOTAL_CURRENT_ASSETS")
		cash := firstNonZero(bal, "MONETARYFUNDS")
		arVal := positiveVal(mapFloat(bal, "ACCOUNTS_RECE"))
		invVal := positiveVal(mapFloat(bal, "INVENTORY"))
		goodwillVal := positiveVal(mapFloat(bal, "GOODWILL"))
		totalLiab := firstNonZero(bal, "TOTAL_LIABILITIES")
		currLiab := firstNonZero(bal, "TOTAL_CURRENT_LIAB")
		minorityEquity := positiveVal(mapFloat(bal, "MINORITY_EQUITY"))
		equity := firstNonZero(bal, "TOTAL_PARENT_EQUITY")
		if equity == 0 {
			totalEq := firstNonZero(bal, "TOTAL_EQUITY")
			if totalEq > 0 {
				equity = totalEq - minorityEquity
			}
		}

		// Actual interest-bearing debt from balance sheet line items (never fabricated as % of liabilities)
		totalDebt := positiveVal(mapFloat(bal, "SHORT_LOAN")) +
			positiveVal(mapFloat(bal, "NONCURRENT_LIAB_1YEAR")) +
			positiveVal(mapFloat(bal, "LONG_LOAN")) +
			positiveVal(mapFloat(bal, "BOND_PAYABLE")) +
			positiveVal(mapFloat(bal, "LEASE_LIAB"))

		retainedEarnings := mapFloat(bal, "SURPLUS_RESERVE") + mapFloat(bal, "UNASSIGN_RPOFIT")

		// Shares Outstanding: prefer EPS-implied shares from main finance summary (accurate for non-1-CNY par value),
		// then dividend registry shares, then SHARE_CAPITAL (exact for standard 1-CNY par value A-shares).
		shares := 0.0
		if mainRow, ok := mainByDate[dateKey]; ok {
			eps := mapFloat(mainRow, "EPSJB")
			mainNI := mapFloat(mainRow, "PARENTNETPROFIT")
			if eps > 0 && mainNI > 0 {
				shares = mainNI / eps
			}
		}
		if shares <= 0 && divSharesByFY[dt.Year()] > 0 {
			shares = divSharesByFY[dt.Year()]
		}
		if shares <= 0 {
			shares = firstNonZero(bal, "SHARE_CAPITAL")
		}
		if rev <= 0 || shares <= 0 {
			continue
		}

		// 3. Cash Flow Statement (现金流量表)
		ocf := firstNonZero(cf, "NETCASH_OPERATE")
		capex := math.Abs(firstNonZero(cf, "CONSTRUCT_LONG_ASSET"))
		fcf := ocf - capex
		depr := positiveVal(firstNonZero(cf, "FA_IR_DEPR", "DEPRECIATION_AMORTIZATION")) +
			positiveVal(mapFloat(cf, "IA_AMORTIZE")) +
			positiveVal(mapFloat(cf, "LPE_AMORTIZE")) +
			positiveVal(mapFloat(cf, "USERIGHT_ASSET_AMORTIZE"))

		// Prefer exact cash dividend schedule from RPT_SHAREBONUS_DET; fallback to cash flow line minus interest
		divPaid := divByFY[dt.Year()]
		if divPaid == 0 {
			divAndInt := math.Abs(firstNonZero(cf, "ASSIGN_DIVIDEND_PORFIT"))
			if divAndInt > 0 {
				divPaid = math.Max(0, divAndInt-intExp)
			}
		}

		filingDate := parseCNNoticeDate(firstNonEmptyString(
			mapString(bal, "NOTICE_DATE"),
			mapString(inc, "NOTICE_DATE"),
			mapString(cf, "NOTICE_DATE"),
		))

		reports = append(reports, domain.FinancialReport{
			FiscalYear: dt.Year(),
			PeriodEnd:  dt,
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
				FreeCashFlow:       fcf,
				DividendsPaid:      divPaid,
			},
			BalanceSheet: domain.BalanceSheet{
				HasBalanceSheet:    totalAssets > 0,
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
		})
	}

	if len(reports) == 0 {
		return domain.Stock{}, nil, fmt.Errorf("could not assemble aligned three-statement annual reports for %s", symbol)
	}

	sort.Slice(reports, func(i, j int) bool {
		return reports[i].FiscalYear < reports[j].FiscalYear
	})

	if stockName == "" {
		stockName = norm
	}
	sector := industryName
	industry := industryName
	if sector == "" {
		sector = "A-Share"
		industry = "China Equity"
	}
	stock := domain.Stock{
		Symbol:           norm,
		Name:             stockName,
		Market:           domain.MarketCN,
		Sector:           sector,
		Industry:         industry,
		Currency:         "CNY",
		Ownership:        ownership,
		IsSOE:            isSOEPtr,
		ActualController: actualCtrl,
		MainBusiness:     mainBusiness,
	}
	return stock, reports, nil
}

func firstNonZero(m map[string]interface{}, keys ...string) float64 {
	for _, k := range keys {
		if v := mapFloat(m, k); v != 0 {
			return v
		}
	}
	return 0
}

func positiveVal(v float64) float64 {
	if v > 0 {
		return v
	}
	return 0
}

func toEastmoneySecID(symbol string) (string, error) {
	norm := NormalizeSymbol(symbol)
	parts := strings.Split(norm, ".")
	if len(parts) != 2 {
		return "", fmt.Errorf("invalid A-share symbol %s (expected e.g. 600519.SH or 000858.SZ)", symbol)
	}
	switch parts[1] {
	case "SH":
		return "1." + parts[0], nil
	case "SZ":
		return "0." + parts[0], nil
	default:
		return "", fmt.Errorf("unsupported China exchange suffix %s", parts[1])
	}
}

func mapFloat(m map[string]interface{}, key string) float64 {
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	switch x := v.(type) {
	case float64:
		return x
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	default:
		return 0
	}
}

func mapString(m map[string]interface{}, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}
