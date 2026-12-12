package docgen

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"finance/internal/domain"
)

// SaveInvestmentDocument writes the Stage 6 Markdown investment document to disk atomically.
func SaveInvestmentDocument(rep *domain.ScreenReport, outDir string) (string, error) {
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return "", err
	}
	filename := fmt.Sprintf("investment_doc_%s.md", strings.ToLower(string(rep.Market)))
	fullPath := filepath.Join(outDir, filename)

	content := GenerateInvestmentDocument(rep)
	tmp := fullPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, fullPath); err != nil {
		return "", err
	}
	return fullPath, nil
}

// GenerateInvestmentDocument renders a comprehensive, institutional-grade Markdown Investment Document (Stage 6: 形成投资文档).
func GenerateInvestmentDocument(rep *domain.ScreenReport) string {
	var b bytes.Buffer

	marketLabel := string(rep.Market)
	ccySym := "¥"
	unitName := "亿元"
	switch rep.Market {
	case domain.MarketCN:
		marketLabel = "A股"
		ccySym = "¥"
		unitName = "亿元"
	case domain.MarketUS:
		marketLabel = "美股"
		ccySym = "$"
		unitName = "亿美元"
	}

	yearSpan := "N/A"
	if len(rep.YearsLoaded) > 0 {
		yearSpan = fmt.Sprintf("%d–%d (%d个财年)", rep.YearsLoaded[0], rep.YearsLoaded[len(rep.YearsLoaded)-1], len(rep.YearsLoaded))
	}
	llmBadge := "未启用"
	if rep.LLMEnabled && rep.LLMProvider != "" {
		llmBadge = fmt.Sprintf("%s (`%s`)", rep.LLMProvider, rep.LLMModel)
	}

	fmt.Fprintf(&b, "# %s商业模式分桶与 DeepSeek 建仓投研文档\n\n", marketLabel)
	fmt.Fprintf(&b, "> **生成时间**：%s  \n", rep.GeneratedAt.Format("2006-01-02 15:04:05 UTC"))
	fmt.Fprintf(&b, "> **数据接口**：%s ｜ **财报跨度**：%s ｜ **大模型引擎**：%s\n\n", rep.CollectorName, yearSpan, llmBadge)
	fmt.Fprintf(&b, "---\n\n")

	// =========================================================================
	// Section 1: Funnel Summary
	// =========================================================================
	fmt.Fprintf(&b, "## 一、六段式筛选漏斗与排雷总览\n\n")
	survPct := 0.0
	if rep.TotalCollected > 0 {
		survPct = float64(rep.SurvivedCount) / float64(rep.TotalCollected) * 100
	}
	fmt.Fprintf(&b, "- **1. 数据收集**：共加载全市场 **%d** 家上市公司（覆盖利润表、资产负债表、现金流量表、分红回购记录、行情估值快照与股价走势信息）。\n", rep.TotalCollected)
	fmt.Fprintf(&b, "- **2. 硬剔除（砍掉毒药与不可比标的）**：剔除 **%d** 家，保留健康可比底池 **%d** 家（留存率 **%.1f%%**）。\n",
		rep.HardRejectedCount, rep.SurvivedCount, survPct)

	type rejectItem struct {
		reason string
		count  int
	}
	var rejects []rejectItem
	for k, v := range rep.RejectionBreakdown {
		rejects = append(rejects, rejectItem{k, v})
	}
	sort.Slice(rejects, func(i, j int) bool {
		if rejects[i].count != rejects[j].count {
			return rejects[i].count > rejects[j].count
		}
		return rejects[i].reason < rejects[j].reason
	})
	if len(rejects) > 0 {
		limit := 8
		if len(rejects) < limit {
			limit = len(rejects)
		}
		fmt.Fprintf(&b, "\n| 硬剔除拦截规则 | 触发公司数 |\n| :--- | :---: |\n")
		for i := 0; i < limit; i++ {
			fmt.Fprintf(&b, "| %s | %d 家 |\n", rejects[i].reason, rejects[i].count)
		}
		fmt.Fprintf(&b, "\n")
	}

	// Highlight multi-bucket resonance stocks
	if len(rep.MultiBucketStocks) > 0 {
		fmt.Fprintf(&b, "### 多桶共振核心标的（同时打入多个商业模式桶前 N 名）\n\n")
		var syms []string
		for sym := range rep.MultiBucketStocks {
			syms = append(syms, sym)
		}
		sort.Strings(syms)
		for _, sym := range syms {
			name := lookupName(rep, sym)
			fmt.Fprintf(&b, "- **`%s` %s**：同时入选 **%s**\n", sym, name, strings.Join(rep.MultiBucketStocks[sym], " + "))
		}
		fmt.Fprintf(&b, "\n")
	}

	// =========================================================================
	// Section 2: Three Business Model Buckets Summary Tables
	// =========================================================================
	fmt.Fprintf(&b, "---\n\n## 二、三大商业模式桶零权重排序 Top 榜单与建仓总表\n\n")

	for idx, bucket := range rep.Buckets {
		fmt.Fprintf(&b, "### 2.%d 【%s】（%s）— 入围 %d 家，零权重排序 Top %d\n\n",
			idx+1, bucket.Name, bucket.Tagline, bucket.QualifiedCount, bucket.TopN)
		if bucket.Description != "" {
			fmt.Fprintf(&b, "_%s_\n\n", bucket.Description)
		}
		if len(bucket.TopStocks) == 0 {
			fmt.Fprintf(&b, "> 当前筛选条件下暂无达标公司。\n\n")
			continue
		}

		fmt.Fprintf(&b, "| 排名 | 代码 | 名称 | 行业 | 零权重分 | 现价 | 总市值(%s) | PE | 股息率 | FCF收益率 | 52周分位 | DeepSeek结论 | 建议建仓区间 | 建议仓位上限 |\n", unitName)
		fmt.Fprintf(&b, "| :---: | :--- | :--- | :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: |\n")

		for _, rs := range bucket.TopStocks {
			pxStr, capStr, peStr, divStr, fcfYStr, pos52Str := "-", "-", "-", "-", "-", "-"
			if rs.Quote != nil && rs.Quote.MarketCap > 0 {
				pxStr = fmt.Sprintf("%s%.2f", ccySym, rs.Quote.Price)
				capStr = fmt.Sprintf("%.1f", rs.Quote.MarketCap/1e8)
				if rs.Metrics["pe"] > 0 {
					peStr = fmt.Sprintf("%.1fx", rs.Metrics["pe"])
				}
				divStr = fmt.Sprintf("%.2f%%", rs.Metrics["dividend_yield"]*100)
				fcfYStr = fmt.Sprintf("%.2f%%", rs.Metrics["fcf_yield"]*100)
			}
			if rs.PriceInfo != nil && rs.PriceInfo.High52W > 0 {
				pos52Str = fmt.Sprintf("%.0f%%", rs.PriceInfo.PositionIn52W*100)
			}

			llmAction, buyZone, maxWt := "-", "-", "-"
			if rs.LLMAnalysis != nil {
				llmAction = fmt.Sprintf("**%s** (%d%%)", rs.LLMAnalysis.Action, rs.LLMAnalysis.Conviction)
				if rs.LLMAnalysis.IdealBuyHigh > 0 {
					buyZone = fmt.Sprintf("%s%.2f ~ %s%.2f", ccySym, rs.LLMAnalysis.IdealBuyLow, ccySym, rs.LLMAnalysis.IdealBuyHigh)
				}
				if rs.LLMAnalysis.SuggestedMaxWeightPct > 0 {
					maxWt = fmt.Sprintf("%.1f%%", rs.LLMAnalysis.SuggestedMaxWeightPct)
				}
			}

			resonanceMark := ""
			if len(rs.AlsoInBuckets) > 1 {
				resonanceMark = " ★"
			}
			fmt.Fprintf(&b, "| #%d | `%s` | %s%s | %s | **%.1f** | %s | %s | %s | %s | %s | %s | %s | %s | %s |\n",
				rs.Position, rs.Stock.Symbol, rs.Stock.Name, resonanceMark, rs.Stock.Industry,
				rs.ZeroWeightScore, pxStr, capStr, peStr, divStr, fcfYStr, pos52Str, llmAction, buyZone, maxWt)
		}
		fmt.Fprintf(&b, "\n")

		// Factor rank breakdown sub-table
		fmt.Fprintf(&b, "**零权重排序各因子桶内表现明细：**\n\n")
		for _, rs := range bucket.TopStocks {
			var parts []string
			for _, f := range rs.Factors {
				parts = append(parts, fmt.Sprintf("%s: `%s` (#%.0f/%d)", f.Label, fmtDocMetric(f.Metric, f.RawValue), f.Rank, f.TotalCount))
			}
			fmt.Fprintf(&b, "- **#%d %s (%s)** — 平均秩次 `%.2f`：%s\n",
				rs.Position, rs.Stock.Name, rs.Stock.Symbol, rs.AvgOrdinalRank, strings.Join(parts, " ｜ "))
		}
		fmt.Fprintf(&b, "\n")
	}

	// =========================================================================
	// Section 3: Individual Stock Deep-Dive & Position-Building Plans
	// =========================================================================
	fmt.Fprintf(&b, "---\n\n## 三、重点入选标的深度投研与实盘分批建仓方案\n\n")

	// Deduplicate across buckets while preserving bucket order
	seen := make(map[string]bool)
	var uniqueStocks []domain.RankedStock
	bucketTagsBySym := make(map[string][]string)
	for _, bucket := range rep.Buckets {
		for _, rs := range bucket.TopStocks {
			bucketTagsBySym[rs.Stock.Symbol] = append(bucketTagsBySym[rs.Stock.Symbol],
				fmt.Sprintf("【%s】#%d (零权重分 %.1f)", bucket.Name, rs.Position, rs.ZeroWeightScore))
			if !seen[rs.Stock.Symbol] {
				seen[rs.Stock.Symbol] = true
				uniqueStocks = append(uniqueStocks, rs)
			}
		}
	}

	for idx, rs := range uniqueStocks {
		st := rs.Stock
		m := rs.Metrics
		fmt.Fprintf(&b, "### 3.%d %s（`%s`）— %s\n\n", idx+1, st.Name, st.Symbol, strings.Join(bucketTagsBySym[st.Symbol], " · "))

		// Company basic metadata
		var metaParts []string
		metaParts = append(metaParts, fmt.Sprintf("**行业**：%s", st.Industry))
		if st.Ownership != "" {
			metaParts = append(metaParts, fmt.Sprintf("**企业性质**：%s", st.Ownership))
		}
		if st.ActualController != "" {
			metaParts = append(metaParts, fmt.Sprintf("**实际控制人**：%s", st.ActualController))
		}
		fmt.Fprintf(&b, "- %s\n", strings.Join(metaParts, " ｜ "))
		if st.MainBusiness != "" {
			fmt.Fprintf(&b, "- **主营业务**：%s\n", st.MainBusiness)
		}

		// Valuation & Price Action summary line
		if rs.Quote != nil && rs.Quote.MarketCap > 0 {
			fmt.Fprintf(&b, "- **行情估值快照**：现价 **%s%.2f** ｜ 总市值 **%.2f%s** ｜ PE **%.2fx** ｜ PB **%.2fx** ｜ 股息率 **%.2f%%** ｜ FCF收益率 **%.2f%%**\n",
				ccySym, rs.Quote.Price, rs.Quote.MarketCap/1e8, unitName,
				m["pe"], m["pb"], m["dividend_yield"]*100, m["fcf_yield"]*100)
		}
		if pi := rs.PriceInfo; pi != nil && pi.CurrentPrice > 0 {
			fmt.Fprintf(&b, "- **股价位置与技术面**：52周区间 `[%s%.2f, %s%.2f]`（分位 **%.1f%%**，距高点回撤 **%.1f%%**）｜ MA20/60/200=`%.2f / %.2f / %.2f` ｜ RSI(14)=`%.1f` ｜ 支撑位=`%s%.2f`（强支撑 `%s%.2f`）｜ 趋势：`%s`\n",
				ccySym, pi.Low52W, ccySym, pi.High52W, pi.PositionIn52W*100, pi.DrawdownFrom52WHigh*100,
				pi.MA20, pi.MA60, pi.MA200, pi.RSI14, ccySym, pi.SupportLevel, ccySym, pi.StrongSupportLevel, pi.TrendState)
		}
		fmt.Fprintf(&b, "- **核心质量与成长**：3年均ROE **%.1f%%**（5年最低 **%.1f%%**）｜ 3年均ROIC **%.1f%%** ｜ 3年均毛利率 **%.1f%%** ｜ 资本开支/OCF **%.1f%%** ｜ 3年营收CAGR **%.1f%%** ｜ 3年净利CAGR **%.1f%%** ｜ 3年净现比 **%.2fx**\n\n",
			m["roe_3y_avg"]*100, m["roe_min"]*100, m["roic_3y_avg"]*100, m["gross_margin_3y_avg"]*100,
			m["capex_to_ocf"]*100, m["revenue_cagr_3y"]*100, m["net_income_cagr_3y"]*100, m["ocf_to_ni_3y"])

		// Multi-year statement trajectory mini-table
		if len(rs.RecentReports) > 0 {
			fmt.Fprintf(&b, "#### 近年财务三表与分红轨迹（单位：%s）\n\n", unitName)
			fmt.Fprintf(&b, "| 财年 | 营业收入 | 毛利率 | 归母净利 | 扣非净利 | 经营现金流 | 资本开支 | 自由现金流 | 现金分红 | 有息负债 | 归母净资产 | ROE |\n")
			fmt.Fprintf(&b, "| :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: |\n")
			for _, r := range rs.RecentReports {
				gm := 0.0
				if r.Revenue > 0 && r.GrossProfit > 0 {
					gm = (r.GrossProfit / r.Revenue) * 100
				}
				roe := 0.0
				if r.ShareholdersEquity > 0 {
					roe = (r.NetIncome / r.ShareholdersEquity) * 100
				}
				fmt.Fprintf(&b, "| FY%d | %.2f | %.1f%% | %.2f | %.2f | %.2f | %.2f | %.2f | %.2f | %.2f | %.2f | %.1f%% |\n",
					r.FiscalYear, r.Revenue/1e8, gm, r.NetIncome/1e8, r.DeductNetIncome/1e8,
					r.OperatingCashFlow/1e8, math.Abs(r.CapitalExpenditure)/1e8, r.FreeCashFlow/1e8,
					math.Abs(r.DividendsPaid)/1e8, r.TotalDebt/1e8, r.ShareholdersEquity/1e8, roe)
			}
			fmt.Fprintf(&b, "\n")
		}

		// Stage 5: DeepSeek LLM Analysis & Position Plan
		if ai := rs.LLMAnalysis; ai != nil {
			fmt.Fprintf(&b, "#### DeepSeek 深度分析与建仓建议（模型：`%s`）\n\n", ai.Model)
			fmt.Fprintf(&b, "- **操作评级**：**%s**（置信度 **%d%%**） ｜ **建议单票仓位上限**：**%.1f%%** ｜ **理想建仓区间**：**%s%.2f ~ %s%.2f**\n",
				ai.Action, ai.Conviction, ai.SuggestedMaxWeightPct, ccySym, ai.IdealBuyLow, ccySym, ai.IdealBuyHigh)
			fmt.Fprintf(&b, "- **核心投资摘要**：%s\n", ai.ExecutiveSummary)
			fmt.Fprintf(&b, "- **商业模式与护城河**：%s\n", ai.BusinessAndMoat)
			fmt.Fprintf(&b, "- **三表财务与周期位置诊断**：%s\n", ai.FinancialDiagnosis)
			fmt.Fprintf(&b, "- **估值水位与股价择时评估**：%s\n", ai.ValuationAndPriceTiming)
			if ai.BuyZoneRationale != "" {
				fmt.Fprintf(&b, "- **建仓区间锚定依据**：%s\n", ai.BuyZoneRationale)
			}
			fmt.Fprintf(&b, "\n")

			if len(ai.Tranches) > 0 {
				fmt.Fprintf(&b, "**实盘三段式分批建仓计划：**\n\n")
				fmt.Fprintf(&b, "| 批次 | 建议触发价格 | 占该股目标仓位 | 折算组合总仓位 | 执行条件与逻辑 |\n")
				fmt.Fprintf(&b, "| :---: | :---: | :---: | :---: | :--- |\n")
				for _, tr := range ai.Tranches {
					portPct := (ai.SuggestedMaxWeightPct * tr.AllocationPct) / 100.0
					fmt.Fprintf(&b, "| 第 %d 批 | **%s%.2f** | %.0f%% | %.2f%% | %s |\n",
						tr.Batch, ccySym, tr.TriggerPrice, tr.AllocationPct, portPct, tr.Condition)
				}
				fmt.Fprintf(&b, "\n")
			}

			if len(ai.BullPoints) > 0 {
				fmt.Fprintf(&b, "**核心看多逻辑：**\n")
				for _, pt := range ai.BullPoints {
					fmt.Fprintf(&b, "- %s\n", pt)
				}
				fmt.Fprintf(&b, "\n")
			}
			if len(ai.RiskAndExitTriggers) > 0 {
				fmt.Fprintf(&b, "**核心风险与证伪退出条件：**\n")
				for _, rw := range ai.RiskAndExitTriggers {
					fmt.Fprintf(&b, "- %s\n", rw)
				}
				fmt.Fprintf(&b, "\n")
			}
		}
		fmt.Fprintf(&b, "---\n\n")
	}

	fmt.Fprintf(&b, "## 四、风险提示与免责声明\n\n")
	fmt.Fprintf(&b, "本投资文档由量化六段式筛选引擎（三表排雷 + 商业模式分桶 + 零权重排序）结合 DeepSeek 大模型基于公开历史财务报表与市场行情自动生成，仅供投资研究与组合参考，不构成任何证券买卖邀约或收益保证。市场有风险，建仓请严格遵守分批纪律与单票仓位上限。\n")
	return b.String()
}

func lookupName(rep *domain.ScreenReport, symbol string) string {
	for _, b := range rep.Buckets {
		for _, rs := range b.TopStocks {
			if rs.Stock.Symbol == symbol {
				return rs.Stock.Name
			}
		}
	}
	return symbol
}

func fmtDocMetric(metric string, val float64) string {
	switch metric {
	case "dividend_streak_years", "dividend_growth_years", "years_count":
		return fmt.Sprintf("%.0f年", val)
	case "ocf_to_ni", "ocf_to_ni_3y", "fcf_to_ni_3y", "debt_to_equity", "net_debt_to_ebitda", "pe", "pb", "peg":
		return fmt.Sprintf("%.2fx", val)
	default:
		return fmt.Sprintf("%.1f%%", val*100)
	}
}
