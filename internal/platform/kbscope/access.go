// Package kbscope resolves a request to a single knowledge base.
package kbscope

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
)

const DefaultID = "default"
const Environment = "KB_ACCESS_TOKENS"

var (
	idPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
	tokenPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{43,128}$`)
)

type Access struct {
	KnowledgeBaseID string
	Write           bool
	bearer          string
}

type Policy struct {
	grants map[string]Access
}

func Load() (Policy, error) {
	return Parse(os.Getenv(Environment))
}

func Parse(raw string) (Policy, error) {
	if strings.TrimSpace(raw) == "" {
		return Policy{}, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var entries map[string]struct {
		KnowledgeBaseID string          `json:"knowledge_base_id"`
		Write           json.RawMessage `json:"write"`
	}
	if err := dec.Decode(&entries); err != nil || len(entries) == 0 {
		return Policy{}, errors.New("KB_ACCESS_TOKENS must contain a JSON object of token digests and grants")
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return Policy{}, errors.New("KB_ACCESS_TOKENS must contain a single JSON object")
	}
	grants := make(map[string]Access, len(entries))
	for digest, entry := range entries {
		write := string(entry.Write)
		if !digestPattern.MatchString(digest) || !idPattern.MatchString(entry.KnowledgeBaseID) ||
			(write != "" && write != "false" && write != "true") {
			return Policy{}, errors.New("KB_ACCESS_TOKENS contains an invalid token digest or grant")
		}
		grants[digest] = Access{KnowledgeBaseID: entry.KnowledgeBaseID, Write: write == "true"}
	}
	return Policy{grants: grants}, nil
}

func defaultAccess() Access {
	return Access{KnowledgeBaseID: DefaultID, Write: true}
}

type contextKey struct{}

func FromContext(ctx context.Context) Access {
	if access, ok := ctx.Value(contextKey{}).(Access); ok && access.KnowledgeBaseID != "" {
		return access
	}
	return defaultAccess()
}

func WithAccess(ctx context.Context, access Access) context.Context {
	return context.WithValue(ctx, contextKey{}, access)
}

// ForwardAuthorization is for calls to retrieval within the trusted service network.
func ForwardAuthorization(ctx context.Context, request *http.Request) {
	if token := FromContext(ctx).bearer; token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
}

func (p Policy) Protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		access := defaultAccess()
		if len(p.grants) > 0 {
			access = Access{}
			values := r.Header.Values("Authorization")
			if len(values) == 1 {
				scheme, token, _ := strings.Cut(values[0], " ")
				if strings.EqualFold(scheme, "Bearer") && tokenPattern.MatchString(token) {
					sum := sha256.Sum256([]byte(token))
					access = p.grants[hex.EncodeToString(sum[:])]
					access.bearer = token
				}
			}
			if access.KnowledgeBaseID == "" {
				w.Header().Set("WWW-Authenticate", "Bearer")
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":"a valid knowledge base token is required"}}`))
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(WithAccess(r.Context(), access)))
	})
}
