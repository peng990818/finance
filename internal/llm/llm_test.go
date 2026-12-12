package llm_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"finance/configs"
	"finance/internal/domain"
	"finance/internal/llm"
)

func TestDeepSeekAnalyzerThinkingAndMarkdownFenceParsing(t *testing.T) {
	var receivedThinking bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			t.Errorf("unexpected endpoint path: %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-ds-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["thinking"] != nil {
			receivedThinking = true
		}

		reply := "```json\n" + `{
			"action": "分批低吸",
			"conviction": 86,
			"executive_summary": "商业壁垒深厚，自由现金流强劲，建议回调分批建仓。",
			"business_and_moat": "高端白酒绝对品牌定价权。",
			"financial_diagnosis": "净现比大于1，零有息负债。",
			"valuation_and_price_timing": "估值处于近5年低分位，接近252日强支撑。",
			"ideal_buy_low": 1350,
			"ideal_buy_high": 1460,
			"buy_zone_rationale": "对应约18~20倍PE及3.5%+股息率安全垫。",
			"suggested_max_weight_pct": 8.5,
			"tranches": [
				{"batch": 1, "trigger_price": 1450, "allocation_pct": 30, "condition": "现价附近建立底仓"},
				{"batch": 2, "trigger_price": 1380, "allocation_pct": 40, "condition": "回踩120日支撑加仓"},
				{"batch": 3, "trigger_price": 1300, "allocation_pct": 30, "condition": "极端恐慌补满仓位"}
			],
			"bull_points": ["毛利率超91%", "零有息负债"],
			"risk_and_exit_triggers": ["批价持续崩塌或合同负债连续3季萎缩"]
		}` + "\n```"

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"model": "deepseek-flash",
			"choices": []map[string]interface{}{
				{
					"message": map[string]interface{}{
						"reasoning_content": "先检查三表与估值安全边际...",
						"content":           reply,
					},
				},
			},
		})
	}))
	defer srv.Close()

	ds := llm.NewDeepSeekAnalyzer(configs.Config{
		AIProvider: "openai",
		AIBaseURL:  srv.URL,
		AIAPIKey:   "test-ds-key",
		AIModel:    "deepseek-flash",
		AIThinking: "enabled",
		AITimeout:  10 * time.Second,
	})
	ds.SetHTTPClient(srv.Client())

	dossier := llm.StockDossier{
		Company: domain.CompanyRecord{
			Stock: domain.Stock{Symbol: "600519.SH", Name: "贵州茅台", Market: domain.MarketCN, Industry: "白酒Ⅱ"},
			Quote: &domain.QuoteSnapshot{Symbol: "600519.SH", Price: 1450, MarketCap: 18200e8},
		},
		Metrics: map[string]float64{"pe": 20.5, "roe": 0.32, "dividend_yield": 0.036},
		MatchedBuckets: []llm.BucketStanding{
			{BucketID: "high_moat", BucketName: "高护城河/生意模式好", Position: 1, QualifiedTotal: 20, ZeroWeightScore: 90.0},
		},
	}

	res, err := ds.AnalyzeStock(context.Background(), dossier)
	if err != nil {
		t.Fatalf("AnalyzeStock failed: %v", err)
	}
	if !receivedThinking {
		t.Errorf("expected thinking parameter in DeepSeek request")
	}
	if res.Action != "分批低吸" || res.Conviction != 86 || len(res.Tranches) != 3 {
		t.Fatalf("unexpected parsed LLM result: %+v", res)
	}
}
