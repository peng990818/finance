package datasource

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"finance/internal/domain"
)

// SECEdgarClient fetches official US public financial statements from SEC EDGAR XBRL CompanyFacts API.
// No API key is required; SEC only requires a descriptive User-Agent header.
type SECEdgarClient struct {
	httpClient *http.Client
	userAgent  string
	limiter    *RateLimiter

	mu        sync.RWMutex
	tickerCIK map[string]secTickerEntry
}

type secTickerEntry struct {
	CIK    int    `json:"cik_str"`
	Ticker string `json:"ticker"`
	Title  string `json:"title"`
}

type secSubmissionMeta struct {
	SIC            string `json:"sic"`
	SICDescription string `json:"sicDescription"`
}

type secCompanyFacts struct {
	EntityName string `json:"entityName"`
	Facts      struct {
		USGAAP map[string]secFactConcept `json:"us-gaap"`
		IFRS   map[string]secFactConcept `json:"ifrs-full"`
		DEI    map[string]secFactConcept `json:"dei"`
	} `json:"facts"`
}

type secFactConcept struct {
	Units map[string][]secFactItem `json:"units"`
}

type secFactItem struct {
	Start string  `json:"start"`
	End   string  `json:"end"`
	Val   float64 `json:"val"`
	FY    int     `json:"fy"`
	FP    string  `json:"fp"`
	Form  string  `json:"form"`
	Filed string  `json:"filed"`
	Frame string  `json:"frame"`
}

type secAnnualPoint struct {
	Val         float64
	End         time.Time
	Filed       string
	TagPriority int
}

// NewSECEdgarClient constructs a client for SEC EDGAR.
func NewSECEdgarClient(userAgent string) *SECEdgarClient {
	if strings.TrimSpace(userAgent) == "" {
		userAgent = "FinanceValueRadar/1.0 (research@example.com)"
	}
	return &SECEdgarClient{
		httpClient: NewHTTPClient(20 * time.Second),
		userAgent:  userAgent,
		limiter:    NewRateLimiter(150 * time.Millisecond), // respects SEC 10 req/s fair-access cap
	}
}

// SetHTTPClient overrides the underlying HTTP client (useful for tests).
func (c *SECEdgarClient) SetHTTPClient(client *http.Client) {
	if client != nil {
		c.httpClient = client
	}
}

// SetMinDelay overrides the inter-request rate limit delay (useful for tests).
func (c *SECEdgarClient) SetMinDelay(d time.Duration) {
	if c.limiter != nil {
		c.limiter.SetMinDelay(d)
	}
}

func (c *SECEdgarClient) getJSON(ctx context.Context, url string, dst interface{}) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := DoWithRetry(ctx, c.httpClient, c.limiter, req, 3)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("SEC EDGAR HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(resp.Body).Decode(dst)
}

func (c *SECEdgarClient) resolveCIK(ctx context.Context, ticker string) (secTickerEntry, error) {
	upper := strings.ToUpper(strings.TrimSpace(ticker))

	c.mu.RLock()
	if c.tickerCIK != nil {
		if entry, ok := c.tickerCIK[upper]; ok {
			c.mu.RUnlock()
			return entry, nil
		}
	}
	c.mu.RUnlock()

	var raw map[string]secTickerEntry
	if err := c.getJSON(ctx, "https://www.sec.gov/files/company_tickers.json", &raw); err != nil {
		return secTickerEntry{}, fmt.Errorf("fetch SEC ticker map: %w", err)
	}

	mapped := make(map[string]secTickerEntry, len(raw))
	for _, entry := range raw {
		mapped[strings.ToUpper(entry.Ticker)] = entry
	}

	c.mu.Lock()
	c.tickerCIK = mapped
	c.mu.Unlock()

	entry, ok := mapped[upper]
	if !ok {
		return secTickerEntry{}, fmt.Errorf("ticker %s not found in SEC EDGAR", upper)
	}
	return entry, nil
}

// FetchAnnualReports fetches up to 10 recent annual (10-K / 20-F) financial reports from SEC EDGAR.
func (c *SECEdgarClient) FetchAnnualReports(ctx context.Context, symbol string) (domain.Stock, []domain.FinancialReport, error) {
	entry, err := c.resolveCIK(ctx, symbol)
	if err != nil {
		return domain.Stock{}, nil, err
	}

	url := fmt.Sprintf("https://data.sec.gov/api/xbrl/companyfacts/CIK%010d.json", entry.CIK)
	var facts secCompanyFacts
	if err := c.getJSON(ctx, url, &facts); err != nil {
		return domain.Stock{}, nil, fmt.Errorf("fetch SEC companyfacts for %s: %w", symbol, err)
	}

	// Merge us-gaap and ifrs-full taxonomies (us-gaap takes precedence when both exist).
	concepts := facts.Facts.USGAAP
	if len(concepts) == 0 {
		concepts = facts.Facts.IFRS
	}
	ccy := detectPrimaryCurrencyUnit(concepts)

	rev := extractAnnualFlowSeries(concepts, []string{
		"RevenueFromContractWithCustomerExcludingAssessedTax",
		"Revenues",
		"SalesRevenueNet",
		"SalesRevenueGoodsNet",
		"Revenue",
	}, ccy)
	gp := extractAnnualFlowSeries(concepts, []string{"GrossProfit"}, ccy)
	costOfRev := extractAnnualFlowSeries(concepts, []string{
		"CostOfGoodsAndServicesSold",
		"CostOfRevenue",
		"CostOfGoodsSold",
		"CostOfSales",
	}, ccy)
	opInc := extractAnnualFlowSeries(concepts, []string{"OperatingIncomeLoss", "ProfitLossFromOperatingActivities"}, ccy)
	pretaxInc := extractAnnualFlowSeries(concepts, []string{
		"IncomeLossFromContinuingOperationsBeforeIncomeTaxesExtraordinaryItemsNoncontrollingInterest",
		"ProfitLossBeforeTax",
	}, ccy)
	netInc := extractAnnualFlowSeries(concepts, []string{"NetIncomeLoss", "ProfitLoss", "ProfitLossAttributableToOwnersOfParent"}, ccy)
	intExp := extractAnnualFlowSeries(concepts, []string{"InterestExpense", "InterestExpenseDebt", "FinanceCosts"}, ccy)
	depr := extractAnnualFlowSeries(concepts, []string{
		"DepreciationDepletionAndAmortization",
		"DepreciationAndAmortization",
		"DepreciationAmortisationAndImpairmentLossReversalOfImpairmentLossRecognisedInProfitOrLoss",
	}, ccy)
	ocf := extractAnnualFlowSeries(concepts, []string{
		"NetCashProvidedByUsedInOperatingActivities",
		"CashFlowsFromUsedInOperatingActivities",
	}, ccy)
	capex := extractAnnualFlowSeries(concepts, []string{
		"PaymentsToAcquirePropertyPlantAndEquipment",
		"PaymentsToAcquireProductiveAssets",
		"PurchaseOfPropertyPlantAndEquipmentClassifiedAsInvestingActivities",
	}, ccy)
	div := extractAnnualFlowSeries(concepts, []string{
		"PaymentsOfDividends",
		"PaymentsOfDividendsCommonStock",
		"DividendsPaidClassifiedAsFinancingActivities",
	}, ccy)
	repurch := extractAnnualFlowSeries(concepts, []string{
		"PaymentsForRepurchaseOfCommonStock",
		"PurchaseOfTreasuryShares",
	}, ccy)
	sbc := extractAnnualFlowSeries(concepts, []string{
		"ShareBasedCompensation",
		"AllocatedShareBasedCompensationExpense",
	}, ccy)

	totAssets := extractAnnualInstantSeries(concepts, []string{"Assets"}, ccy)
	currAssets := extractAnnualInstantSeries(concepts, []string{"AssetsCurrent", "CurrentAssets"}, ccy)
	goodwill := extractAnnualInstantSeries(concepts, []string{"Goodwill"}, ccy)
	cash := extractAnnualInstantSeries(concepts, []string{
		"CashAndCashEquivalentsAtCarryingValue",
		"CashCashEquivalentsAndShortTermInvestments",
		"CashAndCashEquivalents",
	}, ccy)
	totLiab := extractAnnualInstantSeries(concepts, []string{"Liabilities"}, ccy)
	currLiab := extractAnnualInstantSeries(concepts, []string{"LiabilitiesCurrent", "CurrentLiabilities"}, ccy)

	// Separate non-current LT debt vs combined LT debt to prevent double-counting LongTermDebtCurrent.
	longDebtNonCurrent := extractAnnualInstantSeries(concepts, []string{"LongTermDebtNoncurrent", "NoncurrentPortionOfNoncurrentBorrowings"}, ccy)
	longDebtCombined := extractAnnualInstantSeries(concepts, []string{"LongTermDebt"}, ccy)
	shortDebtExclCurrentLT := extractAnnualInstantSeries(concepts, []string{"ShortTermBorrowings", "DebtCurrent"}, ccy)
	longDebtCurrent := extractAnnualInstantSeries(concepts, []string{"LongTermDebtCurrent", "CurrentPortionOfLongtermBorrowings"}, ccy)

	equity := extractAnnualInstantSeries(concepts, []string{
		"StockholdersEquity",
		"StockholdersEquityIncludingPortionAttributableToNoncontrollingInterest",
		"Equity",
		"EquityAttributableToOwnersOfParent",
	}, ccy)
	minorityEq := extractAnnualInstantSeries(concepts, []string{
		"MinorityInterest",
		"StockholdersEquityAttributableToNoncontrollingInterest",
		"NoncontrollingInterests",
	}, ccy)
	retained := extractAnnualInstantSeries(concepts, []string{
		"RetainedEarningsAccumulatedDeficit",
		"RetainedEarnings",
	}, ccy)

	shares := extractAnnualInstantSeries(concepts, []string{"CommonStockSharesOutstanding"}, "shares")
	if len(shares) == 0 {
		shares = extractAnnualInstantSeries(facts.Facts.DEI, []string{"EntityCommonStockSharesOutstanding"}, "shares")
	}
	if len(shares) == 0 {
		shares = extractAnnualFlowSeries(concepts, []string{"WeightedAverageNumberOfDilutedSharesOutstanding"}, "shares")
	}

	// Collect all fiscal years that have at least revenue or net income
	yearSet := make(map[int]bool)
	for fy := range rev {
		yearSet[fy] = true
	}
	for fy := range netInc {
		yearSet[fy] = true
	}

	years := make([]int, 0, len(yearSet))
	for fy := range yearSet {
		years = append(years, fy)
	}
	sort.Ints(years)
	if len(years) > 10 {
		years = years[len(years)-10:]
	}

	reports := make([]domain.FinancialReport, 0, len(years))
	for _, fy := range years {
		// Resolve actual fiscal period end date (critical for non-calendar FY split adjustment)
		periodEnd := resolvePeriodEnd(fy, rev[fy], netInc[fy], totAssets[fy])

		grossProfit := gp[fy].Val
		if grossProfit == 0 && rev[fy].Val > 0 && costOfRev[fy].Val > 0 {
			grossProfit = rev[fy].Val - costOfRev[fy].Val
		}

		// Compute TotalDebt without double-counting current portion of long-term debt
		var totalDebt float64
		if longDebtNonCurrent[fy].Val > 0 {
			totalDebt = longDebtNonCurrent[fy].Val + shortDebtExclCurrentLT[fy].Val + longDebtCurrent[fy].Val
		} else if longDebtCombined[fy].Val > 0 {
			totalDebt = longDebtCombined[fy].Val + shortDebtExclCurrentLT[fy].Val
		} else {
			totalDebt = shortDebtExclCurrentLT[fy].Val + longDebtCurrent[fy].Val
		}

		capexVal := math.Abs(capex[fy].Val)
		divVal := math.Abs(div[fy].Val)
		repurchVal := math.Abs(repurch[fy].Val)
		intExpVal := math.Abs(intExp[fy].Val)
		filingDate := parseSECFiledDate(rev[fy].Filed, netInc[fy].Filed, totAssets[fy].Filed)

		r := domain.FinancialReport{
			FiscalYear: fy,
			PeriodEnd:  periodEnd,
			FilingDate: filingDate,
			PeriodType: "FY",
			IncomeStatement: domain.IncomeStatement{
				Revenue:         rev[fy].Val,
				GrossProfit:     grossProfit,
				OperatingIncome: opInc[fy].Val,
				PretaxIncome:    pretaxInc[fy].Val,
				NetIncome:       netInc[fy].Val,
				InterestExpense: intExpVal,
				Depreciation:    math.Abs(depr[fy].Val),
			},
			CashFlowStatement: domain.CashFlowStatement{
				OperatingCashFlow:  ocf[fy].Val,
				CapitalExpenditure: capexVal,
				FreeCashFlow:       ocf[fy].Val - capexVal,
				DividendsPaid:      divVal,
				ShareRepurchases:   repurchVal,
				StockBasedComp:     positiveVal(sbc[fy].Val),
			},
			BalanceSheet: domain.BalanceSheet{
				HasBalanceSheet:    totAssets[fy].Val > 0,
				TotalAssets:        totAssets[fy].Val,
				CurrentAssets:      currAssets[fy].Val,
				CashAndEquivalents: cash[fy].Val,
				Goodwill:           positiveVal(goodwill[fy].Val),
				TotalLiabilities:   totLiab[fy].Val,
				CurrentLiabilities: currLiab[fy].Val,
				TotalDebt:          totalDebt,
				ShareholdersEquity: equity[fy].Val,
				MinorityEquity:     positiveVal(minorityEq[fy].Val),
				RetainedEarnings:   retained[fy].Val,
				SharesOutstanding:  shares[fy].Val,
			},
		}
		if r.TotalLiabilities == 0 && r.TotalAssets > r.ShareholdersEquity {
			r.TotalLiabilities = r.TotalAssets - r.ShareholdersEquity
		}
		if r.Revenue > 0 && r.SharesOutstanding > 0 {
			reports = append(reports, r)
		}
	}

	if len(reports) == 0 {
		return domain.Stock{}, nil, fmt.Errorf("no usable 10-K/20-F reports parsed for %s", symbol)
	}

	// Best-effort TTM report from trailing 4 quarters (10-Q) when newer than latest annual report
	if ttm, ok := buildSECTTMReport(concepts, facts.Facts.DEI, reports[len(reports)-1], ccy); ok {
		reports = append(reports, ttm)
	}

	name := facts.EntityName
	if name == "" {
		name = entry.Title
	}
	sector, industry := c.fetchSectorAndIndustry(ctx, entry.CIK)
	stock := domain.Stock{
		Symbol:   strings.ToUpper(symbol),
		Name:     name,
		Market:   domain.MarketUS,
		Sector:   sector,
		Industry: industry,
		Currency: ccy,
	}
	return stock, reports, nil
}

// detectPrimaryCurrencyUnit inspects core revenue/asset concepts to determine the reporting currency
// (defaults to "USD", but supports "EUR", "CNY", "JPY", "GBP", "CAD", "CHF", "TWD", etc. for 20-F filers).
func detectPrimaryCurrencyUnit(concepts map[string]secFactConcept) string {
	probeTags := []string{
		"RevenueFromContractWithCustomerExcludingAssessedTax",
		"Revenues",
		"SalesRevenueNet",
		"Revenue",
		"Assets",
	}
	for _, tag := range probeTags {
		c, ok := concepts[tag]
		if !ok {
			continue
		}
		if len(c.Units["USD"]) > 0 {
			return "USD"
		}
		for unit, items := range c.Units {
			if unit != "" && unit != "shares" && unit != "pure" && len(items) > 0 {
				return unit
			}
		}
	}
	return "USD"
}

func parseSECFiledDate(candidates ...string) time.Time {
	for _, s := range candidates {
		s = strings.TrimSpace(s)
		if len(s) >= 10 {
			if t, err := time.Parse("2006-01-02", s[:10]); err == nil {
				return t
			}
		}
	}
	return time.Time{}
}

func (c *SECEdgarClient) fetchSectorAndIndustry(ctx context.Context, cik int) (string, string) {
	url := fmt.Sprintf("https://data.sec.gov/submissions/CIK%010d.json", cik)
	var meta secSubmissionMeta
	if err := c.getJSON(ctx, url, &meta); err != nil {
		return "US Equity", "Public Listed"
	}
	industry := strings.TrimSpace(meta.SICDescription)
	if industry == "" {
		industry = "Public Listed"
	}
	return mapSICToSector(meta.SIC, industry), industry
}

// mapSICToSector maps a 4-digit SEC SIC code into a standard GICS-equivalent sector.
func mapSICToSector(sic, desc string) string {
	upperDesc := strings.ToUpper(desc)
	if strings.Contains(upperDesc, "REAL ESTATE INVESTMENT TRUST") || sic == "6798" {
		return "Real Estate"
	}
	if len(sic) < 2 {
		return "US Equity"
	}
	prefix2 := sic[:2]
	switch {
	case prefix2 == "60" || prefix2 == "61" || prefix2 == "62" || prefix2 == "63" || prefix2 == "64" || prefix2 == "67":
		return "Financials"
	case prefix2 == "65":
		return "Real Estate"
	case prefix2 == "13" || prefix2 == "29":
		return "Energy"
	case prefix2 == "49":
		return "Utilities"
	case prefix2 == "48":
		return "Communication Services"
	case prefix2 == "28" && (strings.Contains(upperDesc, "PHARMA") || strings.Contains(upperDesc, "BIOLOG") || strings.Contains(upperDesc, "MEDIC")),
		prefix2 == "38" && strings.Contains(upperDesc, "MEDICAL"),
		prefix2 == "80":
		return "Healthcare"
	case prefix2 == "35" && (strings.Contains(upperDesc, "COMPUTER") || strings.Contains(upperDesc, "ELECTRON")),
		prefix2 == "36" && (strings.Contains(upperDesc, "SEMICONDUCTOR") || strings.Contains(upperDesc, "ELECTRON") || strings.Contains(upperDesc, "COMPUTER")),
		prefix2 == "73":
		return "Technology"
	case prefix2 == "20" || prefix2 == "21" || prefix2 == "54":
		return "Consumer Staples"
	case prefix2 == "23" || prefix2 == "37" || prefix2 == "52" || prefix2 == "53" || prefix2 == "55" || prefix2 == "56" || prefix2 == "57" || prefix2 == "58" || prefix2 == "59" || prefix2 == "70" || prefix2 == "79":
		return "Consumer Discretionary"
	case prefix2 == "10" || prefix2 == "12" || prefix2 == "14" || prefix2 == "24" || prefix2 == "26" || prefix2 == "28" || prefix2 == "32" || prefix2 == "33":
		return "Materials"
	case prefix2 == "15" || prefix2 == "16" || prefix2 == "17" || prefix2 == "34" || prefix2 == "35" || prefix2 == "36" || prefix2 == "38" || prefix2 == "40" || prefix2 == "42" || prefix2 == "44" || prefix2 == "45" || prefix2 == "47":
		return "Industrials"
	default:
		return "US Equity"
	}
}

// buildSECTTMReport constructs a trailing-12-month (TTM) report from the 4 most recent single-quarter
// facts (10-Q / 10-K) if the latest quarter ends more than 45 days after the latest annual report.
func buildSECTTMReport(concepts, dei map[string]secFactConcept, latestFY domain.FinancialReport, ccy string) (domain.FinancialReport, bool) {
	if ccy == "" {
		ccy = "USD"
	}
	revSum, revEnd, ok := sumLatest4Quarters(concepts, []string{
		"RevenueFromContractWithCustomerExcludingAssessedTax",
		"Revenues",
		"SalesRevenueNet",
		"Revenue",
	}, ccy)
	if !ok || revSum <= 0 || !revEnd.After(latestFY.PeriodEnd.AddDate(0, 0, 45)) {
		return domain.FinancialReport{}, false
	}

	niSum, _, niOK := sumLatest4Quarters(concepts, []string{"NetIncomeLoss", "ProfitLoss"}, ccy)
	if !niOK {
		return domain.FinancialReport{}, false
	}
	gpSum, _, _ := sumLatest4Quarters(concepts, []string{"GrossProfit"}, ccy)
	costSum, _, _ := sumLatest4Quarters(concepts, []string{"CostOfGoodsAndServicesSold", "CostOfRevenue"}, ccy)
	if gpSum == 0 && costSum > 0 {
		gpSum = revSum - costSum
	}
	opSum, _, _ := sumLatest4Quarters(concepts, []string{"OperatingIncomeLoss"}, ccy)
	intSum, _, _ := sumLatest4Quarters(concepts, []string{"InterestExpense", "InterestExpenseDebt"}, ccy)
	deprSum, _, _ := sumLatest4Quarters(concepts, []string{"DepreciationDepletionAndAmortization", "DepreciationAndAmortization"}, ccy)
	ocfSum, _, ocfOK := sumLatest4Quarters(concepts, []string{"NetCashProvidedByUsedInOperatingActivities"}, ccy)
	capexSum, _, capexOK := sumLatest4Quarters(concepts, []string{"PaymentsToAcquirePropertyPlantAndEquipment", "PaymentsToAcquireProductiveAssets"}, ccy)
	divSum, _, divOK := sumLatest4Quarters(concepts, []string{"PaymentsOfDividends", "PaymentsOfDividendsCommonStock"}, ccy)
	repurchSum, _, repurchOK := sumLatest4Quarters(concepts, []string{"PaymentsForRepurchaseOfCommonStock"}, ccy)

	// Fallback to latest FY cash flows if quarterly cash flow items are only reported YTD (not single-quarter)
	if !ocfOK {
		ocfSum = latestFY.OperatingCashFlow
	}
	if !capexOK {
		capexSum = latestFY.CapitalExpenditure
	}
	if !divOK {
		divSum = latestFY.DividendsPaid
	}
	if !repurchOK {
		repurchSum = latestFY.ShareRepurchases
	}

	// Latest balance sheet snapshot (from 10-Q or 10-K)
	totAssets := latestInstantVal(concepts, []string{"Assets"}, ccy, latestFY.TotalAssets)
	currAssets := latestInstantVal(concepts, []string{"AssetsCurrent"}, ccy, latestFY.CurrentAssets)
	cash := latestInstantVal(concepts, []string{"CashAndCashEquivalentsAtCarryingValue", "CashCashEquivalentsAndShortTermInvestments"}, ccy, latestFY.CashAndEquivalents)
	totLiab := latestInstantVal(concepts, []string{"Liabilities"}, ccy, latestFY.TotalLiabilities)
	currLiab := latestInstantVal(concepts, []string{"LiabilitiesCurrent"}, ccy, latestFY.CurrentLiabilities)
	equity := latestInstantVal(concepts, []string{"StockholdersEquity"}, ccy, latestFY.ShareholdersEquity)
	retained := latestInstantVal(concepts, []string{"RetainedEarningsAccumulatedDeficit", "RetainedEarnings"}, ccy, latestFY.RetainedEarnings)
	shares := latestInstantVal(concepts, []string{"CommonStockSharesOutstanding"}, "shares", 0)
	if shares <= 0 {
		shares = latestInstantVal(dei, []string{"EntityCommonStockSharesOutstanding"}, "shares", latestFY.SharesOutstanding)
	}
	if shares <= 0 {
		return domain.FinancialReport{}, false
	}

	ltNonCurr := latestInstantVal(concepts, []string{"LongTermDebtNoncurrent"}, ccy, 0)
	ltCombined := latestInstantVal(concepts, []string{"LongTermDebt"}, ccy, 0)
	stExcl := latestInstantVal(concepts, []string{"ShortTermBorrowings", "DebtCurrent"}, ccy, 0)
	ltCurr := latestInstantVal(concepts, []string{"LongTermDebtCurrent"}, ccy, 0)
	totalDebt := latestFY.TotalDebt
	if ltNonCurr > 0 {
		totalDebt = ltNonCurr + stExcl + ltCurr
	} else if ltCombined > 0 {
		totalDebt = ltCombined + stExcl
	} else if stExcl > 0 || ltCurr > 0 {
		totalDebt = stExcl + ltCurr
	}

	capexVal := math.Abs(capexSum)
	return domain.FinancialReport{
		FiscalYear: revEnd.Year(),
		PeriodEnd:  revEnd,
		PeriodType: "TTM",
		IncomeStatement: domain.IncomeStatement{
			Revenue:         revSum,
			GrossProfit:     gpSum,
			OperatingIncome: opSum,
			NetIncome:       niSum,
			InterestExpense: math.Abs(intSum),
			Depreciation:    math.Abs(deprSum),
		},
		CashFlowStatement: domain.CashFlowStatement{
			OperatingCashFlow:  ocfSum,
			CapitalExpenditure: capexVal,
			FreeCashFlow:       ocfSum - capexVal,
			DividendsPaid:      math.Abs(divSum),
			ShareRepurchases:   math.Abs(repurchSum),
		},
		BalanceSheet: domain.BalanceSheet{
			HasBalanceSheet:    totAssets > 0,
			TotalAssets:        totAssets,
			CurrentAssets:      currAssets,
			CashAndEquivalents: cash,
			TotalLiabilities:   totLiab,
			CurrentLiabilities: currLiab,
			TotalDebt:          totalDebt,
			ShareholdersEquity: equity,
			RetainedEarnings:   retained,
			SharesOutstanding:  shares,
		},
	}, true
}

func sumLatest4Quarters(concepts map[string]secFactConcept, tags []string, unit string) (float64, time.Time, bool) {
	byEnd := make(map[string]secAnnualPoint)
	for prio, tag := range tags {
		concept, ok := concepts[tag]
		if !ok {
			continue
		}
		items, ok := concept.Units[unit]
		if !ok {
			continue
		}
		for _, item := range items {
			if item.Form != "10-Q" && item.Form != "10-Q/A" && item.Form != "10-K" && item.Form != "10-K/A" {
				continue
			}
			if item.Start == "" || item.End == "" {
				continue
			}
			s, err1 := time.Parse("2006-01-02", item.Start)
			e, err2 := time.Parse("2006-01-02", item.End)
			if err1 != nil || err2 != nil {
				continue
			}
			// Single-quarter duration: ~70 to 110 days
			days := e.Sub(s).Hours() / 24.0
			if days < 70 || days > 110 {
				continue
			}
			key := e.Format("2006-01")
			cand := secAnnualPoint{Val: item.Val, End: e, Filed: item.Filed, TagPriority: prio}
			if shouldReplacePoint(byEnd[key], cand) {
				byEnd[key] = cand
			}
		}
	}
	if len(byEnd) < 4 {
		return 0, time.Time{}, false
	}
	pts := make([]secAnnualPoint, 0, len(byEnd))
	for _, p := range byEnd {
		pts = append(pts, p)
	}
	sort.Slice(pts, func(i, j int) bool {
		return pts[i].End.After(pts[j].End)
	})
	// Verify the 4 latest quarters span roughly 1 year (~240-330 days between Q-3 end and Q0 end)
	spanDays := pts[0].End.Sub(pts[3].End).Hours() / 24.0
	if spanDays < 240 || spanDays > 330 {
		return 0, time.Time{}, false
	}
	sum := pts[0].Val + pts[1].Val + pts[2].Val + pts[3].Val
	return sum, pts[0].End, true
}

func latestInstantVal(concepts map[string]secFactConcept, tags []string, unit string, fallback float64) float64 {
	var best secAnnualPoint
	for prio, tag := range tags {
		concept, ok := concepts[tag]
		if !ok {
			continue
		}
		items, ok := concept.Units[unit]
		if !ok {
			continue
		}
		for _, item := range items {
			if item.Form != "10-Q" && item.Form != "10-Q/A" && item.Form != "10-K" && item.Form != "10-K/A" {
				continue
			}
			if item.End == "" {
				continue
			}
			e, err := time.Parse("2006-01-02", item.End)
			if err != nil {
				continue
			}
			cand := secAnnualPoint{Val: item.Val, End: e, Filed: item.Filed, TagPriority: prio}
			if best.End.IsZero() || cand.End.After(best.End) || (cand.End.Equal(best.End) && shouldReplacePoint(best, cand)) {
				best = cand
			}
		}
	}
	if best.End.IsZero() {
		return fallback
	}
	return best.Val
}

func resolvePeriodEnd(fy int, candidates ...secAnnualPoint) time.Time {
	for _, c := range candidates {
		if !c.End.IsZero() {
			return c.End
		}
	}
	return time.Date(fy, 12, 31, 0, 0, 0, 0, time.UTC)
}

func isAnnualForm(form string) bool {
	switch form {
	case "10-K", "10-K/A", "20-F", "20-F/A":
		return true
	default:
		return false
	}
}

// fiscalYearFromEnd maps an XBRL period end date to its true fiscal year.
// For 52/53-week calendars that close in the first week of January (e.g. Jan 1-7),
// the period belongs to the preceding fiscal year.
func fiscalYearFromEnd(end time.Time) int {
	if end.Month() == time.January && end.Day() <= 7 {
		return end.Year() - 1
	}
	return end.Year()
}

// extractAnnualFlowSeries extracts full-year (~330-400 day) flow facts (Income Statement / Cash Flow)
// keyed by the fact's actual period end year (NOT item.FY, which in SEC companyfacts is the filing's
// fiscal year and causes comparative prior-year rows to overwrite current-year rows).
func extractAnnualFlowSeries(concepts map[string]secFactConcept, tags []string, unit string) map[int]secAnnualPoint {
	res := make(map[int]secAnnualPoint)

	for prio, tag := range tags {
		concept, ok := concepts[tag]
		if !ok {
			continue
		}
		items, ok := concept.Units[unit]
		if !ok {
			continue
		}
		for _, item := range items {
			if !isAnnualForm(item.Form) {
				continue
			}
			if item.Start == "" || item.End == "" {
				continue
			}
			startDt, err1 := time.Parse("2006-01-02", item.Start)
			endDt, err2 := time.Parse("2006-01-02", item.End)
			if err1 != nil || err2 != nil {
				continue
			}
			// Guard against quarterly (90d) or 9-month (270d) segments embedded inside 10-K filings
			days := endDt.Sub(startDt).Hours() / 24.0
			if days < 330 || days > 400 {
				continue
			}
			fy := fiscalYearFromEnd(endDt)
			if fy < 2015 {
				continue
			}

			cand := secAnnualPoint{
				Val:         item.Val,
				End:         endDt,
				Filed:       item.Filed,
				TagPriority: prio,
			}
			if shouldReplacePoint(res[fy], cand) {
				res[fy] = cand
			}
		}
	}
	return res
}

// extractAnnualInstantSeries extracts balance-sheet / point-in-time facts from annual filings,
// keyed by the fact's actual period end year rather than filing FY.
func extractAnnualInstantSeries(concepts map[string]secFactConcept, tags []string, unit string) map[int]secAnnualPoint {
	res := make(map[int]secAnnualPoint)

	for prio, tag := range tags {
		concept, ok := concepts[tag]
		if !ok {
			continue
		}
		items, ok := concept.Units[unit]
		if !ok {
			continue
		}
		for _, item := range items {
			if !isAnnualForm(item.Form) {
				continue
			}
			if item.End == "" {
				continue
			}
			endDt, err := time.Parse("2006-01-02", item.End)
			if err != nil {
				continue
			}
			fy := fiscalYearFromEnd(endDt)
			if fy < 2015 {
				continue
			}

			cand := secAnnualPoint{
				Val:         item.Val,
				End:         endDt,
				Filed:       item.Filed,
				TagPriority: prio,
			}
			if shouldReplacePoint(res[fy], cand) {
				res[fy] = cand
			}
		}
	}
	return res
}

func shouldReplacePoint(prev, cand secAnnualPoint) bool {
	if prev.End.IsZero() {
		return true
	}
	// Higher-priority tag (lower index) wins over lower-priority fallback tag
	if cand.TagPriority != prev.TagPriority {
		return cand.TagPriority < prev.TagPriority
	}
	// Within the same tag, prefer the most recently filed (captures restatements), then later period end
	if cand.Filed != prev.Filed {
		return cand.Filed > prev.Filed
	}
	return cand.End.After(prev.End)
}
