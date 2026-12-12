package backtest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"finance/internal/domain"
)

// MarketBacktest is the full 10-year backtest output for one market.
type MarketBacktest struct {
	Market      domain.Market    `json:"market"`
	Benchmark   string           `json:"benchmark"`
	Start       string           `json:"start"`
	End         string           `json:"end"`
	BenchStats  PerfStats        `json:"benchmark_stats"`
	BenchRegime []RegimeWindow   `json:"regimes"`
	Buckets     []BucketBacktest `json:"buckets"`
	CashCow     *CashCowStudy    `json:"cash_cow_study,omitempty"`
	HighMoat    *HighMoatStudy   `json:"high_moat_study,omitempty"`
	HighGrowth  *HighGrowthStudy `json:"high_growth_study,omitempty"`
}

// BacktestOutput bundles all markets.
type BacktestOutput struct {
	GeneratedAt time.Time        `json:"generated_at"`
	Markets     []MarketBacktest `json:"markets"`
}

// RunMarketBacktest runs the three bucket studies on the screened Top-N winners.
func RunMarketBacktest(ctx context.Context, rep *domain.ScreenReport, companies []domain.CompanyRecord, dataDir string, offline bool) (*MarketBacktest, error) {
	m := rep.Market
	recBySym := map[string]domain.CompanyRecord{}
	for _, c := range companies {
		recBySym[c.Stock.Symbol] = c
	}
	names := map[string]string{}
	bucketSyms := map[string][]string{}
	bucketNames := map[string]string{}
	var order []string
	seen := map[string]bool{}
	var all []string
	for _, b := range rep.Buckets {
		order = append(order, b.ID)
		bucketNames[b.ID] = b.Name
		for _, rs := range b.TopStocks {
			names[rs.Stock.Symbol] = rs.Stock.Name
			bucketSyms[b.ID] = append(bucketSyms[b.ID], rs.Stock.Symbol)
			if rs.Quote != nil {
				if rec, ok := recBySym[rs.Stock.Symbol]; ok && rec.Quote == nil {
					q := *rs.Quote
					rec.Quote = &q
					recBySym[rs.Stock.Symbol] = rec
				}
			}
			if !seen[rs.Stock.Symbol] {
				seen[rs.Stock.Symbol] = true
				all = append(all, rs.Stock.Symbol)
			}
		}
	}
	bars, err := EnsureHistoricalPrices(ctx, m, all, dataDir, offline)
	if err != nil {
		return nil, err
	}
	bench := BenchmarkSymbol(m)
	dates := BenchDates(bars[bench])
	if len(dates) < 250 {
		return nil, fmt.Errorf("benchmark window too short: %d bars", len(dates))
	}
	benchSeries := NormalizedSeries(dates, AlignPrices(dates, bars[bench]))
	rf := RiskFreeRate(m)
	regs := RegimesFor(m)

	out := &MarketBacktest{Market: m, Benchmark: bench, Start: dates[0], End: dates[len(dates)-1], BenchRegime: regs}
	out.BenchStats = ComputeStats(benchSeries, rf)

	portBy := map[string]Series{}
	for _, id := range order {
		var aligned [][]float64
		bb := BucketBacktest{BucketID: id, BucketName: bucketNames[id]}
		for _, sym := range bucketSyms[id] {
			b, ok := bars[sym]
			if !ok {
				bb.Missing = append(bb.Missing, sym)
				continue
			}
			bb.Symbols = append(bb.Symbols, sym)
			aligned = append(aligned, AlignPrices(dates, b))
		}
		if len(aligned) == 0 {
			out.Buckets = append(out.Buckets, bb)
			continue
		}
		port := BuildEqualWeightNAV(dates, aligned)
		portBy[id] = port
		bb.Stats = ComputeStats(port, rf)
		bb.Stats.UpCapture, bb.Stats.DownCapture = CaptureRatios(port, benchSeries)
		bb.Regimes, bb.BearWinRate = RegimeTable(port, benchSeries, regs)
		out.Buckets = append(out.Buckets, bb)
	}

	pick := func(id string) []string {
		var s []string
		for _, sym := range bucketSyms[id] {
			if _, ok := bars[sym]; ok {
				s = append(s, sym)
			}
		}
		return s
	}
	if syms := pick("cash_cow"); len(syms) > 0 {
		var recs []domain.CompanyRecord
		for _, s := range syms {
			if r, ok := recBySym[s]; ok {
				recs = append(recs, r)
			}
		}
		st := RunCashCowStudy(m, recs, dates, bars, benchSeries)
		out.CashCow = &st
	}
	if syms := pick("high_moat"); len(syms) > 0 {
		st := RunHighMoatRecoveryStudy(m, names, syms, dates, bars, portBy["high_moat"], benchSeries)
		out.HighMoat = &st
	}
	if syms := pick("high_growth"); len(syms) > 0 {
		st := RunHighGrowthStopLossStudy(m, names, syms, dates, bars)
		out.HighGrowth = &st
	}
	return out, nil
}

func pct(v float64) string { return fmt.Sprintf("%.1f%%", v*100) }

// SaveOutputs writes the JSON result and Markdown report.
func SaveOutputs(out *BacktestOutput, outDir string) (string, string, error) {
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return "", "", err
	}
	jp := filepath.Join(outDir, "backtest_10y_result.json")
	mp := filepath.Join(outDir, "backtest_10y_report.md")
	raw, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return "", "", err
	}
	if err := os.WriteFile(jp, raw, 0644); err != nil {
		return "", "", err
	}
	return jp, mp, os.WriteFile(mp, []byte(RenderMarkdown(out)), 0644)
}

// RenderMarkdown renders the 10-year bull/bear backtest report.
func RenderMarkdown(out *BacktestOutput) string {
	var b bytes.Buffer
	fmt.Fprintf(&b, "# 十年（2016-12 ~ 2026-12）牛熊穿越回测报告\n\n")
	fmt.Fprintf(&b, "- **生成时间**：%s\n", out.GeneratedAt.Format("2006-01-02 15:04:05 UTC"))
	fmt.Fprintf(&b, "- **方法**：对当前筛选出的各桶 Top-5 标的，使用后复权日线（含分红再投资）做等权组合（每年首个交易日再平衡），基准为沪深300(`000300.SH`)/标普500ETF(`SPY`)。\n")
	fmt.Fprintf(&b, "- **重要局限（幸存者/事后选择偏差）**：入选名单基于最新财报与当前估值筛出，属**事后入选标的的十年基因压力测试**，并非可交易的历史策略净值；绝对收益偏乐观，应重点看相对基准的**回撤防御、修复速度与止损行为**。\n\n")
	for _, mk := range out.Markets {
		fmt.Fprintf(&b, "---\n\n## 市场：[%s]（基准 `%s`，%s ~ %s）\n\n", mk.Market, mk.Benchmark, mk.Start, mk.End)
		fmt.Fprintf(&b, "### 1. 三桶 vs 基准 十年全周期\n\n")
		fmt.Fprintf(&b, "| 组合 | CAGR | 最大回撤 | Sharpe | Sortino | Calmar | 上行捕获 | 下行捕获 | 熊市跑赢率 |\n| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: |\n")
		bs := mk.BenchStats
		fmt.Fprintf(&b, "| **基准 %s** | %s | %s | %.2f | %.2f | %.2f | 100 | 100 | - |\n", mk.Benchmark, pct(bs.CAGR), pct(bs.MaxDrawdown), bs.Sharpe, bs.Sortino, bs.Calmar)
		for _, bk := range mk.Buckets {
			s := bk.Stats
			fmt.Fprintf(&b, "| %s | %s | %s | %.2f | %.2f | %.2f | %.0f | %.0f | %.0f%% |\n", bk.BucketName, pct(s.CAGR), pct(s.MaxDrawdown), s.Sharpe, s.Sortino, s.Calmar, s.UpCapture, s.DownCapture, bk.BearWinRate)
		}
		fmt.Fprintf(&b, "\n**牛熊区间表现矩阵（组合收益 / 基准收益 / 组合区间最大回撤）**\n\n| 区间 | 类型 |")
		for _, bk := range mk.Buckets {
			fmt.Fprintf(&b, " %s |", bk.BucketName)
		}
		fmt.Fprintf(&b, " 基准 |\n| :--- | :---: |")
		for range mk.Buckets {
			fmt.Fprintf(&b, " :---: |")
		}
		fmt.Fprintf(&b, " :---: |\n")
		for _, r := range mk.BenchRegime {
			fmt.Fprintf(&b, "| %s | %s |", r.Name, r.Kind)
			var br RegimePerf
			for _, bk := range mk.Buckets {
				cell := "-"
				for _, rp := range bk.Regimes {
					if rp.Name == r.Name {
						cell = fmt.Sprintf("%s (MDD %s)", pct(rp.PortRet), pct(rp.PortMDD))
						br = rp
					}
				}
				fmt.Fprintf(&b, " %s |", cell)
			}
			fmt.Fprintf(&b, " %s (MDD %s) |\n", pct(br.BenchRet), pct(br.BenchMDD))
		}

		if cc := mk.CashCow; cc != nil {
			fmt.Fprintf(&b, "\n### 2. 【稳健现金牛】扛回撤与分红/现金流不断流\n\n")
			fmt.Fprintf(&b, "熊市财年(%v)；组合平均下行捕获率 **%.0f**，熊市年度分红维持率 **%.0f%%**，平均 10 年 FCF/分红覆盖 **%.2fx**，全部自我造血覆盖分红：**%v**。\n\n", cc.BearFiscalYearSet, cc.AvgDownCapture, cc.AvgBearMaintain, cc.AvgFCFCoverage, cc.AllSelfFunded)
			fmt.Fprintf(&b, "| 标的 | CAGR | 最大回撤(基准) | 下行捕获 | 最差熊市(基准) | 分红年数 | 正FCF年数 | 熊市年分红维持 | 熊市年均分红增速 | FCF/分红覆盖 | 分红CAGR | 累计回收本金 | 当前成本股息率 |\n| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: |\n")
			for _, s := range cc.Stocks {
				fmt.Fprintf(&b, "| %s(%s) | %s | %s (%s) | %.0f | %s (%s) | %d/%d | %d/%d | %d/%d | %.1f%% | %.2fx | %s | %.0f%% | %.1f%% |\n",
					s.Name, s.Symbol, pct(s.CAGR), pct(s.MaxDD), pct(s.BenchMaxDD), s.DownCapture, pct(s.WorstBearRet), pct(s.WorstBearBnch),
					s.DividendYears, s.FiscalYears, s.PositiveFCFYears, s.FiscalYears, s.BearYearsMaintain, s.BearYearsTotal,
					s.BearAvgDivGrowth, s.FCFCoverage, pct(s.DividendCAGR), s.CumCashRecovered, s.YieldOnCost)
			}
			fmt.Fprintf(&b, "\n> 累计回收本金/当前成本股息率基于等比例初始股本口径（Yahoo 拆股复权净价或东财复权价比折算的 2016 年入场市值）测算。\n")
		}

		if hm := mk.HighMoat; hm != nil {
			fmt.Fprintf(&b, "\n### 3. 【高护城河】深蹲后股价修复速度（回撤≥15%% 的所有历史回撤）\n\n")
			fmt.Fprintf(&b, "| 对象 | ≥15%%回撤次数 | 已修复 | 修复率 | 谷底→修复中位(交易日) | 水下中位(交易日) | 最大回撤 | 最大回撤修复 | Ulcer | 熊底后6M | 熊底后12M |\n| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: |\n")
			row := func(name string, s RecoveryStats) {
				fmt.Fprintf(&b, "| %s | %d | %d | %.0f%% | %.0f | %.0f | %.1f%% | %s | %.1f | %.1f%% | %.1f%% |\n", name, s.Episodes15, s.Recovered, s.RecoveryRatePct, s.MedianTroughDays, s.MedianUnderwater, s.MaxDDPct, recovLabel(s), s.UlcerIndex, s.Rebound6M, s.Rebound12M)
			}
			row("**基准**", hm.Benchmark)
			row("**高护城河组合**", hm.Portfolio)
			for _, s := range hm.Stocks {
				row(fmt.Sprintf("%s(%s)", s.Name, s.Symbol), s.Stats)
			}
		}

		if hg := mk.HighGrowth; hg != nil {
			fmt.Fprintf(&b, "\n### 4. 【高成长】止损线 10 年网格寻优（T+1 成交、单边 15bp、右侧再入场）\n\n")
			fmt.Fprintf(&b, "**最优止损规则：%s**（效率分 = 0.55×Calmar + 0.45×Sortino，CAGR 低于无止损一半者淘汰）\n\n", hg.BestLabel)
			fmt.Fprintf(&b, "| 规则 | CAGR | 最大回撤 | Calmar | Sortino | 触发次数 | 60日卖飞率 | 效率分 |\n| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: |\n")
			for _, r := range hg.Rules {
				mark := ""
				if r.Rule.ID == hg.BestID {
					mark = " ★"
				}
				fmt.Fprintf(&b, "| %s%s | %s | %s | %.2f | %.2f | %d | %.0f%% | %.2f |\n", r.Rule.Label, mark, pct(r.Stats.CAGR), pct(r.Stats.MaxDrawdown), r.Stats.Calmar, r.Stats.Sortino, r.Exits, r.WhipsawPct, r.Efficiency)
			}
			fmt.Fprintf(&b, "\n**单股最优止损线**\n\n| 标的 | 最优规则 | 无止损 CAGR/MDD | 最优 CAGR/MDD |\n| :--- | :--- | :---: | :---: |\n")
			sort.SliceStable(hg.PerStock, func(i, j int) bool { return hg.PerStock[i].Symbol < hg.PerStock[j].Symbol })
			for _, s := range hg.PerStock {
				fmt.Fprintf(&b, "| %s(%s) | %s | %s / %s | %s / %s |\n", s.Name, s.Symbol, s.BestLbl, pct(s.BHCAGR), pct(s.BHMDD), pct(s.BestCAG), pct(s.BestMDD))
			}
		}
		fmt.Fprintf(&b, "\n")
	}
	return b.String()
}

func recovLabel(s RecoveryStats) string {
	if s.MaxDDRecovery == "未修复" {
		return "未修复"
	}
	if s.MaxDDRecovery == "" {
		return "-"
	}
	return fmt.Sprintf("%s(%d日)", s.MaxDDRecovery, s.MaxDDRecovDays)
}
