package llm

import (
	"bytes"
	"fmt"
	"math"
	"strings"

	"finance/internal/domain"
)

const systemPrompt = `你是一位管理百亿资金的机构级基本面与价值投资基金经理，擅长穿透多年财务三表（利润表、资产负债表、现金流量表）、分红回购记录、估值水位与股价技术面结构，给出客观、冷酷、可执行的研究结论与分批建仓方案。

核心审视原则：
1. 拒绝盲目吹捧：即使标的是通过硬剔除、商业模式分桶与零权重排序选出的桶内前5名，你也必须严苛核查：它究竟是具备持久护城河的长跑赢家，还是处于周期景气顶点/一次性收益的高位陷阱？
2. 全量信息交叉验证：综合公司主营业务、实控人属性、近10年营收/净利/扣非/OCF/CapEx/FCF演进、资产负债结构、历年分红与回购诚意、当前PE/PB/FCF收益率/股息率，以及股价所处52周分位、均线趋势(MA20/60/200)、RSI和支撑阻力位。
3. 给出真正可落地的建仓建议：
   - 若当前估值合理偏低且基本面扎实，可给「积极建仓」或「分批低吸」；
   - 若公司质地极佳但当前估值显著透支或股价处于高位过热/下跌飞刀未企稳，必须诚实给出「观察等待回调」（明确回调到什么价格区间再买），绝不强行建议追高；
   - 若发现致命硬伤或景气见顶反转风险，直接给「暂缓规避」。
4. 三段式建仓方案（tranches）必须结合当前股价、估值锚点与关键技术支撑位给出具体的触发价格（trigger_price）、占该股目标仓位比例（allocation_pct，三批之和为100）以及明确的执行条件。

请严格且仅输出合法的 JSON 对象（不要输出任何 Markdown 代码块包裹或多余解释文字），JSON 字段结构必须完全如下：
{
  "action": "积极建仓 | 分批低吸 | 观察等待回调 | 暂缓规避",
  "conviction": 80,
  "executive_summary": "120~180字核心投资摘要：浓缩生意本质、财务成色、当前估值与股价位置判断及核心操作策略",
  "business_and_moat": "主营业务商业模式拆解、竞争壁垒来源、护城河宽窄与未来3-5年持续性评估",
  "financial_diagnosis": "基于多年三表数据诊断利润现金含金量、资本开支轻重、负债安全垫，明确判断是否存在周期高点伪装或隐性风险",
  "valuation_and_price_timing": "结合PE/PB/FCF收益率/股息率与当前股价52周分位、均线趋势、支撑阻力位，评估当前赔率与左侧/右侧入场时机",
  "ideal_buy_low": 0.0,
  "ideal_buy_high": 0.0,
  "buy_zone_rationale": "建议建仓区间上下沿的估值逻辑（如对应多少倍PE/股息率）与技术面支撑依据",
  "suggested_max_weight_pct": 6.0,
  "tranches": [
    {"batch": 1, "trigger_price": 0.0, "allocation_pct": 30, "condition": "第一批建仓触发价与执行条件"},
    {"batch": 2, "trigger_price": 0.0, "allocation_pct": 40, "condition": "第二批加仓触发价与执行条件"},
    {"batch": 3, "trigger_price": 0.0, "allocation_pct": 30, "condition": "第三批重仓/补仓触发价与执行条件"}
  ],
  "bull_points": ["核心看多逻辑1（附关键数据支撑）", "核心看多逻辑2", "核心看多逻辑3"],
  "risk_and_exit_triggers": ["核心风险点1及触发减仓/清仓的量化证伪条件", "核心风险点2及证伪退出条件"]
}`

// BuildUserPrompt constructs the comprehensive company dossier prompt for DeepSeek.
func BuildUserPrompt(d StockDossier) string {
	var b bytes.Buffer
	st := d.Company.Stock
	ccyUnit := "亿元人民币 (CNY)"
	pxCcy := "元"
	scale := 1e8
	if st.Market == domain.MarketUS {
		ccyUnit = "亿美元 (USD)"
		pxCcy = "美元($)"
		scale = 1e8
	}

	fmt.Fprintf(&b, "请对以下通过量化商业模式分桶与零权重排序入围的上市公司进行深度投研分析，并给出具体建仓建议：\n\n")

	// 1. Basic Company Profile
	fmt.Fprintf(&b, "=== 一、公司基本档案 ===\n")
	fmt.Fprintf(&b, "- 股票代码: %s | 名称: %s | 市场: %s | 计价单位: %s\n", st.Symbol, st.Name, st.Market, pxCcy)
	fmt.Fprintf(&b, "- 所属行业: %s (板块: %s)\n", st.Industry, st.Sector)
	if st.Ownership != "" {
		fmt.Fprintf(&b, "- 企业性质: %s | 实际控制人: %s\n", st.Ownership, nonEmpty(st.ActualController, "未披露/无实控人"))
	}
	if st.MainBusiness != "" {
		fmt.Fprintf(&b, "- 主营业务全景: %s\n", st.MainBusiness)
	}

	// 2. Bucket Standings & Zero-Weight Ranking
	fmt.Fprintf(&b, "\n=== 二、入选商业模式分桶与零权重排序表现 ===\n")
	if len(d.MatchedBuckets) > 1 {
		fmt.Fprintf(&b, "- 【多桶共振标的】：该股同时打入 %d 个商业模式桶的前列！\n", len(d.MatchedBuckets))
	}
	for _, mb := range d.MatchedBuckets {
		fmt.Fprintf(&b, "- 分桶【%s】（%s）：桶内排名 #%d / %d 家 | 零权重等权百分位总分: %.1f\n",
			mb.BucketName, mb.Tagline, mb.Position, mb.QualifiedTotal, mb.ZeroWeightScore)
		var fParts []string
		for _, f := range mb.Factors {
			fParts = append(fParts, fmt.Sprintf("%s=%s(桶内#%.0f/%d)", f.Label, fmtMetric(f.Metric, f.RawValue), f.Rank, f.TotalCount))
		}
		fmt.Fprintf(&b, "  因子明细: %s\n", strings.Join(fParts, " | "))
	}

	// 3. Valuation Snapshot & Core Ratios
	m := d.Metrics
	fmt.Fprintf(&b, "\n=== 三、行情估值快照与核心财务比率 ===\n")
	if d.Company.Quote != nil && d.Company.Quote.MarketCap > 0 {
		fmt.Fprintf(&b, "- 最新股价: %.2f %s | 总市值: %.2f %s (数据来源: %s)\n",
			d.Company.Quote.Price, pxCcy, d.Company.Quote.MarketCap/scale, ccyUnit, d.Company.Quote.Source)
		fmt.Fprintf(&b, "- 估值倍数: PE=%.2fx | PB=%.2fx | FCF收益率=%.2f%% | 最新股息率=%.2f%% | 3年均股息率=%.2f%% | 综合股东回报率(股息+净回购)=%.2f%% | PEG=%.2f\n",
			m["pe"], m["pb"], m["fcf_yield"]*100, m["dividend_yield"]*100, m["dividend_yield_3y_avg"]*100, m["total_shareholder_yield"]*100, m["peg"])
	} else {
		fmt.Fprintf(&b, "- 行情估值快照: 当前未加载实时市值报价，请重点依据财务报表并在建仓建议中按合理PE倍数锚定目标市值区间。\n")
	}
	fmt.Fprintf(&b, "- 盈利与护城河: 最新ROE=%.2f%% | 3年均ROE=%.2f%% | 5年均ROE=%.2f%% | 5年最低ROE=%.2f%% | 最新ROIC=%.2f%% | 3年均ROIC=%.2f%%\n",
		m["roe"]*100, m["roe_3y_avg"]*100, m["roe_5y_avg"]*100, m["roe_min"]*100, m["roic"]*100, m["roic_3y_avg"]*100)
	fmt.Fprintf(&b, "- 利润率与轻资产度: 最新毛利率=%.2f%% | 3年均毛利率=%.2f%% | 净利率=%.2f%% | FCF利润率=%.2f%% | 3年资本开支/OCF=%.2f%% | 3年资本开支/营收=%.2f%%\n",
		m["gross_margin"]*100, m["gross_margin_3y_avg"]*100, m["net_margin"]*100, m["fcf_margin"]*100, m["capex_to_ocf"]*100, m["capex_to_revenue"]*100)
	fmt.Fprintf(&b, "- 成长与现金含金量: 3年营收CAGR=%.2f%% | 最新营收同比=%.2f%% | 3年净利CAGR=%.2f%% | 3年OCF复合增速=%.2f%% | 3年累计净现比(OCF/NI)=%.2fx\n",
		m["revenue_cagr_3y"]*100, m["revenue_yoy"]*100, m["net_income_cagr_3y"]*100, m["ocf_cagr_3y"]*100, m["ocf_to_ni_3y"])
	fmt.Fprintf(&b, "- 偿债与排雷指标: 资产负债率=%.2f%% | 有息负债率(D/E)=%.2fx | 净负债/EBITDA=%.2fx | 利息保障倍数=%.1fx | 商誉/净资产=%.2f%% | 3年有机股本年化变动=%.2f%%\n",
		m["debt_to_assets"]*100, m["debt_to_equity"], m["net_debt_to_ebitda"], m["interest_coverage"], m["goodwill_to_equity"]*100, m["annual_dilution_rate"]*100)

	// 4. Price Action & Technical Structure
	if pi := d.Company.PriceInfo; pi != nil && pi.CurrentPrice > 0 {
		fmt.Fprintf(&b, "\n=== 四、股价走势与技术面位置信息（近1年日K线提取） ===\n")
		fmt.Fprintf(&b, "- 现价: %.2f %s | 52周最高: %.2f | 52周最低: %.2f | 所处52周分位: %.1f%% | 距52周高点回撤: %.1f%%\n",
			pi.CurrentPrice, pxCcy, pi.High52W, pi.Low52W, pi.PositionIn52W*100, pi.DrawdownFrom52WHigh*100)
		fmt.Fprintf(&b, "- 均线系统: MA20=%.2f | MA60=%.2f | MA120=%.2f | MA200=%.2f | 趋势状态: %s\n",
			pi.MA20, pi.MA60, pi.MA120, pi.MA200, pi.TrendState)
		fmt.Fprintf(&b, "- 动量与支撑阻力: RSI(14)=%.1f | 近120日支撑位=%.2f | 252日强支撑位=%.2f | 近期阻力位=%.2f\n",
			pi.RSI14, pi.SupportLevel, pi.StrongSupportLevel, pi.ResistanceLevel)
		fmt.Fprintf(&b, "- 阶段涨跌与波动: 近20日=%.1f%% | 近60日=%.1f%% | 近1年=%.1f%% | 年化波动率=%.1f%% | 20日均成交额=%.2f%s\n",
			pi.Return20D*100, pi.Return60D*100, pi.Return1Y*100, pi.VolatilityAnnual*100, pi.AvgDailyTurnover20D/scale, ccyUnit)
	}

	// 5. Multi-Year Three-Statement Trajectory (up to 10 years)
	reports := d.Company.Reports
	if len(reports) > 10 {
		reports = reports[len(reports)-10:]
	}
	fmt.Fprintf(&b, "\n=== 五、历年三表核心财务轨迹（单位：%s） ===\n", ccyUnit)
	fmt.Fprintf(&b, "年份 | 营收 | 毛利率 | 归母净利 | 扣非净利 | 经营现金流OCF | 资本开支CapEx | 自由现金流FCF | 总资产 | 有息负债 | 归母净资产 | ROE\n")
	for _, r := range reports {
		if r.PeriodType == "TTM" {
			continue
		}
		gm := 0.0
		if r.Revenue > 0 && r.GrossProfit > 0 {
			gm = (r.GrossProfit / r.Revenue) * 100
		}
		roe := 0.0
		if r.ShareholdersEquity > 0 {
			roe = (r.NetIncome / r.ShareholdersEquity) * 100
		}
		fmt.Fprintf(&b, "FY%d | %.2f | %.1f%% | %.2f | %.2f | %.2f | %.2f | %.2f | %.2f | %.2f | %.2f | %.1f%%\n",
			r.FiscalYear,
			r.Revenue/scale, gm, r.NetIncome/scale, r.DeductNetIncome/scale,
			r.OperatingCashFlow/scale, math.Abs(r.CapitalExpenditure)/scale, r.FreeCashFlow/scale,
			r.TotalAssets/scale, r.TotalDebt/scale, r.ShareholdersEquity/scale, roe)
	}

	// 6. Multi-Year Dividend & Buyback Records
	fmt.Fprintf(&b, "\n=== 六、历年分红与回购记录（单位：%s） ===\n", ccyUnit)
	fmt.Fprintf(&b, "- 连续分红年数: %.0f年 | 连续分红不降年数: %.0f年 | 近3年平均分红率: %.1f%% | 近3年FCF派息负担率: %.1f%%\n",
		m["dividend_streak_years"], m["dividend_growth_years"], m["payout_ratio_3y_avg"]*100, m["fcf_payout_ratio"]*100)
	divs := d.Company.DividendsHistory
	if len(divs) > 8 {
		divs = divs[len(divs)-8:]
	}
	for _, dv := range divs {
		fmt.Fprintf(&b, "  FY%d: 现金分红=%.2f | 每股股息=%.3f | 分红率=%.1f%% | 回购金额=%.2f | SBC股权激励=%.2f | 总股本=%.2f亿股\n",
			dv.FiscalYear, dv.DividendsPaid/scale, dv.DividendPerShare, dv.PayoutRatio*100,
			dv.ShareRepurchases/scale, dv.StockBasedComp/scale, dv.SharesOutstanding/1e8)
	}

	fmt.Fprintf(&b, "\n请综合以上全部已知信息，严格按要求的 JSON 结构输出深度分析与分批建仓建议。\n")
	return b.String()
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func fmtMetric(metric string, val float64) string {
	switch metric {
	case "dividend_streak_years", "dividend_growth_years", "years_count":
		return fmt.Sprintf("%.0f年", val)
	case "ocf_to_ni", "ocf_to_ni_3y", "fcf_to_ni_3y", "debt_to_equity", "net_debt_to_ebitda", "pe", "pb", "peg":
		return fmt.Sprintf("%.2fx", val)
	default:
		return fmt.Sprintf("%.1f%%", val*100)
	}
}
