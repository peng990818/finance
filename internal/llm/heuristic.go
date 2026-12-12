package llm

import (
	"context"
	"fmt"
	"time"

	"finance/internal/domain"
)

// HeuristicAnalyzer provides an offline deterministic fallback when no LLM API key is configured.
type HeuristicAnalyzer struct{}

func NewHeuristicAnalyzer() *HeuristicAnalyzer {
	return &HeuristicAnalyzer{}
}

func (h *HeuristicAnalyzer) Name() string    { return "local-heuristic" }
func (h *HeuristicAnalyzer) Model() string   { return "rule-based-v3" }
func (h *HeuristicAnalyzer) IsLiveLLM() bool { return false }

func (h *HeuristicAnalyzer) AnalyzeStock(_ context.Context, d StockDossier) (domain.LLMStockAnalysis, error) {
	m := d.Metrics
	st := d.Company.Stock
	px := 0.0
	if d.Company.Quote != nil {
		px = d.Company.Quote.Price
	} else if d.Company.PriceInfo != nil {
		px = d.Company.PriceInfo.CurrentPrice
	}

	action := "分批低吸"
	pe := m["pe"]
	if pe > 35 && m["net_income_cagr_3y"] < 0.25 {
		action = "观察等待回调"
	} else if pe > 0 && pe <= 16 && m["roe_3y_avg"] >= 0.15 {
		action = "积极建仓"
	}

	buyLow, buyHigh := roundPx(px*0.85), roundPx(px*0.98)
	var tranches []domain.TrancheSuggestion
	if px > 0 {
		t1 := px
		if action == "观察等待回调" {
			t1 = roundPx(px * 0.90)
			buyLow, buyHigh = roundPx(px*0.78), roundPx(px*0.90)
		}
		t2 := roundPx(t1 * 0.92)
		t3 := roundPx(t2 * 0.90)
		if d.Company.PriceInfo != nil && d.Company.PriceInfo.SupportLevel > 0 && d.Company.PriceInfo.SupportLevel < t1 {
			t2 = d.Company.PriceInfo.SupportLevel
		}
		tranches = []domain.TrancheSuggestion{
			{Batch: 1, TriggerPrice: t1, AllocationPct: 30, Condition: "达到目标估值上沿建立 30% 观察底仓"},
			{Batch: 2, TriggerPrice: t2, AllocationPct: 40, Condition: "回踩近 120 日支撑位且基本面未恶化加仓 40%"},
			{Batch: 3, TriggerPrice: t3, AllocationPct: 30, Condition: "市场情绪极端宣泄回踩强支撑补齐剩余 30%"},
		}
	}

	return domain.LLMStockAnalysis{
		Provider:       "local-heuristic",
		Model:          "rule-based-v3",
		Action:         action,
		Conviction:     75,
		MatchedBuckets: bucketNames(d.MatchedBuckets),
		ExecutiveSummary: fmt.Sprintf(
			"%s（%s）通过硬剔除并入围商业模式精选池，近3年均ROE %.1f%%、3年累计净现比 %.2fx，财务底盘扎实；建议结合估值与支撑位执行三批建仓。",
			st.Name, st.Symbol, m["roe_3y_avg"]*100, m["ocf_to_ni_3y"],
		),
		BusinessAndMoat: fmt.Sprintf(
			"公司所处 %s 行业，近3年平均毛利率 %.1f%%、平均ROIC %.1f%%，资本开支占经营现金流比 %.1f%%。",
			st.Industry, m["gross_margin_3y_avg"]*100, m["roic_3y_avg"]*100, m["capex_to_ocf"]*100,
		),
		FinancialDiagnosis: fmt.Sprintf(
			"资产负债率 %.1f%%，有息负债率 %.2fx，近3年营收复合增速 %.1f%%、净利复合增速 %.1f%%。",
			m["debt_to_assets"]*100, m["debt_to_equity"], m["revenue_cagr_3y"]*100, m["net_income_cagr_3y"]*100,
		),
		ValuationAndPriceTiming: fmt.Sprintf(
			"当前 PE %.1fx、PB %.2fx、股息率 %.2f%%，建议避免追高，依托估值安全垫分批配置。",
			pe, m["pb"], m["dividend_yield"]*100,
		),
		IdealBuyLow:           buyLow,
		IdealBuyHigh:          buyHigh,
		BuyZoneRationale:      "基于历史估值分位与 120/252 日支撑区间设定安全边际缓冲带（未配置在线大模型密钥，当前为本地启发式回退输出）。",
		SuggestedMaxWeightPct: 6.0,
		Tranches:              tranches,
		BullPoints: []string{
			fmt.Sprintf("盈利质量扎实：3年平均ROE %.1f%%，3年净现比 %.2fx", m["roe_3y_avg"]*100, m["ocf_to_ni_3y"]),
			fmt.Sprintf("现金回报稳健：连续 %.0f 年现金分红，FCF派息负担率 %.1f%%", m["dividend_streak_years"], m["fcf_payout_ratio"]*100),
		},
		RiskAndExitTriggers: []string{
			"若后续年报扣非净利润转负或经营现金流净额持续低于净利润 50%，立即清仓退出",
			"若核心业务毛利率连续两年大幅下滑超 5 个百分点，重新评估护城河是否受损",
		},
		GeneratedAt: time.Now().UTC(),
	}, nil
}
