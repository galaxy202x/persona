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

// fileCloseGuardTestScan parses a single-file source and returns findings.
func fileCloseGuardTestScan(t *testing.T, src string) []FileCloseGuardFinding {
	t.Helper()
	findings, err := FileCloseGuardScanFile("extensions/example/client.go", []byte(src))
	if err != nil {
		t.Fatalf("FileCloseGuardScanFile: %v\nsource:\n%s", err, src)
	}
	return findings
}

func fileCloseGuardTestRequireCount(t *testing.T, name, src string, want int) {
	t.Helper()
	findings := fileCloseGuardTestScan(t, src)
	if len(findings) != want {
		t.Fatalf("%s: want %d finding(s), got %d: %+v\nsource:\n%s", name, want, len(findings), findings, src)
	}
}

const fileCloseGuardTestPreamble = `package example

import (
	"os"
)

`

func fileCloseGuardTestFunc(body string) string {
	return fileCloseGuardTestPreamble + `func f(path string) error {
` + body + `
	return nil
}
`
}

func TestFileCloseGuardDetectsOpenFamily(t *testing.T) {
	cases := map[string]string{
		"Open":     `fh, _ := os.Open(path); _ = fh`,
		"OpenFile": `fh, _ := os.OpenFile(path, 0, 0o600); _ = fh`,
		"Create":   `fh, _ := os.Create(path); _ = fh`,
	}
	for name, body := range cases {
		fileCloseGuardTestRequireCount(t, name, fileCloseGuardTestFunc(body), 1)
	}
}

func TestFileCloseGuardImportAliasAndDot(t *testing.T) {
	aliased := `package example

import o "os"

func f(path string) {
	fh, _ := o.Open(path)
	_ = fh
}
`
	fileCloseGuardTestRequireCount(t, "custom alias", aliased, 1)

	dot := `package example

import . "os"

func f(path string) {
	fh, _ := Open(path)
	_ = fh
}
`
	fileCloseGuardTestRequireCount(t, "dot import", dot, 1)

	blank := `package example

import _ "os"

func f(path string) {
	_ = path
}
`
	fileCloseGuardTestRequireCount(t, "blank import", blank, 0)
}

func TestFileCloseGuardDirectAndDeferredClose(t *testing.T) {
	fileCloseGuardTestRequireCount(t, "direct Close", fileCloseGuardTestFunc(`
fh, _ := os.Open(path)
fh.Close()`), 0)

	fileCloseGuardTestRequireCount(t, "defer Close", fileCloseGuardTestFunc(`
fh, _ := os.Open(path)
defer fh.Close()`), 0)

	// The standard error guard must not be reported: the handle is nil on the
	// error path and the defer closes it on success.
	fileCloseGuardTestRequireCount(t, "error guard then defer", fileCloseGuardTestFunc(`
fh, err := os.Open(path)
if err != nil {
	return err
}
defer fh.Close()`), 0)

	// Without a close after the guard, the success path still leaks.
	fileCloseGuardTestRequireCount(t, "error guard but no close", fileCloseGuardTestFunc(`
fh, err := os.Open(path)
if err != nil {
	return err
}
_ = fh`), 1)
}

func TestFileCloseGuardClosureCapture(t *testing.T) {
	// Deferred closure capturing the outer handle closes it.
	deferredClosure := fileCloseGuardTestFunc(`
fh, _ := os.Open(path)
defer func() { fh.Close() }()`)
	fileCloseGuardTestRequireCount(t, "deferred closure capture", deferredClosure, 0)

	// A closure that is merely stored must not prove the outer handle closed.
	stored := fileCloseGuardTestFunc(`
fh, _ := os.Open(path)
cb := func() { fh.Close() }
_ = cb`)
	fileCloseGuardTestRequireCount(t, "stored closure does not close", stored, 1)

	// An immediately invoked closure closing its parameter is real.
	iife := `package example

import "os"

func f(path string) {
	fh, _ := os.Open(path)
	func(x *os.File) { x.Close() }(fh)
}
`
	fileCloseGuardTestRequireCount(t, "iife parameter close", iife, 0)

	// A handle opened inside a non-executed closure is a real leak there.
	inner := fileCloseGuardTestFunc(`
cb := func() {
	fh, _ := os.Open(path)
	_ = fh
}
_ = cb`)
	fileCloseGuardTestRequireCount(t, "leak inside stored closure", inner, 1)
}

func TestFileCloseGuardReassignmentKeepsOldAllocation(t *testing.T) {
	// First handle closed; second handle leaks.
	fileCloseGuardTestRequireCount(t, "close then reopen", fileCloseGuardTestFunc(`
fh, _ := os.Open(path)
fh.Close()
fh, _ = os.Open(path)
_ = fh`), 1)

	// Reusing the name orphans the first allocation and leaks the second too.
	fileCloseGuardTestRequireCount(t, "reuse without close", fileCloseGuardTestFunc(`
fh, _ := os.Open(path)
fh, _ = os.Open(path)
_ = fh`), 2)
}

func TestFileCloseGuardMultiAssignSnapshotSwap(t *testing.T) {
	src := fileCloseGuardTestFunc(`
a, _ := os.Open("a")
b, _ := os.Open("b")
a, b = b, a
a.Close()
b.Close()`)
	fileCloseGuardTestRequireCount(t, "swap then close both", src, 0)

	// Closing only the swapped-in a leaves b (formerly a) open.
	src = fileCloseGuardTestFunc(`
a, _ := os.Open("a")
b, _ := os.Open("b")
a, b = b, a
a.Close()`)
	fileCloseGuardTestRequireCount(t, "swap one close", src, 1)
}

func TestFileCloseGuardSelectorFirstLHSIsEscape(t *testing.T) {
	src := `package example

import "os"

type S struct{ f *os.File }

func f(s *S, path string) error {
	var err error
	s.f, err = os.Open(path)
	if err != nil {
		return err
	}
	return nil
}
`
	fileCloseGuardTestRequireCount(t, "field store with err second", src, 0)

	src = `package example

import "os"

type S struct{ f *os.File }

func f(s *S, path string) {
	s.f, _ = os.Open(path)
}
`
	fileCloseGuardTestRequireCount(t, "field store blank err", src, 0)
}

func TestFileCloseGuardBranchAND(t *testing.T) {
	// One branch closes, the implicit path does not: still a leak.
	fileCloseGuardTestRequireCount(t, "if closes only then", fileCloseGuardTestFunc(`
fh, _ := os.Open(path)
if cond { fh.Close() }`), 1)

	// Both arms close: safe.
	fileCloseGuardTestRequireCount(t, "if else both close", fileCloseGuardTestFunc(`
fh, _ := os.Open(path)
if cond {
	fh.Close()
} else {
	fh.Close()
}`), 0)

	// One arm returns the handle, the implicit path does not: leak.
	fileCloseGuardTestRequireCount(t, "if returns one path", fileCloseGuardTestFunc(`
fh, _ := os.Open(path)
if cond { return fh }
_ = fh`), 1)

	// err == nil guard closing only the success branch is safe: the uncovered
	// path is the error path where the handle is nil.
	fileCloseGuardTestRequireCount(t, "err==nil close", fileCloseGuardTestFunc(`
fh, err := os.Open(path)
if err == nil { fh.Close() }`), 0)

	// Switch without default leaves an uncovered path open.
	fileCloseGuardTestRequireCount(t, "switch missing default", fileCloseGuardTestFunc(`
fh, _ := os.Open(path)
switch n {
case 1: fh.Close()
case 2: fh.Close()
}`), 1)

	// Switch with default closes on every path.
	fileCloseGuardTestRequireCount(t, "switch default closes", fileCloseGuardTestFunc(`
fh, _ := os.Open(path)
switch n {
case 1: fh.Close()
default: fh.Close()
}`), 0)

	// Select with every case closing: whichever case is selected closes it.
	fileCloseGuardTestRequireCount(t, "select cases close", `package example

import "os"

func f(ch chan struct{}, path string) {
	fh, _ := os.Open(path)
	select {
	case <-ch:
		fh.Close()
	default:
		fh.Close()
	}
}
`, 0)
}

func TestFileCloseGuardHostSlots(t *testing.T) {
	store := `package example

import "os"

type S struct{ f, g *os.File }

func f(s *S, path string) {
	fh, _ := os.Open(path)
	s.f = fh
}
`
	fileCloseGuardTestRequireCount(t, "struct field store", store, 0)

	// Overwriting the field orphans the old handle when the name is not closed.
	overwrite := `package example

import "os"

type S struct{ f *os.File }

func f(s *S, path string) {
	fh1, _ := os.Open("a")
	s.f = fh1
	fh2, _ := os.Open("b")
	s.f = fh2
	_ = fh1
}
`
	fileCloseGuardTestRequireCount(t, "field overwrite invalidates old", overwrite, 1)

	// Clearing one field keeps the sibling slot alive.
	sibling := `package example

import "os"

type S struct{ f, g *os.File }

func f(s *S, path string) {
	fh1, _ := os.Open("a")
	fh2, _ := os.Open("b")
	s.f = fh1
	s.g = fh2
	s.f = nil
	_ = fh1
}
`
	fileCloseGuardTestRequireCount(t, "sibling slot preserved", sibling, 1)

	// Replacing a parent struct invalidates descendant slots.
	parent := `package example

import "os"

type Inner struct{ f, g *os.File }
type S struct{ inner Inner }

func f(s *S, path string) {
	fh1, _ := os.Open("a")
	fh2, _ := os.Open("b")
	s.inner.f = fh1
	s.inner.g = fh2
	s.inner = Inner{}
	_ = fh1
	_ = fh2
}
`
	fileCloseGuardTestRequireCount(t, "parent overwrite invalidates children", parent, 2)

	// A local slice/map is not an escaping host, so storing the handle does not
	// transfer ownership: it must still be closed.
	containers := `package example

import "os"

func f(path string) {
	fh, _ := os.Open(path)
	sl := []*os.File{fh}
	m := map[string]*os.File{"k": fh}
	sl[0] = fh
	m["x"] = fh
	_ = sl
	_ = m
}
`
	fileCloseGuardTestRequireCount(t, "local slice and map store leaks", containers, 1)

	// Closing through a local container slot disposes the handle.
	containersClosed := `package example

import "os"

func f(path string) {
	fh, _ := os.Open(path)
	sl := []*os.File{fh}
	m := map[string]*os.File{"k": fh}
	sl[0].Close()
	m["k"].Close()
}
`
	fileCloseGuardTestRequireCount(t, "close through local containers", containersClosed, 0)

	// A parameter host escapes the function: storing into its field is safe.
	paramHost := `package example

import "os"

type S struct{ f *os.File }

func f(s *S, path string) {
	fh, _ := os.Open(path)
	s.f = fh
}
`
	fileCloseGuardTestRequireCount(t, "parameter host field store", paramHost, 0)

	// A local composite literal field does not escape, but returning the
	// container transfers its contents to the caller.
	returnedLiteral := `package example

import "os"

type S struct{ f *os.File }

func f(path string) *S {
	fh, _ := os.Open(path)
	return &S{f: fh}
}
`
	fileCloseGuardTestRequireCount(t, "returned local literal transfers", returnedLiteral, 0)

	localLiteral := `package example

import "os"

type S struct{ f *os.File }

func f(path string) {
	fh, _ := os.Open(path)
	s := &S{f: fh}
	_ = s
}
`
	fileCloseGuardTestRequireCount(t, "local literal field leaks", localLiteral, 1)

	// A local container populated after construction and then returned hands
	// all of its file slots to the caller.
	assignedThenReturned := `package example

import "os"

type S struct{ f *os.File }

func f(path string) *S {
	s := &S{}
	fh, _ := os.Open(path)
	s.f = fh
	return s
}
`
	fileCloseGuardTestRequireCount(t, "assigned local container returned", assignedThenReturned, 0)
}

func TestFileCloseGuardReturnGlobalAndNamedResult(t *testing.T) {
	fileCloseGuardTestRequireCount(t, "return", fileCloseGuardTestFunc(`
fh, _ := os.Open(path)
return fh`), 0)

	global := `package example

import "os"

var globalFile *os.File

func f(path string) {
	fh, _ := os.Open(path)
	globalFile = fh
}
`
	fileCloseGuardTestRequireCount(t, "global store", global, 0)

	named := `package example

import "os"

func f(path string) (out *os.File) {
	fh, _ := os.Open(path)
	out = fh
	return
}
`
	fileCloseGuardTestRequireCount(t, "named result bare return", named, 0)
}

func TestFileCloseGuardNonOwningStdlib(t *testing.T) {
	calls := []string{
		"io.ReadAll(fh)",
		"io.Copy(w, fh)",
		"io.ReadFull(fh, buf)",
		"bufio.NewScanner(fh)",
		"bufio.NewReader(fh)",
		"bufio.NewWriter(fh)",
		"json.NewDecoder(fh)",
		"json.NewEncoder(fh)",
		"xml.NewDecoder(fh)",
		"csv.NewReader(fh)",
		"fmt.Fprint(os.Stdout, fh)",
		"fmt.Fprintf(os.Stdout, \"%v\", fh)",
		"fmt.Fscan(fh, &v)",
		"fmt.Fscanln(fh, &v)",
		"os.Stat(path)",
	}
	for _, call := range calls {
		src := `package example

import (
	"bufio"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"os"
)

func f(path string) {
	fh, _ := os.Open(path)
	w := io.Discard
	buf := make([]byte, 4)
	var v int
	_ = ` + call + `
}
`
		fileCloseGuardTestRequireCount(t, "non-owning: "+call, src, 1)
	}
}

func TestFileCloseGuardCustomOwner(t *testing.T) {
	localOwner := `package example

import "os"

func takeFile(f *os.File) {
	f.Close()
}

func f(path string) {
	fh, _ := os.Open(path)
	takeFile(fh)
}
`
	fileCloseGuardTestRequireCount(t, "same-package owner function", localOwner, 0)

	methodOwner := `package example

import "os"

type Cleaner struct{}

func (c *Cleaner) CloseFile(f *os.File) {
	f.Close()
}

func f(path string) {
	fh, _ := os.Open(path)
	c := &Cleaner{}
	c.CloseFile(fh)
}
`
	fileCloseGuardTestRequireCount(t, "owner method", methodOwner, 0)

	// An owner that does not close the parameter must not be recognized.
	nonOwner := `package example

import "os"

func useFile(f *os.File) {
	_ = f.Name()
}

func f(path string) {
	fh, _ := os.Open(path)
	useFile(fh)
}
`
	fileCloseGuardTestRequireCount(t, "non-closing custom function", nonOwner, 1)
}

func TestFileCloseGuardParametersAreExternal(t *testing.T) {
	src := `package example

import "os"

func h(f *os.File) {
	_ = f
}
`
	fileCloseGuardTestRequireCount(t, "open parameter not reported", src, 0)

	src = `package example

import "os"

func h(f *os.File) {
	f.Close()
}
`
	fileCloseGuardTestRequireCount(t, "parameter closed", src, 0)
}

func TestFileCloseGuardReturnedClosureOwnsHandle(t *testing.T) {
	// The returned closure closes the captured lock handle: ownership leaves
	// the function and the handle must not be reported.
	src := `package example

import "os"

func lock(path string) func() {
	f, _ := os.OpenFile(path, 0, 0o600)
	return func() { f.Close() }
}
`
	fileCloseGuardTestRequireCount(t, "returned closing closure", src, 0)

	// A returned closure that only reads still owns the captured handle.
	src = `package example

import "os"

func holder(path string) func() string {
	f, _ := os.Open(path)
	return func() string { return f.Name() }
}
`
	fileCloseGuardTestRequireCount(t, "returned capturing closure", src, 0)
}

func TestFileCloseGuardErrorsIsGuard(t *testing.T) {
	src := `package example

import (
	"errors"
	"os"
)

func load(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	_ = f
	return nil
}
`
	fileCloseGuardTestRequireCount(t, "errors.Is then err guard", src, 0)

	// Retry loop with a compound errors.Is condition: the failure branch has
	// a nil handle and a successful open breaks before it; the handle is
	// closed after the loop.
	src = `package example

import (
	"errors"
	"os"
)

func replace(path string) error {
	var f *os.File
	for i := 0; ; i++ {
		var err error
		if f, err = os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_EXCL, 0o600); err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) || i == 99 {
			return err
		}
	}
	cerr := f.Close()
	_ = cerr
	return nil
}
`
	fileCloseGuardTestRequireCount(t, "compound errors.Is retry guard", src, 0)
}

func TestFileCloseGuardClosureReturnDoesNotDuplicateOuter(t *testing.T) {
	src := `package example

import "os"

func f(path string) error {
	fh, _ := os.Open(path)
	defer fh.Close()
	err := func() error { return fh.Sync() }()
	if err != nil {
		return err
	}
	return nil
}
`
	fileCloseGuardTestRequireCount(t, "closure return expression", src, 0)
}

func TestFileCloseGuardRangeOrderAndAssign(t *testing.T) {
	// Range expression is scanned before key/value declaration; string ranges
	// carry no file handle and must not produce findings.
	src := `package example

func f(m map[string]int, items []string) {
	for k, v := range m {
		_ = k
		_ = v
	}
	for _, item := range items {
		_ = item
	}
}
`
	fileCloseGuardTestRequireCount(t, "range over strings", src, 0)

	// Assignment form reuses existing variables; it must not crash and must
	// not treat the new range vars as file handles.
	src = `package example

func f() {
	var k, v string
	m := map[string]string{"a": "b"}
	for k, v = range m {
		_ = k
		_ = v
	}
}
`
	fileCloseGuardTestRequireCount(t, "range assignment form", src, 0)
}

func TestFileCloseGuardNestedCalls(t *testing.T) {
	// Producer nested inside a non-owning stdlib call is unnamed and leaks.
	src := `package example

import (
	"io"
	"os"
)

func f(path string) {
	b, _ := io.ReadAll(os.Open(path))
	_ = b
}
`
	fileCloseGuardTestRequireCount(t, "nested producer in arg", src, 1)

	// Producer nested as a call receiver is still tracked.
	src = `package example

import "os"

func f(path string) string {
	return os.Open(path).Name()
}
`
	fileCloseGuardTestRequireCount(t, "nested producer receiver", src, 1)
}

func TestFileCloseGuardBlankProducerResult(t *testing.T) {
	// The file result position is discarded: impossible to close.
	src := `package example

import "os"

func f(path string) {
	_, err := os.Open(path)
	_ = err
}
`
	fileCloseGuardTestRequireCount(t, "blank file result", src, 1)

	// `_ = existingHandle` after a deferred close is not a new discard.
	src = `package example

import "os"

func f(path string) {
	fh, _ := os.Open(path)
	defer fh.Close()
	_ = fh
}
`
	fileCloseGuardTestRequireCount(t, "read blank after defer", src, 0)
}

func TestFileCloseGuardBaselineDelta(t *testing.T) {
	prev := map[string]int{"a.go": 2, "b.go": 1}

	// Equal counts or decreases pass.
	shrinking := EvaluateBaselineDelta(prev, map[string]int{"a.go": 1, "b.go": 1})
	if len(shrinking) != 0 {
		t.Fatalf("equal/shrink-only should pass, got %v", shrinking)
	}

	// Raising an existing entry is rejected.
	rising := EvaluateBaselineDelta(prev, map[string]int{"a.go": 3, "b.go": 1})
	if len(rising) != 1 || !strings.Contains(rising[0], "a.go") {
		t.Fatalf("rise must be rejected, got %v", rising)
	}

	// Adding a positive new entry is rejected too (prev count is zero).
	newEntry := EvaluateBaselineDelta(prev, map[string]int{"a.go": 2, "c.go": 1})
	if len(newEntry) != 1 || !strings.Contains(newEntry[0], "c.go") {
		t.Fatalf("new positive entry must be rejected, got %v", newEntry)
	}
}

// TestFileCloseGuardReusedErrLatestAllocation covers review fix #2: one err
// name reused across opens must only suppress the latest allocation, and
// reassigning err to a non-producer value must drop the old pairing.
func TestFileCloseGuardReusedErrLatestAllocation(t *testing.T) {
	// f1 succeeds and stays open; f2 fails and the early return must not mute
	// f1 just because both opens share the name err.
	src := `package example

import "os"

func f(path string) error {
	f1, err := os.Open("a")
	if err != nil {
		return err
	}
	f2, err := os.Open("b")
	if err != nil {
		return err
	}
	f2.Close()
	_ = f1
	return nil
}
`
	findings := fileCloseGuardTestScan(t, src)
	if len(findings) != 1 {
		t.Fatalf("want exactly f1 finding, got %d: %+v", len(findings), findings)
	}
	if !strings.Contains(findings[0].Detail, "line 6") {
		t.Fatalf("finding should be for f1 opened at line 6, got %+v", findings[0])
	}

	// A fresh err check still guards the latest handle and a close disposes it.
	src = `package example

import "os"

func f(path string) error {
	f1, err := os.Open("a")
	if err != nil {
		return err
	}
	f1.Close()
	f2, err := os.Open("b")
	if err != nil {
		return err
	}
	defer f2.Close()
	return nil
}
`
	fileCloseGuardTestRequireCount(t, "reused err latest guarded", src, 0)

	// Reassigning err away from the producer breaks the nil-handle implication,
	// so the guard return must still report the open handle.
	src = `package example

import (
	"errors"
	"os"
)

func f(path string) error {
	fh, err := os.Open(path)
	err = errors.New("unrelated")
	if err != nil {
		return err
	}
	return nil
}
`
	fileCloseGuardTestRequireCount(t, "err reassigned clears pairing", src, 1)
}

// TestFileCloseGuardClosureCapturesOnlyReferenced covers review fix #3: a
// returned closure releases only outer handles its body actually references;
// shadowed names do not capture the outer allocation.
func TestFileCloseGuardClosureCapturesOnlyReferenced(t *testing.T) {
	// An empty returned closure must not bleach the outer handle.
	src := `package example

import "os"

func f(path string) func() {
	fh, _ := os.Open(path)
	return func() {}
}
`
	fileCloseGuardTestRequireCount(t, "empty returned closure", src, 1)

	// The closure closes f but never mentions g: g stays reported.
	src = `package example

import "os"

func f(path string) func() {
	f, _ := os.Open("a")
	g, _ := os.Open("b")
	return func() { f.Close() }
}
`
	fileCloseGuardTestRequireCount(t, "closure captures one of two", src, 1)

	// A closure-local shadowing declaration does not capture the outer handle.
	src = `package example

import "os"

func f(path string) func() {
	f, _ := os.Open("a")
	return func() {
		f, _ := os.Open("b")
		f.Close()
	}
}
`
	fileCloseGuardTestRequireCount(t, "shadowed outer not captured", src, 1)

	// A nested closure passed to once.Do references the handle; the returned
	// outer closure owns that capture too.
	src = `package example

import (
	"os"
	"sync"
)

func f(path string) func() {
	f, _ := os.Open(path)
	var once sync.Once
	return func() {
		once.Do(func() { f.Close() })
	}
}
`
	fileCloseGuardTestRequireCount(t, "nested closure capture", src, 0)

	// A closure stored in a variable and then returned by name transfers its
	// real captures.
	src = `package example

import "os"

func f(path string) func() {
	fh, _ := os.Open(path)
	cb := func() { fh.Close() }
	return cb
}
`
	fileCloseGuardTestRequireCount(t, "returned closure variable", src, 0)

	// The same name returned without any reference still does not capture it.
	src = `package example

import "os"

func f(path string) func() {
	fh, _ := os.Open(path)
	_ = fh
	return func() {}
}
`
	fileCloseGuardTestRequireCount(t, "empty literal after blank read", src, 1)

	// Reassigning the closure variable to an empty literal drops the old
	// capture and the old handle is reported.
	src = `package example

import "os"

func f(path string) func() {
	fh, _ := os.Open(path)
	cb := func() { fh.Close() }
	cb = func() {}
	return cb
}
`
	fileCloseGuardTestRequireCount(t, "closure variable reassigned empty", src, 1)
}

// TestFileCloseGuardBranchJoinDisposition covers review fix #4: terminated
// arms are excluded and a handle is disposed only when every surviving exit
// closed it, transferred it or stored it in an escaping host.
func TestFileCloseGuardBranchJoinDisposition(t *testing.T) {
	// Close on one arm, return the handle on the other: both paths dispose it.
	src := `package example

import "os"

func f(path string) *os.File {
	fh, _ := os.Open(path)
	if cond {
		fh.Close()
	} else {
		return fh
	}
	return nil
}
`
	fileCloseGuardTestRequireCount(t, "close arm plus return arm", src, 0)

	// Close on one arm and hand the handle to an owner function on the other.
	src = `package example

import "os"

func take(f *os.File) { f.Close() }

func f(path string) {
	fh, _ := os.Open(path)
	if cond {
		fh.Close()
	} else {
		take(fh)
	}
}
`
	fileCloseGuardTestRequireCount(t, "close arm plus owner arm", src, 0)

	// Switch with a closing case and a returning default.
	src = `package example

import "os"

func f(path string) *os.File {
	fh, _ := os.Open(path)
	switch n {
	case 1:
		fh.Close()
	default:
		return fh
	}
	return nil
}
`
	fileCloseGuardTestRequireCount(t, "switch close plus return", src, 0)

	// One arm closes, the implicit fallthrough path does not: still a leak.
	fileCloseGuardTestRequireCount(t, "if close only then", fileCloseGuardTestFunc(`
fh, _ := os.Open(path)
if cond { fh.Close() }`), 1)

	// P1: reassignment inside one arm orphans the old handle, and a single
	// post-join a.Close() must not bleach it.
	orphan := `package example

import "os"

func f(aPath, bPath string) {
	a, _ := os.Open(aPath)
	if cond {
		b, _ := os.Open(bPath)
		a = b
	}
	a.Close()
}
`
	findings := fileCloseGuardTestScan(t, orphan)
	if len(findings) != 1 {
		t.Fatalf("want exactly orphaned old handle finding, got %d: %+v", len(findings), findings)
	}
	if !strings.Contains(findings[0].Detail, "line 6") {
		t.Fatalf("finding should be for the first open at line 6, got %+v", findings[0])
	}

	// The old handle still reachable through another alias is not orphaned.
	aliasKept := `package example

import "os"

func f(aPath, bPath string) {
	a, _ := os.Open(aPath)
	c := a
	if cond {
		b, _ := os.Open(bPath)
		a = b
	}
	a.Close()
	c.Close()
}
`
	fileCloseGuardTestRequireCount(t, "orphan kept alive by alias", aliasKept, 0)
}

// TestFileCloseGuardOwnerParameterIndices covers review fix #5: only the
// parameter positions an owner function visibly closes transfer ownership.
func TestFileCloseGuardOwnerParameterIndices(t *testing.T) {
	src := `package example

import "os"

func closeSecond(a, b *os.File) {
	b.Close()
}

func f(path string) {
	fh, _ := os.Open(path)
	closeSecond(nil, fh)
}
`
	fileCloseGuardTestRequireCount(t, "second argument closed", src, 0)

	src = `package example

import "os"

func closeSecond(a, b *os.File) {
	b.Close()
}

func f(path string) {
	fh, _ := os.Open(path)
	closeSecond(fh, nil)
}
`
	fileCloseGuardTestRequireCount(t, "first argument not closed", src, 1)

	// Method owners are indexed separately from package-level functions.
	src = `package example

import "os"

type Cleaner struct{}

func (c *Cleaner) closeSecond(a, b *os.File) {
	b.Close()
}

func f(path string) {
	fh, _ := os.Open(path)
	c := &Cleaner{}
	c.closeSecond(nil, fh)
}
`
	fileCloseGuardTestRequireCount(t, "method second argument closed", src, 0)

	// Variadic owners close every argument from the variadic position on.
	src = `package example

import "os"

func closeAll(fs ...*os.File) {
	for _, f := range fs {
		f.Close()
	}
}

func f(path string) {
	fh, _ := os.Open(path)
	closeAll(fh)
}
`
	fileCloseGuardTestRequireCount(t, "variadic owner", src, 0)

	// A receiver method that closes one field must not bleach a sibling field.
	src = `package example

import "os"

type S struct{ a, b *os.File }

func (s *S) closeA() { s.a.Close() }

func f() {
	s := &S{}
	sa, _ := os.Open("a")
	sb, _ := os.Open("b")
	s.a = sa
	s.b = sb
	s.closeA()
}
`
	fileCloseGuardTestRequireCount(t, "receiver field close keeps sibling leak", src, 1)

	// Closing the exact receiver field disposes it.
	src = `package example

import "os"

type S struct{ a *os.File }

func (s *S) closeA() { s.a.Close() }

func f() {
	s := &S{}
	sa, _ := os.Open("a")
	s.a = sa
	s.closeA()
}
`
	fileCloseGuardTestRequireCount(t, "receiver field close", src, 0)

	// Only the parameter at the closed position is transferred (review
	// example closeFirst(a, b)).
	src = `package example

import "os"

func closeFirst(a, b *os.File) {
	a.Close()
}

func f(path string) {
	fh, _ := os.Open(path)
	closeFirst(fh, nil)
}
`
	fileCloseGuardTestRequireCount(t, "first argument closed", src, 0)

	src = `package example

import "os"

func closeFirst(a, b *os.File) {
	a.Close()
}

func f(path string) {
	fh, _ := os.Open(path)
	closeFirst(nil, fh)
}
`
	fileCloseGuardTestRequireCount(t, "second argument not closed by closeFirst", src, 1)

	// A close guarded by an if is not unconditional ownership: the helper may
	// return on the other path.
	src = `package example

import (
	"os"
)

func closeMaybe(f *os.File, err error) {
	if err != nil {
		f.Close()
	}
}

func f(path string) {
	fh, _ := os.Open(path)
	closeMaybe(fh, nil)
}
`
	fileCloseGuardTestRequireCount(t, "conditional close is not owner", src, 1)

	// Variadic tail is transferred only when the variadic parameter itself is
	// closed; closing a fixed leading parameter must not cover rest.
	src = `package example

import "os"

func closeFirst(a *os.File, rest ...*os.File) {
	a.Close()
}

func f(path string) {
	fh, _ := os.Open(path)
	closeFirst(nil, fh)
}
`
	fileCloseGuardTestRequireCount(t, "variadic tail not covered by fixed close", src, 1)

	src = `package example

import "os"

func closeFirst(a *os.File, rest ...*os.File) {
	a.Close()
}

func f(path string) {
	fh, _ := os.Open(path)
	closeFirst(fh)
}
`
	fileCloseGuardTestRequireCount(t, "fixed variadic argument closed", src, 0)

	// A nil guard counts only when it is == nil and protects the exact file
	// parameter that is closed.
	src = `package example

import "os"

func closeGuarded(f *os.File) {
	if f == nil {
		return
	}
	f.Close()
}

func f(path string) {
	fh, _ := os.Open(path)
	closeGuarded(fh)
}
`
	fileCloseGuardTestRequireCount(t, "exact file nil guard is owner", src, 0)

	src = `package example

import "os"

func closeOther(a, b *os.File) {
	if b == nil {
		return
	}
	a.Close()
}

func f(path string) {
	fh, _ := os.Open(path)
	closeOther(fh, nil)
}
`
	fileCloseGuardTestRequireCount(t, "guard on another parameter is not owner", src, 1)

	// A plain for-loop may execute zero times, so its close is not
	// unconditional ownership.
	src = `package example

import "os"

func closeInLoop(f *os.File) {
	for i := 0; i < 1; i++ {
		f.Close()
	}
}

func f(path string) {
	fh, _ := os.Open(path)
	closeInLoop(fh)
}
`
	fileCloseGuardTestRequireCount(t, "for-loop close is not unconditional owner", src, 1)
}

// TestFileCloseGuardClosureVarBranchIntersection covers review fix #3: a
// closure variable reassigned only on one branch must not carry the capture
// through a post-branch return.
func TestFileCloseGuardClosureVarBranchIntersection(t *testing.T) {
	src := `package example

import "os"

func f(path string) func() {
	fh, _ := os.Open(path)
	cb := func() {}
	if cond {
		cb = func() { fh.Close() }
	}
	return cb
}
`
	fileCloseGuardTestRequireCount(t, "one-arm closure reassignment", src, 1)

	src = `package example

import "os"

func f(path string) func() {
	fh, _ := os.Open(path)
	cb := func() { fh.Close() }
	if cond {
		cb = func() { fh.Close() }
	} else {
		cb = func() { fh.Close() }
	}
	return cb
}
`
	fileCloseGuardTestRequireCount(t, "both arms same capture", src, 0)

	// A closure variable untouched by the branch keeps its capture.
	src = `package example

import "os"

func f(path string) func() {
	fh, _ := os.Open(path)
	cb := func() { fh.Close() }
	if cond {
		_ = fh
	}
	return cb
}
`
	fileCloseGuardTestRequireCount(t, "closure var unchanged across branch", src, 0)
}

// TestFileCloseGuardHostAliasShadowAndIntersection covers review fix #4:
// non-host reassignment clears the alias, inner shadowing hides parameters,
// and host aliases must hold on every branch exit.
func TestFileCloseGuardHostAliasShadowAndIntersection(t *testing.T) {
	// Reassigning a host alias to a local value clears its escaping status.
	src := `package example

import "os"

type S struct{ f *os.File }

func f(path string) {
	s := &S{}
	other := &S{}
	s = other
	fh, _ := os.Open(path)
	s.f = fh
	_ = s
}
`
	fileCloseGuardTestRequireCount(t, "reassigned local loses host", src, 1)

	// An inner declaration shadows the parameter; slots on it are local.
	src = `package example

import "os"

type S struct{ f *os.File }

func f(s *S, path string) {
	if cond {
		inner := &S{}
		fh, _ := os.Open(path)
		inner.f = fh
		_ = s
	}
}
`
	fileCloseGuardTestRequireCount(t, "inner shadow is local", src, 1)

	// Host alias reassigned to a local on one arm does not survive the join.
	src = `package example

import "os"

type S struct{ f *os.File }

func f(s *S, path string) {
	h := s
	if cond {
		h = &S{}
	}
	fh, _ := os.Open(path)
	h.f = fh
}
`
	fileCloseGuardTestRequireCount(t, "host alias intersection dropped", src, 1)

	// Without the one-arm reassignment the alias is a host on every path.
	src = `package example

import "os"

type S struct{ f *os.File }

func f(s *S, path string) {
	h := s
	if cond {
		_ = h
	}
	fh, _ := os.Open(path)
	h.f = fh
}
`
	fileCloseGuardTestRequireCount(t, "host alias intersection kept", src, 0)
}

// TestFileCloseGuardLoops covers review fix #6 loop state: the zero-iteration
// implicit exit carries suppression and error guards inside the body still
// mute the failed-open allocation.
func TestFileCloseGuardLoops(t *testing.T) {
	src := `package example

import "os"

func f(paths []string) error {
	for _, path := range paths {
		fh, err := os.Open(path)
		if err != nil {
			return err
		}
		fh.Close()
	}
	return nil
}
`
	fileCloseGuardTestRequireCount(t, "range open with guard and close", src, 0)

	src = `package example

import "os"

func f(paths []string) {
	for _, path := range paths {
		fh, _ := os.Open(path)
		_ = fh
	}
}
`
	fileCloseGuardTestRequireCount(t, "range open without close", src, 1)

	src = `package example

import "os"

func f(path string) error {
	for i := 0; i < 3; i++ {
		fh, err := os.Open(path)
		if err != nil {
			return err
		}
		fh.Close()
	}
	return nil
}
`
	fileCloseGuardTestRequireCount(t, "for init open with guard and close", src, 0)
}

// TestFileCloseGuardRound3BoundaryCases covers the third review round:
// intersection starting at the first exit, named results not escaping,
// single-parameter nil guards, and true same-name shadowing.
func TestFileCloseGuardRound3BoundaryCases(t *testing.T) {
	// Closure variable bound on both arms (no pre-bound closure) must survive
	// the intersection and transfer the captured handle.
	src := `package example

import "os"

func f(path string) func() {
	fh, _ := os.Open(path)
	var cb func()
	if cond {
		cb = func() { fh.Close() }
	} else {
		cb = func() { fh.Close() }
	}
	return cb
}
`
	fileCloseGuardTestRequireCount(t, "both arms bind closure variable", src, 0)

	// Host alias bound to different parameters on each arm stays a host when
	// the depth agrees on every exit.
	src = `package example

import "os"

type S struct{ f *os.File }

func f(p1, p2 *S, path string) {
	var h *S
	if cond {
		h = p1
	} else {
		h = p2
	}
	fh, _ := os.Open(path)
	h.f = fh
}
`
	fileCloseGuardTestRequireCount(t, "host alias bound on both arms", src, 0)

	// A named result slot is not an escaping host on an explicit return that
	// does not return the result; handleReturn owns the correct return forms.
	src = `package example

import "os"

func f(path string) (res *os.File, err error) {
	fh, _ := os.Open(path)
	res = fh
	return nil, err
}
`
	fileCloseGuardTestRequireCount(t, "named result slot explicit return leaks", src, 1)

	// The same named result transferred by a bare return is still safe.
	src = `package example

import "os"

func f(path string) (res *os.File) {
	fh, _ := os.Open(path)
	res = fh
	return
}
`
	fileCloseGuardTestRequireCount(t, "named result bare return transfers", src, 0)

	// A nil guard on a while two file parameters are closed does not make the
	// multi-parameter close unconditional ownership.
	src = `package example

import "os"

func closeAB(a, b *os.File) {
	if a == nil {
		return
	}
	a.Close()
	b.Close()
}

func f(path string) {
	fh, _ := os.Open(path)
	closeAB(fh, nil)
}
`
	fileCloseGuardTestRequireCount(t, "nil guard with two closed params", src, 1)

	// True same-name shadow: an inner `s := &S{}` shadows parameter s.
	src = `package example

import "os"

type S struct{ f *os.File }

func f(s *S, path string) {
	if cond {
		s := &S{}
		fh, _ := os.Open(path)
		s.f = fh
		_ = s
	}
}
`
	fileCloseGuardTestRequireCount(t, "same-name inner shadow is local", src, 1)
}

// TestFileCloseGuardRound4ReviewCases covers the fourth review round:
// fileErr agreement across exits, sequential aliases, range exits, receiver
// closes beside a nil guard, and unnamed parameter positions.
func TestFileCloseGuardRound4ReviewCases(t *testing.T) {
	// 1. Conditional reuse of err with different opens drops the pairing so
	// the outer orphaned handle is not muted. The failed-open result of the
	// reused call may be reported conservatively too; the key assertion is the
	// outer allocation at line 6 is still reported.
	src := `package example

import "os"

func f() {
	a, err := os.Open("a")
	if cond {
		a, err = os.Open("b")
	}
	if err != nil {
		return
	}
	a.Close()
}
`
	findings := fileCloseGuardTestScan(t, src)
	var outerReturn bool
	for _, finding := range findings {
		if strings.Contains(finding.Detail, "line 6") &&
			strings.Contains(finding.Detail, "return path") {
			outerReturn = true
		}
	}
	if !outerReturn {
		t.Fatalf("outer handle must be reported on the err-guard return path when err pairings disagree, got %+v", findings)
	}

	// Negative control: a single stable err pairing still suppresses the
	// error path and the deferred close disposes the handle.
	src = `package example

import "os"

func f(path string) error {
	fh, err := os.Open(path)
	if err != nil {
		return err
	}
	defer fh.Close()
	return nil
}
`
	fileCloseGuardTestRequireCount(t, "stable err pairing still safe", src, 0)

	// 2. Aliases resolve in statement order: x.Close() targets a even though x
	// is reassigned to b afterwards.
	src = `package example

import "os"

func closeViaAlias(a, b *os.File) {
	x := a
	x.Close()
	x = b
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeViaAlias(fh, nil)
}
`
	fileCloseGuardTestRequireCount(t, "alias close before reassignment", src, 0)

	src = `package example

import "os"

func closeViaAlias(a, b *os.File) {
	x := a
	x.Close()
	x = b
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeViaAlias(nil, fh)
}
`
	fileCloseGuardTestRequireCount(t, "reassigned parameter not closed", src, 1)

	// 3. A return/branch inside a range before Close makes the loop close
	// conditional, so the variadic owner is not recognized.
	src = `package example

import "os"

func closeMaybe(fs ...*os.File) {
	for _, f := range fs {
		if cond {
			return
		}
		f.Close()
	}
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeMaybe(fh)
}
`
	fileCloseGuardTestRequireCount(t, "range with early return not owner", src, 1)

	// A return inside a nested function literal only exits the closure, so the
	// following loop close remains unconditional.
	src = `package example

import "os"

func closeMaybe(fs ...*os.File) {
	for _, f := range fs {
		func() { return }()
		f.Close()
	}
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeMaybe(fh)
}
`
	fileCloseGuardTestRequireCount(t, "closure return does not exit range", src, 0)

	// 4. A receiver field close alongside a parameter nil guard is not the
	// single-parameter ownership case.
	src = `package example

import "os"

type S struct{ f *os.File }

func (s *S) closeBoth(f *os.File) {
	if f == nil {
		return
	}
	f.Close()
	s.f.Close()
}

func caller(path string) {
	s := &S{}
	fh, _ := os.Open(path)
	s.closeBoth(fh)
}
`
	fileCloseGuardTestRequireCount(t, "nil guard with receiver close not owner", src, 1)

	// 5. A blank identifier still occupies its argument position: the closed
	// parameter b is the second argument.
	src = `package example

import "os"

func closeSecond(_ *os.File, b *os.File) {
	b.Close()
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeSecond(nil, fh)
}
`
	fileCloseGuardTestRequireCount(t, "blank first param, second closed", src, 0)

	src = `package example

import "os"

func closeSecond(_ *os.File, b *os.File) {
	b.Close()
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeSecond(fh, nil)
}
`
	fileCloseGuardTestRequireCount(t, "first argument ignored by owner", src, 1)
}

// TestFileCloseGuardUnnamedParameterIndex covers the len(Field.Names)==0
// branch of fileCloseGuardIndexFunc. Go syntax forbids mixing unnamed and
// named parameters in one declaration, so this shape cannot be produced by
// the parser; build the AST directly and assert the positional index.
func TestFileCloseGuardUnnamedParameterIndex(t *testing.T) {
	fileStar := &ast.StarExpr{X: &ast.SelectorExpr{
		X: ast.NewIdent("os"), Sel: ast.NewIdent("File"),
	}}
	fn := &ast.FuncDecl{
		Name: ast.NewIdent("closeSecond"),
		Type: &ast.FuncType{Params: &ast.FieldList{List: []*ast.Field{
			{Type: fileStar},
			{Names: []*ast.Ident{ast.NewIdent("b")}, Type: fileStar},
		}}},
		Body: &ast.BlockStmt{List: []ast.Stmt{
			&ast.ExprStmt{X: &ast.CallExpr{Fun: &ast.SelectorExpr{
				X: ast.NewIdent("b"), Sel: ast.NewIdent("Close"),
			}}},
		}},
	}
	idx := fileCloseGuardNewIndex()
	fileCloseGuardIndexFunc(idx, fn, "os", map[string]bool{"os": true}, nil)
	sig, ok := idx.owners["os"]["closeSecond"]
	if !ok {
		t.Fatalf("owner signature not indexed: %+v", idx.owners["os"])
	}
	if !sig.closed[1] {
		t.Fatalf("second parameter must be index 1 after an unnamed first field, got closed=%v", sig.closed)
	}
	if sig.closed[0] {
		t.Fatalf("unnamed first field must not be indexed as closed, got closed=%v", sig.closed)
	}
}

// TestFileCloseGuardRound5ReviewCases covers the fifth review round:
// aliases must be dropped on non-owner RHS values and multi-assignments, RHS
// calls are classified before LHS aliases change, var aliases chain through
// existing aliases, and goto exits a range before the close.
func TestFileCloseGuardRound5ReviewCases(t *testing.T) {
	// 1a. Reassignment from a call drops the old alias: x.Close() targets the
	// new non-parameter value, not a.
	src := `package example

import "os"

func otherFile() *os.File { return nil }

func closeViaFactory(a *os.File) {
	x := a
	x = otherFile()
	x.Close()
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeViaFactory(fh)
}
`
	fileCloseGuardTestRequireCount(t, "call RHS drops old alias", src, 1)

	// 1b. A multi-assignment from a producer call also drops x's alias.
	src = `package example

import "os"

func closeViaMulti(a *os.File) {
	x := a
	var err error
	x, err = os.Open("y")
	x.Close()
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeViaMulti(fh)
}
`
	fileCloseGuardTestRequireCount(t, "multi-assign producer RHS drops alias", src, 1)

	// 1c. Paired RHS identifiers update aliases from the pre-assignment table,
	// including swaps: after x, y = y, x, x points at b.
	src = `package example

import "os"

func closeSwap(a, b *os.File) {
	x, y := a, b
	x, y = y, x
	x.Close()
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeSwap(fh, nil)
}
`
	fileCloseGuardTestRequireCount(t, "swapped alias closes b only", src, 1)

	// 2. RHS calls are classified before LHS aliases are updated, so the Close
	// inside `x = x.Close()` still targets the old parameter alias.
	src = `package example

import "os"

func closeDuringAssign(a *os.File) {
	x := a
	x = x.Close()
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeDuringAssign(fh)
}
`
	fileCloseGuardTestRequireCount(t, "rhs close uses pre-assign alias", src, 0)

	// 3a. var aliases resolve through an existing alias chain.
	src = `package example

import "os"

func closeViaVar(a *os.File) {
	x := a
	var y = x
	y.Close()
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeViaVar(fh)
}
`
	fileCloseGuardTestRequireCount(t, "chained var alias closes parameter", src, 0)

	// 3b. A var initialized from a call is not an owner alias.
	src = `package example

import "os"

func otherFile() *os.File { return nil }

func closeViaVarCall(a *os.File) {
	var y = otherFile()
	y.Close()
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeViaVarCall(fh)
}
`
	fileCloseGuardTestRequireCount(t, "var from call is not an alias", src, 1)

	// 4. goto before the range Close makes it conditional.
	src = `package example

import "os"

func closeMaybe(fs ...*os.File) {
	for _, f := range fs {
		if cond {
			goto done
		}
		f.Close()
	done:
		_ = f
	}
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeMaybe(fh)
}
`
	fileCloseGuardTestRequireCount(t, "goto before range close not owner", src, 1)

	// 4b. A Close scanned before the goto statement is still unconditional for
	// the iterations that reach it; the goto cannot retroactively uncount it.
	src = `package example

import "os"

func closeMaybeAfterClose(fs ...*os.File) {
	for _, f := range fs {
		f.Close()
		if cond {
			goto done
		}
	done:
		_ = f
	}
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeMaybeAfterClose(fh)
}
`
	fileCloseGuardTestRequireCount(t, "close before goto stays owner", src, 0)
}

// TestFileCloseGuardRound6ReviewCases covers the sixth review round: alias
// state is isolated inside range bodies and deferred closures, and loop-exit
// detection follows Go nesting for break/continue labels.
func TestFileCloseGuardRound6ReviewCases(t *testing.T) {
	// P1: an assignment inside the range body must not create an outer alias
	// for a variable that had no parameter meaning before the loop. The
	// post-loop close is conditional on a non-empty loop and is not ownership.
	src := `package example

import "os"

func closeAfterRange(fs ...*os.File) {
	var last *os.File
	for _, f := range fs {
		last = f
	}
	last.Close()
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeAfterRange(fh)
}
`
	fileCloseGuardTestRequireCount(t, "range body alias does not leak", src, 1)

	// P1: an alias reassigned inside a deferred closure must not affect the
	// straight-line close that already ran before the defer executes.
	src = `package example

import "os"

func closeViaDeferLeak(a, b *os.File) {
	x := b
	defer func() {
		x = a
	}()
	x.Close()
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeViaDeferLeak(fh, nil)
}
`
	fileCloseGuardTestRequireCount(t, "defer alias does not leak to outer close", src, 1)

	// P2: an unlabeled break in an inner switch leaves only the switch; the
	// following range-body close is still unconditional.
	src = `package example

import "os"

func closeMaybe(fs ...*os.File) {
	for _, f := range fs {
		switch cond {
		case 1:
			break
		default:
			_ = f
		}
		f.Close()
	}
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeMaybe(fh)
}
`
	fileCloseGuardTestRequireCount(t, "break in inner switch does not exit range", src, 0)

	// P2: break/continue in an inner loop target that inner loop.
	src = `package example

import "os"

func closeMaybe(fs ...*os.File) {
	for _, f := range fs {
		for _, g := range fs {
			if cond {
				break
			}
			continue
		}
		f.Close()
	}
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeMaybe(fh)
}
`
	fileCloseGuardTestRequireCount(t, "break/continue in inner loop do not exit range", src, 0)

	// P2: an unlabeled break directly under an if (no inner loop/switch) exits
	// the outer range, so the close is conditional.
	src = `package example

import "os"

func closeMaybe(fs ...*os.File) {
	for _, f := range fs {
		if cond {
			break
		}
		f.Close()
	}
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeMaybe(fh)
}
`
	fileCloseGuardTestRequireCount(t, "break outside inner construct exits range", src, 1)

	// P2: a labeled break targeting the outer labeled range exits it.
	src = `package example

import "os"

func closeMaybe(fs ...*os.File) {
loop:
	for _, f := range fs {
		if cond {
			break loop
		}
		f.Close()
	}
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeMaybe(fh)
}
`
	fileCloseGuardTestRequireCount(t, "labeled break targets outer range", src, 1)
}

// TestFileCloseGuardRound7ReviewCases covers the seventh review round:
// reassigned parameters and range variables lose their bindings, var
// declarations shadow and snapshot RHS values, and receiver closes inside a
// deferred closure propagate recvDirect.
func TestFileCloseGuardRound7ReviewCases(t *testing.T) {
	// 1a. Reassigning a parameter from a call must drop its binding: the
	// following Close targets the new value, not the original handle.
	src := `package example

import "os"

func otherFile() *os.File { return nil }

func closeReassigned(a *os.File) {
	a = otherFile()
	a.Close()
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeReassigned(fh)
}
`
	fileCloseGuardTestRequireCount(t, "reassigned parameter close not owner", src, 1)

	// 1b. A swap rebinds both parameters in RHS snapshot order; a then points
	// at b, so the caller's first argument is not closed.
	src = `package example

import "os"

func closeSwapped(a, b *os.File) {
	a, b = b, a
	a.Close()
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeSwapped(fh, nil)
}
`
	fileCloseGuardTestRequireCount(t, "swapped parameter close targets b", src, 1)

	// 1c. Reassigning the range variable inside the body drops its binding.
	src = `package example

import "os"

func otherFile() *os.File { return nil }

func closeRangeReassigned(fs ...*os.File) {
	for _, f := range fs {
		f = otherFile()
		f.Close()
	}
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeRangeReassigned(fh)
}
`
	fileCloseGuardTestRequireCount(t, "reassigned range variable close not owner", src, 1)

	// 2a. A var declaration without an initializer shadows the range variable.
	src = `package example

import "os"

func closeVarShadow(fs ...*os.File) {
	for _, f := range fs {
		var f *os.File
		f.Close()
	}
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeVarShadow(fh)
}
`
	fileCloseGuardTestRequireCount(t, "var shadow clears range binding", src, 1)

	// 2b. A multi-value producer declaration also shadows the range variable.
	src = `package example

import "os"

func closeVarMultiValue(fs ...*os.File) {
	for _, f := range fs {
		var f, err = os.Open("y")
		_ = err
		f.Close()
	}
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeVarMultiValue(fh)
}
`
	fileCloseGuardTestRequireCount(t, "multi-value var shadow clears range binding", src, 1)

	// 2c. Multi-name var declarations resolve chained aliases with paired RHS.
	src = `package example

import "os"

func closeVarPair(a, b *os.File) {
	x := a
	var p, q = x, b
	p.Close()
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeVarPair(fh, nil)
}
`
	fileCloseGuardTestRequireCount(t, "multi-name var pair resolves first alias", src, 0)

	src = `package example

import "os"

func closeVarPair(a, b *os.File) {
	x := a
	var p, q = x, b
	p.Close()
}

func caller(path string) {
	fh, _ := os.Open(path)
	closeVarPair(nil, fh)
}
`
	fileCloseGuardTestRequireCount(t, "multi-name var pair leaves second param open", src, 1)

	// 3. A receiver Close inside a deferred closure must propagate the
	// receiver-direct flag to the owner signature.
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "client.go", `package example

type S struct{}

func (r *S) closeDeferred() {
	defer func() { r.Close() }()
}
`, 0)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	fn := file.Decls[1].(*ast.FuncDecl)
	_, recvDirect, _ := fileCloseGuardUnconditionalCloses(fn.Body, map[string]bool{}, map[string]int{}, "r")
	if !recvDirect {
		t.Fatal("deferred closure receiver close must mark recvDirect")
	}
}

// TestFileCloseGuardRepoRoot locates the repository root.
func TestFileCloseGuardRepoRoot(t *testing.T) {
	root := FileCloseGuardRepoRoot()
	if !fileCloseGuardIsRepoRoot(root) {
		t.Fatalf("repo root %q does not contain extensions/ and tools/httpguard", root)
	}
}

// TestExtensionsNoNewUnclosedFiles scans the real extensions/ tree and enforces
// the shrink-only baseline. Set UPDATE_FILECLOSEGUARD_BASELINE=1 to regenerate
// it; raising an existing count or adding an entry is refused.
func TestExtensionsNoNewUnclosedFiles(t *testing.T) {
	repoRoot := FileCloseGuardRepoRoot()
	findings, checked, err := FileCloseGuardScanExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("FileCloseGuardScanExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	baselinePath := filepath.Join(repoRoot, "tools", "httpguard", FileCloseGuardBaselineFilename)
	actual := FileCloseGuardCountByFile(findings)

	var baseline FileCloseGuardBaseline
	if os.Getenv("UPDATE_FILECLOSEGUARD_BASELINE") == "1" {
		if prev, perr := fileCloseGuardLoadBaselineAtPath(baselinePath); perr == nil {
			if problems := EvaluateBaselineDelta(prev.Files, actual); len(problems) > 0 {
				for _, problem := range problems {
					t.Errorf("refusing to raise baseline: %s", problem)
				}
				t.Fatal("baseline update refused; fix the new leak instead")
			}
			baseline.Description = prev.Description
		} else {
			baseline.Description = FileCloseGuardBaselineDescription
		}
		baseline.Files = actual
		raw, err := json.MarshalIndent(baseline, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(baselinePath, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote baseline %s with %d file(s)", baselinePath, len(actual))
		return
	}

	raw, err := os.ReadFile(baselinePath)
	if err != nil {
		t.Fatalf("read %s: %v (run UPDATE_FILECLOSEGUARD_BASELINE=1 after triage)", baselinePath, err)
	}
	if err := json.Unmarshal(raw, &baseline); err != nil {
		t.Fatalf("parse baseline: %v", err)
	}
	if baseline.Files == nil {
		baseline.Files = map[string]int{}
	}

	t.Logf("checked %d non-test Go files: %d finding(s) across %d file(s)", checked, len(findings), len(actual))

	for file, limit := range baseline.Files {
		if actual[file] == 0 {
			t.Errorf("stale baseline entry %q (%d) has no findings; remove it from %s", file, limit, FileCloseGuardBaselineFilename)
		}
	}

	problems, _ := FileCloseGuardEvaluateBaseline(findings, baseline.Files)
	for _, problem := range problems {
		t.Error(problem)
	}

	// Shrink-only comparison against the baseline at the base revision.
	if prev, ok := fileCloseGuardLoadBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}
}

func fileCloseGuardLoadBaselineAtPath(path string) (FileCloseGuardBaseline, error) {
	var b FileCloseGuardBaseline
	raw, err := os.ReadFile(path)
	if err != nil {
		return b, err
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return b, err
	}
	if b.Files == nil {
		b.Files = map[string]int{}
	}
	return b, nil
}

func fileCloseGuardLoadBaselineAtBase(t *testing.T, repoRoot string) (FileCloseGuardBaseline, bool) {
	t.Helper()
	baseRef := strings.TrimSpace(os.Getenv("CI_BASE_SHA"))
	if baseRef == "" {
		return FileCloseGuardBaseline{}, false
	}
	cmd := exec.Command("git", "-C", repoRoot, "show", baseRef+":"+FileCloseGuardBaselinePath)
	out, err := cmd.Output()
	if err != nil {
		return FileCloseGuardBaseline{}, false
	}
	var b FileCloseGuardBaseline
	if err := json.Unmarshal(out, &b); err != nil {
		t.Fatalf("parse base baseline at %s: %v", baseRef, err)
	}
	if b.Files == nil {
		b.Files = map[string]int{}
	}
	return b, true
}
