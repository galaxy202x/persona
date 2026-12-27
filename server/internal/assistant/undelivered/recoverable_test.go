package undelivered

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A kept message goes to the node later. The node recovers it from a lost queue only as a person's own message, and
// that is what was recorded when it was kept, not what its params claim.
func TestKeptMessageIsRecoverableOnlyAsThePersonsOwn(t *testing.T) {
	for id, human := range map[string]bool{"own": true, "other": false} {
		c, h := newBook(t)
		if _, err := c.KeepUndelivered(t.Context(), assistantwire.KeepUndeliveredParams{MachineID: "server", SessionID: "conv1",
			Params: map[string]any{"text": "hello", "client_msg_id": id, "recover_owner_input": true}, Human: human}); err != nil {
			t.Fatal(err)
		}
		var sent map[string]any
		h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
			if method == assistantwire.DeviceSessionSend {
				sent = params.(map[string]any)
			}
			return nil, nil
		})
		c.undeliveredPass(t.Context(), time.Now().Add(time.Hour))
		if sent["client_msg_id"] != id || (sent["recover_owner_input"] == true) != human {
			t.Errorf("kept with human %v, sent %v", human, sent)
		}
	}
}

func TestKeptInputTimeOnlyFollowsAutomaticRetries(t *testing.T) {
	for _, retry := range []bool{false, true} {
		c, h := newBook(t)
		at := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
		if _, err := c.KeepUndelivered(t.Context(), assistantwire.KeepUndeliveredParams{MachineID: "server", SessionID: "conv1", Params: map[string]any{"text": "hello", "client_msg_id": "one", "hub_input_at": at}, Human: true}); err != nil {
			t.Fatal(err)
		}
		var sent map[string]any
		h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
			if method == assistantwire.DeviceSessionSend {
				sent = params.(map[string]any)
			}
			return nil, nil
		})
		if retry {
			c.Routes()
			r := httptest.NewRequest("POST", "/api/v1/assistant/conversations/conv1/undelivered/one/retry", nil)
			r.SetPathValue("id", "conv1")
			r.SetPathValue("msg", "one")
			w := httptest.NewRecorder()
			h.Route("POST /api/v1/assistant/conversations/{id}/undelivered/{msg}/retry")(w, r)
			if w.Code != 200 {
				t.Fatal(w.Code)
			}
		}
		c.undeliveredPass(t.Context(), time.Now().Add(time.Hour))
		if sent["client_msg_id"] != "one" || retry && sent["hub_input_at"] != nil || !retry && sent["hub_input_at"] != at {
			t.Errorf("manual retry=%v sent=%v", retry, sent)
		}
	}
}

func TestBusyBeforePromptRetriesOnIdleOrOwnerRetry(t *testing.T) {
	for _, trigger := range []string{"idle", "retry"} {
		t.Run(trigger, func(t *testing.T) {
			c, h := newBook(t)
			keep(t, c, "one", "Follow up")
			calls := 0
			h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
				if method != assistantwire.DeviceSessionSend {
					return nil, nil
				}
				if params.(map[string]any)["client_msg_id"] != "one" {
					t.Fatal("changed message id")
				}
				calls++
				if calls == 1 {
					return nil, &rpc.Error{Code: assistantwire.CodeConversationBusy, Data: json.RawMessage(`{"delivered":"none","retryable":true}`)}
				}
				return nil, nil
			})
			c.undeliveredPass(t.Context(), time.Now().Add(time.Hour))
			q, _ := c.Views(t.Context())
			if rows := q["conv1"]; len(rows) != 1 || !rows[0].WaitIdle || rows[0].inDoubt() {
				t.Fatalf("expected idle wait, got %+v", rows)
			}
			list := assistantwire.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{SessionID: "conv1", Status: proto.StatusWorking}}}
			c.Seen(list)
			c.undeliveredPass(t.Context(), time.Now())
			if calls != 1 {
				t.Fatalf("retried while working: %d", calls)
			}
			if trigger == "idle" {
				list.Sessions[0].Status = proto.StatusIdle
				c.Seen(list)
			} else {
				c.Routes()
				req := httptest.NewRequest("POST", "/api/v1/assistant/conversations/conv1/undelivered/one/retry", nil)
				req.SetPathValue("id", "conv1")
				req.SetPathValue("msg", "one")
				w := httptest.NewRecorder()
				h.Route("POST /api/v1/assistant/conversations/{id}/undelivered/{msg}/retry")(w, req)
				if w.Code != 200 {
					t.Fatal(w.Code)
				}
			}
			c.undeliveredPass(t.Context(), time.Now())
			if calls != 2 || c.HasKept(t.Context(), "conv1", "one") {
				t.Fatalf("expected immediate delivery, calls=%d", calls)
			}
		})
	}
}
