package knowledge

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// kbMemorySetup opens the knowledge component with a project and one effective pitfall, returning the HTTP call
// helper and the engine.
func kbMemorySetup(t *testing.T, hub *fakeHub) (*Component, *kb.Engine) {
	t.Helper()
	if hub == nil {
		hub = newFakeHub()
	}
	s := newComponent(t, hub, nil, Options{Dir: t.TempDir()})
	e := kbEng(t, s)
	if err := e.Store.PutProject(&kb.Project{Slug: "persona", Name: "Persona", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := e.AppendProjectMemory("persona", kb.ProjectMemoryRecord{
		ID: "pit-1", Type: kb.ProjectMemoryPitfall, Conclusion: "the old tool alias is gone",
	}); err != nil {
		t.Fatal(err)
	}
	return s, e
}

func kbMemoryRequest(t *testing.T, s *Component, method, path, body, role string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, path, reader)
	if role != "" {
		r.Header.Set(assistantwire.RoleHeader, role)
	}
	w := httptest.NewRecorder()
	serveHTTP(s, w, r)
	return w
}

func kbMemoryLines(t *testing.T, e *kb.Engine) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(e.Store.Dir, kb.KindProject, "persona", "memory.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}

func TestKBProjectMemoryRouteOwnerRetireAndList(t *testing.T) {
	s, e := kbMemorySetup(t, nil)

	// The list names the effective record with its exact id, newest first.
	w := kbMemoryRequest(t, s, http.MethodGet, "/api/v1/kb/projects/persona/memory", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET memory: %d %s", w.Code, w.Body.String())
	}
	var list struct {
		Records []memoryRecordView `json:"records"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Records) != 1 || list.Records[0].ID != "pit-1" || list.Records[0].Type != "pitfall" ||
		!strings.Contains(list.Records[0].Text, "old tool alias") {
		t.Fatalf("records = %+v", list.Records)
	}

	// Owner retires it with an optional reason; the tombstone keeps the snapshot and the owner verification.
	w = kbMemoryRequest(t, s, http.MethodDelete, "/api/v1/kb/projects/persona/memory/pit-1",
		`{"reason":"tool fixed"}`, "")
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE memory: %d %s", w.Code, w.Body.String())
	}
	var resp memoryRetireResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != "created" || resp.Record == nil {
		t.Fatalf("retire response = %+v", resp)
	}
	if resp.Record.SupersedesID != "pit-1" || resp.Record.Type != kb.ProjectMemoryRetired ||
		resp.Record.Verification != kb.ProjectMemoryOwner || resp.Record.Reason != "tool fixed" ||
		!strings.Contains(resp.Record.Conclusion, "old tool alias") {
		t.Fatalf("tombstone = %+v", resp.Record)
	}
	if len(resp.Records) != 0 {
		t.Fatalf("post-retire records = %+v, want empty", resp.Records)
	}
	if got := kbMemoryLines(t, e); got != 2 {
		t.Fatalf("memory.jsonl lines = %d, want 2 (record + tombstone)", got)
	}

	// The list route now omits the retired record.
	w = kbMemoryRequest(t, s, http.MethodGet, "/api/v1/kb/projects/persona/memory", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET after retire: %d", w.Code)
	}
	list = struct {
		Records []memoryRecordView `json:"records"`
	}{}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Records) != 0 {
		t.Fatalf("retired record still listed: %+v", list.Records)
	}
}

func TestKBProjectMemoryRouteRepeatRetireIsIdempotent(t *testing.T) {
	s, e := kbMemorySetup(t, nil)

	w := kbMemoryRequest(t, s, http.MethodDelete, "/api/v1/kb/projects/persona/memory/pit-1", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("first delete: %d %s", w.Code, w.Body.String())
	}
	var first memoryRetireResponse
	if err := json.Unmarshal(w.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if first.Status != "created" || first.Record == nil {
		t.Fatalf("first response = %+v", first)
	}
	tombID := first.Record.ID

	// The same id again answers 200 with the existing tombstone and writes no second line.
	w = kbMemoryRequest(t, s, http.MethodDelete, "/api/v1/kb/projects/persona/memory/pit-1", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("repeat delete: %d %s", w.Code, w.Body.String())
	}
	var again memoryRetireResponse
	if err := json.Unmarshal(w.Body.Bytes(), &again); err != nil {
		t.Fatal(err)
	}
	if again.Status != "already" || again.Record == nil || again.Record.ID != tombID {
		t.Fatalf("repeat response = %+v, want the existing tombstone %q", again, tombID)
	}
	if got := kbMemoryLines(t, e); got != 2 {
		t.Fatalf("memory.jsonl lines after repeat = %d, want 2", got)
	}

	// Retiring the tombstone's own id is likewise an idempotent no-op.
	w = kbMemoryRequest(t, s, http.MethodDelete, "/api/v1/kb/projects/persona/memory/"+tombID, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("tombstone id delete: %d %s", w.Code, w.Body.String())
	}
	var own memoryRetireResponse
	if err := json.Unmarshal(w.Body.Bytes(), &own); err != nil {
		t.Fatal(err)
	}
	if own.Status != "tombstone" {
		t.Fatalf("tombstone id status=%q, want tombstone", own.Status)
	}
	if got := kbMemoryLines(t, e); got != 2 {
		t.Fatalf("tombstone id lines=%d, want 2", got)
	}
}

func TestKBProjectMemoryRouteExtensionTokenRefused(t *testing.T) {
	s, e := kbMemorySetup(t, nil)
	before := kbMemoryLines(t, e)

	w := kbMemoryRequest(t, s, http.MethodDelete, "/api/v1/kb/projects/persona/memory/pit-1", "", roleExtension)
	if w.Code != http.StatusForbidden {
		t.Fatalf("extension DELETE: %d %s", w.Code, w.Body.String())
	}
	if kbMemoryLines(t, e) != before {
		t.Fatalf("extension request wrote memory.jsonl: %d lines", kbMemoryLines(t, e))
	}
	if w := kbMemoryRequest(t, s, http.MethodGet, "/api/v1/kb/projects/persona/memory", "", roleExtension); w.Code != http.StatusForbidden {
		t.Fatalf("extension GET: %d %s", w.Code, w.Body.String())
	}
}

func TestKBProjectMemoryRouteMissingProjectAndRecord(t *testing.T) {
	s, _ := kbMemorySetup(t, nil)

	w := kbMemoryRequest(t, s, http.MethodDelete, "/api/v1/kb/projects/no-such-project/memory/pit-1", "", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown project: %d %s", w.Code, w.Body.String())
	}
	w = kbMemoryRequest(t, s, http.MethodGet, "/api/v1/kb/projects/no-such-project/memory", "", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown project GET: %d", w.Code)
	}
	w = kbMemoryRequest(t, s, http.MethodDelete, "/api/v1/kb/projects/persona/memory/no-such-record", "", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown record: %d %s", w.Code, w.Body.String())
	}
}

func TestKBProjectMemoryRouteLessonIDRefused(t *testing.T) {
	s, e := kbMemorySetup(t, nil)
	if err := e.AppendProjectMemory("persona", kb.ProjectMemoryRecord{
		ID: "lesson-1", Type: kb.ProjectMemoryLesson, Kind: "missing_context", Conclusion: "ask first",
	}); err != nil {
		t.Fatal(err)
	}
	before := kbMemoryLines(t, e)

	w := kbMemoryRequest(t, s, http.MethodDelete, "/api/v1/kb/projects/persona/memory/lesson-1", "", "")
	if w.Code < 400 || w.Code >= 500 {
		t.Fatalf("lesson id: %d %s, want a 4xx refusal", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "lessons") {
		t.Fatalf("lesson refusal does not point at the lessons route: %s", w.Body.String())
	}
	if kbMemoryLines(t, e) != before {
		t.Fatalf("lesson id wrote memory.jsonl: %d lines", kbMemoryLines(t, e))
	}
}

func TestKBProjectMemoryRouteReadOnlyReferenceOnlyAndHiddenProject(t *testing.T) {
	// Read-only knowledge base setting: the shared engine guard answers 403 kb_read_only before any write.
	f := newFakeHub()
	s, e := kbMemorySetup(t, f)
	f.hello.KB.ReadOnly = true
	w := kbMemoryRequest(t, s, http.MethodDelete, "/api/v1/kb/projects/persona/memory/pit-1", "", "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("read-only store: %d %s", w.Code, w.Body.String())
	}
	var code struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &code); err != nil || code.Code != assistantwire.CodeKBReadOnly {
		t.Fatalf("read-only body = %s, want code %q", w.Body.String(), assistantwire.CodeKBReadOnly)
	}
	if kbMemoryLines(t, e) != 1 {
		t.Fatal("read-only request wrote a tombstone")
	}

	// Reference-only projects accept no detail writes: 409, matching the lessons route.
	f = newFakeHub()
	s, e = kbMemorySetup(t, f)
	mode := "reference-only"
	if _, err := e.ApplyUser(kb.KindProject, "persona", kb.UserUpdate{ProjectMode: &mode}); err != nil {
		t.Fatal(err)
	}
	w = kbMemoryRequest(t, s, http.MethodDelete, "/api/v1/kb/projects/persona/memory/pit-1", "", "")
	if w.Code != http.StatusConflict {
		t.Fatalf("reference-only project: %d %s", w.Code, w.Body.String())
	}
	if kbMemoryLines(t, e) != 1 {
		t.Fatal("reference-only request wrote a tombstone")
	}

	// A deleted project is hidden from the project lookup, so the route answers 404 and writes nothing.
	f = newFakeHub()
	s, e = kbMemorySetup(t, f)
	if _, err := e.DeleteProject("persona", time.Now()); err != nil {
		t.Fatal(err)
	}
	w = kbMemoryRequest(t, s, http.MethodDelete, "/api/v1/kb/projects/persona/memory/pit-1", "", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("hidden/trashed project: %d %s", w.Code, w.Body.String())
	}
}

func TestKBProjectMemoryRouteEmitsMemoryChangeOnce(t *testing.T) {
	f := &kbEventTestHub{fakeHub: newFakeHub()}
	s := newComponent(t, f, nil, Options{Dir: t.TempDir()})
	e := kbEng(t, s)
	if err := e.Store.PutProject(&kb.Project{Slug: "persona", Name: "Persona", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := e.AppendProjectMemory("persona", kb.ProjectMemoryRecord{
		ID: "pit-1", Type: kb.ProjectMemoryPitfall, Conclusion: "stale pitfall",
	}); err != nil {
		t.Fatal(err)
	}
	// Seeding the record emits its own change event; drain it, then start counting from the retire request.
	settleKBEvents(t, s)
	f.muEvents.Lock()
	f.sent = nil
	f.muEvents.Unlock()
	versionBefore := e.Store.MutationVersion()

	w := kbMemoryRequest(t, s, http.MethodDelete, "/api/v1/kb/projects/persona/memory/pit-1", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	settleKBEvents(t, s)
	events := f.eventsNow()
	var memoryEvents []assistantwire.KBChanged
	for _, ev := range events {
		if ev.name != assistantwire.EventKBChanged {
			continue
		}
		var changed assistantwire.KBChanged
		if err := json.Unmarshal(ev.raw, &changed); err != nil {
			t.Fatal(err)
		}
		if changed.Kind == kb.KindProject && changed.ID == "persona" && changed.What == "memory" {
			memoryEvents = append(memoryEvents, changed)
		}
	}
	if len(memoryEvents) != 1 {
		t.Fatalf("memory change events = %d, want exactly one: %+v", len(memoryEvents), events)
	}
	if v := e.Store.MutationVersion(); v <= versionBefore {
		t.Fatalf("mutation version = %d after retire, want > %d (caches must invalidate)", v, versionBefore)
	}

	// The idempotent repeat emits no second invalidation and does not bump the version again.
	versionAfter := e.Store.MutationVersion()
	w = kbMemoryRequest(t, s, http.MethodDelete, "/api/v1/kb/projects/persona/memory/pit-1", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("repeat: %d", w.Code)
	}
	settleKBEvents(t, s)
	if got := len(f.eventsNow()); got != len(events) {
		t.Fatalf("repeat emitted %d new events, want none (total %d vs %d)", got-len(events), got, len(events))
	}
	if v := e.Store.MutationVersion(); v != versionAfter {
		t.Fatalf("mutation version moved from %d to %d on idempotent repeat", versionAfter, v)
	}
}
