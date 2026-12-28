package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestSearchTracksLastFetchedPageWhenAPIOmitsPageField(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pageNum, _ := strconv.Atoi(r.URL.Query().Get("page"))
		items := make([]raindrop, 50)
		for i := range items {
			items[i] = raindrop{
				ID:    int64(pageNum*50 + i + 1),
				Title: fmt.Sprintf("Bookmark %d", pageNum*50+i+1),
				Link:  "https://example.com/item",
			}
		}
		w.Header().Set("Content-Type", "application/json")
		// Real Raindrop API responses omit the "page" field.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result": true,
			"items":  items,
			"count":  250,
		})
	}))
	defer srv.Close()

	a := &app{api: newAPIClient(srv.URL, syntheticToken), receipts: newSaveStore("")}
	text, err := a.callTool(t.Context(), "raindrop_search", json.RawMessage(`{"page":2,"pages":2,"limit":5}`))
	if err != nil {
		t.Fatalf("raindrop_search: %v", err)
	}
	if !strings.Contains(text, "zero-based API pages 2–3") {
		t.Fatalf("expected reported page range 2–3, got:\n%s", text)
	}
}

func TestAPICallPreservesContextCanceledForStatusRecord(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	a := &app{api: newAPIClient(srv.URL, syntheticToken), receipts: newSaveStore("")}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := a.callTool(ctx, "raindrop_search", json.RawMessage(`{}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if st := a.status(); st["state"] != "ok" || st["error"] != nil {
		t.Fatalf("context.Canceled polluted status: %+v", st)
	}
}
