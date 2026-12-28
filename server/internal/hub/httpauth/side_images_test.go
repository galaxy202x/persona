package httpauth_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestValidateSideFork(t *testing.T) {
	t.Run("rejects node without side support", func(t *testing.T) {
		w := httptest.NewRecorder()
		if httpauth.ValidateSideFork(w, map[string]any{"side": true, "text": "hi"}, false, false, "claude") {
			t.Fatal("expected refusal")
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != http.StatusConflict || out["code"] != "side_unsupported" {
			t.Fatalf("got %d %v, want 409 side_unsupported", w.Code, out)
		}
	})

	t.Run("rejects non-array images with 400", func(t *testing.T) {
		w := httptest.NewRecorder()
		if httpauth.ValidateSideFork(w, map[string]any{"side": true, "images": "nope"}, true, true, "claude") {
			t.Fatal("expected refusal")
		}
		if w.Code != http.StatusBadRequest {
			t.Fatalf("got %d, want 400", w.Code)
		}
	})

	t.Run("rejects non-empty images on node without session_side_images_v1", func(t *testing.T) {
		w := httptest.NewRecorder()
		if httpauth.ValidateSideFork(w, map[string]any{"side": true, "images": []any{map[string]any{"mime": "image/png", "data": "AAAA"}}}, true, false, "claude") {
			t.Fatal("expected refusal")
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != http.StatusConflict || out["code"] != "side_images_unsupported" {
			t.Fatalf("got %d %v, want 409 side_images_unsupported", w.Code, out)
		}
	})

	t.Run("allows empty images on node without session_side_images_v1", func(t *testing.T) {
		w := httptest.NewRecorder()
		if !httpauth.ValidateSideFork(w, map[string]any{"side": true, "images": []any{}}, true, false, "claude") {
			t.Fatalf("expected allow, got %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("rejects images over agent limit with 413 images_over_limit", func(t *testing.T) {
		tooMany := make([]any, proto.ImagesPerMessage+1)
		for i := range tooMany {
			tooMany[i] = map[string]any{"mime": "image/png", "data": "AAAA"}
		}
		w := httptest.NewRecorder()
		if httpauth.ValidateSideFork(w, map[string]any{"side": true, "images": tooMany}, true, true, "claude") {
			t.Fatal("expected refusal")
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != http.StatusRequestEntityTooLarge || out["code"] != proto.CodeImagesOverLimit {
			t.Fatalf("got %d %v, want 413 %s", w.Code, out, proto.CodeImagesOverLimit)
		}
	})
}

func TestGuardAsideImages(t *testing.T) {
	withImg := `{"text":"","images":[{"mime":"image/png","data":"AAAA"}]}`

	t.Run("legacy manager rejects image-bearing aside with 501", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/main1/aside", bytes.NewBufferString(withImg))
		w := httptest.NewRecorder()
		if httpauth.GuardAsideImages(w, r, false) {
			t.Fatal("expected refusal")
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != http.StatusNotImplemented || out["code"] != "assistant_aside_images_unsupported" {
			t.Fatalf("got %d %v, want 501 assistant_aside_images_unsupported", w.Code, out)
		}
	})

	t.Run("legacy manager passes empty images and restores body", func(t *testing.T) {
		payload := `{"text":"ok","images":[]}`
		r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/main1/aside", bytes.NewBufferString(payload))
		w := httptest.NewRecorder()
		if !httpauth.GuardAsideImages(w, r, false) {
			t.Fatalf("expected allow, got %d %s", w.Code, w.Body.String())
		}
		got, err := io.ReadAll(r.Body)
		if err != nil || string(got) != payload {
			t.Fatalf("restored body = %q (err=%v), want %q", got, err, payload)
		}
	})

	t.Run("capable manager passes image-bearing aside", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/main1/aside", bytes.NewBufferString(withImg))
		w := httptest.NewRecorder()
		if !httpauth.GuardAsideImages(w, r, true) {
			t.Fatalf("expected allow, got %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("legacy manager rejects image-bearing handoff with 501", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/x/handoff", bytes.NewBufferString(withImg))
		w := httptest.NewRecorder()
		if httpauth.GuardHandoffImages(w, r, false) {
			t.Fatal("expected refusal")
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != http.StatusNotImplemented || out["code"] != "inbox_handoff_images_unsupported" {
			t.Fatalf("got %d %v, want 501 inbox_handoff_images_unsupported", w.Code, out)
		}
	})

	t.Run("legacy manager rejects image-bearing decision reply with 501 and delivered none", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/asks/todo:decision@now/answer", bytes.NewBufferString(withImg))
		w := httptest.NewRecorder()
		if httpauth.GuardDecisionReplyImages(w, r, false) {
			t.Fatal("expected refusal")
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if w.Code != http.StatusNotImplemented || out["code"] != "decision_reply_images_unsupported" || out["delivered"] != "none" {
			t.Fatalf("got %d %v, want 501 decision_reply_images_unsupported with delivered=none", w.Code, out)
		}
	})

	t.Run("legacy manager passes image-less decision reply and restores body", func(t *testing.T) {
		payload := `{"text":"go ahead"}`
		r := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/asks/todo:decision@now/answer", bytes.NewBufferString(payload))
		w := httptest.NewRecorder()
		if !httpauth.GuardDecisionReplyImages(w, r, false) {
			t.Fatalf("expected allow, got %d %s", w.Code, w.Body.String())
		}
		got, err := io.ReadAll(r.Body)
		if err != nil || string(got) != payload {
			t.Fatalf("restored body = %q (err=%v), want %q", got, err, payload)
		}
	})

	t.Run("legacy manager rejects non-array images with 400 and delivered none", func(t *testing.T) {
		for _, payload := range []string{`{"text":"ok","images":{"mime":"image/png"}}`, `{"text":"ok","images":"oops"}`, `{"text":"ok","images":42}`} {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/asks/todo:decision@now/answer", bytes.NewBufferString(payload))
			w := httptest.NewRecorder()
			if httpauth.GuardDecisionReplyImages(w, r, false) {
				t.Fatalf("expected 400 refusal for %s", payload)
			}
			var out map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if w.Code != http.StatusBadRequest || out["delivered"] != "none" {
				t.Fatalf("payload %s: got %d %v, want 400 with delivered=none", payload, w.Code, out)
			}
		}
	})

	t.Run("legacy manager passes null or empty images and restores body", func(t *testing.T) {
		for _, payload := range []string{`{"text":"ok","images":null}`, `{"text":"ok","images":[]}`} {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/asks/todo:decision@now/answer", bytes.NewBufferString(payload))
			w := httptest.NewRecorder()
			if !httpauth.GuardDecisionReplyImages(w, r, false) {
				t.Fatalf("expected allow for %s, got %d %s", payload, w.Code, w.Body.String())
			}
			got, err := io.ReadAll(r.Body)
			if err != nil || string(got) != payload {
				t.Fatalf("restored body = %q (err=%v), want %q", got, err, payload)
			}
		}
	})

	t.Run("capable manager passes image-bearing decision reply", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/asks/todo:decision@now/answer", bytes.NewBufferString(withImg))
		w := httptest.NewRecorder()
		if !httpauth.GuardDecisionReplyImages(w, r, true) {
			t.Fatalf("expected allow, got %d %s", w.Code, w.Body.String())
		}
	})
}
