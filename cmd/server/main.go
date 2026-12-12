package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"finance/configs"
	"finance/internal/api"
	"finance/internal/collector"
	"finance/internal/llm"
	"finance/internal/pipeline"
)

func main() {
	cfg := configs.Load()

	pipeCfg, err := pipeline.LoadPipelineConfig(cfg.ConfigDir)
	if err != nil {
		log.Fatalf("failed to load pipeline configurations from %s: %v", cfg.ConfigDir, err)
	}

	reg := collector.NewDefaultRegistry(cfg.SECUserAgent)
	engine := pipeline.NewEngine(reg, pipeCfg)
	llmAnalyzer := llm.NewAnalyzer(cfg)
	engine.SetLLMAnalyzer(llmAnalyzer)

	apiServer := api.NewServerWithOptions(engine, api.ServerOptions{
		DataDir:        cfg.DataDir,
		MaxConcurrency: cfg.MaxConcurrency,
		AuthToken:      cfg.APIAuthToken,
		AllowedOrigins: strings.Split(cfg.CORSAllowedOrigins, ","),
		RateLimitRPM:   cfg.APIRateLimitRPM,
		TrustProxy:     cfg.TrustedProxy,
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	httpServer := &http.Server{
		Addr:              cfg.ServerAddr,
		Handler:           apiServer.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      300 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		log.Printf("============================================================")
		log.Printf(" Finance Six-Stage Screener & DeepSeek Investment API")
		log.Printf(" Listen:      %s", cfg.ServerAddr)
		log.Printf(" Markets:     %v", reg.Markets())
		log.Printf(" Configs:     %d market suites loaded from %s", len(pipeCfg.Markets), cfg.ConfigDir)
		log.Printf(" LLM Engine:  %s (%s)", llmAnalyzer.Name(), llmAnalyzer.Model())
		log.Printf(" Data Dir:    %s", cfg.DataDir)
		log.Printf("============================================================")
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP server error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("[INFO] shutting down HTTP server gracefully...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("[WARN] server shutdown error: %v", err)
	}
	log.Printf("[INFO] server stopped cleanly")
}
