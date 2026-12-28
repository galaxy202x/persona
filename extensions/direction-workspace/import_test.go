package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, file, text string) {
	t.Helper()
	check(t, os.MkdirAll(filepath.Dir(file), 0700))
	check(t, os.WriteFile(file, []byte(text), 0600))
}

func TestReadOnlyPilot(t *testing.T) {
	root := t.TempDir()
	s := store(t.TempDir())
	files := map[string]string{
		"workspaces/projects.json":    `{"directions":{"north":{"project_id":"park","project_name":"City park","binding_revision":4}}}`,
		"workspaces/a/direction.json": `{"stable_workspace_id":"trail","direction_id":"north","title":"North trail"}`,
		"workspaces/a/CURRENT.md":     "Meet at the gate.\n",
		"workspaces/a/DECISIONS.md": `# Decisions
| ID | Status | Decision | Reason | supersedes_id |
| --- | --- | --- | --- | --- |
| first | confirmed | Walk | Quiet | |
| second | confirmed | Cycle | Faster | first |
| third | withdrawn | Run | Too hot | |

- Bring water`,
		"workspaces/a/INDEX.md": `| id | summary | source | status | date |
|---|---|---|---|---|
| map | Trail map | brochure | ready | 2026-02-01 |`,
		"workspaces/a/FILES.md":       "- [Guide](guide.md) 2026-02-02",
		"workspaces/b/direction.json": `{"workspace_id":"lake","title":"Lake walk"}`,
		"workspaces/b/CURRENT.md":     "Private lake route",
	}
	before := map[string]os.FileInfo{}
	for name, data := range files {
		f := filepath.Join(root, name)
		put(t, f, data)
		info, err := os.Stat(f)
		check(t, err)
		before[name] = info
	}
	if _, err := store(filepath.Join(root, "bad")).importPilot(root); err == nil {
		t.Fatal("allowed writes inside source")
	}
	ids, err := s.importPilot(root)
	check(t, err)
	if strings.Join(ids, ",") != "trail,lake" {
		t.Fatal(ids)
	}
	w := load(t, s, "trail")
	if w.Project != "park" || w.Name != "City park" || w.Revision != 4 || w.Current != "Meet at the gate.\n" || w.Projection != nil {
		t.Fatal(w)
	}
	if len(w.Decisions) != 4 || w.find("first").Status != "superseded" || w.find("second").Reason != "Faster" || w.find("third").Status != "withdrawn" || w.Decisions[3].Status != "proposed" {
		t.Fatal(w.Decisions)
	}
	if len(w.Index) != 2 || w.Index[0].Source != "brochure" || w.Index[0].Status != "ready" || w.Index[1].Source != "guide.md" || w.Index[1].Date != "2026-02-02" || w.Index[1].Public {
		t.Fatal(w.Index)
	}
	if other := load(t, s, "lake"); other.Project != "" || len(other.Decisions) != 0 || other.Current != "Private lake route" {
		t.Fatal(other)
	}
	command(t, s, "current", "trail", `{"text":"Later edit"}`)
	dir, err := s.dir("trail")
	check(t, err)
	file := filepath.Join(dir, "workspace.json")
	old, err := os.Stat(file)
	check(t, err)
	_, err = s.importPilot(filepath.Join(root, "workspaces"))
	check(t, err)
	now, err := os.Stat(file)
	check(t, err)
	if !os.SameFile(old, now) || load(t, s, "trail").Current != "Later edit" {
		t.Fatal("reimport rewrote workspace")
	}
	for name, data := range files {
		f := filepath.Join(root, name)
		got, err := os.ReadFile(f)
		check(t, err)
		info, err := os.Stat(f)
		check(t, err)
		if !bytes.Equal(got, []byte(data)) || !info.ModTime().Equal(before[name].ModTime()) || !os.SameFile(info, before[name]) {
			t.Fatal("source changed", name)
		}
	}
	put(t, filepath.Join(root, "workspaces/a/CURRENT.md"), "Conflicting edit")
	if _, err = s.importPilot(root); err == nil || load(t, s, "trail").Current != "Later edit" {
		t.Fatal("silently merged changes")
	}
}

func TestRejectInvalidPilot(t *testing.T) {
	for _, input := range []string{`{"workspace_id":"../outside"}`, `{"workspace_id":"same"}`, `{`} {
		root := t.TempDir()
		s := store(t.TempDir())
		put(t, filepath.Join(root, "a/direction.json"), `{"workspace_id":"same"}`)
		put(t, filepath.Join(root, "b/direction.json"), input)
		if _, err := s.importPilot(root); err == nil {
			t.Fatal(input)
		}
		if _, err := s.load("same"); !os.IsNotExist(err) {
			t.Fatal("invalid import wrote partial state")
		}
	}
}

func TestProjectMapping(t *testing.T) {
	for _, raw := range []string{
		`{"walk":"park"}`,
		`{"projects":[{"workspace_id":"walk","project_id":"park"}]}`,
		`{"workspaces":{"walk":{"project_id":"park"}}}`,
	} {
		b, err := mapping([]byte(raw), []string{"walk"}, nil)
		check(t, err)
		if b.Project != "park" {
			t.Fatal(b)
		}
	}
	// Documented projects.json descriptor aliases and folder identity. The
	// descriptor "name" is the direction label, never project_name.
	b, err := mapping([]byte(`[{"project":"park","name":"Park","direction_id":"walk","folder":"trips/directions/walk"}]`),
		[]string{"walk"}, []string{"trips/directions/walk"})
	check(t, err)
	if b.Project != "park" || b.Name != "" {
		t.Fatal(b)
	}
	// An explicit project_name alongside the direction label is preserved.
	b, err = mapping([]byte(`[{"project":"park","project_name":"City park","name":"Park","direction_id":"walk"}]`),
		[]string{"walk"}, nil)
	check(t, err)
	if b.Project != "park" || b.Name != "City park" {
		t.Fatal(b)
	}
	// A projects.json above the workspaces root yields a relative folder suffix.
	b, err = mapping([]byte(`[{"project":"park","name":"Park","folder":"trips/directions/walk"}]`),
		nil, []string{"workspaces/trips/directions/walk"})
	check(t, err)
	if b.Project != "park" || b.Name != "" {
		t.Fatal(b)
	}
	// workspace_id stays a lookup key when stable_workspace_id is chosen.
	b, err = mapping([]byte(`[{"workspace_id":"lake","project_id":"park"}]`), []string{"trail", "lake"}, nil)
	check(t, err)
	if b.Project != "park" {
		t.Fatal(b)
	}
	if _, err := mapping([]byte(`[{"direction_id":"walk","project_id":"a"},{"direction_id":"walk","project_id":"b"}]`), []string{"walk"}, nil); err == nil {
		t.Fatal("accepted conflicting projects")
	}
}

// TestImportProjectDescriptors covers the documented
// {project, name, direction_id, folder} array index end to end.
func TestImportProjectDescriptors(t *testing.T) {
	for _, tc := range []struct {
		name string
		id   string
		dir  string
	}{
		{
			name: "direction id and nested folder",
			id:   "dir-river-01",
			dir:  "workspaces/trips/directions/riverside",
		},
		{
			name: "folder identity without matching direction id",
			id:   "riverside",
			dir:  "workspaces/trips/directions/riverside",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			s := store(t.TempDir())
			descriptor := `[{"project":"field-notes","name":"Riverside walk","direction_id":"dir-river-01","folder":"trips/directions/riverside"}]`
			put(t, filepath.Join(root, "workspaces/projects.json"), descriptor)
			marker := `{"direction_id":"dir-river-01","title":"Riverside"}`
			if tc.id == "riverside" {
				marker = `{"workspace_id":"riverside","title":"Riverside"}`
			}
			put(t, filepath.Join(root, tc.dir, "direction.json"), marker)
			for _, importRoot := range []string{root, filepath.Join(root, "workspaces")} {
				ids, err := s.importPilot(importRoot)
				check(t, err)
				if strings.Join(ids, ",") != tc.id {
					t.Fatalf("ids = %v", ids)
				}
				w := load(t, s, tc.id)
				if w.Project != "field-notes" || w.Name != "" || w.Revision != 1 {
					t.Fatalf("project binding not imported: %+v", w.binding)
				}
				assertImportUnchanged(t, s, importRoot, tc.id)
			}
		})
	}
}

// TestImportDirectionProjectField covers the "project" spelling in
// direction.json: it binds the project and yields binding_revision >= 1 even
// without project_id or a projects.json mapping.
func TestImportDirectionProjectField(t *testing.T) {
	for _, tc := range []struct {
		name       string
		descriptor string
	}{
		{"without projects.json", ""},
		{"with direction descriptor", `[{"project":"field-notes","name":"Riverside walk","direction_id":"north","folder":"trips/directions/north"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			s := store(t.TempDir())
			if tc.descriptor != "" {
				put(t, filepath.Join(root, "workspaces/projects.json"), tc.descriptor)
			}
			put(t, filepath.Join(root, "workspaces/trips/directions/north/direction.json"),
				`{"direction_id":"north","title":"North trail","project":"field-notes"}`)
			ids, err := s.importPilot(root)
			check(t, err)
			if strings.Join(ids, ",") != "north" {
				t.Fatalf("ids = %v", ids)
			}
			w := load(t, s, "north")
			if w.Project != "field-notes" || w.Revision < 1 {
				t.Fatalf("project field not bound: %+v", w.binding)
			}
			if w.Name != "" {
				t.Fatalf("direction name leaked into project_name: %+v", w.binding)
			}
			assertImportUnchanged(t, s, root, "north")
		})
	}
}

// TestImportWorkspaceIDAlias covers stable_workspace_id plus workspace_id in
// both keyed and list mapping forms.
func TestImportWorkspaceIDAlias(t *testing.T) {
	for _, tc := range []struct {
		name     string
		raw      string
		wantName string
	}{
		{"nested directions map", `{"directions":{"lake":{"project_id":"park","project_name":"City park","binding_revision":4}}}`, "City park"},
		{"nested workspaces map", `{"workspaces":{"lake":{"project_id":"park","project_name":"City park","binding_revision":4}}}`, "City park"},
		{"flat id map", `{"lake":{"project_id":"park","project_name":"City park","binding_revision":4}}`, "City park"},
		{"list with project id", `[{"workspace_id":"lake","project_id":"park","project_name":"City park","binding_revision":4}]`, "City park"},
		{"list with project aliases", `[{"workspace_id":"lake","project":"park","project_name":"City park","binding_revision":4}]`, "City park"},
		{"list with direction name only", `[{"workspace_id":"lake","project":"park","name":"Lake direction","binding_revision":4}]`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			s := store(t.TempDir())
			put(t, filepath.Join(root, "workspaces/projects.json"), tc.raw)
			put(t, filepath.Join(root, "workspaces/trail/direction.json"),
				`{"stable_workspace_id":"trail","workspace_id":"lake","title":"Trail"}`)
			ids, err := s.importPilot(root)
			check(t, err)
			if strings.Join(ids, ",") != "trail" {
				t.Fatalf("ids = %v", ids)
			}
			w := load(t, s, "trail")
			if w.Project != "park" || w.Name != tc.wantName || w.Revision != 4 {
				t.Fatalf("workspace_id mapping was not applied: %+v", w.binding)
			}
			assertImportUnchanged(t, s, root, "trail")
		})
	}
}

func TestProjectMappingRejectsConflictingAliases(t *testing.T) {
	if _, err := mapping([]byte(`{"trail":"park","lake":"garden"}`), []string{"trail", "lake"}, nil); err == nil {
		t.Fatal("accepted conflicting alias mappings")
	}
	if _, err := mapping([]byte(`{"walk":"park","trips/walk":"garden"}`), []string{"walk"}, []string{"trips/walk"}); err == nil {
		t.Fatal("accepted conflicting folder and alias mappings")
	}
	b, err := mapping([]byte(`{"trail":"park","lake":"park"}`), []string{"trail", "lake"}, nil)
	check(t, err)
	if b.Project != "park" {
		t.Fatal(b)
	}
	b, err = mapping([]byte(`{"trail":"park","lake":{"project_id":"park","project_name":"Park"}}`), []string{"trail", "lake"}, nil)
	check(t, err)
	if b.Project != "park" || b.Name != "Park" {
		t.Fatal(b)
	}
	for _, raw := range []string{`{"trail":null,"lake":"park"}`, `{"trail":"park","lake":null}`} {
		b, err = mapping([]byte(raw), []string{"trail", "lake"}, nil)
		check(t, err)
		if b.Project != "park" {
			t.Fatal(b)
		}
	}
	b, err = mapping([]byte(`[{"project":"park","direction_id":"walk","project_name":"Park"},{"project":"park","direction_id":"walk","binding_revision":2}]`), []string{"walk"}, nil)
	check(t, err)
	if b.Project != "park" || b.Name != "Park" || b.Revision != 2 {
		t.Fatal(b)
	}
}

func assertImportUnchanged(t *testing.T, s store, root, id string) {
	t.Helper()
	dir, err := s.dir(id)
	check(t, err)
	file := filepath.Join(dir, "workspace.json")
	old, err := os.Stat(file)
	check(t, err)
	if _, err := s.importPilot(root); err != nil {
		t.Fatalf("reimport failed: %v", err)
	}
	now, err := os.Stat(file)
	check(t, err)
	if !os.SameFile(old, now) {
		t.Fatal("equivalent import rewrote workspace")
	}
}
