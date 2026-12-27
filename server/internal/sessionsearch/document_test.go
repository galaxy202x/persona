package sessionsearch

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

// The same corpus is replayed by agent-search.parity.test.ts through the real web
// matcher. It specifies metadata search, not historical transcript search.
func TestSearchSharedGrammar(t *testing.T) {
	raw, err := os.ReadFile("../../../spec/fixtures/session-search/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Now          time.Time                   `json:"now"`
		Machines     []struct{ ID, Name string } `json:"machines"`
		Pins         struct{ Sessions []string } `json:"pins"`
		Interactions []proto.Interaction         `json:"interactions"`
		Sessions     []proto.Session             `json:"sessions"`
		Cases        []struct {
			Name, Query string
			Expected    []struct {
				Machine string `json:"machine_id"`
				Session string `json:"session_id"`
				Score   int
			}
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	ctx := &sessionlist.SearchContext{Document: Document, Now: fixture.Now, MachineNames: map[string]string{}, Pinned: map[string]bool{}, Errors: map[string]bool{}}
	key := func(mid, sid string) string { b, _ := json.Marshal([2]string{mid, sid}); return string(b) }
	for _, m := range fixture.Machines {
		ctx.MachineNames[m.ID] = m.Name
	}
	var items []sessionlist.Item
	for _, s := range fixture.Sessions {
		raw, _ := json.Marshal(s)
		id := key(s.MachineID, s.SessionID)
		items = append(items, sessionlist.Item{ID: id, Machine: s.MachineID, State: s.State, UpdatedAt: s.UpdatedAt, Full: json.RawMessage(raw), Summary: json.RawMessage(raw)})
		ctx.Pinned[id] = slices.Contains(fixture.Pins.Sessions, s.MachineID+"/"+s.SessionID)
	}
	for _, ix := range fixture.Interactions {
		sid := ix.SessionID
		if ix.FoldedUnder != "" {
			sid = ix.FoldedUnder
		}
		ctx.Errors[key(ix.MachineID, sid)] = true
	}
	var index sessionlist.Index
	index.Replace("fixture", items)
	for _, test := range fixture.Cases {
		t.Run(test.Name, func(t *testing.T) {
			page, err := index.Query(sessionlist.Options{Search: test.Query, SearchContext: ctx, Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			if len(page.Sessions) != len(test.Expected) {
				t.Fatalf("%q got %d want %d, hits=%+v", test.Query, len(page.Sessions), len(test.Expected), page.SearchHits)
			}
			for n, want := range test.Expected {
				var got proto.Session
				if err := json.Unmarshal(page.Sessions[n].(json.RawMessage), &got); err != nil {
					t.Fatal(err)
				}
				if got.MachineID != want.Machine || got.SessionID != want.Session || page.SearchHits[key(want.Machine, want.Session)].Score != want.Score {
					t.Fatalf("row%d got%s/%s score%d want%+v", n, got.MachineID, got.SessionID, page.SearchHits[key(got.MachineID, got.SessionID)].Score, want)
				}
			}
		})
	}
}

func TestDocumentUsesFullFieldsAndDoesNotInventTranscript(t *testing.T) {
	var row proto.Session
	raw := []byte(`{"title":"Row","cwd":"C:\\projects\\parser","workspace_cwd":"C:\\projects\\parser","agent":"codex","asks":"user request","goal":{"objective":"finish objective"},"todo":{"title":"task title"},"last_text":"An **answer** with [label](https://example.com)","activity":"active now","attention_reason":"approval reason","failure_reason":"failure reason","turn_error":"turn reason","model":"gpt-5.5","work":{"phase":"blocked","line":"work reason"}}`)
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	doc, err := Document(sessionlist.Item{Full: json.RawMessage(raw)})
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{"user request", "finish objective", "task title"} {
		if !strings.Contains(doc.UserText, needle) {
			t.Fatal(doc)
		}
	}
	if doc.Project != "parser" || !strings.Contains(doc.AgentText, "answer") || !strings.Contains(doc.AgentText, "label") || strings.Contains(doc.AgentText, "**") || !doc.HasErrors {
		t.Fatal(doc)
	}
	if _, err := Document(sessionlist.Item{Full: json.RawMessage(`{`)}); err == nil {
		t.Fatal("malformed transport must not silently become no matches")
	}
}

func TestDocumentSuppressesStaleWorkForDerivedWorkingState(t *testing.T) {
	row := proto.Session{
		SessionID:     "sess-working",
		Status:        proto.StatusWorking,
		LastText:      "running now",
		FailureReason: "stale failure",
		Work: &proto.WorkState{
			Phase: "done",
			Line:  "stale previous result",
			Closeout: &proto.Closeout{
				Status:  "blocked",
				Waiting: "stale blocker",
			},
		},
	}
	doc, err := Document(sessionlist.Item{Full: row})
	if err != nil {
		t.Fatal(err)
	}
	if doc.State != "working" {
		t.Fatalf("State = %q, want working", doc.State)
	}
	if strings.Contains(doc.ErrorText, "stale failure") {
		t.Fatalf("ErrorText leaked stale failure while working: %q", doc.ErrorText)
	}
	if strings.Contains(doc.AgentText, "stale previous result") || strings.Contains(doc.AgentText, "stale blocker") {
		t.Fatalf("AgentText leaked stale Work text while derived State is working: %q", doc.AgentText)
	}
	// Closeout fallback must also stay suppressed while derived State is working.
	row.Work.Line = ""
	closeoutDoc, err := Document(sessionlist.Item{Full: row})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(closeoutDoc.AgentText, "stale blocker") {
		t.Fatalf("AgentText leaked stale Closeout text while derived State is working: %q", closeoutDoc.AgentText)
	}
	// When not working, Work.Line and Closeout fallback are still indexed.
	row.Status = proto.StatusDone
	doneCloseoutDoc, err := Document(sessionlist.Item{Full: row})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doneCloseoutDoc.AgentText, "stale blocker") {
		t.Fatalf("AgentText missing Closeout.Waiting for non-working session: %q", doneCloseoutDoc.AgentText)
	}
	row.Work.Line = "stale previous result"
	doneDoc, err := Document(sessionlist.Item{Full: row})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doneDoc.AgentText, "stale previous result") {
		t.Fatalf("AgentText missing Work.Line for non-working session: %q", doneDoc.AgentText)
	}
}

func TestSearchFindsTraeCLIByDisplayName(t *testing.T) {
	var items []sessionlist.Item
	var cliIDs, ideIDs []string
	for _, tc := range []struct{ id, agent, launcher, originLabel, originName, harness, label string }{
		{"legacy", "traex", "", "", "", "traex", "TRAE CLI"},
		{"unhyphenated", "traecli", "", "TRAEX", "", "traex", "TRAE CLI"},
		{"hyphenated", "trae-cli", "", "Team relay", "", "traex", "Team relay"},
		{"older-row", "", "trae-cli", "", "", "traex", "TRAE CLI"},
		{"paseo-cli", "paseo", "traex", "Paseo", "", "traex", "TRAE CLI"},
		{"paseo-custom", "paseo", "traecli", "Workspace agent", "", "traex", "Workspace agent"},
		{"paseo-custom-name", "paseo", "trae-cli", "Paseo", "Local CLI", "traex", "Local CLI"},
		{"ide", "trae", "", "", "", "trae", "Trae"},
		{"paseo-ide", "paseo", "trae", "", "", "trae", "Trae"},
	} {
		row := proto.Session{MachineID: "computer", SessionID: tc.id, Agent: tc.agent, Launcher: tc.launcher, AgentLabel: tc.originLabel, AgentName: tc.originName, State: "idle"}
		item := sessionlist.Item{ID: tc.id, Machine: row.MachineID, State: row.State, Full: row, Summary: row}
		doc, err := Document(item)
		if err != nil {
			t.Fatal(err)
		}
		if doc.Harness != tc.harness || doc.HarnessLabel != tc.label {
			t.Errorf("%q has harness %q and label %q, want %q and %q", tc.id, doc.Harness, doc.HarnessLabel, tc.harness, tc.label)
		}
		if tc.harness == "traex" {
			cliIDs = append(cliIDs, tc.id)
		} else {
			ideIDs = append(ideIDs, tc.id)
		}
		items = append(items, item)
	}
	var index sessionlist.Index
	index.Replace("fixture", items)
	for query, want := range map[string][]string{
		"TRAE CLI": cliIDs, "traecli": cliIDs, "harness:traecli": cliIDs, "harness:traex": cliIDs, "harness:trae-cli": cliIDs,
		"harness:trae": ideIDs, "Team relay": {"hyphenated"}, "harness:relay": {"hyphenated"},
		"Workspace agent": {"paseo-custom"}, "harness:workspace": {"paseo-custom"}, "Local CLI": {"paseo-custom-name"},
	} {
		page, err := index.Query(sessionlist.Options{Search: query, SearchContext: &sessionlist.SearchContext{Document: Document}, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, row := range page.Sessions {
			got = append(got, row.(proto.Session).SessionID)
		}
		if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
			t.Errorf("%q got %v, want %v", query, got, want)
		}
	}
}

func BenchmarkRuntimeSearch8000(b *testing.B) {
	var items []sessionlist.Item
	for n := range 8000 {
		s := proto.Session{MachineID: "computer", SessionID: fmt.Sprint(n), Title: fmt.Sprintf("Workspace %d", n), Cwd: "/work/project", LastText: strings.Repeat("ordinary answer ", 20), State: "idle", UpdatedAt: time.Unix(int64(n), 0)}
		if n%20 == 0 {
			s.LastText += " matching needle"
		}
		raw, _ := json.Marshal(s)
		items = append(items, sessionlist.Item{ID: fmt.Sprint(n), Machine: "computer", State: "idle", UpdatedAt: s.UpdatedAt, Full: json.RawMessage(raw), Summary: json.RawMessage(raw)})
	}
	ctx := &sessionlist.SearchContext{Document: Document, MachineNames: map[string]string{"computer": "Example computer"}}
	b.Run("cold_projection", func(b *testing.B) {
		for b.Loop() {
			b.StopTimer()
			var index sessionlist.Index
			index.Replace("computer", items)
			b.StartTimer()
			if _, err := index.Query(sessionlist.Options{Search: "needle", SearchContext: ctx, Summary: true, Limit: 40}); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("warm_query", func(b *testing.B) {
		var index sessionlist.Index
		index.Replace("computer", items)
		_, _ = index.Query(sessionlist.Options{Search: "needle", SearchContext: ctx, Summary: true, Limit: 40})
		b.ResetTimer()
		for b.Loop() {
			if _, err := index.Query(sessionlist.Options{Search: "needle", SearchContext: ctx, Summary: true, Limit: 40}); err != nil {
				b.Fatal(err)
			}
		}
	})
}
