package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestExtensionsNoUnboundedBodyCopy scans the real extensions/ tree and
// enforces the shrink-only baseline. Set UPDATE_BODY_COPY_BASELINE=1 to
// regenerate the baseline; new files and raised counts are refused.
func TestExtensionsNoUnboundedBodyCopy(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	findings, checked, err := ScanBodyCopyExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ScanBodyCopyExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	var baseline Baseline
	if os.Getenv("UPDATE_BODY_COPY_BASELINE") == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: bodyCopyBaselineDescription, Files: actual}
		if prev, err := LoadBaseline(BodyCopyBaselineFilename); err == nil {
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
		if err := os.WriteFile(BodyCopyBaselineFilename, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(BodyCopyBaselineFilename)
		if err != nil {
			t.Fatalf("LoadBaseline: %v", err)
		}
	}

	actual := CountByFile(findings)
	t.Logf("checked %d non-test Go files under extensions/: %d unbounded body copy(s) across %d file(s)",
		checked, len(findings), len(actual))

	// Every baseline entry must still correspond to a real finding; stale
	// entries for files that are now clean are leftover allowance.
	for file, limit := range baseline.Files {
		if actual[file] == 0 {
			t.Errorf("stale baseline entry %q (%d) has no findings; remove it from %s",
				file, limit, BodyCopyBaselineFilename)
		}
		if actual[file] > limit {
			t.Errorf("%s: %d finding(s) exceed baseline %d", file, actual[file], limit)
		}
	}

	// If a git base ref already carries the baseline, verify it only shrank.
	if prev, ok := loadBodyCopyBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	for _, problem := range EvaluateBodyCopyBaseline(findings, baseline.Files) {
		t.Error(problem)
	}
}

func loadBodyCopyBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	baseRef := strings.TrimSpace(os.Getenv("CI_BASE_SHA"))
	if baseRef == "" {
		return Baseline{}, false
	}
	cmd := exec.Command("git", "-C", repoRoot, "show", baseRef+":tools/httpguard/"+BodyCopyBaselineFilename)
	out, err := cmd.Output()
	if err != nil {
		// Baseline did not exist at baseRef (the PR introducing the ratchet).
		return Baseline{}, false
	}
	var b Baseline
	if err := json.Unmarshal(out, &b); err != nil {
		t.Fatalf("parse base baseline at %s: %v", baseRef, err)
	}
	if b.Files == nil {
		b.Files = map[string]int{}
	}
	return b, true
}

func TestPlantedUnboundedBodyCopy(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "response body direct",
			src: `package p
import (
	"io"
	"net/http"
)
func f(dst io.Writer, resp *http.Response) {
	_, _ = io.Copy(dst, resp.Body)
}
`,
			want: "resp.Body",
		},
		{
			name: "discard request body",
			src: `package p
import (
	"io"
	"net/http"
)
func f(r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
}
`,
			want: "r.Body",
		},
		{
			name: "response body alias receiver",
			src: `package p
import (
	"io"
	"net/http"
)
func f(res *http.Response) {
	_, _ = io.Copy(io.Discard, res.Body)
}
`,
			want: "res.Body",
		},
		{
			name: "request body direct",
			src: `package p
import (
	"io"
	"net/http"
)
func f(req *http.Request) {
	_, _ = io.Copy(io.Discard, req.Body)
}
`,
			want: "req.Body",
		},
		{
			name: "copy buffer response body",
			src: `package p
import (
	"io"
	"net/http"
)
func f(dst io.Writer, buf []byte, resp *http.Response) {
	_, _ = io.CopyBuffer(dst, resp.Body, buf)
}
`,
			want: "resp.Body",
		},
		{
			name: "aliased io import",
			src: `package p
import (
	myio "io"
	"net/http"
)
func f(dst myio.Writer, resp *http.Response) {
	_, _ = myio.Copy(dst, resp.Body)
}
`,
			want: "resp.Body",
		},
		{
			name: "dot imported io",
			src: `package p
import (
	. "io"
	"net/http"
)
func f(dst Writer, resp *http.Response) {
	_, _ = Copy(dst, resp.Body)
}
`,
			want: "resp.Body",
		},
		{
			name: "local alias of response body",
			src: `package p
import (
	"io"
	"net/http"
)
func f(dst io.Writer, resp *http.Response) {
	body := resp.Body
	_, _ = io.Copy(dst, body)
}
`,
			want: "alias body of resp.Body",
		},
		{
			name: "local alias then copy buffer",
			src: `package p
import (
	"io"
	"net/http"
)
func f(dst io.Writer, buf []byte, r *http.Request) {
	body := r.Body
	_, _ = io.CopyBuffer(dst, body, buf)
}
`,
			want: "alias body of r.Body",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanBodyCopyFile("extensions/planted/bad.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanBodyCopyFile: %v", err)
			}
			if len(findings) != 1 {
				t.Fatalf("expected 1 finding, got %v", findings)
			}
			if findings[0].Kind != KindUnboundedBodyCopy {
				t.Fatalf("kind = %q, want %q", findings[0].Kind, KindUnboundedBodyCopy)
			}
			if !strings.Contains(findings[0].Detail, tc.want) {
				t.Fatalf("detail %q does not contain %q", findings[0].Detail, tc.want)
			}
		})
	}
}

func TestPlantedBoundedBodyCopy(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "io.CopyN bounds the read",
			src: `package p
import (
	"io"
	"net/http"
)
func f(dst io.Writer, resp *http.Response, limit int64) {
	_, _ = io.CopyN(dst, resp.Body, limit)
}
`,
		},
		{
			name: "io.LimitReader direct source",
			src: `package p
import (
	"io"
	"net/http"
)
func f(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
}
`,
		},
		{
			name: "MaxBytesReader direct source",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, 4096))
}
`,
		},
		{
			name: "MaxBytesReader reassigned onto request body",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	_, _ = io.Copy(io.Discard, r.Body)
}
`,
		},
		{
			name: "alias of LimitReader",
			src: `package p
import (
	"io"
	"net/http"
)
func f(dst io.Writer, resp *http.Response) {
	limited := io.LimitReader(resp.Body, 4096)
	_, _ = io.Copy(dst, limited)
}
`,
		},
		{
			name: "custom bounded wrapper alias",
			src: `package p
import (
	"io"
	"net/http"
)
func f(dst io.Writer, resp *http.Response) {
	bounded := customBound(resp.Body, 4096)
	_, _ = io.Copy(dst, bounded)
}
`,
		},
		{
			name: "custom bounded wrapper direct source",
			src: `package p
import (
	"io"
	"net/http"
)
func f(dst io.Writer, resp *http.Response) {
	_, _ = io.Copy(dst, customBound(resp.Body, 4096))
}
`,
		},
		{
			name: "body field replaced by bytes reader",
			src: `package p
import (
	"bytes"
	"io"
	"net/http"
)
func f(r *http.Request) {
	r.Body = bytes.NewReader([]byte("hello"))
	_, _ = io.Copy(io.Discard, r.Body)
}
`,
		},
		{
			name: "plain file reader parameter",
			src: `package p
import (
	"io"
)
func f(dst io.Writer, file io.Reader) {
	_, _ = io.Copy(dst, file)
}
`,
		},
		{
			name: "limit reader of non-http reader",
			src: `package p
import (
	"io"
	"os"
)
func f(dst io.Writer, path string) {
	file, _ := os.Open(path)
	_, _ = io.Copy(dst, io.LimitReader(file, 4096))
}
`,
		},
		{
			name: "copy buffer over limit reader",
			src: `package p
import (
	"io"
	"net/http"
)
func f(buf []byte, resp *http.Response) {
	_, _ = io.CopyBuffer(io.Discard, io.LimitReader(resp.Body, 4096), buf)
}
`,
		},
		{
			name: "comments and strings only",
			src: `package p
// io.Copy(dst, resp.Body) is forbidden without a bound.
const doc = "io.CopyBuffer(dst, r.Body, buf)"
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanBodyCopyFile("extensions/planted/safe.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanBodyCopyFile: %v", err)
			}
			if len(findings) != 0 {
				t.Fatalf("expected 0 findings, got %v", findings)
			}
		})
	}
}

func TestScanBodyCopyExtensionsDirSkipsTestAndVendor(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "extensions", "example", "client.go"), `package example
import (
	"io"
	"net/http"
)
func f(resp *http.Response) {
	_, _ = io.Copy(io.Discard, resp.Body)
}
`)
	mustWrite(t, filepath.Join(root, "extensions", "example", "client_test.go"), `package example
import (
	"io"
	"net/http"
)
func f(resp *http.Response) {
	_, _ = io.Copy(io.Discard, resp.Body)
}
`)
	mustWrite(t, filepath.Join(root, "extensions", "vendor", "vendored.go"), `package vendor
import (
	"io"
	"net/http"
)
func f(resp *http.Response) {
	_, _ = io.Copy(io.Discard, resp.Body)
}
`)

	findings, checked, err := ScanBodyCopyExtensionsDir(root)
	if err != nil {
		t.Fatalf("ScanBodyCopyExtensionsDir: %v", err)
	}
	if checked != 1 {
		t.Fatalf("checked %d files, want 1 (test and vendor files skipped)", checked)
	}
	if len(findings) != 1 {
		t.Fatalf("expected exactly the non-test finding, got %v", findings)
	}
	if findings[0].File != filepath.ToSlash(filepath.Join("extensions", "example", "client.go")) {
		t.Fatalf("unexpected file path %q", findings[0].File)
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBodyCopyBaselineRatchet(t *testing.T) {
	baseline := map[string]int{
		"extensions/a/client.go": 1,
		"extensions/b/site.go":   2,
	}

	exact := []Finding{
		{File: "extensions/a/client.go", Line: 10, Kind: KindUnboundedBodyCopy, Detail: "resp.Body"},
		{File: "extensions/b/site.go", Line: 20, Kind: KindUnboundedBodyCopy, Detail: "res.Body"},
		{File: "extensions/b/site.go", Line: 30, Kind: KindUnboundedBodyCopy, Detail: "r.Body"},
	}
	if problems := EvaluateBodyCopyBaseline(exact, baseline); len(problems) != 0 {
		t.Fatalf("exact baseline match failed: %v", problems)
	}

	// An unlisted file with a violation must fail and point at the fixes.
	unlisted := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/new/client.go", Line: 12, Kind: KindUnboundedBodyCopy, Detail: "resp.Body",
	})
	problems := EvaluateBodyCopyBaseline(unlisted, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/new/client.go") ||
		!strings.Contains(problems[0], "baseline allows 0") ||
		!strings.Contains(problems[0], "io.CopyN") {
		t.Fatalf("unlisted file regression not caught: %v", problems)
	}

	// Growth in an already-baselined file must fail.
	grown := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/b/site.go", Line: 40, Kind: KindUnboundedBodyCopy, Detail: "req.Body",
	})
	problems = EvaluateBodyCopyBaseline(grown, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/b/site.go") ||
		!strings.Contains(problems[0], "found 3") {
		t.Fatalf("baseline growth not caught: %v", problems)
	}

	// A reduction with a stale baseline must fail until the baseline is tightened.
	shrunk := exact[2:]
	problems = EvaluateBodyCopyBaseline(shrunk, baseline)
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
		if !strings.Contains(p, BodyCopyBaselineFilename) {
			t.Errorf("tighten message must name the baseline file: %s", p)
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

// TestCopyFlowAssignmentIsolation pins the flow-state boundaries: a bounded
// reassignment stays visible to later statements in the same function root,
// but never leaks across functions or nested branches, and parenthesized
// Body aliases are still tracked.
func TestCopyFlowAssignmentIsolation(t *testing.T) {
	cases := []struct {
		name   string
		src    string
		want   int
		detail string
	}{
		{
			name: "reassignment in earlier function does not leak",
			src: `package p
import (
	"io"
	"net/http"
)
func boundedFirst(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
}
func copySecond(dst io.Writer, r *http.Request) {
	_, _ = io.Copy(dst, r.Body)
}
`,
			want:   1,
			detail: "r.Body",
		},
		{
			name: "if branch reassignment does not leak after block",
			src: `package p
import (
	"io"
	"net/http"
)
func copyAfterIf(w http.ResponseWriter, r *http.Request, ok bool) {
	if ok {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
	}
	_, _ = io.Copy(io.Discard, r.Body)
}
`,
			want:   1,
			detail: "r.Body",
		},
		{
			name: "if branch reassignment does not leak into else",
			src: `package p
import (
	"io"
	"net/http"
)
func copyInElse(w http.ResponseWriter, r *http.Request, ok bool) {
	if ok {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
	} else {
		_, _ = io.Copy(io.Discard, r.Body)
	}
}
`,
			want:   1,
			detail: "r.Body",
		},
		{
			name: "bounded copy inside same if branch is allowed",
			src: `package p
import (
	"io"
	"net/http"
)
func copyInsideIf(w http.ResponseWriter, r *http.Request, ok bool) {
	if ok {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		_, _ = io.Copy(io.Discard, r.Body)
	}
}
`,
			want: 0,
		},
		{
			name: "top level reassignment persists for later statements",
			src: `package p
import (
	"io"
	"net/http"
)
func copyAtRoot(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	_, _ = io.Copy(io.Discard, r.Body)
}
`,
			want: 0,
		},
		{
			name: "switch case reassignment does not leak to sibling case",
			src: `package p
import (
	"io"
	"net/http"
)
func copyInSecondCase(w http.ResponseWriter, r *http.Request, choice int) {
	switch choice {
	case 1:
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
	case 2:
		_, _ = io.Copy(io.Discard, r.Body)
	}
}
`,
			want:   1,
			detail: "r.Body",
		},
		{
			name: "switch reassignment does not leak after switch",
			src: `package p
import (
	"io"
	"net/http"
)
func copyAfterSwitch(w http.ResponseWriter, r *http.Request, choice int) {
	switch choice {
	case 1:
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
	}
	_, _ = io.Copy(io.Discard, r.Body)
}
`,
			want:   1,
			detail: "r.Body",
		},
		{
			name: "parenthesized body alias is tracked",
			src: `package p
import (
	"io"
	"net/http"
)
func copyParenAlias(dst io.Writer, resp *http.Response) {
	body := (resp.Body)
	_, _ = io.Copy(dst, body)
}
`,
			want:   1,
			detail: "alias body of resp.Body",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanBodyCopyFile("extensions/planted/scope.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanBodyCopyFile: %v", err)
			}
			if len(findings) != tc.want {
				t.Fatalf("want %d finding(s), got %v", tc.want, findings)
			}
			if tc.detail != "" && len(findings) == 1 &&
				!strings.Contains(findings[0].Detail, tc.detail) {
				t.Fatalf("detail %q does not contain %q", findings[0].Detail, tc.detail)
			}
		})
	}
}

// TestCopyFlowReviewFindings covers the four blocking findings from the
// upstream ma-review of the initial gate: var-declared aliases, branch
// alias/field merging, and shadowed receiver identity.
func TestCopyFlowReviewFindings(t *testing.T) {
	cases := []struct {
		name       string
		src        string
		want       int
		wantDetail string
	}{
		{
			name: "var declared body alias is tracked",
			src: `package p
import (
	"io"
	"net/http"
)
func f(dst io.Writer, resp *http.Response) {
	var body = resp.Body
	_, _ = io.Copy(dst, body)
}
`,
			want:       1,
			wantDetail: "alias body of resp.Body",
		},
		{
			name: "typed var declared body alias is tracked",
			src: `package p
import (
	"io"
	"net/http"
)
func f(dst io.Writer, resp *http.Response) {
	var body io.ReadCloser = resp.Body
	_, _ = io.CopyBuffer(dst, body, make([]byte, 8))
}
`,
			want:       1,
			wantDetail: "alias body of resp.Body",
		},
		{
			name: "bounded alias reassignment inside if does not clear outer unbounded",
			src: `package p
import (
	"io"
	"net/http"
)
func f(dst io.Writer, resp *http.Response, limit bool) {
	body := resp.Body
	if limit {
		body = io.LimitReader(body, 4096)
	}
	_, _ = io.Copy(dst, body)
}
`,
			want:       1,
			wantDetail: "alias body of resp.Body",
		},
		{
			name: "bounded alias copy inside the branch stays allowed",
			src: `package p
import (
	"io"
	"net/http"
)
func f(dst io.Writer, resp *http.Response, limit bool) {
	body := resp.Body
	if limit {
		body = io.LimitReader(body, 4096)
		_, _ = io.Copy(dst, body)
	}
}
`,
			want: 0,
		},
		{
			name: "unbounded field reassignment inside branch survives merge",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r, other *http.Request, cond bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if cond {
		r.Body = other.Body
	}
	_, _ = io.Copy(io.Discard, r.Body)
}
`,
			want:       1,
			wantDetail: "r.Body",
		},
		{
			name: "if-init shadowed receiver uses its own identity",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r, other *http.Request, cond bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r := other; cond {
		_, _ = io.Copy(io.Discard, r.Body)
	}
}
`,
			want:       1,
			wantDetail: "r.Body",
		},
		{
			name: "shadowed receiver is confined to the if scope",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r, other *http.Request, cond bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r := other; cond {
		_, _ = io.Copy(io.Discard, r.Body)
	}
	_, _ = io.Copy(io.Discard, r.Body)
}
`,
			// Only the inner shadowed copy is unbounded; the outer bounded
			// receiver is restored after the if.
			want:       1,
			wantDetail: "r.Body",
		},
		{
			name: "var shadowed receiver inside block uses its own identity",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r, other *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	{
		var r = other
		_, _ = io.Copy(io.Discard, r.Body)
	}
}
`,
			want:       1,
			wantDetail: "r.Body",
		},
		{
			name: "range shadowed receiver uses its own identity",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r *http.Request, others []*http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	for _, r := range others {
		_, _ = io.Copy(io.Discard, r.Body)
	}
}
`,
			want:       1,
			wantDetail: "r.Body",
		},
		{
			name: "closure parameter shadowed receiver uses its own identity",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r, other *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	func(r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	}(other)
}
`,
			want:       1,
			wantDetail: "r.Body",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanBodyCopyFile("extensions/planted/review.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanBodyCopyFile: %v", err)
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

// TestCopyFlowSiblingBranches verifies mutually exclusive branches (if/else,
// switch cases, select clauses) evaluate from the same pre-branch snapshot so
// one arm's unbounded write cannot cause a false positive in a sibling arm,
// while code after the construct still sees any unbounded branch result.
func TestCopyFlowSiblingBranches(t *testing.T) {
	cases := []struct {
		name       string
		src        string
		want       int
		wantDetail string
	}{
		{
			name: "if else field sibling does not leak",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r, other *http.Request, cond bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if cond {
		r.Body = other.Body
	} else {
		_, _ = io.Copy(io.Discard, r.Body)
	}
}
`,
			want: 0,
		},
		{
			name: "if else field unbounded path visible after branch",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r, other *http.Request, cond bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if cond {
		r.Body = other.Body
	} else {
		_, _ = io.Copy(io.Discard, r.Body)
	}
	_, _ = io.Copy(io.Discard, r.Body)
}
`,
			want:       1,
			wantDetail: "r.Body",
		},
		{
			name: "if else alias sibling does not leak",
			src: `package p
import (
	"io"
	"net/http"
)
func f(dst io.Writer, resp, other *http.Response, cond bool) {
	body := io.LimitReader(resp.Body, 4096)
	if cond {
		body = other.Body
	} else {
		_, _ = io.Copy(dst, body)
	}
}
`,
			want: 0,
		},
		{
			name: "if else alias unbounded path visible after branch",
			src: `package p
import (
	"io"
	"net/http"
)
func f(dst io.Writer, resp, other *http.Response, cond bool) {
	body := io.LimitReader(resp.Body, 4096)
	if cond {
		body = other.Body
	} else {
		_, _ = io.Copy(dst, body)
	}
	_, _ = io.Copy(dst, body)
}
`,
			want:       1,
			wantDetail: "alias body of other.Body",
		},
		{
			name: "else if chain siblings stay independent",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r, other *http.Request, c1, c2 bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if c1 {
		r.Body = other.Body
	} else if c2 {
		_, _ = io.Copy(io.Discard, r.Body)
	} else {
		_, _ = io.Copy(io.Discard, r.Body)
	}
	_, _ = io.Copy(io.Discard, r.Body)
}
`,
			want:       1,
			wantDetail: "r.Body",
		},
		{
			name: "switch case siblings stay independent",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r, other *http.Request, choice int) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	switch choice {
	case 1:
		r.Body = other.Body
	case 2:
		_, _ = io.Copy(io.Discard, r.Body)
	}
}
`,
			want: 0,
		},
		{
			name: "switch unbounded case visible after switch",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r, other *http.Request, choice int) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	switch choice {
	case 1:
		r.Body = other.Body
	case 2:
		_, _ = io.Copy(io.Discard, r.Body)
	}
	_, _ = io.Copy(io.Discard, r.Body)
}
`,
			want:       1,
			wantDetail: "r.Body",
		},
		{
			name: "switch fallthrough inherits terminal state",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r, other *http.Request, choice int) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	switch choice {
	case 1:
		r.Body = other.Body
		fallthrough
	case 2:
		_, _ = io.Copy(io.Discard, r.Body)
	case 3:
		_, _ = io.Copy(io.Discard, r.Body)
	}
}
`,
			// case 2 inherits case 1's unbounded body; case 3 restarts from
			// the bounded pre-switch snapshot and must not be flagged.
			want:       1,
			wantDetail: "r.Body",
		},
		{
			name: "select clause siblings stay independent",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r, other *http.Request, ch chan int) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	select {
	case <-ch:
		r.Body = other.Body
	case <-ch:
		_, _ = io.Copy(io.Discard, r.Body)
	}
}
`,
			want: 0,
		},
		{
			name: "select unbounded clause visible after select",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r, other *http.Request, ch chan int) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	select {
	case <-ch:
		r.Body = other.Body
	case <-ch:
		_, _ = io.Copy(io.Discard, r.Body)
	}
	_, _ = io.Copy(io.Discard, r.Body)
}
`,
			want:       1,
			wantDetail: "r.Body",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanBodyCopyFile("extensions/planted/siblings.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanBodyCopyFile: %v", err)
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

// TestCopyFlowFallthroughJoin covers the fallthrough boundary defects: the
// next case remains reachable directly from common, previous-case local
// bindings do not leak, and trailing empty statements do not hide fallthrough.
func TestCopyFlowFallthroughJoin(t *testing.T) {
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
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r *http.Request, choice int) {
	switch choice {
	case 1:
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		fallthrough
	case 2:
		_, _ = io.Copy(io.Discard, r.Body)
	}
}
`,
			want:       1,
			wantDetail: "r.Body",
		},
		{
			name: "previous case local binding does not leak through fallthrough",
			src: `package p
import (
	"io"
	"net/http"
)
func f(dst io.Writer, resp, other *http.Response, choice int) {
	body := io.LimitReader(resp.Body, 4096)
	switch choice {
	case 1:
		body := resp.Body
		fallthrough
	case 2:
		body = other.Body
	}
	_, _ = io.Copy(dst, body)
}
`,
			want:       1,
			wantDetail: "alias body of other.Body",
		},
		{
			name: "empty statement after fallthrough still propagates unbounded",
			src: `package p
import (
	"io"
	"net/http"
)
func f(w http.ResponseWriter, r, other *http.Request, choice int) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	switch choice {
	case 1:
		r.Body = other.Body
		fallthrough
		;
	case 2:
		_, _ = io.Copy(io.Discard, r.Body)
	}
}
`,
			want:       1,
			wantDetail: "r.Body",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanBodyCopyFile("extensions/planted/fallthrough.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanBodyCopyFile: %v", err)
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
