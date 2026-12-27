package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// resCloseTestRoot is the repository root as seen from tools/httpguard when
// go test runs with or without -trimpath. The relative path keeps tests
// working under trimmed builds and different checkout locations.
func resCloseTestRoot() string {
	return filepath.Join("..", "..")
}

func resCloseScan(t *testing.T, src string) []Finding {
	t.Helper()
	findings, err := ScanResCloseFile("extensions/example/client.go", []byte(src))
	if err != nil {
		t.Fatalf("ScanResCloseFile: %v", err)
	}
	return findings
}

func resCloseAssertNoFinding(t *testing.T, name, src string) {
	t.Helper()
	findings := resCloseScan(t, src)
	if len(findings) != 0 {
		t.Fatalf("%s: expected no findings, got %+v", name, findings)
	}
}

func resCloseAssertOneFinding(t *testing.T, name, src, contains string) Finding {
	t.Helper()
	findings := resCloseScan(t, src)
	if len(findings) != 1 {
		t.Fatalf("%s: expected exactly 1 finding, got %d: %+v", name, len(findings), findings)
	}
	if contains != "" && !strings.Contains(findings[0].Detail, contains) {
		t.Fatalf("%s: finding detail %q does not contain %q", name, findings[0].Detail, contains)
	}
	return findings[0]
}

const resCloseSamplePreamble = `package example

import (
	"io"
	"net/http"
)

`

func resCloseDoLeakFunc(body string) string {
	return resCloseSamplePreamble + `func f(c *http.Client, req *http.Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
` + body + `
	return nil
}
`
}

func TestResCloseDetectsUngardedDo(t *testing.T) {
	f := resCloseAssertOneFinding(t, "plain leak",
		resCloseDoLeakFunc(`_ = resp.StatusCode`), "not closed")
	if f.Line == 0 {
		t.Fatal("finding must carry the producer line")
	}
}

func TestResCloseDetectsPackageHelpersAndDefaultClient(t *testing.T) {
	src := resCloseSamplePreamble + `func get(req *http.Request) error {
	resp, err := http.Get("https://example.invalid")
	if err != nil {
		return err
	}
	_ = resp.StatusCode
	return nil
}

func head(req *http.Request) error {
	resp, err := http.Head("https://example.invalid")
	if err != nil {
		return err
	}
	_ = resp.StatusCode
	return nil
}

func defaultClient(req *http.Request) error {
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	_ = resp.StatusCode
	return nil
}
`
	findings := resCloseScan(t, src)
	if len(findings) != 3 {
		t.Fatalf("expected Get/Head/DefaultClient findings, got %d: %+v", len(findings), findings)
	}
}

func TestResCloseAliasAndDotImport(t *testing.T) {
	aliased := `package example

import h "net/http"

func f(c *h.Client, req *h.Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return nil
}
`
	resCloseAssertNoFinding(t, "alias import", aliased)

	dot := `package example

import . "net/http"

func f(c *Client, req *Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return nil
}
`
	resCloseAssertNoFinding(t, "dot import", dot)

	dotLeak := strings.Replace(dot, "defer resp.Body.Close()\n\treturn nil", "_ = resp.StatusCode\n\treturn nil", 1)
	resCloseAssertOneFinding(t, "dot import leak", dotLeak, "not closed")
}

func TestResCloseStructFieldClient(t *testing.T) {
	src := resCloseSamplePreamble + `type api struct {
	http *http.Client
}

func (a *api) f(req *http.Request) error {
	res, err := a.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return nil
}
`
	resCloseAssertNoFinding(t, "struct field client", src)

	leak := strings.Replace(src, "defer res.Body.Close()", "_ = res.StatusCode", 1)
	resCloseAssertOneFinding(t, "struct field leak", leak, "not closed")
}

func TestResCloseDeferCloseVariants(t *testing.T) {
	resCloseAssertNoFinding(t, "direct defer", resCloseDoLeakFunc(`defer resp.Body.Close()`))

	resCloseAssertNoFinding(t, "defer closure", resCloseDoLeakFunc(`defer func() { _ = resp.Body.Close() }()`))

	resCloseAssertNoFinding(t, "defer copy then explicit close", resCloseDoLeakFunc(`defer io.Copy(io.Discard, resp.Body)
	resp.Body.Close()`))

	resCloseAssertNoFinding(t, "body alias", resCloseDoLeakFunc(`body := resp.Body
	defer body.Close()`))

	resCloseAssertNoFinding(t, "explicit close", resCloseDoLeakFunc(`resp.Body.Close()`))
}

func TestResCloseHalfBranchCloseReported(t *testing.T) {
	src := resCloseSamplePreamble + `func f(c *http.Client, req *http.Request, cond bool) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	if cond {
		resp.Body.Close()
	}
	return nil
}
`
	resCloseAssertOneFinding(t, "only one branch closes", src, "not closed")

	both := strings.Replace(src, `if cond {
		resp.Body.Close()
	}`, `if cond {
		resp.Body.Close()
	} else {
		resp.Body.Close()
	}`, 1)
	resCloseAssertNoFinding(t, "both branches close", both)
}

func TestResCloseSwitchAndSelectIsolation(t *testing.T) {
	switchOpen := resCloseSamplePreamble + `func f(c *http.Client, req *http.Request, n int) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	switch n {
	case 1:
		resp.Body.Close()
	case 2:
	}
	return nil
}
`
	resCloseAssertOneFinding(t, "switch open case", switchOpen, "not closed")

	switchAll := strings.Replace(switchOpen, `case 2:
	}`, `case 2:
		resp.Body.Close()
	default:
		resp.Body.Close()
	}`, 1)
	resCloseAssertNoFinding(t, "switch all cases close", switchAll)

	// fallthrough closes on the carried path, but the empty case is also
	// directly reachable; the direct entry leaves the body open.
	fallthroughSrc := resCloseSamplePreamble + `func f(c *http.Client, req *http.Request, n int) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	switch n {
	case 1:
		resp.Body.Close()
		fallthrough
	case 2:
	}
	return nil
}
`
	resCloseAssertOneFinding(t, "fallthrough direct entry", fallthroughSrc, "not closed")

	selectOpen := resCloseSamplePreamble + `func f(c *http.Client, req *http.Request, ch chan int) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	select {
	case <-ch:
		resp.Body.Close()
	case <-ch:
	}
	return nil
}
`
	resCloseAssertOneFinding(t, "select open case", selectOpen, "not closed")

	selectAll := strings.Replace(selectOpen, `case <-ch:
	}`, `case <-ch:
		resp.Body.Close()
	}`, 1)
	resCloseAssertNoFinding(t, "select all cases close", selectAll)
}

func TestResCloseReassignmentReportsOldValueFirst(t *testing.T) {
	src := resCloseSamplePreamble + `func f(c *http.Client, req *http.Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	resp, err = c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return nil
}
`
	findings := resCloseScan(t, src)
	if len(findings) != 1 {
		t.Fatalf("expected one overwrite finding, got %+v", findings)
	}
	if !strings.Contains(findings[0].Detail, "reassigned/overwritten") {
		t.Fatalf("expected overwrite detail, got %q", findings[0].Detail)
	}
	// The old response was produced at the first call; the finding must be
	// emitted before analysis of the new value's own lifetime.
	firstDo := strings.Index(src, "c.Do(req)")
	wantLine := strings.Count(src[:firstDo], "\n") + 1
	if findings[0].Line != wantLine {
		t.Fatalf("expected finding on first Do line %d, got line %d", wantLine, findings[0].Line)
	}
}

func TestResCloseClosureHandlerLeak(t *testing.T) {
	src := resCloseSamplePreamble + `func f(c *http.Client, req *http.Request) {
	go func() {
		resp, err := c.Do(req)
		_ = err
		_ = resp.StatusCode
	}()
}
`
	findings := resCloseScan(t, src)
	if len(findings) != 1 || !strings.Contains(findings[0].Detail, "closure") {
		t.Fatalf("expected one closure finding, got %+v", findings)
	}

	closed := strings.Replace(src, `_ = resp.StatusCode`, `defer resp.Body.Close()
	_ = resp.StatusCode`, 1)
	resCloseAssertNoFinding(t, "closure closes", closed)
}

func TestResCloseBlankIdentifierDiscard(t *testing.T) {
	src := resCloseSamplePreamble + `func f(c *http.Client, req *http.Request) {
	_, err := c.Do(req)
	_ = err
}
`
	findings := resCloseScan(t, src)
	if len(findings) != 1 || !strings.Contains(findings[0].Detail, "blank identifier") {
		t.Fatalf("expected blank-identifier finding, got %+v", findings)
	}

	// Assigning an existing response to the blank identifier is not a new
	// producer and must not be reported as a discard leak.
	alias := resCloseSamplePreamble + `func f(c *http.Client, req *http.Request) {
	resp, err := c.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	_ = resp
}
`
	resCloseAssertNoFinding(t, "blank alias", alias)
}

func TestResCloseReturnTransfersOwnership(t *testing.T) {
	resCloseAssertNoFinding(t, "explicit return", resCloseSamplePreamble+`func f(c *http.Client, req *http.Request) (*http.Response, error) {
	return c.Do(req)
}
`)

	named := resCloseSamplePreamble + `func f(c *http.Client, req *http.Request) (resp *http.Response, err error) {
	resp, err = c.Do(req)
	if err != nil {
		return nil, err
	}
	return resp, nil
}
`
	resCloseAssertNoFinding(t, "named return explicit", named)

	bare := resCloseSamplePreamble + `func f(c *http.Client, req *http.Request) (resp *http.Response, err error) {
	resp, err = c.Do(req)
	if err != nil {
		return
	}
	return
}
`
	resCloseAssertNoFinding(t, "bare named return", bare)
}

func TestResCloseClosingHelperTransfer(t *testing.T) {
	src := resCloseSamplePreamble + `func closeIt(resp *http.Response) {
	defer resp.Body.Close()
}

func f(c *http.Client, req *http.Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	closeIt(resp)
	return nil
}
`
	resCloseAssertNoFinding(t, "closing helper", src)

	// A helper that only reads the body does not take ownership.
	reader := resCloseSamplePreamble + `func readIt(resp *http.Response) int {
	return resp.StatusCode
}

func f(c *http.Client, req *http.Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	_ = readIt(resp)
	return nil
}
`
	resCloseAssertOneFinding(t, "non-closing helper", reader, "not closed")
}

func TestResCloseNonHTTPClientDoIgnored(t *testing.T) {
	src := `package example

import "sync"

func f(o *sync.Once) {
	o.Do(func() {})
}

type fakeClient struct{}

func (f *fakeClient) Do(*http.Request) *http.Response { return nil }
`
	// The second snippet references net/http; add the import.
	src = strings.Replace(src, `import "sync"`, `import (
	"net/http"
	"sync"
)`, 1)
	resCloseAssertNoFinding(t, "sync.Once and non-http receiver", src)
}

func TestResCloseCrossFileStructFieldIndex(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "extensions", "example")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	resCloseMustWrite(t, filepath.Join(dir, "client.go"), `package example

import "net/http"

type api struct {
	http *http.Client
}
`)
	resCloseMustWrite(t, filepath.Join(dir, "actions.go"), `package example

import "net/http"

func (a *api) leak(req *http.Request) error {
	resp, err := a.http.Do(req)
	if err != nil {
		return err
	}
	_ = resp.StatusCode
	return nil
}
`)
	resCloseMustWrite(t, filepath.Join(dir, "actions_test.go"), `package example
`)

	findings, checked, err := ScanResCloseExtensionsDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if checked != 2 {
		t.Fatalf("checked %d files, want 2 non-test files", checked)
	}
	if len(findings) != 1 {
		t.Fatalf("expected one cross-file field finding, got %+v", findings)
	}
	if findings[0].File != filepath.ToSlash(filepath.Join("extensions", "example", "actions.go")) {
		t.Fatalf("unexpected file %q", findings[0].File)
	}
}

func TestResCloseExtensionsSkipTestAndVendor(t *testing.T) {
	root := t.TempDir()
	resCloseMustWrite(t, filepath.Join(root, "extensions", "example", "client.go"),
		`package example
import "net/http"
func f(c *http.Client, req *http.Request) {
	resp, _ := c.Do(req)
	_ = resp
}
`)
	resCloseMustWrite(t, filepath.Join(root, "extensions", "example", "client_test.go"),
		`package example
`)
	resCloseMustWrite(t, filepath.Join(root, "extensions", "vendor", "v.go"),
		`package vendor
import "net/http"
func f(c *http.Client, req *http.Request) {
	resp, _ := c.Do(req)
	_ = resp
}
`)
	findings, checked, err := ScanResCloseExtensionsDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if checked != 1 {
		t.Fatalf("checked %d files, want 1 (test and vendor skipped)", checked)
	}
	if len(findings) != 1 {
		t.Fatalf("expected only the production finding, got %+v", findings)
	}
}

func TestResCloseBaselinePathConstant(t *testing.T) {
	if ResCloseBaselineFilename != "unclosed_response_body_baseline.json" {
		t.Fatalf("unexpected baseline filename %q", ResCloseBaselineFilename)
	}
	want := "tools/httpguard/" + ResCloseBaselineFilename
	if ResCloseBaselinePath != want {
		t.Fatalf("ResCloseBaselinePath = %q, want %q", ResCloseBaselinePath, want)
	}
}

func TestResCloseBaselineEvaluation(t *testing.T) {
	baseline := map[string]int{
		"extensions/a/client.go": 1,
		"extensions/b/site.go":   2,
	}
	exact := []Finding{
		{File: "extensions/a/client.go", Line: 10, Kind: KindResCloseBodyLeak, Detail: "resp"},
		{File: "extensions/b/site.go", Line: 20, Kind: KindResCloseBodyLeak, Detail: "res"},
		{File: "extensions/b/site.go", Line: 30, Kind: KindResCloseBodyLeak, Detail: "resp"},
	}
	if problems := EvaluateResCloseBaseline(exact, baseline); len(problems) != 0 {
		t.Fatalf("exact baseline match failed: %v", problems)
	}

	unlisted := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/new/client.go", Line: 12, Kind: KindResCloseBodyLeak, Detail: "resp",
	})
	problems := EvaluateResCloseBaseline(unlisted, baseline)
	if len(problems) != 1 ||
		!strings.Contains(problems[0], "extensions/new/client.go") ||
		!strings.Contains(problems[0], "baseline allows 0") {
		t.Fatalf("unlisted regression not caught: %v", problems)
	}

	grown := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/b/site.go", Line: 40, Kind: KindResCloseBodyLeak, Detail: "resp",
	})
	problems = EvaluateResCloseBaseline(grown, baseline)
	if len(problems) != 1 ||
		!strings.Contains(problems[0], "extensions/b/site.go") ||
		!strings.Contains(problems[0], "found 3") {
		t.Fatalf("baseline growth not caught: %v", problems)
	}

	shrunk := exact[2:]
	problems = EvaluateResCloseBaseline(shrunk, baseline)
	if len(problems) != 2 {
		t.Fatalf("expected tighten notices for both files, got %v", problems)
	}
	for _, p := range problems {
		if !strings.Contains(p, ResCloseBaselineFilename) {
			t.Errorf("tighten message must name %s: %s", ResCloseBaselineFilename, p)
		}
	}

	if delta := EvaluateBaselineDelta(baseline, map[string]int{
		"extensions/a/client.go": 1,
		"extensions/b/site.go":   1,
	}); len(delta) != 0 {
		t.Fatalf("shrinking baseline rejected: %v", delta)
	}
	delta := EvaluateBaselineDelta(baseline, map[string]int{
		"extensions/a/client.go": 2,
		"extensions/b/site.go":   1,
	})
	if len(delta) != 1 || !strings.Contains(delta[0], "extensions/a/client.go") {
		t.Fatalf("baseline rise not rejected: %v", delta)
	}

	// Adding a new entry to an existing baseline is a rise from 0.
	delta = EvaluateBaselineDelta(baseline, map[string]int{
		"extensions/a/client.go":   1,
		"extensions/new/client.go": 1,
	})
	if len(delta) != 1 || !strings.Contains(delta[0], "extensions/new/client.go") {
		t.Fatalf("new baseline entry not rejected: %v", delta)
	}
}

// TestExtensionsNoUnclosedResponseBody scans the real extensions/ tree and
// enforces the shrink-only baseline. Set UPDATE_RESCLOSE_BASELINE=1 to
// regenerate it; new files and raised counts are refused.
func TestExtensionsNoUnclosedResponseBody(t *testing.T) {
	repoRoot := resCloseTestRoot()
	findings, checked, err := ScanResCloseExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ScanResCloseExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	var baseline Baseline
	if os.Getenv("UPDATE_RESCLOSE_BASELINE") == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: resCloseBaselineDescription, Files: actual}
		if prev, perr := LoadBaseline(ResCloseBaselineFilename); perr == nil {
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
		if err := os.WriteFile(ResCloseBaselineFilename, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(ResCloseBaselineFilename)
		if err != nil {
			t.Fatalf("LoadBaseline: %v", err)
		}
	}

	actual := CountByFile(findings)
	t.Logf("checked %d non-test Go files under extensions/: %d unclosed response body finding(s) across %d file(s)",
		checked, len(findings), len(actual))

	for file, limit := range baseline.Files {
		if actual[file] == 0 {
			t.Errorf("stale baseline entry %q (%d) has no findings; remove it from %s",
				file, limit, ResCloseBaselineFilename)
		}
		if actual[file] > limit {
			t.Errorf("%s: %d finding(s) exceed baseline %d", file, actual[file], limit)
		}
	}

	if prev, ok := resCloseLoadBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	for _, problem := range EvaluateResCloseBaseline(findings, baseline.Files) {
		t.Error(problem)
	}
}

func resCloseLoadBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	baseRef := strings.TrimSpace(os.Getenv("CI_BASE_SHA"))
	if baseRef == "" {
		return Baseline{}, false
	}
	cmd := exec.Command("git", "-C", repoRoot, "show", baseRef+":"+ResCloseBaselinePath)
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

func resCloseMustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestResCloseNonExecutedClosureDoesNotCloseOuter guards against propagating
// a Close from a function literal that is merely defined and never called.
func TestResCloseNonExecutedClosureDoesNotCloseOuter(t *testing.T) {
	base := resCloseSamplePreamble + `func f(c *http.Client, req *http.Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	closer := func() {
		resp.Body.Close()
	}
	_ = closer
	return nil
}
`
	resCloseAssertOneFinding(t, "uncalled closure", base, "not closed")

	deferSrc := strings.Replace(base, `closer := func() {
		resp.Body.Close()
	}
	_ = closer`, `defer func() {
		resp.Body.Close()
	}()`, 1)
	resCloseAssertNoFinding(t, "deferred closure", deferSrc)

	iifeSrc := strings.Replace(base, `closer := func() {
		resp.Body.Close()
	}
	_ = closer`, `func() {
		resp.Body.Close()
	}()`, 1)
	resCloseAssertNoFinding(t, "immediately invoked closure", iifeSrc)

	goSrc := strings.Replace(base, `closer := func() {
		resp.Body.Close()
	}
	_ = closer`, `go func() {
		resp.Body.Close()
	}()`, 1)
	resCloseAssertNoFinding(t, "go closure", goSrc)
}

// TestResCloseConditionalCloseHelperIsNotOwner ensures a helper that closes the
// body only on some branch does not transfer ownership for callers.
func TestResCloseConditionalCloseHelperIsNotOwner(t *testing.T) {
	src := resCloseSamplePreamble + `func maybeClose(resp *http.Response) {
	if resp.StatusCode >= 400 {
		resp.Body.Close()
	}
}

func f(c *http.Client, req *http.Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	maybeClose(resp)
	return nil
}
`
	resCloseAssertOneFinding(t, "conditional helper", src, "not closed")

	// A top-level defer closure is unconditional ownership.
	deferredSrc := resCloseSamplePreamble + `func closeIt(resp *http.Response) {
	defer func() { _ = resp.Body.Close() }()
}

func f(c *http.Client, req *http.Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	closeIt(resp)
	return nil
}
`
	resCloseAssertNoFinding(t, "top-level deferred closure helper", deferredSrc)
}

// TestResCloseAliasSharesResponseID covers r2 := resp and named-result
// assignments sharing the original response value rather than minting a new
// untracked value id.
func TestResCloseAliasSharesResponseID(t *testing.T) {
	alias := resCloseSamplePreamble + `func f(c *http.Client, req *http.Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	r2 := resp
	defer r2.Body.Close()
	return nil
}
`
	resCloseAssertNoFinding(t, "alias closed through second name", alias)

	named := resCloseSamplePreamble + `func f(c *http.Client, req *http.Request) (out *http.Response, err error) {
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	out = resp
	return
}
`
	resCloseAssertNoFinding(t, "assignment to named result then bare return", named)

	// The alias alone must not be treated as a fresh producer that needs its
	// own close; without any close the shared value is still reported once.
	openAlias := strings.Replace(alias, "defer r2.Body.Close()\n\treturn nil", "_ = r2.StatusCode\n\treturn nil", 1)
	findings := resCloseScan(t, openAlias)
	if len(findings) != 1 {
		t.Fatalf("expected one shared-id finding, got %+v", findings)
	}
}

// TestResCloseMaxBytesReaderWrapperForwardsClose allows the standard
// http.MaxBytesReader body wrapper, which forwards Close to the underlying
// body, while non-forwarding wrappers such as io.NopCloser remain leaks.
func TestResCloseMaxBytesReaderWrapperForwardsClose(t *testing.T) {
	wrappedClosed := resCloseSamplePreamble + `func f(c *http.Client, req *http.Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	resp.Body = http.MaxBytesReader(nil, resp.Body, 1024)
	defer resp.Body.Close()
	return nil
}
`
	resCloseAssertNoFinding(t, "MaxBytesReader wrapper then close", wrappedClosed)

	wrappedOpen := strings.Replace(wrappedClosed, "defer resp.Body.Close()\n\treturn nil", "_ = resp.StatusCode\n\treturn nil", 1)
	resCloseAssertOneFinding(t, "MaxBytesReader wrapper without close", wrappedOpen, "not closed")

	nopCloser := `package example

import (
	"io"
	"net/http"
	"strings"
)

func f(c *http.Client, req *http.Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	resp.Body = io.NopCloser(strings.NewReader("x"))
	defer resp.Body.Close()
	return nil
}
`
	resCloseAssertOneFinding(t, "NopCloser replacement", nopCloser, "reassigned/overwritten")

	nopCloserBody := strings.Replace(nopCloser, `io.NopCloser(strings.NewReader("x"))`, `io.NopCloser(resp.Body)`, 1)
	resCloseAssertOneFinding(t, "NopCloser of resp.Body", nopCloserBody, "reassigned/overwritten")
}

// TestResCloseEarlyReturnBeforeDefer reports an open response on a non-error
// guard return, while the transport-error guard remains exempt because its
// response result is nil.
func TestResCloseEarlyReturnBeforeDefer(t *testing.T) {
	statusSrc := resCloseSamplePreamble + `func f(c *http.Client, req *http.Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return err
	}
	defer resp.Body.Close()
	return nil
}
`
	finding := resCloseAssertOneFinding(t, "status guard return before defer", statusSrc, "early return")
	if finding.Line == 0 {
		t.Fatal("early-return finding must carry a line")
	}

	errorSrc := resCloseSamplePreamble + `func f(c *http.Client, req *http.Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return nil
}
`
	resCloseAssertNoFinding(t, "transport error guard return", errorSrc)
}

// TestResCloseWrapperAndBranchErrorGuardsSuppressed covers response-returning
// helper calls and error guards reached after a conditional reassignment.
func TestResCloseWrapperAndBranchErrorGuardsSuppressed(t *testing.T) {
	wrapperSrc := `package example

import (
	"errors"
	"net/http"
)

type client struct{}

func (c *client) send(req *http.Request) (*http.Response, error) {
	return nil, nil
}

func (c *client) f(req *http.Request) error {
	resp, err := c.send(req)
	if errors.Is(err, errors.New("transport")) {
		return err
	}
	defer resp.Body.Close()
	return nil
}
`
	resCloseAssertNoFinding(t, "errors.Is guard on wrapper response", wrapperSrc)

	reassignedSrc := `package example

import "net/http"

type client struct{}

func (c *client) send(req *http.Request) (*http.Response, error) {
	return nil, nil
}

func (c *client) f(req *http.Request) error {
	resp, err := c.send(req)
	if err == nil {
		resp.Body.Close()
		resp, err = c.send(req)
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return nil
}
`
	resCloseAssertNoFinding(t, "error guard after conditional reassignment", reassignedSrc)
}

// TestResCloseHelperEarlyExitBeforeDefer ensures a non-nil guard before the
// top-level defer prevents helper ownership, while a nil-response guard does
// not.
func TestResCloseHelperEarlyExitBeforeDefer(t *testing.T) {
	statusSrc := resCloseSamplePreamble + `func closeOnStatus(resp *http.Response) {
	if resp.StatusCode != http.StatusOK {
		return
	}
	defer resp.Body.Close()
}

func f(c *http.Client, req *http.Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	closeOnStatus(resp)
	return nil
}
`
	resCloseAssertOneFinding(t, "status guard before helper defer", statusSrc, "not closed")

	nilGuardSrc := resCloseSamplePreamble + `func closeIfNonNil(resp *http.Response) {
	if resp == nil {
		return
	}
	defer resp.Body.Close()
}

func f(c *http.Client, req *http.Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	closeIfNonNil(resp)
	return nil
}
`
	resCloseAssertNoFinding(t, "nil guard before helper defer", nilGuardSrc)
}

// TestResCloseAliasOverwriteWithLiveOriginal covers alias := resp followed by
// alias = nil while the original response symbol remains available.
func TestResCloseAliasOverwriteWithLiveOriginal(t *testing.T) {
	src := resCloseSamplePreamble + `func f(c *http.Client, req *http.Request) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	alias := resp
	alias = nil
	defer resp.Body.Close()
	return nil
}
`
	resCloseAssertNoFinding(t, "alias overwrite leaves original response", src)
}

// TestResCloseClosureArgumentsBindResponseIDs checks defer, IIFE and go
// closures that receive the response or body as an explicit parameter.
func TestResCloseClosureArgumentsBindResponseIDs(t *testing.T) {
	calls := []string{
		`defer func(r *http.Response) { r.Body.Close() }(resp)`,
		`func(r *http.Response) { r.Body.Close() }(resp)`,
		`go func(r *http.Response) { r.Body.Close() }(resp)`,
		`defer func(body io.ReadCloser) { body.Close() }(resp.Body)`,
	}
	for _, call := range calls {
		src := resCloseDoLeakFunc(call)
		resCloseAssertNoFinding(t, "closure argument "+call, src)
	}
}
