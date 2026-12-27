package extmgr

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
)

type fakeRawFallbackResp struct {
	httpStatus int // 0 defaults to 200
	rawBody    string
	code       int
	msg        string
}

type fakeRawFallbackAPI struct {
	srv     *httptest.Server
	mu      sync.Mutex
	calls   []fakeFallbackCall
	handler func(c fakeFallbackCall) fakeRawFallbackResp
}

func newFakeRawFallbackAPI(t *testing.T, handler func(c fakeFallbackCall) fakeRawFallbackResp) *fakeRawFallbackAPI {
	t.Helper()
	f := &fakeRawFallbackAPI{handler: handler}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/tenant_access_token/internal") {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
			return
		}
		var in map[string]any
		_ = json.Unmarshal(body, &in)
		call := fakeFallbackCall{
			method: r.Method,
			path:   r.URL.Path,
		}
		if v, ok := in["msg_type"].(string); ok {
			call.msgType = v
		}
		if v, ok := in["content"].(string); ok {
			call.content = v
		}
		if v, ok := in["uuid"].(string); ok {
			call.uuid = v
		}
		f.mu.Lock()
		f.calls = append(f.calls, call)
		f.mu.Unlock()

		resp := f.handler(call)
		if resp.httpStatus != 0 {
			w.WriteHeader(resp.httpStatus)
			if resp.rawBody != "" {
				_, _ = io.WriteString(w, resp.rawBody)
			}
			return
		}
		if resp.code != 0 {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": resp.code, "msg": resp.msg})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message_id": "om_ok"}})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeRawFallbackAPI) snapshot() []fakeFallbackCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeFallbackCall{}, f.calls...)
}

func decodeTextContent(t *testing.T, content string) string {
	t.Helper()
	var payload struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(content), &payload); err != nil {
		t.Fatalf("decode text content %q: %v", content, err)
	}
	return payload.Text
}

// When card and rich-text delivery both fail and degrade to plain text, botPostJSONKeyedOpt must
// neutralize `<at ...>` / `</at>` tags before truncation so prose cannot trigger `@all` in a group.
func TestNeutralizeLarkAtTagsInPlainTextFallback(t *testing.T) {
	needsLarkModule(t)

	f := newFakeRawFallbackAPI(t, func(c fakeFallbackCall) fakeRawFallbackResp {
		switch c.msgType {
		case botcard.TypeInteractive:
			return fakeRawFallbackResp{code: 230099, msg: "Failed to create card content"}
		case botcard.TypePost:
			return fakeRawFallbackResp{code: 99992402, msg: "field validation failed"}
		default:
			return fakeRawFallbackResp{}
		}
	})
	h := newTestManager(t)
	api := botport.New("cli", "sec", f.srv.URL)
	card := botcard.NewCard("Reply", botcard.Blue, "Reply").Markdown("body").JSON()
	fallback := `Mention example: <at user_id="all">所有人</at> and orphan <AT id=all> / </at>` // i18n-ignore

	id, err := h.botPostJSONKeyedOpt(context.Background(), api, "oc_group", "om_p", card, fallback, "at-key", false, false)
	if err != nil || id != "om_ok" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	calls := f.snapshot()
	if len(calls) != 3 {
		t.Fatalf("calls = %d, want 3 (card, post, text): %+v", len(calls), calls)
	}
	if calls[2].msgType != botcard.TypeText {
		t.Fatalf("third call msgType = %q, want text", calls[2].msgType)
	}
	text := decodeTextContent(t, calls[2].content)
	lower := strings.ToLower(text)
	if strings.Contains(lower, "<at ") || strings.Contains(lower, "<at>") || strings.Contains(lower, "</at") {
		t.Fatalf("plain text fallback sent active at-tag: %q", text)
	}
	if !strings.Contains(text, "所有人") { // i18n-ignore
		t.Fatalf("plain text fallback lost label text: %q", text)
	}
	if calls[2].uuid != "k:at-key:t" {
		t.Fatalf("plain text uuid = %q, want k:at-key:t", calls[2].uuid)
	}
}

// Empty HTTP 403 gateway rejections recover once with QuoteInlineCode(fallback) under an independent
// derived idempotency key, degrade to neutralized plain text if PostRejected, and never loop.
func TestGatewayEmpty403InlineCodeRecovery(t *testing.T) {
	needsLarkModule(t)

	t.Run("card empty 403 recovers once via quoted rich text with derived key", func(t *testing.T) {
		f := newFakeRawFallbackAPI(t, func(c fakeFallbackCall) fakeRawFallbackResp {
			if c.msgType == botcard.TypeInteractive {
				return fakeRawFallbackResp{httpStatus: http.StatusForbidden}
			}
			return fakeRawFallbackResp{}
		})
		h := newTestManager(t)
		api := botport.New("cli", "sec", f.srv.URL)
		card := botcard.NewCard("Cmd", botcard.Blue, "Cmd").Markdown("Run `sleep 70`").JSON()
		fallback := "Run `sleep 70` to test."

		id, err := h.botPostJSONKeyedOpt(context.Background(), api, "oc_1", "om_p", card, fallback, "gw-key", false, false)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 2 {
			t.Fatalf("calls = %d, want 2 (card 403, quoted post): %+v", len(calls), calls)
		}
		if calls[1].msgType != botcard.TypePost {
			t.Fatalf("recovery msgType = %q, want post", calls[1].msgType)
		}
		if !strings.Contains(calls[1].content, "\u201Csleep 70\u201D") || strings.Contains(calls[1].content, "`sleep 70`") {
			t.Fatalf("recovery content did not quote inline code: %s", calls[1].content)
		}
		if calls[0].uuid != "k:gw-key:c" || calls[1].uuid != "k:gw-key:q" {
			t.Fatalf("uuids = [%s, %s], want [k:gw-key:c, k:gw-key:q]", calls[0].uuid, calls[1].uuid)
		}
		if kind := h.messageKind(id); kind != botcard.TypePost {
			t.Fatalf("remembered messageKind = %q, want post", kind)
		}
	})

	t.Run("quoted rich text PostRejected degrades to neutralized plain text within UUID cap", func(t *testing.T) {
		f := newFakeRawFallbackAPI(t, func(c fakeFallbackCall) fakeRawFallbackResp {
			switch c.msgType {
			case botcard.TypeInteractive:
				return fakeRawFallbackResp{httpStatus: http.StatusForbidden}
			case botcard.TypePost:
				return fakeRawFallbackResp{code: 99992402, msg: "field validation failed"}
			default:
				return fakeRawFallbackResp{}
			}
		})
		h := newTestManager(t)
		api := botport.New("cli", "sec", f.srv.URL)
		card := botcard.NewCard("Cmd", botcard.Blue, "Cmd").Markdown("Run `sleep 70`").JSON()
		fallback := `<at user_id="all">everyone</at> run ` + "`sleep 70`"
		longKey := strings.Repeat("a", 60)

		id, err := h.botPostJSONKeyedOpt(context.Background(), api, "oc_1", "om_p", card, fallback, longKey, false, false)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 3 {
			t.Fatalf("calls = %d, want 3 (card 403, quoted post 99992402, quoted text): %+v", len(calls), calls)
		}
		if calls[2].msgType != botcard.TypeText {
			t.Fatalf("third call msgType = %q, want text", calls[2].msgType)
		}
		for i, c := range calls {
			if len(c.uuid) > feishuMaxUUID {
				t.Fatalf("call[%d] uuid len %d exceeds %d: %q", i, len(c.uuid), feishuMaxUUID, c.uuid)
			}
		}
		if calls[1].uuid == calls[2].uuid || calls[0].uuid == calls[2].uuid {
			t.Fatalf("uuids must be distinct: %q, %q, %q", calls[0].uuid, calls[1].uuid, calls[2].uuid)
		}
		text := decodeTextContent(t, calls[2].content)
		if strings.Contains(strings.ToLower(text), "<at ") {
			t.Fatalf("quoted plain text fallback did not neutralize at-tag: %q", text)
		}
		if !strings.Contains(text, "\u201Csleep 70\u201D") {
			t.Fatalf("quoted plain text fallback lost quoted code: %q", text)
		}
	})

	t.Run("repeated empty 403 stops after one recovery attempt without looping", func(t *testing.T) {
		f := newFakeRawFallbackAPI(t, func(fakeFallbackCall) fakeRawFallbackResp {
			return fakeRawFallbackResp{httpStatus: http.StatusForbidden}
		})
		h := newTestManager(t)
		api := botport.New("cli", "sec", f.srv.URL)
		card := botcard.NewCard("Cmd", botcard.Blue, "Cmd").Markdown("Run `sleep 70`").JSON()

		if _, err := h.botPostJSONKeyedOpt(context.Background(), api, "oc_1", "om_p", card, "Run `sleep 70`", "loop-key", false, false); !botcard.GatewayEmpty403(err) {
			t.Fatalf("err = %v, want GatewayEmpty403", err)
		}
		if calls := f.snapshot(); len(calls) != 2 {
			t.Fatalf("calls = %d, want 2 (initial + 1 recovery attempt): %+v", len(calls), calls)
		}
	})

	t.Run("empty 403 without inline code does not retry", func(t *testing.T) {
		f := newFakeRawFallbackAPI(t, func(fakeFallbackCall) fakeRawFallbackResp {
			return fakeRawFallbackResp{httpStatus: http.StatusForbidden}
		})
		h := newTestManager(t)
		api := botport.New("cli", "sec", f.srv.URL)
		card := botcard.NewCard("Plain", botcard.Blue, "Plain").Markdown("plain body").JSON()

		if _, err := h.botPostJSONKeyedOpt(context.Background(), api, "oc_1", "om_p", card, "plain body without code", "no-code", false, false); !botcard.GatewayEmpty403(err) {
			t.Fatalf("err = %v, want GatewayEmpty403", err)
		}
		if calls := f.snapshot(); len(calls) != 1 {
			t.Fatalf("calls = %d, want 1 (no inline code to quote): %+v", len(calls), calls)
		}
	})

	t.Run("HTTP 403 with business code 99991672 does not trigger empty 403 recovery", func(t *testing.T) {
		f := newFakeRawFallbackAPI(t, func(fakeFallbackCall) fakeRawFallbackResp {
			return fakeRawFallbackResp{
				httpStatus: http.StatusForbidden,
				rawBody:    `{"code":99991672,"msg":"no permission"}`,
			}
		})
		h := newTestManager(t)
		api := botport.New("cli", "sec", f.srv.URL)
		card := botcard.NewCard("Cmd", botcard.Blue, "Cmd").Markdown("Run `sleep 70`").JSON()

		_, err := h.botPostJSONKeyedOpt(context.Background(), api, "oc_1", "om_p", card, "Run `sleep 70`", "perm-key", false, false)
		if err == nil || botcard.ErrorCode(err) != 99991672 {
			t.Fatalf("err = %v, want APIError 99991672", err)
		}
		if calls := f.snapshot(); len(calls) != 1 {
			t.Fatalf("calls = %d, want 1 (business-code 403 must not retry): %+v", len(calls), calls)
		}
	})

	t.Run("rich text fallback hitting empty 403 recovers once via quoted rich text", func(t *testing.T) {
		f := newFakeRawFallbackAPI(t, func(c fakeFallbackCall) fakeRawFallbackResp {
			if c.msgType == botcard.TypeInteractive {
				return fakeRawFallbackResp{code: 230099, msg: "Failed to create card content"}
			}
			if c.msgType == botcard.TypePost && strings.Contains(c.content, "`sleep 70`") {
				return fakeRawFallbackResp{httpStatus: http.StatusForbidden}
			}
			return fakeRawFallbackResp{}
		})
		h := newTestManager(t)
		api := botport.New("cli", "sec", f.srv.URL)
		card := botcard.NewCard("Cmd", botcard.Blue, "Cmd").Markdown("Run `sleep 70`").JSON()

		id, err := h.botPostJSONKeyedOpt(context.Background(), api, "oc_1", "om_p", card, "Run `sleep 70`", "post-403", false, false)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 3 {
			t.Fatalf("calls = %d, want 3 (card 230099, post 403, quoted post): %+v", len(calls), calls)
		}
		if calls[2].uuid != "k:post-403:q" || !strings.Contains(calls[2].content, "\u201Csleep 70\u201D") {
			t.Fatalf("recovery call invalid: %+v", calls[2])
		}
	})

	t.Run("plain text fallback hitting empty 403 recovers once via quoted plain text", func(t *testing.T) {
		f := newFakeRawFallbackAPI(t, func(c fakeFallbackCall) fakeRawFallbackResp {
			switch c.msgType {
			case botcard.TypeInteractive:
				return fakeRawFallbackResp{code: 230099, msg: "Failed to create card content"}
			case botcard.TypePost:
				return fakeRawFallbackResp{code: 99992402, msg: "field validation failed"}
			case botcard.TypeText:
				if strings.Contains(c.content, "`sleep 70`") {
					return fakeRawFallbackResp{httpStatus: http.StatusForbidden}
				}
				return fakeRawFallbackResp{}
			default:
				return fakeRawFallbackResp{}
			}
		})
		h := newTestManager(t)
		api := botport.New("cli", "sec", f.srv.URL)
		card := botcard.NewCard("Cmd", botcard.Blue, "Cmd").Markdown("Run `sleep 70`").JSON()

		id, err := h.botPostJSONKeyedOpt(context.Background(), api, "oc_1", "om_p", card, "Run `sleep 70`", "text-403", false, false)
		if err != nil || id != "om_ok" {
			t.Fatalf("id=%q err=%v", id, err)
		}
		calls := f.snapshot()
		if len(calls) != 4 {
			t.Fatalf("calls = %d, want 4 (card, post, text 403, quoted text): %+v", len(calls), calls)
		}
		if calls[3].msgType != botcard.TypeText || calls[3].uuid != "k:text-403:q" {
			t.Fatalf("recovery call invalid: %+v", calls[3])
		}
		if !strings.Contains(decodeTextContent(t, calls[3].content), "\u201Csleep 70\u201D") {
			t.Fatalf("recovery text missing quoted inline code: %s", calls[3].content)
		}
	})
}

// Content-audit and permanent refusal codes must fail fast on the first card send without burning
// link-strip, rich-text, or plain-text fallback retries.
func TestSensitiveAndPermanentRefusalNoFallbackRetry(t *testing.T) {
	needsLarkModule(t)

	codes := []int{230028, 230022, 11312, 11248, 18054, 230019, 230029, 230038, 230054, 230075, 230111, 232009}
	for _, code := range codes {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			f := newFakeRawFallbackAPI(t, func(fakeFallbackCall) fakeRawFallbackResp {
				return fakeRawFallbackResp{code: code, msg: "card refused"}
			})
			h := newTestManager(t)
			api := botport.New("cli", "sec", f.srv.URL)

			_, err := h.botPostJSONKeyedOpt(context.Background(), api, "oc_1", "om_p", cardWithOpenURL(), "fallback body", "audit-key", false, true)
			if err == nil || botcard.ErrorCode(err) != code {
				t.Fatalf("code %d: err = %v, want APIError %d", code, err, code)
			}
			if !botcard.Refused(err) {
				t.Fatalf("code %d: Refused(err) = false, want true", code)
			}
			if calls := f.snapshot(); len(calls) != 1 {
				t.Fatalf("code %d triggered %d calls, want 1 (no fallback retries): %+v", code, len(calls), calls)
			}
		})
	}
}
