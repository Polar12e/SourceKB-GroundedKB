package main

import (
	"log/slog"
	"net/http"
	"os"

	"grounded-kb.local/internal/gatewayui"
	"grounded-kb.local/internal/platform/config"
	"grounded-kb.local/internal/platform/kbscope"
	"grounded-kb.local/internal/platform/proxy"
	"grounded-kb.local/internal/platform/service"
)

func main() {
	retrievalURL := config.EnvOr("RETRIEVAL_URL", "http://127.0.0.1:8081")
	ingestURL := config.EnvOr("INGEST_URL", "http://127.0.0.1:8082")
	agentURL := config.EnvOr("AGENT_URL", "http://127.0.0.1:8083")
	policy, err := kbscope.Load()
	if err != nil {
		slog.Error("invalid knowledge base access policy", "error", err)
		os.Exit(1)
	}

	if err := service.RunWithRoutes("gateway", "GATEWAY_PORT", 8080, func(mux *http.ServeMux) error {
		retrievalProxy, err := proxy.New(retrievalURL)
		if err != nil {
			return err
		}
		ingestProxy, err := proxy.New(ingestURL)
		if err != nil {
			return err
		}
		agentProxy, err := proxy.New(agentURL)
		if err != nil {
			return err
		}
		mux.Handle("GET /{$}", gatewayui.Handler())
		mux.Handle("/documents", proxy.WithRequestID(policy.Protect(ingestProxy)))
		mux.Handle("/documents/", proxy.WithRequestID(policy.Protect(ingestProxy)))
		mux.Handle("/search", proxy.WithRequestID(policy.Protect(retrievalProxy)))
		mux.Handle("/ask", proxy.WithRequestID(policy.Protect(agentProxy)))
		return nil
	}); err != nil {
		slog.Error("service failed", "service", "gateway", "error", err)
		os.Exit(1)
	}
}
