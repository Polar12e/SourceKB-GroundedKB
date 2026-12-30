package agent

import (
	"testing"
	"time"
)

func TestModelTimeoutFromEnv(t *testing.T) {
	t.Setenv("LLM_TIMEOUT", "180")
	h, err := NewHandlerWithOptions("http://retrieval", "http://model-gateway", true, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.modelClient.Timeout; got != 180*time.Second {
		t.Fatalf("model timeout = %v, want 180s", got)
	}
}
