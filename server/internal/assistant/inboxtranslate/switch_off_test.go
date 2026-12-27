package inboxtranslate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// switchHost is translation's Host over a models component of its own and a model server that counts its requests.
type switchHost struct {
	failingFingerprintHost
	calls atomic.Int32
	reads atomic.Int32    // the mails read to be translated
	kept  MailTranslation // the translation the inbox item keeps
	gate  chan struct{}   // when set, a reply's request waits until it closes
	asked chan struct{}   // told of each such request
}

func (h *switchHost) MailBody(context.Context, assistantwire.InboxMailRef) (assistantwire.InboxMailMessage, error) {
	h.reads.Add(1)
	return assistantwire.InboxMailMessage{Subject: "Subject", Text: "Body"}, nil
}

func (h *switchHost) ModelJSON(ctx context.Context, purpose, system, input string, maxTokens int, out any) error {
	return h.models.PurposeModel(purpose).JSONMax(ctx, system, input, maxTokens, out)
}

func (h *switchHost) StoredMailTranslation(_ context.Context, ref assistantwire.InboxMailRef, _, fingerprint string) (MailTranslation, bool) {
	return h.kept, ref.UID == 7 && (fingerprint == "" || fingerprint == h.kept.ModelFingerprint)
}

func newSwitchHost(t *testing.T) (*Component, *switchHost) {
	t.Helper()
	h := &switchHost{kept: MailTranslation{Subject: "主题", Text: "正文", ModelFingerprint: "another model's"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.calls.Add(1)
		var in struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		reply := `{"texts":["你好"],"subject":"主题","text":"正文"}`
		if len(in.Messages) > 0 && strings.Contains(in.Messages[0].Content, "<seg id=") {
			reply = strings.ToUpper(in.Messages[0].Content)
			reply = strings.NewReplacer("<SEG ID=", "<seg id=", "</SEG>", "</seg>").Replace(reply)
			if h.gate != nil {
				h.asked <- struct{}{}
				<-h.gate
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []map[string]string{{"type": "text", "text": reply}}, "stop_reason": "end_turn"})
	}))
	t.Cleanup(srv.Close)
	base := platformtest.NewBase(t)
	base.SetHello(assistantwire.Hello{Models: assistantwire.HubModels{AI: ai.Config{BaseURL: srv.URL, APIKey: "fixture", Model: "m"}}})
	h.FakeBase = base
	h.models = models.New(loggingModelsHost{failingModelsHost{base: base}})
	c := New(h)
	c.Routes()
	return c, h
}

type loggingModelsHost struct{ failingModelsHost }

func (h loggingModelsHost) Logf(format string, args ...any) { h.base.Logf(format, args...) }

func (h *switchHost) switchOff(t *testing.T, off bool) {
	t.Helper()
	ids := []string{}
	if off {
		ids = append(ids, models.PurposeTranslate)
	}
	if err := h.Store().PutSetting(t.Context(), models.PurposeDisabledKey, ids); err != nil {
		t.Fatal(err)
	}
}

func (h *switchHost) post(t *testing.T, path, body string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	h.Route("POST "+path)(w, r)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s: %v in %s", path, err, w.Body)
	}
	return w.Code, out
}

// The three routes and the stream, each with something never translated.
var switchedRoutes = []struct{ name, path, body string }{
	{"texts", "/api/v1/translate", `{"texts":["Hello"],"target":"zh-Hans"}`},
	{"message", "/api/v1/translate/message", `{"text":"Good morning","target":"zh-Hans"}`},
	{"stream", "/api/v1/translate/message", `{"text":"Good evening everyone","target":"zh-Hans","stream":true}`},
	{"mail", "/api/v1/translate/mail", `{"account_id":"a","uid":9,"target":"zh-Hans"}`},
}

// Translation is on until the owner switches it off. Off, every route answers 409 model_switched_off with a sentence
// to show, and neither a model nor the mail server is asked; on again, each translates.
func TestSwitchedOffRoutesAskNoModel(t *testing.T) {
	c, h := newSwitchHost(t)
	h.switchOff(t, true)
	for _, r := range switchedRoutes {
		if code, out := h.post(t, r.path, r.body); code != http.StatusConflict || out["code"] != CodeModelSwitchedOff ||
			out["error"] != i18n.T(i18n.En, "inbox-errors.translation_off") || out["user_message"] != out["error"] {
			t.Errorf("%s: %d %v", r.name, code, out)
		}
	}
	if _, err := c.Fingerprint(t.Context()); !models.IsPurposeDisabled(err) {
		t.Errorf("the background pass may start: %v", err)
	}
	if n, m := h.calls.Load(), h.reads.Load(); n != 0 || m != 0 {
		t.Fatalf("while off: %d model calls, %d mails read", n, m)
	}
	h.switchOff(t, false)
	for _, r := range switchedRoutes {
		if code, out := h.post(t, r.path, r.body); code != http.StatusOK {
			t.Errorf("%s, on again: %d %v", r.name, code, out)
		}
	}
}

// What was translated before is still read while translation is off: a text, a reply and a mail from memory, and the
// translation the inbox keeps with a mail, whichever model made it.
func TestSwitchedOffStillReadsWhatWasTranslated(t *testing.T) {
	c, h := newSwitchHost(t)
	for _, r := range switchedRoutes {
		if code, out := h.post(t, r.path, r.body); code != http.StatusOK {
			t.Fatalf("%s: %d %v", r.name, code, out)
		}
	}
	waitEnded(t, c)
	before := h.calls.Load()
	h.switchOff(t, true)
	for _, r := range switchedRoutes {
		code, out := h.post(t, r.path, r.body)
		if code != http.StatusOK {
			t.Errorf("%s: %d %v", r.name, code, out)
		}
		if events, _ := out["events"].([]any); r.name == "stream" && (len(events) == 0 || events[len(events)-1].(map[string]any)["type"] != "done") {
			t.Errorf("the reply did not come back whole: %v", out)
		}
	}
	if code, out := h.post(t, "/api/v1/translate/mail", `{"account_id":"a","uid":7,"target":"zh-Hans"}`); code != http.StatusOK || out["text"] != "正文" ||
		out["model_fingerprint"] != "another model's" {
		t.Errorf("the mail's kept translation: %d %v", code, out)
	}
	if n := h.calls.Load(); n != before {
		t.Fatalf("%d model calls while off", n-before)
	}
}

// A reply being translated when the owner switches translation off ends there with the same answer: the blocks that
// came stay, and the rest is not asked for.
func TestSwitchedOffMidwayEndsTheReply(t *testing.T) {
	c, h := newSwitchHost(t)
	h.gate, h.asked = make(chan struct{}), make(chan struct{}, 4)
	long := strings.Repeat("Some words to read. ", 300) // two of them are two model calls
	body, _ := json.Marshal(map[string]any{"text": long + "\n\n" + strings.ToLower(long), "target": "zh-Hans", "stream": true})
	if code, out := h.post(t, "/api/v1/translate/message", string(body)); code != http.StatusOK {
		t.Fatalf("start: %d %v", code, out)
	}
	<-h.asked
	h.switchOff(t, true)
	close(h.gate)
	events := waitEnded(t, c)
	last, ended := events[len(events)-1], 0
	for _, ev := range events {
		if ev.Type == "end" {
			ended++
		}
	}
	if last.Type != "error" || last.Code != CodeModelSwitchedOff || last.Error == "" || ended != 1 || h.calls.Load() != 1 {
		t.Fatalf("last event %+v after %d blocks and %d model calls", last, ended, h.calls.Load())
	}
}

// waitEnded waits for the one reply being translated to end and returns its events.
func waitEnded(t *testing.T, c *Component) []ReplyEvent {
	t.Helper()
	c.replyTranslations.mu.Lock()
	var j *replyTranslation
	for _, one := range c.replyTranslations.jobs {
		j = one
	}
	c.replyTranslations.mu.Unlock()
	for {
		events, _, ended, wake := j.after(0)
		if ended {
			return events
		}
		select {
		case <-wake:
		case <-t.Context().Done():
			t.Fatal("the reply never ended")
		}
	}
}
