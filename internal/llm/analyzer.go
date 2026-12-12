package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"finance/configs"
	"finance/internal/domain"
)

// StockDossier aggregates all known financial, valuation, dividend/buyback, price-action,
// and bucket-ranking information for one stock to feed into the LLM (Stage 5).
type StockDossier struct {
	Company        domain.CompanyRecord
	Metrics        map[string]float64
	MatchedBuckets []BucketStanding
}

// BucketStanding summarizes how a stock performed inside a specific Business Model Bucket.
type BucketStanding struct {
	BucketID        string
	BucketName      string
	Tagline         string
	Position        int
	QualifiedTotal  int
	ZeroWeightScore float64
	Factors         []domain.FactorRank
}

// Analyzer defines the Stage 5 LLM investment analysis interface.
type Analyzer interface {
	Name() string
	Model() string
	IsLiveLLM() bool
	AnalyzeStock(ctx context.Context, dossier StockDossier) (domain.LLMStockAnalysis, error)
}

// NewAnalyzer constructs a DeepSeek / OpenAI-compatible LLM analyzer when AI_API_KEY is configured,
// falling back gracefully to the deterministic local HeuristicAnalyzer otherwise.
func NewAnalyzer(cfg configs.Config) Analyzer {
	if cfg.AIProvider != "heuristic" && strings.TrimSpace(cfg.AIAPIKey) != "" {
		return NewDeepSeekAnalyzer(cfg)
	}
	return NewHeuristicAnalyzer()
}

// AnalysisCache persists LLM analyses on disk so repeated runs can reuse fresh evaluations when desired.
type AnalysisCache struct {
	path    string
	mu      sync.Mutex
	entries map[string]domain.LLMStockAnalysis
}

func LoadAnalysisCache(dataDir string, market domain.Market) *AnalysisCache {
	c := &AnalysisCache{
		entries: make(map[string]domain.LLMStockAnalysis),
	}
	if strings.TrimSpace(dataDir) == "" {
		return c
	}
	c.path = filepath.Join(dataDir, fmt.Sprintf("llm_cache_%s.json", strings.ToLower(string(market))))
	if raw, err := os.ReadFile(c.path); err == nil {
		_ = json.Unmarshal(raw, &c.entries)
	}
	return c
}

func (c *AnalysisCache) cacheKey(symbol string, latestFY int, model string) string {
	return fmt.Sprintf("%s|%d|%s", strings.ToUpper(symbol), latestFY, model)
}

func (c *AnalysisCache) Get(symbol string, latestFY int, model string) (domain.LLMStockAnalysis, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.entries[c.cacheKey(symbol, latestFY, model)]
	if !ok || v.ExecutiveSummary == "" {
		return domain.LLMStockAnalysis{}, false
	}
	return v, true
}

func (c *AnalysisCache) Put(symbol string, latestFY int, model string, a domain.LLMStockAnalysis) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[c.cacheKey(symbol, latestFY, model)] = a
}

func (c *AnalysisCache) Save() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.path == "" || len(c.entries) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(c.entries, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, c.path)
}
