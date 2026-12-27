package httpguard

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestExtensionsNoUnboundedStreamBody scans the real extensions/ tree and
// enforces the shrink-only baseline. Set UPDATE_STREAM_GUARD_BASELINE=1 to
// regenerate it; new files and raised counts are refused.
func TestExtensionsNoUnboundedStreamBody(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	findings, checked, err := ScanStreamExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ScanStreamExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	var baseline Baseline
	if os.Getenv("UPDATE_STREAM_GUARD_BASELINE") == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: streamBaselineDescription, Files: actual}
		if prev, err := LoadBaseline(StreamBaselineFilename); err == nil {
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
		if err := os.WriteFile(StreamBaselineFilename, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(StreamBaselineFilename)
		if err != nil {
			t.Fatalf("LoadBaseline: %v", err)
		}
	}

	actual := CountByFile(findings)
	t.Logf("checked %d non-test Go files under extensions/: %d unbounded stream/form read(s) across %d file(s)",
		checked, len(findings), len(actual))

	for file, limit := range baseline.Files {
		if actual[file] == 0 {
			t.Errorf("stale baseline entry %q (%d) has no findings; remove it from %s",
				file, limit, StreamBaselineFilename)
		}
		if actual[file] > limit {
			t.Errorf("%s: %d finding(s) exceed baseline %d", file, actual[file], limit)
		}
	}

	if prev, ok := loadStreamBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	for _, problem := range EvaluateStreamBaseline(findings, baseline.Files) {
		t.Error(problem)
	}
}

func loadStreamBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	baseRef := strings.TrimSpace(os.Getenv("CI_BASE_SHA"))
	if baseRef == "" {
		return Baseline{}, false
	}
	cmd := exec.Command("git", "-C", repoRoot, "show", baseRef+":"+StreamBaselinePath)
	out, err := cmd.Output()
	if err != nil {
		// The baseline did not exist at baseRef (the PR introducing the ratchet).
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

func TestPlantedUnboundedStreamBody(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
		kind FindingKind
	}{
		{
			name: "response body scanner",
			src: `package p
import (
	"bufio"
	"net/http"
)
func f(resp *http.Response) {
	_ = bufio.NewScanner(resp.Body)
}
`,
			want: "resp.Body",
			kind: KindUnboundedStreamBody,
		},
		{
			name: "response body reader size",
			src: `package p
import (
	"bufio"
	"net/http"
)
func f(resp *http.Response) {
	_ = bufio.NewReaderSize(resp.Body, 4096)
}
`,
			want: "resp.Body",
			kind: KindUnboundedStreamBody,
		},
		{
			name: "request form parse",
			src: `package p
import "net/http"
func f(r *http.Request) {
	_ = r.ParseForm()
}
`,
			want: "ParseForm",
			kind: KindUnboundedFormBody,
		},
		{
			name: "request multipart form parse",
			src: `package p
import "net/http"
func f(r *http.Request) {
	_ = r.ParseMultipartForm(1<<20)
}
`,
			want: "ParseMultipartForm",
			kind: KindUnboundedFormBody,
		},
		{
			name: "request multipart reader",
			src: `package p
import "net/http"
func f(r *http.Request) {
	_, _ = r.MultipartReader()
}
`,
			want: "MultipartReader",
			kind: KindUnboundedFormBody,
		},
		{
			name: "local alias of response body",
			src: `package p
import (
	"bufio"
	"net/http"
)
func f(resp *http.Response) {
	body := resp.Body
	_ = bufio.NewScanner(body)
}
`,
			want: "alias body of resp.Body",
			kind: KindUnboundedStreamBody,
		},
		{
			name: "xml decoder on request body",
			src: `package p
import (
	"encoding/xml"
	"net/http"
)
func f(r *http.Request) {
	_ = xml.NewDecoder(r.Body)
}
`,
			want: "r.Body",
			kind: KindUnboundedStreamBody,
		},
		{
			name: "csv reader on response body",
			src: `package p
import (
	"encoding/csv"
	"net/http"
)
func f(resp *http.Response) {
	_ = csv.NewReader(resp.Body)
}
`,
			want: "resp.Body",
			kind: KindUnboundedStreamBody,
		},
		{
			name: "aliased packages",
			src: `package p
import (
	mybufio "bufio"
	myxml "encoding/xml"
	mycsv "encoding/csv"
	nethttp "net/http"
)
func f(resp *nethttp.Response, r *nethttp.Request) {
	_ = mybufio.NewScanner(resp.Body)
	_ = myxml.NewDecoder(resp.Body)
	_ = mycsv.NewReader(r.Body)
}
`,
			want: "NewScanner",
			kind: KindUnboundedStreamBody,
		},
		{
			name: "client Do response product",
			src: `package p
import (
	"bufio"
	"net/http"
)
func f(client *http.Client, req *http.Request) {
	resp, err := client.Do(req)
	_ = err
	_ = bufio.NewScanner(resp.Body)
}
`,
			want: "resp.Body",
			kind: KindUnboundedStreamBody,
		},
		{
			name: "http.Get response product",
			src: `package p
import (
	"bufio"
	"net/http"
)
func f() {
	resp, _ := http.Get("https://example.invalid/")
	_ = bufio.NewScanner(resp.Body)
}
`,
			want: "resp.Body",
			kind: KindUnboundedStreamBody,
		},
		{
			name: "redirect helper preserves client role",
			src: `package p
import (
	"bufio"
	"net/http"
)
func guard(c *http.Client) *http.Client { return c }
func f(client *http.Client, req *http.Request) {
	client = guard(client)
	resp, _ := client.Do(req)
	_ = bufio.NewScanner(resp.Body)
}
`,
			want: "resp.Body",
			kind: KindUnboundedStreamBody,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanStreamFile("extensions/planted/bad.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanStreamFile: %v", err)
			}
			if len(findings) == 0 {
				t.Fatalf("expected a finding, got none")
			}
			var hit *Finding
			for i := range findings {
				if findings[i].Kind == tc.kind && strings.Contains(findings[i].Detail, tc.want) {
					hit = &findings[i]
					break
				}
			}
			if hit == nil {
				t.Fatalf("want %s containing %q, got %v", tc.kind, tc.want, findings)
			}
		})
	}
}

func TestPlantedBoundedStreamBody(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "limit reader inline",
			src: `package p
import (
	"bufio"
	"io"
	"net/http"
)
func f(resp *http.Response) {
	_ = bufio.NewScanner(io.LimitReader(resp.Body, 4096))
}
`,
		},
		{
			name: "max bytes reader inline on response",
			src: `package p
import (
	"bufio"
	"net/http"
)
func f(resp *http.Response) {
	_ = bufio.NewScanner(http.MaxBytesReader(nil, resp.Body, 4096))
}
`,
		},
		{
			name: "max bytes reader reassigned to request body",
			src: `package p
import (
	"net/http"
)
func f(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	_ = r.ParseForm()
}
`,
		},
		{
			name: "limit reader reassigned to request body",
			src: `package p
import (
	"io"
	"net/http"
)
func f(r *http.Request) {
	r.Body = io.LimitReader(r.Body, 4096)
	_ = r.ParseMultipartForm(4096)
}
`,
		},
		{
			name: "bounded local alias",
			src: `package p
import (
	"bufio"
	"io"
	"net/http"
)
func f(resp *http.Response) {
	body := io.LimitReader(resp.Body, 4096)
	_ = bufio.NewScanner(body)
}
`,
		},
		{
			name: "transparent bufio wrapper over limit reader",
			src: `package p
import (
	"bufio"
	"io"
	"net/http"
)
func f(resp *http.Response) {
	_ = bufio.NewScanner(bufio.NewReaderSize(io.LimitReader(resp.Body, 4096), 1024))
}
`,
		},
		{
			name: "body replaced by bytes reader",
			src: `package p
import (
	"bytes"
	"net/http"
)
func f(r *http.Request) {
	r.Body = bytes.NewReader([]byte("x"))
	_ = r.ParseForm()
}
`,
		},
		{
			name: "plain file reader",
			src: `package p
import (
	"bufio"
	"os"
)
func f(file *os.File) {
	_ = bufio.NewScanner(file)
}
`,
		},
		{
			name: "generic io reader parameter",
			src: `package p
import (
	"bufio"
	"io"
)
func f(reader io.Reader) {
	_ = bufio.NewReaderSize(reader, 4096)
}
`,
		},
		{
			name: "csv over in-memory bytes",
			src: `package p
import (
	"bytes"
	"encoding/csv"
)
func f() {
	_ = csv.NewReader(bytes.NewReader([]byte("a,b\n")))
}
`,
		},
		{
			name: "xml over a zip part reader",
			src: `package p
import (
	"encoding/xml"
	"io"
)
func f(part io.Reader) {
	_ = xml.NewDecoder(part)
}
`,
		},
		{
			name: "mail entity multipart reader is not an http request",
			src: `package p
import "net/http"
type Entity struct{}
func (e *Entity) MultipartReader() (interface{}, error) { return nil, nil }
func f(w http.ResponseWriter, e *Entity, r *http.Request) {
	_, _ = e.MultipartReader()
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	_ = r.ParseForm()
}
`,
		},
		{
			name: "mail entity body is not an http body",
			src: `package p
import (
	"bufio"
	"io"
)
type Entity struct{ Body io.Reader }
func f(e *Entity) {
	_ = bufio.NewReaderSize(e.Body, 1024)
}
`,
		},
		{
			name: "comments and strings only",
			src: `package p
// bufio.NewScanner(resp.Body) is forbidden.
const doc = "r.ParseForm()"
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanStreamFile("extensions/planted/safe.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanStreamFile: %v", err)
			}
			if len(findings) != 0 {
				t.Fatalf("expected 0 findings, got %v", findings)
			}
		})
	}
}

// TestStreamBranchSensitivity pins the all-paths bound rule: a half branch
// wrap, a re-assignment back to an unbounded body and switch fallthrough must
// still be reported, while wrapping on every reaching path is clean.
func TestStreamBranchSensitivity(t *testing.T) {
	cases := []struct {
		name   string
		src    string
		want   int
		detail string
	}{
		{
			name: "half if branch wrap still unbounded after if",
			src: `package p
import "net/http"
func f(w http.ResponseWriter, r *http.Request, ok bool) {
	if ok {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
	}
	_ = r.ParseForm()
}
`,
			want:   1,
			detail: "ParseForm",
		},
		{
			name: "wrap inside branch then scan in branch is clean",
			src: `package p
import (
	"bufio"
	"net/http"
)
func f(w http.ResponseWriter, r *http.Request, ok bool) {
	if ok {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		_ = bufio.NewScanner(r.Body)
	}
}
`,
			want: 0,
		},
		{
			name: "both if and else wrap is clean after if",
			src: `package p
import "net/http"
func f(w http.ResponseWriter, r *http.Request, ok bool) {
	if ok {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
	}
	_ = r.ParseForm()
}
`,
			want: 0,
		},
		{
			name: "reassign back to another unbounded body",
			src: `package p
import "net/http"
func f(w http.ResponseWriter, r, other *http.Request, ok bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if ok {
		r.Body = other.Body
	}
	_ = r.ParseForm()
}
`,
			want:   1,
			detail: "ParseForm",
		},
		{
			name: "alias half branch wrap stays unbounded",
			src: `package p
import (
	"bufio"
	"io"
	"net/http"
)
func f(resp *http.Response, ok bool) {
	body := resp.Body
	if ok {
		body = io.LimitReader(body, 4096)
	}
	_ = bufio.NewScanner(body)
}
`,
			want:   1,
			detail: "alias body of resp.Body",
		},
		{
			name: "alias wrapped on both branches is clean",
			src: `package p
import (
	"bufio"
	"io"
	"net/http"
)
func f(resp *http.Response, ok bool) {
	body := resp.Body
	if ok {
		body = io.LimitReader(body, 4096)
	} else {
		body = io.LimitReader(body, 4096)
	}
	_ = bufio.NewScanner(body)
}
`,
			want: 0,
		},
		{
			name: "switch sibling case does not leak bound state",
			src: `package p
import "net/http"
func f(w http.ResponseWriter, r, other *http.Request, choice int) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	switch choice {
	case 1:
		r.Body = other.Body
	case 2:
		_ = r.ParseForm()
	}
}
`,
			want: 0,
		},
		{
			name: "switch fallthrough inherits unbounded body into next case",
			src: `package p
import "net/http"
func f(w http.ResponseWriter, r, other *http.Request, choice int) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	switch choice {
	case 1:
		r.Body = other.Body
		fallthrough
	case 2:
		_ = r.ParseForm()
	case 3:
		_ = r.ParseForm()
	}
}
`,
			want:   1,
			detail: "ParseForm",
		},
		{
			name: "fallthrough bounded wrap does not hide direct entry path",
			src: `package p
import "net/http"
func f(w http.ResponseWriter, r *http.Request, choice int) {
	switch choice {
	case 1:
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		fallthrough
	case 2:
		_ = r.ParseForm()
	}
}
`,
			want:   1,
			detail: "ParseForm",
		},
		{
			name: "fallthrough safe when common entry is already bounded",
			src: `package p
import "net/http"
func f(w http.ResponseWriter, r *http.Request, choice int) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	switch choice {
	case 1:
		fallthrough
	case 2:
		_ = r.ParseForm()
	}
}
`,
			want: 0,
		},
		{
			name: "all switch cases and default wrap is clean after switch",
			src: `package p
import "net/http"
func f(w http.ResponseWriter, r *http.Request, choice int) {
	switch choice {
	case 1:
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
	case 2:
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
	default:
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
	}
	_ = r.ParseForm()
}
`,
			want: 0,
		},
		{
			name: "switch with one unwrapped default is flagged after switch",
			src: `package p
import "net/http"
func f(w http.ResponseWriter, r *http.Request, choice int) {
	switch choice {
	case 1:
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
	default:
	}
	_ = r.ParseForm()
}
`,
			want:   1,
			detail: "ParseForm",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanStreamFile("extensions/planted/branches.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanStreamFile: %v", err)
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

func TestStreamClosureParameters(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "handler closure parameter form parse is tracked",
			src: `package p
import "net/http"
func register() {
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
	})
}
`,
			want: 1,
		},
		{
			name: "bounded closure parameter form parse is clean",
			src: `package p
import "net/http"
func register(w http.ResponseWriter) {
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		_ = r.ParseForm()
	})
}
`,
			want: 0,
		},
		{
			name: "closure captures outer request parameter",
			src: `package p
import "net/http"
func f(r *http.Request) {
	go func() {
		_ = r.ParseForm()
	}()
}
`,
			want: 1,
		},
		{
			name: "two closures with same parameter name do not collide",
			src: `package p
import "net/http"
func register() {
	http.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
	})
	http.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) {
		_ = r.MultipartReader()
	})
}
`,
			want: 2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanStreamFile("extensions/planted/closures.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanStreamFile: %v", err)
			}
			if len(findings) != tc.want {
				t.Fatalf("want %d finding(s), got %v", tc.want, findings)
			}
		})
	}
}

// TestStreamSwitchScopeBalanced ensures switch/type-switch scopes are popped
// after the construct; otherwise the scope chain leaks one frame per switch
// and later constructs merge against the wrong depth.
func TestStreamSwitchScopeBalanced(t *testing.T) {
	src := `package p
import "net/http"
func f(w http.ResponseWriter, r *http.Request, x int) {
	switch x {
	case 1:
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
	default:
	}
	switch x {
	case 2:
		_ = r.ParseForm()
	}
	_ = x
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	base := &streamFlow{
		fset:         fset,
		relPath:      "x.go",
		bufioAliases: map[string]bool{},
		xmlAliases:   map[string]bool{},
		csvAliases:   map[string]bool{},
		ioAliases:    map[string]bool{},
		httpAliases:  map[string]bool{},
		extAliases:   map[string]bool{},
	}
	base.collectImports(file)

	var fn *ast.FuncDecl
	for _, decl := range file.Decls {
		if fd, ok := decl.(*ast.FuncDecl); ok {
			fn = fd
			break
		}
	}
	if fn == nil {
		t.Fatal("function declaration not found")
	}
	flow := base.freshFlow()
	flow.registerFieldList(fn.Recv)
	flow.registerFieldList(fn.Type.Params)
	flow.walk(fn.Body)
	if got := len(flow.scopes); got != 1 {
		t.Fatalf("scope depth after function body = %d, want 1 (switch scope leaked)", got)
	}
}

// TestStreamUnknownBodyReplacementIsUnbounded pins fail-closed behavior: an
// unknown wrapper or expression assigned to Body must not be treated as a
// safe in-memory replacement, while concrete memory readers are accepted.
func TestStreamUnknownBodyReplacementIsUnbounded(t *testing.T) {
	bad := []string{
		`package p
import (
	"io"
	"net/http"
)
func wrap(io.Reader) io.ReadCloser { return nil }
func f(r *http.Request) {
	r.Body = wrap(r.Body)
	_ = r.ParseForm()
}
`,
		`package p
import (
	"bufio"
	"net/http"
)
func unknownWrapper() io.ReadCloser { return nil }
func f(r *http.Request) {
	r.Body = unknownWrapper()
	_ = bufio.NewScanner(r.Body)
}
`,
		`package p
import (
	"io"
	"net/http"
)
func f(r *http.Request, next io.ReadCloser) {
	r.Body = next
	_ = r.ParseForm()
}
`,
	}
	for i, src := range bad {
		findings, err := ScanStreamFile("extensions/planted/replace_bad.go", []byte(src))
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if len(findings) != 1 {
			t.Fatalf("case %d: want 1 finding for unknown Body replacement, got %v", i, findings)
		}
	}

	good := []string{
		`package p
import "net/http"
func f(r *http.Request) {
	r.Body = http.NoBody
	_ = r.ParseForm()
}
`,
		`package p
import (
	"io"
	"net/http"
	"strings"
)
func f(r *http.Request) {
	r.Body = io.NopCloser(strings.NewReader("hello"))
	_ = r.ParseForm()
}
`,
		`package p
import (
	"bytes"
	"io"
	"net/http"
)
func f(r *http.Request) {
	r.Body = io.NopCloser(bytes.NewReader([]byte("hello")))
	_ = r.ParseForm()
}
`,
		`package p
import (
	"bytes"
	"net/http"
)
func f(r *http.Request) {
	r.Body = bytes.NewBufferString("hello")
	_ = r.ParseForm()
}
`,
	}
	for i, src := range good {
		findings, err := ScanStreamFile("extensions/planted/replace_good.go", []byte(src))
		if err != nil {
			t.Fatalf("good case %d: %v", i, err)
		}
		if len(findings) != 0 {
			t.Fatalf("good case %d: want 0 findings for proven in-memory Body, got %v", i, findings)
		}
	}
}

// TestStreamHandleReassignmentClearsStaleBounds ensures a fresh response does
// not inherit the previous Body's bounded mark, while same-Body request
// transforms (WithContext/Clone) preserve it.
func TestStreamHandleReassignmentClearsStaleBounds(t *testing.T) {
	t.Run("new response resets stale bound state", func(t *testing.T) {
		src := `package p
import (
	"bufio"
	"io"
	"net/http"
)
func f(resp *http.Response) {
	resp.Body = io.LimitReader(resp.Body, 4096)
	resp, _ = http.Get("https://example.invalid/")
	_ = bufio.NewScanner(resp.Body)
}
`
		findings, err := ScanStreamFile("extensions/planted/reassign.go", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) != 1 {
			t.Fatalf("want 1 finding after response reassignment, got %v", findings)
		}
	})

	sameBody := []struct {
		name string
		src  string
	}{
		{
			name: "WithContext preserves bound body",
			src: `package p
import (
	"context"
	"net/http"
)
func f(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	r = r.WithContext(ctx)
	_ = r.ParseForm()
}
`,
		},
		{
			name: "Clone preserves bound body",
			src: `package p
import (
	"context"
	"net/http"
)
func f(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	r = r.Clone(ctx)
	_ = r.ParseForm()
}
`,
		},
	}
	for _, tc := range sameBody {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanStreamFile("extensions/planted/samebody.go", []byte(tc.src))
			if err != nil {
				t.Fatal(err)
			}
			if len(findings) != 0 {
				t.Fatalf("want 0 findings for same-Body transform, got %v", findings)
			}
		})
	}
}

func TestScanStreamExtensionsDirSkipsTestAndVendor(t *testing.T) {
	root := t.TempDir()
	mustWriteStream(t, filepath.Join(root, "extensions", "example", "client.go"), `package example
import (
	"bufio"
	"net/http"
)
func f(resp *http.Response) {
	_ = bufio.NewScanner(resp.Body)
}
`)
	mustWriteStream(t, filepath.Join(root, "extensions", "example", "client_test.go"), `package example
import (
	"bufio"
	"net/http"
)
func f(resp *http.Response) {
	_ = bufio.NewScanner(resp.Body)
}
`)
	mustWriteStream(t, filepath.Join(root, "extensions", "vendor", "vendored.go"), `package vendor
import (
	"bufio"
	"net/http"
)
func f(resp *http.Response) {
	_ = bufio.NewScanner(resp.Body)
}
`)

	findings, checked, err := ScanStreamExtensionsDir(root)
	if err != nil {
		t.Fatalf("ScanStreamExtensionsDir: %v", err)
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

func mustWriteStream(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestStreamBaselineRatchet(t *testing.T) {
	baseline := map[string]int{
		"extensions/a/client.go": 1,
		"extensions/b/site.go":   2,
	}

	exact := []Finding{
		{File: "extensions/a/client.go", Line: 10, Kind: KindUnboundedStreamBody, Detail: "resp.Body"},
		{File: "extensions/b/site.go", Line: 20, Kind: KindUnboundedFormBody, Detail: "ParseForm"},
		{File: "extensions/b/site.go", Line: 30, Kind: KindUnboundedStreamBody, Detail: "r.Body"},
	}
	if problems := EvaluateStreamBaseline(exact, baseline); len(problems) != 0 {
		t.Fatalf("exact baseline match failed: %v", problems)
	}

	unlisted := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/new/client.go", Line: 12, Kind: KindUnboundedStreamBody, Detail: "resp.Body",
	})
	problems := EvaluateStreamBaseline(unlisted, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/new/client.go") ||
		!strings.Contains(problems[0], "baseline allows 0") ||
		!strings.Contains(problems[0], "MaxBytesReader") {
		t.Fatalf("unlisted file regression not caught: %v", problems)
	}

	grown := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/b/site.go", Line: 40, Kind: KindUnboundedFormBody, Detail: "ParseForm",
	})
	problems = EvaluateStreamBaseline(grown, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/b/site.go") ||
		!strings.Contains(problems[0], "found 3") {
		t.Fatalf("baseline growth not caught: %v", problems)
	}

	shrunk := exact[2:]
	problems = EvaluateStreamBaseline(shrunk, baseline)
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
		if !strings.Contains(p, StreamBaselineFilename) {
			t.Errorf("tighten message must name the baseline file: %s", p)
		}
	}
	if !sawA || !sawB {
		t.Fatalf("missing shrink guidance: a=%v b=%v in %v", sawA, sawB, problems)
	}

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
