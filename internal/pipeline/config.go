package pipeline

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"finance/internal/domain"
)

// Scope controls which sector universe a rule applies to.
const (
	ScopeAll          = "all"
	ScopeNonFinancial = "non_financial"
	ScopeFinancial    = "financial"
)

// HardRejectRule defines a single configurable flaw check in Stage 2 (硬剔除).
type HardRejectRule struct {
	ID       string  `json:"id"`
	Reason   string  `json:"reason"`
	Scope    string  `json:"scope,omitempty"` // "all" (default), "non_financial", "financial"
	Metric   string  `json:"metric"`
	RejectIf string  `json:"reject_if"` // "<", "<=", ">", ">=", "==", "!="
	Value    float64 `json:"value"`
}

// HardRejectConfig configures Stage 2 (硬剔除：只砍真正的毒药和不可比较标的) for a specific market.
type HardRejectConfig struct {
	Market                domain.Market    `json:"market"`
	Description           string           `json:"description,omitempty"`
	MinYearsHistory       int              `json:"min_years_history"`
	RequireBalanceSheet   bool             `json:"require_balance_sheet"`
	ExcludeSTAndDelisting bool             `json:"exclude_st_and_delisting"`
	ExcludeFinancial      bool             `json:"exclude_financial,omitempty"`
	PreferDeductNetIncome bool             `json:"prefer_deduct_net_income"`
	DeductSBCFromFCF      bool             `json:"deduct_sbc_from_fcf"`
	Rules                 []HardRejectRule `json:"rules"`
}

// BucketCondition defines one admission requirement for entering a Business Model Bucket in Stage 3.
type BucketCondition struct {
	ID     string  `json:"id"`
	Reason string  `json:"reason"`
	Scope  string  `json:"scope,omitempty"` // "all" (default), "non_financial", "financial"
	Metric string  `json:"metric"`
	Op     string  `json:"op"` // ">=", ">", "<=", "<", "==", "!="
	Value  float64 `json:"value"`
}

// RankingFactor defines one orthogonal metric and sort direction used in Stage 4 (零权重排序).
type RankingFactor struct {
	Metric string `json:"metric"`
	Label  string `json:"label,omitempty"`
	Order  string `json:"order"` // "desc" (higher is better) or "asc" (lower is better)
}

// BucketConfig configures one market-specific Business Model Bucket (Stage 3 & Stage 4).
type BucketConfig struct {
	ID               string            `json:"id"`
	Order            int               `json:"order,omitempty"`
	Name             string            `json:"name"`
	Tagline          string            `json:"tagline,omitempty"`
	Description      string            `json:"description,omitempty"`
	ExcludeFinancial bool              `json:"exclude_financial,omitempty"`
	ExcludeCyclical  bool              `json:"exclude_cyclical,omitempty"`
	TopN             int               `json:"top_n,omitempty"`
	Conditions       []BucketCondition `json:"conditions"`
	RankingFactors   []RankingFactor   `json:"ranking_factors"`
}

// GlobalRankingConfig configures Stage 4 (零权重排序算法参数) for a market.
type GlobalRankingConfig struct {
	Method      string `json:"method"`       // "equal_percentile" (Borda equal-weight percentile mean)
	DefaultTopN int    `json:"default_top_n"` // Default 5
	TieBreaker  string `json:"tie_breaker"`  // "min_factor_percentile"
}

// MarketPipelineConfig encapsulates the complete standalone configuration suite for one market
// (e.g. configs/cn/ or configs/us/).
type MarketPipelineConfig struct {
	Market     domain.Market       `json:"market"`
	HardReject HardRejectConfig    `json:"hard_reject"`
	Ranking    GlobalRankingConfig `json:"ranking"`
	Buckets    []BucketConfig      `json:"buckets"`
}

// PipelineConfig indexes each market's independent configuration suite.
type PipelineConfig struct {
	Markets map[domain.Market]MarketPipelineConfig `json:"markets"`
}

// ForMarket retrieves the standalone configuration suite for the given market.
func (c *PipelineConfig) ForMarket(market domain.Market) (MarketPipelineConfig, bool) {
	norm := domain.Market(strings.ToUpper(strings.TrimSpace(string(market))))
	mc, ok := c.Markets[norm]
	return mc, ok
}

// EffectiveTopN returns the bucket's Top N limit, falling back to market ranking default.
func (b BucketConfig) EffectiveTopN(globalDefault int) int {
	if b.TopN > 0 {
		return b.TopN
	}
	if globalDefault > 0 {
		return globalDefault
	}
	return 5
}

// LoadPipelineConfig discovers and loads per-market standalone configurations under configDir:
//   - {configDir}/{market}/hard_reject.json
//   - {configDir}/{market}/ranking.json
//   - {configDir}/{market}/buckets/*.json
func LoadPipelineConfig(configDir string) (*PipelineConfig, error) {
	if strings.TrimSpace(configDir) == "" {
		configDir = "./configs"
	}

	entries, err := os.ReadDir(configDir)
	if err != nil {
		return nil, fmt.Errorf("read config dir %s: %w", configDir, err)
	}

	cfg := &PipelineConfig{
		Markets: make(map[domain.Market]MarketPipelineConfig),
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		marketDir := filepath.Join(configDir, entry.Name())
		hrPath := filepath.Join(marketDir, "hard_reject.json")
		if _, statErr := os.Stat(hrPath); statErr != nil {
			continue // skip non-market subdirectories if any
		}

		marketCode := domain.Market(strings.ToUpper(entry.Name()))
		mc, lErr := loadSingleMarketConfig(marketCode, marketDir)
		if lErr != nil {
			return nil, fmt.Errorf("market %s (%s): %w", marketCode, marketDir, lErr)
		}
		cfg.Markets[mc.Market] = mc
	}

	if len(cfg.Markets) == 0 {
		return nil, fmt.Errorf("no per-market configuration directories (e.g. cn/, us/) found under %s", configDir)
	}
	return cfg, nil
}

func loadSingleMarketConfig(defaultMarket domain.Market, marketDir string) (MarketPipelineConfig, error) {
	mc := MarketPipelineConfig{
		Market: defaultMarket,
		Ranking: GlobalRankingConfig{
			Method:      "equal_percentile",
			DefaultTopN: 5,
			TieBreaker:  "min_factor_percentile",
		},
	}

	// 1. Load hard_reject.json
	hrPath := filepath.Join(marketDir, "hard_reject.json")
	hrRaw, err := os.ReadFile(hrPath)
	if err != nil {
		return mc, fmt.Errorf("read %s: %w", hrPath, err)
	}
	if err := json.Unmarshal(hrRaw, &mc.HardReject); err != nil {
		return mc, fmt.Errorf("parse %s: %w", hrPath, err)
	}
	if mc.HardReject.Market == "" {
		mc.HardReject.Market = defaultMarket
	} else {
		mc.Market = mc.HardReject.Market
	}
	if err := validateHardRejectConfig(mc.HardReject); err != nil {
		return mc, fmt.Errorf("invalid %s: %w", hrPath, err)
	}

	// 2. Load ranking.json (optional; defaults to Top 5 equal_percentile)
	rkPath := filepath.Join(marketDir, "ranking.json")
	if rkRaw, rErr := os.ReadFile(rkPath); rErr == nil {
		if uErr := json.Unmarshal(rkRaw, &mc.Ranking); uErr != nil {
			return mc, fmt.Errorf("parse %s: %w", rkPath, uErr)
		}
	}
	if mc.Ranking.DefaultTopN <= 0 {
		mc.Ranking.DefaultTopN = 5
	}
	if mc.Ranking.Method == "" {
		mc.Ranking.Method = "equal_percentile"
	}

	// 3. Load buckets/*.json
	bPattern := filepath.Join(marketDir, "buckets", "*.json")
	bFiles, err := filepath.Glob(bPattern)
	if err != nil {
		return mc, fmt.Errorf("glob %s: %w", bPattern, err)
	}
	if len(bFiles) == 0 {
		return mc, fmt.Errorf("no bucket config files found in %s", filepath.Join(marketDir, "buckets"))
	}
	sort.Strings(bFiles)
	for _, fp := range bFiles {
		raw, rErr := os.ReadFile(fp)
		if rErr != nil {
			return mc, fmt.Errorf("read %s: %w", fp, rErr)
		}
		var bc BucketConfig
		if uErr := json.Unmarshal(raw, &bc); uErr != nil {
			return mc, fmt.Errorf("parse %s: %w", fp, uErr)
		}
		if vErr := validateBucketConfig(bc); vErr != nil {
			return mc, fmt.Errorf("invalid %s: %w", fp, vErr)
		}
		mc.Buckets = append(mc.Buckets, bc)
	}

	sort.SliceStable(mc.Buckets, func(i, j int) bool {
		if mc.Buckets[i].Order != mc.Buckets[j].Order {
			return mc.Buckets[i].Order < mc.Buckets[j].Order
		}
		return mc.Buckets[i].ID < mc.Buckets[j].ID
	})
	return mc, nil
}

func validateHardRejectConfig(hr HardRejectConfig) error {
	for _, r := range hr.Rules {
		if strings.TrimSpace(r.Metric) == "" {
			return fmt.Errorf("rule %q has empty metric", r.ID)
		}
		if !IsSupportedMetric(r.Metric) {
			return fmt.Errorf("rule %q references unknown metric %q", r.ID, r.Metric)
		}
		if !isValidOp(r.RejectIf) {
			return fmt.Errorf("rule %q has invalid reject_if operator %q", r.ID, r.RejectIf)
		}
	}
	return nil
}

func validateBucketConfig(bc BucketConfig) error {
	if strings.TrimSpace(bc.ID) == "" || strings.TrimSpace(bc.Name) == "" {
		return fmt.Errorf("bucket id and name are required")
	}
	for _, c := range bc.Conditions {
		if !IsSupportedMetric(c.Metric) {
			return fmt.Errorf("bucket %q condition %q references unknown metric %q", bc.ID, c.ID, c.Metric)
		}
		if !isValidOp(c.Op) {
			return fmt.Errorf("bucket %q condition %q has invalid op %q", bc.ID, c.ID, c.Op)
		}
	}
	if len(bc.RankingFactors) == 0 {
		return fmt.Errorf("bucket %q must define at least one ranking_factors entry", bc.ID)
	}
	for _, f := range bc.RankingFactors {
		if !IsSupportedMetric(f.Metric) {
			return fmt.Errorf("bucket %q ranking factor references unknown metric %q", bc.ID, f.Metric)
		}
		ord := strings.ToLower(strings.TrimSpace(f.Order))
		if ord != "desc" && ord != "asc" {
			return fmt.Errorf("bucket %q ranking factor %q must specify order 'desc' or 'asc'", bc.ID, f.Metric)
		}
	}
	return nil
}

func isValidOp(op string) bool {
	switch strings.TrimSpace(op) {
	case "<", "<=", ">", ">=", "==", "!=":
		return true
	default:
		return false
	}
}

func compareFloat(actual float64, op string, threshold float64) bool {
	switch strings.TrimSpace(op) {
	case "<":
		return actual < threshold
	case "<=":
		return actual <= threshold
	case ">":
		return actual > threshold
	case ">=":
		return actual >= threshold
	case "==":
		return actual == threshold
	case "!=":
		return actual != threshold
	default:
		return false
	}
}

func scopeApplies(scope string, isFinancial bool) bool {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "", ScopeAll:
		return true
	case ScopeNonFinancial:
		return !isFinancial
	case ScopeFinancial:
		return isFinancial
	default:
		return true
	}
}
