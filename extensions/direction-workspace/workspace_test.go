package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func command(t *testing.T, s store, op, id, input string) any {
	t.Helper()
	v, err := s.run([]string{op, id}, strings.NewReader(input))
	check(t, err)
	return v
}

func load(t *testing.T, s store, id string) workspace {
	t.Helper()
	w, err := s.load(id)
	check(t, err)
	return w
}

func encoded(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	check(t, err)
	return b
}

func TestBindingAndGrants(t *testing.T) {
	s := store(t.TempDir())
	run := func(op, input string) any { return command(t, s, op, "hill", input) }
	run("create", `{"title":"Hills"}`)
	run("current", `{"text":"private draft"}`)
	run("decision", `{"id":"one","text":"Walk","reason":"Quiet","status":"confirmed"}`)
	run("decision", `{"id":"two","text":"private idea","reason":"Cool","status":"proposed"}`)
	run("artifact", `{"id":"map","summary":"Trail map","source":"private path","date":"2026-01-02","status":"ready","public":true}`)
	run("artifact", `{"id":"route","summary":"private route","source":"notes","date":"2026-01-03","status":"new"}`)
	key := run("handoff", `{"scope":"reader","brief":"Find a route","artifact_ids":["map"]}`).(access)
	w := load(t, s, "hill")
	if w.Project != "" || w.Revision != 0 {
		t.Fatal(w.binding)
	}
	if _, err := w.authorize("", selection{Brief: "Invalid"}); err == nil {
		t.Fatal("published without project")
	}
	view, err := w.read(key, false)
	check(t, err)
	if len(view.Decisions) != 0 || view.Brief != "Find a route" || len(view.Artifacts) != 1 || strings.Contains(string(encoded(t, view)), "private") {
		t.Fatal(view)
	}
	if _, err := w.read(key, true); err == nil {
		t.Fatal("worker read projection")
	}
	run("bind", `{"project_id":"parks","project_name":"Parks"}`)
	run("bind", `{"project_id":"parks","project_name":"Parks"}`)
	w = load(t, s, "hill")
	if w.Revision != 1 {
		t.Fatal(w.binding)
	}
	for _, sel := range []selection{{Brief: "x", Artifacts: []string{"route"}}, {Brief: "x", Decisions: []string{"two"}}} {
		if _, err := w.authorize("", sel); err == nil {
			t.Fatal("shared private data")
		}
	}
	publish := func(project string, revision int) access {
		return run("publish", fmt.Sprintf(`{"project_id":%q,"binding_revision":%d,"brief":"A public walk","decision_ids":["one"],"artifact_ids":["map"]}`, project, revision)).(access)
	}
	k := publish("parks", 1)
	w = load(t, s, "hill")
	b, err := w.read(k, true)
	check(t, err)
	if b.Project != "parks" || b.Revision != 1 || len(b.Decisions) != 1 || b.Decisions[0].ID != "one" || len(b.Artifacts) != 1 || b.Artifacts[0] != "Trail map" || strings.Contains(string(encoded(t, b)), "private") {
		t.Fatal(b)
	}
	for _, field := range []string{"project", "revision", "grant"} {
		wrong := k
		switch field {
		case "project":
			wrong.Project = "other"
		case "revision":
			wrong.Revision++
		case "grant":
			wrong.Code = "invalid"
		}
		if _, err := w.read(wrong, true); err == nil {
			t.Fatal(field)
		}
	}
	for i, input := range []string{`{"project_id":"parks","project_name":"Gardens"}`, `{"project_id":"lake"}`, `{"project_id":""}`} {
		run("bind", input)
		w = load(t, s, "hill")
		if w.Revision != i+2 || w.Projection != nil || w.Current != "private draft" {
			t.Fatal(w.binding)
		}
		if _, err := w.read(k, true); err == nil {
			t.Fatal("stale projection")
		}
		if w.Project != "" {
			k = publish(w.Project, w.Revision)
		}
	}
	if _, err = w.read(key, false); err != nil {
		t.Fatal("lost direction handoff")
	}
	run("revoke", `{"scope":"reader"}`)
	w = load(t, s, "hill")
	if _, err = w.read(key, false); err == nil {
		t.Fatal("revoked grant worked")
	}
	info, err := os.Stat(filepath.Join(string(s), "directions", "hill", "workspace.json"))
	check(t, err)
	if info.Mode().Perm() != 0600 {
		t.Fatal(info.Mode())
	}
}

func TestDecisionLedger(t *testing.T) {
	w := workspace{ID: "walk"}
	d := decision{"a", "Walk", "proposed", "Quiet", ""}
	check(t, w.record(d))
	d.Status = "confirmed"
	check(t, w.record(d))
	key, err := w.authorize("reader", selection{Brief: "Review", Decisions: []string{"a"}})
	check(t, err)
	for _, bad := range []decision{d, {"a", "Edit", "confirmed", "Quiet", ""}, {"a", "Walk", "withdrawn", "Quiet", ""}, {"x", "New", "superseded", "Why", ""}, {"x", "New", "confirmed", "Why", "missing"}, {"y", "New", "confirmed", "", ""}} {
		if w.record(bad) == nil {
			t.Fatal(bad)
		}
	}
	alt := decision{"b", "Cycle", "proposed", "Faster", "a"}
	check(t, w.record(alt))
	if *w.find("a") != d {
		t.Fatal("proposal retired decision")
	}
	alt.Status = "withdrawn"
	check(t, w.record(alt))
	alt.ID, alt.Status = "c", "confirmed"
	check(t, w.record(alt))
	d.Status = "superseded"
	if *w.find("a") != d || *w.find("c") != alt || w.find("b").Status != "withdrawn" {
		t.Fatal(w.Decisions)
	}
	v, err := w.read(key, false)
	check(t, err)
	if len(v.Decisions) != 0 {
		t.Fatal("replacement was not selected")
	}
}

func TestCandidateReviewAndIsolation(t *testing.T) {
	s := store(t.TempDir())
	for _, id := range []string{"hill", "lake"} {
		command(t, s, "create", id, `{"title":"Walk"}`)
		command(t, s, "bind", id, `{"project_id":"park"}`)
	}
	key := command(t, s, "handoff", "hill", `{"scope":"one","brief":"Suggest a walk"}`).(access)
	submit := func(k access, c candidate) error {
		_, err := s.run([]string{"submit"}, strings.NewReader(string(encoded(t, proposal{k, c}))))
		return err
	}
	draft := candidate{ID: "a", Kind: "draft", Text: "Go north"}
	wrong := key
	wrong.Workspace = "lake"
	if submit(wrong, draft) == nil {
		t.Fatal("crossed directions")
	}
	wrong = key
	wrong.Scope = "other"
	if submit(wrong, draft) == nil || submit(key, candidate{ID: "z", Kind: "publish", Text: "no"}) == nil {
		t.Fatal("escaped scope")
	}
	check(t, submit(key, draft))
	if submit(key, draft) == nil {
		t.Fatal("duplicate")
	}
	check(t, submit(key, candidate{ID: "b", Kind: "decision", Text: "Walk", Reason: "Quiet"}))
	check(t, submit(key, candidate{ID: "c", Kind: "artifact", Text: "Plan", Source: "guide", Date: "2026-01-02"}))
	check(t, submit(key, candidate{ID: "d", Kind: "draft", Text: "Skip"}))
	w := load(t, s, "hill")
	if len(w.Candidates) != 4 || w.Current != "" || len(w.Index)+len(w.Decisions) > 0 || len(load(t, s, "lake").Candidates) > 0 {
		t.Fatal("candidate changed formal state")
	}
	for _, id := range []string{"a", "b", "c"} {
		command(t, s, "approve", "hill", fmt.Sprintf(`{"scope":"one","id":%q}`, id))
	}
	command(t, s, "reject", "hill", `{"scope":"one","id":"d"}`)
	w = load(t, s, "hill")
	if w.Current != draft.Text || len(w.Candidates) != 0 || w.find("b").Status != "confirmed" || w.Index[0].Public {
		t.Fatal("incorrect promotion")
	}
}

func TestConcurrentSubmissions(t *testing.T) {
	s := store(t.TempDir())
	command(t, s, "create", "walk", `{"title":"Walk"}`)
	k := command(t, s, "handoff", "walk", `{"scope":"team","brief":"Plan"}`).(access)
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			err := s.update("walk", false, func(w *workspace) error {
				return w.submit(k, candidate{ID: fmt.Sprintf("c%d", i), Kind: "draft", Text: "Suggestion"})
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := len(load(t, s, "walk").Candidates); n != 12 {
		t.Fatal(n)
	}
	for _, id := range []string{"../walk", "/walk", ".", "..", ""} {
		if _, err := s.load(id); err == nil {
			t.Fatal(id)
		}
	}
}
