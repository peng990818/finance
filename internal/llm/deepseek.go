package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"finance/configs"
	"finance/internal/datasource"
	"finance/internal/domain"
)

// DeepSeekAnalyzer calls DeepSeek (or any OpenAI-compatible Chat Completions endpoint)
// configured via AI_BASE_URL / AI_API_KEY / AI_MODEL / AI_THINKING in .env.
type DeepSeekAnalyzer struct {
	baseURL         string
	apiKey          string
	model           string
	thinking        string
	reasoningEffort string
	httpClient      *http.Client
}

// NewDeepSeekAnalyzer constructs a DeepSeek LLM client from runtime Config.
func NewDeepSeekAnalyzer(cfg configs.Config) *DeepSeekAnalyzer {
	timeout := cfg.AITimeout
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	model := strings.TrimSpace(cfg.AIModel)
	if model == "" {
		model = "deepseek-chat"
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.AIBaseURL), "/")
	if base == "" {
		base = "https://api.deepseek.com"
	}
	return &DeepSeekAnalyzer{
		baseURL:         base,
		apiKey:          strings.TrimSpace(cfg.AIAPIKey),
		model:           model,
		thinking:        strings.ToLower(strings.TrimSpace(cfg.AIThinking)),
		reasoningEffort: strings.ToLower(strings.TrimSpace(cfg.AIReasoningEffort)),
		httpClient:      datasource.NewHTTPClient(timeout),
	}
}

// SetHTTPClient overrides the HTTP client (useful for unit tests).
func (d *DeepSeekAnalyzer) SetHTTPClient(hc *http.Client) {
	if hc != nil {
		d.httpClient = hc
	}
}

func (d *DeepSeekAnalyzer) Name() string     { return "deepseek" }
func (d *DeepSeekAnalyzer) Model() string    { return d.model }
func (d *DeepSeekAnalyzer) IsLiveLLM() bool  { return true }

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatCompletionResp struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error,omitempty"`
}

func (d *DeepSeekAnalyzer) resolveEndpoint() string {
	if strings.HasSuffix(d.baseURL, "/chat/completions") {
		return d.baseURL
	}
	if strings.HasSuffix(d.baseURL, "/v1") || strings.Contains(d.baseURL, "/v1/") {
		return d.baseURL + "/chat/completions"
	}
	// DeepSeek supports both /chat/completions and /v1/chat/completions; /v1/chat/completions is universally supported
	return d.baseURL + "/v1/chat/completions"
}

func (d *DeepSeekAnalyzer) AnalyzeStock(ctx context.Context, dossier StockDossier) (domain.LLMStockAnalysis, error) {
	userPrompt := BuildUserPrompt(dossier)
	messages := []chatMessage{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: userPrompt},
	}

	// Build candidate request bodies:
	// 1. Full configured DeepSeek request (including thinking/reasoning_effort when enabled in .env)
	// 2. Fallback clean standard request (in case an endpoint rejects optional thinking fields or model alias)
	var payloads []map[string]interface{}

	if d.thinking == "enabled" || d.reasoningEffort != "" {
		req1 := map[string]interface{}{
			"model":    d.model,
			"messages": messages,
		}
		if d.thinking == "enabled" {
			req1["thinking"] = map[string]string{"type": "enabled"}
		}
		if d.reasoningEffort != "" {
			req1["reasoning_effort"] = d.reasoningEffort
		}
		payloads = append(payloads, req1)
	}

	// Standard JSON-mode payload
	reqStd := map[string]interface{}{
		"model":           d.model,
		"messages":        messages,
		"temperature":     0.2,
		"response_format": map[string]string{"type": "json_object"},
	}
	payloads = append(payloads, reqStd)

	// Final model fallback to deepseek-chat if custom model name (e.g. deepseek-flash) returns model_not_found
	if d.model != "deepseek-chat" && strings.Contains(d.baseURL, "deepseek.com") {
		reqFallbackModel := map[string]interface{}{
			"model":           "deepseek-chat",
			"messages":        messages,
			"temperature":     0.2,
			"response_format": map[string]string{"type": "json_object"},
		}
		payloads = append(payloads, reqFallbackModel)
	}

	endpoint := d.resolveEndpoint()
	var lastErr error

	for idx, bodyMap := range payloads {
		content, usedModel, statusCode, err := d.doChatCall(ctx, endpoint, bodyMap)
		if err == nil && strings.TrimSpace(content) != "" {
			parsed, pErr := parseLLMJSON(content)
			if pErr == nil {
				parsed.Provider = "deepseek"
				if usedModel != "" {
					parsed.Model = usedModel
				} else {
					parsed.Model = fmt.Sprintf("%v", bodyMap["model"])
				}
				parsed.MatchedBuckets = bucketNames(dossier.MatchedBuckets)
				parsed.GeneratedAt = time.Now().UTC()
				sanitizeLLMAnalysis(&parsed, dossier)
				return parsed, nil
			}
			lastErr = fmt.Errorf("parse DeepSeek JSON: %w", pErr)
			continue
		}
		lastErr = err
		// Only fall through to next payload shape on HTTP 400/404/422 parameter/model errors or empty content
		if statusCode != 0 && statusCode != http.StatusBadRequest && statusCode != http.StatusNotFound && statusCode != http.StatusUnprocessableEntity && idx < len(payloads)-1 {
			if ctx.Err() != nil {
				break
			}
		}
	}

	return domain.LLMStockAnalysis{}, fmt.Errorf("deepseek analyze %s failed: %w", dossier.Company.Stock.Symbol, lastErr)
}

func (d *DeepSeekAnalyzer) doChatCall(ctx context.Context, endpoint string, payload map[string]interface{}) (string, string, int, error) {
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return "", "", 0, err
	}

	var lastErr error
	var lastStatus int
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return "", "", lastStatus, ctx.Err()
			case <-time.After(time.Duration(attempt) * 1500 * time.Millisecond):
			}
		}

		req, rErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawReq))
		if rErr != nil {
			return "", "", 0, rErr
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+d.apiKey)

		resp, hErr := d.httpClient.Do(req)
		if hErr != nil {
			lastErr = hErr
			continue
		}
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		lastStatus = resp.StatusCode

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncateErr(string(bodyBytes)))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return "", "", resp.StatusCode, fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncateErr(string(bodyBytes)))
		}

		var parsed chatCompletionResp
		if uErr := json.Unmarshal(bodyBytes, &parsed); uErr != nil {
			return "", "", resp.StatusCode, fmt.Errorf("decode response: %w", uErr)
		}
		if len(parsed.Choices) == 0 {
			return "", "", resp.StatusCode, fmt.Errorf("empty choices from LLM")
		}
		return parsed.Choices[0].Message.Content, parsed.Model, resp.StatusCode, nil
	}
	return "", "", lastStatus, lastErr
}

func parseLLMJSON(raw string) (domain.LLMStockAnalysis, error) {
	cleaned := strings.TrimSpace(raw)
	// Strip markdown ```json ... ``` fences if present
	if idx := strings.Index(cleaned, "```"); idx >= 0 {
		cleaned = cleaned[idx+3:]
		cleaned = strings.TrimPrefix(strings.TrimSpace(cleaned), "json")
		if endIdx := strings.LastIndex(cleaned, "```"); endIdx >= 0 {
			cleaned = cleaned[:endIdx]
		}
	}
	// Locate outermost { ... } JSON object
	start := strings.IndexByte(cleaned, '{')
	end := strings.LastIndexByte(cleaned, '}')
	if start >= 0 && end > start {
		cleaned = cleaned[start : end+1]
	}

	var out domain.LLMStockAnalysis
	if err := json.Unmarshal([]byte(cleaned), &out); err != nil {
		return domain.LLMStockAnalysis{}, err
	}
	if strings.TrimSpace(out.ExecutiveSummary) == "" && strings.TrimSpace(out.BusinessAndMoat) == "" {
		return domain.LLMStockAnalysis{}, fmt.Errorf("missing required fields in LLM JSON")
	}
	return out, nil
}

func sanitizeLLMAnalysis(a *domain.LLMStockAnalysis, dossier StockDossier) {
	if a.Conviction < 0 {
		a.Conviction = 0
	}
	if a.Conviction > 100 {
		a.Conviction = 100
	}
	if a.SuggestedMaxWeightPct <= 0 {
		a.SuggestedMaxWeightPct = 5.0
	}
	if a.SuggestedMaxWeightPct > 15.0 {
		a.SuggestedMaxWeightPct = 15.0
	}
	if a.IdealBuyLow > a.IdealBuyHigh && a.IdealBuyHigh > 0 {
		a.IdealBuyLow, a.IdealBuyHigh = a.IdealBuyHigh, a.IdealBuyLow
	}
	if strings.TrimSpace(a.Action) == "" {
		a.Action = "分批低吸"
	}
	if len(a.Tranches) == 0 && dossier.Company.Quote != nil && dossier.Company.Quote.Price > 0 {
		px := dossier.Company.Quote.Price
		a.Tranches = []domain.TrancheSuggestion{
			{Batch: 1, TriggerPrice: roundPx(px * 0.98), AllocationPct: 30, Condition: "首仓观察底仓"},
			{Batch: 2, TriggerPrice: roundPx(px * 0.90), AllocationPct: 40, Condition: "回踩中期支撑加仓"},
			{Batch: 3, TriggerPrice: roundPx(px * 0.82), AllocationPct: 30, Condition: "极端错杀安全垫补齐"},
		}
	}
}

func bucketNames(bs []BucketStanding) []string {
	out := make([]string, 0, len(bs))
	for _, b := range bs {
		out = append(out, fmt.Sprintf("%s(#%d)", b.BucketName, b.Position))
	}
	return out
}

func truncateErr(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 240 {
		return s[:240] + "..."
	}
	return s
}

func roundPx(v float64) float64 {
	if v <= 0 {
		return 0
	}
	return float64(int(v*100+0.5)) / 100.0
}
