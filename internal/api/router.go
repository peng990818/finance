package api

import (
	"crypto/subtle"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"finance/internal/pipeline"
)

const maxRateLimitBuckets = 10000

// ServerOptions configures HTTP security, CORS, rate-limiting, and default runtime paths.
type ServerOptions struct {
	DataDir        string
	MaxConcurrency int
	AuthToken      string
	AllowedOrigins []string
	RateLimitRPM   int
	TrustProxy     bool
}

type ipBucket struct {
	tokens     float64
	lastRefill time.Time
}

type ipRateLimiter struct {
	mu      sync.Mutex
	rpm     float64
	buckets map[string]*ipBucket
}

func newIPRateLimiter(rpm int) *ipRateLimiter {
	if rpm <= 0 {
		return nil
	}
	return &ipRateLimiter{
		rpm:     float64(rpm),
		buckets: make(map[string]*ipBucket),
	}
}

func (l *ipRateLimiter) allow(ip string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.buckets) > 1000 {
		for k, b := range l.buckets {
			if now.Sub(b.lastRefill) > 5*time.Minute {
				delete(l.buckets, k)
			}
		}
		if len(l.buckets) >= maxRateLimitBuckets {
			var oldestKey string
			var oldestTime time.Time
			for k, b := range l.buckets {
				if oldestKey == "" || b.lastRefill.Before(oldestTime) {
					oldestKey = k
					oldestTime = b.lastRefill
				}
			}
			if oldestKey != "" {
				delete(l.buckets, oldestKey)
			}
		}
	}

	b, ok := l.buckets[ip]
	if !ok {
		l.buckets[ip] = &ipBucket{tokens: l.rpm - 1, lastRefill: now}
		return true
	}
	elapsedMin := now.Sub(b.lastRefill).Minutes()
	b.tokens += elapsedMin * l.rpm
	if b.tokens > l.rpm {
		b.tokens = l.rpm
	}
	b.lastRefill = now
	if b.tokens < 1.0 {
		return false
	}
	b.tokens -= 1.0
	return true
}

// Server exposes the 4-stage pipeline over HTTP REST endpoints.
type Server struct {
	engine         *pipeline.Engine
	opts           ServerOptions
	mux            *http.ServeMux
	authToken      string
	allowedOrigins []string
	limiter        *ipRateLimiter
	trustProxy     bool
}

// NewServer constructs an HTTP API server with default options.
func NewServer(engine *pipeline.Engine, dataDir string) *Server {
	return NewServerWithOptions(engine, ServerOptions{
		DataDir:        dataDir,
		MaxConcurrency: 6,
	})
}

// NewServerWithOptions constructs an HTTP API server with explicit security and rate-limiting options.
func NewServerWithOptions(engine *pipeline.Engine, opts ServerOptions) *Server {
	origins := make([]string, 0, len(opts.AllowedOrigins))
	for _, o := range opts.AllowedOrigins {
		if trimmed := strings.TrimSpace(o); trimmed != "" {
			origins = append(origins, trimmed)
		}
	}
	if len(origins) == 0 {
		origins = []string{"*"}
	}
	if opts.MaxConcurrency <= 0 {
		opts.MaxConcurrency = 6
	}

	s := &Server{
		engine:         engine,
		opts:           opts,
		mux:            http.NewServeMux(),
		authToken:      strings.TrimSpace(opts.AuthToken),
		allowedOrigins: origins,
		limiter:        newIPRateLimiter(opts.RateLimitRPM),
		trustProxy:     opts.TrustProxy,
	}
	s.registerRoutes()
	return s
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("/health", s.handleHealth)
	s.mux.HandleFunc("/api/v1/markets", s.handleMarkets)
	s.mux.HandleFunc("/api/v1/configs", s.handleConfigs)
	s.mux.HandleFunc("/api/v1/screen", s.handleScreen)
	s.mux.HandleFunc("/api/v1/screen/doc", s.handleScreenDoc)
	s.mux.HandleFunc("/api/v1/stocks/", s.handleInspectStock)
}

// Handler returns the middleware-wrapped http.Handler.
func (s *Server) Handler() http.Handler {
	h := http.Handler(s.mux)
	h = s.withAuth(h)
	h = s.withRateLimit(h)
	h = s.withLogging(h)
	h = s.withCORS(h)
	h = s.withRecovery(h)
	return h
}

func (s *Server) withRecovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("[ERROR] panic recovered on %s %s: %v", r.Method, r.URL.Path, rec)
				writeError(w, http.StatusInternalServerError, "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		allowOrigin := ""
		for _, allowed := range s.allowedOrigins {
			if allowed == "*" {
				allowOrigin = "*"
				break
			}
			if origin != "" && strings.EqualFold(allowed, origin) {
				allowOrigin = origin
				w.Header().Add("Vary", "Origin")
				break
			}
		}
		if allowOrigin != "" {
			w.Header().Set("Access-Control-Allow-Origin", allowOrigin)
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-API-Key")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withRateLimit(next http.Handler) http.Handler {
	if s.limiter == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		ip := clientIP(r, s.trustProxy)
		if !s.limiter.allow(ip) {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusTooManyRequests, "rate limit exceeded; please retry later")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withAuth(next http.Handler) http.Handler {
	if s.authToken == "" {
		return next
	}
	expected := []byte(s.authToken)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		token := extractAuthToken(r)
		if len(token) == 0 || subtle.ConstantTimeCompare([]byte(token), expected) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized: valid Bearer token or X-API-Key required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func extractAuthToken(r *http.Request) string {
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
		if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
			return strings.TrimSpace(auth[7:])
		}
	}
	return strings.TrimSpace(r.Header.Get("X-API-Key"))
}

func clientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if first := strings.TrimSpace(strings.Split(xff, ",")[0]); first != "" {
				return first
			}
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func (s *Server) withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		log.Printf("[HTTP] %s %s -> %d (%s)", r.Method, r.URL.RequestURI(), rec.status, time.Since(start).Round(time.Millisecond))
	})
}

func writeJSON(w http.ResponseWriter, status int, payload interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]interface{}{
		"error":     msg,
		"timestamp": time.Now().UTC(),
	})
}
