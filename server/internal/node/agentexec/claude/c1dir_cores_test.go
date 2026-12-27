package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestC1EnvVarRe(t *testing.T) {
	re := EnvVarRe("ANTHROPIC_MODEL")
	if got := re.FindStringSubmatch("X=1\x00ANTHROPIC_MODEL=claude-x\x00Y=2"); len(got) != 2 || got[1] != "claude-x" {
		t.Fatalf("NUL-separated match = %v", got)
	}
	if got := re.FindStringSubmatch("ANTHROPIC_MODEL=claude-x OTHER=z"); len(got) != 2 || got[1] != "claude-x" {
		t.Fatalf("space-separated match = %v", got)
	}
}

func TestC1GlobLiteralLast(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "abc")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "sess.jsonl"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got := GlobLiteralLast(filepath.Join(root, "projects", "*", "sess.jsonl"))
	want := []string{filepath.Join(proj, "sess.jsonl")}
	if len(got) != 1 || got[0] != want[0] {
		t.Fatalf("GlobLiteralLast = %v, want %v", got, want)
	}
	// A metacharacter in the final element falls back to filepath.Glob.
	if got := GlobLiteralLast(filepath.Join(root, "projects", "*", "sess*.jsonl")); len(got) != 1 {
		t.Fatalf("metacharacter tail should still match, got %v", got)
	}
}

func TestC1DirBlocked(t *testing.T) {
	home := t.TempDir()
	expand := func(s string) string {
		if s == "~" {
			return home
		}
		if len(s) > 1 && s[0] == '~' && s[1] == '/' {
			return filepath.Join(home, s[2:])
		}
		return s
	}
	def := filepath.Join(home, ".claude")
	bot := filepath.Join(home, ".automation", "claude-a")
	patterns := []string{"~/.automation/*"}
	if !DirBlocked(bot, "", def, "", home, home, patterns, expand) {
		t.Fatal("~/.automation/* should block the bot config dir")
	}
	if DirBlocked(def, "", def, "", home, home, []string{"~/.claude"}, expand) {
		t.Fatal("default dir must never be blocked even by a matching pattern")
	}
	if DirBlocked(bot, "", def, "", home, home, nil, expand) {
		t.Fatal("no patterns means not blocked")
	}
	if !dirHasParentLexical(`C:\Users\alice\..\bob`) || !dirHasParentLexical(`..\bob`) || dirHasParentLexical(`C:\Users\alice\b..c`) {
		t.Fatal("dirHasParentLexical backslash mismatch")
	}
}

func TestC1AutomaticOnlySources(t *testing.T) {
	if !AutomaticOnlySources(map[string]bool{"found": true, "known": true}, true) {
		t.Fatal("found+known with explicit known is automatic-only")
	}
	if AutomaticOnlySources(map[string]bool{"known": true}, false) {
		t.Fatal("mixed older-hub known list must not be automatic-only")
	}
	if AutomaticOnlySources(map[string]bool{"found": true, "profile": true}, true) {
		t.Fatal("a profile source makes the root ambiguous")
	}
}

func TestC1JSONNamesAndSettled(t *testing.T) {
	got := jsonNames([]string{"b.json", "a.txt", "a.json", "c.JSON"})
	if len(got) != 2 || got[0] != "a.json" || got[1] != "b.json" {
		t.Fatalf("jsonNames = %v", got)
	}
	now := time.Now()
	if listingSettled(now.Add(-time.Hour), now) != true {
		t.Fatal("old listing is settled")
	}
	if listingSettled(now, now) != false {
		t.Fatal("listing at now is racy")
	}
}

func TestC1SessionFileCacheable(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.json")
	if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if !sessionFileCacheable(st, info) {
		t.Fatal("matching handle identity is cacheable")
	}
	if sessionFileCacheable(st, nil) {
		t.Fatal("missing handle identity is not cacheable")
	}
}

func TestC1SettingMapValue(t *testing.T) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(`{"model":"m","env":{"ANTHROPIC_MODEL":"claude-x"}}`), &raw); err != nil {
		t.Fatal(err)
	}
	if rawSettingValue(raw, "model") != "m" {
		t.Fatal("flat key")
	}
	if rawSettingValue(raw, "env.ANTHROPIC_MODEL") != "claude-x" {
		t.Fatal("dotted key")
	}
	if rawSettingValue(raw, "env.MISSING") != nil {
		t.Fatal("missing nested key is nil")
	}
	if rawSettingValue(raw, "missing") != nil {
		t.Fatal("missing flat key is nil")
	}
}

func TestC1ReadSettingsRawMissingAndNull(t *testing.T) {
	m, err := ReadSettingsRaw(filepath.Join(t.TempDir(), "absent.json"))
	if err != nil || m == nil || len(m) != 0 {
		t.Fatalf("missing file = %v, %v; want empty non-nil map", m, err)
	}
	p := filepath.Join(t.TempDir(), "null.json")
	if err := os.WriteFile(p, []byte("null"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err = ReadSettingsRaw(p)
	if err != nil || m != nil {
		t.Fatalf("null document = %v, %v; want nil map", m, err)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSettingsRaw(bad); err == nil {
		t.Fatal("invalid JSON must error")
	}

	bomObj := filepath.Join(t.TempDir(), "bom.json")
	if err := os.WriteFile(bomObj, []byte("\xef\xbb\xbf{\"language\":\"en\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if m, err = ReadSettingsRaw(bomObj); err != nil || string(m["language"]) != `"en"` {
		t.Fatalf("BOM object = %v, %v; want language=\"en\"", m, err)
	}

	for name, content := range map[string]string{
		"whitespace":     "  \r\n\t ",
		"bom_only":       "\xef\xbb\xbf",
		"bom_whitespace": "\xef\xbb\xbf \r\n",
	} {
		p := filepath.Join(t.TempDir(), name+".json")
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if m, err = ReadSettingsRaw(p); err != nil || m == nil || len(m) != 0 {
			t.Fatalf("%s = %v, %v; want empty non-nil map", name, m, err)
		}
	}

	bomNull := filepath.Join(t.TempDir(), "bom-null.json")
	if err := os.WriteFile(bomNull, []byte("\xef\xbb\xbf null \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if m, err = ReadSettingsRaw(bomNull); err != nil || m != nil {
		t.Fatalf("BOM null = %v, %v; want nil map", m, err)
	}
}

func TestC1CompactionElapsed(t *testing.T) {
	now := time.Unix(1000, 0)
	if got := CompactionElapsedSeconds(now, now.Add(-500*time.Millisecond), 10); got != 1 {
		t.Fatalf("sub-second age = %d, want 1", got)
	}
	if got := CompactionElapsedSeconds(now, now.Add(-25*time.Second), 10); got != 20 {
		t.Fatalf("25s/10 = %d, want 20", got)
	}
}

func TestC1IsLauncher(t *testing.T) {
	if (psProcEnv{}).IsLauncher() {
		t.Fatal("empty env is not a launcher")
	}
	if !(psProcEnv{Model: "x"}).IsLauncher() {
		t.Fatal("model evidence marks a launcher")
	}
	if !(psProcEnv{Vertex: true}).IsLauncher() {
		t.Fatal("vertex evidence marks a launcher")
	}
}
