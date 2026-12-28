package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestLoadMoreDoesNotSkipIssuesWhenServerCapsLimitBelow50(t *testing.T) {
	const (
		total     = 60
		serverCap = 25
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/issues.json" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		n := min(serverCap, total-offset)
		if n < 0 {
			n = 0
		}
		items := make([]issue, n)
		for i := range items {
			id := int64(offset + i + 1)
			items[i] = issue{ID: id, Subject: fmt.Sprintf("issue %d", id), Project: namedResource{ID: 7, Name: "Reading"}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(issuePage{Issues: items, TotalCount: total, Limit: serverCap, Offset: offset})
	}))
	defer srv.Close()

	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}

	v, err := a.render(t.Context(), req)
	if err != nil {
		t.Fatalf("initial render: %v", err)
	}
	if len(v.Sections[0].Items) != 25 || v.Sections[0].More == nil {
		t.Fatalf("initial page: items=%d more=%+v", len(v.Sections[0].Items), v.Sections[0].More)
	}

	// Load remaining pages by following the More action until exhausted.
	for step := 0; v.Sections[0].More != nil && step < 5; step++ {
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			State:     v.State,
			Action:    v.Sections[0].More.Action.ID,
			Values:    v.Sections[0].More.Action.Values,
		}})
		if err != nil || res.View == nil {
			t.Fatalf("more step %d: err=%v res=%+v", step, err, res)
		}
		v = res.View
	}

	if err := wire.CheckView(v); err != nil {
		t.Fatalf("CheckView: %v", err)
	}
	items := v.Sections[0].Items
	if len(items) != total {
		t.Fatalf("loaded %d issues, want all %d (no skipped gap)", len(items), total)
	}
	for i := range total {
		wantKey := fmt.Sprintf("issue-%d", i+1)
		if items[i].Key != wantKey {
			t.Fatalf("item[%d].Key = %q, want %q", i, items[i].Key, wantKey)
		}
	}
}
