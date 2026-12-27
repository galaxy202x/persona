package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// xssGuardFindRepoRoot walks up from the package working directory until it
// finds the repository root. os.Getwd keeps this correct under -trimpath.
func xssGuardFindRepoRoot(t *testing.T) string {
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

// xssGuardLoadBaselineAtBase reads the baseline at a base ref. CI_BASE_SHA and
// BASE_REF take precedence; upstream/main and origin/main are local fallbacks.
// A missing file means this is the introducing PR.
func xssGuardLoadBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	var refs []string
	if sha := strings.TrimSpace(os.Getenv("CI_BASE_SHA")); sha != "" {
		refs = append(refs, sha)
	}
	if ref := strings.TrimSpace(os.Getenv("BASE_REF")); ref != "" {
		refs = append(refs, ref)
	}
	refs = append(refs, "upstream/main", "origin/main")
	for _, ref := range refs {
		out, err := exec.Command("git", "-C", repoRoot, "show", ref+":"+xssGuardBaselinePath).Output()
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

// TestExtensionsNoNewXSS scans the real extensions/ tree and enforces the
// shrink-only baseline. Set UPDATE_XSSGUARD_BASELINE=1 to regenerate it; the
// regeneration never raises an existing count.
func TestExtensionsNoNewXSS(t *testing.T) {
	repoRoot := xssGuardFindRepoRoot(t)
	findings, checked, err := xssGuardScanExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("xssGuardScanExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no non-test Go files under extensions/ were checked")
	}

	baselinePath := filepath.Join(repoRoot, xssGuardBaselinePath)

	if os.Getenv("UPDATE_XSSGUARD_BASELINE") == "1" {
		actual := CountByFile(findings)
		if prev, err := LoadBaseline(baselinePath); err == nil {
			for file, got := range actual {
				if got > prev.Files[file] {
					t.Fatalf("refusing to raise baseline for %s (%d -> %d)", file, prev.Files[file], got)
				}
			}
		}
		if prev, ok := xssGuardLoadBaselineAtBase(t, repoRoot); ok {
			for file, got := range actual {
				if got > prev.Files[file] {
					t.Fatalf("refusing to raise baseline for %s (%d -> %d) vs base", file, prev.Files[file], got)
				}
			}
		}
		baseline := Baseline{Description: xssGuardBaselineDescription, Files: actual}
		raw, err := json.MarshalIndent(baseline, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(baselinePath, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s with %d finding(s) across %d file(s)", xssGuardBaselineFilename, len(findings), len(actual))
		return
	}

	baseline, err := LoadBaseline(baselinePath)
	if err != nil {
		t.Fatalf("LoadBaseline: %v", err)
	}
	t.Logf("checked %d non-test Go files under extensions/: %d XSS finding(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	if prev, ok := xssGuardLoadBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	problems, notices := xssGuardEvaluateBaseline(findings, baseline.Files)
	for _, notice := range notices {
		t.Log(notice)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

func xssGuardScanSrc(t *testing.T, src string) []Finding {
	t.Helper()
	findings, err := xssGuardScanFile("extensions/x/x.go", []byte(src))
	if err != nil {
		t.Fatalf("scan source: %v\nsource:\n%s", err, src)
	}
	return findings
}

func xssGuardCountByKind(findings []Finding) map[FindingKind]int {
	out := map[FindingKind]int{}
	for _, f := range findings {
		out[f.Kind]++
	}
	return out
}

func xssGuardAssertCounts(t *testing.T, name string, src string, want map[FindingKind]int) {
	t.Helper()
	got := xssGuardCountByKind(xssGuardScanSrc(t, src))
	if len(got) != len(want) {
		t.Fatalf("%s: got kinds %v, want %v; findings: %+v", name, got, want, xssGuardScanSrc(t, src))
	}
	for kind, n := range want {
		if got[kind] != n {
			t.Fatalf("%s: kind %q got %d, want %d (all=%v)", name, kind, got[kind], n, got)
		}
	}
}

const xssGuardHTMLHeader = `w.Header().Set("Content-Type", "text/html; charset=utf-8")`

func TestXSSGuardUnsafeTrustCasts(t *testing.T) {
	dynamic := map[FindingKind]int{xssGuardKindUnsafeTrustCast: 1}

	for _, fn := range []string{"HTML", "JS", "JSStr", "CSS", "HTMLAttr", "URL", "Srcset"} {
		src := "package x\nimport \"html/template\"\nfunc f(s string){ _ = template." + fn + "(s) }\n"
		xssGuardAssertCounts(t, "dynamic "+fn, src, dynamic)
	}

	xssGuardAssertCounts(t, "string literal exempt", `package x
import "html/template"
func f(){ _ = template.HTML("<b>safe literal</b>") }`, nil)

	xssGuardAssertCounts(t, "package string const exempt", `package x
import "html/template"
const safeMarkup = "<b>safe</b>"
var trusted = template.HTML(safeMarkup)`, nil)

	xssGuardAssertCounts(t, "constant concatenation exempt", `package x
import "html/template"
const a = "<b>"
const b = "</b>"
var trusted = template.HTML(a + b)`, nil)

	xssGuardAssertCounts(t, "local string const exempt", `package x
import "html/template"
func f(){ const x = "<i>"; _ = template.HTML(x) }`, nil)

	xssGuardAssertCounts(t, "import alias", `package x
import tmpl "html/template"
func f(s string){ _ = tmpl.JS(s) }`, dynamic)

	xssGuardAssertCounts(t, "dot import", `package x
import . "html/template"
func f(s string){ _ = HTML(s) }`, dynamic)

	xssGuardAssertCounts(t, "parameter shadows package", `package x
import "html/template"
func f(template string){ _ = template.HTML("<b>x</b>") }`, nil)

	xssGuardAssertCounts(t, "local var shadows package", `package x
import "html/template"
func f(){ template := "not the package"; _ = template.HTML("<b>x</b>") }`, nil)

	// A text/template package must not be mistaken for html/template.
	xssGuardAssertCounts(t, "text template has no HTML cast", `package x
import "text/template"
func f(s string){ _ = template.HTML(s) }`, nil)
}

func TestXSSGuardTextTemplateHTMLResponses(t *testing.T) {
	textTmpl := `package x
import ("net/http"; "text/template")
var page = template.Must(template.New("page").Parse("{{.Name}}"))
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
`

	xssGuardAssertCounts(t, "direct Execute to writer", textTmpl+`
	page.Execute(w, nil)
}`, map[FindingKind]int{xssGuardKindTextTemplateHTML: 1})

	xssGuardAssertCounts(t, "ExecuteTemplate to writer", textTmpl+`
	page.ExecuteTemplate(w, "page", nil)
}`, map[FindingKind]int{xssGuardKindTextTemplateHTML: 1})

	xssGuardAssertCounts(t, "buffer flushed to writer", `package x
import ("bytes"; "net/http"; "text/template")
var page = template.Must(template.New("page").Parse("{{.Name}}"))
func h(w http.ResponseWriter, r *http.Request) {
	`+xssGuardHTMLHeader+`
	var b bytes.Buffer
	page.Execute(&b, nil)
	w.Write(b.Bytes())
}`, map[FindingKind]int{xssGuardKindTextTemplateHTML: 1})

	xssGuardAssertCounts(t, "buffer without flush is not a response write", `package x
import ("bytes"; "net/http"; "text/template")
var page = template.Must(template.New("page").Parse("{{.Name}}"))
func h(w http.ResponseWriter, r *http.Request) {
	`+xssGuardHTMLHeader+`
	var b bytes.Buffer
	page.Execute(&b, nil)
	_ = b.String()
}`, nil)

	xssGuardAssertCounts(t, "application/json handler is out of scope", `package x
import ("net/http"; "text/template")
var page = template.Must(template.New("page").Parse("{{.Name}}"))
func h(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	page.Execute(w, nil)
}`, nil)

	xssGuardAssertCounts(t, "html/template execution is safe", `package x
import ("net/http"; "html/template")
var page = template.Must(template.New("page").Parse("<h1>{{.Name}}</h1>"))
func h(w http.ResponseWriter) {
	`+xssGuardHTMLHeader+`
	page.Execute(w, nil)
}`, nil)

	xssGuardAssertCounts(t, "html/template alias execution is safe", `package x
import ("net/http"; ht "html/template")
var page = ht.Must(ht.New("page").Parse("<h1>{{.Name}}</h1>"))
func h(w http.ResponseWriter) {
	`+xssGuardHTMLHeader+`
	page.Execute(w, nil)
}`, nil)
}

func TestXSSGuardUnescapedHTMLWrites(t *testing.T) {
	htmlPrefix := "package x\nimport (\"fmt\"; \"net/http\")\nfunc h(w http.ResponseWriter, r *http.Request) {\n\t" + xssGuardHTMLHeader + "\n"
	want := map[FindingKind]int{xssGuardKindUnescapedWrite: 1}

	xssGuardAssertCounts(t, "Fprintf URL query", htmlPrefix+`fmt.Fprintf(w, "<p>%s</p>", r.URL.Query().Get("q"))
}`, want)

	xssGuardAssertCounts(t, "Fprintln FormValue", htmlPrefix+`fmt.Fprintln(w, r.FormValue("q"))
}`, want)

	xssGuardAssertCounts(t, "Fprint Header value", htmlPrefix+`fmt.Fprint(w, r.Header.Get("X-Token"))
}`, want)

	xssGuardAssertCounts(t, "Fprintf PathValue", htmlPrefix+`fmt.Fprintf(w, "%s", r.PathValue("id"))
}`, want)

	xssGuardAssertCounts(t, "concatenated dynamic", htmlPrefix+`fmt.Fprint(w, "prefix=" + r.URL.Path)
}`, want)

	xssGuardAssertCounts(t, "io.WriteString", `package x
import ("io"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	`+xssGuardHTMLHeader+`
	io.WriteString(w, r.URL.Path)
}`, want)

	xssGuardAssertCounts(t, "w.Write byte slice", `package x
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	`+xssGuardHTMLHeader+`
	w.Write([]byte(r.FormValue("q")))
}`, want)

	// Case-insensitive Content-Type with charset is still HTML.
	xssGuardAssertCounts(t, "uppercase content type", `package x
import "fmt"
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "TEXT/HTML")
	fmt.Fprint(w, r.URL.Path)
}`, want)

	// Encoders exempt the dynamic value.
	xssGuardAssertCounts(t, "html.EscapeString inline", `package x
import ("html"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	`+xssGuardHTMLHeader+`
	w.Write([]byte(html.EscapeString(r.URL.Query().Get("q"))))
}`, nil)

	xssGuardAssertCounts(t, "html.EscapeString variable", `package x
import ("fmt"; "html"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	`+xssGuardHTMLHeader+`
	e := html.EscapeString(r.URL.Query().Get("q"))
	fmt.Fprint(w, e)
}`, nil)

	xssGuardAssertCounts(t, "url.PathEscape", `package x
import ("fmt"; "net/http"; "net/url")
func h(w http.ResponseWriter, r *http.Request) {
	`+xssGuardHTMLHeader+`
	fmt.Fprint(w, url.PathEscape(r.URL.Path))
}`, nil)

	xssGuardAssertCounts(t, "url.QueryEscape inline", `package x
import ("fmt"; "net/http"; "net/url")
func h(w http.ResponseWriter, r *http.Request) {
	`+xssGuardHTMLHeader+`
	fmt.Fprint(w, url.QueryEscape(r.URL.RawQuery))
}`, nil)

	xssGuardAssertCounts(t, "json.Marshal variable", `package x
import ("encoding/json"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	`+xssGuardHTMLHeader+`
	b, _ := json.Marshal(r.Header)
	w.Write(b)
}`, nil)

	// Static and numeric/boolean formatting must never be flagged.
	xssGuardAssertCounts(t, "static literal", htmlPrefix+`fmt.Fprint(w, "<p>static</p>")
}`, nil)

	xssGuardAssertCounts(t, "numeric and bool verbs", `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, n int, ok bool) {
	`+xssGuardHTMLHeader+`
	fmt.Fprintf(w, "n=%d ok=%t", n, ok)
}`, nil)

	xssGuardAssertCounts(t, "len numeric verb", htmlPrefix+`fmt.Fprintf(w, "len=%d", len(r.URL.Path))
}`, nil)

	// Branch merging: safe on every path is exempt; safe on only one path is not.
	xssGuardAssertCounts(t, "escaped on both branches", `package x
import ("fmt"; "html"; "net/http")
func h(w http.ResponseWriter, r *http.Request, c bool) {
	`+xssGuardHTMLHeader+`
	q := r.URL.Query().Get("q")
	var e string
	if c {
		e = html.EscapeString(q)
	} else {
		e = html.EscapeString(q)
	}
	fmt.Fprint(w, e)
}`, nil)

	xssGuardAssertCounts(t, "escaped on one branch only", `package x
import ("fmt"; "html"; "net/http")
func h(w http.ResponseWriter, r *http.Request, c bool) {
	`+xssGuardHTMLHeader+`
	q := r.URL.Query().Get("q")
	e := q
	if c {
		e = html.EscapeString(q)
	}
	fmt.Fprint(w, e)
}`, want)

	// The rule is scoped to text/html handlers; JSON handlers are not checked.
	xssGuardAssertCounts(t, "json handler dynamic write out of scope", `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, r.URL.Path)
}`, nil)
}

func TestXSSGuardImportAliasesAndDots(t *testing.T) {
	want := map[FindingKind]int{xssGuardKindUnescapedWrite: 1}

	xssGuardAssertCounts(t, "fmt alias", `package x
import (f "fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	`+xssGuardHTMLHeader+`
	f.Fprint(w, r.URL.Path)
}`, want)

	xssGuardAssertCounts(t, "net/http alias", `package x
import ("fmt"; h "net/http")
func handler(w h.ResponseWriter, r *h.Request) {
	`+xssGuardHTMLHeader+`
	fmt.Fprint(w, r.URL.Path)
}`, want)

	xssGuardAssertCounts(t, "dot fmt", `package x
import (. "fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	`+xssGuardHTMLHeader+`
	Fprintf(w, "%s", r.URL.Query().Get("q"))
}`, want)

	xssGuardAssertCounts(t, "dot io", `package x
import (. "io"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	`+xssGuardHTMLHeader+`
	WriteString(w, r.URL.Path)
}`, want)

	// A locally shadowed html package must not be trusted as an encoder.
	xssGuardAssertCounts(t, "shadowed html encoder not trusted", `package x
import ("html"; "net/http")
func h(w http.ResponseWriter, r *http.Request, html int) {
	`+xssGuardHTMLHeader+`
	w.Write([]byte(html.EscapeString(r.URL.Path)))
}`, want)
}

func TestXSSGuardEvaluateBaseline(t *testing.T) {
	findings := []Finding{
		{File: "extensions/a/x.go", Line: 1, Kind: xssGuardKindUnsafeTrustCast, Detail: "one"},
		{File: "extensions/a/x.go", Line: 2, Kind: xssGuardKindUnescapedWrite, Detail: "two"},
		{File: "extensions/b/y.go", Line: 3, Kind: xssGuardKindTextTemplateHTML, Detail: "three"},
	}

	problems, notices := xssGuardEvaluateBaseline(findings, map[string]int{
		"extensions/a/x.go": 1,
		"extensions/b/y.go": 3,
	})
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/a/x.go") {
		t.Fatalf("expected one over-baseline problem for a/x.go, got %v", problems)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "extensions/b/y.go") {
		t.Fatalf("expected one improvement notice for b/y.go, got %v", notices)
	}

	// A file with no baseline entry is blocked.
	problems, _ = xssGuardEvaluateBaseline(findings, map[string]int{})
	if len(problems) != 2 {
		t.Fatalf("expected two problems for unlisted files, got %v", problems)
	}
}

func TestXSSGuardBaselineDelta(t *testing.T) {
	prev := map[string]int{"extensions/a/x.go": 2, "extensions/b/y.go": 1}
	// Counts may stay equal or decrease; removing an entry is allowed.
	next := map[string]int{"extensions/a/x.go": 1}
	if problems := EvaluateBaselineDelta(prev, next); len(problems) != 0 {
		t.Fatalf("expected shrink-only delta to pass, got %v", problems)
	}

	raised := map[string]int{"extensions/a/x.go": 3}
	if problems := EvaluateBaselineDelta(prev, raised); len(problems) != 1 {
		t.Fatalf("expected one rise problem, got %v", problems)
	}

	// Adding a new entry to an existing baseline is a rise from zero.
	added := map[string]int{"extensions/c/z.go": 1}
	if problems := EvaluateBaselineDelta(prev, added); len(problems) != 1 {
		t.Fatalf("expected one new-entry problem, got %v", problems)
	}
}

// TestXSSGuardP1Dataflow covers the review-round dataflow gaps: dynamic
// formats, constant shadowing, bare byte writes, multi-return errors, template
// type/constructor forms, buffer flushes, closure isolation and control flow.
func TestXSSGuardP1Dataflow(t *testing.T) {
	wantWrite := map[FindingKind]int{xssGuardKindUnescapedWrite: 1}
	wantTemplate := map[FindingKind]int{xssGuardKindTextTemplateHTML: 1}
	wantCast := map[FindingKind]int{xssGuardKindUnsafeTrustCast: 1}

	cases := []struct {
		name string
		src  string
		want map[FindingKind]int
	}{
		{
			name: "dynamic format string is itself reported",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	fmt.Fprintf(w, r.URL.Path)
}`,
			want: wantWrite,
		},
		{
			name: "percent c is a dangerous verb",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	fmt.Fprintf(w, "%c", r.URL.Path)
}`,
			want: wantWrite,
		},
		{
			name: "explicit index verb checks arguments conservatively",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	fmt.Fprintf(w, "%[1]s", r.URL.Path)
}`,
			want: wantWrite,
		},
		{
			name: "star width checks every argument",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	fmt.Fprintf(w, "%*s", 3, r.URL.Path)
}`,
			want: wantWrite,
		},
		{
			name: "extra format arguments are checked",
			src: `package x
import ("fmt"; "html"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	fmt.Fprintf(w, "%s", html.EscapeString(r.URL.Path), r.URL.RawQuery)
}`,
			want: wantWrite,
		},
		{
			name: "Content-Type constant resolves to its string value",
			src: `package x
import ("fmt"; "net/http")
const htmlContentType = "text/html"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", htmlContentType)
	fmt.Fprint(w, r.URL.Path)
}`,
			want: wantWrite,
		},
		{
			name: "chained package constants resolve to the header value",
			src: `package x
import ("fmt"; "net/http")
const mediaType = "text/"
const htmlContentType = mediaType + "html; charset=utf-8"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", htmlContentType)
	fmt.Fprint(w, r.URL.Path)
}`,
			want: wantWrite,
		},
		{
			name: "local shadowing variable is not a package string constant",
			src: `package x
import "html/template"
const safeMarkup = "<b>safe</b>"
func h(safeMarkup string) {
	_ = template.HTML(safeMarkup)
}`,
			want: wantCast,
		},
		{
			name: "bare byte slice variable write is checked",
			src: `package x
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	b := []byte(r.URL.Path)
	w.Write(b)
}`,
			want: wantWrite,
		},
		{
			name: "multi-return error result is unknown",
			src: `package x
import ("encoding/json"; "fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	b, err := json.Marshal(r.Header)
	fmt.Fprint(w, err)
	_ = b
}`,
			want: wantWrite,
		},
		{
			name: "template parameter type marks text template",
			src: `package x
import ("net/http"; "text/template")
func h(w http.ResponseWriter, page *template.Template) {
	` + xssGuardHTMLHeader + `
	page.Execute(w, nil)
}`,
			want: wantTemplate,
		},
		{
			name: "package-level typed template variable is recognized",
			src: `package x
import ("net/http"; "text/template")
var page *template.Template
func h(w http.ResponseWriter) {
	` + xssGuardHTMLHeader + `
	page.Execute(w, nil)
}`,
			want: wantTemplate,
		},
		{
			name: "ParseFiles constructs a recognized template",
			src: `package x
import ("net/http"; "text/template")
var page = template.Must(template.ParseFiles("page.html"))
func h(w http.ResponseWriter) {
	` + xssGuardHTMLHeader + `
	page.Execute(w, nil)
}`,
			want: wantTemplate,
		},
		{
			name: "io.WriteString of buffer flush is a template sink",
			src: `package x
import ("bytes"; "io"; "net/http"; "text/template")
var page = template.Must(template.New("page").Parse("{{.}}"))
func h(w http.ResponseWriter) {
	` + xssGuardHTMLHeader + `
	var b bytes.Buffer
	page.Execute(&b, nil)
	io.WriteString(w, b.String())
}`,
			want: wantTemplate,
		},
		{
			name: "fmt.Fprint of buffer flush is a template sink",
			src: `package x
import ("bytes"; "fmt"; "net/http"; "text/template")
var page = template.Must(template.New("page").Parse("{{.}}"))
func h(w http.ResponseWriter) {
	` + xssGuardHTMLHeader + `
	var b bytes.Buffer
	page.Execute(&b, nil)
	fmt.Fprint(w, b.String())
}`,
			want: wantTemplate,
		},
		{
			name: "closure content type does not leak to outer function",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	fmt.Fprint(w, r.URL.Path)
	http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		` + xssGuardHTMLHeader + `
		fmt.Fprint(w, r.URL.Path)
	}).ServeHTTP(w, r)
}`,
			want: wantWrite,
		},
		{
			name: "package-level handler closure is scanned",
			src: `package x
import ("fmt"; "net/http")
var handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	fmt.Fprint(w, r.URL.Path)
})`,
			want: wantWrite,
		},
		{
			name: "request header set does not make response HTML",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	r.Header.Set("Content-Type", "text/html")
	fmt.Fprint(w, r.URL.Path)
}`,
			want: nil,
		},
		{
			name: "indexed response header write is recognized",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	w.Header()["Content-Type"] = []string{"text/html; charset=utf-8"}
	fmt.Fprint(w, r.URL.Path)
}`,
			want: wantWrite,
		},
		{
			name: "select merge trusts value escaped on every branch",
			src: `package x
import ("fmt"; "html"; "net/http")
func h(w http.ResponseWriter, r *http.Request, ch chan int) {
	` + xssGuardHTMLHeader + `
	q := r.URL.Query().Get("q")
	var e string
	select {
	case <-ch:
		e = html.EscapeString(q)
	case <-ch:
		e = html.EscapeString(q)
	}
	fmt.Fprint(w, e)
}`,
			want: nil,
		},
		{
			name: "select merge flags value unsafe on one branch",
			src: `package x
import ("fmt"; "html"; "net/http")
func h(w http.ResponseWriter, r *http.Request, ch chan int) {
	` + xssGuardHTMLHeader + `
	q := r.URL.Query().Get("q")
	e := q
	select {
	case <-ch:
		e = html.EscapeString(q)
	case <-ch:
		e = q
	}
	fmt.Fprint(w, e)
}`,
			want: wantWrite,
		},
		{
			name: "loop back-edge with escaped value stays safe",
			src: `package x
import ("fmt"; "html"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	q := r.URL.Query().Get("q")
	e := html.EscapeString(q)
	for i := 0; i < 3; i++ {
		fmt.Fprint(w, e)
		e = html.EscapeString(q)
	}
}`,
			want: nil,
		},
		{
			name: "loop back-edge with unsafe body assignment is tainted",
			src: `package x
import ("fmt"; "html"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	q := r.URL.Query().Get("q")
	e := html.EscapeString(q)
	for i := 0; i < 3; i++ {
		fmt.Fprint(w, e)
		e = r.URL.Path
	}
}`,
			want: wantWrite,
		},
		{
			name: "unsafe post statement assignment is tainted",
			src: `package x
import ("fmt"; "html"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	q := r.URL.Query().Get("q")
	e := html.EscapeString(q)
	for i := 0; i < 3; e = r.URL.Path {
		fmt.Fprint(w, e)
		i++
	}
}`,
			want: wantWrite,
		},
		{
			name: "ordinary non-template buffer write is reported",
			src: `package x
import ("bytes"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	var buf bytes.Buffer
	buf.WriteString(r.URL.Path)
	w.Write(buf.Bytes())
}`,
			want: wantWrite,
		},
		{
			name: "dynamic concatenation with template buffer is reported",
			src: `package x
import ("bytes"; "net/http"; "text/template")
var page = template.Must(template.New("page").Parse("{{.}}"))
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	var b bytes.Buffer
	page.Execute(&b, nil)
	w.Write([]byte(b.String() + r.URL.Path))
}`,
			want: map[FindingKind]int{
				xssGuardKindTextTemplateHTML: 1,
				xssGuardKindUnescapedWrite:   1,
			},
		},
		{
			name: "flagged star width is detected",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	fmt.Fprintf(w, "%-*s", 10, r.URL.Path)
}`,
			want: wantWrite,
		},
		{
			name: "range key and value are dynamic",
			src: `package x
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	for _, v := range r.Header {
		w.Write([]byte(v[0]))
	}
}`,
			want: wantWrite,
		},
		{
			name: "predeclared booleans are safe",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter) {
	` + xssGuardHTMLHeader + `
	fmt.Fprint(w, true, false)
}`,
			want: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			xssGuardAssertCounts(t, tc.name, tc.src, tc.want)
		})
	}
}

// TestXSSGuardP2Review covers the ma-review P2 findings: tuple var
// declarations, numeric verbs with non-numeric strings, header alias
// declarations, and package-template fallback shadowing.
func TestXSSGuardP2Review(t *testing.T) {
	wantWrite := map[FindingKind]int{xssGuardKindUnescapedWrite: 1}

	cases := []struct {
		name string
		src  string
		want map[FindingKind]int
	}{
		{
			name: "tuple var declaration only first result gets call type",
			src: `package x
import ("fmt"; "net/http"; "strconv")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	q := r.URL.Query().Get("q")
	var n, err = strconv.Atoi(q)
	fmt.Fprintf(w, "%d", n)
	fmt.Fprint(w, err)
}`,
			want: wantWrite,
		},
		{
			name: "percent d with dynamic string is reported",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	s := r.FormValue("q")
	fmt.Fprintf(w, "%d", s)
}`,
			want: wantWrite,
		},
		{
			name: "var header alias is recognized for content type",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	var h = w.Header()
	h.Set("Content-Type", "text/html")
	fmt.Fprint(w, r.URL.Path)
}`,
			want: wantWrite,
		},
		{
			name: "local template shadows package template without fallback",
			src: `package x
import ("net/http"; "text/template")
var page = template.Must(template.New("page").Parse("{{.}}"))
func getTextTemplate() *template.Template { return page }
func h(w http.ResponseWriter) {
	page := getTextTemplate()
	w.Header().Set("Content-Type", "text/html")
	page.Execute(w, nil)
}`,
			want: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			xssGuardAssertCounts(t, tc.name, tc.src, tc.want)
		})
	}
}

// TestXSSGuardP4Review covers multi-hop loop back-edges and indices placed
// after width/precision in printf formats.
func TestXSSGuardP4Review(t *testing.T) {
	wantWrite := map[FindingKind]int{xssGuardKindUnescapedWrite: 1}

	cases := []struct {
		name string
		src  string
		want map[FindingKind]int
	}{
		{
			name: "multi-hop loop copy chain propagates taint",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	a := "ok"
	b := "ok"
	for i := 0; i < 3; i++ {
		fmt.Fprint(w, a)
		a = b
		b = r.URL.Path
	}
}`,
			want: wantWrite,
		},
		{
			name: "index after width forces conservative arguments with T verb",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	q := r.URL.Path
	fmt.Fprintf(w, "%10[2]s %T", "prefix", q)
}`,
			want: wantWrite,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			xssGuardAssertCounts(t, tc.name, tc.src, tc.want)
		})
	}
}

// TestXSSGuardP5Review covers range clause participation in loop back-edge
// taint and loop-local shadowing that must not leak to outer variables.
func TestXSSGuardP5Review(t *testing.T) {
	wantWrite := map[FindingKind]int{xssGuardKindUnescapedWrite: 1}

	cases := []struct {
		name string
		src  string
		want map[FindingKind]int
	}{
		{
			name: "reused range variable feeds carried value across iterations",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	a := "safe"
	b := "safe"
	for _, b = range r.URL.Query()["q"] {
		fmt.Fprint(w, a)
		a = b
	}
}`,
			want: wantWrite,
		},
		{
			name: "short declaration range value written inside loop is reported",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	for _, v := range r.URL.Query()["q"] {
		fmt.Fprint(w, v)
	}
}`,
			want: wantWrite,
		},
		{
			name: "short declaration range shadows outer variable without leaking",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	a := "safe"
	for _, a := range r.URL.Query()["q"] {
		_ = a
	}
	fmt.Fprint(w, a)
}`,
			want: nil,
		},
		{
			name: "for init short declaration shadows outer variable without leaking",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	a := "safe"
	for a := r.URL.Path; len(a) > 0; a = a[1:] {
		_ = a
	}
	fmt.Fprint(w, a)
}`,
			want: nil,
		},
		{
			name: "for init assignment to outer variable updates loop state",
			src: `package x
import ("fmt"; "net/http")
func h(w http.ResponseWriter, r *http.Request) {
	` + xssGuardHTMLHeader + `
	a := r.URL.Path
	for a = "safe"; a != ""; {
	}
	fmt.Fprint(w, a)
}`,
			want: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			xssGuardAssertCounts(t, tc.name, tc.src, tc.want)
		})
	}
}
