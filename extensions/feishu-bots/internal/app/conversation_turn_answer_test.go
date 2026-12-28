package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

func TestConversationTurnExistingSessionMatchesNewAnswerWithoutMessageID(t *testing.T) {
	var (
		mu           sync.Mutex
		clientMsgID  string
		sendBodySeen bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sessions/m1/s1/messages":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sendBodySeen = true
			if v, ok := body["client_msg_id"].(string); ok {
				clientMsgID = v
			}
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions/m1/s1/info":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions/m1/s1/items":
			mu.Lock()
			id := clientMsgID
			mu.Unlock()
			items := []map[string]any{
				{"role": "assistant", "kind": "text", "text": "OLD ANSWER"},
			}
			if id != "" {
				items = append(items,
					map[string]any{"role": "user", "kind": "text", "text": "prompt", "client_msg_id": id},
					map[string]any{"role": "assistant", "kind": "text", "text": "NEW ANSWER"},
				)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSession(store.SessionBinding{
		BotID:     "turn-bot",
		RouteKey:  "chat:oc_turn",
		MachineID: "m1",
		SessionID: "s1",
	}); err != nil {
		t.Fatal(err)
	}
	svc := New("0.1.22", nil)
	svc.store = st
	svc.hub = hub.New(srv.URL, "hub-token")
	cfg := store.BotConfig{ID: "turn-bot", Name: "Turn Bot", RouteMode: store.RoutePerThread}

	answer, err := svc.executeConversationTurn(context.Background(), cfg, "chat:oc_turn", "prompt", "", nil)
	if err != nil {
		t.Fatalf("executeConversationTurn failed: %v", err)
	}
	if answer != "NEW ANSWER" {
		t.Fatalf("answer = %q, want NEW ANSWER (stale session answer must not be returned)", answer)
	}
	mu.Lock()
	seen := sendBodySeen && strings.HasPrefix(clientMsgID, "feishubots-turn-bot-")
	mu.Unlock()
	if !seen {
		t.Fatalf("expected generated client_msg_id for existing-session send, got %q", clientMsgID)
	}
}
