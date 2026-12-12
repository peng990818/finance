package pipeline_test

import (
	"context"
	"math"
	"path/filepath"
	"testing"
	"time"

	"finance/internal/collector"
	"finance/internal/domain"
	"finance/internal/pipeline"
)

func buildMultiYearCompany(
	symbol, name, industry string,
	market domain.Market,
	baseRev, revGrowth, gm, niMargin, ocfRatio, capexRatio, divPayout, debtRatio, equityRatio float64,
	mktCap float64,
) domain.CompanyRecord {
	var reports []domain.FinancialReport
	for idx := 0; idx < 6; idx++ {
		yr := 2020 + idx
		rev := baseRev * math.Pow(1.0+revGrowth, float64(idx))
		ni := rev * niMargin
		ocf := ni * ocfRatio
		capex := ocf * capexRatio
		fcf := ocf - capex
		div := 0.0
		if divPayout > 0 && ni > 0 {
			div = ni * divPayout
		}
		assets := rev * 1.4
		eq := assets * equityRatio
		debt := eq * debtRatio

		reports = append(reports, domain.FinancialReport{
			FiscalYear: yr,
			PeriodEnd:  time.Date(yr, 12, 31, 0, 0, 0, 0, time.UTC),
			PeriodType: "FY",
			IncomeStatement: domain.IncomeStatement{
				Revenue:         rev,
				GrossProfit:     rev * gm,
				OperatingIncome: ni * 1.28,
				PretaxIncome:    ni * 1.30,
				NetIncome:       ni,
				DeductNetIncome: ni * 0.96,
				InterestExpense: debt * 0.03,
				InterestIncome:  assets * 0.005,
			},
			CashFlowStatement: domain.CashFlowStatement{
				OperatingCashFlow:  ocf,
				CapitalExpenditure: capex,
				FreeCashFlow:       fcf,
				DividendsPaid:      div,
			},
			BalanceSheet: domain.BalanceSheet{
				HasBalanceSheet:    true,
				TotalAssets:        assets,
				CurrentAssets:      assets * 0.55,
				CashAndEquivalents: assets * 0.25,
				TotalLiabilities:   assets - eq,
				CurrentLiabilities: assets * 0.25,
				TotalDebt:          debt,
				ShareholdersEquity: eq,
				SharesOutstanding:  1_000_000_000,
			},
		})
	}
	var q *domain.QuoteSnapshot
	if mktCap > 0 {
		q = &domain.QuoteSnapshot{
			Symbol:    symbol,
			Price:     mktCap / 1_000_000_000,
			MarketCap: mktCap,
			Source:    "test",
		}
	}
	return domain.CompanyRecord{
		Stock: domain.Stock{
			Symbol:   symbol,
			Name:     name,
			Market:   market,
			Sector:   industry,
			Industry: industry,
			Currency: "CNY",
		},
		Reports: reports,
		Quote:   q,
	}
}

func TestEndToEndFourStagePipelineAndZeroWeightRanking(t *testing.T) {
	cfgPath := filepath.Join("..", "..", "configs")
	pipeCfg, err := pipeline.LoadPipelineConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadPipelineConfig failed: %v", err)
	}
	cnCfg, ok := pipeCfg.ForMarket(domain.MarketCN)
	if !ok || len(cnCfg.Buckets) != 3 {
		t.Fatalf("expected 3 CN business model buckets, got %+v", cnCfg)
	}
	usCfg, ok := pipeCfg.ForMarket(domain.MarketUS)
	if !ok || len(usCfg.Buckets) != 3 {
		t.Fatalf("expected 3 US business model buckets, got %+v", usCfg)
	}

	companies := []domain.CompanyRecord{
		// 1. Should be hard-rejected: ST stock
		buildMultiYearCompany("600001.SH", "*ST暴雷", "制造", domain.MarketCN, 5e9, 0.05, 0.30, 0.10, 1.0, 0.20, 0.30, 0.20, 0.60, 50e9),
		// 2. Should be hard-rejected: negative cash flow (paper profit)
		buildMultiYearCompany("600002.SH", "纸面富贵", "软件", domain.MarketCN, 5e9, 0.10, 0.45, 0.15, -0.20, 0.10, 0.0, 0.20, 0.60, 50e9),
		// 3. Should be hard-rejected: extreme debt > 80% assets (debt-default poison)
		buildMultiYearCompany("600003.SH", "高债重负", "制造", domain.MarketCN, 5e9, 0.05, 0.25, 0.02, 0.90, 0.30, 0.20, 6.00, 0.12, 40e9),

		// 4. Cash Cow + High Moat dual hitter (high ROE, ultra asset-light, 5%+ dividend yield)
		buildMultiYearCompany("600519.SH", "消费龙头A", "食品饮料", domain.MarketCN, 50e9, 0.12, 0.80, 0.40, 1.15, 0.06, 0.65, 0.0, 0.75, 360e9),
		// 5. Pure Cash Cow (moderate margin, steady dividend yield ~5.5%)
		buildMultiYearCompany("600900.SH", "水电现金牛", "电力", domain.MarketCN, 30e9, 0.05, 0.52, 0.32, 1.30, 0.22, 0.68, 0.40, 0.55, 140e9),

		// 6..11: Six High-Growth candidates so Top 5 truncation is exercised
		buildMultiYearCompany("300001.SZ", "成长冠军1", "医疗器械", domain.MarketCN, 4e9, 0.32, 0.68, 0.26, 1.15, 0.12, 0.20, 0.05, 0.72, 120e9),
		buildMultiYearCompany("300002.SZ", "成长亚军2", "工业自动化", domain.MarketCN, 4e9, 0.28, 0.60, 0.24, 1.12, 0.14, 0.20, 0.08, 0.70, 100e9),
		buildMultiYearCompany("300003.SZ", "成长季军3", "半导体设计", domain.MarketCN, 4e9, 0.25, 0.58, 0.22, 1.10, 0.15, 0.15, 0.10, 0.68, 95e9),
		buildMultiYearCompany("300004.SZ", "成长四号4", "新能源部件", domain.MarketCN, 4e9, 0.22, 0.48, 0.20, 1.05, 0.18, 0.15, 0.12, 0.65, 85e9),
		buildMultiYearCompany("300005.SZ", "成长五号5", "高端制造", domain.MarketCN, 4e9, 0.20, 0.45, 0.19, 1.02, 0.20, 0.15, 0.15, 0.62, 80e9),
		buildMultiYearCompany("300006.SZ", "成长六号6", "精密仪器", domain.MarketCN, 4e9, 0.17, 0.42, 0.17, 0.95, 0.22, 0.10, 0.20, 0.60, 75e9),
	}

	reg := collector.NewRegistry()
	reg.Register(collector.NewMockCollector(domain.MarketCN, companies, []int{2020, 2021, 2022, 2023, 2024, 2025}))
	engine := pipeline.NewEngine(reg, pipeCfg)

	rep, err := engine.RunMarket(context.Background(), domain.MarketCN, pipeline.RunOptions{
		EnableQuotes: true,
	})
	if err != nil {
		t.Fatalf("RunMarket failed: %v", err)
	}

	if rep.TotalCollected != 11 {
		t.Fatalf("expected 11 collected, got %d", rep.TotalCollected)
	}
	if rep.HardRejectedCount != 3 || rep.SurvivedCount != 8 {
		t.Fatalf("expected 3 rejected and 8 survived, got rejected=%d survived=%d", rep.HardRejectedCount, rep.SurvivedCount)
	}

	byID := make(map[string]domain.BucketResult)
	for _, b := range rep.Buckets {
		byID[b.ID] = b
	}

	// Verify Cash Cow bucket
	cc := byID["cash_cow"]
	if cc.QualifiedCount != 2 {
		t.Fatalf("expected 2 cash cow stocks, got %d", cc.QualifiedCount)
	}

	// Verify High Moat bucket (independent funnel: 600519.SH + growth/moat stocks can co-qualify!)
	hm := byID["high_moat"]
	if hm.QualifiedCount < 2 {
		t.Fatalf("expected >=2 high_moat stocks, got %d", hm.QualifiedCount)
	}

	// Verify High Growth bucket caps strictly at Top 5 and ranks #1 > #2 > ... > #5 monotonically
	hg := byID["high_growth"]
	if hg.QualifiedCount != 6 {
		t.Fatalf("expected 6 qualified in high_growth, got %d", hg.QualifiedCount)
	}
	if len(hg.TopStocks) != 5 {
		t.Fatalf("expected Top 5 in high_growth, got %d", len(hg.TopStocks))
	}
	if hg.TopStocks[0].Stock.Symbol != "300001.SZ" {
		t.Errorf("expected 300001.SZ as #1 in high_growth, got %s", hg.TopStocks[0].Stock.Symbol)
	}
	for i := 1; i < len(hg.TopStocks); i++ {
		if hg.TopStocks[i].ZeroWeightScore > hg.TopStocks[i-1].ZeroWeightScore {
			t.Errorf("zero-weight score not sorted descending at index %d", i)
		}
	}
}

func TestZeroWeightRankerTieHandling(t *testing.T) {
	bucket := pipeline.BucketConfig{
		ID:   "test_bucket",
		Name: "测试桶",
		TopN: 5,
		RankingFactors: []pipeline.RankingFactor{
			{Metric: "roe", Label: "ROE", Order: "desc"},
			{Metric: "debt_to_assets", Label: "负债率", Order: "asc"},
		},
	}
	globalCfg := pipeline.GlobalRankingConfig{
		Method:      "equal_percentile",
		DefaultTopN: 5,
		TieBreaker:  "min_factor_percentile",
	}

	// Stock A: ROE=20% (tied #1.5), Debt=20% (#1) -> higher score
	// Stock B: ROE=20% (tied #1.5), Debt=50% (#3)
	// Stock C: ROE=15% (#3), Debt=30% (#2)
	cands := []pipeline.Candidate{
		{
			Company: domain.CompanyRecord{Stock: domain.Stock{Symbol: "A"}},
			Metrics: pipeline.MetricSet{"roe": 0.20, "debt_to_assets": 0.20},
		},
		{
			Company: domain.CompanyRecord{Stock: domain.Stock{Symbol: "B"}},
			Metrics: pipeline.MetricSet{"roe": 0.20, "debt_to_assets": 0.50},
		},
		{
			Company: domain.CompanyRecord{Stock: domain.Stock{Symbol: "C"}},
			Metrics: pipeline.MetricSet{"roe": 0.15, "debt_to_assets": 0.30},
		},
	}

	res := pipeline.RankBucketCandidates(bucket, globalCfg, cands, false, 5)
	if len(res.TopStocks) != 3 {
		t.Fatalf("expected 3 ranked stocks, got %d", len(res.TopStocks))
	}
	if res.TopStocks[0].Stock.Symbol != "A" {
		t.Fatalf("expected A ranked #1, got %s", res.TopStocks[0].Stock.Symbol)
	}
	// Tied ROE rank for A must be 1.5 -> percentile ((3 - 1.5)/2)*100 = 75.0
	if res.TopStocks[0].Factors[0].Rank != 1.5 || res.TopStocks[0].Factors[0].Percentile != 75.0 {
		t.Errorf("expected mid-rank 1.5 and percentile 75.0 for tied ROE, got %+v", res.TopStocks[0].Factors[0])
	}
}
