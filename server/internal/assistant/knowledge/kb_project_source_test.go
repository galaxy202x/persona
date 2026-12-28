package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A project's freshness and its reference-only policy over HTTP and RPC, moved from the root package's
// TestKBProjectFreshnessHTTPRPCAndTools (#22701). What the root's kb tools say of them is its
// TestKBProjectFreshnessTools; a reference-only project with a cancelled to-do is its
// TestKBProjectPolicyAndSourceClosureLeaveCancelledTaskClosed.

type projectSourceModel struct{}

func (projectSourceModel) JSONMax(_ context.Context, _, _ string, _ int, out any) error {
	return json.Unmarshal([]byte(`{"summary":"Original project summary","one_line":"Original one line"}`), out)
}

func TestKBProjectFreshnessHTTPAndRPC(t *testing.T) {
	ctx := context.Background()
	s := newKBService(t, newFakeHub())
	e := kbEng(t, s)
	e.Model, e.ModelFor = projectSourceModel{}, nil
	update := func(raw string) {
		t.Helper()
		if _, handled, err := s.Request(ctx, assistantwire.MethodKBUpdate, json.RawMessage(raw)); !handled || err != nil {
			t.Fatalf("kb.update %s: %v", raw, err)
		}
	}
	update(`{"kind":"projects","id":"garden","log":"Original evidence"}`)
	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("refresh = %d", n)
	}
	update(`{"kind":"projects","id":"garden","summary":"Owner summary","log":"Newer evidence"}`)
	do := func(method, path, payload, role string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(payload))
		r.Header.Set(assistantwire.RoleHeader, role)
		w := httptest.NewRecorder()
		serveHTTP(s, w, r)
		return w
	}
	listPath := "/api/v1/kb/projects"
	itemPath := listPath + "/garden"
	var list assistantwire.KBListResult
	var detail assistantwire.KBGetResult
	for _, read := range []struct {
		path string
		into any
	}{{listPath, &list}, {itemPath, &detail}} {
		w := do(http.MethodGet, read.path, "", "")
		if err := json.Unmarshal(w.Body.Bytes(), read.into); w.Code != http.StatusOK || err != nil {
			t.Fatalf("GET %s: %d %s (%v)", read.path, w.Code, w.Body, err)
		}
	}
	if len(list.Items) != 1 || detail.Detail == nil || detail.Detail.Freshness == nil || !detail.Detail.Freshness.NeedsReview ||
		!reflect.DeepEqual(list.Items[0].Freshness, detail.Detail.Freshness) || detail.Detail.Summary != "Owner summary\n" {
		t.Fatalf("HTTP list/detail disagree: %+v / %+v", list, detail)
	}
	getRPC := func(method, raw string) any {
		t.Helper()
		out, handled, err := s.Request(ctx, method, json.RawMessage(raw))
		if !handled || err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		return out
	}
	rpcList := getRPC(assistantwire.MethodKBList, `{"kind":"projects"}`).(assistantwire.KBListResult)
	rpcDetail := getRPC(assistantwire.MethodKBGet, `{"kind":"projects","id":"garden"}`).(assistantwire.KBGetResult)
	for _, view := range []*kbwire.ProjectFreshness{rpcList.Items[0].Freshness, rpcDetail.Detail.Freshness} {
		if !reflect.DeepEqual(view, detail.Detail.Freshness) {
			t.Fatalf("HTTP and RPC disagree: %+v / %+v", view, detail.Detail.Freshness)
		}
	}
	if w := do(http.MethodPut, itemPath, `{"one_line":"fake"}`, ""); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "one_line") {
		t.Fatalf("HTTP let an unsupported field through: %d %s", w.Code, w.Body)
	}
	if w := do(http.MethodPut, itemPath, `{"project_mode":"reference-only"}`, roleExtension); w.Code != http.StatusForbidden {
		t.Fatalf("legacy extension could change the policy: %d %s", w.Code, w.Body)
	}

	if w := do(http.MethodPut, itemPath, `{"project_mode":"reference-only","source_urls":["https://example.org/garden"],"aliases":["Garden notes"]}`, ""); w.Code != http.StatusOK {
		t.Fatalf("could not set reference-only: %d %s", w.Code, w.Body)
	}
	if w := do(http.MethodPut, itemPath, `{"log":"Forbidden detail","summary":"Forbidden summary"}`, ""); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), "log, summary") {
		t.Fatalf("HTTP did not refuse both fields: %d %s", w.Code, w.Body)
	}
	if _, _, err := s.Request(ctx, assistantwire.MethodKBUpdate, json.RawMessage(`{"kind":"projects","id":"Garden notes","summary":"Forbidden summary"}`)); err == nil || !strings.Contains(err.Error(), "reference-only") {
		t.Fatalf("kb.update bypassed the boundary: %v", err)
	}
	for _, attempt := range []struct{ arg, reason string }{
		{`"log":"Forbidden detail"`, "reference-only"},
		{`"project_mode":"full"`, "unknown field"},
	} {
		wrapped, err := json.Marshal(assistantwire.KBExtensionUpdate{Extension: "example", Params: json.RawMessage(`{"kind":"projects","id":"garden",` + attempt.arg + `}`)})
		if err != nil {
			t.Fatal(err)
		}
		_, handled, err := s.Request(ctx, assistantwire.MethodKBExtensionUpdate, wrapped)
		var rpcErr *rpc.Error
		if !handled || !errors.As(err, &rpcErr) || rpcErr.Code != "invalid_params" || !strings.Contains(rpcErr.Message, attempt.reason) {
			t.Fatalf("extension RPC bypassed the boundary: %v", err)
		}
	}
	w := do(http.MethodGet, itemPath, "", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"project_mode":"reference-only"`) ||
		!strings.Contains(w.Body.String(), "https://example.org/garden") || !strings.Contains(w.Body.String(), "Owner summary") ||
		strings.Contains(w.Body.String(), "Forbidden") {
		t.Fatalf("policy or historical data lost: %d %s", w.Code, w.Body)
	}
}

func TestKBProjectSummaryPolicyHTTP(t *testing.T) {
	s := newKBService(t, newFakeHub())
	do := func(method, body, role string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/kb/projects/garden", strings.NewReader(body))
		r.Header.Set(assistantwire.RoleHeader, role)
		w := httptest.NewRecorder()
		serveHTTP(s, w, r)
		if w.Code != want {
			t.Fatalf("%s %s: %d %s", method, body, w.Code, w.Body)
		}
		return w
	}
	do(http.MethodPut, `{"summary_policy":"off","summary":"Owner copy"}`, "", http.StatusOK)
	do(http.MethodPut, `{"summary_policy":"auto"}`, roleExtension, http.StatusForbidden)
	do(http.MethodPut, `{"summary_policy":"unknown"}`, "", http.StatusBadRequest)
	do(http.MethodPut, `{"summary_policy":null}`, "", http.StatusBadRequest)
	w := do(http.MethodGet, "", "", http.StatusOK)
	var result assistantwire.KBGetResult
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Detail == nil || result.Detail.SummaryPolicy != "off" || result.Detail.Summary != "Owner copy\n" {
		t.Fatalf("project detail: %s, %v", w.Body, err)
	}
	do(http.MethodPut, `{"summary_policy":""}`, "", http.StatusOK)
	if w := do(http.MethodGet, "", "", http.StatusOK); strings.Contains(w.Body.String(), "summary_policy") {
		t.Fatalf("override still present: %s", w.Body)
	}
}

func TestKBProjectSummaryPolicyOffCompactAndAllKBGet(t *testing.T) {
	ctx := context.Background()
	s := newKBService(t, newFakeHub())
	e := kbEng(t, s)
	e.Model, e.ModelFor = projectSourceModel{}, nil
	baseTime := time.Date(2026, 2, 3, 12, 0, 0, 0, time.UTC)

	var chatIDs []string
	for i := range 10 {
		cid := fmt.Sprintf("lark-c%02d", i)
		chatIDs = append(chatIDs, cid)
		if err := e.Store.PutChat(&kb.Chat{
			ID:           cid,
			Source:       "lark",
			SourceID:     cid,
			Kind:         "group",
			Name:         fmt.Sprintf("Channel %02d", i),
			SourceURL:    fmt.Sprintf("https://github.com/sample/garden/pull/%d", i+1),
			State:        "open",
			StateAt:      baseTime.Add(time.Duration(i) * time.Minute),
			CompressedAt: baseTime.Add(time.Duration(i) * time.Minute),
			LastAt:       baseTime.Add(time.Duration(i) * time.Minute),
			Pending:      5,
			Messages:     20,
			Projects:     []string{"garden"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := e.Store.PutSummary(kb.KindChat, cid, fmt.Sprintf("Discussion summary %02d", i)); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := e.Apply(kb.KindProject, "garden", kb.Update{
		Pinned: new("Standing project brief"),
		Chats:  chatIDs,
		Log:    "Initial evidence",
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if err := e.AppendProjectMemory("garden", kb.ProjectMemoryRecord{
			ID:         fmt.Sprintf("out-%02d", i),
			Type:       kb.ProjectMemoryOutcome,
			Conclusion: fmt.Sprintf("Delivered milestone %02d", i),
			RecordedAt: baseTime.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
		if err := e.AppendProjectMemory("garden", kb.ProjectMemoryRecord{
			ID:         fmt.Sprintf("out-%02d/decision/1", i),
			Type:       kb.ProjectMemoryDecision,
			Question:   "Which path?",
			Decision:   fmt.Sprintf("Choice %02d", i),
			Reason:     "Verified",
			RecordedAt: baseTime.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3 {
		if err := e.AppendProjectMemory("garden", kb.ProjectMemoryRecord{
			ID:         fmt.Sprintf("pit-%02d", i),
			Type:       kb.ProjectMemoryPitfall,
			Conclusion: fmt.Sprintf("Avoid pitfall %02d", i),
			RecordedAt: baseTime.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
	}

	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("refresh = %d", n)
	}
	for i := 1; i <= 12; i++ {
		if err := e.Store.AppendLog("garden", baseTime.Add(time.Duration(i)*time.Minute), "chat", fmt.Sprintf("recent-log-%02d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.Apply(kb.KindProject, "garden", kb.Update{Summary: "Curated owner summary body", Log: "Final evidence line"}); err != nil {
		t.Fatal(err)
	}

	renderGet := func(section string, lang i18n.Lang) string {
		t.Helper()
		out, err := RenderKBGetTool(ctx, nil, e, kb.KindProject, "garden", section, "", "", "", nil, 0, 0, 0, false, nil, time.UTC, lang, nil, nil, nil)
		if err != nil {
			t.Fatalf("RenderKBGetTool(%s): %v", section, err)
		}
		return out
	}

	// Under auto policy, kb_get includes the review banner and large freshness.evidence + cutoff JSON.
	autoCompact := renderGet("compact", i18n.ZhHans)
	zhBanner := i18n.T(i18n.ZhHans, "assistant-kb_tools.needs_review")
	enBanner := i18n.T(i18n.En, "assistant-kb_tools.needs_review")
	for _, want := range []string{zhBanner, `"needs_review":true`, `"evidence":[`, `"cutoff":{`} {
		if !strings.Contains(autoCompact, want) {
			t.Fatalf("auto compact output missing %q:\n%s", want, autoCompact)
		}
	}

	// Switch to summary_policy=off via HTTP PUT.
	req := httptest.NewRequest(http.MethodPut, "/api/v1/kb/projects/garden", strings.NewReader(`{"summary_policy":"off"}`))
	w := httptest.NewRecorder()
	serveHTTP(s, w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT summary_policy=off: %d %s", w.Code, w.Body)
	}

	// HTTP list and detail agree on NeedsReview=false and empty freshness.evidence.
	var listRes assistantwire.KBListResult
	var detailRes assistantwire.KBGetResult
	for _, tc := range []struct {
		path string
		into any
	}{{"/api/v1/kb/projects", &listRes}, {"/api/v1/kb/projects/garden", &detailRes}} {
		gw := httptest.NewRecorder()
		serveHTTP(s, gw, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if err := json.Unmarshal(gw.Body.Bytes(), tc.into); gw.Code != http.StatusOK || err != nil {
			t.Fatalf("GET %s: %d %s (%v)", tc.path, gw.Code, gw.Body, err)
		}
	}
	if len(listRes.Items) != 1 || detailRes.Detail == nil || detailRes.Detail.Freshness == nil ||
		detailRes.Detail.Freshness.NeedsReview || len(detailRes.Detail.Freshness.Evidence) != 0 ||
		!reflect.DeepEqual(listRes.Items[0].Freshness, detailRes.Detail.Freshness) {
		t.Fatalf("HTTP list/detail freshness under summary_policy=off: %+v / %+v", listRes.Items, detailRes.Detail)
	}

	// Both section="compact" and section="all" stay compact, drop the banner and evidence dump, and keep content intact.
	for _, section := range []string{"compact", "all"} {
		for _, lang := range []i18n.Lang{i18n.ZhHans, i18n.En} {
			out := renderGet(section, lang)
			for _, forbidden := range []string{zhBanner, enBanner, `"needs_review":true`, `"evidence":[`, `"cutoff":{`} {
				if strings.Contains(out, forbidden) {
					t.Errorf("section=%s lang=%s unexpectedly contains %q:\n%s", section, lang, forbidden, out)
				}
			}
			for _, want := range []string{`"needs_review":false`, `"review_reason":"summary_off"`, "Curated owner summary body", "Final evidence line"} {
				if !strings.Contains(out, want) {
					t.Errorf("section=%s lang=%s missing %q:\n%s", section, lang, want, out)
				}
			}
			if strings.Contains(out, "bytes omitted") {
				t.Errorf("section=%s lang=%s was unexpectedly truncated (%d bytes):\n%s", section, lang, len(out), out)
			}
			if len(out) >= DefaultKBGetMaxBytes {
				t.Errorf("section=%s lang=%s too large: %d >= %d bytes", section, lang, len(out), DefaultKBGetMaxBytes)
			}
		}
	}
	offCompact := renderGet("compact", i18n.ZhHans)
	if len(autoCompact)-len(offCompact) < 4000 {
		t.Fatalf("expected substantial size reduction in compact kb_get: auto=%d bytes, off=%d bytes", len(autoCompact), len(offCompact))
	}

	// Switching back to auto restores review banner and evidence payload.
	req = httptest.NewRequest(http.MethodPut, "/api/v1/kb/projects/garden", strings.NewReader(`{"summary_policy":"auto"}`))
	w = httptest.NewRecorder()
	serveHTTP(s, w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT summary_policy=auto: %d %s", w.Code, w.Body)
	}
	restoredCompact := renderGet("compact", i18n.ZhHans)
	for _, want := range []string{zhBanner, `"needs_review":true`, `"evidence":[`, `"cutoff":{`} {
		if !strings.Contains(restoredCompact, want) {
			t.Fatalf("restored auto compact output missing %q:\n%s", want, restoredCompact)
		}
	}
}
