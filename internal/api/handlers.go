package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"finance/internal/docgen"
	"finance/internal/domain"
	"finance/internal/pipeline"
)

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	llmName, llmModel := "none", "none"
	if a := s.engine.LLMAnalyzer(); a != nil {
		llmName = a.Name()
		llmModel = a.Model()
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":       "ok",
		"service":      "finance-bucket-screener",
		"markets":      s.engine.Registry().Markets(),
		"configured_markets": len(s.engine.Config().Markets),
		"llm_provider": llmName,
		"llm_model":    llmModel,
		"timestamp":    time.Now().UTC(),
	})
}

func (s *Server) handleMarkets(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	type marketInfo struct {
		Market domain.Market `json:"market"`
		Name   string        `json:"name"`
	}
	var list []marketInfo
	for _, m := range s.engine.Registry().Markets() {
		if mc, err := s.engine.Registry().Get(m); err == nil {
			list = append(list, marketInfo{Market: m, Name: mc.Name()})
		}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"count":   len(list),
		"markets": list,
	})
}

func (s *Server) handleConfigs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, s.engine.Config())
}

func (s *Server) parseRunOptions(r *http.Request) (domain.Market, pipeline.RunOptions) {
	q := r.URL.Query()
	marketStr := strings.ToUpper(strings.TrimSpace(q.Get("market")))
	if marketStr == "" {
		marketStr = "CN"
	}
	opts := pipeline.RunOptions{
		DataDir:       s.opts.DataDir,
		EnableQuotes:  parseBool(q.Get("quotes"), true),
		OfflineQuotes: parseBool(q.Get("offline"), false),
		EnableLLM:     parseBool(q.Get("llm"), true),
		RefreshLLM:    parseBool(q.Get("refresh_llm"), false),
		TopNOverride:  parseInt(q.Get("top_n"), 0),
		BucketFilter:  strings.TrimSpace(q.Get("bucket")),
		Concurrency:   s.opts.MaxConcurrency,
	}
	return domain.Market(marketStr), opts
}

func (s *Server) handleScreen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	market, opts := s.parseRunOptions(r)
	rep, err := s.engine.RunMarket(r.Context(), market, opts)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleScreenDoc(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	market, opts := s.parseRunOptions(r)
	rep, err := s.engine.RunMarket(r.Context(), market, opts)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	md := docgen.GenerateInvestmentDocument(rep)
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(md))
}

func (s *Server) handleInspectStock(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	symbol := strings.TrimPrefix(r.URL.Path, "/api/v1/stocks/")
	symbol = strings.TrimSuffix(symbol, "/inspect")
	symbol = strings.Trim(symbol, "/")
	if symbol == "" {
		writeError(w, http.StatusBadRequest, "missing stock symbol")
		return
	}

	q := r.URL.Query()
	opts := pipeline.RunOptions{
		DataDir:       s.opts.DataDir,
		EnableQuotes:  parseBool(q.Get("quotes"), true),
		OfflineQuotes: parseBool(q.Get("offline"), false),
		EnableLLM:     parseBool(q.Get("llm"), true),
		Concurrency:   1,
	}

	insp, err := s.engine.InspectStock(r.Context(), symbol, opts)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, insp)
}

func parseInt(raw string, fallback int) int {
	if strings.TrimSpace(raw) == "" {
		return fallback
	}
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return fallback
	}
	return v
}

func parseBool(raw string, fallback bool) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "1", "true", "yes":
		return true
	case "0", "false", "no":
		return false
	default:
		return fallback
	}
}
