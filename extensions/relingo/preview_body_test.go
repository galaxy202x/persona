package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestPreviewFormBodyIsBounded ensures the POST form handlers cap the request
// body before ParseForm and reject an oversized payload with 413 without
// mutating the store.
func TestPreviewFormBodyIsBounded(t *testing.T) {
	a := testApp(t, &staticTranslator{text: "x"})
	h := a.previewHandler()

	t.Run("normal small form is accepted", func(t *testing.T) {
		rec := previewPost(t, h, "/mode", "mode=vocabulary")
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("small form code = %d, want 303", rec.Code)
		}
	})

	t.Run("oversized mode form is rejected", func(t *testing.T) {
		before := a.currentStore().snapshot().Mode
		body := "mode=translation&pad=" + strings.Repeat("a", maxPreviewFormBytes+1024)
		req := httptest.NewRequest(http.MethodPost, "/mode", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized /mode code = %d, want 413 (body: %s)", rec.Code, rec.Body.String())
		}
		if got := a.currentStore().snapshot().Mode; got != before {
			t.Fatalf("mode changed despite rejection: before %q after %q", before, got)
		}
	})

	t.Run("oversized save form is rejected", func(t *testing.T) {
		before := len(a.currentStore().snapshot().Words)
		body := "lemma=lantern&pad=" + strings.Repeat("a", maxPreviewFormBytes+1024)
		req := httptest.NewRequest(http.MethodPost, "/save", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized /save code = %d, want 413 (body: %s)", rec.Code, rec.Body.String())
		}
		if got := len(a.currentStore().snapshot().Words); got != before {
			t.Fatalf("saved words changed despite rejection: before %d after %d", before, got)
		}
	})
}
