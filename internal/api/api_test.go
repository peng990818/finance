package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"finance/internal/api"
	"finance/internal/collector"
	"finance/internal/domain"
	"finance/internal/pipeline"
)

func setupTestServer(t *testing.T, opts api.ServerOptions) http.Handler {
	t.Helper()
	cfgDir := filepath.Join("..", "..", "configs")
	pipeCfg, err := pipeline.LoadPipelineConfig(cfgDir)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	var reports []domain.FinancialReport
	for yr := 2020; yr <= 2025; yr++ {
		reports = append(reports, domain.FinancialReport{
			FiscalYear:        yr,
			PeriodEnd:         time.Date(yr, 12, 31, 0, 0, 0, 0, time.UTC),
			PeriodType:        "FY",
			IncomeStatement:   domain.IncomeStatement{Revenue: 50e9, GrossProfit: 35e9, OperatingIncome: 20e9, PretaxIncome: 20e9, NetIncome: 15e9, DeductNetIncome: 15e9},
			CashFlowStatement: domain.CashFlowStatement{OperatingCashFlow: 18e9, CapitalExpenditure: 1.5e9, FreeCashFlow: 16.5e9, DividendsPaid: 9e9},
			BalanceSheet:      domain.BalanceSheet{HasBalanceSheet: true, TotalAssets: 90e9, ShareholdersEquity: 65e9, TotalLiabilities: 25e9, SharesOutstanding: 1e9},
		})
	}

	reg := collector.NewRegistry()
	reg.Register(collector.NewMockCollector(domain.MarketCN, []domain.CompanyRecord{
		{
			Stock:   domain.Stock{Symbol: "600519.SH", Name: "贵州茅台", Market: domain.MarketCN, Sector: "白酒", Industry: "白酒", Currency: "CNY"},
			Reports: reports,
			Quote:   &domain.QuoteSnapshot{Symbol: "600519.SH", Price: 220, MarketCap: 220e9, Source: "mock"},
		},
	}, []int{2020, 2021, 2022, 2023, 2024, 2025}))

	engine := pipeline.NewEngine(reg, pipeCfg)
	srv := api.NewServerWithOptions(engine, opts)
	return srv.Handler()
}

func TestAPIEndpointsAndAuth(t *testing.T) {
	h := setupTestServer(t, api.ServerOptions{
		AuthToken:    "secret-token",
		RateLimitRPM: 30,
	})

	// 1. /health does not require auth
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /health, got %d", rec.Code)
	}

	// 2. /api/v1/screen without token -> 401
	req = httptest.NewRequest(http.MethodGet, "/api/v1/screen?market=CN", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	// 3. /api/v1/screen with Bearer token -> 200
	req = httptest.NewRequest(http.MethodGet, "/api/v1/screen?market=CN", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with token, got %d: %s", rec.Code, rec.Body.String())
	}

	var rep domain.ScreenReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal screen report: %v", err)
	}
	if rep.SurvivedCount != 1 || len(rep.Buckets) != 3 {
		t.Fatalf("unexpected screen report: %+v", rep)
	}

	// 4. /api/v1/stocks/600519.SH -> 200
	req = httptest.NewRequest(http.MethodGet, "/api/v1/stocks/600519.SH", nil)
	req.Header.Set("X-API-Key", "secret-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on stock inspect, got %d: %s", rec.Code, rec.Body.String())
	}
}
