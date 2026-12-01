package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProxyForwardsPath(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, r.URL.Path)
	}))
	defer target.Close()

	handler, err := New(target.URL)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/search", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusCreated || response.Body.String() != "/search" {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
}

func TestWithRequestIDInjectsAndMirrorsHeader(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := r.Header.Get("X-Request-ID")
		if requestID == "" {
			t.Fatal("missing upstream request id")
		}
		w.Header().Set("X-Request-ID", requestID)
		w.WriteHeader(http.StatusOK)
	})
	request := httptest.NewRequest(http.MethodPost, "/ask", nil)
	response := httptest.NewRecorder()
	WithRequestID(next).ServeHTTP(response, request)

	values := response.Header().Values("X-Request-ID")
	if len(values) != 1 || values[0] == "" {
		t.Fatalf("request id headers = %v", values)
	}
}

func TestProxyErrorHandlerPreservesRequestID(t *testing.T) {
	handler, err := New("http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/search", nil)
	response := httptest.NewRecorder()
	WithRequestID(handler).ServeHTTP(response, request)

	if response.Code != http.StatusBadGateway {
		t.Fatalf("status = %d", response.Code)
	}
	if response.Header().Get("X-Request-ID") == "" {
		t.Fatal("expected X-Request-ID on 502 error response")
	}
}
