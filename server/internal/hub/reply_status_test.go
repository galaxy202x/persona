package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func interruptedPlaceholderSession() proto.Session {
	return proto.Session{SessionID: "s1", Cwd: "/home/u/.persona/assistant"}
}

func connectReplyStatusManager(t *testing.T, h *Hub, handle func(assistantwire.HTTPRequest) assistantwire.HTTPResponse) {
	t.Helper()
	peer, _ := testRPCPair(t, nil, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method != assistantwire.MethodHTTP {
			return map[string]any{}, nil
		}
		var req assistantwire.HTTPRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return handle(req), nil
	}, nil)
	c := &busConn{ctx: t.Context(), peer: peer, ident: db.BusIdentity{ID: assistantwire.AssistantID, Role: "manager"}, presence: busPresence{ID: assistantwire.AssistantID}}
	h.bus.mu.Lock()
	if h.bus.current == nil {
		h.bus.current = map[string]*busConn{}
	}
	h.bus.current[assistantwire.AssistantID] = c
	h.bus.mu.Unlock()
}

func newReplyStatusHub(t *testing.T) (*Hub, *Machine) {
	t.Helper()
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "box", Name: "Box"})
	m.info.Home = "/home/u"
	registerMachine(h, m)
	editSessions(m, func([]proto.Session) []proto.Session { return []proto.Session{interruptedPlaceholderSession()} })
	h.devices.assign = map[string]string{"box": assistantwire.AssistantID}
	return h, m
}

func TestMarkSettledReplyPlaceholdersUsesFeed(t *testing.T) {
	h, m := newReplyStatusHub(t)
	owner := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello"}
	placeholder := proto.Item{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true}
	noticeID := replyNoticeIDForTest("box", "s1", owner.ID)
	var request assistantwire.HTTPRequest
	connectReplyStatusManager(t, h, func(req assistantwire.HTTPRequest) assistantwire.HTTPResponse {
		request = req
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID: noticeID, Conversation: "s1", Kind: assistantwire.FeedNotice,
		}}})
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}
	})

	got := h.markSettledReplyPlaceholders(t.Context(), m, "s1", []proto.Item{owner, placeholder})
	if got[1].Kind != proto.KindNotice || got[1].Text != "已中断" {
		t.Fatalf("item=%+v, want interrupted notice", got[1])
	}
	if request.Method != http.MethodGet || request.Path != "/api/v1/assistant/conversations/s1/feed" ||
		request.Header[assistantwire.RoleHeader][0] != roleFull {
		t.Fatalf("manager request=%+v", request)
	}
}

func TestMarkSettledReplyPlaceholdersFailsOpen(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "old manager", status: http.StatusNotFound},
		{name: "bad body", status: http.StatusOK, body: "{"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, m := newReplyStatusHub(t)
			connectReplyStatusManager(t, h, func(assistantwire.HTTPRequest) assistantwire.HTTPResponse {
				return assistantwire.HTTPResponse{Status: tc.status, Body: []byte(tc.body)}
			})
			items := []proto.Item{
				{ID: "u1#0", Role: "user", Kind: proto.KindText},
				{ID: "a1#0", Role: "assistant", Kind: proto.KindText, Text: "No response requested.", RuntimePlaceholder: true},
			}
			got := h.markSettledReplyPlaceholders(t.Context(), m, "s1", items)
			if got[1].Kind != proto.KindText {
				t.Fatalf("kind=%q, want text fail-open", got[1].Kind)
			}
		})
	}
}

func refreshReplyForSubscriber(t *testing.T, reply proto.Item) <-chan []byte {
	t.Helper()
	h, _ := newReplyStatusHub(t)
	key := [2]string{"box", "s1"}
	c := &client{out: make(chan []byte, 4), subs: map[[2]string]bool{key: true}}
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.audienceLocked().subscribe(c, key)
	h.mu.Unlock()

	pipeNodeRPC(t, h, "box", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != "session.items" {
			return map[string]any{}, nil
		}
		return map[string]any{"history": "h1", "to_seq": 9, "items": []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText},
			{ID: "tool", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1"},
			reply,
		}}, nil
	})
	connectReplyStatusManager(t, h, func(req assistantwire.HTTPRequest) assistantwire.HTTPResponse {
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID: replyNoticeIDForTest("box", "s1", "u1#0"), Conversation: "s1", Kind: assistantwire.FeedNotice,
		}}})
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}
	})

	h.refreshSettledReplyProjection("s1")
	return c.out
}

func TestRefreshSettledReplyProjectionSkipsUnchanged(t *testing.T) {
	out := refreshReplyForSubscriber(t, proto.Item{ID: "a1#0", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "No response requested."})
	if len(out) != 0 {
		t.Fatalf("unexpected update for real text: %s", <-out)
	}
}

func TestRefreshSettledReplyProjectionRepushesToSubscriber(t *testing.T) {
	reply := proto.Item{ID: "a1#0", Seq: 3, TS: time.Unix(1700000000, 123456789).UTC(), Role: "assistant",
		Kind: proto.KindText, Text: "No response requested.", RuntimePlaceholder: true}
	out := refreshReplyForSubscriber(t, reply)
	if len(out) != 1 {
		t.Fatalf("got %d frames, want one", len(out))
	}
	var frame, got = <-out, struct {
		itemSpan
		Items []proto.Item `json:"items"`
	}{}
	if err := json.Unmarshal(frame, &got); err != nil || got.FromSeq == nil || got.ToSeq == nil || len(got.Items) != 1 {
		t.Fatalf("err=%v frame=%s", err, frame)
	}
	if got.History != "h1" || *got.FromSeq != 2 || *got.ToSeq != 3 || got.Items[0].Kind != proto.KindNotice ||
		got.Items[0].Text != "已中断" || got.Items[0].ID != reply.ID || got.Items[0].Seq != reply.Seq || got.Items[0].TS != reply.TS {
		t.Fatalf("frame=%s", frame)
	}
}

func TestSessionItemFullLocalizesSettledInterruptedNotice(t *testing.T) {
	h, m := newReplyStatusHub(t)
	owner := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello"}
	placeholder := proto.Item{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText,
		Text: "No response requested.", RuntimePlaceholder: true}
	pipeNodeRPC(t, h, "box", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "session.item" {
			return placeholder, nil
		}
		var params map[string]any
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		if params["turns"] != float64(1) {
			return nil, nil
		}
		return map[string]any{"items": []proto.Item{owner, placeholder}, "has_more": false}, nil
	})
	connectReplyStatusManager(t, h, func(req assistantwire.HTTPRequest) assistantwire.HTTPResponse {
		body, _ := json.Marshal(map[string]any{"items": []assistantwire.FeedItem{{
			ID:           replyNoticeIDForTest("box", "s1", owner.ID),
			Conversation: "s1", Kind: assistantwire.FeedNotice,
		}}})
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: body}
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/box/s1/items/a1%230/full", nil)
	req.Header.Set("Accept-Language", "en")
	req.SetPathValue("sid", "s1")
	req.SetPathValue("iid", "a1#0")
	w := httptest.NewRecorder()
	h.sessionItemFull(w, req, m)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var got struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Kind != proto.KindNotice || got.Text != "Interrupted" {
		t.Fatalf("full item = %+v, want localized Interrupted notice", got)
	}
}

func replyNoticeIDForTest(machine, sid, owner string) string {
	sum := sha256.Sum256([]byte(machine + "\x00" + sid + "\x00" + owner))
	return "assistant-reply-" + hex.EncodeToString(sum[:])
}
