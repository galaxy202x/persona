package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// permGuardFindRepoRoot walks up from the test working directory (the
// tools/httpguard package directory) until it finds the repository root. It
// deliberately uses os.Getwd instead of runtime.Caller so the test stays green
// under -trimpath.
func permGuardFindRepoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "extensions")); err == nil {
			if _, err := os.Stat(filepath.Join(dir, "tools", "httpguard")); err == nil {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatalf("could not locate repository root from %q", wd)
	return ""
}

// TestPermGuardExtensionsNoNewInsecureFilePerm scans the real extensions/
// tree and enforces the shrink-only baseline. Set
// UPDATE_PERMGUARD_BASELINE=1 to regenerate it.
func TestPermGuardExtensionsNoNewInsecureFilePerm(t *testing.T) {
	repoRoot := permGuardFindRepoRoot(t)
	findings, checked, err := ScanPermGuardExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ScanPermGuardExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	var baseline Baseline
	if os.Getenv("UPDATE_PERMGUARD_BASELINE") == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: permGuardBaselineDescription, Files: actual}
		if prev, ok := permGuardLoadBaselineAtBase(t, repoRoot); ok {
			for file, got := range actual {
				if got > prev.Files[file] {
					t.Fatalf("refusing to raise baseline for %s (%d -> %d)", file, prev.Files[file], got)
				}
			}
			baseline.Description = prev.Description
		}
		raw, err := json.MarshalIndent(baseline, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(PermGuardBaselineFilename, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(PermGuardBaselineFilename)
		if err != nil {
			t.Fatalf("LoadBaseline: %v", err)
		}
	}

	t.Logf("checked %d non-test Go files under extensions/: %d insecure permission finding(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	if prev, ok := permGuardLoadBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}
	for _, problem := range permGuardEvaluateBaseline(findings, baseline.Files) {
		t.Error(problem)
	}
}

// permGuardLoadBaselineAtBase reads the baseline as it exists at a base ref.
// CI_BASE_SHA is preferred; the local upstream/main remote-tracking ref is a
// fallback for local runs. A missing file means this is the introducing PR.
func permGuardLoadBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	var refs []string
	if sha := strings.TrimSpace(os.Getenv("CI_BASE_SHA")); sha != "" {
		refs = append(refs, sha)
	}
	if ref := strings.TrimSpace(os.Getenv("BASE_REF")); ref != "" {
		refs = append(refs, ref)
	}
	refs = append(refs, "upstream/main", "origin/main")

	rel := "tools/httpguard/" + PermGuardBaselineFilename
	for _, ref := range refs {
		out, err := exec.Command("git", "-C", repoRoot, "show", ref+":"+rel).Output()
		if err != nil {
			continue
		}
		var b Baseline
		if err := json.Unmarshal(out, &b); err != nil {
			t.Fatalf("parse base baseline at %s: %v", ref, err)
		}
		if b.Files == nil {
			b.Files = map[string]int{}
		}
		return b, true
	}
	return Baseline{}, false
}

func permGuardScanSource(t *testing.T, src string) []Finding {
	t.Helper()
	findings, err := ScanPermGuardFile("extensions/planted/example.go", []byte(src))
	if err != nil {
		t.Fatalf("ScanPermGuardFile: %v\nsrc:\n%s", err, src)
	}
	return findings
}

func permGuardCountKinds(findings []Finding) map[FindingKind]int {
	counts := map[FindingKind]int{}
	for _, f := range findings {
		counts[f.Kind]++
	}
	return counts
}

func TestPermGuardDetectsWorldWritable(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "default os.WriteFile octal 0666",
			src: `package p
import "os"
func f() { _ = os.WriteFile("data.txt", nil, 0666) }
`,
		},
		{
			name: "MkdirAll 0777",
			src: `package p
import "os"
func f() { _ = os.MkdirAll("data", 0777) }
`,
		},
		{
			name: "OpenFile O_CREATE decimal mode",
			src: `package p
import "os"
func f() { _, _ = os.OpenFile("data.txt", os.O_CREATE|os.O_WRONLY, 438) }
`,
		},
		{
			name: "Chmod hex 0x1B6",
			src: `package p
import "os"
func f() { _ = os.Chmod("data.txt", 0x1B6) }
`,
		},
		{
			name: "custom os alias",
			src: `package p
import osalias "os"
func f() { _ = osalias.WriteFile("data.txt", nil, 0666) }
`,
		},
		{
			name: "dot import os",
			src: `package p
import . "os"
func f() { _ = WriteFile("data.txt", nil, 0666) }
`,
		},
		{
			name: "pluginkit default import",
			src: `package p
import "github.com/nwverse/persona-extensions/pluginkit"
func f() { _ = pluginkit.WriteFileAtomic("data.txt", nil, 0666) }
`,
		},
		{
			name: "pluginkit custom alias",
			src: `package p
import pk "github.com/nwverse/persona-extensions/pluginkit"
func f() { _ = pk.WriteFileAtomic("data.txt", nil, 0777) }
`,
		},
		{
			name: "pluginkit dot import",
			src: `package p
import . "github.com/nwverse/persona-extensions/pluginkit"
func f() { _ = WriteFileAtomic("data.txt", nil, 0662) }
`,
		},
		{
			name: "os.FileMode wrapper with bitwise or",
			src: `package p
import "os"
func f() { _ = os.WriteFile("data.txt", nil, os.FileMode(0o600|0o002)) }
`,
		},
		{
			name: "same-file const mode",
			src: `package p
import "os"
const sharedMode = 0o666
func f() { _ = os.WriteFile("data.txt", nil, sharedMode) }
`,
		},
		{
			name: "typed FileMode const",
			src: `package p
import "os"
const sharedMode os.FileMode = 0o777
func f() { _ = os.Chmod("data.txt", sharedMode) }
`,
		},
		{
			name: "unknown flags but explicit nonzero mode",
			src: `package p
import "os"
func unknownFlags() int { return 0 }
func f() { _, _ = os.OpenFile("data.txt", unknownFlags(), 0666) }
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := permGuardScanSource(t, tc.src)
			counts := permGuardCountKinds(findings)
			if counts[PermGuardKindWorldWritable] != 1 {
				t.Fatalf("want exactly 1 world-writable finding, got %v", findings)
			}
		})
	}
}

func TestPermGuardDetectsSensitiveGroupOther(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "token json 0644",
			src: `package p
import "os"
func f() { _ = os.WriteFile("tokens.json", nil, 0o644) }
`,
		},
		{
			name: "auth token path 0640",
			src: `package p
import "os"
func f() { _ = os.WriteFile("config/auth_token", nil, 0o640) }
`,
		},
		{
			name: "pem key 0644",
			src: `package p
import "os"
func f() { _ = os.WriteFile("server.pem", nil, 0644) }
`,
		},
		{
			name: "sqlite db 0664",
			src: `package p
import "os"
func f() { _ = os.WriteFile("app.sqlite3", nil, 0o664) }
`,
		},
		{
			name: "state.json",
			src: `package p
import "os"
func f() { _ = os.WriteFile("state.json", nil, 0o644) }
`,
		},
		{
			name: "cookie file via Chmod",
			src: `package p
import "os"
func f() { _ = os.Chmod("session_cookie.txt", 0o644) }
`,
		},
		{
			name: "password via MkdirAll not applicable; WriteFile passwd",
			src: `package p
import "os"
func f() { _ = os.WriteFile("passwd", nil, 0o644) }
`,
		},
		{
			name: "api_key compound",
			src: `package p
import "os"
func f() { _ = os.WriteFile("api_key.json", nil, 0o644) }
`,
		},
		{
			name: "camelCase secretPath field",
			src: `package p
import "os"
func f(cfg struct{ secretPath string }) {
	_ = os.WriteFile(cfg.secretPath, nil, 0644)
}
`,
		},
		{
			name: "same-function path variable built with Join",
			src: `package p
import (
	"os"
	"path/filepath"
)
func f(dir string) {
	p := filepath.Join(dir, "oauth_token.json")
	_ = os.WriteFile(p, nil, 0644)
}
`,
		},
		{
			name: "bitwise const mode",
			src: `package p
import "os"
const m = 0o600 | 0o044
func f() { _ = os.WriteFile("secret.json", nil, m) }
`,
		},
		{
			name: "fs.FileMode wrapper",
			src: `package p
import (
	"os"
	"io/fs"
)
func f() { _ = os.WriteFile("key.pem", nil, fs.FileMode(0644)) }
`,
		},
		{
			name: "OpenFile with O_CREATE",
			src: `package p
import "os"
func f() { _, _ = os.OpenFile("session.db", os.O_CREATE|os.O_RDWR, 0644) }
`,
		},
		{
			name: "pluginkit atomic store.json",
			src: `package p
import "github.com/nwverse/persona-extensions/pluginkit"
func f() { _ = pluginkit.WriteFileAtomic("store.json", nil, 0644) }
`,
		},
		{
			name: "sensitive directory MkdirAll 0755",
			src: `package p
import "os"
func f() { _ = os.MkdirAll("/home/u/.config/credentials", 0755) }
`,
		},
		{
			name: "decimal literal mode",
			src: `package p
import "os"
func f() { _ = os.WriteFile("token", nil, 420) }
`,
		},
		{
			name: "private_key compound",
			src: `package p
import "os"
func f() { _ = os.WriteFile("private_key", nil, 0644) }
`,
		},
		{
			name: "privkey segment",
			src: `package p
import "os"
func f() { _ = os.WriteFile("oauth.privkey", nil, 0644) }
`,
		},
		{
			name: "state.json inside filepath.Join",
			src: `package p
import (
	"os"
	"path/filepath"
)
func f(dir string) {
	p := filepath.Join(dir, "state.json")
	_ = os.WriteFile(p, nil, 0o644)
}
`,
		},
		{
			name: "store.json inside filepath.Join",
			src: `package p
import (
	"os"
	"path/filepath"
)
func f(dir string) {
	_ = os.WriteFile(filepath.Join(dir, "store.json"), nil, 0644)
}
`,
		},
		{
			name: "token.json under cache dir still flagged",
			src: `package p
import (
	"os"
	"path/filepath"
)
func f(cacheDir string) {
	p := filepath.Join(cacheDir, "token.json")
	_ = os.WriteFile(p, nil, 0644)
}
`,
		},
		{
			name: "token report under export dir still flagged",
			src: `package p
import (
	"os"
	"path/filepath"
)
func f() {
	_ = os.WriteFile(filepath.Join("exports", "token-report.json"), nil, 0644)
}
`,
		},
		{
			name: "function-local const mode evaluated",
			src: `package p
import "os"
func f() {
	const mode = 0o644
	_ = os.WriteFile("token.json", nil, mode)
}
`,
		},
		{
			name: "package-level O_CREATE flags const",
			src: `package p
import "os"
const flags = os.O_CREATE | os.O_WRONLY
func f() { _, _ = os.OpenFile("session.db", flags, 0644) }
`,
		},
		{
			name: "aliased io/fs FileMode wrapper",
			src: `package p
import (
	"os"
	fsmode "io/fs"
)
func f() { _ = os.WriteFile("key.pem", nil, fsmode.FileMode(0644)) }
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := permGuardScanSource(t, tc.src)
			counts := permGuardCountKinds(findings)
			if counts[PermGuardKindSensitiveFile] != 1 {
				t.Fatalf("want exactly 1 sensitive finding, got %v", findings)
			}
			if counts[PermGuardKindWorldWritable] != 0 {
				t.Fatalf("0644-class mode must not be world-writable, got %v", findings)
			}
		})
	}
}

func TestPermGuardSafeModesAndNonSensitivePaths(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "sensitive file 0600",
			src: `package p
import "os"
func f() { _ = os.WriteFile("token.json", nil, 0600) }
`,
		},
		{
			name: "sensitive directory 0700",
			src: `package p
import "os"
func f() { _ = os.MkdirAll("tokens", 0700) }
`,
		},
		{
			name: "ordinary file 0644",
			src: `package p
import "os"
func f() { _ = os.WriteFile("notes.txt", nil, 0644) }
`,
		},
		{
			name: "ordinary report json 0644",
			src: `package p
import "os"
func f() { _ = os.WriteFile("summary.json", nil, 0644) }
`,
		},
		{
			name: "OpenFile O_RDONLY excludes create even with 0666",
			src: `package p
import "os"
func f() { _, _ = os.OpenFile("token.json", os.O_RDONLY, 0666) }
`,
		},
		{
			name: "OpenFile O_RDWR excludes create",
			src: `package p
import "os"
func f() { _, _ = os.OpenFile("token.json", os.O_RDWR, 0644) }
`,
		},
		{
			name: "custom non-os package same method name ignored",
			src: `package p
import "github.com/example/other"
func f(o other.Client) { _ = o.WriteFile("token.json", nil, 0666) }
`,
		},
		{
			name: "non-os ModePerm selector is not a known mode",
			src: `package p
import (
	"os"
	"github.com/example/other"
)
func f() { _ = os.WriteFile("token.json", nil, other.ModePerm) }
`,
		},
		{
			name: "non-os FileMode wrapper is not evaluated",
			src: `package p
import (
	"os"
	"github.com/example/other"
)
func f() { _ = os.WriteFile("token.json", nil, other.FileMode(0666)) }
`,
		},
		{
			name: "non-os O_RDONLY selector is not an os flag",
			src: `package p
import (
	"os"
	"github.com/example/other"
)
func f() { _, _ = os.OpenFile("token.json", other.O_RDONLY, 0644) }
`,
		},
		{
			name: "unresolvable mode is not reported",
			src: `package p
import "os"
func dynamic() os.FileMode { return 0 }
func f() { _ = os.WriteFile("token.json", nil, dynamic()) }
`,
		},
		{
			name: "README with keyword in body path",
			src: `package p
import "os"
func f() { _ = os.WriteFile("docs/token-guide.md", nil, 0644) }
`,
		},
		{
			name: "SKILL.md ignored",
			src: `package p
import "os"
func f() { _ = os.WriteFile("SKILL.md", nil, 0644) }
`,
		},
		{
			name: "icon asset ignored",
			src: `package p
import "os"
func f() { _ = os.WriteFile("assets/token-icon.svg", nil, 0644) }
`,
		},
		{
			name: "ordinary test fixture name ignored at file level",
			src: `package p
import "os"
func f() { _ = os.WriteFile("testdata/notes.json", nil, 0644) }
`,
		},
		{
			name: "exported report without sensitive name ignored",
			src: `package p
import "os"
func f() { _ = os.WriteFile("exports/usage-report.json", nil, 0644) }
`,
		},
		{
			name: "worktree cache key directory not a credential",
			src: `package p
import (
	"os"
	"path/filepath"
)
func f(dir, pathKey string) { _ = os.MkdirAll(filepath.Join(dir, pathKey), 0755) }
`,
		},
		{
			name: "generic key variable name is not high-confidence",
			src: `package p
import "os"
func f(keyPath string) { _ = os.WriteFile(keyPath, nil, 0644) }
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := permGuardScanSource(t, tc.src)
			if len(findings) != 0 {
				t.Fatalf("want 0 findings, got %v", findings)
			}
		})
	}
}

func TestPermGuardWorldWritableStillFiresForPublicArtifacts(t *testing.T) {
	src := `package p
import "os"
func f() { _ = os.WriteFile("README.md", nil, 0666) }
`
	findings := permGuardScanSource(t, src)
	counts := permGuardCountKinds(findings)
	if counts[PermGuardKindWorldWritable] != 1 {
		t.Fatalf("world-writable must not be suppressed by public-artifact path, got %v", findings)
	}
	if counts[PermGuardKindSensitiveFile] != 0 {
		t.Fatalf("README must not be sensitive, got %v", findings)
	}
}

func TestPermGuardCrossFilePackageConstAndTreeSkip(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "extensions", "demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// const defined in a sibling file of the same package.
	if err := os.WriteFile(filepath.Join(dir, "consts.go"), []byte(`package demo
import "os"
const sharedMode os.FileMode = 0o644
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "store.go"), []byte(`package demo
import "os"
func write() { _ = os.WriteFile("token.json", nil, sharedMode) }
`), 0o644); err != nil {
		t.Fatal(err)
	}
	// test file and testdata must be skipped.
	if err := os.WriteFile(filepath.Join(dir, "store_test.go"), []byte(`package demo
import "os"
func t() { _ = os.WriteFile("token.json", nil, 0666) }
`), 0o644); err != nil {
		t.Fatal(err)
	}
	testdata := filepath.Join(dir, "testdata")
	if err := os.MkdirAll(testdata, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(testdata, "x.go"), []byte(`package testdata
import "os"
func f() { _ = os.WriteFile("token.json", nil, 0666) }
`), 0o644); err != nil {
		t.Fatal(err)
	}

	findings, checked, err := ScanPermGuardExtensionsDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if checked != 2 {
		t.Fatalf("checked = %d, want 2 non-test Go files (test and testdata skipped)", checked)
	}
	if len(findings) != 1 {
		t.Fatalf("want 1 cross-file const finding, got %v", findings)
	}
	if findings[0].Kind != PermGuardKindSensitiveFile {
		t.Fatalf("unexpected kind %q: %v", findings[0].Kind, findings[0])
	}
	if !strings.Contains(findings[0].Detail, "0o644") {
		t.Fatalf("cross-file const sharedMode should evaluate to 0o644: %v", findings[0])
	}
}

func TestPermGuardCrossFileStringConstPath(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "extensions", "secretstore")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "consts.go"), []byte(`package secretstore
import "os"

const tokenFile = "tokens.db"
const mode os.FileMode = 0o644
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "store.go"), []byte(`package secretstore
import "os"

func write() { _ = os.WriteFile(tokenFile, nil, mode) }
`), 0o644); err != nil {
		t.Fatal(err)
	}

	findings, checked, err := ScanPermGuardExtensionsDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if checked != 2 || len(findings) != 1 {
		t.Fatalf("checked=%d findings=%v", checked, findings)
	}
	if findings[0].Kind != PermGuardKindSensitiveFile {
		t.Fatalf("unexpected kind: %v", findings[0])
	}
	if !strings.Contains(findings[0].Detail, "tokens.db") {
		t.Fatalf("cross-file string const path not resolved: %v", findings[0])
	}
}

func TestPermGuardScopeShadowing(t *testing.T) {
	t.Run("parameter shadows risky package const and is not reported", func(t *testing.T) {
		src := `package p
import "os"
const mode = 0o666
func f(mode os.FileMode) { _ = os.WriteFile("notes.txt", nil, mode) }
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("parameter must not resolve to package const 0666: %v", findings)
		}
	})

	t.Run("parameter on sensitive path stays unknown instead of package value", func(t *testing.T) {
		src := `package p
import "os"
const mode = 0o666
func f(mode os.FileMode) { _ = os.WriteFile("token.json", nil, mode) }
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("parameter must not be substituted with package const: %v", findings)
		}
	})

	t.Run("parameter flags shadow package O_CREATE const", func(t *testing.T) {
		src := `package p
import "os"
const flags = os.O_CREATE | os.O_WRONLY
func f(flags int) { _, _ = os.OpenFile("token.json", flags, 0o644) }
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("parameter flags must not inherit package O_CREATE const: %v", findings)
		}
	})

	t.Run("reassigned local with constant risky value is still detected", func(t *testing.T) {
		src := `package p
import "os"
const mode = 0o600
func f() {
	mode := os.FileMode(0o644)
	mode = 0o644
	_ = os.WriteFile("token.json", nil, mode)
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindSensitiveFile] != 1 || counts[PermGuardKindWorldWritable] != 0 {
			t.Fatalf("reassigned local should resolve to its own 0644 value, got %v", findings)
		}
	})

	t.Run("var then risky assignment is detected", func(t *testing.T) {
		src := `package p
import "os"
const mode = 0o600
func f() {
	var mode os.FileMode
	mode = 0o644
	_ = os.WriteFile("token.json", nil, mode)
}
`
		findings := permGuardScanSource(t, src)
		if len(findings) != 1 || findings[0].Kind != PermGuardKindSensitiveFile {
			t.Fatalf("assignment-only local should resolve 0644, got %v", findings)
		}
	})

	t.Run("divergent reassignment stays unknown and never uses package const", func(t *testing.T) {
		src := `package p
import "os"
const mode = 0o666
func f() {
	mode := 0o644
	mode = 0o600
	_ = os.WriteFile("token.json", nil, mode)
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("divergent local must not fall back to package const 0666: %v", findings)
		}
	})

	t.Run("unshadowed package const still resolves", func(t *testing.T) {
		src := `package p
import "os"
const mode = 0o666
func f() { _ = os.WriteFile("notes.txt", nil, mode) }
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("unshadowed package const should resolve, got %v", findings)
		}
	})
}

func TestPermGuardOpaqueBindings(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "parameter assigned inside a branch is not folded",
			src: `package p
import "os"
const mode = 0o666
func f(mode os.FileMode) {
	if mode == 0 {
		mode = 0o666
	}
	_ = os.WriteFile("notes.txt", nil, mode)
}
`,
		},
		{
			name: "parameter compound assignment is opaque",
			src: `package p
import "os"
const mode = 0o666
func f(mode os.FileMode) {
	mode |= 0o006
	_ = os.WriteFile("notes.txt", nil, mode)
}
`,
		},
		{
			name: "receiver name shadows package const and is opaque",
			src: `package p
import "os"
const mode = 0o666
type worker struct{}
func (mode worker) run() { _ = os.WriteFile("notes.txt", nil, mode) }
`,
		},
		{
			name: "range variable is opaque",
			src: `package p
import "os"
const mode = 0o666
func f(modes []os.FileMode) {
	for _, mode := range modes {
		_ = os.WriteFile("notes.txt", nil, mode)
	}
}
`,
		},
		{
			name: "multi-return unpacking target is opaque",
			src: `package p
import "os"
const mode = 0o666
func newMode() (os.FileMode, error) { return 0, nil }
func f() {
	mode, _ := newMode()
	_ = os.WriteFile("notes.txt", nil, mode)
}
`,
		},
		{
			name: "nested closure parameter shadows package const",
			src: `package p
import "os"
const mode = 0o666
func f() {
	g := func(mode os.FileMode) { _ = os.WriteFile("notes.txt", nil, mode) }
	_ = g
}
`,
		},
		{
			name: "nested closure result shadows package const",
			src: `package p
import "os"
const mode = 0o666
func f() {
	g := func() (mode os.FileMode) { return 0 }
	_ = g
}
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if findings := permGuardScanSource(t, tc.src); len(findings) != 0 {
				t.Fatalf("opaque binding must not resolve to a constant: %v", findings)
			}
		})
	}

	// Positive control: a plain local with a constant value is still detected.
	t.Run("plain local constant still folds", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := 0o666
	_ = os.WriteFile("notes.txt", nil, mode)
}
`
		findings := permGuardScanSource(t, src)
		if len(findings) != 1 || findings[0].Kind != PermGuardKindWorldWritable {
			t.Fatalf("plain local constant should still be reported: %v", findings)
		}
	})
}

func TestPermGuardLexicalScopeIsolation(t *testing.T) {
	// A nested function literal must create a derived scope. Its parameters,
	// results and locals never write back to the outer function scope, so an
	// outer use of a same-named package constant is still evaluated.
	t.Run("closure parameter does not mask outer package const", func(t *testing.T) {
		src := `package p
import "os"
const mode = 0o666
func f() {
	_ = func(mode os.FileMode) {}
	_ = os.WriteFile("notes.txt", nil, mode)
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("outer package const 0666 must still be reported, got %v", findings)
		}
	})

	t.Run("sibling closures do not pollute each other", func(t *testing.T) {
		src := `package p
import "os"
const mode = 0o666
func f() {
	g := func(mode os.FileMode) { _ = os.WriteFile("a.txt", nil, mode) }
	h := func(mode os.FileMode) { _ = os.Chmod("b.txt", mode) }
	_ = g
	_ = h
	_ = os.WriteFile("notes.txt", nil, mode)
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("only the outer package-const call should be reported, got %v", findings)
		}
	})

	t.Run("closure body still shadows package const", func(t *testing.T) {
		src := `package p
import "os"
const mode = 0o666
func f() {
	_ = func(mode os.FileMode) { _ = os.WriteFile("notes.txt", nil, mode) }
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("closure parameter must stay unknown inside the closure: %v", findings)
		}
	})

	t.Run("closure assignment does not change outer local", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := os.FileMode(0o600)
	g := func() { mode = 0o666 }
	_ = g
	_ = os.WriteFile("notes.txt", nil, mode)
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("closure scan must not mutate the outer binding: %v", findings)
		}
	})
}

func TestPermGuardAssignmentOrder(t *testing.T) {
	// A sink call before a later assignment must not be folded to the value
	// assigned afterwards.
	t.Run("call before later risky assignment is unknown", func(t *testing.T) {
		src := `package p
import "os"
const mode = 0o666
func f() {
	var mode os.FileMode
	_ = os.WriteFile("notes.txt", nil, mode)
	mode = 0o666
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("call before assignment must not be folded to 0666: %v", findings)
		}
	})

	t.Run("call after risky assignment is reported", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	var mode os.FileMode
	mode = 0o666
	_ = os.WriteFile("notes.txt", nil, mode)
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("call after assignment should resolve 0666, got %v", findings)
		}
	})

	t.Run("branch assignment cannot erase earlier call", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := 0o666
	_ = os.WriteFile("notes.txt", nil, mode)
	if true {
		mode = 0o600
	}
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("call before the branch must still be reported, got %v", findings)
		}
	})

	t.Run("branch assignment invalidates binding after branch", func(t *testing.T) {
		src := `package p
import "os"
func f(cond bool) {
	mode := 0o600
	if cond {
		mode = 0o666
	}
	_ = os.WriteFile("notes.txt", nil, mode)
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("mode after a branch merge must be unknown: %v", findings)
		}
	})

	t.Run("loop assignment invalidates binding after loop", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := 0o600
	for i := 0; i < 1; i++ {
		mode = 0o666
	}
	_ = os.WriteFile("notes.txt", nil, mode)
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("mode after a loop merge must be unknown: %v", findings)
		}
	})
}

func TestPermGuardFlagsAndPermShareCurrentBinding(t *testing.T) {
	t.Run("locally assigned create flags are recognized together with mode", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	var flags int
	flags = os.O_CREATE | os.O_WRONLY
	_, _ = os.OpenFile("notes.txt", flags, 0o666)
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("create flags and 0666 mode must report world-writable, got %v", findings)
		}
	})

	t.Run("locally assigned create flags also enable sensitive rule", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	var flags int
	flags = os.O_CREATE | os.O_RDWR
	_, _ = os.OpenFile("token.json", flags, 0o644)
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindSensitiveFile] != 1 || counts[PermGuardKindWorldWritable] != 0 {
			t.Fatalf("create flags with 0644 on token.json should be sensitive only, got %v", findings)
		}
	})

	t.Run("call before later create-flag assignment sees no create", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	flags := os.O_RDONLY
	_, _ = os.OpenFile("notes.txt", flags, 0o666)
	flags = os.O_CREATE | os.O_WRONLY
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("call at the earlier O_RDONLY point must not see O_CREATE, got %v", findings)
		}
	})

	t.Run("latest known flags replace create flags", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	flags := os.O_CREATE | os.O_WRONLY
	flags = os.O_RDONLY
	_, _ = os.OpenFile("notes.txt", flags, 0o666)
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("O_RDONLY reassignment excludes creation, got %v", findings)
		}
	})
}

func TestPermGuardBindingSnapshot(t *testing.T) {
	// A name copied from another must keep the value seen at copy time even
	// if the source is rebound afterwards.
	t.Run("alias keeps snapshot across later source reassignment", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	a := os.FileMode(0o600)
	b := a
	a = 0o666
	_ = os.WriteFile("notes.txt", nil, b)
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("b must keep its 0600 snapshot, got %v", findings)
		}
	})

	t.Run("self-referential assignment reads previous value", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := 0o600
	mode = mode | 0o066
	_ = os.WriteFile("notes.txt", nil, mode)
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("mode becomes 0666 after self-referential OR, got %v", findings)
		}
	})

	t.Run("path atoms are frozen at assignment", func(t *testing.T) {
		src := `package p
import (
	"os"
	"path/filepath"
)
func f(dir string) {
	p := filepath.Join(dir, "token.json")
	q := p
	p = "notes.txt"
	_ = os.WriteFile(q, nil, 0o644)
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindSensitiveFile] != 1 {
			t.Fatalf("q keeps the token.json snapshot, got %v", findings)
		}
	})
}

func TestPermGuardBranchIsolation(t *testing.T) {
	t.Run("switch case assignment does not leak to sibling case", func(t *testing.T) {
		src := `package p
import "os"
func f(mode os.FileMode) {
	switch mode {
	case 1:
		mode = 0o666
		_ = os.WriteFile("a.txt", nil, mode)
	case 2:
		_ = os.WriteFile("b.txt", nil, mode)
	}
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("only case 1 should report; case 2 sees the unknown parameter, got %v", findings)
		}
	})

	t.Run("type switch case locals do not leak across cases", func(t *testing.T) {
		src := `package p
import "os"
func f(x any) {
	switch x := x.(type) {
	case int:
		mode := os.FileMode(0o666)
		_ = mode
	case string:
		_ = os.WriteFile("notes.txt", nil, mode)
	}
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("case-local mode must not be visible in the sibling case, got %v", findings)
		}
	})

	t.Run("select case assignment does not leak to sibling case", func(t *testing.T) {
		src := `package p
import "os"
func f(ch chan int) {
	mode := os.FileMode(0o600)
	select {
	case <-ch:
		mode = 0o666
		_ = os.WriteFile("a.txt", nil, mode)
	case <-ch:
		_ = os.WriteFile("b.txt", nil, mode)
	}
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("only the assigning select case should report, got %v", findings)
		}
	})

	t.Run("if init binding is visible in else", func(t *testing.T) {
		src := `package p
import "os"
func f(c bool) {
	if m := 0o666; c {
		_ = 0
	} else {
		_ = os.WriteFile("notes.txt", nil, m)
	}
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("else must see the init binding m, got %v", findings)
		}
	})

	t.Run("then assignment does not leak into else", func(t *testing.T) {
		src := `package p
import "os"
func f(c bool) {
	if m := 0o600; c {
		m = 0o666
		_ = os.WriteFile("then.txt", nil, m)
	} else {
		_ = os.WriteFile("else.txt", nil, m)
	}
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("else must keep the init value 0600, only then reports, got %v", findings)
		}
	})

	t.Run("nested control flow invalidates at every layer", func(t *testing.T) {
		src := `package p
import "os"
func f(c1, c2 bool) {
	mode := 0o666
	if c1 {
		if c2 {
			mode = 0o600
		}
		_ = os.WriteFile("inner.txt", nil, mode)
	}
	_ = os.WriteFile("outer.txt", nil, mode)
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("mode must be unknown after both nested merges, got %v", findings)
		}
	})

	t.Run("nested branch assignment still reports inside the branch", func(t *testing.T) {
		src := `package p
import "os"
func f(c1, c2 bool) {
	mode := 0o600
	if c1 {
		if c2 {
			mode = 0o666
			_ = os.WriteFile("notes.txt", nil, mode)
		}
	}
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("call inside the assigning nested branch should report, got %v", findings)
		}
	})
}

func TestPermGuardClosureCaptureByReference(t *testing.T) {
	t.Run("closure write invalidates outer binding and keeps inner flow", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := os.FileMode(0o600)
	g := func() {
		mode = 0o666
		_ = os.WriteFile("inside.txt", nil, mode)
	}
	_ = g
	_ = os.WriteFile("outside.txt", nil, mode)
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("only the in-closure call after its assignment should report, got %v", findings)
		}
	})

	t.Run("closure write makes risky outer binding unknown afterwards", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := 0o666
	g := func() { mode = 0o600 }
	_ = g
	_ = os.WriteFile("outside.txt", nil, mode)
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("outer binding captured and written by a closure must be unknown, got %v", findings)
		}
	})

	t.Run("read-only capture keeps outer value", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := 0o666
	g := func() { _ = mode }
	_ = g
	_ = os.WriteFile("notes.txt", nil, mode)
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("a never-reassigned captured variable keeps its value, got %v", findings)
		}
	})

	t.Run("closure parameter shadows without touching outer binding", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := 0o666
	g := func(mode os.FileMode) { _ = os.WriteFile("a.txt", nil, mode) }
	_ = g
	_ = os.WriteFile("notes.txt", nil, mode)
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("outer mode must still report while closure param stays unknown, got %v", findings)
		}
	})
}

func TestPermGuardShadowedIfInitDoesNotInvalidateOuter(t *testing.T) {
	src := `package p
import "os"
func f(c bool) {
	mode := 0o666
	if mode := 0o600; c {
		mode = 0o644
	}
	_ = os.WriteFile("notes.txt", nil, mode)
}
`
	findings := permGuardScanSource(t, src)
	counts := permGuardCountKinds(findings)
	if counts[PermGuardKindWorldWritable] != 1 {
		t.Fatalf("outer mode must remain 0666 after the shadowing if-init, got %v", findings)
	}
}

func TestPermGuardRangeAssignmentTarget(t *testing.T) {
	t.Run("equals form assigns outer variable and invalidates after loop", func(t *testing.T) {
		src := `package p
import "os"
func f(modes []os.FileMode) {
	mode := os.FileMode(0o666)
	_ = os.WriteFile("before.txt", nil, mode)
	for mode = range modes {
		_ = os.WriteFile("inside.txt", nil, mode)
	}
	_ = os.WriteFile("after.txt", nil, mode)
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("only the pre-loop call should report; range value and post-loop merge are unknown, got %v", findings)
		}
	})

	t.Run("define form still introduces opaque iteration value", func(t *testing.T) {
		src := `package p
import "os"
func f(modes []os.FileMode) {
	for _, mode := range modes {
		_ = os.WriteFile("notes.txt", nil, mode)
	}
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("range variable must stay unknown, got %v", findings)
		}
	})
}

func TestPermGuardScansCallsInAssignmentTargets(t *testing.T) {
	t.Run("call nested in index LHS", func(t *testing.T) {
		src := `package p
import "os"
func f(m map[string]int) {
	m[os.WriteFile("token.json", nil, 0o644)] = 1
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindSensitiveFile] != 1 {
			t.Fatalf("sink inside an LHS index expression must be scanned, got %v", findings)
		}
	})

	t.Run("closure nested in index LHS", func(t *testing.T) {
		src := `package p
import "os"
func f(m map[string]int) {
	m[func() int {
		_ = os.WriteFile("a.txt", nil, 0o666)
		return 1
	}()] = 1
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("sink inside an LHS closure must be scanned, got %v", findings)
		}
	})

	t.Run("call nested in increment target", func(t *testing.T) {
		src := `package p
import "os"
func f(xs []int) {
	xs[os.WriteFile("a.txt", nil, 0o666)]++
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("sink inside an increment target must be scanned, got %v", findings)
		}
	})
}

func TestPermGuardDelayedClosureAndBranchCapture(t *testing.T) {
	t.Run("delayed closure does not freeze a value reassigned later", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := 0o666
	defer func() {
		_ = os.WriteFile("a.txt", nil, mode)
	}()
	mode = 0o600
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("delayed closure must not report the stale pre-assignment value, got %v", findings)
		}
	})

	t.Run("read-only capture of a never-reassigned value keeps reporting", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := 0o666
	defer func() {
		_ = os.WriteFile("a.txt", nil, mode)
	}()
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("a never-reassigned captured value must keep its value, got %v", findings)
		}
	})

	t.Run("closure write inside a branch invalidates the branch copy", func(t *testing.T) {
		src := `package p
import "os"
func f(c bool) {
	mode := 0o666
	if c {
		g := func() { mode = 0o600 }
		_ = g
		_ = os.WriteFile("a.txt", nil, mode)
	}
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("later branch statement must see the invalidated branch copy, got %v", findings)
		}
	})
}

func TestPermGuardClosurePrecision(t *testing.T) {
	t.Run("uncalled nested closure must not pollute outer closure snapshot", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	g := func() {
		mode := 0o600
		h := func() { mode = 0o666 }
		_ = os.WriteFile("safe.txt", nil, mode)
		h()
	}
	g()
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("an uncalled nested closure write must not leak its value into the outer closure, got %v", findings)
		}
	})

	t.Run("uncalled closure must not pollute function scope snapshot", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := 0o600
	h := func() { mode = 0o666 }
	_ = os.WriteFile("safe.txt", nil, mode)
	h()
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("an uncalled closure write must not leak its value outward, got %v", findings)
		}
	})

	t.Run("nested closure updates outer closure parameter without crossing frame", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := 0o666
	g := func(mode os.FileMode) {
		h := func() { mode = 0o600 }
		h()
		_ = os.WriteFile("a.txt", nil, mode)
	}
	g(0o666)
	_ = os.WriteFile("b.txt", nil, mode)
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("only the untouched function-scope mode on b.txt should report, got %v", findings)
		}
		if !strings.Contains(findings[0].Detail, "b.txt") {
			t.Fatalf("the report must be for b.txt, not the outer closure copy: %v", findings)
		}
	})

	t.Run("same-block short declaration reassignment is a future write", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := 0o666
	defer func() {
		_ = os.WriteFile("a.txt", nil, mode)
	}()
	mode, x := 0o600, 1
	_ = x
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("closure must be unknown after a same-block `:=` reassignment, got %v", findings)
		}
	})

	t.Run("same-block short declaration reassignment updates later call", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := 0o666
	mode, x := 0o600, 1
	_ = x
	_ = os.WriteFile("a.txt", nil, mode)
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("mode should resolve to its reassigned 0600 value, got %v", findings)
		}
	})

	t.Run("write before read-only closure keeps known value", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := 0o666
	mode = 0o666
	func() { _ = os.WriteFile("a.txt", nil, mode) }()
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("a write before the closure is already reflected and must not be washed away, got %v", findings)
		}
	})

	t.Run("same-named shadow write in nested block does not affect outer capture", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := 0o666
	func() { _ = os.WriteFile("a.txt", nil, mode) }()
	{
		mode, x := 0o600, 1
		_ = x
	}
	_ = os.WriteFile("b.txt", nil, mode)
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 2 {
			t.Fatalf("the outer binding keeps 0666 and both outer calls report, got %v", findings)
		}
	})
}

func TestPermGuardWriteOrderAndSyntheticChain(t *testing.T) {
	t.Run("same-statement closure observes risky rebind value", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := os.FileMode(0o600)
	mode, g := os.FileMode(0o666), func() { _ = os.WriteFile("a.txt", nil, mode) }
	g()
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("closure called after the same-statement 0666 rebind must be reported, got %v", findings)
		}
	})

	t.Run("same-statement closure with safe rebind value is silent", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := os.FileMode(0o666)
	mode, g := os.FileMode(0o600), func() { _ = os.WriteFile("a.txt", nil, mode) }
	g()
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("closure called after a safe 0600 rebind must not report, got %v", findings)
		}
	})

	t.Run("nested synthetic write invalidates the real outer binding", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := 0o666
	g := func() {
		h := func() { mode = 0o600 }
		_ = h
	}
	_ = g
	g()
	_ = os.WriteFile("a.txt", nil, mode)
}
`
		if findings := permGuardScanSource(t, src); len(findings) != 0 {
			t.Fatalf("synthetic source chain must invalidate the function binding, got %v", findings)
		}
	})

	t.Run("no nested write keeps outer binding reportable", func(t *testing.T) {
		src := `package p
import "os"
func f() {
	mode := 0o666
	g := func() {
		h := func() { _ = mode }
		_ = h
	}
	_ = g
	_ = os.WriteFile("a.txt", nil, mode)
}
`
		findings := permGuardScanSource(t, src)
		counts := permGuardCountKinds(findings)
		if counts[PermGuardKindWorldWritable] != 1 {
			t.Fatalf("read-only nested closures must not invalidate the outer 0666 value, got %v", findings)
		}
	})
}

func TestPermGuardBaselineRatchet(t *testing.T) {
	baseline := map[string]int{
		"extensions/a/client.go": 1,
		"extensions/b/site.go":   2,
	}
	exact := []Finding{
		{File: "extensions/a/client.go", Line: 10, Kind: PermGuardKindWorldWritable, Detail: "mode 0o666"},
		{File: "extensions/b/site.go", Line: 20, Kind: PermGuardKindSensitiveFile, Detail: "token"},
		{File: "extensions/b/site.go", Line: 30, Kind: PermGuardKindWorldWritable, Detail: "mode 0o777"},
	}
	if problems := permGuardEvaluateBaseline(exact, baseline); len(problems) != 0 {
		t.Fatalf("exact baseline match failed: %v", problems)
	}

	unlisted := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/new/client.go", Line: 12, Kind: PermGuardKindWorldWritable, Detail: "mode 0o666",
	})
	problems := permGuardEvaluateBaseline(unlisted, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/new/client.go") ||
		!strings.Contains(problems[0], "baseline allows 0") {
		t.Fatalf("unlisted file regression not caught: %v", problems)
	}

	grown := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/b/site.go", Line: 40, Kind: PermGuardKindSensitiveFile, Detail: "secret",
	})
	problems = permGuardEvaluateBaseline(grown, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/b/site.go") ||
		!strings.Contains(problems[0], "found 3") {
		t.Fatalf("baseline growth not caught: %v", problems)
	}

	shrunk := exact[2:]
	problems = permGuardEvaluateBaseline(shrunk, baseline)
	if len(problems) != 2 {
		t.Fatalf("expected tighten problems for both shrunk files, got %v", problems)
	}
	var sawA, sawB bool
	for _, p := range problems {
		switch {
		case strings.Contains(p, "extensions/a/client.go") && strings.Contains(p, "1 -> 0"):
			sawA = true
		case strings.Contains(p, "extensions/b/site.go") && strings.Contains(p, "2 -> 1"):
			sawB = true
		}
		if !strings.Contains(p, PermGuardBaselineFilename) || !strings.Contains(p, "UPDATE_PERMGUARD_BASELINE=1") {
			t.Errorf("tighten message must name baseline and update env: %s", p)
		}
	}
	if !sawA || !sawB {
		t.Fatalf("missing shrink guidance: a=%v b=%v in %v", sawA, sawB, problems)
	}

	// The baseline JSON itself may only shrink relative to the base revision.
	if delta := EvaluateBaselineDelta(baseline, map[string]int{
		"extensions/a/client.go": 1,
		"extensions/b/site.go":   1,
	}); len(delta) != 0 {
		t.Fatalf("shrinking baseline rejected: %v", delta)
	}
	delta := EvaluateBaselineDelta(baseline, map[string]int{
		"extensions/a/client.go":   2,
		"extensions/new/client.go": 1,
	})
	if len(delta) != 2 {
		t.Fatalf("baseline rise/new entry not caught: %v", delta)
	}
}

func TestPermGuardFindRepoRoot(t *testing.T) {
	root := permGuardFindRepoRoot(t)
	if _, err := os.Stat(filepath.Join(root, "extensions")); err != nil {
		t.Fatalf("root %q has no extensions dir: %v", root, err)
	}
}
