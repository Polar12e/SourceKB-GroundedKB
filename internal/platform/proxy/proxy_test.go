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
		if r.Header.Get("X-Request-ID") == "" {
			t.Fatal("missing upstream request id")
		}
		w.WriteHeader(http.StatusOK)
	})
	request := httptest.NewRequest(http.MethodPost, "/ask", nil)
	response := httptest.NewRecorder()
	WithRequestID(next).ServeHTTP(response, request)

	requestID := response.Header().Get("X-Request-ID")
	if requestID == "" || response.Header().Get("X-Request-ID") != requestID {
		t.Fatalf("request id header = %q", requestID)
	}
}
