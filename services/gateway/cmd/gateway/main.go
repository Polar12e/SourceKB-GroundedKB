package main

import (
	"log/slog"
	"net/http"
	"os"

	"grounded-kb.local/internal/platform/config"
	"grounded-kb.local/internal/platform/proxy"
	"grounded-kb.local/internal/platform/service"
)

func main() {
	retrievalURL := config.EnvOr("RETRIEVAL_URL", "http://127.0.0.1:8081")
	ingestURL := config.EnvOr("INGEST_URL", "http://127.0.0.1:8082")
	agentURL := config.EnvOr("AGENT_URL", "http://127.0.0.1:8083")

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
		mux.Handle("/documents", proxy.WithRequestID(ingestProxy))
		mux.Handle("/documents/", proxy.WithRequestID(ingestProxy))
		mux.Handle("/search", proxy.WithRequestID(retrievalProxy))
		mux.Handle("/ask", proxy.WithRequestID(agentProxy))
		return nil
	}); err != nil {
		slog.Error("service failed", "service", "gateway", "error", err)
		os.Exit(1)
	}
}
