package matrix

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEmailLookupUsesOnlySeparateAdminToken(t *testing.T) {
	for _, scenario := range []string{"valid", "missing", "disabled", "agent", "wrong-provider", "stale-email", "appservice"} {
		t.Run(scenario, func(t *testing.T) {
			user := "@alice:identity.test"
			if scenario == "agent" {
				user = "@agent_alice:identity.test"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer dummy-admin" || r.URL.Query().Get("user_id") != "" {
					t.Error("lookup did not use a read-only request with the separate credential")
				}
				w.Header().Set("Content-Type", "application/json")
				if strings.Contains(r.URL.Path, "/threepid/email/users/") {
					if !strings.HasSuffix(r.URL.Path, "/alice+test@example.test") {
						t.Error("email was not normalized or encoded correctly")
					}
					if scenario == "missing" {
						w.WriteHeader(404)
						_, _ = w.Write([]byte(`{"errcode":"M_NOT_FOUND","error":"private-response"}`))
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"user_id": user})
					return
				}
				if !strings.HasPrefix(r.URL.Path, "/_synapse/admin/v2/users/") {
					t.Error("unexpected admin endpoint")
				}
				provider, email := "oidc-keycloak", "alice+test@example.test"
				if scenario == "wrong-provider" || scenario == "agent" {
					provider = "oidc-keycloak-bot"
				}
				if scenario == "stale-email" {
					email = "another@example.test"
				}
				var appservice any
				if scenario == "appservice" {
					appservice = "other-appservice"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"name": user, "deactivated": scenario == "disabled", "appservice_id": appservice, "threepids": []map[string]string{{"medium": "email", "address": email}}, "external_ids": []map[string]string{{"auth_provider": provider, "external_id": "alice-sub"}}})
			}))
			defer server.Close()
			m := &Client{URL: server.URL, ServerName: "identity.test", Token: "dummy-as", AdminToken: "dummy-admin", HumanAuthProvider: "oidc-keycloak"}
			got, err := m.ResolveEmail(context.Background(), "ALICE+test@EXAMPLE.test")
			if scenario == "valid" {
				if err != nil || got != user {
					t.Fatalf("valid lookup failed: %v", err)
				}
			} else if err == nil || got != "" {
				t.Fatal("invalid account resolved")
			}
			if err != nil && (strings.Contains(err.Error(), "private-response") || strings.Contains(err.Error(), "dummy-admin")) {
				t.Fatal("lookup leaked response or credential")
			}
		})
	}
}
