package httpguard

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// timerGuardScan parses one snippet and returns its findings.
func timerGuardScan(t *testing.T, src string) []Finding {
	t.Helper()
	findings, err := ScanTimerGuardFile("example.go", []byte(src))
	if err != nil {
		t.Fatalf("ScanTimerGuardFile: %v\n%s", err, src)
	}
	return findings
}

func timerGuardCountKind(findings []Finding, kind FindingKind) int {
	n := 0
	for _, f := range findings {
		if f.Kind == kind {
			n++
		}
	}
	return n
}

// TestTimerGuardTimeAfterPlacement covers the loop-depth and scope rules for
// time.After: only calls textually inside a loop body are reported, a closure
// resets loop depth, and an outer loop never taints closure code.
func TestTimerGuardTimeAfterPlacement(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "single select outside loop is allowed",
			src: `package p
import "time"
func f() {
	select {
	case <-time.After(time.Second):
	}
}
`,
			want: 0,
		},
		{
			name: "select inside for loop is reported",
			src: `package p
import "time"
func f() {
	for {
		select {
		case <-time.After(time.Second):
		}
	}
}
`,
			want: 1,
		},
		{
			name: "direct After in for body is reported",
			src: `package p
import "time"
func f() {
	for time.Now().Before(time.Now()) {
		_ = time.After(time.Second)
	}
}
`,
			want: 1,
		},
		{
			name: "After in range body is reported",
			src: `package p
import "time"
func f(ch chan int) {
	for range ch {
		_ = time.After(time.Second)
	}
}
`,
			want: 1,
		},
		{
			name: "closure inside outer loop has independent depth",
			src: `package p
import "time"
func f() {
	for {
		go func() {
			select {
			case <-time.After(time.Second):
			}
		}()
	}
}
`,
			want: 0,
		},
		{
			name: "closure with its own loop is reported",
			src: `package p
import "time"
func f() {
	for {
		go func() {
			for {
				_ = time.After(time.Second)
			}
		}()
	}
}
`,
			want: 1,
		},
		{
			name: "loop inside switch case is reported",
			src: `package p
import "time"
func f(n int) {
	switch n {
	case 1:
		for {
			_ = time.After(time.Second)
		}
	}
}
`,
			want: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := timerGuardScan(t, tc.src)
			got := timerGuardCountKind(findings, TimerGuardKindTimerAfterInLoop)
			if got != tc.want {
				t.Fatalf("wanted %d loop After finding(s), got %d: %v", tc.want, got, findings)
			}
		})
	}
}

// TestTimerGuardTimeImportResolution ensures only the real stdlib time package
// (under its import name or alias) is tracked, and local shadowing is honored.
func TestTimerGuardTimeImportResolution(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "aliased import tm",
			src: `package p
import tm "time"
func f() {
	for {
		_ = tm.After(tm.Second)
	}
}
`,
			want: 1,
		},
		{
			name: "local variable named time shadows package",
			src: `package p
import "time"
func f() {
	time := 1
	_ = time.After(time.Second)
}
`,
			want: 0,
		},
		{
			name: "parameter named time shadows package",
			src: `package p
import "time"
func f(time int) {
	_ = time.After(time.Second)
}
`,
			want: 0,
		},
		{
			name: "local shadow inside nested block",
			src: `package p
import "time"
func f() {
	{
		time := 1
		_ = time.After(time.Second)
	}
	_ = time.Second
}
`,
			want: 0,
		},
		{
			name: "dot import tracked",
			src: `package p
import . "time"
func f() {
	for {
		_ = After(Second)
	}
}
`,
			want: 1,
		},
		{
			name: "unrelated package selector not tracked",
			src: `package p
import "time"
func f() {
	clock := struct{ After func() }{}
	clock.After()
}
`,
			want: 0,
		},
		{
			name: "no time import means no findings",
			src: `package p
func f() {
	for {
		_ = time.After(1)
	}
}
`,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := timerGuardScan(t, tc.src)
			if len(findings) != tc.want {
				t.Fatalf("wanted %d finding(s), got %d: %v", tc.want, len(findings), findings)
			}
		})
	}
}

// TestTimerGuardTickAlwaysReported covers time.Tick, which can never be
// stopped, in any non-test function body.
func TestTimerGuardTickAlwaysReported(t *testing.T) {
	src := `package p
import "time"
func f() {
	_ = time.Tick(time.Second)
}
`
	findings := timerGuardScan(t, src)
	if got := timerGuardCountKind(findings, TimerGuardKindTimerTick); got != 1 {
		t.Fatalf("wanted 1 Tick finding, got %d: %v", got, findings)
	}

	shadowed := `package p
import "time"
func f(time int) {
	_ = time.Tick(time.Second)
}
`
	if findings := timerGuardScan(t, shadowed); len(findings) != 0 {
		t.Fatalf("shadowed Tick must not be reported: %v", findings)
	}
}

// TestTimerGuardNewTimerLifecycle covers Stop, aliases, shadowing, reassignment
// and the several ownership-transfer forms.
func TestTimerGuardNewTimerLifecycle(t *testing.T) {
	leakCases := []struct {
		name string
		src  string
	}{
		{"bare ticker", `package p
import "time"
func f() {
	t := time.NewTicker(time.Second)
	_ = t
}`},
		{"bare timer", `package p
import "time"
func f() {
	t := time.NewTimer(time.Second)
	_ = t
}`},
		{"anonymous direct channel range", `package p
import "time"
func f() {
	for range time.NewTicker(time.Second).C {
	}
}`},
		{"timer channel only used", `package p
import "time"
func f() {
	t := time.NewTicker(time.Second)
	ch := t.C
	for range ch {
	}
}`},
		{"shadowed inner timer leaks", `package p
import "time"
func f() {
	t := time.NewTicker(time.Second)
	t.Stop()
	{
		t := time.NewTimer(time.Second)
		_ = t
	}
}`},
		{"cross-case stop does not cover another case timer", `package p
import (
	"context"
	"time"
)
func f(ctx context.Context, notify chan struct{}) {
	var timer *time.Timer
	for {
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-notify:
			if timer == nil {
				timer = time.NewTimer(time.Second)
				_ = timer.C
			}
		}
	}
}`},
	}
	for _, tc := range leakCases {
		t.Run("leak/"+tc.name, func(t *testing.T) {
			findings := timerGuardScan(t, tc.src)
			if got := timerGuardCountKind(findings, TimerGuardKindTimerUnstopped); got != 1 {
				t.Fatalf("wanted 1 unstopped finding, got %d: %v", got, findings)
			}
		})
	}

	safeCases := []struct {
		name string
		src  string
	}{
		{"defer stop", `package p
import "time"
func f() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
}`},
		{"direct stop", `package p
import "time"
func f() {
	t := time.NewTimer(time.Second)
	t.Stop()
}`},
		{"alias deferred stop", `package p
import "time"
func f() {
	t := time.NewTicker(time.Second)
	u := t
	defer u.Stop()
}`},
		{"direct constructor stop", `package p
import "time"
func f() {
	defer time.NewTicker(time.Second).Stop()
}`},
		{"stop inside deferred closure", `package p
import "time"
func f() {
	t := time.NewTicker(time.Second)
	defer func() { t.Stop() }()
}`},
		{"stop helper closure defined before assignment", `package p
import "time"
func f() {
	var timer *time.Timer
	stop := func() {
		if timer != nil {
			timer.Stop()
		}
	}
	defer stop()
	timer = time.NewTimer(time.Second)
}`},
		{"direct return constructor", `package p
import "time"
func f() *time.Ticker {
	return time.NewTicker(time.Second)
}`},
		{"return variable", `package p
import "time"
func f() *time.Ticker {
	t := time.NewTicker(time.Second)
	return t
}`},
		{"passed to function", `package p
import "time"
func sink(t *time.Ticker) { _ = t }
func f() {
	t := time.NewTicker(time.Second)
	sink(t)
}`},
		{"stored in struct field", `package p
import "time"
type H struct{ t *time.Ticker }
func f(h *H) {
	t := time.NewTicker(time.Second)
	h.t = t
}`},
		{"stored in map", `package p
import "time"
func f(m map[string]*time.Ticker) {
	t := time.NewTicker(time.Second)
	m["k"] = t
}`},
		{"stored in slice", `package p
import "time"
func f(a []*time.Ticker) {
	t := time.NewTicker(time.Second)
	a[0] = t
}`},
		{"assigned to package level variable", `package p
import "time"
var global *time.Ticker
func f() {
	t := time.NewTicker(time.Second)
	global = t
}`},
		{"shadow block both stopped", `package p
import "time"
func f() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	{
		u := time.NewTimer(time.Second)
		defer u.Stop()
	}
}`},
	}
	for _, tc := range safeCases {
		t.Run("safe/"+tc.name, func(t *testing.T) {
			findings := timerGuardScan(t, tc.src)
			if len(findings) != 0 {
				t.Fatalf("expected no findings, got %v", findings)
			}
		})
	}
}

// TestTimerGuardVarInitializerTraversal ensures var/const initializers are
// walked at the current loop depth: time.After and time.Tick inside a loop are
// detected even when bound to a local var, and constructors in nested calls are
// observed too.
func TestTimerGuardVarInitializerTraversal(t *testing.T) {
	inLoop := `package p
import "time"
func f() {
	for {
		var ch = time.After(time.Second)
		<-ch
		var tk = time.Tick(time.Second)
		_ = tk
		var wrapped = wrap(time.After(time.Second))
		_ = wrapped
	}
}
func wrap(v <-chan time.Time) <-chan time.Time { return v }
`
	findings := timerGuardScan(t, inLoop)
	if got := timerGuardCountKind(findings, TimerGuardKindTimerAfterInLoop); got != 2 {
		t.Fatalf("wanted 2 loop After findings from var initializers, got %d: %v", got, findings)
	}
	if got := timerGuardCountKind(findings, TimerGuardKindTimerTick); got != 1 {
		t.Fatalf("wanted 1 Tick finding from var initializer, got %d: %v", got, findings)
	}

	outsideLoop := `package p
import "time"
func f() {
	var ch = time.After(time.Second)
	<-ch
}
`
	if findings := timerGuardScan(t, outsideLoop); timerGuardCountKind(findings, TimerGuardKindTimerAfterInLoop) != 0 {
		t.Fatalf("time.After in a var initializer outside a loop must not be flagged: %v", findings)
	}

	// A timer constructor in a var initializer is still bound and tracked.
	stopped := `package p
import "time"
func f() {
	var t = time.NewTicker(time.Second)
	t.Stop()
}
`
	if findings := timerGuardScan(t, stopped); len(findings) != 0 {
		t.Fatalf("var-bound ticker stopped explicitly must be clean: %v", findings)
	}
	leaked := `package p
import "time"
func f() {
	var t = time.NewTimer(time.Second)
	_ = t
}
`
	if findings := timerGuardScan(t, leaked); timerGuardCountKind(findings, TimerGuardKindTimerUnstopped) != 1 {
		t.Fatalf("wanted 1 unstopped var-bound timer, got %v", findings)
	}
}

// TestTimerGuardCompositeLiteralOwnership verifies timers nested in struct,
// slice and map composite literals are associated with the host variable so
// returning the host transfers ownership, while a local host that never leaves
// the function and is never stopped still leaks.
func TestTimerGuardCompositeLiteralOwnership(t *testing.T) {
	returnStruct := `package p
import "time"
type H struct{ timer *time.Timer }
func f() *H {
	h := &H{timer: time.NewTimer(time.Second)}
	return h
}
`
	if findings := timerGuardScan(t, returnStruct); len(findings) != 0 {
		t.Fatalf("returning the struct host must transfer the embedded timer: %v", findings)
	}

	returnSlice := `package p
import "time"
func f() []*time.Ticker {
	t := time.NewTicker(time.Second)
	host := []*time.Ticker{t}
	return host
}
`
	if findings := timerGuardScan(t, returnSlice); len(findings) != 0 {
		t.Fatalf("returning the slice host must transfer the embedded ticker: %v", findings)
	}

	returnMap := `package p
import "time"
func f() map[string]*time.Timer {
	host := map[string]*time.Timer{"k": time.NewTimer(time.Second)}
	return host
}
`
	if findings := timerGuardScan(t, returnMap); len(findings) != 0 {
		t.Fatalf("returning the map host must transfer the embedded timer: %v", findings)
	}

	localLeak := `package p
import "time"
type H struct{ timer *time.Timer }
func f() {
	h := &H{timer: time.NewTimer(time.Second)}
	_ = h
}
`
	findings := timerGuardScan(t, localLeak)
	if got := timerGuardCountKind(findings, TimerGuardKindTimerUnstopped); got != 1 {
		t.Fatalf("wanted 1 unstopped embedded timer in a local host, got %d: %v", got, findings)
	}
}

// TestTimerGuardReassignmentReplacesBinding ensures a sequential reassignment
// detaches the overwritten allocation: stopping the current value must not
// whitewash the earlier timer, which leaks.
func TestTimerGuardReassignmentReplacesBinding(t *testing.T) {
	src := `package p
import "time"
func f() {
	t := time.NewTimer(time.Second)
	t = time.NewTimer(time.Second)
	t.Stop()
}
`
	findings := timerGuardScan(t, src)
	if len(findings) != 1 {
		t.Fatalf("wanted exactly 1 finding for the overwritten timer, got %v", findings)
	}
	if findings[0].Line != 4 {
		t.Fatalf("the overwritten first timer at line 4 must be reported, got line %d", findings[0].Line)
	}

	// The deferred-stop form behaves the same.
	deferred := `package p
import "time"
func f() {
	t := time.NewTicker(time.Second)
	t = time.NewTicker(time.Second)
	defer t.Stop()
}
`
	findings = timerGuardScan(t, deferred)
	if len(findings) != 1 || findings[0].Line != 4 {
		t.Fatalf("wanted the first ticker at line 4 reported, got %v", findings)
	}

	// An alias keeps the old allocation reachable and stoppable independently.
	alias := `package p
import "time"
func f() {
	t := time.NewTimer(time.Second)
	u := t
	t = time.NewTimer(time.Second)
	u.Stop()
}
`
	findings = timerGuardScan(t, alias)
	if len(findings) != 1 {
		t.Fatalf("only the orphaned second timer should be reported, got %v", findings)
	}
}

// TestTimerGuardReassignmentClearsDirectStop ensures a direct Stop (plain or
// deferred method call) applies only to the value present at that moment and
// must not whitewash a timer assigned afterwards. A closure-captured Stop
// (defer func(){ t.Stop() }()) still applies to the final value.
func TestTimerGuardReassignmentClearsDirectStop(t *testing.T) {
	direct := `package p
import "time"
func f() {
	t := time.NewTimer(time.Second)
	t.Stop()
	t = time.NewTimer(time.Second)
}
`
	findings := timerGuardScan(t, direct)
	if len(findings) != 1 || findings[0].Line != 6 {
		t.Fatalf("the timer assigned after direct Stop must be reported, got %v", findings)
	}

	deferredMethod := `package p
import "time"
func f() {
	t := time.NewTimer(time.Second)
	defer t.Stop()
	t = time.NewTimer(time.Second)
}
`
	findings = timerGuardScan(t, deferredMethod)
	if len(findings) != 1 || findings[0].Line != 6 {
		t.Fatalf("the timer assigned after deferred method Stop must be reported, got %v", findings)
	}

	// Closure-captured deferred Stop reads the variable at return time and
	// therefore covers the reassigned value.
	closure := `package p
import "time"
func f() {
	t := time.NewTimer(time.Second)
	defer func() { t.Stop() }()
	t = time.NewTimer(time.Second)
}
`
	if findings := timerGuardScan(t, closure); len(findings) != 0 {
		t.Fatalf("closure-captured deferred Stop must cover the reassigned timer: %v", findings)
	}
}

// TestTimerGuardBranchUnion keeps timers created in mutually exclusive
// branches reachable through the shared variable. A Stop after the branch
// stops the union; without one every branch timer leaks.
func TestTimerGuardBranchUnion(t *testing.T) {
	stopCases := map[string]string{
		"if/else": `package p
import "time"
func f(cond bool) {
	var t *time.Timer
	if cond {
		t = time.NewTimer(time.Second)
	} else {
		t = time.NewTimer(time.Second)
	}
	t.Stop()
}
`,
		"switch": `package p
import "time"
func f(n int) {
	var t *time.Timer
	switch n {
	case 1:
		t = time.NewTimer(time.Second)
	case 2:
		t = time.NewTimer(time.Second)
	}
	t.Stop()
}
`,
		"select": `package p
import (
	"context"
	"time"
)
func f(ctx context.Context, ch chan struct{}) {
	var t *time.Timer
	select {
	case <-ch:
		t = time.NewTimer(time.Second)
	default:
		t = time.NewTimer(time.Second)
	}
	t.Stop()
}
`,
	}
	for name, src := range stopCases {
		t.Run(name+" stopped after branches", func(t *testing.T) {
			if findings := timerGuardScan(t, src); len(findings) != 0 {
				t.Fatalf("post-branch Stop must cover both branch timers: %v", findings)
			}
		})
	}

	leakCases := map[string]string{
		"if/else": `package p
import "time"
func f(cond bool) {
	var t *time.Timer
	if cond {
		t = time.NewTimer(time.Second)
	} else {
		t = time.NewTimer(time.Second)
	}
	_ = t
}
`,
		"switch": `package p
import "time"
func f(n int) {
	var t *time.Timer
	switch n {
	case 1:
		t = time.NewTimer(time.Second)
	case 2:
		t = time.NewTimer(time.Second)
	}
	_ = t
}
`,
	}
	for name, src := range leakCases {
		t.Run(name+" no stop leaks both", func(t *testing.T) {
			findings := timerGuardScan(t, src)
			if got := timerGuardCountKind(findings, TimerGuardKindTimerUnstopped); got != 2 {
				t.Fatalf("wanted both mutually-exclusive branch timers reported, got %d: %v", got, findings)
			}
		})
	}
}

// TestTimerGuardMultiAssignSnapshot verifies all RHS values are snapshotted
// before any LHS is updated, so a swap of two timers keeps both bindings
// distinct and stopping each current value is recognized.
func TestTimerGuardMultiAssignSnapshot(t *testing.T) {
	swapBothStopped := `package p
import "time"
func f() {
	t := time.NewTimer(time.Second)
	u := time.NewTimer(time.Second)
	t, u = u, t
	t.Stop()
	u.Stop()
}
`
	if findings := timerGuardScan(t, swapBothStopped); len(findings) != 0 {
		t.Fatalf("swapped timers both stopped must not be reported: %v", findings)
	}

	// Stopping only one side leaves the other swapped allocation unstopped.
	swapOneStopped := `package p
import "time"
func f() {
	t := time.NewTimer(time.Second)
	u := time.NewTimer(time.Second)
	t, u = u, t
	t.Stop()
}
`
	findings := timerGuardScan(t, swapOneStopped)
	if len(findings) != 1 {
		t.Fatalf("wanted exactly one unstopped timer after partial swap stop, got %v", findings)
	}
}

// TestTimerGuardHostSlotOverwrite ensures overwriting a host field or element
// detaches the timer previously owned by that slot; the old timer is reported
// unless independently stopped/escaped, while surviving slots still transfer
// with the host.
func TestTimerGuardHostSlotOverwrite(t *testing.T) {
	fieldNil := `package p
import "time"
type H struct{ timer *time.Timer }
func f() *H {
	h := &H{timer: time.NewTimer(time.Second)}
	h.timer = nil
	return h
}
`
	if findings := timerGuardScan(t, fieldNil); timerGuardCountKind(findings, TimerGuardKindTimerUnstopped) != 1 {
		t.Fatalf("overwritten field timer must be reported after return h: %v", findings)
	}

	fieldReplace := `package p
import "time"
type H struct{ timer *time.Timer }
func f() *H {
	h := &H{timer: time.NewTimer(time.Second)}
	h.timer = time.NewTimer(time.Second)
	return h
}
`
	findings := timerGuardScan(t, fieldReplace)
	if len(findings) != 1 || findings[0].Line != 5 {
		t.Fatalf("only the old field timer (line 5) must be reported, got %v", findings)
	}

	siblingPreserved := `package p
import "time"
type H struct{ a, b *time.Timer }
func f() *H {
	t1 := time.NewTimer(time.Second)
	t2 := time.NewTimer(time.Second)
	h := &H{a: t1, b: t2}
	h.a = nil
	return h
}
`
	findings = timerGuardScan(t, siblingPreserved)
	if len(findings) != 1 {
		t.Fatalf("only the overwritten slot timer t1 must be reported, got %v", findings)
	}

	sliceElement := `package p
import "time"
func f() []*time.Timer {
	a := []*time.Timer{time.NewTimer(time.Second)}
	a[0] = nil
	return a
}
`
	if findings := timerGuardScan(t, sliceElement); timerGuardCountKind(findings, TimerGuardKindTimerUnstopped) != 1 {
		t.Fatalf("overwritten slice element timer must be reported: %v", findings)
	}

	mapElement := `package p
import "time"
func f() map[string]*time.Timer {
	m := map[string]*time.Timer{"k": time.NewTimer(time.Second)}
	m["k"] = nil
	return m
}
`
	if findings := timerGuardScan(t, mapElement); timerGuardCountKind(findings, TimerGuardKindTimerUnstopped) != 1 {
		t.Fatalf("overwritten map element timer must be reported: %v", findings)
	}
}

// TestTimerGuardBranchDoesNotWhitewashOtherBranch ensures a Stop on one
// mutually exclusive branch (or a Stop before the branch) cannot mark a new
// timer created on another branch as stopped.
func TestTimerGuardBranchDoesNotWhitewashOtherBranch(t *testing.T) {
	stopOneBranch := `package p
import "time"
func f(cond bool) {
	var t *time.Timer
	if cond {
		t = time.NewTimer(time.Second)
		t.Stop()
	} else {
		t = time.NewTimer(time.Second)
	}
	_ = t
}
`
	findings := timerGuardScan(t, stopOneBranch)
	if len(findings) != 1 {
		t.Fatalf("the else-branch timer must remain unstopped, got %v", findings)
	}
	if findings[0].Line != 9 {
		t.Fatalf("expected the else-branch allocation at line 9, got %d", findings[0].Line)
	}

	beforeStop := `package p
import "time"
func f(cond bool) {
	t := time.NewTimer(time.Second)
	t.Stop()
	if cond {
		t = time.NewTimer(time.Second)
	} else {
		t = time.NewTimer(time.Second)
	}
	_ = t
}
`
	findings = timerGuardScan(t, beforeStop)
	if got := timerGuardCountKind(findings, TimerGuardKindTimerUnstopped); got != 2 {
		t.Fatalf("the pre-branch Stop must not cover fresh branch timers, got %d: %v", got, findings)
	}
}

// TestTimerGuardHostSlotsAliasAndReuse covers copying host slots through
// aliases/swaps and clearing old slots when a short declaration reuses a name.
func TestTimerGuardHostSlotsAliasAndReuse(t *testing.T) {
	copyAlias := `package p
import "time"
type H struct{ timer *time.Timer }
func f() *H {
	h1 := &H{timer: time.NewTimer(time.Second)}
	h2 := h1
	return h2
}
`
	if findings := timerGuardScan(t, copyAlias); len(findings) != 0 {
		t.Fatalf("returning the alias must preserve nested ownership: %v", findings)
	}

	swapHosts := `package p
import "time"
type H struct{ timer *time.Timer }
func f() *H {
	h1 := &H{timer: time.NewTimer(time.Second)}
	h2 := &H{timer: time.NewTimer(time.Second)}
	h1, h2 = h2, h1
	return h1
}
`
	findings := timerGuardScan(t, swapHosts)
	if len(findings) != 1 {
		t.Fatalf("after swap, only the host not returned must leak, got %v", findings)
	}

	defReuse := `package p
import "time"
type H struct{ timer *time.Timer }
func f() *H {
	h := &H{timer: time.NewTimer(time.Second)}
	h, x := &H{timer: time.NewTimer(time.Second)}, 1
	_ = x
	return h
}
`
	findings = timerGuardScan(t, defReuse)
	if len(findings) != 1 {
		t.Fatalf("reused short-declaration name must drop the old slot timer, got %v", findings)
	}
}

// TestTimerGuardClosureLocalReassignment distinguishes a closure-local
// variable (direct stop/reassignment semantics) from an outer captured one.
func TestTimerGuardClosureLocalReassignment(t *testing.T) {
	local := `package p
import "time"
func f() {
	func() {
		t := time.NewTimer(time.Second)
		t.Stop()
		t = time.NewTimer(time.Second)
		_ = t
	}()
}
`
	findings := timerGuardScan(t, local)
	if len(findings) != 1 {
		t.Fatalf("the closure-local timer assigned after Stop must be reported, got %v", findings)
	}

	captured := `package p
import "time"
func f() {
	t := time.NewTimer(time.Second)
	defer func() { t.Stop() }()
	t = time.NewTimer(time.Second)
}
`
	if findings := timerGuardScan(t, captured); len(findings) != 0 {
		t.Fatalf("captured closure Stop must still cover the reassigned value: %v", findings)
	}
}

// TestTimerGuardParentSlotOverwrite ensures replacing a parent field drops
// all nested child slots and mounts the new RHS slots under the parent path.
func TestTimerGuardParentSlotOverwrite(t *testing.T) {
	dropChildren := `package p
import "time"
type Sub struct{ timer *time.Timer }
type H struct{ sub Sub }
func f() *H {
	h := &H{sub: Sub{timer: time.NewTimer(time.Second)}}
	h.sub = Sub{}
	return h
}
`
	if findings := timerGuardScan(t, dropChildren); len(findings) != 1 {
		t.Fatalf("overwriting h.sub must detach h.sub.timer, got %v", findings)
	}

	mountChildren := `package p
import "time"
type Sub struct{ timer *time.Timer }
type H struct{ sub Sub }
func f() *H {
	h := &H{sub: Sub{timer: time.NewTimer(time.Second)}}
	h.sub = Sub{timer: time.NewTimer(time.Second)}
	return h
}
`
	findings := timerGuardScan(t, mountChildren)
	if len(findings) != 1 || findings[0].Line != 6 {
		t.Fatalf("only the old nested timer at line 6 must be reported, got %v", findings)
	}
}

// TestTimerGuardExternalHostSlotsSentinel ensures snapshot/restore/merge keep
// b.slots == nil for untracked external hosts (parameters, receivers, package
// variables and map/slice parameters). A field/index write after any mutually
// exclusive branch must still be treated as an escape, not as a tracked local
// composite slot.
func TestTimerGuardExternalHostSlotsSentinel(t *testing.T) {
	branches := map[string]string{
		"if":     `if cond { _ = %s } else { _ = %s }`,
		"switch": `switch n { case 1: _ = %s; default: _ = %s }`,
		"select": `select { case <-ch: _ = %s; default: _ = %s }`,
	}
	hosts := []struct {
		name       string
		header     string
		hostName   string
		assignment string
	}{
		{
			name:       "parameter field",
			header:     `func f(h *H, n int, ch chan struct{}, cond bool) {`,
			hostName:   "h",
			assignment: `h.timer = time.NewTimer(time.Second)`,
		},
		{
			name:       "receiver field",
			header:     `func (h *H) f(n int, ch chan struct{}, cond bool) {`,
			hostName:   "h",
			assignment: `h.timer = time.NewTimer(time.Second)`,
		},
		{
			name:       "package field",
			header:     "var g *H\nfunc f(n int, ch chan struct{}, cond bool) {",
			hostName:   "g",
			assignment: `g.timer = time.NewTimer(time.Second)`,
		},
		{
			name:       "map index",
			header:     `func f(m map[string]*time.Timer, n int, ch chan struct{}, cond bool) {`,
			hostName:   "m",
			assignment: `m["k"] = time.NewTimer(time.Second)`,
		},
	}
	for _, host := range hosts {
		for branchName, branchTpl := range branches {
			t.Run(host.name+"/"+branchName, func(t *testing.T) {
				branch := fmt.Sprintf(branchTpl, host.hostName, host.hostName)
				src := "package p\nimport \"time\"\ntype H struct{ timer *time.Timer }\n" +
					host.header + "\n\t" + branch + "\n\t" + host.assignment + "\n}\n"
				if findings := timerGuardScan(t, src); len(findings) != 0 {
					t.Fatalf("external host write after %s must escape: %v", branchName, findings)
				}
			})
		}
	}
}

// TestTimerGuardEmptyCompositeHostTrackedAfterBranch ensures a local empty
// composite literal keeps its non-nil slots map through a branch, so a later
// field assignment is still tracked and reported when the host never escapes.
func TestTimerGuardEmptyCompositeHostTrackedAfterBranch(t *testing.T) {
	branches := []string{
		`if cond { _ = h } else { _ = h }`,
		`switch n { case 1: _ = h; default: _ = h }`,
		`select { case <-ch: _ = h; default: _ = h }`,
	}
	for _, branch := range branches {
		src := `package p
import "time"
type H struct{ timer *time.Timer }
func f(n int, ch chan struct{}, cond bool) {
	h := &H{}
` + "\t" + branch + `
	h.timer = time.NewTimer(time.Second)
}
`
		findings := timerGuardScan(t, src)
		if got := timerGuardCountKind(findings, TimerGuardKindTimerUnstopped); got != 1 {
			t.Fatalf("tracked local host after branch must report the field timer, got %v", findings)
		}
	}
}

// TestTimerGuardExternalHostReassignedInAllBranches ensures the pre-branch
// non-nil slot map is not carried into branches that reassign a local host to
// an external (parameter) value. A field write after the branch must escape and
// must not be reported as a tracked local slot.
func TestTimerGuardExternalHostReassignedInAllBranches(t *testing.T) {
	src := `package p
import "time"
type H struct{ timer *time.Timer }
func f(cond bool, ext *H) {
	h := &H{}
	if cond {
		h = ext
	} else {
		h = ext
	}
	h.timer = time.NewTimer(time.Second)
}
`
	if findings := timerGuardScan(t, src); len(findings) != 0 {
		t.Fatalf("external host reassigned in both branches must escape the later field write: %v", findings)
	}

	// Switch and select variants with a default covering every path.
	variants := map[string]string{
		"switch": `func f(n int, ch chan struct{}, ext *H) {
	h := &H{}
	switch n {
	case 1:
		h = ext
	default:
		h = ext
	}
	h.timer = time.NewTimer(time.Second)
}
`,
		"select": `func f(n int, ch chan struct{}, ext *H) {
	h := &H{}
	select {
	case <-ch:
		h = ext
	default:
		h = ext
	}
	h.timer = time.NewTimer(time.Second)
}
`,
	}
	for name, body := range variants {
		src := "package p\nimport \"time\"\ntype H struct{ timer *time.Timer }\n" + body
		if findings := timerGuardScan(t, src); len(findings) != 0 {
			t.Fatalf("%s variant must not report the external host field write: %v", name, findings)
		}
	}
}

// TestTimerGuardEmptyCompositeAliasTrackedAfterBranch ensures an alias of an
// empty local composite host keeps the non-nil empty slots sentinel through an
// identifier RHS copy and branch merge, so a later field write is still tracked
// and reported rather than treated as an external escape.
func TestTimerGuardEmptyCompositeAliasTrackedAfterBranch(t *testing.T) {
	branches := []string{
		`if cond { _ = h } else { _ = h }`,
		`switch n { case 1: _ = h; default: _ = h }`,
		`select { case <-ch: _ = h; default: _ = h }`,
	}
	for _, branch := range branches {
		src := `package p
import "time"
type H struct{ timer *time.Timer }
func f(n int, ch chan struct{}, cond bool) {
	original := &H{}
	h := original
` + "\t" + branch + `
	h.timer = time.NewTimer(time.Second)
}
`
		findings := timerGuardScan(t, src)
		if got := timerGuardCountKind(findings, TimerGuardKindTimerUnstopped); got != 1 {
			t.Fatalf("empty composite alias after branch must report the field timer, got %v", findings)
		}
	}
}

// TestTimerGuardVarAliasPreservesHostSentinel ensures a var declaration alias
// (var h = original) copies the tracked host slots and alias group, so a later
// field write is visible to the original and returning it transfers ownership.
func TestTimerGuardVarAliasPreservesHostSentinel(t *testing.T) {
	src := `package p
import "time"
type H struct{ timer *time.Timer }
func f() *H {
	original := &H{}
	var h = original
	h.timer = time.NewTimer(time.Second)
	return original
}
`
	if findings := timerGuardScan(t, src); len(findings) != 0 {
		t.Fatalf("var alias field write must escape through the original: %v", findings)
	}

	// A fresh composite in a var declaration remains a tracked local host.
	tracked := `package p
import "time"
type H struct{ timer *time.Timer }
func f() {
	var h = &H{}
	h.timer = time.NewTimer(time.Second)
}
`
	if findings := timerGuardScan(t, tracked); timerGuardCountKind(findings, TimerGuardKindTimerUnstopped) != 1 {
		t.Fatalf("var composite host field timer must be reported when it does not escape: %v", findings)
	}
}

// TestTimerGuardPointerAliasGroupSync ensures pointer aliases share host slot
// state in both directions: a write through one alias is visible to the other,
// and escaping either alias covers the current shared timers; overwriting a
// slot through one alias detaches that timer for the whole group.
func TestTimerGuardPointerAliasGroupSync(t *testing.T) {
	writeAliasReturnOriginal := `package p
import "time"
type H struct{ timer *time.Timer }
func f() *H {
	original := &H{}
	h := original
	h.timer = time.NewTimer(time.Second)
	return original
}
`
	if findings := timerGuardScan(t, writeAliasReturnOriginal); len(findings) != 0 {
		t.Fatalf("write through alias must be visible when returning the original: %v", findings)
	}

	writeOriginalReturnAlias := `package p
import "time"
type H struct{ timer *time.Timer }
func f() *H {
	original := &H{}
	h := original
	original.timer = time.NewTimer(time.Second)
	return h
}
`
	if findings := timerGuardScan(t, writeOriginalReturnAlias); len(findings) != 0 {
		t.Fatalf("write through original must be visible when returning the alias: %v", findings)
	}

	overwriteDetaches := `package p
import "time"
type H struct{ timer *time.Timer }
func f() *H {
	original := &H{timer: time.NewTimer(time.Second)}
	h := original
	h.timer = nil
	return original
}
`
	findings := timerGuardScan(t, overwriteDetaches)
	if len(findings) != 1 {
		t.Fatalf("overwritten timer must be detached from the shared host and reported, got %v", findings)
	}
}

// TestTimerGuardBranchAliasGroupIsolation ensures a branch-local alias added
// to a host group is removed when the mutually exclusive branch is analyzed,
// so the other branch's escape cannot see a timer leaked in the first branch.
func TestTimerGuardBranchAliasGroupIsolation(t *testing.T) {
	leak := `package p
import "time"
type H struct{ timer *time.Timer }
func f(cond bool) *H {
	original := &H{}
	if cond {
		h := original
		h.timer = time.NewTimer(time.Second)
		return nil
	} else {
		return original
	}
}
`
	findings := timerGuardScan(t, leak)
	if len(findings) != 1 {
		t.Fatalf("the then-branch timer must not be escaped through the else-branch alias: %v", findings)
	}

	safe := `package p
import "time"
type H struct{ timer *time.Timer }
func f(cond bool) *H {
	original := &H{}
	if cond {
		h := original
		h.timer = time.NewTimer(time.Second)
		return h
	} else {
		return original
	}
}
`
	if findings := timerGuardScan(t, safe); len(findings) != 0 {
		t.Fatalf("both branches escape their own host, so no finding: %v", findings)
	}
}

// TestTimerGuardValueCopyDoesNotShareGroup ensures a bare value struct/array
// copy owns an independent slot map; only pointer/slice/map hosts share groups.
func TestTimerGuardValueCopyDoesNotShareGroup(t *testing.T) {
	src := `package p
import "time"
type H struct{ timer *time.Timer }
func f() H {
	original := H{}
	h := original
	h.timer = time.NewTimer(time.Second)
	return original
}
`
	findings := timerGuardScan(t, src)
	if len(findings) != 1 {
		t.Fatalf("a value-copy field write must not escape through the original value: %v", findings)
	}
}

// TestTimerGuardGroupStatePropagation ensures a stop/escape state held by any
// group member applies to timers newly written into the shared host.
func TestTimerGuardGroupStatePropagation(t *testing.T) {
	escaped := `package p
import "time"
type H struct{ timer *time.Timer }
func sink(*H) {}
func f() {
	original := &H{}
	h := original
	sink(original)
	h.timer = time.NewTimer(time.Second)
}
`
	if findings := timerGuardScan(t, escaped); len(findings) != 0 {
		t.Fatalf("a timer written after the host escaped must be covered: %v", findings)
	}

	stopped := `package p
import "time"
type H struct{ timer *time.Timer }
func f() {
	original := &H{}
	h := original
	h.Stop()
	h.timer = time.NewTimer(time.Second)
}
`
	if findings := timerGuardScan(t, stopped); len(findings) != 0 {
		t.Fatalf("a timer written after the shared host was stopped must be covered: %v", findings)
	}
}

// TestTimerGuardMergeGroupConsistency ensures an old alias group is retained
// after merge only when every covered branch keeps the same group. A branch
// that reassigns the host to a different group must not let returning the old
// alias scan the other branch's newly created host timers.
func TestTimerGuardMergeGroupConsistency(t *testing.T) {
	inconsistent := `package p
import "time"
type H struct{ timer *time.Timer }
func f(cond bool) *H {
	original := &H{}
	h := original
	if cond {
		h.timer = time.NewTimer(time.Second)
	} else {
		h = &H{}
		h.timer = time.NewTimer(time.Second)
	}
	return original
}
`
	findings := timerGuardScan(t, inconsistent)
	if len(findings) != 1 {
		t.Fatalf("the other branch's new-host timer must not escape via the old alias: %v", findings)
	}

	consistent := `package p
import "time"
type H struct{ timer *time.Timer }
func f(cond bool) *H {
	original := &H{}
	h := original
	if cond {
		h.timer = time.NewTimer(time.Second)
	} else {
		h.timer = time.NewTimer(time.Second)
	}
	return original
}
`
	if findings := timerGuardScan(t, consistent); len(findings) != 0 {
		t.Fatalf("same group on every branch should remain shared and escape via original: %v", findings)
	}
}

// TestTimerGuardReferenceHostTypeDetection covers parenthesized address-of
// composites and named slice/map/pointer types, ensuring only reference hosts
// share an alias group while value structs/arrays do not.
func TestTimerGuardReferenceHostTypeDetection(t *testing.T) {
	shared := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "parenthesized pointer composite",
			src: `package p
import "time"
type H struct{ timer *time.Timer }
func f() *H {
	original := (&H{})
	h := original
	h.timer = time.NewTimer(time.Second)
	return original
}
`,
		},
		{
			name: "parenthesized pointer stays tracked without return",
			src: `package p
import "time"
type H struct{ timer *time.Timer }
func f() {
	original := (&H{})
	h := original
	h.timer = time.NewTimer(time.Second)
	_ = original
}
`,
			want: 1,
		},
		{
			name: "named slice",
			src: `package p
import "time"
type T []*time.Timer
func f() []*time.Timer {
	original := T{}
	h := original
	h[0] = time.NewTimer(time.Second)
	return original
}
`,
		},
		{
			name: "named map",
			src: `package p
import "time"
type M map[string]*time.Timer
func f() map[string]*time.Timer {
	original := M{}
	h := original
	h["k"] = time.NewTimer(time.Second)
	return original
}
`,
		},
		{
			name: "named slice alias chain",
			src: `package p
import "time"
type T = []*time.Timer
type A T
func f() []*time.Timer {
	original := A{}
	h := original
	h[0] = time.NewTimer(time.Second)
	return original
}
`,
		},
	}
	for _, tc := range shared {
		t.Run("shared/"+tc.name, func(t *testing.T) {
			findings := timerGuardScan(t, tc.src)
			if len(findings) != tc.want {
				t.Fatalf("want %d finding(s), got %d: %v", tc.want, len(findings), findings)
			}
		})
	}

	value := []struct {
		name string
		src  string
	}{
		{
			name: "parenthesized value struct",
			src: `package p
import "time"
type H struct{ timer *time.Timer }
func f() H {
	original := (H{})
	h := original
	h.timer = time.NewTimer(time.Second)
	return original
}
`,
		},
		{
			name: "named struct value",
			src: `package p
import "time"
type S struct{ timer *time.Timer }
func f() S {
	original := S{}
	h := original
	h.timer = time.NewTimer(time.Second)
	return original
}
`,
		},
	}
	for _, tc := range value {
		t.Run("value/"+tc.name, func(t *testing.T) {
			findings := timerGuardScan(t, tc.src)
			if len(findings) != 1 {
				t.Fatalf("value-copy field write must not escape through original: %v", findings)
			}
		})
	}
}

// TestTimerGuardLocalTypeShadowAndDeref covers lexical type shadowing and
// dereferenced composite literals.
func TestTimerGuardLocalTypeShadowAndDeref(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "local struct shadows package slice",
			src: `package p
import "time"
type T []*time.Timer
func f() T {
	type T struct{ timer *time.Timer }
	original := T{}
	h := original
	h.timer = time.NewTimer(time.Second)
	return original
}
`,
			want: 1,
		},
		{
			name: "dereferenced struct copy is tracked but does not escape",
			src: `package p
import "time"
type H struct{ timer *time.Timer }
func f() {
	original := *(&H{})
	h := original
	h.timer = time.NewTimer(time.Second)
	_ = original
}
`,
			want: 1,
		},
		{
			name: "dereferenced named slice stays a shared reference host",
			src: `package p
import "time"
type MySlice []*time.Timer
func f() []*time.Timer {
	original := *(&MySlice{})
	h := original
	h[0] = time.NewTimer(time.Second)
	return original
}
`,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := timerGuardScan(t, tc.src)
			if len(findings) != tc.want {
				t.Fatalf("want %d finding(s), got %d: %v", tc.want, len(findings), findings)
			}
		})
	}
}

// TestTimerGuardLocalTypeChainResolvedAtDeclarationSite ensures a local alias
// chain (type A H) keeps the H visible when A was declared, so a later or inner
// same-named local type cannot retroactively change A's underlying kind.
func TestTimerGuardLocalTypeChainResolvedAtDeclarationSite(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "outer alias meets inner shadowed type",
			src: `package p
import "time"
type H []*time.Timer
func f() []*time.Timer {
	type A H
	{
		type H struct{ timer *time.Timer }
		original := A{}
		h := original
		h[0] = time.NewTimer(time.Second)
		return original
	}
}
`,
			want: 0,
		},
		{
			name: "same-block alias declared before shadowing type",
			src: `package p
import "time"
type H []*time.Timer
func f() []*time.Timer {
	type A H
	type H struct{ timer *time.Timer }
	original := A{}
	h := original
	h[0] = time.NewTimer(time.Second)
	return original
}
`,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := timerGuardScan(t, tc.src)
			if len(findings) != tc.want {
				t.Fatalf("want %d finding(s), got %d: %v", tc.want, len(findings), findings)
			}
		})
	}
}

// TestExtensionsNoNewTimerLeaks scans the real extensions/ tree and enforces
// the shrink-only timer_leak_baseline.json. Set UPDATE_TIMERGUARD_BASELINE=1 to
// regenerate it; new files and raised counts are refused.
func TestExtensionsNoNewTimerLeaks(t *testing.T) {
	repoRoot := TimerGuardFindRepoRoot()
	findings, checked, err := ScanTimerGuardExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ScanTimerGuardExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	var baseline Baseline
	if os.Getenv("UPDATE_TIMERGUARD_BASELINE") == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: timerGuardBaselineDescription, Files: actual}
		if prev, err := LoadBaseline(TimerGuardBaselineFilename); err == nil {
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
		if err := os.WriteFile(TimerGuardBaselineFilename, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(TimerGuardBaselineFilename)
		if err != nil {
			t.Fatalf("LoadBaseline: %v", err)
		}
	}

	t.Logf("checked %d non-test Go files under extensions/: %d timer finding(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	if prev, ok := timerGuardLoadBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	for _, problem := range EvaluateTimerGuardBaseline(findings, baseline.Files) {
		t.Error(problem)
	}
}

func timerGuardLoadBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	baseRef := strings.TrimSpace(os.Getenv("CI_BASE_SHA"))
	if baseRef == "" {
		return Baseline{}, false
	}
	cmd := exec.Command("git", "-C", repoRoot, "show", baseRef+":"+TimerGuardBaselinePath)
	out, err := cmd.Output()
	if err != nil {
		// The baseline did not exist at baseRef (the PR introducing it).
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

// TestTimerGuardBaselineRatchet verifies over-baseline failures, the
// tighten-on-improvement signal, and the shrink-only delta rule.
func TestTimerGuardBaselineRatchet(t *testing.T) {
	findings := []Finding{
		{File: "extensions/a.go", Line: 10, Kind: TimerGuardKindTimerAfterInLoop},
		{File: "extensions/a.go", Line: 11, Kind: TimerGuardKindTimerAfterInLoop},
		{File: "extensions/b.go", Line: 5, Kind: TimerGuardKindTimerUnstopped},
	}

	// a.go has 2 findings but baseline allows 1 -> blocking problem.
	problems := EvaluateTimerGuardBaseline(findings, map[string]int{
		"extensions/a.go": 1,
		"extensions/b.go": 1,
	})
	if len(problems) == 0 {
		t.Fatal("expected over-baseline problem for a.go")
	}

	// Exact baseline is clean.
	if problems := EvaluateTimerGuardBaseline(findings, map[string]int{
		"extensions/a.go": 2,
		"extensions/b.go": 1,
	}); len(problems) != 0 {
		t.Fatalf("expected no problems at exact baseline, got %v", problems)
	}

	// A file improved below baseline must ask for tightening.
	problems = EvaluateTimerGuardBaseline(findings, map[string]int{
		"extensions/a.go": 3,
		"extensions/b.go": 1,
	})
	if len(problems) != 1 || !strings.Contains(problems[0], "improved below baseline") {
		t.Fatalf("expected one improvement problem for a.go, got %v", problems)
	}

	// Delta ratchet: counts may not rise, and removed entries are allowed.
	prev := map[string]int{"extensions/a.go": 2, "extensions/b.go": 1}
	next := map[string]int{"extensions/a.go": 3}
	if delta := EvaluateBaselineDelta(prev, next); len(delta) != 1 {
		t.Fatalf("expected one rise violation, got %v", delta)
	}
	next = map[string]int{"extensions/a.go": 1}
	if delta := EvaluateBaselineDelta(prev, next); len(delta) != 0 {
		t.Fatalf("shrinking must be allowed, got %v", delta)
	}

	// The repo-root locator works from the package test working directory.
	root := TimerGuardFindRepoRoot()
	if _, err := os.Stat(filepath.Join(root, "extensions")); err != nil {
		t.Fatalf("TimerGuardFindRepoRoot returned %q without extensions/: %v", root, err)
	}
}
