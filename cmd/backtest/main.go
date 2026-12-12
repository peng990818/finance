package main

import (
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
	"finance/internal/backtest"
	"finance/internal/collector"
	"finance/internal/domain"
	"finance/internal/pipeline"
)

func main() {
	marketFlag := flag.String("market", "all", "Market to backtest: cn, us, or all")
	configDir := flag.String("config-dir", "", "Pipeline config directory (defaults to CONFIG_DIR or ./configs)")
	dataDir := flag.String("data-dir", "", "Data directory (defaults to DATA_DIR or ./data)")
	outDir := flag.String("out", "", "Output directory for backtest report & JSON (defaults to data-dir)")
	offline := flag.Bool("offline", false, "Use local price & quote caches only without network requests")
	rescreen := flag.Bool("rescreen", false, "Recompute ScreenReport instead of loading cached data/screen_result_{market}.json")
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
		for _, part := range strings.Split(*marketFlag, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				markets = append(markets, domain.Market(strings.ToUpper(trimmed)))
			}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	out := backtest.BacktestOutput{
		GeneratedAt: time.Now().UTC(),
	}

	for _, m := range markets {
		start := time.Now()
		mc, err := reg.Get(m)
		if err != nil {
			log.Fatalf("[%s] collector lookup failed: %v", m, err)
		}
		companies, _, err := mc.LoadLocalCompanies(cfg.DataDir)
		if err != nil {
			log.Fatalf("[%s] load local companies failed: %v", m, err)
		}
		if quotes, qErr := mc.FetchQuotes(ctx, companies, cfg.DataDir, true, cfg.MaxConcurrency); qErr == nil && len(quotes) > 0 {
			for i := range companies {
				if q, ok := quotes[companies[i].Stock.Symbol]; ok && q.MarketCap > 0 {
					qCopy := q
					companies[i].Quote = &qCopy
				}
			}
		}

		rep, err := loadOrRunScreenReport(ctx, engine, m, cfg.DataDir, *offline, *rescreen, cfg.MaxConcurrency)
		if err != nil {
			log.Fatalf("[%s] obtain screen report failed: %v", m, err)
		}

		mk, err := backtest.RunMarketBacktest(ctx, rep, companies, cfg.DataDir, *offline)
		if err != nil {
			log.Fatalf("[%s] backtest failed: %v", m, err)
		}
		out.Markets = append(out.Markets, *mk)
		printTerminalSummary(mk, time.Since(start))
	}

	jPath, mdPath, err := backtest.SaveOutputs(&out, targetOut)
	if err != nil {
		log.Fatalf("save backtest outputs failed: %v", err)
	}
	fmt.Printf("  输出 10 年回测报告: %s\n", mdPath)
	fmt.Printf("  输出 10 年回测数据: %s\n\n", jPath)
}

func loadOrRunScreenReport(
	ctx context.Context,
	engine *pipeline.Engine,
	m domain.Market,
	dataDir string,
	offline bool,
	rescreen bool,
	concurrency int,
) (*domain.ScreenReport, error) {
	if !rescreen {
		cachedPath := filepath.Join(dataDir, fmt.Sprintf("screen_result_%s.json", strings.ToLower(string(m))))
		if raw, err := os.ReadFile(cachedPath); err == nil {
			var rep domain.ScreenReport
			if json.Unmarshal(raw, &rep) == nil && len(rep.Buckets) > 0 {
				return &rep, nil
			}
		}
	}
	return engine.RunMarket(ctx, m, pipeline.RunOptions{
		DataDir:       dataDir,
		EnableQuotes:  true,
		OfflineQuotes: offline,
		EnableLLM:     false,
		Concurrency:   concurrency,
	})
}

func printTerminalSummary(mk *backtest.MarketBacktest, elapsed time.Duration) {
	fmt.Printf("\n========================================================================================================\n")
	fmt.Printf(" [%s] 10年牛熊穿越回测摘要 (%s ~ %s | 基准: %s | 耗时 %s)\n",
		mk.Market, mk.Start, mk.End, mk.Benchmark, elapsed.Round(time.Millisecond))
	fmt.Printf("========================================================================================================\n")
	fmt.Printf("   %-24s | CAGR=%6.1f%% | MDD=%6.1f%% | Sharpe=%5.2f | Calmar=%5.2f\n",
		"基准 "+mk.Benchmark, mk.BenchStats.CAGR*100, mk.BenchStats.MaxDrawdown*100, mk.BenchStats.Sharpe, mk.BenchStats.Calmar)
	for _, b := range mk.Buckets {
		fmt.Printf("   %-24s | CAGR=%6.1f%% | MDD=%6.1f%% | Sharpe=%5.2f | 下行捕获=%3.0f | 熊市跑赢率=%3.0f%% | 标的=%v\n",
			b.BucketName, b.Stats.CAGR*100, b.Stats.MaxDrawdown*100, b.Stats.Sharpe, b.Stats.DownCapture, b.BearWinRate, b.Symbols)
		if len(b.Missing) > 0 {
			fmt.Printf("     [WARN] 缺失行情: %v\n", b.Missing)
		}
	}
	if mk.CashCow != nil {
		fmt.Printf(" [稳健现金牛] 下行捕获均值=%.0f | 熊市分红维持率=%.0f%% | 10年FCF/分红覆盖=%.2fx | 全部自我造血=%v\n",
			mk.CashCow.AvgDownCapture, mk.CashCow.AvgBearMaintain, mk.CashCow.AvgFCFCoverage, mk.CashCow.AllSelfFunded)
	}
	if mk.HighMoat != nil {
		fmt.Printf(" [高护城河]   ≥15%%回撤修复率: 组合=%.0f%% (中位%.0f交易日) vs 基准=%.0f%% (中位%.0f交易日) | 熊底后12M=%.1f%%\n",
			mk.HighMoat.Portfolio.RecoveryRatePct, mk.HighMoat.Portfolio.MedianTroughDays,
			mk.HighMoat.Benchmark.RecoveryRatePct, mk.HighMoat.Benchmark.MedianTroughDays,
			mk.HighMoat.Portfolio.Rebound12M)
	}
	if mk.HighGrowth != nil {
		fmt.Printf(" [高成长止损] 最优规则=%s (%s)\n", mk.HighGrowth.BestLabel, mk.HighGrowth.BestID)
		for _, r := range mk.HighGrowth.Rules {
			fmt.Printf("   %-20s -> CAGR=%6.1f%% | MDD=%6.1f%% | Calmar=%5.2f | 触发=%2d次 | 60日卖飞=%3.0f%% | 效率=%5.2f\n",
				r.Rule.Label, r.Stats.CAGR*100, r.Stats.MaxDrawdown*100, r.Stats.Calmar, r.Exits, r.WhipsawPct, r.Efficiency)
		}
	}
	fmt.Println()
}
