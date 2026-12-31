package matrix

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRoomDeletionRecoversLostResponseWithoutStartingAnotherJob(t *testing.T) {
	active, exists, deletes := false, true, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer dummy-admin" {
			t.Error("deletion used wrong credential")
		}
		reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch {
		case r.Method == "DELETE":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body["purge"] != true || body["block"] != true || body["force_purge"] != nil {
				t.Error("unexpected purge policy")
			}
			deletes++
			active = true
			w.WriteHeader(502)
			reply(map[string]any{"errcode": "M_UNKNOWN", "error": "lost response after starting job"})
		case strings.HasSuffix(r.URL.Path, "/delete_status"):
			jobs := []map[string]string{}
			if active {
				jobs = append(jobs, map[string]string{"status": "active"})
			}
			reply(map[string]any{"results": jobs})
		default:
			if !exists {
				w.WriteHeader(404)
				reply(map[string]string{"errcode": "M_NOT_FOUND"})
				return
			}
			reply(map[string]any{"room_id": "!room:test"})
		}
	}))
	defer server.Close()
	m := &Client{URL: server.URL, AdminToken: "dummy-admin"}
	if _, err := m.DeleteRoom(context.Background(), "!room:test"); err == nil {
		t.Fatal("expected lost response")
	}
	done, err := m.DeleteRoom(context.Background(), "!room:test")
	if err != nil || done || deletes != 1 {
		t.Fatal("retry started another deletion")
	}
	exists = false
	done, err = m.DeleteRoom(context.Background(), "!room:test")
	if err != nil || !done || deletes != 1 {
		t.Fatal("completed deletion was not recognized")
	}
}
