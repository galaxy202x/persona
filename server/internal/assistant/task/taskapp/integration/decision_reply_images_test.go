package integration_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func makeReplyPNG(t *testing.T, c color.RGBA) (string, []byte) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	raw := buf.Bytes()
	return base64.StdEncoding.EncodeToString(raw), raw
}

type replyImageTestStore struct {
	*dispositionTestStore
	decisionImages map[string][]db.DecisionImage
}

func newReplyImageTestStore() *replyImageTestStore {
	return &replyImageTestStore{
		dispositionTestStore: newDispositionTestStore(),
		decisionImages:       map[string][]db.DecisionImage{},
	}
}

func (s *replyImageTestStore) FeedConversations(_ context.Context, refs, kinds []string) (map[string][]string, error) {
	return map[string][]string{}, nil
}

func (s *replyImageTestStore) PutDecisionImages(_ context.Context, todoID, askKey string, images []db.DecisionImageInput) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := make([]db.DecisionImage, 0, len(images))
	for _, im := range images {
		rows = append(rows, db.DecisionImage{
			TodoID: todoID, EvidenceID: askKey + ":" + im.Name, AskKey: askKey, Position: im.Position,
			Mime: im.Mime, Name: im.Name, Data: bytes.Clone(im.Data),
		})
	}
	s.decisionImages[todoID+"\x00"+askKey] = rows
	return nil
}

func (s *replyImageTestStore) DecisionImagesByAskKey(_ context.Context, todoID, askKey string) ([]db.DecisionImage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]db.DecisionImage(nil), s.decisionImages[todoID+"\x00"+askKey]...), nil
}

func (s *replyImageTestStore) DecisionImageContent(_ context.Context, todoID, askKey string, position int) (db.DecisionImage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range s.decisionImages[todoID+"\x00"+askKey] {
		if row.Position == position {
			return row, nil
		}
	}
	return db.DecisionImage{}, db.ErrTodoImageNotFound
}

type replyImageHub struct {
	*recentWorkerHub
	assistantSends []json.RawMessage
	assistantCh    chan json.RawMessage
	refuseSend     error
}

func (h *replyImageHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceAssistantSend {
		cp := append(json.RawMessage(nil), p.Params...)
		h.mu.Lock()
		h.assistantSends = append(h.assistantSends, cp)
		ch := h.assistantCh
		h.mu.Unlock()
		if ch != nil {
			select {
			case ch <- cp:
			default:
			}
		}
		return json.RawMessage(`{"session_id":"main0001"}`), nil
	}
	if p.Method == "session.send" {
		h.mu.Lock()
		refuse := h.refuseSend
		h.mu.Unlock()
		if refuse != nil {
			return nil, refuse
		}
	}
	return h.recentWorkerHub.DeviceCall(ctx, p)
}

type replyImageEnv struct {
	svc     *assistant.Service
	hub     *replyImageHub
	store   *replyImageTestStore
	todoID  string
	session string
	askID   string
	askedAt string
}

func setupDecisionReplyImageEnv(t *testing.T) replyImageEnv {
	t.Helper()
	hub := &replyImageHub{
		recentWorkerHub: &recentWorkerHub{resumeFakeHub: newResumeFakeHub()},
		assistantCh:     make(chan json.RawMessage, 16),
	}
	st := newReplyImageTestStore()
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id": "server",
		"main":       "main0001",
	}); err != nil {
		t.Fatal(err)
	}
	hub.setSessions("server",
		proto.Session{SessionID: "main0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/u/.persona/assistant"},
	)
	const sid = "wrk00001"
	hub.setSessions("box", proto.Session{
		SessionID: sid, MachineID: "box", Agent: "claude", Launcher: "claude",
		Cwd: "/code/app", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now().UTC(),
		Capabilities: &proto.SessionCapabilities{Send: true},
	})
	svc := newService(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
	t.Cleanup(svc.Close)

	if _, err := runToolJSON(t, svc, "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": sid, "text": "Fix header spacing",
		"task": map[string]any{"title": "Fix header spacing", "done_when": []string{"Header updated"}},
	}); err != nil {
		t.Fatalf("agent_send: %v", err)
	}
	code, body := resumeHTTPJSON(t, svc, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos: %d %s", code, body)
	}
	var initial struct {
		Todos []struct {
			ID string `json:"id"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(body, &initial); err != nil || len(initial.Todos) != 1 {
		t.Fatalf("expected 1 todo, got %s", body)
	}
	todoID := initial.Todos[0].ID

	res := svc.Tool(t.Context(), assistant.ToolCall{
		MachineID: "server", SessionID: "main0001", Name: "task_review",
		Arguments: json.RawMessage(`{"todo_id":"` + todoID + `","verdict":"needs_user","why_owner":"irreversible","prior_decision":"none","new_context":"needs visual choice","headline":"Pick layout","recommend":"Compact","cost_of_waiting":"Blocked","options":[{"label":"Compact","leads_to":"Tighter top spacing"},{"label":"Spacious","leads_to":"Keep current padding"}]}`),
	})
	if res.IsError {
		t.Fatalf("task_review: %+v", res)
	}
	hub.mu.Lock()
	hub.sends = nil
	hub.mu.Unlock()

	code, body = resumeHTTPJSON(t, svc, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos after review: %d %s", code, body)
	}
	var list struct {
		Todos []struct {
			ID  string `json:"id"`
			Ask *struct {
				AskedAt string `json:"asked_at"`
			} `json:"ask"`
			View *struct {
				Asks []struct {
					ID    string `json:"id"`
					Kind  string `json:"kind"`
					Round string `json:"round"`
				} `json:"asks"`
			} `json:"view"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode todos: %v", err)
	}
	var askID, askedAt string
	for _, row := range list.Todos {
		if row.ID != todoID {
			continue
		}
		if row.Ask != nil {
			askedAt = row.Ask.AskedAt
		}
		if row.View != nil {
			for _, a := range row.View.Asks {
				if a.Kind == "decision" {
					askID = a.ID
					if askedAt == "" {
						askedAt = a.Round
					}
				}
			}
		}
	}
	if askID == "" || askedAt == "" {
		t.Fatalf("missing decision ask on %s: %s", todoID, body)
	}
	return replyImageEnv{svc: svc, hub: hub, store: st, todoID: todoID, session: sid, askID: askID, askedAt: askedAt}
}

func decodeLastSend(t *testing.T, hub *replyImageHub) (sid, text string, images []proto.Image) {
	t.Helper()
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.sends) == 0 {
		t.Fatal("expected session.send to task agent")
	}
	raw, err := json.Marshal(hub.sends[len(hub.sends)-1])
	if err != nil {
		t.Fatalf("marshal send: %v", err)
	}
	var out struct {
		SessionID string        `json:"session_id"`
		Text      string        `json:"text"`
		Images    []proto.Image `json:"images"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal send: %v", err)
	}
	return out.SessionID, out.Text, out.Images
}

func TestDecisionReplyImagesAsksRouteAndPersistence(t *testing.T) {
	env := setupDecisionReplyImageEnv(t)
	b64, rawPNG := makeReplyPNG(t, color.RGBA{R: 30, G: 144, B: 255, A: 255})

	// Image-only custom reply through /api/v1/todos/{id}/asks/{ask}/answer reaches the live Agent with images.
	code, body := resumeHTTPJSON(t, env.svc, http.MethodPost,
		"/api/v1/todos/"+env.todoID+"/asks/"+env.askID+"/answer",
		map[string]any{
			"images": []map[string]any{{"mime": "image/png", "data": b64, "name": "error.png"}},
		})
	if code != http.StatusOK {
		t.Fatalf("POST asks/answer with image-only: %d %s", code, body)
	}

	sid, text, imgs := decodeLastSend(t, env.hub)
	if sid != env.session || len(imgs) != 1 || imgs[0].Mime != "image/png" || imgs[0].Data != b64 {
		t.Fatalf("unexpected session.send payload: sid=%q text=%q images=%d", sid, text, len(imgs))
	}

	// Decision row records concise image summary without raw base64.
	rows, err := env.store.ListTodoDecisions(t.Context(), env.todoID, false)
	if err != nil {
		t.Fatalf("ListTodoDecisions: %v", err)
	}
	if len(rows) == 0 || rows[len(rows)-1].Choice != "[1 image]" {
		t.Fatalf("unexpected decision rows: %+v", rows)
	}

	// Private image endpoint returns the persisted decision reply image bytes.
	at, err := time.Parse(time.RFC3339Nano, env.askedAt)
	if err != nil {
		t.Fatalf("parse askedAt %q: %v", env.askedAt, err)
	}
	imgCode, imgBody := resumeHTTPJSON(t, env.svc, http.MethodGet,
		"/api/v1/todos/"+env.todoID+"/images/decision-reply-"+at.UTC().Format(time.RFC3339Nano)+"-0", nil)
	if imgCode != http.StatusOK || !bytes.Equal(imgBody, rawPNG) {
		t.Fatalf("GET private decision-reply image: code=%d len=%d want %d", imgCode, len(imgBody), len(rawPNG))
	}

	// Replay with the same image succeeds idempotently; replay with a different image is rejected.
	replayCode, replayBody := resumeHTTPJSON(t, env.svc, http.MethodPost,
		"/api/v1/todos/"+env.todoID+"/asks/"+env.askID+"/answer",
		map[string]any{
			"images": []map[string]any{{"mime": "image/png", "data": b64, "name": "error.png"}},
		})
	if replayCode != http.StatusOK {
		t.Fatalf("idempotent replay with same image: %d %s", replayCode, replayBody)
	}

	otherB64, _ := makeReplyPNG(t, color.RGBA{R: 255, G: 80, B: 20, A: 255})
	mismatchCode, mismatchBody := resumeHTTPJSON(t, env.svc, http.MethodPost,
		"/api/v1/todos/"+env.todoID+"/asks/"+env.askID+"/answer",
		map[string]any{
			"images": []map[string]any{{"mime": "image/png", "data": otherB64, "name": "other.png"}},
		})
	if mismatchCode != http.StatusBadRequest && mismatchCode != http.StatusConflict {
		t.Fatalf("mismatched replay image should fail: %d %s", mismatchCode, mismatchBody)
	}
}

func TestDecisionReplyImagesConversationRouteTextAndImage(t *testing.T) {
	env := setupDecisionReplyImageEnv(t)
	b64, _ := makeReplyPNG(t, color.RGBA{R: 40, G: 200, B: 90, A: 255})

	// Non-decision route (no asked_at) must reject images fail-closed.
	badCode, badBody := resumeHTTPJSON(t, env.svc, http.MethodPost,
		"/api/v1/assistant/conversations/main0001/route",
		map[string]any{
			"todo_id": env.todoID,
			"text":    "plain follow-up",
			"images":  []map[string]any{{"mime": "image/png", "data": b64}},
		})
	if badCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when images sent without asked_at, got %d %s", badCode, badBody)
	}

	// Decision route with text + image delivers both text and image to the Agent and records choice.
	code, body := resumeHTTPJSON(t, env.svc, http.MethodPost,
		"/api/v1/assistant/conversations/main0001/route",
		map[string]any{
			"todo_id":  env.todoID,
			"asked_at": env.askedAt,
			"text":     "Match this mock",
			"images":   []map[string]any{{"mime": "image/png", "data": b64, "name": "mock.png"}},
		})
	if code != http.StatusOK {
		t.Fatalf("POST conversations/main0001/route with text+image: %d %s", code, body)
	}

	_, text, imgs := decodeLastSend(t, env.hub)
	if !strings.Contains(text, "Match this mock") || len(imgs) != 1 || imgs[0].Data != b64 {
		t.Fatalf("unexpected routed decision send: text=%q images=%d", text, len(imgs))
	}

	rows, err := env.store.ListTodoDecisions(t.Context(), env.todoID, false)
	if err != nil {
		t.Fatalf("ListTodoDecisions: %v", err)
	}
	if len(rows) == 0 || rows[len(rows)-1].Choice != "Match this mock [1 image]" {
		t.Fatalf("unexpected decision rows: %+v", rows)
	}
}

func TestDecisionReplyImagesValidationErrorsReturnDeliveredNone(t *testing.T) {
	env := setupDecisionReplyImageEnv(t)

	code, body := resumeHTTPJSON(t, env.svc, http.MethodPost,
		"/api/v1/todos/"+env.todoID+"/asks/"+env.askID+"/answer",
		map[string]any{
			"images": []map[string]any{{"mime": "image/png", "data": "not-valid-base64!!!"}},
		})
	if code != http.StatusBadRequest {
		t.Fatalf("invalid base64: got %d %s, want 400", code, body)
	}
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	if out["delivered"] != "none" {
		t.Fatalf("expected delivered=none on validation failure, got %v", out)
	}
	if assistantwire.CapabilityDecisionReplyImages != "decision_reply_images" {
		t.Fatalf("unexpected capability constant: %q", assistantwire.CapabilityDecisionReplyImages)
	}
}

func TestDecisionReplyImagesLegacyTextOnlyRemainsCompatible(t *testing.T) {
	env := setupDecisionReplyImageEnv(t)

	code, body := resumeHTTPJSON(t, env.svc, http.MethodPost,
		"/api/v1/todos/"+env.todoID+"/asks/"+env.askID+"/answer",
		map[string]any{"text": "Keep current layout"})
	if code != http.StatusOK {
		t.Fatalf("legacy text-only asks/answer: %d %s", code, body)
	}
	_, text, imgs := decodeLastSend(t, env.hub)
	if !strings.Contains(text, "Keep current layout") || len(imgs) != 0 {
		t.Fatalf("unexpected legacy send: text=%q images=%d", text, len(imgs))
	}
	rows, err := env.store.ListTodoDecisions(t.Context(), env.todoID, false)
	if err != nil {
		t.Fatalf("ListTodoDecisions: %v", err)
	}
	if len(rows) == 0 || rows[len(rows)-1].Choice != "Keep current layout" {
		t.Fatalf("unexpected legacy decision rows: %+v", rows)
	}
}

func TestDecisionReplyImagesUndeliveredHandoffToSupervisorCarriesImages(t *testing.T) {
	env := setupDecisionReplyImageEnv(t)
	// Take the worker session offline so the answer is recorded and handed to the supervisor conversation.
	env.hub.setSessions("box")
	b64, _ := makeReplyPNG(t, color.RGBA{R: 180, G: 60, B: 220, A: 255})

	code, body := resumeHTTPJSON(t, env.svc, http.MethodPost,
		"/api/v1/todos/"+env.todoID+"/asks/"+env.askID+"/answer",
		map[string]any{
			"text":   "Hand this screenshot to supervisor",
			"images": []map[string]any{{"mime": "image/png", "data": b64, "name": "handoff.png"}},
		})
	if code != http.StatusOK {
		t.Fatalf("POST asks/answer offline handoff: %d %s", code, body)
	}
	rows, err := env.store.ListTodoDecisions(t.Context(), env.todoID, false)
	if err != nil {
		t.Fatalf("ListTodoDecisions: %v", err)
	}
	if len(rows) == 0 || rows[len(rows)-1].Choice != "Hand this screenshot to supervisor [1 image]" {
		t.Fatalf("unexpected decision row on offline handoff: %+v", rows)
	}
	// Wait on channel for the supervision digest timer to deliver to main0001 with images attached.
	timer := time.NewTimer(4 * time.Second)
	defer timer.Stop()
	for {
		select {
		case last := <-env.hub.assistantCh:
			var sent struct {
				Text   string        `json:"text"`
				Images []proto.Image `json:"images"`
			}
			if err := json.Unmarshal(last, &sent); err == nil && len(sent.Images) == 1 && sent.Images[0].Data == b64 {
				return
			}
		case <-timer.C:
			env.hub.mu.Lock()
			got := len(env.hub.assistantSends)
			env.hub.mu.Unlock()
			t.Fatalf("supervisor digest did not carry reply image within deadline (assistantSends=%d)", got)
		}
	}
}

func TestDecisionReplyImagesBlockedResendByOptionOnly(t *testing.T) {
	env := setupDecisionReplyImageEnv(t)
	b64, _ := makeReplyPNG(t, color.RGBA{R: 12, G: 180, B: 160, A: 255})

	// Simulate a node refusal before anything was typed (e.g. dialog_open), leaving the round blocked.
	env.hub.mu.Lock()
	env.hub.refuseSend = &rpc.Error{Code: "dialog_open", Message: "dialog open"}
	env.hub.mu.Unlock()

	code, body := resumeHTTPJSON(t, env.svc, http.MethodPost,
		"/api/v1/todos/"+env.todoID+"/asks/"+env.askID+"/answer",
		map[string]any{
			"text":   "Use the red CTA",
			"images": []map[string]any{{"mime": "image/png", "data": b64, "name": "cta.png"}},
		})
	if code != http.StatusLocked {
		t.Fatalf("expected 423 blocked refusal on initial send, got %d %s", code, body)
	}

	// Clear refusal and click Resend via choice-only option payload (as DecisionRow Resend does after reload).
	env.hub.mu.Lock()
	env.hub.refuseSend = nil
	env.hub.mu.Unlock()

	// Different choice on blocked round must still be rejected.
	badCode, badBody := resumeHTTPJSON(t, env.svc, http.MethodPost,
		"/api/v1/todos/"+env.todoID+"/asks/"+env.askID+"/answer",
		map[string]any{"option": "Compact"})
	if badCode != http.StatusConflict {
		t.Fatalf("different choice on blocked round: got %d %s, want 409", badCode, badBody)
	}

	// Text-only reply mimicking the recorded choice label (without images) must also be rejected.
	textMimicCode, textMimicBody := resumeHTTPJSON(t, env.svc, http.MethodPost,
		"/api/v1/todos/"+env.todoID+"/asks/"+env.askID+"/answer",
		map[string]any{"text": "Use the red CTA [1 image]"})
	if textMimicCode != http.StatusConflict {
		t.Fatalf("image-less text mimicking recorded choice on blocked round: got %d %s, want 409", textMimicCode, textMimicBody)
	}

	resendCode, resendBody := resumeHTTPJSON(t, env.svc, http.MethodPost,
		"/api/v1/todos/"+env.todoID+"/asks/"+env.askID+"/answer",
		map[string]any{"option": "Use the red CTA [1 image]"})
	if resendCode != http.StatusOK {
		t.Fatalf("choice-only Resend on blocked image round failed: %d %s", resendCode, resendBody)
	}
	_, text, imgs := decodeLastSend(t, env.hub)
	if !strings.Contains(text, "Use the red CTA") || len(imgs) != 1 || imgs[0].Data != b64 {
		t.Fatalf("Resend did not carry persisted image: text=%q images=%d", text, len(imgs))
	}
}

func TestDecisionReplyImagesPrivateReadRespectsTaskPrivacyAfterNewRound(t *testing.T) {
	env := setupDecisionReplyImageEnv(t)
	b64, _ := makeReplyPNG(t, color.RGBA{R: 99, G: 44, B: 200, A: 255})

	code, body := resumeHTTPJSON(t, env.svc, http.MethodPost,
		"/api/v1/todos/"+env.todoID+"/asks/"+env.askID+"/answer",
		map[string]any{
			"images": []map[string]any{{"mime": "image/png", "data": b64, "name": "secret.png"}},
		})
	if code != http.StatusOK {
		t.Fatalf("answer with image: %d %s", code, body)
	}
	at, err := time.Parse(time.RFC3339Nano, env.askedAt)
	if err != nil {
		t.Fatalf("parse askedAt: %v", err)
	}
	imgPath := "/api/v1/todos/" + env.todoID + "/images/decision-reply-" + at.UTC().Format(time.RFC3339Nano) + "-0"

	// Move the worker session into the built-in health space (Space:"health" + health cwd) and raise a second ask
	// round so policyAsk.AskedAt != at; private image read for the older round must still fail closed with 404.
	env.hub.setSessions("box", proto.Session{
		SessionID: env.session, MachineID: "box", Agent: "claude", Launcher: "claude",
		Space: "health", Cwd: "/home/u/.persona/data/health", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now().UTC(),
		Capabilities: &proto.SessionCapabilities{Send: true},
	})
	_ = env.svc.Tool(t.Context(), assistant.ToolCall{
		MachineID: "server", SessionID: "main0001", Name: "task_review",
		Arguments: json.RawMessage(`{"todo_id":"` + env.todoID + `","verdict":"needs_user","why_owner":"irreversible","prior_decision":"none","new_context":"second round","headline":"Round 2","recommend":"Compact","cost_of_waiting":"Blocked","options":[{"label":"Compact","leads_to":"Tighter"}]}`),
	})
	imgCode, _ := resumeHTTPJSON(t, env.svc, http.MethodGet, imgPath, nil)
	if imgCode != http.StatusNotFound {
		t.Fatalf("expected 404 for private task reply image, got %d", imgCode)
	}
}
