package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	agentapi "grounded-kb.local/internal/agent"
	"grounded-kb.local/internal/platform/config"
	"grounded-kb.local/internal/platform/kbscope"
	"grounded-kb.local/internal/platform/proxy"
	"grounded-kb.local/internal/platform/service"
	"grounded-kb.local/internal/store"
)

func main() {
	retrievalURL := config.EnvOr("RETRIEVAL_URL", "http://127.0.0.1:8081")
	modelURL := config.EnvOr("MODEL_GATEWAY_URL", "http://127.0.0.1:8084")
	llmEnabled := config.EnvBool("LLM_ENABLED")
	maxSteps := config.EnvPositiveInt("AGENT_MAX_STEPS", 8)
	maxTokens := config.EnvPositiveInt("LLM_MAX_TOKENS", 2048)
	policy, err := kbscope.Load()
	if err != nil {
		slog.Error("invalid knowledge base access policy", "error", err)
		os.Exit(1)
	}

	handler, err := agentapi.NewHandlerWithOptions(retrievalURL, modelURL, llmEnabled, maxSteps)
	if err != nil {
		slog.Error("invalid agent configuration", "error", err)
		os.Exit(1)
	}
	handler.WithMaxTokens(maxTokens)
	if err := handler.SetFactMode(config.EnvOr("FACT_ENGINE_MODE", "enforce")); err != nil {
		slog.Error("invalid agent configuration", "error", err)
		os.Exit(1)
	}
	if path := os.Getenv("FACT_INDEX_FILE"); path != "" {
		if err := handler.LoadFactIndex(path); err != nil {
			slog.Error("cannot load fact index", "error", err)
			os.Exit(1)
		}
		slog.Info("financial fact index loaded")
	}
	if publicBase := strings.TrimSpace(os.Getenv("PUBLIC_BASE_URL")); publicBase != "" {
		handler.WithPublicBaseURL(publicBase)
	}

	var pgStore *store.Store
	if dsn := strings.TrimSpace(os.Getenv("DATABASE_URL")); dsn != "" {
		openCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		opened, err := store.Open(openCtx, dsn)
		cancel()
		if err != nil {
			slog.Warn("agent postgres trace store unavailable", "error", err)
		} else {
			pgStore = opened
			handler.WithTraceRecorder(pgStore)
			defer func() { _ = pgStore.Close() }()
		}
	}

	if err := service.RunWithRoutes("agent", "AGENT_PORT", 8083, func(mux *http.ServeMux) error {
		mux.Handle("POST /ask", proxy.WithRequestID(policy.Protect(handler)))
		return nil
	}); err != nil {
		slog.Error("service failed", "service", "agent", "error", err)
		os.Exit(1)
	}
}
