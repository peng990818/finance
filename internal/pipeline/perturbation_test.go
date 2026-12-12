package pipeline_test

import (
	"context"
	"path/filepath"
	"testing"

	"finance/internal/collector"
	"finance/internal/domain"
	"finance/internal/pipeline"
)

func TestSensitivityPerturbationSuite(t *testing.T) {
	cfgPath := filepath.Join("..", "..", "configs")
	pipeCfg, err := pipeline.LoadPipelineConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadPipelineConfig: %v", err)
	}

	companies := []domain.CompanyRecord{
		buildMultiYearCompany("600519.SH", "消费龙头A", "食品饮料", domain.MarketCN, 50e9, 0.12, 0.80, 0.40, 1.15, 0.06, 0.65, 0.0, 0.75, 360e9),
		buildMultiYearCompany("600900.SH", "水电现金牛", "电力", domain.MarketCN, 30e9, 0.05, 0.52, 0.32, 1.30, 0.18, 0.60, 0.30, 0.60, 130e9),
		buildMultiYearCompany("300001.SZ", "成长冠军1", "医疗器械", domain.MarketCN, 4e9, 0.32, 0.68, 0.26, 1.15, 0.12, 0.20, 0.05, 0.72, 120e9),
		buildMultiYearCompany("300002.SZ", "成长亚军2", "工业自动化", domain.MarketCN, 4e9, 0.28, 0.60, 0.24, 1.12, 0.14, 0.20, 0.08, 0.70, 100e9),
		buildMultiYearCompany("300003.SZ", "成长季军3", "半导体设计", domain.MarketCN, 4e9, 0.25, 0.58, 0.22, 1.10, 0.15, 0.15, 0.10, 0.68, 95e9),
	}

	reg := collector.NewRegistry()
	reg.Register(collector.NewMockCollector(domain.MarketCN, companies, []int{2020, 2021, 2022, 2023, 2024, 2025}))
	engine := pipeline.NewEngine(reg, pipeCfg)

	rep, err := engine.RunSensitivity(context.Background(), domain.MarketCN, "", 0.20, 50)
	if err != nil {
		t.Fatalf("RunSensitivity failed: %v", err)
	}
	if len(rep.GlobalScenarios) != 5 {
		t.Fatalf("expected 5 global scenarios (-20,-10,0,+10,+20), got %d", len(rep.GlobalScenarios))
	}
	// Monotonicity check: looser (-20%) should never yield fewer hard-reject survivors than stricter (+20%)
	looseSurv := rep.GlobalScenarios[0].SurvivedHardRej
	strictSurv := rep.GlobalScenarios[4].SurvivedHardRej
	if looseSurv < strictSurv {
		t.Errorf("expected looser survivors (%d) >= stricter survivors (%d)", looseSurv, strictSurv)
	}
	if len(rep.OATParameters) == 0 {
		t.Errorf("expected non-empty OAT parameter sensitivity entries")
	}
	if len(rep.Buckets) != 3 {
		t.Errorf("expected 3 bucket stability summaries, got %d", len(rep.Buckets))
	}
}
