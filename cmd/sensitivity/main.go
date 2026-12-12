package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"finance/configs"
	"finance/internal/collector"
	"finance/internal/domain"
	"finance/internal/pipeline"
)

func main() {
	marketFlag := flag.String("market", "all", "Market to test: cn, us, or all")
	delta := flag.Float64("delta", 0.20, "Perturbation amplitude as decimal (default 0.20 = ±20%)")
	trials := flag.Int("trials", 300, "Monte Carlo random joint perturbation trials")
	configDir := flag.String("config-dir", "", "Pipeline config directory (defaults to CONFIG_DIR or ./configs)")
	dataDir := flag.String("data-dir", "", "Data directory (defaults to DATA_DIR or ./data)")
	outDir := flag.String("out", "", "Output directory for sensitivity report (defaults to data-dir)")
	flag.Parse()

	cfg := configs.Load()
	if strings.TrimSpace(*configDir) != "" {
		cfg.ConfigDir = *configDir
	}
	if strings.TrimSpace(*dataDir) != "" {
		cfg.DataDir = *dataDir
	}
	targetOut := *outDir
	if strings.TrimSpace(targetOut) == "" {
		targetOut = cfg.DataDir
	}

	pipeCfg, err := pipeline.LoadPipelineConfig(cfg.ConfigDir)
	if err != nil {
		log.Fatalf("load pipeline config failed: %v", err)
	}

	reg := collector.NewDefaultRegistry(cfg.SECUserAgent)
	engine := pipeline.NewEngine(reg, pipeCfg)

	var markets []domain.Market
	if strings.EqualFold(strings.TrimSpace(*marketFlag), "all") {
		markets = reg.Markets()
	} else {
		for _, p := range strings.Split(*marketFlag, ",") {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				markets = append(markets, domain.Market(strings.ToUpper(trimmed)))
			}
		}
	}

	ctx := context.Background()
	var reports []*pipeline.MarketSensitivityReport
	for _, m := range markets {
		start := time.Now()
		rep, rErr := engine.RunSensitivity(ctx, m, cfg.DataDir, *delta, *trials)
		if rErr != nil {
			log.Fatalf("[%s] sensitivity test failed: %v", m, rErr)
		}
		reports = append(reports, rep)
		printSensitivityTerminal(rep, time.Since(start))
	}

	if targetOut != "" {
		jPath, mdPath, sErr := saveSensitivityOutputs(reports, targetOut)
		if sErr != nil {
			log.Fatalf("save sensitivity outputs failed: %v", sErr)
		}
		fmt.Printf("  输出敏感度报告: %s | %s\n\n", mdPath, jPath)
	}
}

func printSensitivityTerminal(rep *pipeline.MarketSensitivityReport, elapsed time.Duration) {
	fmt.Printf("\n========================================================================================================\n")
	fmt.Printf(" [%s] ±%.0f%% 参数与权重扰动稳定性测试报告 (蒙特卡洛 %d 次 | 耗时 %s)\n",
		rep.Market, rep.DeltaPct*100, rep.MonteCarloTrials, elapsed.Round(time.Millisecond))
	fmt.Printf("========================================================================================================\n")

	fmt.Printf(" [实验1] 全局同向收紧/放宽压测 (漏斗人数 & 与基准 Top-5 重合率):\n")
	for _, sc := range rep.GlobalScenarios {
		var bParts []string
		for _, b := range rep.Buckets {
			bParts = append(bParts, fmt.Sprintf("%s:池=%d(Top5重合%.0f%%)",
				b.BucketName, sc.BucketPoolCounts[b.BucketID], sc.TopOverlapPct[b.BucketID]))
		}
		fmt.Printf("   %-24s -> 硬剔除存活=%4d | %s\n",
			sc.Label, sc.SurvivedHardRej, strings.Join(bParts, " | "))
	}

	fmt.Printf("\n [实验2] 单参数孤立 ±%.0f%% 敏感度扫描 (Top 8 最敏感阈值):\n", rep.DeltaPct*100)
	limit := 8
	if len(rep.OATParameters) < limit {
		limit = len(rep.OATParameters)
	}
	for i := 0; i < limit; i++ {
		p := rep.OATParameters[i]
		fmt.Printf("   %-12s %-28s [基准=%s | 严=%s | 宽=%s] -> 池波动=%5.1f%% (%d~%d) | 最低Top5保留=%.0f%%\n",
			"["+p.ScopeBucket+"]", p.RuleID,
			fmtVal(p.Metric, p.BaseValue), fmtVal(p.Metric, p.StrictValue), fmtVal(p.Metric, p.LooseValue),
			p.PoolSwingPct, p.StrictPool, p.LoosePool, p.MinTopRetain)
	}

	fmt.Printf("\n [实验3 & 4] %d 次蒙特卡洛随机联合阈值扰动 + ±%.0f%% 因子权重微扰 + 留一法(LOFO):\n",
		rep.MonteCarloTrials, rep.DeltaPct*100)
	for _, b := range rep.Buckets {
		fmt.Printf("   -----------------------------------------------------------------------------------------------------\n")
		fmt.Printf("   【%s】 基准池=%d (MC区间 %d~%d, 均值 %.1f) | MC阈值扰动平均重合=%.1f%% | 权重微扰重合=%.1f%% | LOFO最低重合=%.0f%%\n",
			b.BucketName, b.BasePoolCount, b.MCPoolMin, b.MCPoolMax, b.MCPoolMean,
			b.AvgMCTopOverlapPct, b.AvgWtTopOverlapPct, b.MinLOFOOverlapPct)
		for _, st := range b.StockStabilities {
			tag := "替补挑战者"
			if st.InBaselineTopN {
				tag = fmt.Sprintf("基准 #%d  ", st.BaselinePos)
			}
			fmt.Printf("     [%s] %-10s %-14s | 阈值MC命中率:%5.1f%% (入池率%5.1f%%) | 权重微扰命中率:%5.1f%% | LOFO保留:%5.1f%%\n",
				tag, st.Symbol, trunc(st.Name, 14),
				st.ThresholdHitRatePct, st.PoolQualifyRatePct, st.WeightHitRatePct, st.LOFORetentionPct)
		}
	}
	fmt.Println()
}

func saveSensitivityOutputs(reports []*pipeline.MarketSensitivityReport, outDir string) (string, string, error) {
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return "", "", err
	}
	jsonPath := filepath.Join(outDir, "sensitivity_result.json")
	mdPath := filepath.Join(outDir, "sensitivity_report.md")

	raw, err := json.MarshalIndent(reports, "", "  ")
	if err != nil {
		return "", "", err
	}
	if err := os.WriteFile(jsonPath, raw, 0644); err != nil {
		return "", "", err
	}

	var md bytes.Buffer
	fmt.Fprintf(&md, "# A股与美股 ±20%% 参数与权重扰动稳定性验证报告\n\n")
	fmt.Fprintf(&md, "- **生成时间**：%s\n", time.Now().UTC().Format("2006-01-02 15:04:05 UTC"))
	fmt.Fprintf(&md, "- **验证方法**：(1) 全局同向 `±10%% / ±20%%` 压力测试；(2) 单参数孤立 `±20%%` OAT 悬崖扫描；(3) 300 次蒙特卡洛联合随机阈值扰动；(4) 排序层 `±20%%` 因子权重微扰与留一法（LOFO）。\n\n")

	for _, rep := range reports {
		fmt.Fprintf(&md, "---\n\n## 市场：[%s]（总样本 %d 家，蒙特卡洛 %d 次）\n\n",
			rep.Market, rep.TotalCompanies, rep.MonteCarloTrials)

		fmt.Fprintf(&md, "### 1. 全局同向严格度扰动（-20%% ~ +20%%）\n\n")
		fmt.Fprintf(&md, "| 严格度情景 | 硬剔除后存活 | 稳健现金牛(入围/Top5重合) | 高护城河(入围/Top5重合) | 高成长(入围/Top5重合) |\n")
		fmt.Fprintf(&md, "| :--- | :---: | :---: | :---: | :---: |\n")
		for _, sc := range rep.GlobalScenarios {
			var cols []string
			for _, b := range rep.Buckets {
				cols = append(cols, fmt.Sprintf("%d 家 (**%.0f%%**)", sc.BucketPoolCounts[b.BucketID], sc.TopOverlapPct[b.BucketID]))
			}
			for len(cols) < 3 {
				cols = append(cols, "-")
			}
			fmt.Fprintf(&md, "| %s | %d | %s | %s | %s |\n",
				sc.Label, sc.SurvivedHardRej, cols[0], cols[1], cols[2])
		}
		fmt.Fprintf(&md, "\n")

		fmt.Fprintf(&md, "### 2. 单参数孤立 ±20%% 敏感度扫描（Top 10 敏感阈值）\n\n")
		fmt.Fprintf(&md, "| 所属模块 | 规则ID | 指标 | 基准阈值 | 严苛(+20%%) | 宽松(-20%%) | 候选池变化(严~宽) | 池弹性振幅 | 严苛Top5保留 | 宽松Top5保留 |\n")
		fmt.Fprintf(&md, "| :--- | :--- | :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: |\n")
		limit := 10
		if len(rep.OATParameters) < limit {
			limit = len(rep.OATParameters)
		}
		for i := 0; i < limit; i++ {
			p := rep.OATParameters[i]
			fmt.Fprintf(&md, "| `%s` | `%s` | `%s` | %s | %s | %s | %d ~ %d (基%d) | %.1f%% | **%.0f%%** | **%.0f%%** |\n",
				p.ScopeBucket, p.RuleID, p.Metric,
				fmtVal(p.Metric, p.BaseValue), fmtVal(p.Metric, p.StrictValue), fmtVal(p.Metric, p.LooseValue),
				p.StrictPool, p.LoosePool, p.BasePool, p.PoolSwingPct, p.StrictTopRetain, p.LooseTopRetain)
		}
		fmt.Fprintf(&md, "\n")

		fmt.Fprintf(&md, "### 3. 各商业模式桶蒙特卡洛联合扰动与权重稳定性明细\n\n")
		for _, b := range rep.Buckets {
			fmt.Fprintf(&md, "#### 【%s】— 基准入围 %d 家（MC 区间 %d ~ %d 家）\n\n",
				b.BucketName, b.BasePoolCount, b.MCPoolMin, b.MCPoolMax)
			fmt.Fprintf(&md, "- **300 次阈值联合随机扰动平均 Top-5 重合率**：**%.1f%%**\n", b.AvgMCTopOverlapPct)
			fmt.Fprintf(&md, "- **300 次排序因子权重 ±20%% 微扰平均 Top-5 重合率**：**%.1f%%**\n", b.AvgWtTopOverlapPct)
			fmt.Fprintf(&md, "- **留一法（LOFO 任意拿掉 1 个排序因子）最低 Top-5 重合率**：**%.0f%%**\n\n", b.MinLOFOOverlapPct)

			fmt.Fprintf(&md, "| 身份 | 代码 | 名称 | 行业 | 阈值MC Top5命中率 | MC入池率 | 权重±20%%命中率 | LOFO留一法保留率 | 入选时平均名次 |\n")
			fmt.Fprintf(&md, "| :---: | :--- | :--- | :--- | :---: | :---: | :---: | :---: | :---: |\n")
			for _, st := range b.StockStabilities {
				role := "替补挑战"
				if st.InBaselineTopN {
					role = fmt.Sprintf("**基准#%d**", st.BaselinePos)
				}
				fmt.Fprintf(&md, "| %s | `%s` | %s | %s | **%.1f%%** | %.1f%% | **%.1f%%** | %.0f%% | %.2f |\n",
					role, st.Symbol, st.Name, st.Industry,
					st.ThresholdHitRatePct, st.PoolQualifyRatePct, st.WeightHitRatePct, st.LOFORetentionPct, st.MeanPosWhenInTop)
			}
			fmt.Fprintf(&md, "\n")
		}
	}

	if err := os.WriteFile(mdPath, md.Bytes(), 0644); err != nil {
		return jsonPath, "", err
	}
	return jsonPath, mdPath, nil
}

func fmtVal(metric string, val float64) string {
	switch metric {
	case "years_count", "dividend_streak_years", "dividend_growth_years":
		return fmt.Sprintf("%.0f年", val)
	case "revenue", "market_cap":
		return fmt.Sprintf("%.2f亿", val/1e8)
	case "ocf_to_ni_3y", "fcf_to_ni_3y", "interest_coverage", "net_debt_to_ebitda", "debt_to_equity":
		return fmt.Sprintf("%.2fx", val)
	default:
		return fmt.Sprintf("%.2f%%", val*100)
	}
}

func trunc(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes-1]) + "…"
}
