package projecttodo

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// The notes HMAC key comes from its own 0600 file. Anything else (missing, group/world readable, a symlink, a
// directory, too short) leaves the key unset, and the commands that need it keep failing closed.
func TestNotesKeyFile(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.key")
	write := func(p string, b []byte, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	key := []byte("fictitious-isolated-notes-key-0123456789")
	write(good, key, 0o600)
	loose := filepath.Join(dir, "loose.key")
	write(loose, key, 0o640)
	short := filepath.Join(dir, "short.key")
	write(short, []byte("too-short"), 0o600)
	link := filepath.Join(dir, "link.key")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path, why string
	}{{filepath.Join(dir, "absent.key"), "missing"}, {loose, "permissions"}, {short, "length"}, {link, "symlink"}, {dir, "not_file"}} {
		if k, why := readNotesKey(c.path); k != nil || why != c.why {
			t.Fatalf("%s: key %v, why %q (want %q)", c.path, k != nil, why, c.why)
		}
	}
	if k, why := readNotesKey(good); string(k) != string(key) || why != "" {
		t.Fatalf("good key: %q %q", k, why)
	}
	if p := notesKeyPath("assistant"); filepath.Base(p) != "project-todo-notes.key" || filepath.Base(filepath.Dir(p)) != "assistant" {
		t.Fatalf("default path %s", p)
	}
	t.Setenv(NotesKeyEnv, good)
	if p := notesKeyPath("assistant"); p != good {
		t.Fatalf("env path %s", p)
	}
}

// Without an injected key, an admin command loads the 0600 file on first use: verify stops failing with
// notes_hmac_key_missing once the file is valid, with no restart.
func TestNotesKeyLoadedOnAdminUse(t *testing.T) {
	_, mux, d := adminEnv(t)
	d.SetProjectTodoNotesKey(nil)
	p := filepath.Join(t.TempDir(), "notes.key")
	t.Setenv(NotesKeyEnv, p)
	code, out := adminDo(t, mux, "full", "POST", "", map[string]any{"project": "proj-key", "namespace": "ns-key"})
	if code != http.StatusOK {
		t.Fatalf("scope-create: %d %v", code, out)
	}
	sc := out["scope_id"].(string)
	verify := func() (int, map[string]any) {
		return adminDo(t, mux, "full", "POST", "/"+sc+"/verify", map[string]any{"ledger": map[string]any{}, "seal": testSeal(nil, 0)})
	}
	if code, out := verify(); code != 503 || dig(out, "error", "code") != "notes_hmac_key_missing" {
		t.Fatalf("no file: %d %v", code, out)
	}
	if err := os.WriteFile(p, []byte("fictitious-isolated-notes-key-0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := verify(); code != 503 || dig(out, "error", "code") != "notes_hmac_key_missing" {
		t.Fatalf("0644 file accepted: %d %v", code, out)
	}
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out := verify(); dig(out, "error", "code") == "notes_hmac_key_missing" {
		t.Fatalf("0600 file not loaded: %d %v", code, out)
	}
	if !d.ProjectTodoNotesKeyLoaded() {
		t.Fatal("key not loaded")
	}
}
