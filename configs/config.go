package configs

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds runtime settings for data collection, screening pipeline, DeepSeek LLM, and HTTP API.
type Config struct {
	ServerAddr         string
	DataDir            string
	ConfigDir          string
	SECUserAgent       string
	MaxConcurrency     int
	APIAuthToken       string
	CORSAllowedOrigins string
	APIRateLimitRPM    int
	TrustedProxy       bool

	// LLM / DeepSeek settings (reads existing .env keys seamlessly)
	AIProvider        string // "openai" (DeepSeek/OpenAI-compat) | "heuristic"
	AIBaseURL         string // e.g. "https://api.deepseek.com"
	AIAPIKey          string
	AIModel           string // e.g. "deepseek-flash" or "deepseek-chat"
	AIThinking        string // e.g. "enabled"
	AIReasoningEffort string // e.g. "high"
	AITimeout         time.Duration
}

// Load reads optional .env file and environment variables into Config.
func Load() Config {
	loadDotEnv(".env")

	return Config{
		ServerAddr:         getEnv("SERVER_ADDR", ":8080"),
		DataDir:            getEnv("DATA_DIR", "./data"),
		ConfigDir:          getEnv("CONFIG_DIR", "./configs"),
		SECUserAgent:       getEnv("SEC_USER_AGENT", "FinanceScreener/3.0 (research@example.com)"),
		MaxConcurrency:     getEnvInt("MAX_CONCURRENCY", 6),
		APIAuthToken:       getEnv("API_AUTH_TOKEN", ""),
		CORSAllowedOrigins: getEnv("CORS_ALLOWED_ORIGINS", "*"),
		APIRateLimitRPM:    getEnvInt("API_RATE_LIMIT_RPM", 60),
		TrustedProxy:       strings.EqualFold(getEnv("TRUSTED_PROXY", "false"), "true") || getEnv("TRUSTED_PROXY", "0") == "1",

		AIProvider:        strings.ToLower(getEnv("AI_PROVIDER", "openai")),
		AIBaseURL:         strings.TrimRight(getEnv("AI_BASE_URL", "https://api.deepseek.com"), "/"),
		AIAPIKey:          getEnv("AI_API_KEY", ""),
		AIModel:           getEnv("AI_MODEL", "deepseek-chat"),
		AIThinking:        strings.ToLower(getEnv("AI_THINKING", "")),
		AIReasoningEffort: strings.ToLower(getEnv("AI_REASONING_EFFORT", "")),
		AITimeout:         time.Duration(getEnvInt("AI_TIMEOUT_SECONDS", 120)) * time.Second,
	}
}

func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.Trim(strings.TrimSpace(line[idx+1:]), `"'`)
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, val)
		}
	}
}

func getEnv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}
