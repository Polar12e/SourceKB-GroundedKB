package main

import (
	"log/slog"
	"net/http"
	"os"

	agentapi "grounded-kb.local/internal/agent"
	"grounded-kb.local/internal/platform/config"
	"grounded-kb.local/internal/platform/service"
)

func main() {
	retrievalURL := config.EnvOr("RETRIEVAL_URL", "http://127.0.0.1:8081")
	modelURL := config.EnvOr("MODEL_GATEWAY_URL", "http://127.0.0.1:8084")
	llmEnabled := config.EnvBool("LLM_ENABLED")
	maxSteps := config.EnvPositiveInt("AGENT_MAX_STEPS", 5)
	handler, err := agentapi.NewHandlerWithOptions(retrievalURL, modelURL, llmEnabled, maxSteps)
	if err != nil {
		slog.Error("invalid agent configuration", "error", err)
		os.Exit(1)
	}

	if err := service.RunWithRoutes("agent", "AGENT_PORT", 8083, func(mux *http.ServeMux) error {
		mux.Handle("POST /ask", handler)
		return nil
	}); err != nil {
		slog.Error("service failed", "service", "agent", "error", err)
		os.Exit(1)
	}
}
