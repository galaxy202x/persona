package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// Real-tree shrink-only ratchet.
// ---------------------------------------------------------------------------

// TestGoroutineGuardExtensionsRatchet scans the real extensions/ tree and
// enforces the shrink-only goroutine lifecycle baseline. Set
// UPDATE_GOROUTINEGUARD_BASELINE=1 to regenerate it; new files and raised counts
// are refused. Set BASE_SHA (or CI_BASE_SHA) to a git ref whose baseline must
// only shrink per key.
func TestGoroutineGuardExtensionsRatchet(t *testing.T) {
	repoRoot := GoroutineGuardFindRepoRoot()
	findings, checked, err := GoroutineGuardScanExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("GoroutineGuardScanExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	var baseline Baseline
	if os.Getenv("UPDATE_GOROUTINEGUARD_BASELINE") == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: goroutineGuardBaselineDescription, Files: actual}
		if prev, err := LoadBaseline(GoroutineGuardBaselineFilename); err == nil {
			// Shrink-only update: refuse new entries or raised counts.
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
		if err := os.WriteFile(GoroutineGuardBaselineFilename, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(GoroutineGuardBaselineFilename)
		if err != nil {
			t.Fatalf("LoadBaseline: %v", err)
		}
	}

	for _, f := range findings {
		t.Logf("GOROUTINEGUARD %s", f.String())
	}
	t.Logf("checked %d non-test Go files under extensions/: %d goroutine lifecycle finding(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	if prev, ok := goroutineGuardLoadBaselineAtBase(t, repoRoot); ok {
		for _, problem := range GoroutineGuardBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	problems, notices := GoroutineGuardEvaluateBaseline(findings, baseline.Files)
	for _, notice := range notices {
		t.Logf("GOROUTINEGUARD notice: %s", notice)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

func goroutineGuardLoadBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	baseRef := strings.TrimSpace(os.Getenv("BASE_SHA"))
	if baseRef == "" {
		baseRef = strings.TrimSpace(os.Getenv("CI_BASE_SHA"))
	}
	if baseRef == "" {
		return Baseline{}, false
	}
	cmd := exec.Command("git", "-C", repoRoot, "show", baseRef+":"+GoroutineGuardBaselinePath())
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

// GoroutineGuardBaselinePath returns the repository-relative baseline path.
func GoroutineGuardBaselinePath() string {
	return filepath.Join("tools", "httpguard", GoroutineGuardBaselineFilename)
}

// ---------------------------------------------------------------------------
// Planted cases.
// ---------------------------------------------------------------------------

func goroutineGuardKinds(t *testing.T, src string) []Finding {
	t.Helper()
	findings, err := GoroutineGuardScanFile("extensions/planted/sample.go", []byte(src))
	if err != nil {
		t.Fatalf("ScanFile: %v\n%s", err, src)
	}
	return findings
}

func goroutineGuardKindSet(findings []Finding) map[FindingKind]int {
	out := map[FindingKind]int{}
	for _, f := range findings {
		out[f.Kind]++
	}
	return out
}

func TestGoroutineGuardInfiniteLoopPositive(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "bare for loop",
			src: `package p
func f() {
	go func() {
		for {
			work()
		}
	}()
}
`,
		},
		{
			name: "for true loop",
			src: `package p
func f() {
	go func() {
		for true {
			work()
		}
	}()
}
`,
		},
		{
			name: "for init semicolon loop",
			src: `package p
func f() {
	go func() {
		for ;; {
			work()
		}
	}()
}
`,
		},
		{
			name: "break inside select only leaves select",
			src: `package p
func f() {
	go func() {
		for {
			select {
			case <-stop:
				break
			}
		}
	}()
}
`,
		},
		{
			name: "labeled break to select does not leave outer loop",
			src: `package p
func f() {
	go func() {
		for {
			inner:
			select {
			case <-t:
				break inner
			}
		}
	}()
}
`,
		},
		{
			name: "labeled break to switch does not leave outer loop",
			src: `package p
func f() {
	go func() {
		for {
			inner:
			switch x {
			case 1:
				break inner
			}
		}
	}()
}
`,
		},
		{
			name: "return inside nested func literal does not exit loop",
			src: `package p
func f() {
	go func() {
		for {
			go func() { return }()
		}
	}()
}
`,
		},
		{
			name: "same-package helper with infinite loop",
			src: `package p
func worker() {
	for {
		work()
	}
}
func f() {
	go worker()
}
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := goroutineGuardKinds(t, tc.src)
			got := goroutineGuardKindSet(findings)
			if got[GoroutineGuardKindInfiniteLoopNoExit] != 1 {
				t.Fatalf("want 1 infinite-loop finding, got %d: %v", got[GoroutineGuardKindInfiniteLoopNoExit], findings)
			}
		})
	}
}

func TestGoroutineGuardInfiniteLoopExitsAllowed(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "return exits",
			src: `package p
func f() {
	go func() {
		for {
			if done {
				return
			}
			work()
		}
	}()
}
`,
		},
		{
			name: "unlabeled break exits loop",
			src: `package p
func f() {
	go func() {
		for {
			if done {
				break
			}
			work()
		}
	}()
}
`,
		},
		{
			name: "labeled break exits loop",
			src: `package p
func f() {
	go func() {
	loop:
		for {
			if done {
				break loop
			}
		}
	}()
}
`,
		},
		{
			name: "ctx done select return exits",
			src: `package p
func f(ctx context.Context) {
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-ch:
				_ = msg
			}
		}
	}()
}
`,
		},
		{
			name: "stop channel select return exits",
			src: `package p
func f(stop <-chan struct{}) {
	go func() {
		for {
			select {
			case <-stop:
				return
			case msg := <-ch:
				_ = msg
			}
		}
	}()
}
`,
		},
		{
			name: "serve loop excluded",
			src: `package p
func f(srv *http.Server, ln net.Listener) {
	go func() {
		for {
			_ = srv.Serve(ln)
		}
	}()
}
`,
		},
		{
			name: "http ListenAndServe loop excluded",
			src: `package p
import "net/http"
func f() {
	go func() {
		for {
			_ = http.ListenAndServe(":8080", nil)
		}
	}()
}
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := goroutineGuardKinds(t, tc.src)
			if n := goroutineGuardKindSet(findings)[GoroutineGuardKindInfiniteLoopNoExit]; n != 0 {
				t.Fatalf("want no infinite-loop findings, got %d: %v", n, findings)
			}
		})
	}
}

func TestGoroutineGuardCrossFileHelperResolution(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "extensions", "sample")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	a := `package sample
func start() {
	go worker()
}
`
	b := `package sample
func worker() {
	for {
		work()
	}
}
`
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(a), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "worker.go"), []byte(b), 0o644); err != nil {
		t.Fatal(err)
	}
	findings, checked, err := GoroutineGuardScanExtensionsDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if checked != 2 {
		t.Fatalf("checked=%d, want 2", checked)
	}
	var hit *Finding
	for i := range findings {
		if findings[i].Kind == GoroutineGuardKindInfiniteLoopNoExit {
			hit = &findings[i]
		}
	}
	if hit == nil {
		t.Fatalf("expected cross-file helper finding, got %v", findings)
	}
	if hit.File != "extensions/sample/a.go" {
		t.Fatalf("finding anchored at %s, want launch file a.go", hit.File)
	}
}

// TestGoroutineGuardHelperShadowing ensures a local parameter/variable named
// like a same-package helper prevents cross-function resolution.
func TestGoroutineGuardHelperShadowing(t *testing.T) {
	src := `package p
func helper() {
	for {
		work()
	}
}
func f(helper func()) {
	go helper()
}
`
	findings := goroutineGuardKinds(t, src)
	if n := goroutineGuardKindSet(findings)[GoroutineGuardKindInfiniteLoopNoExit]; n != 0 {
		t.Fatalf("shadowed helper must not resolve to package func, got %v", findings)
	}
}

// ---------------------------------------------------------------------------
// Rule b: handler capture.
// ---------------------------------------------------------------------------

func TestGoroutineGuardHandlerCapturePositive(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantRW  bool
		wantCtx bool
	}{
		{
			name: "response writer write",
			src: `package p
import (
	"fmt"
	"net/http"
)
func h(w http.ResponseWriter, r *http.Request) {
	go func() {
		fmt.Fprintf(w, "ok")
	}()
}
`,
			wantRW: true,
		},
		{
			name: "header mutation",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	go func() {
		w.Header().Set("X-A", "b")
	}()
}
`,
			wantRW: true,
		},
		{
			name: "request context",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	go func() {
		_ = r.Context()
	}()
}
`,
			wantCtx: true,
		},
		{
			name: "method handler with aliased import",
			src: `package p
import myhttp "net/http"
type S struct{}
func (s *S) ServeHTTP(w myhttp.ResponseWriter, r *myhttp.Request) {
	go func() {
		_ = w
		_ = r.Context()
	}()
}
`,
			wantRW:  true,
			wantCtx: true,
		},
		{
			name: "handler closure",
			src: `package p
import "net/http"
func register(mux *http.ServeMux) {
	mux.HandleFunc("/x", func(w http.ResponseWriter, r *http.Request) {
		go func() {
			_ = w
		}()
	})
}
`,
			wantRW: true,
		},
		{
			name: "shadowed context package does not detach request context",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	go func() {
		context := localContext{}
		_ = context.WithoutCancel(r.Context())
	}()
}
`,
			wantCtx: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := goroutineGuardKinds(t, tc.src)
			set := goroutineGuardKindSet(findings)
			if tc.wantRW && set[GoroutineGuardKindHandlerCapturesHTTP] == 0 {
				t.Fatalf("expected ResponseWriter finding: %v", findings)
			}
			if tc.wantCtx && set[GoroutineGuardKindHandlerCapturesHTTP] == 0 {
				t.Fatalf("expected request-context finding: %v", findings)
			}
		})
	}
}

func TestGoroutineGuardHandlerCaptureAllowed(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "without cancel detaches context",
			src: `package p
import (
	"context"
	"net/http"
)
func h(w http.ResponseWriter, r *http.Request) {
	go func() {
		ctx := context.WithoutCancel(r.Context())
		_ = ctx
	}()
}
`,
		},
		{
			name: "background context",
			src: `package p
import (
	"context"
	"net/http"
)
func h(w http.ResponseWriter, r *http.Request) {
	go func() {
		_ = context.Background()
		_ = context.TODO()
	}()
}
`,
		},
		{
			name: "waitgroup wait before return",
			src: `package p
import (
	"fmt"
	"net/http"
	"sync"
)
func h(w http.ResponseWriter, r *http.Request) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		fmt.Fprintf(w, "ok")
	}()
	wg.Wait()
}
`,
		},
		{
			name: "deferred waitgroup wait",
			src: `package p
import (
	"fmt"
	"net/http"
	"sync"
)
func h(w http.ResponseWriter, r *http.Request) {
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Add(1)
	go func() {
		defer wg.Done()
		fmt.Fprintf(w, "ok")
	}()
}
`,
		},
		{
			name: "closure parameters shadow handler params with safe args",
			src: `package p
import (
	"context"
	"net/http"
)
func h(w http.ResponseWriter, r *http.Request) {
	var otherW http.ResponseWriter
	otherCtx := context.Background()
	go func(w http.ResponseWriter, r context.Context) {
		_ = w
		_ = r
	}(otherW, otherCtx)
}
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := goroutineGuardKinds(t, tc.src)
			if n := goroutineGuardKindSet(findings)[GoroutineGuardKindHandlerCapturesHTTP]; n != 0 {
				t.Fatalf("want no handler capture findings, got %d: %v", n, findings)
			}
		})
	}
}

// TestGoroutineGuardHandlerCaptureAliasesAndArgs covers derived-context
// aliases, closure parameter binding, and helper argument passing.
func TestGoroutineGuardHandlerCaptureAliasesAndArgs(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantMin int
	}{
		{
			name: "derived request context alias captured",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	go func() { _ = ctx }()
}
`,
			wantMin: 1,
		},
		{
			name: "response writer alias captured",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	rw := w
	go func() { _ = rw }()
}
`,
			wantMin: 1,
		},
		{
			name: "closure parameter bound to response writer argument",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	go func(rw http.ResponseWriter) { _ = rw }(w)
}
`,
			wantMin: 1,
		},
		{
			name: "helper receives response writer and request context",
			src: `package p
import (
	"context"
	"net/http"
)
func helper(w http.ResponseWriter, ctx context.Context) {}
func h(w http.ResponseWriter, r *http.Request) {
	go helper(w, r.Context())
}
`,
			wantMin: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := goroutineGuardKinds(t, tc.src)
			if n := goroutineGuardKindSet(findings)[GoroutineGuardKindHandlerCapturesHTTP]; n < tc.wantMin {
				t.Fatalf("want at least %d capture findings, got %d: %v", tc.wantMin, n, findings)
			}
		})
	}
}

// TestGoroutineGuardWaitGroupMustBeUnconditional checks that conditional
// deferred waits and early returns that skip the wait do not synchronize.
func TestGoroutineGuardWaitGroupMustBeUnconditional(t *testing.T) {
	positive := []string{
		`package p
import (
	"fmt"
	"net/http"
	"sync"
)
func h(w http.ResponseWriter, r *http.Request) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		fmt.Fprintf(w, "ok")
	}()
	if cond {
		defer wg.Wait()
	}
}
`,
		`package p
import (
	"fmt"
	"net/http"
	"sync"
)
func h(w http.ResponseWriter, r *http.Request) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		fmt.Fprintf(w, "ok")
	}()
	if cond {
		return
	}
	wg.Wait()
}
`,
		`package p
import (
	"fmt"
	"net/http"
	"sync"
)
func h(w http.ResponseWriter, r *http.Request) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		wg.Done()
		fmt.Fprintf(w, "late")
	}()
	wg.Wait()
}
`,
	}
	for i, src := range positive {
		findings := goroutineGuardKinds(t, src)
		if n := goroutineGuardKindSet(findings)[GoroutineGuardKindHandlerCapturesHTTP]; n == 0 {
			t.Fatalf("case %d: want capture finding despite conditional wait/return, got %v", i, findings)
		}
	}
}

// ---------------------------------------------------------------------------
// Rule c: blocking sends.
// ---------------------------------------------------------------------------

func TestGoroutineGuardBlockingSendPositive(t *testing.T) {
	cases := []struct {
		name      string
		src       string
		wantCount int
	}{
		{name: "unbuffered send in loop", wantCount: 1, src: `package p
func f() {
	ch := make(chan int)
	for {
		go func() { ch <- 1 }()
	}
}
`,
		},
		{
			name: "capacity one in a loop still spawns N senders",
			src: `package p
func f() {
	ch := make(chan int, 1)
	for _, id := range ids {
		go func(id int) { ch <- id }(id)
	}
}
`,
		},
		{
			name: "literal zero capacity is unbuffered",
			src: `package p
func f() {
	ch := make(chan int, 0)
	for {
		go func() { ch <- 1 }()
	}
}
`,
		},
		{
			name:      "semaphore with more sends than releases blocks",
			wantCount: 2,
			src: `package p
func f() {
	sem := make(chan struct{}, 1)
	for i := 0; i < 1; i++ {
		go func() {
			sem <- struct{}{}
			sem <- struct{}{}
			<-sem
		}()
	}
}
`,
		},
		{
			name: "len fan-in multiplied by a nested repeated loop",
			src: `package p
func f(ids []int) {
	ch := make(chan int, len(ids))
	for _, id := range ids {
		for j := 0; j < 2; j++ {
			go func(id, j int) { ch <- id }(id, j)
		}
	}
}
`,
		},
		{
			name: "unbuffered send in handler",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	ch := make(chan int)
	go func() { ch <- 1 }()
}
`,
		},
		{
			name: "selector channel cannot be proven local",
			src: `package p
type box struct{ ch chan int }
func f(b *box) {
	for {
		go func() { b.ch <- 1 }()
	}
}
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := goroutineGuardKinds(t, tc.src)
			want := tc.wantCount
			if want == 0 {
				want = 1
			}
			if got := goroutineGuardKindSet(findings)[GoroutineGuardKindBlockingSendNoSelect]; got != want {
				t.Fatalf("want %d blocking-send finding(s), got %d: %v", want, got, findings)
			}
		})
	}
}

func TestGoroutineGuardBlockingSendAllowed(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "send inside select with done escape",
			src: `package p
func f(ctx context.Context) {
	ch := make(chan int)
	for {
		go func() {
			select {
			case ch <- 1:
			case <-ctx.Done():
				return
			}
		}()
	}
}
`,
		},
		{
			name: "buffered one-shot launched once outside a loop",
			src: `package p
func f() {
	ch := make(chan int, 1)
	go func() { ch <- 1 }()
}
`,
		},
		{
			name: "semaphore acquire with paired release receive",
			src: `package p
func f() {
	sem := make(chan struct{}, 4)
	for i := 0; i < 4; i++ {
		go func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			work()
		}()
	}
}
`,
		},
		{
			name: "len fan-in one send per range element",
			src: `package p
func f(ids []int) {
	ch := make(chan int, len(ids))
	for _, id := range ids {
		go func(id int) { ch <- id }(id)
	}
}
`,
		},
		{
			name: "fresh buffered channel created inside each loop iteration",
			src: `package p
func f(chunk int) {
	for range 3 {
		done := make(chan int, 1)
		go func() { done <- chunk }()
		select {
		case <-done:
		}
	}
}
`,
		},
		{
			name: "aliased request context detached with WithoutCancel",
			src: `package p
import (
	"context"
	"net/http"
)
func h(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	go func() {
		bg := context.WithoutCancel(ctx)
		_ = bg
	}()
}
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := goroutineGuardKinds(t, tc.src)
			if n := goroutineGuardKindSet(findings)[GoroutineGuardKindBlockingSendNoSelect]; n != 0 {
				t.Fatalf("want no blocking-send findings, got %d: %v", n, findings)
			}
		})
	}
}

func TestGoroutineGuardBlockingSendScope(t *testing.T) {
	// A goroutine started straight-line outside a handler and loop is outside
	// rule c's stated scope.
	src := `package p
func f() {
	ch := make(chan int)
	go func() { ch <- 1 }()
}
`
	findings := goroutineGuardKinds(t, src)
	if n := goroutineGuardKindSet(findings)[GoroutineGuardKindBlockingSendNoSelect]; n != 0 {
		t.Fatalf("expected no scope finding, got %v", findings)
	}
}

// ---------------------------------------------------------------------------
// Baseline ratchet and repo-root locator.
// ---------------------------------------------------------------------------

func TestGoroutineGuardBaselineEvaluation(t *testing.T) {
	findings := []Finding{
		{File: "extensions/a.go", Line: 10, Kind: GoroutineGuardKindInfiniteLoopNoExit},
		{File: "extensions/a.go", Line: 11, Kind: GoroutineGuardKindBlockingSendNoSelect},
		{File: "extensions/b.go", Line: 5, Kind: GoroutineGuardKindHandlerCapturesHTTP},
	}

	// Exact baseline is clean.
	problems, notices := GoroutineGuardEvaluateBaseline(findings, map[string]int{
		"extensions/a.go": 2,
		"extensions/b.go": 1,
	})
	if len(problems) != 0 || len(notices) != 0 {
		t.Fatalf("exact baseline should be clean, got problems=%v notices=%v", problems, notices)
	}

	// Over baseline blocks.
	problems, _ = GoroutineGuardEvaluateBaseline(findings, map[string]int{
		"extensions/a.go": 1,
		"extensions/b.go": 1,
	})
	if len(problems) == 0 {
		t.Fatal("expected over-baseline problem")
	}

	// Improvement below baseline is a non-blocking notice, not a failure.
	problems, notices = GoroutineGuardEvaluateBaseline(findings, map[string]int{
		"extensions/a.go": 3,
		"extensions/b.go": 1,
	})
	if len(problems) != 0 {
		t.Fatalf("improvement must not block, got problems %v", problems)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "improved below baseline") {
		t.Fatalf("expected one improvement notice, got %v", notices)
	}
}

func TestGoroutineGuardBaselineDelta(t *testing.T) {
	prev := map[string]int{"extensions/a.go": 2, "extensions/b.go": 1}
	next := map[string]int{"extensions/a.go": 2, "extensions/b.go": 1, "extensions/c.go": 1}

	// A new key is forbidden.
	if problems := GoroutineGuardBaselineDelta(prev, next); len(problems) != 1 {
		t.Fatalf("expected one new-key problem, got %v", problems)
	}

	// A raised count is forbidden.
	raised := map[string]int{"extensions/a.go": 3, "extensions/b.go": 1}
	if problems := GoroutineGuardBaselineDelta(prev, raised); len(problems) != 1 {
		t.Fatalf("expected one rise problem, got %v", problems)
	}

	// Shrinking and key removal are allowed.
	shrunk := map[string]int{"extensions/a.go": 1}
	if problems := GoroutineGuardBaselineDelta(prev, shrunk); len(problems) != 0 {
		t.Fatalf("shrinking should be allowed, got %v", problems)
	}
}

func TestGoroutineGuardFindRepoRoot(t *testing.T) {
	root := GoroutineGuardFindRepoRoot()
	if _, err := os.Stat(filepath.Join(root, "extensions")); err != nil {
		t.Fatalf("root %q missing extensions/: %v", root, err)
	}
	if _, err := os.Stat(filepath.Join(root, "tools", "httpguard")); err != nil {
		t.Fatalf("root %q missing tools/httpguard: %v", root, err)
	}
}
