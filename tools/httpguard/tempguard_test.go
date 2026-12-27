package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// tempGuardFindRepoRoot walks up from the test working directory (the
// tools/httpguard package directory) until it finds the repository root. It
// deliberately uses os.Getwd instead of runtime.Caller so the test stays
// green under -trimpath.
func tempGuardFindRepoRoot(t *testing.T) string {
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
			t.Fatalf("could not locate repository root from %q", wd)
		}
		dir = parent
	}
}

// TestExtensionsNoNewInsecureTemp scans the real extensions/ tree and enforces
// the shrink-only baseline. Set UPDATE_TEMPGUARD_BASELINE=1 to regenerate it.
func TestExtensionsNoNewInsecureTemp(t *testing.T) {
	repoRoot := tempGuardFindRepoRoot(t)
	findings, checked, err := ScanTempGuardExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ScanTempGuardExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	var baseline Baseline
	if os.Getenv("UPDATE_TEMPGUARD_BASELINE") == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: tempGuardBaselineDescription, Files: actual}
		if prev, ok := tempGuardLoadBaselineAtBase(t, repoRoot); ok {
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
		if err := os.WriteFile(TempGuardBaselineFilename, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(TempGuardBaselineFilename)
		if err != nil {
			t.Fatalf("LoadBaseline: %v", err)
		}
	}

	t.Logf("checked %d non-test Go files under extensions/: %d insecure temporary-file finding(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	if prev, ok := tempGuardLoadBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}
	for _, problem := range tempGuardEvaluateBaseline(findings, baseline.Files) {
		t.Error(problem)
	}
}

// tempGuardLoadBaselineAtBase reads the baseline as it exists at a base ref.
// CI_BASE_SHA is preferred; upstream/main is the local fallback. A missing
// file means this is the introducing PR.
func tempGuardLoadBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	var refs []string
	if sha := strings.TrimSpace(os.Getenv("CI_BASE_SHA")); sha != "" {
		refs = append(refs, sha)
	}
	if ref := strings.TrimSpace(os.Getenv("BASE_REF")); ref != "" {
		refs = append(refs, ref)
	}
	refs = append(refs, "upstream/main", "origin/main")

	rel := "tools/httpguard/" + TempGuardBaselineFilename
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

func tempGuardScanSource(t *testing.T, src string) []Finding {
	t.Helper()
	findings, err := ScanTempGuardFile("extensions/planted/example.go", []byte(src))
	if err != nil {
		t.Fatalf("ScanTempGuardFile: %v\nsrc:\n%s", err, src)
	}
	return findings
}

func tempGuardHasKind(findings []Finding, kind FindingKind) bool {
	for _, f := range findings {
		if f.Kind == kind {
			return true
		}
	}
	return false
}

func TestTempGuardPredictableTempPathPositive(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "Join TempDir into MkdirAll",
			src: `package x
import ("os"; "path/filepath")
func f() {
	dir := filepath.Join(os.TempDir(), "app-name")
	os.MkdirAll(dir, 0o755)
}`,
		},
		{
			name: "TempDir concatenation into WriteFile",
			src: `package x
import "os"
func f() {
	p := os.TempDir() + "/foo"
	os.WriteFile(p, []byte("x"), 0o600)
}`,
		},
		{
			name: "literal /tmp path into Create",
			src: `package x
import "os"
func f() { os.Create("/tmp/foo") }`,
		},
		{
			name: "literal /var/tmp path into Mkdir",
			src: `package x
import "os"
func f() { os.Mkdir("/var/tmp/foo", 0o700) }`,
		},
		{
			name: "OpenFile with O_CREATE",
			src: `package x
import "os"
func f() { os.OpenFile("/tmp/foo", os.O_CREATE|os.O_RDWR, 0o600) }`,
		},
		{
			name: "OpenFile with unknown flags",
			src: `package x
import "os"
func flags() int { return os.O_RDWR }
func f() {
	fl := flags()
	os.OpenFile("/tmp/foo", fl, 0o600)
}`,
		},
		{
			name: "custom os alias",
			src: `package x
import o "os"
func f() {
	o.MkdirAll(o.TempDir()+"/app", 0o755)
}`,
		},
		{
			name: "dot import",
			src: `package x
import . "os"
func f() { WriteFile(TempDir()+"/app", []byte("x"), 0o600) }`,
		},
		{
			name: "path.Join provider",
			src: `package x
import ("os"; p "path")
func f() { os.WriteFile(p.Join(os.TempDir(), "x"), nil, 0o600) }`,
		},
		{
			name: "reassignment inside if block",
			src: `package x
import ("os"; "path/filepath")
func f(dataDir string) {
	dir := dataDir
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "app")
	}
	os.MkdirAll(dir, 0o700)
}`,
		},
		{
			name: "path derived through cmp.Or",
			src: `package x
import ("cmp"; "os")
func f(lockDir string) {
	dir := cmp.Or(lockDir, os.TempDir())
	os.MkdirAll(dir, 0o700)
}`,
		},
		{
			name: "file path derived from tainted directory variable",
			src: `package x
import ("os"; "path/filepath")
func f() {
	dir := filepath.Join(os.TempDir(), "app")
	out := filepath.Join(dir, "a.txt")
	os.WriteFile(out, nil, 0o600)
}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := tempGuardScanSource(t, tc.src)
			if !tempGuardHasKind(findings, KindPredictableTempPath) {
				t.Fatalf("expected predictable temp path finding, got %v", findings)
			}
		})
	}
}

func TestTempGuardPredictableTempPathNegative(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "HasPrefix read-only check is not a sink",
			src: `package x
import ("os"; "strings")
func f(clean string) {
	if strings.HasPrefix(clean, "/tmp/") {
		_ = os.Stdout
	}
}`,
		},
		{
			name: "OpenFile read-only flags excluded",
			src: `package x
import "os"
func f() { os.OpenFile("/tmp/foo", os.O_RDONLY, 0o600) }`,
		},
		{
			name: "read-only flag local variable excluded",
			src: `package x
import "os"
func f() {
	fl := os.O_RDONLY
	os.OpenFile("/tmp/foo", fl, 0o600)
}`,
		},
		{
			name: "MkdirTemp is the safe API and cleaned up",
			src: `package x
import "os"
func f() {
	dir, err := os.MkdirTemp(os.TempDir(), "app-")
	if err != nil { return }
	defer os.RemoveAll(dir)
}`,
		},
		{
			name: "CreateTemp next to target with rename is safe",
			src: `package x
import "os"
func f(path string) error {
	tmp, err := os.CreateTemp("/data", ".x-*")
	if err != nil { return err }
	defer os.Remove(tmp.Name())
	if err := tmp.Close(); err != nil { return err }
	return os.Rename(tmp.Name(), path)
}`,
		},
		{
			name: "shadowed os parameter does not resolve package",
			src: `package x
import "os"
func f(os string) {
	os.WriteFile("/tmp/foo", nil, 0o600)
}`,
		},
		{
			name: "closure parameter named os shadows package",
			src: `package x
import "os"
func f() {
	_ = func(os string) {
		os.WriteFile("/tmp/foo", nil, 0o600)
	}
}`,
		},
		{
			name: "receiver named os shadows package",
			src: `package x
import "os"
type app struct{}
func (os *app) save() {
	os.WriteFile("/tmp/foo", nil, 0o600)
}`,
		},
		{
			name: "parameter name beats same-named package const",
			src: `package x
import "os"
const tmpDir = "/tmp/package-const"
func f(tmpDir string) {
	os.MkdirAll(tmpDir, 0o700)
}`,
		},
		{
			name: "literal inside prefix helper argument is not a path sink",
			src: `package x
import "strings"
func f(clean string) bool {
	return strings.HasPrefix(clean, "/var/tmp/")
}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := tempGuardScanSource(t, tc.src)
			if tempGuardHasKind(findings, KindPredictableTempPath) {
				t.Fatalf("unexpected predictable temp path finding: %v", findings)
			}
		})
	}
}

func TestTempGuardUnremovedTempPositive(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "CreateTemp without cleanup",
			src: `package x
import "os"
func f() {
	f, err := os.CreateTemp("", "x-*")
	if err != nil { return }
	_ = f
}`,
		},
		{
			name: "MkdirTemp without cleanup",
			src: `package x
import "os"
func f() {
	dir, err := os.MkdirTemp("", "x-")
	if err != nil { return }
	_ = dir
}`,
		},
		{
			name: "custom alias CreateTemp",
			src: `package x
import o "os"
func f() {
	f, _ := o.CreateTemp("", "x-*")
	_ = f
}`,
		},
		{
			name: "Close alone does not remove the file",
			src: `package x
import "os"
func f() {
	f, _ := os.CreateTemp("", "x-*")
	f.Close()
}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := tempGuardScanSource(t, tc.src)
			if !tempGuardHasKind(findings, KindUnremovedTemp) {
				t.Fatalf("expected unremoved temp finding, got %v", findings)
			}
		})
	}
}

func TestTempGuardUnremovedTempNegative(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "defer Remove with f.Name",
			src: `package x
import "os"
func f() error {
	f, err := os.CreateTemp("", "x-*")
	if err != nil { return err }
	defer os.Remove(f.Name())
	return f.Close()
}`,
		},
		{
			name: "remove present in the function body counts as cleanup",
			src: `package x
import "os"
func f() error {
	f, err := os.CreateTemp("", "x-*")
	if err != nil { return err }
	if err := f.Write([]byte("x")); err != nil {
		os.Remove(f.Name())
		return err
	}
	return os.Rename(f.Name(), "/data/x")
}`,
		},
		{
			name: "derived name with defer Remove",
			src: `package x
import "os"
func f() {
	f, _ := os.CreateTemp("", "x-*")
	name := f.Name()
	defer os.Remove(name)
	_ = f
}`,
		},
		{
			name: "defer RemoveAll for MkdirTemp",
			src: `package x
import "os"
func f() {
	dir, _ := os.MkdirTemp("", "x-")
	defer os.RemoveAll(dir)
}`,
		},
		{
			name: "rename transfers the file",
			src: `package x
import "os"
func f(path string) error {
	f, _ := os.CreateTemp("", "x-*")
	return os.Rename(f.Name(), path)
}`,
		},
		{
			name: "return file handle escapes",
			src: `package x
import "os"
func f() (*os.File, error) {
	return os.CreateTemp("", "x-*")
}`,
		},
		{
			name: "return directory escapes",
			src: `package x
import "os"
func f() (string, error) {
	dir, err := os.MkdirTemp("", "x-")
	return dir, err
}`,
		},
		{
			name: "struct field assignment escapes",
			src: `package x
import "os"
type S struct{ f *os.File }
func f() *S {
	s := &S{}
	s.f, _ = os.CreateTemp("", "x-*")
	return s
}`,
		},
		{
			name: "package-level variable assignment escapes",
			src: `package x
import "os"
var global *os.File
func f() {
	global, _ = os.CreateTemp("", "x-*")
}`,
		},
		{
			name: "map index assignment escapes",
			src: `package x
import "os"
func f(m map[string]*os.File) {
	f, _ := os.CreateTemp("", "x-*")
	m["k"] = f
}`,
		},
		{
			name: "append into slice escapes",
			src: `package x
import "os"
func f(fs []*os.File) []*os.File {
	f, _ := os.CreateTemp("", "x-*")
	return append(fs, f)
}`,
		},
		{
			name: "passed to external function for takeover",
			src: `package x
import "os"
func take(*os.File) {}
func f() {
	f, _ := os.CreateTemp("", "x-*")
	take(f)
}`,
		},
		{
			name: "deferred closure removes captured directory",
			src: `package x
import "os"
func f() {
	dir, _ := os.MkdirTemp("", "x-")
	defer func() { _ = os.RemoveAll(dir) }()
}`,
		},
		{
			name: "cleanup inside nested closure captures outer file",
			src: `package x
import "os"
func f() {
	f, _ := os.CreateTemp("", "x-*")
	cleanup := func() { os.Remove(f.Name()) }
	cleanup()
}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := tempGuardScanSource(t, tc.src)
			if tempGuardHasKind(findings, KindUnremovedTemp) {
				t.Fatalf("unexpected unremoved temp finding: %v", findings)
			}
		})
	}
}

func TestTempGuardStdlibUseDoesNotTakeOwnership(t *testing.T) {
	// Standard-library calls that merely consume a temp handle/path must not
	// count as lifecycle takeover; without Remove/Rename the leak is reported.
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "filepath.Join does not own the directory",
			src: `package x
import ("os"; "path/filepath")
func f() {
	dir, _ := os.MkdirTemp("", "x-")
	p := filepath.Join(dir, "a.txt")
	_ = p
}`,
		},
		{
			name: "os.Chmod on f.Name does not own the file",
			src: `package x
import "os"
func f() {
	f, _ := os.CreateTemp("", "x-*")
	_ = os.Chmod(f.Name(), 0o600)
}`,
		},
		{
			name: "io.Copy consumes the file",
			src: `package x
import ("io"; "os")
func f(dst io.Writer) {
	f, _ := os.CreateTemp("", "x-*")
	_, _ = io.Copy(dst, f)
}`,
		},
		{
			name: "fmt.Fprintf consumes the file",
			src: `package x
import ("fmt"; "os")
func f() {
	f, _ := os.CreateTemp("", "x-*")
	_, _ = fmt.Fprintf(f, "x")
}`,
		},
		{
			name: "log.New wraps the file without owning it",
			src: `package x
import ("log"; "os")
func f() {
	f, _ := os.CreateTemp("", "x-*")
	_ = log.New(f, "", 0)
}`,
		},
		{
			name: "WriteFile on f.Name is a path-only use, not ownership",
			src: `package x
import "os"
func f() {
	f, _ := os.CreateTemp("", "x-*")
	_ = os.WriteFile(f.Name(), []byte("x"), 0o600)
}`,
		},
		{
			name: "local composite literal does not escape by itself",
			src: `package x
import "os"
type S struct{ f *os.File }
func f() {
	f, _ := os.CreateTemp("", "x-*")
	dst := &S{f: f}
	_ = dst
}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := tempGuardScanSource(t, tc.src)
			if !tempGuardHasKind(findings, KindUnremovedTemp) {
				t.Fatalf("expected leak finding despite stdlib/local use, got %v", findings)
			}
		})
	}
}

func TestTempGuardFieldCarrierCleanup(t *testing.T) {
	// Paths stored in a local struct/slice carrier and later removed/renamed
	// through field/index expressions must count as cleanup (the pattern used
	// by streaming archive code).
	src := `package x
import "os"
type chunkInfo struct{ path string }
func f(activeDest string) {
	var cur chunkInfo
	var chunks []chunkInfo
	tmp, _ := os.CreateTemp("", "chunk-*")
	cur = chunkInfo{path: tmp.Name()}
	chunks = append(chunks, cur)
	for i := 0; i < len(chunks); i++ {
		os.Remove(chunks[i].path)
	}
	tail := chunks[len(chunks)-1]
	_ = os.Rename(tail.path, activeDest)
}`
	findings := tempGuardScanSource(t, src)
	if tempGuardHasKind(findings, KindUnremovedTemp) {
		t.Fatalf("field/index carrier cleanup should be recognized: %v", findings)
	}
}

func TestTempGuardCarrierReturnAndTransfer(t *testing.T) {
	// A local struct/slice carrier holding a temp resource must count as an
	// escape when the carrier is returned, stored globally or handed to a
	// user-defined callee; appending to a parameter slice transfers ownership.
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "return struct carrier",
			src: `package x
import "os"
type S struct{ f *os.File }
func f() *S {
	tmp, _ := os.CreateTemp("", "x-*")
	s := &S{f: tmp}
	return s
}`,
		},
		{
			name: "return local slice carrier",
			src: `package x
import "os"
type chunkInfo struct{ path string }
func f() []chunkInfo {
	var chunks []chunkInfo
	tmp, _ := os.CreateTemp("", "x-*")
	chunks = append(chunks, chunkInfo{path: tmp.Name()})
	return chunks
}`,
		},
		{
			name: "store carrier into package global",
			src: `package x
import "os"
type S struct{ f *os.File }
var sink *S
func f() {
	tmp, _ := os.CreateTemp("", "x-*")
	s := &S{f: tmp}
	sink = s
}`,
		},
		{
			name: "pass carrier to external function",
			src: `package x
import "os"
type S struct{ f *os.File }
func take(*S) {}
func f() {
	tmp, _ := os.CreateTemp("", "x-*")
	s := &S{f: tmp}
	take(s)
}`,
		},
		{
			name: "append into parameter slice escapes",
			src: `package x
import "os"
type chunkInfo struct{ path string }
func f(chunks []chunkInfo) {
	tmp, _ := os.CreateTemp("", "x-*")
	chunks = append(chunks, chunkInfo{path: tmp.Name()})
}`,
		},
		{
			name: "append into global slice escapes",
			src: `package x
import "os"
type chunkInfo struct{ path string }
var globalChunks []chunkInfo
func f() {
	tmp, _ := os.CreateTemp("", "x-*")
	globalChunks = append(globalChunks, chunkInfo{path: tmp.Name()})
}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := tempGuardScanSource(t, tc.src)
			if tempGuardHasKind(findings, KindUnremovedTemp) {
				t.Fatalf("carrier transfer must be an escape, got %v", findings)
			}
		})
	}
}

func TestTempGuardLocalSliceAppendDoesNotEscape(t *testing.T) {
	// Appending a handle or name to a body-local slice does not transfer
	// ownership; without a return, store, external call or cleanup the temp
	// still leaks (a parameter/global slice is the escaping case).
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "handle appended to local slice",
			src: `package x
import "os"
func f() {
	var fs []*os.File
	tmp, _ := os.CreateTemp("", "x-*")
	fs = append(fs, tmp)
	_ = fs
}`,
		},
		{
			name: "name appended to local slice",
			src: `package x
import "os"
func f() {
	var names []string
	tmp, _ := os.CreateTemp("", "x-*")
	names = append(names, tmp.Name())
	_ = names
}`,
		},
		{
			name: "struct carrier appended to local slice",
			src: `package x
import "os"
type chunkInfo struct{ path string }
func f() {
	var chunks []chunkInfo
	tmp, _ := os.CreateTemp("", "x-*")
	chunks = append(chunks, chunkInfo{path: tmp.Name()})
	_ = chunks
}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := tempGuardScanSource(t, tc.src)
			if !tempGuardHasKind(findings, KindUnremovedTemp) {
				t.Fatalf("local slice append without transfer must be reported: %v", findings)
			}
		})
	}
}

func TestTempGuardCarrierFieldIsolation(t *testing.T) {
	// Reading an unrelated struct field must not transfer the resource stored
	// under another field.
	leak := `package x
import "os"
type S struct{ path, bytes string }
func f() string {
	tmp, _ := os.CreateTemp("", "x-*")
	cur := S{path: tmp.Name(), bytes: "payload"}
	return cur.bytes
}`
	if findings := tempGuardScanSource(t, leak); !tempGuardHasKind(findings, KindUnremovedTemp) {
		t.Fatalf("unrelated field read must not escape the path resource: %v", findings)
	}

	// Reading the matching field and passing it to a user callee does transfer.
	escaped := `package x
import "os"
type S struct{ path string }
func take(string) {}
func f() {
	tmp, _ := os.CreateTemp("", "x-*")
	cur := S{path: tmp.Name()}
	take(cur.path)
}`
	if findings := tempGuardScanSource(t, escaped); tempGuardHasKind(findings, KindUnremovedTemp) {
		t.Fatalf("matching field passed to external callee must escape: %v", findings)
	}

	// A whole-value ("") carrier read matches any field entry.
	whole := `package x
import "os"
type S struct{ path string }
func f() *S {
	tmp, _ := os.CreateTemp("", "x-*")
	cur := S{path: tmp.Name()}
	return cur
}`
	if findings := tempGuardScanSource(t, whole); tempGuardHasKind(findings, KindUnremovedTemp) {
		t.Fatalf("whole carrier return must escape all fields: %v", findings)
	}
}

func TestTempGuardCarrierScopeIsolation(t *testing.T) {
	// Same-named carriers in nested blocks must not cross-talk: handing the
	// inner carrier to a callee must not mark the outer block's resource
	// escaped.
	src := `package x
import "os"
type S struct{ path string }
func take(string) {}
func f() {
	outer, _ := os.CreateTemp("", "outer-*")
	cur := S{path: outer.Name()}
	{
		inner, _ := os.CreateTemp("", "inner-*")
		cur := S{path: inner.Name()}
		take(cur.path)
	}
}`
	findings := tempGuardScanSource(t, src)
	var leaks []Finding
	for _, fd := range findings {
		if fd.Kind == KindUnremovedTemp {
			leaks = append(leaks, fd)
		}
	}
	if len(leaks) != 1 {
		t.Fatalf("expected exactly the outer leak, got %v", findings)
	}
	if leaks[0].Line != 6 {
		t.Fatalf("expected outer CreateTemp at line 6, got %+v", leaks[0])
	}
}

func TestTempGuardReturnNameAndAppend(t *testing.T) {
	// Returning tmp.Name() or an append of a local slice transfers ownership
	// to the caller; these must not be reported as leaks.
	noLeak := []string{
		`package x
import "os"
func f() string {
	tmp, _ := os.CreateTemp("", "x-*")
	return tmp.Name()
}`,
		`package x
import "os"
func f() []*os.File {
	var local []*os.File
	tmp, _ := os.CreateTemp("", "x-*")
	return append(local, tmp)
}`,
		`package x
import "os"
type chunkInfo struct{ path string }
func f() []chunkInfo {
	var local []chunkInfo
	tmp, _ := os.CreateTemp("", "x-*")
	return append(local, chunkInfo{path: tmp.Name()})
}`,
	}
	for i, src := range noLeak {
		findings := tempGuardScanSource(t, src)
		if tempGuardHasKind(findings, KindUnremovedTemp) {
			t.Fatalf("case %d: returned name/append must escape: %v", i, findings)
		}
	}

	// A formatting call only consumes the value and is not an ownership
	// transfer, so the resource still leaks.
	leak := `package x
import ("fmt"; "os")
func f() error {
	tmp, _ := os.CreateTemp("", "x-*")
	return fmt.Errorf("path %s", tmp.Name())
}`
	if findings := tempGuardScanSource(t, leak); !tempGuardHasKind(findings, KindUnremovedTemp) {
		t.Fatalf("fmt.Errorf must not count as takeover: %v", findings)
	}
}

func TestTempGuardDeclarationPositionDoesNotShadowEarlyUse(t *testing.T) {
	// A later same-block redeclaration must not move the declaration point or
	// attach its initializer to an earlier use; the earlier read-only open
	// stays safe.
	src := `package x
import "os"
func f() {
	fl := os.O_RDONLY
	os.OpenFile("/tmp/x", fl, 0o600)
	fl, extra := os.O_WRONLY, 1
	_ = extra
}`
	findings := tempGuardScanSource(t, src)
	if tempGuardHasKind(findings, KindPredictableTempPath) {
		t.Fatalf("later redeclaration must not affect an earlier use: %v", findings)
	}
}

func TestTempGuardFieldStoreDoesNotBindError(t *testing.T) {
	// s.f, err = os.CreateTemp(...) stores the resource in a field; the second
	// LHS (err) must not be mistaken for the resource, and nothing leaks.
	src := `package x
import "os"
type S struct{ f *os.File }
func f() (*S, error) {
	s := &S{}
	var err error
	s.f, err = os.CreateTemp("", "x-*")
	return s, err
}`
	findings := tempGuardScanSource(t, src)
	if tempGuardHasKind(findings, KindUnremovedTemp) {
		t.Fatalf("field-store assignment must count as escape, got %v", findings)
	}
}

func TestTempGuardReassignmentIndependentBindings(t *testing.T) {
	// Two CreateTemp calls bound to the same name are distinct resources; only
	// the second is cleaned by the deferred remove, so the first is reported.
	src := `package x
import "os"
func f() {
	f, _ := os.CreateTemp("", "first-*")
	f.Close()
	f, _ = os.CreateTemp("", "second-*")
	defer os.Remove(f.Name())
}`
	findings := tempGuardScanSource(t, src)
	var leaks []Finding
	for _, f := range findings {
		if f.Kind == KindUnremovedTemp {
			leaks = append(leaks, f)
		}
	}
	if len(leaks) != 1 {
		t.Fatalf("expected exactly one leak (first temp), got %v", findings)
	}
	// The first CreateTemp is on line 4; f.Close() and the second binding
	// must not mark it cleaned.
	if leaks[0].Line != 4 {
		t.Fatalf("leak should be the first binding at line 4, got %+v", leaks[0])
	}
}

func TestTempGuardOpenFileWriteFlags(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantHit bool
	}{
		{"O_WRONLY", `package x
import "os"
func f() { os.OpenFile("/tmp/x", os.O_WRONLY, 0o600) }`, true},
		{"O_RDWR", `package x
import "os"
func f() { os.OpenFile("/tmp/x", os.O_RDWR, 0o600) }`, true},
		{"O_TRUNC", `package x
import "os"
func f() { os.OpenFile("/tmp/x", os.O_TRUNC, 0o600) }`, true},
		{"O_APPEND", `package x
import "os"
func f() { os.OpenFile("/tmp/x", os.O_APPEND, 0o600) }`, true},
		{"pure O_RDONLY", `package x
import "os"
func f() { os.OpenFile("/tmp/x", os.O_RDONLY, 0o600) }`, false},
		{"dot O_WRONLY", `package x
import . "os"
func f() { OpenFile("/tmp/x", O_WRONLY, 0o600) }`, true},
		{"mixed known and unknown flags fail closed", `package x
import "os"
func unknownFlags() int { return 0 }
func f() { os.OpenFile("/tmp/x", os.O_RDONLY|unknownFlags(), 0o600) }`, true},
		{"reassigned flags keep an unknown initializer fail closed", `package x
import "os"
func unknownFlags() int { return 0 }
func f(cond bool) {
	fl := os.O_RDONLY
	if cond {
		fl = unknownFlags()
	}
	os.OpenFile("/tmp/x", fl, 0o600)
}`, true},
		{"reassigned flags all known read-only stay safe", `package x
import "os"
func f(cond bool) {
	fl := os.O_RDONLY
	if cond {
		fl = os.O_RDONLY
	}
	os.OpenFile("/tmp/x", fl, 0o600)
}`, false},
		{"reassigned flags with a known write value hit", `package x
import "os"
func f(cond bool) {
	fl := os.O_RDONLY
	if cond {
		fl = os.O_WRONLY
	}
	os.OpenFile("/tmp/x", fl, 0o600)
}`, true},
		{"initializer after the use does not taint an earlier read-only open", `package x
import "os"
func f() {
	fl := os.O_RDONLY
	os.OpenFile("/tmp/x", fl, 0o600)
	fl = os.O_WRONLY
}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := tempGuardScanSource(t, tc.src)
			got := tempGuardHasKind(findings, KindPredictableTempPath)
			if got != tc.wantHit {
				t.Fatalf("predictable-path hit = %v, want %v (%v)", got, tc.wantHit, findings)
			}
		})
	}
}

func TestTempGuardTransformCallsDoNotTaint(t *testing.T) {
	cases := []string{
		`package x
import ("os"; "strings")
func f(clean string) {
	p := strings.TrimPrefix(clean, "/tmp/")
	os.MkdirAll(p, 0o700)
}`,
		`package x
import ("os"; "path/filepath")
func f() {
	p, _ := filepath.Rel("/tmp", "/tmp/x")
	os.MkdirAll(p, 0o700)
}`,
		`package x
import ("os"; "strings")
func f(clean string) {
	p := strings.ReplaceAll(clean, "/tmp", "")
	os.WriteFile(p, nil, 0o600)
}`,
	}
	for i, src := range cases {
		findings := tempGuardScanSource(t, src)
		if tempGuardHasKind(findings, KindPredictableTempPath) {
			t.Fatalf("case %d: transform call propagated temp taint: %v", i, findings)
		}
	}
}

func TestTempGuardTransformTaintRules(t *testing.T) {
	// Transforms that can preserve a shared-root prefix keep taint; only a
	// TrimPrefix that actually strips the shared root clears it.
	tainted := []struct {
		name string
		src  string
	}{
		{"TrimSpace keeps root", `package x
import ("os"; "strings")
func f() { p := strings.TrimSpace("/tmp/x"); os.WriteFile(p, nil, 0o600) }`},
		{"TrimSuffix keeps leading root", `package x
import ("os"; "strings")
func f() { p := strings.TrimSuffix("/tmp/x", "/x"); os.WriteFile(p, nil, 0o600) }`},
		{"TrimPrefix with non-root prefix keeps taint", `package x
import ("os"; "strings")
func f() { p := strings.TrimPrefix("/tmp/x", "x"); os.WriteFile(p, nil, 0o600) }`},
		{"Replace source taints", `package x
import ("os"; "strings")
func f() { p := strings.Replace("/tmp/x", "x", "y", -1); os.WriteFile(p, nil, 0o600) }`},
		{"ReplaceAll replacement taints", `package x
import ("os"; "strings")
func f() { p := strings.ReplaceAll("abc", "b", "/tmp/x"); os.WriteFile(p, nil, 0o600) }`},
	}
	for _, tc := range tainted {
		t.Run(tc.name, func(t *testing.T) {
			findings := tempGuardScanSource(t, tc.src)
			if !tempGuardHasKind(findings, KindPredictableTempPath) {
				t.Fatalf("expected predictable-path finding: %v", findings)
			}
		})
	}

	clean := []struct {
		name string
		src  string
	}{
		{"TrimPrefix stripping root clears taint", `package x
import ("os"; "strings")
func f() { p := strings.TrimPrefix("/tmp/x", "/tmp/"); os.WriteFile(p, nil, 0o600) }`},
		{"TrimPrefix os.TempDir strips taint", `package x
import ("os"; "strings")
func f() { p := strings.TrimPrefix("/tmp/x", os.TempDir()); os.WriteFile(p, nil, 0o600) }`},
		{"HasPrefix result carries no path", `package x
import ("os"; "strings")
func f() { os.WriteFile(strings.HasPrefix("/tmp/x", "/tmp"), nil, 0o600) }`},
		{"Index result carries no path", `package x
import ("os"; "strings")
func f() { os.WriteFile(strings.Index("/tmp/x", "x"), nil, 0o600) }`},
		{"LastIndex result carries no path", `package x
import ("os"; "strings")
func f() { os.WriteFile(strings.LastIndex("/tmp/x", "x"), nil, 0o600) }`},
	}
	for _, tc := range clean {
		t.Run(tc.name, func(t *testing.T) {
			findings := tempGuardScanSource(t, tc.src)
			if tempGuardHasKind(findings, KindPredictableTempPath) {
				t.Fatalf("transform should not propagate taint: %v", findings)
			}
		})
	}
}

func TestTempGuardDotImportPreciseStdlib(t *testing.T) {
	// A user function with a name not exported by the dot-imported package is
	// an external takeover even though a stdlib package is dot-imported.
	userFunc := `package x
import . "os"
func take(*File) {}
func f() {
	tmp, _ := CreateTemp("", "x-*")
	take(tmp)
}`
	if findings := tempGuardScanSource(t, userFunc); tempGuardHasKind(findings, KindUnremovedTemp) {
		t.Fatalf("user callee under dot os must count as takeover: %v", findings)
	}

	// A real dot-imported stdlib call stays stdlib (path-only use does not
	// take ownership), so the resource remains reported.
	stdlibCall := `package x
import . "os"
func f() {
	tmp, _ := CreateTemp("", "x-*")
	WriteFile(tmp.Name(), []byte("x"), 0o600)
}`
	if findings := tempGuardScanSource(t, stdlibCall); !tempGuardHasKind(findings, KindUnremovedTemp) {
		t.Fatalf("dot-imported WriteFile must not count as takeover: %v", findings)
	}

	// Dot-imported string transforms are recognized by actual export names.
	transform := `package x
import ("os"; . "strings")
func f() {
	p := TrimPrefix("/tmp/x", "/tmp/")
	os.WriteFile(p, nil, 0o600)
}`
	if findings := tempGuardScanSource(t, transform); tempGuardHasKind(findings, KindPredictableTempPath) {
		t.Fatalf("dot-imported TrimPrefix should clear stripped taint: %v", findings)
	}

	// A package-level user function shadowing a strings name under dot os is
	// not an os export and keeps external-callee treatment.
	shadow := `package x
import . "os"
func TrimPrefix(s, prefix string) string { return s }
func f() {
	tmp, _ := CreateTemp("", "x-*")
	_ = TrimPrefix(tmp.Name(), "x")
}`
	if findings := tempGuardScanSource(t, shadow); tempGuardHasKind(findings, KindUnremovedTemp) {
		t.Fatalf("user TrimPrefix under dot os must be treated as takeover: %v", findings)
	}
}

func TestTempGuardUnmappedDotStdlibIsConsumer(t *testing.T) {
	// An unmapped stdlib package dot-import (regexp) must not turn its bare
	// helper into an ownership takeover; the temp path stays unremoved.
	leak := `package x
import ("os"; . "regexp")
func f() {
	tmp, _ := os.CreateTemp("", "x-*")
	_ = MustCompile(tmp.Name())
}`
	if findings := tempGuardScanSource(t, leak); !tempGuardHasKind(findings, KindUnremovedTemp) {
		t.Fatalf("unmapped dot-import stdlib call must not hide the leak: %v", findings)
	}

	// A package-local function with the same name is still an external
	// takeover, even with an unmapped stdlib dot import present.
	takeover := `package x
import ("os"; . "regexp")
func take(string) {}
func f() {
	tmp, _ := os.CreateTemp("", "x-*")
	take(tmp.Name())
}`
	if findings := tempGuardScanSource(t, takeover); tempGuardHasKind(findings, KindUnremovedTemp) {
		t.Fatalf("local function must remain an ownership transfer: %v", findings)
	}

	// Qualified stdlib calls keep working regardless of the dot-import table.
	qualified := `package x
import ("os"; "regexp")
func f() {
	tmp, _ := os.CreateTemp("", "x-*")
	_ = regexp.MustCompile(tmp.Name())
}`
	if findings := tempGuardScanSource(t, qualified); !tempGuardHasKind(findings, KindUnremovedTemp) {
		t.Fatalf("qualified regexp call must not hide the leak: %v", findings)
	}

	// An unexported lowercase name cannot come from a dot import: a same-package
	// helper declared in another file is treated as an external callee and
	// takes ownership, even with an unmapped stdlib dot import present.
	lowerHelper := `package x
import ("os"; . "regexp")
func f() {
	tmp, _ := os.CreateTemp("", "x-*")
	_ = helperFromAnotherFile(tmp.Name())
}`
	if findings := tempGuardScanSource(t, lowerHelper); tempGuardHasKind(findings, KindUnremovedTemp) {
		t.Fatalf("unexported same-package helper must be external takeover: %v", findings)
	}
}

func TestTempGuardShallowCopyCarrier(t *testing.T) {
	// Copy helpers preserve the element carriers, so cleanup through the copy
	// or returning the copy still counts as ownership resolution.
	noLeak := []struct {
		name string
		src  string
	}{
		{"Clone then remove index field", `package x
import ("os"; "slices")
type chunkInfo struct{ path string }
func f() {
	var chunks []chunkInfo
	tmp, _ := os.CreateTemp("", "x-*")
	chunks = append(chunks, chunkInfo{path: tmp.Name()})
	cloned := slices.Clone(chunks)
	os.Remove(cloned[0].path)
}`},
		{"Clone then return copy", `package x
import ("os"; "slices")
type chunkInfo struct{ path string }
func f() []chunkInfo {
	var chunks []chunkInfo
	tmp, _ := os.CreateTemp("", "x-*")
	chunks = append(chunks, chunkInfo{path: tmp.Name()})
	cloned := slices.Clone(chunks)
	return cloned
}`},
		{"return Clone directly", `package x
import ("os"; "slices")
type chunkInfo struct{ path string }
func f() []chunkInfo {
	var chunks []chunkInfo
	tmp, _ := os.CreateTemp("", "x-*")
	chunks = append(chunks, chunkInfo{path: tmp.Name()})
	return slices.Clone(chunks)
}`},
		{"Clip then remove index field", `package x
import ("os"; "slices")
type chunkInfo struct{ path string }
func f() {
	var chunks []chunkInfo
	tmp, _ := os.CreateTemp("", "x-*")
	chunks = append(chunks, chunkInfo{path: tmp.Name()})
	cloned := slices.Clip(chunks)
	os.Remove(cloned[0].path)
}`},
		{"Compact then return copy", `package x
import ("os"; "slices")
type chunkInfo struct{ path string }
func f() []chunkInfo {
	var chunks []chunkInfo
	tmp, _ := os.CreateTemp("", "x-*")
	chunks = append(chunks, chunkInfo{path: tmp.Name()})
	cloned := slices.Compact(chunks)
	return cloned
}`},
		{"Concat then remove index field", `package x
import ("os"; "slices")
type chunkInfo struct{ path string }
func f() {
	var chunks, more []chunkInfo
	tmp, _ := os.CreateTemp("", "x-*")
	chunks = append(chunks, chunkInfo{path: tmp.Name()})
	cloned := slices.Concat(chunks, more)
	os.Remove(cloned[0].path)
}`},
		{"nested Clip(Clone) then remove", `package x
import ("os"; "slices")
type chunkInfo struct{ path string }
func f() {
	var chunks []chunkInfo
	tmp, _ := os.CreateTemp("", "x-*")
	chunks = append(chunks, chunkInfo{path: tmp.Name()})
	cloned := slices.Clip(slices.Clone(chunks))
	os.Remove(cloned[0].path)
}`},
		{"CompactFunc then remove index field", `package x
import ("os"; "slices")
type chunkInfo struct{ path string }
func same(chunkInfo, chunkInfo) bool { return false }
func f() {
	var chunks []chunkInfo
	tmp, _ := os.CreateTemp("", "x-*")
	chunks = append(chunks, chunkInfo{path: tmp.Name()})
	cloned := slices.CompactFunc(chunks, same)
	os.Remove(cloned[0].path)
}`},
		{"maps.Clone then remove map index field", `package x
import ("os"; "maps")
type chunkInfo struct{ path string }
func f() {
	tmp, _ := os.CreateTemp("", "x-*")
	m := map[string]chunkInfo{"k": {path: tmp.Name()}}
	cloned := maps.Clone(m)
	os.Remove(cloned["k"].path)
}`},
		{"Concat propagates every source", `package x
import ("os"; "slices")
type chunkInfo struct{ path string }
func f() {
	var a, b []chunkInfo
	t1, _ := os.CreateTemp("", "a-*")
	t2, _ := os.CreateTemp("", "b-*")
	a = append(a, chunkInfo{path: t1.Name()})
	b = append(b, chunkInfo{path: t2.Name()})
	merged := slices.Concat(a, b)
	os.Remove(merged[0].path)
	os.Remove(merged[1].path)
}`},
		{"dot-imported Clone preserves carrier", `package x
import ("os"; . "slices")
type chunkInfo struct{ path string }
func f() {
	var chunks []chunkInfo
	tmp, _ := os.CreateTemp("", "x-*")
	chunks = append(chunks, chunkInfo{path: tmp.Name()})
	cloned := Clone(chunks)
	os.Remove(cloned[0].path)
}`},
	}
	for _, tc := range noLeak {
		t.Run(tc.name, func(t *testing.T) {
			findings := tempGuardScanSource(t, tc.src)
			if tempGuardHasKind(findings, KindUnremovedTemp) {
				t.Fatalf("shallow copy must preserve carrier cleanup/escape: %v", findings)
			}
		})
	}

	// A shallow copy alone does not transfer ownership: if the copy is local
	// and neither cleaned nor returned/passed on, the resource still leaks.
	leak := `package x
import ("os"; "slices")
type chunkInfo struct{ path string }
func f() {
	var chunks []chunkInfo
	tmp, _ := os.CreateTemp("", "x-*")
	chunks = append(chunks, chunkInfo{path: tmp.Name()})
	cloned := slices.Clone(chunks)
	_ = cloned
}`
	if findings := tempGuardScanSource(t, leak); !tempGuardHasKind(findings, KindUnremovedTemp) {
		t.Fatalf("local shallow copy without transfer must still report: %v", findings)
	}

	// A third-party package whose path merely ends in /slices must not match
	// the stdlib helper by base name; it keeps external-callee treatment.
	thirdParty := `package x
import ("os"; "example.com/vendor/slices")
type chunkInfo struct{ path string }
func f() {
	var chunks []chunkInfo
	tmp, _ := os.CreateTemp("", "x-*")
	chunks = append(chunks, chunkInfo{path: tmp.Name()})
	cloned := slices.Clone(chunks)
	_ = cloned
}`
	if findings := tempGuardScanSource(t, thirdParty); tempGuardHasKind(findings, KindUnremovedTemp) {
		t.Fatalf("third-party slices clone should be external takeover, got %v", findings)
	}
}

func TestTempGuardIfInitScopeShadowsPackage(t *testing.T) {
	src := `package x
import "os"
func f() {
	if os := "local"; os != "" {
		os.WriteFile("/tmp/x", nil, 0o600)
	}
}`
	findings := tempGuardScanSource(t, src)
	if tempGuardHasKind(findings, KindPredictableTempPath) {
		t.Fatalf("if-init local os must shadow the package inside the body: %v", findings)
	}
}

func TestTempGuardBaselineRatchet(t *testing.T) {
	baseline := map[string]int{
		"extensions/a/client.go": 1,
		"extensions/b/site.go":   2,
	}
	exact := []Finding{
		{File: "extensions/a/client.go", Line: 10, Kind: KindUnremovedTemp, Detail: "x"},
		{File: "extensions/b/site.go", Line: 20, Kind: KindPredictableTempPath, Detail: "y"},
		{File: "extensions/b/site.go", Line: 30, Kind: KindUnremovedTemp, Detail: "z"},
	}
	if problems := tempGuardEvaluateBaseline(exact, baseline); len(problems) != 0 {
		t.Fatalf("exact baseline match failed: %v", problems)
	}

	unlisted := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/new/client.go", Line: 12, Kind: KindUnremovedTemp, Detail: "x",
	})
	problems := tempGuardEvaluateBaseline(unlisted, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/new/client.go") ||
		!strings.Contains(problems[0], "baseline allows 0") {
		t.Fatalf("unlisted file regression not caught: %v", problems)
	}

	grown := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/b/site.go", Line: 40, Kind: KindUnremovedTemp, Detail: "z",
	})
	problems = tempGuardEvaluateBaseline(grown, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/b/site.go") ||
		!strings.Contains(problems[0], "found 3") {
		t.Fatalf("baseline growth not caught: %v", problems)
	}

	shrunk := exact[2:]
	problems = tempGuardEvaluateBaseline(shrunk, baseline)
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
		if !strings.Contains(p, TempGuardBaselineFilename) || !strings.Contains(p, "UPDATE_TEMPGUARD_BASELINE=1") {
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

func TestTempGuardFindRepoRoot(t *testing.T) {
	root := tempGuardFindRepoRoot(t)
	if _, err := os.Stat(filepath.Join(root, "extensions")); err != nil {
		t.Fatalf("root %q has no extensions dir: %v", root, err)
	}
}
