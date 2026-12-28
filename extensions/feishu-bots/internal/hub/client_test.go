package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestStartConversationForwardsHubFieldsAndSendMessage(t *testing.T) {
	var startBodies []map[string]any
	var sendBody map[string]any
	var sendPath string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			startBodies = append(startBodies, body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"machine_id": "hub-node",
				"session_id": "sess-1",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sessions/hub-node/sess-1/messages":
			sendPath = r.URL.Path
			_ = json.NewDecoder(r.Body).Decode(&sendBody)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := New(srv.URL, "tok-test")
	ref, err := c.StartConversation(context.Background(), StartRequest{
		Prompt:         "Answer concisely",
		Space:          "meetings",
		Launcher:       "fast-launcher",
		MachineID:      "hub-node",
		Model:          "fast-model",
		Effort:         "low",
		PermissionMode: PermissionModeReadOnly,
	})
	if err != nil {
		t.Fatalf("StartConversation failed: %v", err)
	}
	if ref.MachineID != "hub-node" || ref.SessionID != "sess-1" {
		t.Fatalf("unexpected ref: %+v", ref)
	}
	if len(startBodies) != 1 {
		t.Fatalf("expected 1 start body, got %d", len(startBodies))
	}
	b := startBodies[0]
	if b["main"] != false || b["space"] != "meetings" || b["launcher"] != "fast-launcher" ||
		b["machine_id"] != "hub-node" || b["model"] != "fast-model" || b["effort"] != "low" ||
		b["permission_mode"] != "plan" {
		t.Fatalf("unexpected start payload: %+v", b)
	}

	// Optional empty fields must be omitted.
	if _, err := c.StartConversation(context.Background(), StartRequest{Prompt: "Minimal"}); err != nil {
		t.Fatalf("minimal StartConversation failed: %v", err)
	}
	b2 := startBodies[1]
	for _, k := range []string{"space", "launcher", "machine_id", "model", "effort", "permission_mode"} {
		if _, present := b2[k]; present {
			t.Fatalf("expected empty field %q to be omitted, got %+v", k, b2)
		}
	}

	// Follow-up SendMessage must only send text and client_msg_id (never permission_mode).
	if err := c.SendMessage(context.Background(), ref, "Follow up", "cmsg-1"); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}
	if sendPath != "/api/v1/sessions/hub-node/sess-1/messages" {
		t.Fatalf("unexpected send path: %s", sendPath)
	}
	if sendBody["text"] != "Follow up" || sendBody["client_msg_id"] != "cmsg-1" {
		t.Fatalf("unexpected send body: %+v", sendBody)
	}
	if _, hasMode := sendBody["permission_mode"]; hasMode {
		t.Fatalf("extension SendMessage must not include permission_mode: %+v", sendBody)
	}
}

func TestWaitForAnswerFallsBackToSessionListWhenInfoOmitsStatus(t *testing.T) {
	listCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions/node-1/sess-9/info":
			// Real Persona node /info omits status/state and returns only metadata.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model": "fast-model",
				"turns": 1,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions":
			listCalls++
			if r.URL.Query().Get("machine_id") != "node-1" || r.URL.Query().Get("session_id") != "sess-9" {
				t.Errorf("unexpected lookup query: %s", r.URL.RawQuery)
			}
			state := "working"
			starting := true
			if listCalls >= 2 {
				state = "unread"
				starting = false
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sessions": []map[string]any{
					{
						"session_id": "sess-9",
						"state":      state,
						"starting":   starting,
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions/node-1/sess-9/items":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "1", "seq": 1, "role": "user", "kind": "text", "text": "hello"},
					{"id": "2", "seq": 2, "role": "assistant", "kind": "text", "text": "Hi from meeting bot"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := New(srv.URL, "tok-test")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	got, err := c.WaitForAnswer(ctx, SessionRef{MachineID: "node-1", SessionID: "sess-9"}, "", 10*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("WaitForAnswer failed: %v", err)
	}
	if got != "Hi from meeting bot" {
		t.Fatalf("WaitForAnswer = %q, want %q", got, "Hi from meeting bot")
	}
	if listCalls < 2 {
		t.Fatalf("expected fallback to /api/v1/sessions list, got %d calls", listCalls)
	}
}

func TestGetSessionInfoDoesNotLeakUnrelatedSessionFromList(t *testing.T) {
	t.Run("does not fall back to unrelated first session when target is absent", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions/node-1/sess-target/info":
				_ = json.NewEncoder(w).Encode(map[string]any{"model": "fast-model"})
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"sessions": []map[string]any{
						{
							"session_id": "sess-other-private",
							"machine_id": "node-1",
							"state":      "idle",
							"last_text":  "SECRET_FROM_OTHER_CHAT",
						},
					},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		c := New(srv.URL, "tok-test")
		info, err := c.GetSessionInfo(t.Context(), SessionRef{MachineID: "node-1", SessionID: "sess-target"})
		if err != nil {
			t.Fatalf("GetSessionInfo failed: %v", err)
		}
		if info.SessionID != "" || info.LastText != "" || info.State != "" {
			t.Fatalf("GetSessionInfo leaked unrelated session[0]: %+v", info)
		}
	})

	t.Run("ignores matching session ID on a different machine", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions/node-1/sess-target/info":
				_ = json.NewEncoder(w).Encode(map[string]any{"model": "fast-model"})
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"sessions": []map[string]any{
						{
							"session_id": "sess-target",
							"machine_id": "node-2",
							"state":      "idle",
							"last_text":  "WRONG_MACHINE_REPLY",
						},
					},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		c := New(srv.URL, "tok-test")
		info, err := c.GetSessionInfo(t.Context(), SessionRef{MachineID: "node-1", SessionID: "sess-target"})
		if err != nil {
			t.Fatalf("GetSessionInfo failed: %v", err)
		}
		if info.SessionID != "" || info.LastText != "" || info.State != "" {
			t.Fatalf("GetSessionInfo matched session on wrong machine: %+v", info)
		}
	})
}
