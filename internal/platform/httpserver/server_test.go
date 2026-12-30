package httpserver

import (
	"net/http"
	"testing"
	"time"
)

func TestNew(t *testing.T) {
	handler := http.NewServeMux()
	srv := New(":8080", handler)

	if srv.Addr != ":8080" {
		t.Fatalf("Addr = %q, want :8080", srv.Addr)
	}
	if srv.Handler == nil {
		t.Fatal("Handler = nil, want non-nil")
	}
	if srv.ReadHeaderTimeout <= 0 || srv.ReadTimeout <= 0 || srv.WriteTimeout <= 0 || srv.IdleTimeout <= 0 {
		t.Fatalf("timeouts must be positive: %+v", srv)
	}
	if srv.WriteTimeout < 90*time.Second {
		t.Fatalf("WriteTimeout must cover LLM calls: %v", srv.WriteTimeout)
	}
}

func TestConfiguredWriteTimeout(t *testing.T) {
	t.Setenv("HTTP_WRITE_TIMEOUT", "270")
	if got := New(":8080", nil).WriteTimeout; got != 270*time.Second {
		t.Fatalf("WriteTimeout = %v, want 270s", got)
	}
}
