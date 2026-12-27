package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestExtensionsNoNewUnboundedArchive scans the real extensions/ tree and
// enforces the shrink-only baseline. Set UPDATE_ARCHIVE_BASELINE=1 to
// regenerate the baseline; new files and raised counts are refused.
func TestExtensionsNoNewUnboundedArchive(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	findings, checked, err := ScanArchiveExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ScanArchiveExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	var baseline Baseline
	if os.Getenv("UPDATE_ARCHIVE_BASELINE") == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: archiveBaselineDescription, Files: actual}
		if prev, err := LoadBaseline(ArchiveBaselineFilename); err == nil {
			// Shrink-only update: refuse to add unlisted files or raise counts.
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
		if err := os.WriteFile(ArchiveBaselineFilename, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(ArchiveBaselineFilename)
		if err != nil {
			t.Fatalf("LoadBaseline: %v", err)
		}
	}

	actual := CountByFile(findings)
	t.Logf("checked %d non-test Go files under extensions/: %d unbounded archive read(s) across %d file(s)",
		checked, len(findings), len(actual))
	for _, f := range findings {
		t.Logf("  %s", f.String())
	}

	// If a git base ref already carries the baseline, verify it only shrank.
	if prev, ok, err := readArchiveBaselineAtBase(repoRoot, os.Getenv("CI_BASE_SHA")); err != nil {
		t.Fatalf("archive baseline base check: %v", err)
	} else if ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	problems, notices := EvaluateArchiveBaseline(findings, baseline.Files)
	for _, notice := range notices {
		t.Logf("baseline notice: %s", notice)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

func TestArchiveBaselinePathConstant(t *testing.T) {
	if ArchiveBaselinePath != "tools/httpguard/"+ArchiveBaselineFilename {
		t.Fatalf("ArchiveBaselinePath = %q", ArchiveBaselinePath)
	}
}

func TestPlantedUnboundedArchiveReads(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "gzip reader into ReadAll",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	_, _ = io.ReadAll(zr)
}
`,
			want: "gzip.NewReader",
		},
		{
			name: "gzip alias into Copy",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(dst io.Writer, src []byte) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	alias := zr
	_, _ = io.Copy(dst, alias)
}
`,
			want: "alias",
		},
		{
			name: "zlib reader into CopyBuffer",
			src: `package p
import (
	"bytes"
	"compress/zlib"
	"io"
)
func f(dst io.Writer, src []byte) {
	zr, _ := zlib.NewReader(bytes.NewReader(src))
	_, _ = io.CopyBuffer(dst, zr, make([]byte, 1<<12))
}
`,
			want: "zlib.NewReader",
		},
		{
			name: "flate reader into ReadAll",
			src: `package p
import (
	"bytes"
	"compress/flate"
	"io"
)
func f(src []byte) {
	zr, _ := flate.NewReader(bytes.NewReader(src))
	_, _ = io.ReadAll(zr)
}
`,
			want: "flate.NewReader",
		},
		{
			name: "zip file Open into ReadAll",
			src: `package p
import (
	"archive/zip"
	"io"
)
func f(files map[string]*zip.File, name string) {
	rc, _ := files[name].Open()
	_, _ = io.ReadAll(rc)
}
`,
			want: "zip.File",
		},
		{
			name: "zip file Open alias into Copy",
			src: `package p
import (
	"archive/zip"
	"io"
)
func f(f *zip.File, dst io.Writer) {
	rc, _ := f.Open()
	r := rc
	_, _ = io.Copy(dst, r)
}
`,
			want: "zip.File",
		},
		{
			name: "aliased gzip import",
			src: `package p
import (
	"bytes"
	gz "compress/gzip"
	"io"
)
func f(src []byte) {
	zr, _ := gz.NewReader(bytes.NewReader(src))
	_, _ = io.ReadAll(zr)
}
`,
			want: "gz.NewReader",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanArchiveFile("extensions/planted/bad.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanArchiveFile: %v", err)
			}
			if len(findings) != 1 {
				t.Fatalf("want 1 finding, got %d: %v", len(findings), findings)
			}
			f := findings[0]
			if f.Kind != KindUnboundedArchiveRead {
				t.Fatalf("kind = %q", f.Kind)
			}
			if !strings.Contains(f.Detail, tc.want) {
				t.Fatalf("detail %q does not contain %q", f.Detail, tc.want)
			}
			if f.File != "extensions/planted/bad.go" || f.Line <= 0 {
				t.Fatalf("bad location: %v", f)
			}
		})
	}
}

func TestPlantedBoundedArchiveReads(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "inline LimitReader",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	_, _ = io.ReadAll(io.LimitReader(zr, 1<<20+1))
}
`,
		},
		{
			name: "assigned LimitReader alias",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	bounded := io.LimitReader(zr, 1<<20)
	_, _ = io.ReadAll(bounded)
}
`,
		},
		{
			name: "CopyN is itself bounded",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(dst io.Writer, src []byte) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	_, _ = io.CopyN(dst, zr, 1<<20)
}
`,
		},
		{
			name: "ext.ReadBounded",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"github.com/nwverse/persona/sdk/go/ext"
)
func f(src []byte) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	_, _ = ext.ReadBounded(zr, 1<<20)
}
`,
		},
		{
			name: "pluginkit GunzipBytesBounded",
			src: `package p
import (
	"github.com/nwverse/persona-extensions/pluginkit"
)
func f(src []byte) {
	_, _ = pluginkit.GunzipBytesBounded(src, 1<<20)
}
`,
		},
		{
			name: "pluginkit ReadZipFileBounded",
			src: `package p
import (
	"archive/zip"
	"github.com/nwverse/persona-extensions/pluginkit"
)
func f(f *zip.File) {
	_, _ = pluginkit.ReadZipFileBounded(f, 1<<20)
}
`,
		},
		{
			name: "non-archive reader",
			src: `package p
import (
	"bytes"
	"io"
)
func f(src []byte) {
	_, _ = io.ReadAll(bytes.NewReader(src))
}
`,
		},
		{
			name: "fixed-size ReadFull",
			src: `package p
import (
	"archive/zip"
	"io"
)
func f(f *zip.File) {
	rc, _ := f.Open()
	var head [8]byte
	_, _ = io.ReadFull(rc, head[:])
}
`,
		},
		{
			name: "custom line scanner is not a direct sink",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"bufio"
)
func f(src []byte) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	sc := bufio.NewScanner(zr)
	for sc.Scan() {
		_ = sc.Text()
	}
}
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanArchiveFile("extensions/planted/safe.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanArchiveFile: %v", err)
			}
			if len(findings) != 0 {
				t.Fatalf("expected 0 findings, got %v", findings)
			}
		})
	}
}

func TestArchiveScopeAndConservativeMerge(t *testing.T) {
	cases := []struct {
		name      string
		src       string
		wantLines []int // line numbers that must be flagged
	}{
		{
			name: "inner block wrap does not clear outer reader",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	{
		bounded := io.LimitReader(zr, 10)
		_, _ = io.ReadAll(bounded)
	}
	_, _ = io.ReadAll(zr)
}
`,
			wantLines: []int{13},
		},
		{
			name: "if-branch wrap does not clear outer reader",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte, cond bool) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	if cond {
		zr = io.LimitReader(zr, 10)
	}
	_, _ = io.ReadAll(zr)
}
`,
			wantLines: []int{12},
		},
		{
			name: "block-scoped shadow is isolated",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	{
		zr := io.LimitReader(zr, 10)
		_, _ = io.ReadAll(zr)
	}
	_, _ = io.ReadAll(zr)
}
`,
			wantLines: []int{13},
		},
		{
			name: "parameter shadowing",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(zr io.Reader, src []byte) {
	zr, _ = gzip.NewReader(bytes.NewReader(src))
	_, _ = io.ReadAll(zr)
}
`,
			wantLines: []int{9},
		},
		{
			name: "method receiver shadowing",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
type T struct{}
func (t T) f(zr io.Reader, src []byte) {
	zr, _ = gzip.NewReader(bytes.NewReader(src))
	_, _ = io.ReadAll(zr)
}
`,
			wantLines: []int{10},
		},
		{
			name: "named result shadowing",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte) (zr io.Reader) {
	zr, _ = gzip.NewReader(bytes.NewReader(src))
	_, _ = io.ReadAll(zr)
	return zr
}
`,
			wantLines: []int{9},
		},
		{
			name: "closure captures archive reader",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	go func() {
		_, _ = io.ReadAll(zr)
	}()
}
`,
			wantLines: []int{10},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanArchiveFile("extensions/planted/scope.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanArchiveFile: %v", err)
			}
			if len(findings) != len(tc.wantLines) {
				t.Fatalf("want %d findings at %v, got %v", len(tc.wantLines), tc.wantLines, findings)
			}
			for i, f := range findings {
				if f.Line != tc.wantLines[i] {
					t.Fatalf("finding %d line = %d, want %d (%v)", i, f.Line, tc.wantLines[i], findings)
				}
			}
		})
	}
}

func TestEvaluateArchiveBaselineOnlyRise(t *testing.T) {
	baseline := map[string]int{"extensions/a/x.go": 1}
	exact := []Finding{{File: "extensions/a/x.go", Line: 1, Kind: KindUnboundedArchiveRead, Detail: "x"}}

	problems, notices := EvaluateArchiveBaseline(exact, baseline)
	if len(problems) != 0 || len(notices) != 0 {
		t.Fatalf("exact match should be clean, got problems=%v notices=%v", problems, notices)
	}

	unlisted := append(append([]Finding(nil), exact...),
		Finding{File: "extensions/new/y.go", Line: 2, Kind: KindUnboundedArchiveRead, Detail: "y"})
	problems, notices = EvaluateArchiveBaseline(unlisted, baseline)
	if len(problems) != 1 || len(notices) != 0 {
		t.Fatalf("new file must block, got problems=%v notices=%v", problems, notices)
	}
	if !strings.Contains(problems[0], "extensions/new/y.go") || !strings.Contains(problems[0], "baseline allows 0") {
		t.Fatalf("problem missing file/limit: %s", problems[0])
	}

	grown := append(append([]Finding(nil), exact...),
		Finding{File: "extensions/a/x.go", Line: 9, Kind: KindUnboundedArchiveRead, Detail: "x2"})
	problems, notices = EvaluateArchiveBaseline(grown, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "found 2") {
		t.Fatalf("growth must block: %v notices=%v", problems, notices)
	}

	shrunk := []Finding{}
	problems, notices = EvaluateArchiveBaseline(shrunk, baseline)
	if len(problems) != 0 {
		t.Fatalf("shrink must not block, got problems=%v", problems)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "UPDATE_ARCHIVE_BASELINE=1") {
		t.Fatalf("shrink must produce a tightening notice, got %v", notices)
	}
}

func TestReadArchiveBaselineAtBaseFailClosed(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("config", "user.email", "test@example.com")
	git("config", "user.name", "test")

	// No base ref and empty ref are distinct: empty means "no CI base".
	if _, ok, err := readArchiveBaselineAtBase(dir, ""); err != nil || ok {
		t.Fatalf("empty ref should mean absent without error: ok=%v err=%v", ok, err)
	}

	// A ref that is not a commit fails closed.
	if _, _, err := readArchiveBaselineAtBase(dir, "does-not-exist"); err == nil {
		t.Fatal("missing base commit must fail closed")
	}

	git("commit", "--allow-empty", "-q", "-m", "initial")

	// Valid commit but no baseline path: ratchet introduced at this revision.
	if _, ok, err := readArchiveBaselineAtBase(dir, "HEAD"); err != nil || ok {
		t.Fatalf("absent baseline should be ok=false: ok=%v err=%v", ok, err)
	}

	basePath := filepath.Join(dir, "tools", "httpguard", ArchiveBaselineFilename)
	if err := os.MkdirAll(filepath.Dir(basePath), 0o755); err != nil {
		t.Fatal(err)
	}
	valid := `{"description":"d","files":{"extensions/a/x.go":1}}`
	if err := os.WriteFile(basePath, []byte(valid), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "add baseline")

	b, ok, err := readArchiveBaselineAtBase(dir, "HEAD")
	if err != nil || !ok {
		t.Fatalf("existing baseline should parse: ok=%v err=%v", ok, err)
	}
	if b.Files["extensions/a/x.go"] != 1 {
		t.Fatalf("parsed baseline = %#v", b.Files)
	}

	// A present but corrupt baseline blob fails closed instead of skipping.
	if err := os.WriteFile(basePath, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "corrupt")
	if _, _, err := readArchiveBaselineAtBase(dir, "HEAD"); err == nil {
		t.Fatal("unparseable base baseline must fail closed")
	}
}

// TestArchiveFlowSiblingBranches verifies mutually exclusive branches
// (if/else including if-init, switch cases and select clauses) evaluate from
// the same pre-branch snapshot so one arm's unbounded write cannot false-positive
// in a sibling arm, while an unbounded result still propagates after the
// construct.
func TestArchiveFlowSiblingBranches(t *testing.T) {
	cases := []struct {
		name       string
		src        string
		want       int
		wantDetail string
	}{
		{
			name: "if else alias sibling does not leak",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte, cond bool) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	r := io.LimitReader(zr, 4096)
	if cond {
		r = zr
	} else {
		_, _ = io.ReadAll(r)
	}
}
`,
			want: 0,
		},
		{
			name: "if else unbounded path visible after branch",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte, cond bool) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	r := io.LimitReader(zr, 4096)
	if cond {
		r = zr
	} else {
		_, _ = io.ReadAll(r)
	}
	_, _ = io.ReadAll(r)
}
`,
			want:       1,
			wantDetail: "alias r of gzip.NewReader",
		},
		{
			name: "if init binding is shared by both arms and stays bounded",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte, cond bool) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	if r := io.LimitReader(zr, 4096); cond {
		_, _ = io.ReadAll(r)
	} else {
		_, _ = io.ReadAll(r)
	}
}
`,
			want: 0,
		},
		{
			name: "else if chain siblings stay independent",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte, c1, c2 bool) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	r := io.LimitReader(zr, 4096)
	if c1 {
		r = zr
	} else if c2 {
		_, _ = io.ReadAll(r)
	} else {
		_, _ = io.ReadAll(r)
	}
	_, _ = io.ReadAll(r)
}
`,
			want:       1,
			wantDetail: "alias r of gzip.NewReader",
		},
		{
			name: "switch case siblings stay independent",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte, choice int) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	r := io.LimitReader(zr, 4096)
	switch choice {
	case 1:
		r = zr
	case 2:
		_, _ = io.ReadAll(r)
	}
}
`,
			want: 0,
		},
		{
			name: "switch unbounded case visible after switch",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte, choice int) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	r := io.LimitReader(zr, 4096)
	switch choice {
	case 1:
		r = zr
	case 2:
		_, _ = io.ReadAll(r)
	}
	_, _ = io.ReadAll(r)
}
`,
			want:       1,
			wantDetail: "alias r of gzip.NewReader",
		},
		{
			name: "switch fallthrough inherits terminal state",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte, choice int) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	r := io.LimitReader(zr, 4096)
	switch choice {
	case 1:
		r = zr
		fallthrough
	case 2:
		_, _ = io.ReadAll(r)
	case 3:
		_, _ = io.ReadAll(r)
	}
}
`,
			// Case 2 inherits case 1's unbounded reader; case 3 restarts from the
			// bounded pre-switch snapshot and is not flagged.
			want:       1,
			wantDetail: "alias r of gzip.NewReader",
		},
		{
			name: "select clause siblings stay independent",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte, ch chan int) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	r := io.LimitReader(zr, 4096)
	select {
	case <-ch:
		r = zr
	case <-ch:
		_, _ = io.ReadAll(r)
	}
}
`,
			want: 0,
		},
		{
			name: "select unbounded clause visible after select",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte, ch chan int) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	r := io.LimitReader(zr, 4096)
	select {
	case <-ch:
		r = zr
	case <-ch:
		_, _ = io.ReadAll(r)
	}
	_, _ = io.ReadAll(r)
}
`,
			want:       1,
			wantDetail: "alias r of gzip.NewReader",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanArchiveFile("extensions/planted/siblings.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanArchiveFile: %v", err)
			}
			if len(findings) != tc.want {
				t.Fatalf("want %d finding(s), got %v", tc.want, findings)
			}
			if tc.wantDetail != "" && len(findings) == 1 &&
				!strings.Contains(findings[0].Detail, tc.wantDetail) {
				t.Fatalf("detail %q does not contain %q", findings[0].Detail, tc.wantDetail)
			}
		})
	}
}

// TestArchiveFlowFallthroughJoin covers the fallthrough boundary defects: the
// next case stays reachable directly from common, previous-case local bindings
// do not leak, and trailing empty statements do not hide fallthrough.
func TestArchiveFlowFallthroughJoin(t *testing.T) {
	cases := []struct {
		name       string
		src        string
		want       int
		wantDetail string
	}{
		{
			name: "direct entry to fallthrough case keeps unbounded common state",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte, choice int) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	switch choice {
	case 1:
		zr = io.LimitReader(zr, 4096)
		fallthrough
	case 2:
		_, _ = io.ReadAll(zr)
	}
}
`,
			// Common zr is unbounded; the bounded wrap in case 1 cannot hide the
			// direct-entry path to case 2.
			want:       1,
			wantDetail: "gzip.NewReader",
		},
		{
			name: "previous case local binding does not leak through fallthrough",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte, choice int) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	r := io.LimitReader(zr, 4096)
	switch choice {
	case 1:
		r := zr
		fallthrough
	case 2:
		_, _ = io.ReadAll(r)
	}
}
`,
			// Case 1's shadowing r is case-local; case 2 restarts from the
			// bounded common r and must not be flagged.
			want: 0,
		},
		{
			name: "empty statement after fallthrough still propagates",
			src: `package p
import (
	"bytes"
	"compress/gzip"
	"io"
)
func f(src []byte, choice int) {
	zr, _ := gzip.NewReader(bytes.NewReader(src))
	switch choice {
	case 1:
		zr = io.LimitReader(zr, 4096)
		fallthrough
		;
	case 2:
		_, _ = io.ReadAll(zr)
	}
}
`,
			want:       1,
			wantDetail: "gzip.NewReader",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanArchiveFile("extensions/planted/fallthrough.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanArchiveFile: %v", err)
			}
			if len(findings) != tc.want {
				t.Fatalf("want %d finding(s), got %v", tc.want, findings)
			}
			if tc.wantDetail != "" && len(findings) == 1 &&
				!strings.Contains(findings[0].Detail, tc.wantDetail) {
				t.Fatalf("detail %q does not contain %q", findings[0].Detail, tc.wantDetail)
			}
		})
	}
}
