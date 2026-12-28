package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestGitConfigBlocksGrepFallbackToNoIndex(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("API_KEY=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, ".env"), []byte("OUTSIDE_KEY=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	blocked := []string{
		`git -c grep.fallbackToNoIndex=true grep API_KEY`,
		`git -c grep.fallbacktonoindex=1 grep API_KEY`,
		`git -cgrep.fallbackToNoIndex=yes grep .`,
		`git -C ` + outside + ` -c grep.fallbackToNoIndex=true grep .`,
		`git -c GREP.FALLBACKTONOINDEX=true status`,
	}
	for _, cmd := range blocked {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, ws) {
			t.Errorf("Safe(%q) = true, want false (grep.fallbackToNoIndex bypasses --no-index/--untracked guard)", cmd)
		}
		if res := EvaluateForDispatch(raw, ws, nil); res.Allowed {
			t.Errorf("EvaluateForDispatch(%q) allowed, want denied (got %+v)", cmd, res)
		}
	}

	// Safe grep display config options remain allowed.
	for _, cmd := range []string{
		`git -c grep.lineNumber=true grep foo`,
		`git -c grep.extendedRegexp=true grep foo`,
		`git -c grep.threads=2 grep foo`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, ws) {
			t.Errorf("Safe(%q) = false, want true", cmd)
		}
		if res := EvaluateForDispatch(raw, ws, nil); !res.Allowed {
			t.Errorf("EvaluateForDispatch(%q) denied, want allowed (got %+v)", cmd, res)
		}
	}
}

func TestRapidGitConfigFlagRejectsFallbackToNoIndex(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		rawKey := "grep.fallbackToNoIndex"
		var b strings.Builder
		for i := range len(rawKey) {
			ch := rawKey[i]
			if ch >= 'a' && ch <= 'z' && rapid.Bool().Draw(t, "upper") {
				ch -= 'a' - 'A'
			}
			b.WriteByte(ch)
		}
		padLeft := strings.Repeat(" ", rapid.IntRange(0, 2).Draw(t, "padL"))
		padRight := strings.Repeat(" ", rapid.IntRange(0, 2).Draw(t, "padR"))
		val := rapid.SampledFrom([]string{"true", "false", "1", "0", "yes", "no", "on", "off", ""}).Draw(t, "val")
		kv := padLeft + b.String() + padRight + "=" + val
		if safeReadonlyGitConfigFlag(kv) {
			t.Fatalf("safeReadonlyGitConfigFlag(%q) = true, want false", kv)
		}
	})
}
