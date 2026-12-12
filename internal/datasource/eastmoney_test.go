package datasource_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"finance/internal/datasource"
)

func TestEastmoneyFetchAnnualReportsThreeStatements(t *testing.T) {
	client := datasource.NewEastmoneyClient()
	client.SetHTTPClient(&http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			q := r.URL.Query().Get("reportName")
			var rows []map[string]interface{}
			switch q {
			case "RPT_DMSK_FN_INCOME":
				rows = []map[string]interface{}{
					{
						"SECURITY_NAME_ABBR":   "贵州茅台",
						"REPORT_DATE":          "2024-12-31 00:00:00",
						"OPERATE_INCOME":       1708.99e8,
						"OPERATE_COST":         137.89e8,
						"OPERATE_PROFIT":       1196.39e8,
						"PARENT_NETPROFIT":     862.28e8,
						"FE_INTEREST_EXPENSE":  0.50e8,
					},
					{
						"SECURITY_NAME_ABBR":   "贵州茅台",
						"REPORT_DATE":          "2023-12-31 00:00:00",
						"OPERATE_INCOME":       1476.94e8,
						"OPERATE_COST":         118.67e8,
						"OPERATE_PROFIT":       1036.63e8,
						"PARENT_NETPROFIT":     747.34e8,
						"FE_INTEREST_EXPENSE":  0.40e8,
					},
				}
			case "RPT_DMSK_FN_BALANCE":
				rows = []map[string]interface{}{
					{
						"REPORT_DATE":          "2024-12-31 00:00:00",
						"TOTAL_ASSETS":         2989.45e8,
						"TOTAL_CURRENT_ASSETS": 2410.00e8,
						"MONETARYFUNDS":        1792.00e8,
						"TOTAL_LIABILITIES":    570.10e8,
						"TOTAL_CURRENT_LIAB":   560.00e8,
						"SHORT_LOAN":           0.0,
						"LONG_LOAN":            0.0,
						"LEASE_LIAB":           3.20e8,
						"TOTAL_PARENT_EQUITY":  2331.06e8,
						"SHARE_CAPITAL":        12.561978e8,
					},
					{
						"REPORT_DATE":          "2023-12-31 00:00:00",
						"TOTAL_ASSETS":         2727.00e8,
						"TOTAL_CURRENT_ASSETS": 2200.00e8,
						"MONETARYFUNDS":        1650.00e8,
						"TOTAL_LIABILITIES":    520.00e8,
						"TOTAL_CURRENT_LIAB":   510.00e8,
						"SHORT_LOAN":           0.0,
						"LONG_LOAN":            0.0,
						"LEASE_LIAB":           2.80e8,
						"TOTAL_PARENT_EQUITY":  2156.69e8,
						"SHARE_CAPITAL":        12.561978e8,
					},
				}
			case "RPT_DMSK_FN_CASHFLOW":
				rows = []map[string]interface{}{
					{
						"REPORT_DATE":            "2024-12-31 00:00:00",
						"NETCASH_OPERATE":        924.64e8,
						"CONSTRUCT_LONG_ASSET":   47.20e8,
						"ASSIGN_DIVIDEND_PORFIT": 647.22e8,
						// FA_IR_DEPR intentionally omitted to verify it stays 0 (not fabricated)
					},
					{
						"REPORT_DATE":            "2023-12-31 00:00:00",
						"NETCASH_OPERATE":        665.93e8,
						"CONSTRUCT_LONG_ASSET":   35.10e8,
						"ASSIGN_DIVIDEND_PORFIT": 565.50e8,
					},
				}
			case "RPT_F10_FINANCE_MAINFINADATA":
				rows = []map[string]interface{}{
					{
						"REPORT_DATE":     "2024-12-31 00:00:00",
						"EPSJB":           68.64,
						"PARENTNETPROFIT": 862.28e8,
					},
				}
			default:
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("unknown reportName")),
				}, nil
			}

			body, _ := json.Marshal(map[string]interface{}{
				"result": map[string]interface{}{"data": rows},
			})
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewReader(body)),
			}, nil
		}),
	})

	stock, reports, err := client.FetchAnnualReports(context.Background(), "600519.SH")
	if err != nil {
		t.Fatalf("FetchAnnualReports failed: %v", err)
	}
	if stock.Name != "贵州茅台" || stock.Currency != "CNY" {
		t.Errorf("unexpected stock metadata: %+v", stock)
	}
	if len(reports) != 2 {
		t.Fatalf("expected 2 annual reports, got %d", len(reports))
	}
	if reports[0].FiscalYear != 2023 || reports[1].FiscalYear != 2024 {
		t.Fatalf("expected ascending fiscal years [2023, 2024], got [%d, %d]", reports[0].FiscalYear, reports[1].FiscalYear)
	}

	r24 := reports[1]
	if r24.OperatingIncome != 1196.39e8 {
		t.Errorf("expected real OperatingIncome 1196.39e8, got %.2f", r24.OperatingIncome)
	}
	if r24.GrossProfit != 1708.99e8-137.89e8 {
		t.Errorf("expected exact GrossProfit = Rev - Cost, got %.2f", r24.GrossProfit)
	}
	if r24.TotalDebt != 3.20e8 {
		t.Errorf("expected real interest-bearing TotalDebt 3.20e8 (not 40%% of liabilities), got %.2f", r24.TotalDebt)
	}
	if r24.CashAndEquivalents != 1792.00e8 {
		t.Errorf("expected real MONETARYFUNDS 1792e8, got %.2f", r24.CashAndEquivalents)
	}
	if r24.CapitalExpenditure != 47.20e8 || r24.FreeCashFlow != 924.64e8-47.20e8 {
		t.Errorf("expected exact CapEx/FCF from cash flow statement, got capex=%.2f fcf=%.2f", r24.CapitalExpenditure, r24.FreeCashFlow)
	}
	if r24.DividendsPaid != 647.22e8-0.50e8 {
		t.Errorf("expected DividendsPaid = ASSIGN_DIVIDEND_PORFIT - InterestExpense, got %.2f", r24.DividendsPaid)
	}
	if r24.Depreciation != 0 {
		t.Errorf("expected missing Depreciation to remain 0 (not fabricated), got %.2f", r24.Depreciation)
	}
}

func TestEastmoneyF10FullStatementsAndDividends(t *testing.T) {
	client := datasource.NewEastmoneyClient()
	client.SetMinDelay(0)
	client.SetHTTPClient(&http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			q := r.URL.Query().Get("reportName")
			var rows []map[string]interface{}
			switch q {
			case "RPT_F10_FINANCE_GINCOME":
				rows = []map[string]interface{}{
					{
						"SECURITY_NAME_ABBR":      "紫金矿业",
						"REPORT_DATE":             "2024-12-31 00:00:00",
						"NOTICE_DATE":             "2025-03-22 00:00:00",
						"TOTAL_OPERATE_INCOME":    3036.40e8,
						"OPERATE_COST":            2417.76e8,
						"OPERATE_PROFIT":          488.27e8,
						"TOTAL_PROFIT":            480.78e8,
						"PARENT_NETPROFIT":        320.51e8,
						"DEDUCT_PARENT_NETPROFIT": 316.93e8,
						"FE_INTEREST_EXPENSE":     45.49e8,
					},
				}
			case "RPT_F10_FINANCE_GBALANCE":
				rows = []map[string]interface{}{
					{
						"REPORT_DATE":           "2024-12-31 00:00:00",
						"NOTICE_DATE":           "2025-03-22 00:00:00",
						"TOTAL_ASSETS":          3966.11e8,
						"TOTAL_CURRENT_ASSETS":  989.39e8,
						"MONETARYFUNDS":         316.91e8,
						"TOTAL_LIABILITIES":     2188.80e8,
						"TOTAL_CURRENT_LIAB":    997.84e8,
						"SHORT_LOAN":            307.13e8,
						"LONG_LOAN":             614.53e8,
						"NONCURRENT_LIAB_1YEAR": 180.35e8,
						"BOND_PAYABLE":          387.00e8,
						"LEASE_LIAB":            2.00e8,
						"TOTAL_EQUITY":          1777.31e8,
						"TOTAL_PARENT_EQUITY":   1397.86e8,
						"MINORITY_EQUITY":       379.45e8,
						"SURPLUS_RESERVE":       13.67e8,
						"UNASSIGN_RPOFIT":       930.78e8,
						"SHARE_CAPITAL":         26.58e8, // 0.1 CNY par value!
					},
				}
			case "RPT_F10_FINANCE_GCASHFLOW":
				rows = []map[string]interface{}{
					{
						"REPORT_DATE":          "2024-12-31 00:00:00",
						"NETCASH_OPERATE":      488.60e8,
						"CONSTRUCT_LONG_ASSET": 247.98e8,
						"FA_IR_DEPR":           71.76e8,
						"IA_AMORTIZE":          27.24e8,
					},
				}
			case "RPT_DMSK_FN_BALANCE":
				rows = []map[string]interface{}{
					{"INDUSTRY_NAME": "工业金属"},
				}
			case "RPT_SHAREBONUS_DET":
				rows = []map[string]interface{}{
					{
						"REPORT_DATE":      "2024-12-31 00:00:00",
						"PRETAX_BONUS_RMB": 2.8, // 0.28 RMB/share
						"TOTAL_SHARES":     265.78e8,
						"ASSIGN_PROGRESS":  "实施分配",
					},
				}
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("not found"))}, nil
			}
			body, _ := json.Marshal(map[string]interface{}{
				"success": true,
				"result":  map[string]interface{}{"data": rows},
			})
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body))}, nil
		}),
	})

	stock, reports, err := client.FetchAnnualReports(context.Background(), "601899.SH")
	if err != nil {
		t.Fatalf("FetchAnnualReports F10 failed: %v", err)
	}
	if stock.Industry != "工业金属" {
		t.Errorf("expected real industry 工业金属, got %s", stock.Industry)
	}
	if len(reports) != 1 {
		t.Fatalf("expected 1 report, got %d", len(reports))
	}
	r := reports[0]
	if r.TotalDebt != (307.13+614.53+180.35+387.00+2.00)*1e8 {
		t.Errorf("unexpected TotalDebt: %.2f", r.TotalDebt)
	}
	if r.MinorityEquity != 379.45e8 {
		t.Errorf("expected MinorityEquity 379.45e8, got %.2f", r.MinorityEquity)
	}
	if r.PretaxIncome != 480.78e8 || r.DeductNetIncome != 316.93e8 {
		t.Errorf("expected PretaxIncome & DeductNetIncome populated, got pretax=%.2f deduct=%.2f", r.PretaxIncome, r.DeductNetIncome)
	}
	if r.FilingDate.Format("2006-01-02") != "2025-03-22" {
		t.Errorf("expected actual FilingDate 2025-03-22, got %s", r.FilingDate.Format("2006-01-02"))
	}
	expectedDiv := 0.28 * 265.78e8
	if r.DividendsPaid < expectedDiv-1 || r.DividendsPaid > expectedDiv+1 {
		t.Errorf("expected exact RPT_SHAREBONUS_DET dividend %.2f, got %.2f", expectedDiv, r.DividendsPaid)
	}
	if r.SharesOutstanding != 265.78e8 {
		t.Errorf("expected non-1-CNY par value shares from dividend registry (265.78e8), got %.2f", r.SharesOutstanding)
	}
}

func TestEastmoneyBulkFailsOnSchemaError(t *testing.T) {
	dl := datasource.NewEastmoneyBulkDownloader()
	dl.SetMinDelay(0)
	dl.SetHTTPClient(&http.Client{
		Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			q := r.URL.Query().Get("reportName")
			if q == "RPT_F10_FINANCE_GBALANCE" {
				body := `{"success":false,"message":"返回字段不存在","result":null}`
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
			}
			body := `{"success":true,"result":{"pages":1,"count":1,"data":[{"SECURITY_CODE":"600519","SECURITY_NAME_ABBR":"贵州茅台","TOTAL_OPERATE_INCOME":1000}]}}`
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		}),
	})
	_, err := dl.DownloadAllCNAnnual(context.Background(), 2024)
	if err == nil {
		t.Fatalf("expected DownloadAllCNAnnual to fail loudly when balance sheet API returns success=false")
	}
}

func TestClassifyCNOwnership(t *testing.T) {
	cases := []struct {
		orgForm, ctrl, realCtrl string
		wantOwn                 string
		wantSOE                 bool
	}{
		{"央企子公司", "中国人寿保险(集团)公司", "中华人民共和国财政部", "央企", true},
		{"央企子公司", "中央汇金投资有限责任公司", "无", "央企", true},
		{"地方国有企业", "茅台集团", "贵州省人民政府国有资产监督管理委员会", "地方国企", true},
		{"地方国有企业", "无", "无", "地方国企", true},
		{"中小微民企(中型)", "卢竑岩", "卢竑岩", "民营企业", false},
		{"港澳台企业", "厦门瑞庭投资有限公司", "曾毓群", "外资/港澳台", false},
		{"", "无", "无", "公众/无实控", false},
	}
	for _, tc := range cases {
		own, soe := datasource.ClassifyCNOwnership(tc.orgForm, tc.ctrl, tc.realCtrl)
		if own != tc.wantOwn || soe != tc.wantSOE {
			t.Errorf("ClassifyCNOwnership(%q,%q,%q) = (%q,%v), want (%q,%v)",
				tc.orgForm, tc.ctrl, tc.realCtrl, own, soe, tc.wantOwn, tc.wantSOE)
		}
	}
}
