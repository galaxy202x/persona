package localext

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func writeSkillFixture(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nname: demo\ndescription: Demo\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAgySkillRootsEmptyCwdSkipsWorkspace(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	dataRoot := filepath.Join(tmp, "agy-data")
	procCwd := filepath.Join(tmp, "daemon-cwd")
	if err := os.MkdirAll(filepath.Join(procCwd, ".agents", "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(procCwd)

	roots := AgySkillRoots("", home, dataRoot)
	for _, r := range roots {
		if strings.HasPrefix(r.Source, "project") || !filepath.IsAbs(r.Path) {
			t.Fatalf("empty cwd leaked workspace/relative root: %+v (all=%+v)", r, roots)
		}
	}
	wantPaths := []string{
		filepath.Join(home, ".agents", "skills"),
		filepath.Join(home, ".gemini", "config", "skills"),
		filepath.Join(dataRoot, "builtin", "skills"),
	}
	if len(roots) != len(wantPaths) {
		t.Fatalf("AgySkillRoots(\"\", home, dataRoot) = %+v, want %d roots", roots, len(wantPaths))
	}
	for i, want := range wantPaths {
		if roots[i].Path != want {
			t.Fatalf("roots[%d].Path = %q, want %q", i, roots[i].Path, want)
		}
	}
}

func TestCodexSkillEntriesEmptyCwdAndHomeRoot(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	homeSkill := filepath.Join(home, "direct-skill", "SKILL.md")
	nestedSkill := filepath.Join(home, ".agents", "skills", "nested-skill", "SKILL.md")
	writeSkillFixture(t, homeSkill)
	writeSkillFixture(t, nestedSkill)

	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outsideSkill := filepath.Join(outside, "ext-skill", "SKILL.md")
	writeSkillFixture(t, outsideSkill)

	var emptyDataOut CodexSkillList
	if err := json.Unmarshal([]byte(`{"data":[{"cwd":"","skills":[],"errors":[]}]}`), &emptyDataOut); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CodexSkillEntries("", home, emptyDataOut); err == nil {
		t.Fatal("CodexSkillEntries matched empty cwd against empty data.Cwd")
	}
	if _, _, err := CodexSkillEntries(".", home, emptyDataOut); err == nil {
		t.Fatal("CodexSkillEntries matched cwd=\".\" against empty data.Cwd")
	}

	var dotDataOut CodexSkillList
	if err := json.Unmarshal([]byte(`{"data":[{"cwd":".","skills":[],"errors":[]}]}`), &dotDataOut); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CodexSkillEntries("", home, dotDataOut); err == nil {
		t.Fatal("CodexSkillEntries matched empty cwd against data.Cwd=\".\"")
	}

	cwd := filepath.Join(home, "work")
	raw, err := json.Marshal(map[string]any{
		"data": []any{
			map[string]any{
				"cwd": cwd,
				"skills": []any{
					map[string]any{"name": "direct-skill", "description": "Direct", "path": homeSkill, "scope": "user", "enabled": true},
					map[string]any{"name": "nested-skill", "description": "Nested", "path": nestedSkill, "scope": "user", "enabled": true},
					map[string]any{"name": "ext-skill", "description": "Outside", "path": outsideSkill, "scope": "system", "enabled": true},
				},
				"errors": []any{},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var out CodexSkillList
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}

	entries, complete, err := CodexSkillEntries(cwd, home, out)
	if err != nil || !complete || len(entries) != 3 {
		t.Fatalf("CodexSkillEntries = (%+v, complete=%v, err=%v)", entries, complete, err)
	}
	if entries[0].Source != "user · ~" {
		t.Fatalf("home-root skill source = %q, want %q", entries[0].Source, "user · ~")
	}
	if entries[1].Source != "user · ~/.agents/skills" {
		t.Fatalf("nested home skill source = %q, want %q", entries[1].Source, "user · ~/.agents/skills")
	}
	if entries[2].Source != "system · "+outside {
		t.Fatalf("outside skill source = %q, want %q", entries[2].Source, "system · "+outside)
	}

	entriesNoHome, complete, err := CodexSkillEntries(cwd, "", out)
	if err != nil || !complete || len(entriesNoHome) != 3 {
		t.Fatalf("CodexSkillEntries(no home) = (%+v, complete=%v, err=%v)", entriesNoHome, complete, err)
	}
	if entriesNoHome[0].Source != "user · "+home {
		t.Fatalf("no-home skill source = %q, want %q", entriesNoHome[0].Source, "user · "+home)
	}
}

func TestQueryCodexSkillsEmptyCwdSkipsRelativeExtraRoot(t *testing.T) {
	procCwd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(procCwd, ".claude", "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(procCwd)

	var stdin bytes.Buffer
	stdout := strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"result":{}}` + "\n" +
			`{"jsonrpc":"2.0","id":3,"result":{"data":[]}}` + "\n",
	)
	var out CodexSkillList
	if err := QueryCodexSkills(&stdin, stdout, "", map[string]any{"cwds": []string{}}, &out); err != nil {
		t.Fatalf("QueryCodexSkills(empty cwd) error: %v", err)
	}
	if strings.Contains(stdin.String(), "skills/extraRoots/set") {
		t.Fatalf("empty cwd probed process CWD extraRoots: %s", stdin.String())
	}

	// Non-empty cwd containing .claude/skills still registers extraRoots.
	var stdin2 bytes.Buffer
	stdout2 := strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"result":{}}` + "\n" +
			`{"jsonrpc":"2.0","id":2,"result":{}}` + "\n" +
			`{"jsonrpc":"2.0","id":3,"result":{"data":[]}}` + "\n",
	)
	if err := QueryCodexSkills(&stdin2, stdout2, procCwd, map[string]any{"cwds": []string{procCwd}}, &out); err != nil {
		t.Fatalf("QueryCodexSkills(valid cwd) error: %v", err)
	}
	if !strings.Contains(stdin2.String(), "skills/extraRoots/set") {
		t.Fatalf("valid cwd did not register extraRoots: %s", stdin2.String())
	}
}

func TestSkillDiscoveryPathProperties(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	outside := filepath.Join(base, "outside")
	dataRoot := filepath.Join(base, "agy-data")

	rapid.Check(t, func(rt *rapid.T) {
		depth := rapid.IntRange(0, 3).Draw(rt, "depth")
		inHome := rapid.Bool().Draw(rt, "inHome")
		useHome := rapid.Bool().Draw(rt, "useHome")
		name := rapid.StringMatching(`[a-z][a-z0-9-]{0,8}`).Draw(rt, "name")

		root := outside
		if inHome {
			root = home
		}
		segs := make([]string, depth)
		for i := range depth {
			segs[i] = rapid.StringMatching(`[a-z][a-z0-9]{0,5}`).Draw(rt, "seg")
		}
		skillRoot := filepath.Join(append([]string{root}, segs...)...)
		skillFile := filepath.Join(skillRoot, name, "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(skillFile), 0o700); err != nil {
			rt.Fatal(err)
		}
		if err := os.WriteFile(skillFile, []byte("# skill\n"), 0o600); err != nil {
			rt.Fatal(err)
		}

		// Empty cwd never emits project or relative roots.
		emptyRoots := AgySkillRoots("", home, dataRoot)
		for _, r := range emptyRoots {
			if strings.HasPrefix(r.Source, "project") || !filepath.IsAbs(r.Path) {
				rt.Fatalf("empty cwd emitted %+v", r)
			}
		}

		homeArg := ""
		if useHome {
			homeArg = home
		}
		cwd := filepath.Join(base, "workspace")
		raw, err := json.Marshal(map[string]any{
			"data": []any{
				map[string]any{
					"cwd": cwd,
					"skills": []any{
						map[string]any{"name": name, "description": "desc", "path": skillFile, "scope": "user", "enabled": true},
					},
					"errors": []any{},
				},
			},
		})
		if err != nil {
			rt.Fatal(err)
		}
		var out CodexSkillList
		if err := json.Unmarshal(raw, &out); err != nil {
			rt.Fatal(err)
		}
		entries, complete, err := CodexSkillEntries(cwd, homeArg, out)
		if err != nil || !complete || len(entries) != 1 {
			rt.Fatalf("CodexSkillEntries failed: entries=%+v complete=%v err=%v", entries, complete, err)
		}
		src := entries[0].Source
		if strings.HasSuffix(src, "~/.") || strings.Contains(src, "~/..") {
			rt.Fatalf("malformed home-relative source %q", src)
		}
		if useHome && inHome {
			want := "user · ~"
			if depth > 0 {
				want = "user · ~/" + strings.Join(segs, "/")
			}
			if src != want {
				rt.Fatalf("source = %q, want %q", src, want)
			}
		} else if src != "user · "+skillRoot {
			rt.Fatalf("source = %q, want %q", src, "user · "+skillRoot)
		}
	})
}
