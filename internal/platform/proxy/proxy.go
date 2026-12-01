// Package proxy provides small JSON-friendly reverse proxies.
package proxy

import (
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"
)

// WithRequestID injects a request id if the caller did not provide one.
// The downstream service owns the response header; setting it here as well
// makes ReverseProxy append a duplicate when it copies upstream headers.
func WithRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := r.Header.Get("X-Request-ID")
		if requestID == "" {
			requestID = fmt.Sprintf("req_%d", time.Now().UnixNano())
		}
		r.Header.Set("X-Request-ID", requestID)
		next.ServeHTTP(w, r)
	})
}

// New returns a reverse proxy for target. The target path is preserved from the
// incoming request, so /search -> {target}/search.
func New(target string) (http.Handler, error) {
	parsed, err := url.Parse(target)
	if err != nil {
		return nil, err
	}
	reverse := httputil.NewSingleHostReverseProxy(parsed)
	reverse.ErrorHandler = func(w http.ResponseWriter, r *http.Request, _ error) {
		if requestID := r.Header.Get("X-Request-ID"); requestID != "" {
			w.Header().Set("X-Request-ID", requestID)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":{"code":"upstream_unavailable","message":"upstream service unavailable"}}`))
	}
	return reverse, nil
}
