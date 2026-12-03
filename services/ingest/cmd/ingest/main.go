package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"grounded-kb.local/internal/ingest"
	"grounded-kb.local/internal/platform/config"
	"grounded-kb.local/internal/platform/kbscope"
	"grounded-kb.local/internal/platform/service"
	"grounded-kb.local/internal/store"
)

func main() {
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	parserURL := config.EnvOr("PARSER_URL", "http://127.0.0.1:8085")
	retrievalURL := config.EnvOr("RETRIEVAL_URL", "http://127.0.0.1:8081")
	uploadDir := config.EnvOr("INGEST_UPLOAD_DIR", filepath.Join(os.TempDir(), "grounded-kb-uploads"))
	dataDir := config.EnvOr("INGEST_READONLY_DATA_DIR", "/data/private/pdfs")
	policy, err := kbscope.Load()
	if err != nil {
		slog.Error("invalid knowledge base access policy", "error", err)
		os.Exit(1)
	}

	var pgStore *store.Store
	var handler *ingest.Handler
	if dsn != "" {
		openCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		opened, err := store.Open(openCtx, dsn)
		cancel()
		if err != nil {
			slog.Error("failed to initialize ingest postgres store", "error", err)
			os.Exit(1)
		}
		pgStore = opened
		defer func() { _ = pgStore.Close() }()

		h, err := ingest.NewHandler(pgStore, parserURL, retrievalURL, uploadDir)
		if err != nil {
			slog.Error("invalid ingest handler configuration", "error", err)
			os.Exit(1)
		}
		h.WithAllowedFileRoots(dataDir)
		handler = h
	}

	workerCtx, workerCancel := context.WithCancel(context.Background())
	defer workerCancel()

	if err := service.RunWithRoutes("ingest", "INGEST_PORT", 8082, func(mux *http.ServeMux) error {
		if handler == nil {
			ingest.UnconfiguredHandler(mux)
			return nil
		}
		documents := http.NewServeMux()
		handler.RegisterRoutes(documents)
		mux.Handle("GET /readyz", documents)
		mux.Handle("/documents", policy.Protect(documents))
		mux.Handle("/documents/", policy.Protect(documents))
		go handler.StartWorker(workerCtx)
		return nil
	}); err != nil {
		slog.Error("service failed", "service", "ingest", "error", err)
		os.Exit(1)
	}
}
