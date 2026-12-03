package kbscope

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPolicyResolvesOnlyTheBearerGrant(t *testing.T) {
	reader := strings.Repeat("a", 43)
	writer := strings.Repeat("b", 43)
	policy, err := Parse(fmt.Sprintf(`{"%x":{"knowledge_base_id":"finance"},"%x":{"knowledge_base_id":"policy","write":true}}`,
		sha256.Sum256([]byte(reader)), sha256.Sum256([]byte(writer))))
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		policy  Policy
		headers []string
		scope   string
		write   bool
		status  int
	}{
		{"default", Policy{}, nil, "default", true, 204},
		{"missing", policy, nil, "", false, 401},
		{"unknown", policy, []string{"Bearer " + strings.Repeat("z", 43)}, "", false, 401},
		{"duplicate", policy, []string{"Bearer " + reader, "Bearer " + writer}, "", false, 401},
		{"reader", policy, []string{"Bearer " + reader}, "finance", false, 204},
		{"writer", policy, []string{"Bearer " + writer}, "policy", true, 204},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := tc.policy.Protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				access := FromContext(r.Context())
				if access.KnowledgeBaseID != tc.scope || access.Write != tc.write {
					t.Error("unexpected knowledge base grant")
				}
				outbound := httptest.NewRequest(http.MethodPost, "/search", nil)
				ForwardAuthorization(r.Context(), outbound)
				if outbound.Header.Get("Authorization") != r.Header.Get("Authorization") {
					t.Error("authorization was not propagated")
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			request := httptest.NewRequest(http.MethodGet, "/documents", nil)
			request.Header.Set("X-Knowledge-Base-ID", "forged")
			for _, value := range tc.headers {
				request.Header.Add("Authorization", value)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d", response.Code, tc.status)
			}
		})
	}
}

func TestPolicyRejectsInvalidConfiguration(t *testing.T) {
	for _, value := range []string{
		`{}`, `null`, `{"raw-token":{"knowledge_base_id":"finance"}}`,
		fmt.Sprintf(`{"%s":{"knowledge_base_id":"finance","write":null}}`, strings.Repeat("b", 64)),
		fmt.Sprintf(`{"%s":{"knowledge_base_id":"../finance"}}`, strings.Repeat("b", 64)),
	} {
		if _, err := Parse(value); err == nil {
			t.Error("invalid access policy was accepted")
		}
	}
}
