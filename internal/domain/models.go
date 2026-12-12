package domain

import "time"

// Market identifies the equity exchange / region (e.g. CN, US, HK).
type Market string

const (
	MarketCN Market = "CN"
	MarketUS Market = "US"
	MarketHK Market = "HK"
)

// Stock holds static company profile metadata.
type Stock struct {
	Symbol           string `json:"symbol"`
	Name             string `json:"name"`
	Market           Market `json:"market"`
	Sector           string `json:"sector"`
	Industry         string `json:"industry"`
	Currency         string `json:"currency"`
	Ownership        string `json:"ownership,omitempty"`         // CN: 央企 / 地方国企 / 民营企业 / 外资港澳台 / 公众无实控
	IsSOE            *bool  `json:"is_soe,omitempty"`            // CN: true=国有, false=非国有
	ActualController string `json:"actual_controller,omitempty"` // 实际控制人
	MainBusiness     string `json:"main_business,omitempty"`     // 主营业务简述
}

// =============================================================================
// Stage 1: 六维数据收集领域模型
// (1) 利润表  (2) 现金流量表  (3) 资产负债表
// (4) 行情估值快照  (5) 分红回购记录  (6) 股价相关信息
// =============================================================================

// IncomeStatement represents the consolidated Income Statement (利润表).
type IncomeStatement struct {
	Revenue         float64 `json:"revenue"`
	GrossProfit     float64 `json:"gross_profit"`
	OperatingIncome float64 `json:"operating_income"`
	PretaxIncome    float64 `json:"pretax_income,omitempty"`     // 利润总额 / EBT
	NetIncome       float64 `json:"net_income"`                  // 归母净利润
	DeductNetIncome float64 `json:"deduct_net_income,omitempty"` // 扣非归母净利润 (A股经常性利润)
	InterestExpense float64 `json:"interest_expense"`
	InterestIncome  float64 `json:"interest_income,omitempty"`
	Depreciation    float64 `json:"depreciation"`
}

// CashFlowStatement represents the consolidated Cash Flow Statement (现金流量表).
type CashFlowStatement struct {
	OperatingCashFlow  float64 `json:"operating_cash_flow"`
	CapitalExpenditure float64 `json:"capital_expenditure"`         // Positive cash outflow for CapEx
	FreeCashFlow       float64 `json:"free_cash_flow"`              // OperatingCashFlow - CapitalExpenditure
	DividendsPaid      float64 `json:"dividends_paid"`              // Positive cash outflow for cash dividends
	ShareRepurchases   float64 `json:"share_repurchases,omitempty"` // Positive cash spent on share buybacks
	StockBasedComp     float64 `json:"stock_based_comp,omitempty"`  // Stock-Based Compensation (SBC)
}

// BalanceSheet represents the consolidated Balance Sheet (资产负债表).
type BalanceSheet struct {
	HasBalanceSheet    bool    `json:"has_balance_sheet,omitempty"`
	TotalAssets        float64 `json:"total_assets"`
	CurrentAssets      float64 `json:"current_assets"`
	CashAndEquivalents float64 `json:"cash_and_equivalents"`
	AccountsReceivable float64 `json:"accounts_receivable,omitempty"`
	Inventory          float64 `json:"inventory,omitempty"`
	Goodwill           float64 `json:"goodwill,omitempty"`
	TotalLiabilities   float64 `json:"total_liabilities"`
	CurrentLiabilities float64 `json:"current_liabilities"`
	TotalDebt          float64 `json:"total_debt"`
	ShareholdersEquity float64 `json:"shareholders_equity"`
	MinorityEquity     float64 `json:"minority_equity,omitempty"`
	RetainedEarnings   float64 `json:"retained_earnings,omitempty"`
	SharesOutstanding  float64 `json:"shares_outstanding"`
}

// FinancialReport combines the three core financial statements for one fiscal period.
type FinancialReport struct {
	FiscalYear int       `json:"fiscal_year"`
	PeriodEnd  time.Time `json:"period_end"`
	FilingDate time.Time `json:"filing_date,omitempty"`
	PeriodType string    `json:"period_type"` // "FY" or "TTM"

	IncomeStatement
	CashFlowStatement
	BalanceSheet
}

// PriceBar represents one trading day's OHLCV bar.
type PriceBar struct {
	Date     time.Time `json:"date"`
	Open     float64   `json:"open"`
	High     float64   `json:"high"`
	Low      float64   `json:"low"`
	Close    float64   `json:"close"`
	AdjClose float64   `json:"adj_close,omitempty"`
	Volume   float64   `json:"volume"`
}

// QuoteSnapshot holds real-time or cached valuation & market cap metrics (行情估值快照).
type QuoteSnapshot struct {
	Symbol    string    `json:"symbol"`
	Price     float64   `json:"price"`
	MarketCap float64   `json:"market_cap"`
	PE        float64   `json:"pe,omitempty"`
	PB        float64   `json:"pb,omitempty"`
	Source    string    `json:"source,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

// DividendBuybackRecord captures one fiscal year's shareholder cash distribution & share count change (分红回购记录).
type DividendBuybackRecord struct {
	FiscalYear        int     `json:"fiscal_year"`
	DividendsPaid     float64 `json:"dividends_paid"`
	DividendPerShare  float64 `json:"dividend_per_share,omitempty"`
	PayoutRatio       float64 `json:"payout_ratio,omitempty"`
	FCFPayoutRatio    float64 `json:"fcf_payout_ratio,omitempty"`
	ShareRepurchases  float64 `json:"share_repurchases,omitempty"`
	StockBasedComp    float64 `json:"stock_based_comp,omitempty"`
	SharesOutstanding float64 `json:"shares_outstanding,omitempty"`
}

// PriceActionInfo captures price history, moving averages, volatility, and key support/resistance levels (股价相关信息).
type PriceActionInfo struct {
	CurrentPrice        float64   `json:"current_price"`
	High52W             float64   `json:"high_52w"`
	Low52W              float64   `json:"low_52w"`
	PositionIn52W       float64   `json:"position_in_52w"`        // 0 = 52W low, 1 = 52W high
	DrawdownFrom52WHigh float64   `json:"drawdown_from_52w_high"` // Negative decimal, e.g. -0.25 = down 25%
	MA20                float64   `json:"ma20,omitempty"`
	MA60                float64   `json:"ma60,omitempty"`
	MA120               float64   `json:"ma120,omitempty"`
	MA200               float64   `json:"ma200,omitempty"`
	RSI14               float64   `json:"rsi14,omitempty"`
	SupportLevel        float64   `json:"support_level,omitempty"`        // 120D 15th-percentile support
	StrongSupportLevel  float64   `json:"strong_support_level,omitempty"` // 252D 5th-percentile strong support
	ResistanceLevel     float64   `json:"resistance_level,omitempty"`     // 120D 85th-percentile resistance
	VolatilityAnnual    float64   `json:"volatility_annual,omitempty"`
	Return20D           float64   `json:"return_20d,omitempty"`
	Return60D           float64   `json:"return_60d,omitempty"`
	Return1Y            float64   `json:"return_1y,omitempty"`
	AvgDailyTurnover20D float64   `json:"avg_daily_turnover_20d,omitempty"`
	TrendState          string    `json:"trend_state,omitempty"` // UPTREND, CONSOLIDATING, OVERSOLD_PULLBACK, DOWNTREND
	UpdatedAt           time.Time `json:"updated_at,omitempty"`
}

// CompanyRecord aggregates multi-year statements, valuation snapshot, dividend/buyback records, and price info.
type CompanyRecord struct {
	Stock            Stock                   `json:"stock"`
	Reports          []FinancialReport       `json:"reports"`
	Quote            *QuoteSnapshot          `json:"quote,omitempty"`
	DividendsHistory []DividendBuybackRecord `json:"dividends_history,omitempty"`
	PriceInfo        *PriceActionInfo        `json:"price_info,omitempty"`
}

// MarketDatasetSummary captures annual sync metadata across any market collector.
type MarketDatasetSummary struct {
	Market               Market    `json:"market"`
	FiscalYear           int       `json:"fiscal_year"`
	Source               string    `json:"source"`
	DownloadedAt         time.Time `json:"downloaded_at"`
	TotalMatchedStocks   int       `json:"total_matched_stocks"`
	CompleteReportsCount int       `json:"complete_reports_count"`
	JSONPath             string    `json:"json_path"`
	CSVPath              string    `json:"csv_path,omitempty"`
}

// =============================================================================
// Stage 2 ~ Stage 6: 硬剔除、分桶、零权重排序、LLM 大模型分析与投资文档模型
// =============================================================================

// RuleFailure describes why a stock failed a hard-rejection or bucket condition.
type RuleFailure struct {
	RuleID      string  `json:"rule_id"`
	Reason      string  `json:"reason"`
	Metric      string  `json:"metric,omitempty"`
	Operator    string  `json:"operator,omitempty"`
	Threshold   float64 `json:"threshold,omitempty"`
	ActualValue float64 `json:"actual_value,omitempty"`
}

// FactorRank shows a stock's exact standing on a single ranking metric inside its bucket (零权重排序明细).
type FactorRank struct {
	Metric     string  `json:"metric"`
	Label      string  `json:"label,omitempty"`
	Order      string  `json:"order"`      // "desc" or "asc"
	RawValue   float64 `json:"raw_value"`  // Raw metric value
	Rank       float64 `json:"rank"`       // 1-based ordinal rank in bucket (mid-rank on ties)
	TotalCount int     `json:"total_count"`
	Percentile float64 `json:"percentile"` // [0, 100], 100 = #1 in bucket
}

// TrancheSuggestion defines one batch in the LLM's staged position-building plan (分批建仓步骤).
type TrancheSuggestion struct {
	Batch         int     `json:"batch"`          // 1, 2, 3
	TriggerPrice  float64 `json:"trigger_price"`  // Suggested order/trigger price in local currency
	AllocationPct float64 `json:"allocation_pct"` // % of this stock's target position (e.g. 30, 40, 30)
	Condition     string  `json:"condition"`      // Actionable execution trigger / rationale
}

// LLMStockAnalysis holds DeepSeek's comprehensive company diagnosis & position-building advice (Stage 5).
type LLMStockAnalysis struct {
	Provider                string              `json:"provider"`
	Model                   string              `json:"model"`
	Action                  string              `json:"action"` // 积极建仓 / 分批低吸 / 观察等待回调 / 暂缓规避
	Conviction              int                 `json:"conviction"`
	MatchedBuckets          []string            `json:"matched_buckets,omitempty"`
	ExecutiveSummary        string              `json:"executive_summary"`
	BusinessAndMoat         string              `json:"business_and_moat"`
	FinancialDiagnosis      string              `json:"financial_diagnosis"`
	ValuationAndPriceTiming string              `json:"valuation_and_price_timing"`
	IdealBuyLow             float64             `json:"ideal_buy_low"`
	IdealBuyHigh            float64             `json:"ideal_buy_high"`
	BuyZoneRationale        string              `json:"buy_zone_rationale"`
	SuggestedMaxWeightPct   float64             `json:"suggested_max_weight_pct"` // Suggested max % of portfolio
	Tranches                []TrancheSuggestion `json:"tranches"`
	BullPoints              []string            `json:"bull_points"`
	RiskAndExitTriggers     []string            `json:"risk_and_exit_triggers"`
	GeneratedAt             time.Time           `json:"generated_at"`
}

// RankedStock represents a stock ranked inside a business-model bucket via Zero-Weight Ranking (Stage 4 + Stage 5).
type RankedStock struct {
	Position        int                `json:"position"` // 1..TopN
	Stock           Stock              `json:"stock"`
	BucketID        string             `json:"bucket_id"`
	BucketName      string             `json:"bucket_name"`
	AlsoInBuckets   []string           `json:"also_in_buckets,omitempty"`   // Multi-bucket resonance labels
	ZeroWeightScore float64            `json:"zero_weight_score"`           // Equal-weight mean of factor percentiles
	AvgOrdinalRank  float64            `json:"avg_ordinal_rank"`            // Equal-weight mean of 1-based ranks
	Factors         []FactorRank       `json:"factors"`                     // Per-factor values & ranks
	Metrics         map[string]float64 `json:"metrics,omitempty"`           // Key financial & valuation snapshot
	Quote           *QuoteSnapshot     `json:"quote,omitempty"`             // Valuation snapshot
	PriceInfo       *PriceActionInfo   `json:"price_info,omitempty"`        // Price & technical context
	RecentReports   []FinancialReport  `json:"recent_reports,omitempty"`    // Trailing multi-year statements for investment doc
	LLMAnalysis     *LLMStockAnalysis  `json:"llm_analysis,omitempty"`      // Stage 5 DeepSeek recommendation
}

// BucketResult holds the screening & zero-weight ranking output for one Business Model Bucket.
type BucketResult struct {
	ID             string        `json:"id"`
	Name           string        `json:"name"`
	Tagline        string        `json:"tagline,omitempty"`
	Description    string        `json:"description,omitempty"`
	QualifiedCount int           `json:"qualified_count"`
	TopN           int           `json:"top_n"`
	TopStocks      []RankedStock `json:"top_stocks"`
}

// ScreenReport is the full 6-stage pipeline output for one market.
type ScreenReport struct {
	Market              Market                     `json:"market"`
	CollectorName       string                     `json:"collector_name"`
	LLMProvider         string                     `json:"llm_provider,omitempty"`
	LLMModel            string                     `json:"llm_model,omitempty"`
	GeneratedAt         time.Time                  `json:"generated_at"`
	YearsLoaded         []int                      `json:"years_loaded"`
	QuotesUsed          bool                       `json:"quotes_used"`
	LLMEnabled          bool                       `json:"llm_enabled"`
	TotalCollected      int                        `json:"total_collected"`
	HardRejectedCount   int                        `json:"hard_rejected_count"`
	SurvivedCount       int                        `json:"survived_count"`
	RejectionBreakdown  map[string]int             `json:"rejection_breakdown"`
	MultiBucketStocks   map[string][]string        `json:"multi_bucket_stocks,omitempty"` // Symbol -> matched Top-5 bucket names
	Buckets             []BucketResult             `json:"buckets"`
	LLMAnalysesBySymbol map[string]LLMStockAnalysis `json:"llm_analyses_by_symbol,omitempty"`
}

// StockInspection provides a single-stock diagnostic view across all stages.
type StockInspection struct {
	Stock             Stock                    `json:"stock"`
	YearsAnalyzed     int                      `json:"years_analyzed"`
	LatestFiscalYear  int                      `json:"latest_fiscal_year"`
	LatestStatements  FinancialReport          `json:"latest_statements"`
	DividendsHistory  []DividendBuybackRecord  `json:"dividends_history,omitempty"`
	Quote             *QuoteSnapshot           `json:"quote,omitempty"`
	PriceInfo         *PriceActionInfo         `json:"price_info,omitempty"`
	Metrics           map[string]float64       `json:"metrics"`
	PassedHardReject  bool                     `json:"passed_hard_reject"`
	HardRejections    []RuleFailure            `json:"hard_rejections,omitempty"`
	MatchedBuckets    []string                 `json:"matched_buckets"`
	BucketEvaluations map[string][]RuleFailure `json:"bucket_unmet_conditions,omitempty"`
	LLMAnalysis       *LLMStockAnalysis        `json:"llm_analysis,omitempty"`
}
