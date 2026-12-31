package matrix

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHumanMembershipUsesManagerWithoutImpersonation(t *testing.T) {
	const sender = "@workload_controller:identity.test"
	const human = "@alice:identity.test"
	membership := "leave"
	users := map[string]any{sender: 100}
	invited, kicked := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("user_id") != sender {
			t.Error("human account impersonated")
		}
		reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch {
		case strings.Contains(r.URL.Path, "/state/coffee.soap.platform.matrix.closed/"):
			w.WriteHeader(404)
			reply(map[string]any{"errcode": "M_NOT_FOUND"})
		case strings.HasSuffix(r.URL.Path, "/join"):
			reply(map[string]any{"room_id": "!room:identity.test"})
		case strings.Contains(r.URL.Path, "/state/m.room.member/"):
			reply(map[string]any{"membership": membership})
		case strings.Contains(r.URL.Path, "/state/m.room.create/"):
			reply(map[string]any{"type": "m.room.create", "sender": sender, "content": map[string]any{"creator": sender}})
		case strings.Contains(r.URL.Path, "/state/m.room.power_levels/"):
			if r.Method == http.MethodGet {
				reply(map[string]any{"users": users})
			} else {
				var body struct {
					Users map[string]any `json:"users"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if _, ok := body.Users[human]; !ok && (membership == "invite" || membership == "join") {
					t.Error("role removed before membership")
				}
				users = body.Users
				reply(map[string]any{"event_id": "$event"})
			}
		case strings.HasSuffix(r.URL.Path, "/invite"):
			if users[human] != float64(50) {
				t.Error("role was not set before inviting")
			}
			invited++
			membership = "invite"
			reply(map[string]any{})
		case strings.HasSuffix(r.URL.Path, "/kick"):
			kicked++
			membership = "leave"
			reply(map[string]any{})
		default:
			t.Errorf("unexpected endpoint: %s", r.URL.Path)
			http.Error(w, "unexpected", 400)
		}
	}))
	defer server.Close()
	m := &Client{URL: server.URL, Sender: sender, ServerName: "identity.test", Token: "dummy"}
	ctx := context.Background()
	for range 2 {
		if err := m.InviteHuman(ctx, human, "!room:identity.test", 50); err != nil {
			t.Fatal(err)
		}
	}
	if invited != 1 || membership != "invite" {
		t.Fatal("invitation was repeated or auto-accepted")
	}
	membership = "join"
	if err := m.InviteHuman(ctx, human, "!room:identity.test", 0); err != nil {
		t.Fatal(err)
	}
	if users[human] != float64(0) || invited != 1 {
		t.Fatal("role update changed membership")
	}
	for range 2 {
		if err := m.RemoveHuman(ctx, human, "!room:identity.test"); err != nil {
			t.Fatal(err)
		}
	}
	if kicked != 1 {
		t.Fatal("removal was not idempotent")
	}
	if _, ok := users[human]; ok {
		t.Fatal("managed role retained after removal")
	}
	membership = "ban"
	if err := m.InviteHuman(ctx, human, "!room:identity.test", 0); err == nil {
		t.Fatal("banned user was invited")
	}
}

func TestHumanMembershipRejectsNonHumanTargets(t *testing.T) {
	m := &Client{ServerName: "identity.test", Sender: "@workload_controller:identity.test"}
	for _, user := range []string{"alice", "@alice:elsewhere.test", "@workload_x:identity.test", m.Sender} {
		if err := m.InviteHuman(context.Background(), user, "!room:identity.test", 0); err == nil {
			t.Fatalf("accepted %s", user)
		}
		if err := m.RemoveHuman(context.Background(), user, "!room:identity.test"); err == nil {
			t.Fatalf("accepted %s", user)
		}
	}
}
