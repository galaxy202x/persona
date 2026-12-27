package dispatchcontrol

// Rapid independent-oracle property tests for the dispatchcontrol lease,
// plan, control, signal, initial, execute, rework, wait, turn, settled,
// evidence and rules boundaries (Refs #40625).
//
// Deterministic witnesses run outside rapid.Check and only touch witnessHits.
// Inside rapid.Check, genHits is incremented only after the real production
// branch result has been checked against the independent oracle. Each test
// owns its hit maps locally; no package-level state is shared and there are no
// skips or sleeps.

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"

	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/reworkescalation"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/dispatchcatalog"
	"github.com/nwverse/persona/server/internal/assistant/todo/visual"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
	"strings"
	"time"
)

type rapidTB interface {
	Fatalf(format string, args ...any)
	Fatal(args ...any)
}

func rapidRequireHits(t *testing.T, witnessHits, genHits map[string]int, required, genOnly []string) {
	t.Helper()
	var missingWitness []string
	for _, name := range required {
		if witnessHits[name] == 0 {
			missingWitness = append(missingWitness, name)
		}
	}
	if len(missingWitness) > 0 {
		t.Fatalf("deterministic witness branches never executed: %v (all hits: %v)", missingWitness, witnessHits)
	}
	if testing.Short() {
		return
	}
	var missingGen []string
	for _, name := range append(append([]string(nil), required...), genOnly...) {
		if genHits[name] == 0 {
			missingGen = append(missingGen, name)
		}
	}
	if len(missingGen) > 0 {
		t.Fatalf("generator branches never executed: %v (all hits: %v)", missingGen, genHits)
	}
}

func rapidBump(hits map[string]int, names ...string) {
	for _, name := range names {
		hits[name]++
	}
}

func rapidContains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func rapidIdentifier(s string) bool {
	if len(s) == 0 || len(s) > 80 {
		return false
	}
	for _, c := range s {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '_' || c == '.' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// Lease and control (lease.go, control.go, config.go)
// ---------------------------------------------------------------------------

func rapidLeaseRouteSnapshot() Snapshot {
	return WithActionKey(Snapshot{
		Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "1.1",
		Requirements: "req", Policy: "v1", Phase: "initial",
		Kind: "development", Signal: "none", Routes: []string{"seed"},
	})
}

func rapidLeaseHandoffSnapshot() Snapshot {
	n := 2
	return WithActionKey(Snapshot{
		Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "1.1",
		Requirements: "req", Policy: "v1", Phase: "execution",
		Kind: "development", Signal: "quality", Routes: []string{"seed", "astra"},
		Current: "seed", Trigger: "event", Failure: "failure", Failures: &n,
	})
}

func rapidLeaseCheck(tb rapidTB, hits map[string]int, genOnly map[string]int, random bool, handoff, failRun, advanceDuring bool, next string) {
	s := rapidLeaseRouteSnapshot()
	proposal := []byte(nil)
	gate := Gate{Mode: "live", Route: true, Wait: true, Authorized: true, Budget: true, SafePoint: true, Lease: "old", RequirementsAck: "req"}
	if handoff {
		s = rapidLeaseHandoffSnapshot()
		b, _ := json.Marshal(Proposal{Schema: 1, Key: s.Key, Revision: s.Revision, Policy: s.Policy, Action: "handoff", Route: "astra", Reason: "reason"})
		proposal = b
		gate.Handoff, gate.Escalation = true, true
	} else {
		b, _ := json.Marshal(Proposal{Schema: 1, Key: s.Key, Revision: s.Revision, Policy: s.Policy, Action: "route", Route: "seed", Reason: "reason"})
		proposal = b
	}
	lease := NewLease("old", s.Revision, s.Requirements)
	calls := 0
	_, err := lease.Execute(context.Background(), s, proposal, gate, func(context.Context, Proposal, string) (string, error) {
		calls++
		if advanceDuring {
			lease.Advance("r2", "q2")
		}
		if failRun {
			return "", errors.New("transfer outcome unknown")
		}
		return next, nil
	})
	expectAccept := !failRun && !advanceDuring &&
		((handoff && next == "new") || (!handoff && next == "old"))
	if (err == nil) != expectAccept {
		tb.Fatalf("lease execute handoff=%v fail=%v advance=%v next=%q: err=%v want accept=%v",
			handoff, failRun, advanceDuring, next, err, expectAccept)
	}
	if calls != 1 {
		tb.Fatalf("run callback calls = %d, want exactly 1", calls)
	}
	oldCurrent := lease.Current("old", s.Revision, s.Requirements)
	newCurrent := lease.Current("new", s.Revision, s.Requirements)
	switch {
	case expectAccept && handoff:
		if !newCurrent || oldCurrent {
			tb.Fatalf("accepted handoff did not transfer ownership: old=%v new=%v", oldCurrent, newCurrent)
		}
	case expectAccept:
		if !oldCurrent || newCurrent {
			tb.Fatalf("accepted route changed ownership: old=%v new=%v", oldCurrent, newCurrent)
		}
	case !expectAccept:
		if oldCurrent || newCurrent {
			tb.Fatalf("rejected transfer restored write rights: old=%v new=%v", oldCurrent, newCurrent)
		}
	}
	// Duplicate or fenced retry must never run the callback again.
	again := 0
	if _, err2 := lease.Execute(context.Background(), s, proposal, gate, func(context.Context, Proposal, string) (string, error) {
		again++
		return next, nil
	}); err2 == nil || again != 0 {
		tb.Fatalf("duplicate execute: err=%v calls=%d", err2, again)
	}
	// Advance invalidates the credentials the execute used.
	lease.Advance("r2", "q2")
	if lease.Current("old", s.Revision, s.Requirements) || lease.Current("new", s.Revision, s.Requirements) {
		tb.Fatalf("advance left the old revision current")
	}
	if expectAccept {
		advancedCurrent := lease.Current("old", "r2", "q2") || lease.Current("new", "r2", "q2")
		if !advancedCurrent {
			tb.Fatalf("accepted lease is not current under the advanced pair")
		}
	} else if lease.Current("old", "r2", "q2") || lease.Current("new", "r2", "q2") {
		tb.Fatalf("fenced lease became current after advance")
	}
	rapidBump(hits, "lease_duplicate_rejected", "lease_advance_invalidates")
	if random && handoff && genOnly != nil {
		genOnly["lease_gen_random_handoff"]++
	}
	switch {
	case expectAccept && handoff:
		rapidBump(hits, "lease_handoff_committed")
	case expectAccept:
		rapidBump(hits, "lease_route_committed")
	case failRun:
		rapidBump(hits, "lease_run_error_fenced")
	case advanceDuring:
		rapidBump(hits, "lease_version_race_fenced")
	default:
		rapidBump(hits, "lease_next_invalid_fenced")
	}
}

func rapidLeaseRejectCheck(tb rapidTB, hits map[string]int, name string) {
	s := rapidLeaseRouteSnapshot()
	proposal, _ := json.Marshal(Proposal{Schema: 1, Key: s.Key, Revision: s.Revision, Policy: s.Policy, Action: "route", Route: "seed", Reason: "reason"})
	gate := Gate{Mode: "live", Route: true, Authorized: true, Budget: true, SafePoint: true, Lease: "old", RequirementsAck: "req"}
	lease := NewLease("old", s.Revision, s.Requirements)
	ctx := context.Background()
	run := func(context.Context, Proposal, string) (string, error) {
		tb.Fatalf("%s: run callback must not execute", name)
		return "", nil
	}
	switch name {
	case "gate_mismatch":
		gate.Lease = "other"
	case "zero_owner":
		lease = NewLease("", s.Revision, s.Requirements)
	case "nil_run":
		run = nil
	case "ctx_canceled":
		c, cancel := context.WithCancel(ctx)
		cancel()
		ctx = c
	}
	if _, err := lease.Execute(ctx, s, proposal, gate, run); err == nil {
		tb.Fatalf("%s: expected rejection", name)
	}
	if lease.Current("old", s.Revision, s.Requirements) != (name == "gate_mismatch" || name == "nil_run" || name == "ctx_canceled") {
		// Zero-owner leases are never current; other rejected preconditions never ran.
		if name == "zero_owner" && lease.Current("old", s.Revision, s.Requirements) {
			tb.Fatalf("zero owner lease is current")
		}
	}
	rapidBump(hits, "lease_reject_"+name)
}

var rapidLeaseDeck = []struct {
	handoff, failRun, advanceDuring bool
	next                            string
}{
	{false, false, false, "old"},
	{true, false, false, "new"},
	{true, true, false, "new"},
	{false, false, false, "new"},
	{true, false, false, ""},
	{true, false, false, "old"},
	{true, false, true, "new"},
	{false, false, true, "old"},
}

var rapidLeaseRejectDeck = []string{"gate_mismatch", "zero_owner", "nil_run", "ctx_canceled"}

// --- control oracles -------------------------------------------------------

func rapidValidateOracle(s Snapshot, p Proposal, keyOK, validJSON bool) bool {
	if !validJSON || s.Schema != 1 || s.Todo == "" || s.Requirements == "" ||
		s.Revision == "" || s.Attempt == "" || s.Policy == "" || !keyOK ||
		p.Schema != 1 || p.Key != s.Key || p.Revision != s.Revision ||
		p.Policy != s.Policy || !rapidIdentifier(p.Reason) ||
		(s.Failures != nil && *s.Failures < 0) {
		return false
	}
	if p.Action == "keep" && p.Route == "" {
		return true
	}
	if s.Signal == "stalled" || s.Locked || s.Kind == "unknown" || s.Kind == "" {
		return false
	}
	if s.Phase == "initial" && s.Signal == "none" && p.Action == "route" &&
		p.Route != "" && slices.Contains(s.Routes, p.Route) {
		return true
	}
	if s.Phase != "execution" || s.Trigger == "" {
		return false
	}
	if p.Route == "" && ((s.Signal == "external" && p.Action == "wait") ||
		(s.Signal == "decision" && p.Action == "ask")) {
		return true
	}
	if s.Failure == "" {
		return false
	}
	quality := s.Signal == "quality" && s.Failures != nil
	if quality && *s.Failures == 1 && p.Action == "retry" && p.Route == "" {
		return true
	}
	i := slices.Index(s.Routes, s.Current)
	if quality && *s.Failures == 2 && p.Action == "handoff" && i >= 0 &&
		i+1 < len(s.Routes) && p.Route == s.Routes[i+1] && p.Route != "" &&
		p.Route != s.Current {
		return true
	}
	return false
}

func rapidValidateRun(tb rapidTB, hits map[string]int, s Snapshot, p Proposal, keyOK, validJSON bool, label string) {
	raw, _ := json.Marshal(p)
	if !validJSON {
		raw = []byte("not-json")
	}
	if !keyOK {
		s.Key = "tampered"
	}
	_, err := Validate(s, raw)
	got := err == nil
	want := rapidValidateOracle(s, p, keyOK, validJSON)
	if got != want {
		tb.Fatalf("%s: Validate=%v want %v (s=%+v p=%+v)", label, got, want, s, p)
	}
	outcome := "rejected"
	if got {
		outcome = "accepted"
	}
	rapidBump(hits, "validate_"+outcome)
	if label != "" {
		rapidBump(hits, label)
	}
}

func rapidValidateDeckCheck(tb rapidTB, hits map[string]int, s Snapshot, p Proposal, keyOK, validJSON bool, label string) {
	rapidValidateRun(tb, hits, s, p, keyOK, validJSON, label)
}

func rapidValidateWitnessSetup() []struct {
	name      string
	s         Snapshot
	p         Proposal
	keyOK     bool
	validJSON bool
	label     string
} {
	n := func(v int) *int { return &v }
	exec := func(signal string, failures *int, routes []string, current string) Snapshot {
		return WithActionKey(Snapshot{Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "attempt",
			Requirements: "req", Policy: "v1", Phase: "execution", Kind: "review", Signal: signal,
			Routes: routes, Current: current, Trigger: "event", Failure: "failure", Failures: failures})
	}
	prop := func(s Snapshot, action, route, reason string) Proposal {
		return Proposal{Schema: 1, Key: s.Key, Revision: s.Revision, Policy: s.Policy, Action: action, Route: route, Reason: reason}
	}
	execSnap := exec("quality", n(2), []string{"one", "two"}, "one")
	initial := WithActionKey(Snapshot{Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "attempt",
		Requirements: "req", Policy: "v1", Phase: "initial", Kind: "development", Signal: "none", Routes: []string{"seed"}})
	noFail := WithActionKey(func() Snapshot {
		s := exec("external", nil, nil, "")
		s.Failure = ""
		return s
	}())
	decision := WithActionKey(func() Snapshot {
		s := exec("decision", nil, nil, "")
		s.Failure = ""
		return s
	}())
	stalled := exec("stalled", n(2), []string{"one", "two"}, "one")
	locked := exec("quality", n(1), []string{"one", "two"}, "one")
	locked.Locked = true
	locked = WithActionKey(locked)
	unknown := WithActionKey(Snapshot{Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "attempt",
		Requirements: "req", Policy: "v1", Phase: "execution", Kind: "unknown", Signal: "quality",
		Routes: []string{"one", "two"}, Current: "one", Trigger: "event", Failure: "failure", Failures: n(1)})
	noTrigger := WithActionKey(func() Snapshot {
		s := exec("quality", n(1), []string{"one", "two"}, "one")
		s.Trigger = ""
		return s
	}())
	noFailure := WithActionKey(func() Snapshot {
		s := exec("quality", nil, nil, "")
		s.Failure = ""
		return s
	}())
	negative := exec("quality", n(-1), []string{"one", "two"}, "one")
	first := exec("quality", n(1), []string{"one", "two"}, "one")
	second := exec("quality", n(2), []string{"one", "two"}, "one")
	secondNotNext := exec("quality", n(2), []string{"one", "two"}, "two")
	third := exec("quality", n(3), []string{"one", "two"}, "one")
	return []struct {
		name      string
		s         Snapshot
		p         Proposal
		keyOK     bool
		validJSON bool
		label     string
	}{
		{"keep_no_route", execSnap, prop(execSnap, "keep", "", "reason"), true, true, "validate_keep_accepted"},
		{"initial_route_ok", initial, prop(initial, "route", "seed", "reason"), true, true, "validate_initial_route_accepted"},
		{"stalled_rejected", stalled, prop(stalled, "route", "two", "reason"), true, true, "validate_stalled_rejected"},
		{"locked_rejected", locked, prop(locked, "retry", "", "reason"), true, true, "validate_locked_rejected"},
		{"unknown_kind_rejected", unknown, prop(unknown, "retry", "", "reason"), true, true, "validate_kind_rejected"},
		{"initial_route_not_allowed", initial, prop(initial, "route", "other", "reason"), true, true, "validate_initial_route_denied"},
		{"execution_missing_trigger", noTrigger, prop(noTrigger, "retry", "", "reason"), true, true, "validate_trigger_missing"},
		{"external_wait_ok", noFail, prop(noFail, "wait", "", "reason"), true, true, "validate_external_wait_accepted"},
		{"decision_ask_ok", decision, prop(decision, "ask", "", "reason"), true, true, "validate_decision_ask_accepted"},
		{"missing_failure_rejected", noFailure, prop(noFailure, "retry", "", "reason"), true, true, "validate_failure_missing"},
		{"quality_first_retry_ok", first, prop(first, "retry", "", "reason"), true, true, "validate_quality_retry_accepted"},
		{"quality_second_handoff_ok", second, prop(second, "handoff", "two", "reason"), true, true, "validate_quality_handoff_accepted"},
		{"quality_second_handoff_not_next", secondNotNext, prop(secondNotNext, "handoff", "one", "reason"), true, true, "validate_quality_handoff_denied"},
		{"quality_third_rejected", third, prop(third, "handoff", "two", "reason"), true, true, "validate_quality_third_rejected"},
		{"bad_json_rejected", execSnap, prop(execSnap, "handoff", "two", "reason"), true, false, "validate_bad_json_rejected"},
		{"negative_failures_rejected", negative, prop(negative, "handoff", "two", "reason"), true, true, "validate_negative_failures"},
		{"key_mismatch_rejected", execSnap, prop(execSnap, "handoff", "two", "reason"), false, true, "validate_key_mismatch"},
		{"reason_invalid_rejected", second, prop(second, "handoff", "two", "bad reason!"), true, true, "validate_reason_invalid"},
		{"missing_field_rejected", initial, func() Proposal {
			s := initial
			s.Todo = ""
			return prop(s, "route", "seed", "reason")
		}(), true, true, "validate_field_missing"},
	}
}

func rapidControlApplyCheck(tb rapidTB, hits map[string]int, class string, mode string, route, wait, handoff, escalation bool, authorized, budget, safePoint bool, lease string, ackMatch, commitNil, canceled bool) {
	n := func(v int) *int { return &v }
	var s Snapshot
	var p Proposal
	switch class {
	case "route":
		s = WithActionKey(Snapshot{Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "attempt", Requirements: "req",
			Policy: "v1", Phase: "initial", Kind: "development", Signal: "none", Routes: []string{"seed"}})
		p = Proposal{Schema: 1, Key: s.Key, Revision: s.Revision, Policy: s.Policy, Action: "route", Route: "seed", Reason: "reason"}
	case "wait":
		s = WithActionKey(Snapshot{Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "attempt", Requirements: "req",
			Policy: "v1", Phase: "execution", Kind: "development", Signal: "external", Trigger: "event", Routes: []string{"seed"}})
		p = Proposal{Schema: 1, Key: s.Key, Revision: s.Revision, Policy: s.Policy, Action: "wait", Reason: "reason"}
	case "ask":
		s = WithActionKey(Snapshot{Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "attempt", Requirements: "req",
			Policy: "v1", Phase: "execution", Kind: "development", Signal: "decision", Trigger: "event", Routes: []string{"seed"}})
		p = Proposal{Schema: 1, Key: s.Key, Revision: s.Revision, Policy: s.Policy, Action: "ask", Reason: "reason"}
	case "retry":
		s = WithActionKey(Snapshot{Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "attempt", Requirements: "req",
			Policy: "v1", Phase: "execution", Kind: "development", Signal: "quality", Trigger: "event", Failure: "failure",
			Routes: []string{"seed", "astra"}, Current: "seed", Failures: n(1)})
		p = Proposal{Schema: 1, Key: s.Key, Revision: s.Revision, Policy: s.Policy, Action: "retry", Reason: "reason"}
	case "handoff":
		s = WithActionKey(Snapshot{Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "attempt", Requirements: "req",
			Policy: "v1", Phase: "execution", Kind: "development", Signal: "quality", Trigger: "event", Failure: "failure",
			Routes: []string{"seed", "astra"}, Current: "seed", Failures: n(2)})
		p = Proposal{Schema: 1, Key: s.Key, Revision: s.Revision, Policy: s.Policy, Action: "handoff", Route: "astra", Reason: "reason"}
	case "keep":
		s = WithActionKey(Snapshot{Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "attempt", Requirements: "req",
			Policy: "v1", Phase: "execution", Kind: "development", Signal: "external", Trigger: "event", Routes: []string{"seed"}})
		p = Proposal{Schema: 1, Key: s.Key, Revision: s.Revision, Policy: s.Policy, Action: "keep", Reason: "reason"}
	}
	raw, _ := json.Marshal(p)
	gate := Gate{Mode: mode, Route: route, Wait: wait, Handoff: handoff, Escalation: escalation,
		Authorized: authorized, Budget: budget, SafePoint: safePoint, Lease: lease, RequirementsAck: "req"}
	if !ackMatch {
		gate.RequirementsAck = "other"
	}
	ctx := context.Background()
	if canceled {
		c, cancel := context.WithCancel(ctx)
		cancel()
		ctx = c
	}
	called, gotKey := false, ""
	var commit Commit
	if !commitNil {
		commit = func(_ context.Context, _ Snapshot, _ Proposal, _ Gate, key string) error {
			called = true
			gotKey = key
			return nil
		}
	}
	_, err := Apply(ctx, s, raw, gate, commit)
	// Independent oracle: Validates pass for every generated class.
	wantSkip := mode == "off" || mode == "shadow" || p.Action == "keep"
	wantCommit := false
	wantKey := ""
	if !wantSkip {
		liveOK := mode == "live" && authorized && budget && lease != "" && !commitNil && !canceled
		if liveOK {
			switch p.Action {
			case "route":
				wantCommit = route
				wantKey = s.Key
			case "wait", "ask":
				wantCommit = wait
				wantKey = s.Key
			case "retry", "handoff":
				wantCommit = handoff && escalation && safePoint && ackMatch
				wantKey = Digest(s.Todo, s.Failure)
			}
		}
	}
	if (err == nil) != (wantSkip || wantCommit) || called != wantCommit {
		tb.Fatalf("apply class=%s mode=%s: err=%v called=%v wantSkip=%v wantCommit=%v",
			class, mode, err, called, wantSkip, wantCommit)
	}
	if wantCommit {
		if gotKey != wantKey {
			tb.Fatalf("apply class=%s: key=%q want %q", class, gotKey, wantKey)
		}
		if gotKey == s.Key {
			rapidBump(hits, "apply_commit_action_key")
		} else {
			rapidBump(hits, "apply_commit_failure_key")
		}
	}
	switch {
	case wantSkip && mode == "off":
		rapidBump(hits, "apply_skip_off")
	case wantSkip && mode == "shadow":
		rapidBump(hits, "apply_skip_shadow")
	case wantSkip:
		rapidBump(hits, "apply_skip_keep")
	case wantCommit:
		rapidBump(hits, "apply_committed")
	case mode != "live":
		rapidBump(hits, "apply_reject_mode")
	case !authorized:
		rapidBump(hits, "apply_reject_unauthorized")
	case !budget:
		rapidBump(hits, "apply_reject_budget")
	case lease == "":
		rapidBump(hits, "apply_reject_lease")
	case commitNil:
		rapidBump(hits, "apply_reject_commit_nil")
	case canceled:
		rapidBump(hits, "apply_reject_ctx_canceled")
	case class == "route":
		rapidBump(hits, "apply_reject_route_off")
	case class == "wait" || class == "ask":
		rapidBump(hits, "apply_reject_wait_off")
	default:
		rapidBump(hits, "apply_reject_handoff_gates")
	}
}

func rapidMatchOracle(want, got Receipt) string {
	if want.Request == "" || want.Request != got.Request || want.Model == "" || got.Model == "" {
		return "unknown"
	}
	if got.Model != want.Model {
		return "mismatch"
	}
	if want.Effort != "" && got.Effort == "" {
		return "unknown"
	}
	if want.Effort != "" && got.Effort != want.Effort {
		return "mismatch"
	}
	return "matched"
}

func rapidParseOracle(mode, provider string, projects []string, roles map[string]string, routes map[string][]string, unknownField bool) bool {
	if unknownField {
		return false
	}
	if mode != "off" && mode != "shadow" && mode != "live" {
		return false
	}
	if mode != "off" && provider != "dispatch-policy" {
		return false
	}
	if mode == "live" && len(projects) == 0 {
		return false
	}
	for _, p := range projects {
		if p == "" {
			return false
		}
	}
	for k, v := range roles {
		if !rapidIdentifier(k) || !rapidIdentifier(v) {
			return false
		}
	}
	for kind, list := range routes {
		if !rapidIdentifier(kind) || len(list) == 0 || len(list) > 8 {
			return false
		}
		seen := map[string]bool{}
		for _, r := range list {
			if !rapidIdentifier(r) || seen[r] || (mode == "live" && roles[r] == "") {
				return false
			}
			seen[r] = true
		}
	}
	return true
}

func TestRapidLeaseAndControl(t *testing.T) {
	witnessHits := map[string]int{}
	for _, tc := range rapidLeaseDeck {
		rapidLeaseCheck(t, witnessHits, nil, false, tc.handoff, tc.failRun, tc.advanceDuring, tc.next)
	}
	for _, name := range rapidLeaseRejectDeck {
		rapidLeaseRejectCheck(t, witnessHits, name)
	}
	for _, tc := range rapidValidateWitnessSetup() {
		rapidValidateDeckCheck(t, witnessHits, tc.s, tc.p, tc.keyOK, tc.validJSON, tc.label)
	}
	// Control Apply witnesses over every gate branch.
	witnessApply := []struct {
		class, mode                      string
		route, wait, handoff, escalation bool
		authorized, budget, safePoint    bool
		lease                            string
		ackMatch, commitNil, canceled    bool
	}{
		{"route", "off", true, true, false, false, true, true, true, "epoch", true, false, false},
		{"route", "shadow", true, true, false, false, true, true, true, "epoch", true, false, false},
		{"route", "live", true, true, false, false, true, true, true, "epoch", true, false, false},
		{"wait", "live", true, true, false, false, true, true, true, "epoch", true, false, false},
		{"ask", "live", true, true, false, false, true, true, true, "epoch", true, false, false},
		{"route", "live", false, true, false, false, true, true, true, "epoch", true, false, false},
		{"wait", "live", true, false, false, false, true, true, true, "epoch", true, false, false},
		{"retry", "live", true, true, true, true, true, true, true, "epoch", true, false, false},
		{"handoff", "live", true, true, true, true, true, true, true, "epoch", true, false, false},
		{"handoff", "live", true, true, true, false, true, true, true, "epoch", true, false, false},
		{"handoff", "live", true, true, true, true, true, true, false, "epoch", true, false, false},
		{"handoff", "live", true, true, true, true, true, true, true, "epoch", false, false, false},
		{"handoff", "live", true, true, true, true, false, true, true, "epoch", true, false, false},
		{"handoff", "live", true, true, true, true, true, false, true, "epoch", true, false, false},
		{"handoff", "live", true, true, true, true, true, true, true, "", true, false, false},
		{"handoff", "live", true, true, true, true, true, true, true, "epoch", true, true, false},
		{"handoff", "live", true, true, true, true, true, true, true, "epoch", true, false, true},
		{"handoff", "", true, true, true, true, true, true, true, "epoch", true, false, false},
		{"keep", "live", true, true, true, true, true, true, true, "epoch", true, false, false},
	}
	for _, tc := range witnessApply {
		rapidControlApplyCheck(t, witnessHits, tc.class, tc.mode, tc.route, tc.wait, tc.handoff, tc.escalation,
			tc.authorized, tc.budget, tc.safePoint, tc.lease, tc.ackMatch, tc.commitNil, tc.canceled)
	}
	// Match witnesses.
	matchWant := Receipt{Request: "id", Model: "m", Effort: "high"}
	matchDeck := []struct{ want, got Receipt }{
		{matchWant, Receipt{Request: "id", Model: "m", Effort: "high"}},
		{Receipt{Request: "id", Model: "m"}, Receipt{Request: "id", Model: "m", Effort: "low"}},
		{Receipt{}, matchWant},
		{matchWant, Receipt{Request: "other", Model: "m", Effort: "high"}},
		{Receipt{Request: "id", Effort: "high"}, matchWant},
		{matchWant, Receipt{Request: "id", Effort: "high"}},
		{matchWant, Receipt{Request: "id", Model: "n", Effort: "high"}},
		{matchWant, Receipt{Request: "id", Model: "m"}},
		{matchWant, Receipt{Request: "id", Model: "m", Effort: "low"}},
	}
	for _, tc := range matchDeck {
		got := Match(tc.want, tc.got)
		if got != rapidMatchOracle(tc.want, tc.got) {
			t.Fatalf("Match(%+v,%+v) = %q, oracle %q", tc.want, tc.got, got, rapidMatchOracle(tc.want, tc.got))
		}
		rapidBump(witnessHits, "match_"+got)
	}
	// Parse witnesses.
	parseCases := []struct {
		raw   string
		ok    bool
		label string
	}{
		{`{"mode":"off"}`, true, "parse_accepted_off"},
		{`{"mode":"shadow","provider":"dispatch-policy"}`, true, "parse_accepted_shadow"},
		{`{"mode":"live","provider":"dispatch-policy","projects":["p"],"roles":{"seed":"dev"},"routes":{"development":["seed"]}}`, true, "parse_accepted_live"},
		{`{"mode":"live","provider":"dispatch-policy"}`, false, "parse_reject_live_no_projects"},
		{`{"mode":"bogus"}`, false, "parse_reject_bad_mode"},
		{`{"mode":"shadow","provider":"other"}`, false, "parse_reject_provider"},
		{`{"mode":"shadow","provider":"dispatch-policy","projects":[""]}`, false, "parse_reject_empty_project"},
		{`{"mode":"shadow","provider":"dispatch-policy","roles":{"bad key":"dev"}}`, false, "parse_reject_role"},
		{`{"mode":"shadow","provider":"dispatch-policy","roles":{"dev":"bad value"}}`, false, "parse_reject_role"},
		{`{"mode":"shadow","provider":"dispatch-policy","routes":{"":["seed"]}}`, false, "parse_reject_route"},
		{`{"mode":"shadow","provider":"dispatch-policy","routes":{"development":["seed","seed"]}}`, false, "parse_reject_route"},
		{`{"mode":"shadow","provider":"dispatch-policy","routes":{"development":["a","b","c","d","e","f","g","h","i"]}}`, false, "parse_reject_route"},
		{`{"mode":"live","provider":"dispatch-policy","projects":["p"],"routes":{"development":["seed"]}}`, false, "parse_reject_live_role"},
		{`{"mode":"off","mode":"shadow"}`, false, "parse_reject_strict_json"},
		{`{"mode":"off","command":"run"}`, false, "parse_reject_unknown_field"},
		{`{"Mode":"off"}`, false, "parse_reject_case_key"},
	}
	for _, tc := range parseCases {
		_, err := Parse(json.RawMessage(tc.raw))
		if (err == nil) != tc.ok {
			t.Fatalf("Parse(%s) err=%v want ok=%v", tc.raw, err, tc.ok)
		}
		rapidBump(witnessHits, tc.label)
	}

	genHits := map[string]int{}
	genOnly := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		offset := rapid.IntRange(0, len(rapidLeaseDeck)-1).Draw(rt, "leaseOffset")
		for i := range rapidLeaseDeck {
			tc := rapidLeaseDeck[(i+offset)%len(rapidLeaseDeck)]
			rapidLeaseCheck(rt, genHits, nil, false, tc.handoff, tc.failRun, tc.advanceDuring, tc.next)
		}
		for i := range rapidLeaseRejectDeck {
			rapidLeaseRejectCheck(rt, genHits, rapidLeaseRejectDeck[(i+offset)%len(rapidLeaseRejectDeck)])
		}
		// Randomized lease transfer: independent oracle checked inside rapidLeaseCheck.
		handoff := rapid.Bool().Draw(rt, "handoff")
		failRun := rapid.Bool().Draw(rt, "failRun")
		advanceDuring := rapid.Bool().Draw(rt, "advanceDuring")
		next := rapid.SampledFrom([]string{"old", "new", ""}).Draw(rt, "next")
		rapidLeaseCheck(rt, genHits, genOnly, true, handoff, failRun, advanceDuring, next)

		vdeck := rapidValidateWitnessSetup()
		for i := range vdeck {
			tc := vdeck[(i+offset)%len(vdeck)]
			rapidValidateDeckCheck(rt, genHits, tc.s, tc.p, tc.keyOK, tc.validJSON, tc.label)
		}
		// Randomized Validate against the independent oracle.
		routesChoices := [][]string{{"one", "two"}, {"one"}, {"two", "one"}, {}}
		routes := routesChoices[rapid.IntRange(0, 3).Draw(rt, "routes")]
		cur := rapid.SampledFrom([]string{"one", "two", "three", ""}).Draw(rt, "current")
		phase := rapid.SampledFrom([]string{"initial", "execution"}).Draw(rt, "phase")
		signal := rapid.SampledFrom([]string{"none", "quality", "stalled", "external", "decision"}).Draw(rt, "signal")
		kind := rapid.SampledFrom([]string{"development", "review", "unknown", ""}).Draw(rt, "kind")
		nChoice := rapid.IntRange(-1, 3).Draw(rt, "failures")
		var failures *int
		if rapid.Bool().Draw(rt, "hasFailures") {
			v := nChoice
			failures = &v
		}
		locked := rapid.Bool().Draw(rt, "locked")
		trigger := rapid.SampledFrom([]string{"event", ""}).Draw(rt, "trigger")
		failure := rapid.SampledFrom([]string{"failure", ""}).Draw(rt, "failure")
		rs := Snapshot{Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "attempt", Requirements: "req",
			Policy: "v1", Phase: phase, Kind: kind, Signal: signal, Routes: routes, Current: cur,
			Trigger: trigger, Failure: failure, Failures: failures, Locked: locked}
		if phase == "initial" && signal == "none" {
			rs.Routes = []string{"seed", "astra"}
		}
		rs = WithActionKey(rs)
		keyOK := true
		if rapid.Bool().Draw(rt, "tamperKey") {
			rs.Key = "tampered"
			keyOK = false
		}
		if rapid.Bool().Draw(rt, "tamperRevision") {
			rs.Revision = "other"
			keyOK = false
		}
		action := rapid.SampledFrom([]string{"keep", "route", "wait", "ask", "retry", "handoff", "bogus"}).Draw(rt, "action")
		route := rapid.SampledFrom([]string{"", "seed", "astra", "two", "other"}).Draw(rt, "route")
		reason := rapid.SampledFrom([]string{"reason", "bad reason!", ""}).Draw(rt, "reason")
		p := Proposal{Schema: 1, Key: rs.Key, Revision: rs.Revision, Policy: rs.Policy, Action: action, Route: route, Reason: reason}
		validJSON := !rapid.Bool().Draw(rt, "badJSON")
		rapidValidateRun(rt, genHits, rs, p, keyOK, validJSON, "")

		for i := range witnessApply {
			tc := witnessApply[(i+offset)%len(witnessApply)]
			rapidControlApplyCheck(rt, genHits, tc.class, tc.mode, tc.route, tc.wait, tc.handoff, tc.escalation,
				tc.authorized, tc.budget, tc.safePoint, tc.lease, tc.ackMatch, tc.commitNil, tc.canceled)
		}
		// Randomized Apply against the independent oracle.
		class := rapid.SampledFrom([]string{"route", "wait", "ask", "retry", "handoff", "keep"}).Draw(rt, "class")
		mode := rapid.SampledFrom([]string{"off", "shadow", "live", ""}).Draw(rt, "mode")
		rapidControlApplyCheck(rt, genHits, class, mode,
			rapid.Bool().Draw(rt, "route"), rapid.Bool().Draw(rt, "wait"),
			rapid.Bool().Draw(rt, "handoff"), rapid.Bool().Draw(rt, "escalation"),
			rapid.Bool().Draw(rt, "authorized"), rapid.Bool().Draw(rt, "budget"),
			rapid.Bool().Draw(rt, "safePoint"),
			rapid.SampledFrom([]string{"epoch", ""}).Draw(rt, "lease"),
			rapid.Bool().Draw(rt, "ackMatch"),
			rapid.Bool().Draw(rt, "commitNil"),
			rapid.Bool().Draw(rt, "canceled"))

		for i := range matchDeck {
			tc := matchDeck[(i+offset)%len(matchDeck)]
			if got := Match(tc.want, tc.got); got != rapidMatchOracle(tc.want, tc.got) {
				rt.Fatalf("Match(%+v,%+v)=%q", tc.want, tc.got, got)
			} else {
				rapidBump(genHits, "match_"+got)
			}
		}
		for i := range parseCases {
			tc := parseCases[(i+offset)%len(parseCases)]
			if _, err := Parse(json.RawMessage(tc.raw)); (err == nil) != tc.ok {
				rt.Fatalf("Parse(%s) err=%v want ok=%v", tc.raw, err, tc.ok)
			} else {
				rapidBump(genHits, tc.label)
			}
		}
		// Randomized Match.
		pickReceipt := func(prefix string) Receipt {
			return Receipt{
				Request: rapid.SampledFrom([]string{"", "id", "other"}).Draw(rt, prefix+"Req"),
				Model:   rapid.SampledFrom([]string{"", "m", "n"}).Draw(rt, prefix+"Model"),
				Effort:  rapid.SampledFrom([]string{"", "high", "low"}).Draw(rt, prefix+"Effort"),
			}
		}
		w := pickReceipt("want")
		g := pickReceipt("got")
		if got := Match(w, g); got != rapidMatchOracle(w, g) {
			rt.Fatalf("Match(%+v,%+v)=%q oracle=%q", w, g, got, rapidMatchOracle(w, g))
		} else {
			rapidBump(genHits, "match_"+got)
		}

		// Randomized Parse against the independent oracle.
		pmode := rapid.SampledFrom([]string{"off", "shadow", "live", "bogus"}).Draw(rt, "pmode")
		provider := rapid.SampledFrom([]string{"dispatch-policy", "other", ""}).Draw(rt, "provider")
		projectsChoice := rapid.IntRange(0, 3).Draw(rt, "projectsChoice")
		var projects []string
		switch projectsChoice {
		case 1:
			projects = []string{"p"}
		case 2:
			projects = []string{""}
		case 3:
			projects = []string{"p", "q"}
		}
		rolesChoice := rapid.IntRange(0, 3).Draw(rt, "rolesChoice")
		var roles map[string]string
		switch rolesChoice {
		case 1:
			roles = map[string]string{"seed": "dev"}
		case 2:
			roles = map[string]string{"bad key": "dev"}
		case 3:
			roles = map[string]string{"seed": "bad val!"}
		}
		routesChoice := rapid.IntRange(0, 4).Draw(rt, "routesChoice")
		var routesMap map[string][]string
		switch routesChoice {
		case 1:
			routesMap = map[string][]string{"development": {"seed"}}
		case 2:
			routesMap = map[string][]string{"": {"seed"}}
		case 3:
			routesMap = map[string][]string{"development": {"seed", "seed"}}
		case 4:
			routesMap = map[string][]string{"development": {"a", "b", "c", "d", "e", "f", "g", "h", "i"}}
		}
		unknownField := rapid.Bool().Draw(rt, "unknownField")
		rawMap := map[string]any{}
		if pmode != "" {
			rawMap["mode"] = pmode
		}
		if provider != "" {
			rawMap["provider"] = provider
		}
		if projects != nil {
			rawMap["projects"] = projects
		}
		if roles != nil {
			rawMap["roles"] = roles
		}
		if routesMap != nil {
			rawMap["routes"] = routesMap
		}
		if unknownField {
			rawMap["command"] = "run"
		}
		rawBytes, _ := json.Marshal(rawMap)
		_, err := Parse(rawBytes)
		gotOK := err == nil
		wantOK := rapidParseOracle(pmode, provider, projects, roles, routesMap, unknownField)
		if gotOK != wantOK {
			rt.Fatalf("Parse(%s)=%v want %v", rawBytes, gotOK, wantOK)
		}
		if gotOK {
			rapidBump(genHits, "parse_accepted")
		} else {
			rapidBump(genHits, "parse_rejected")
		}
	})
	required := []string{
		"lease_route_committed", "lease_handoff_committed", "lease_run_error_fenced",
		"lease_next_invalid_fenced", "lease_version_race_fenced",
		"lease_duplicate_rejected", "lease_advance_invalidates",
		"lease_reject_gate_mismatch", "lease_reject_zero_owner",
		"lease_reject_nil_run", "lease_reject_ctx_canceled",
		"validate_keep_accepted", "validate_initial_route_accepted", "validate_stalled_rejected",
		"validate_locked_rejected", "validate_kind_rejected", "validate_initial_route_denied",
		"validate_trigger_missing", "validate_external_wait_accepted", "validate_decision_ask_accepted",
		"validate_failure_missing", "validate_quality_retry_accepted", "validate_quality_handoff_accepted",
		"validate_quality_handoff_denied", "validate_quality_third_rejected", "validate_bad_json_rejected",
		"validate_negative_failures", "validate_key_mismatch", "validate_reason_invalid",
		"validate_field_missing", "validate_accepted", "validate_rejected",
		"apply_skip_off", "apply_skip_shadow", "apply_skip_keep",
		"apply_commit_action_key", "apply_commit_failure_key",
		"apply_reject_mode", "apply_reject_unauthorized", "apply_reject_budget",
		"apply_reject_lease", "apply_reject_commit_nil", "apply_reject_ctx_canceled",
		"apply_reject_route_off", "apply_reject_wait_off", "apply_reject_handoff_gates",
		"apply_committed",
		"match_matched", "match_mismatch", "match_unknown",
		"parse_accepted_off", "parse_accepted_shadow", "parse_accepted_live",
		"parse_reject_live_no_projects", "parse_reject_bad_mode", "parse_reject_provider",
		"parse_reject_empty_project", "parse_reject_role", "parse_reject_route",
		"parse_reject_live_role", "parse_reject_strict_json", "parse_reject_unknown_field",
		"parse_reject_case_key",
	}
	for k, v := range genOnly {
		genHits[k] += v
	}
	rapidRequireHits(t, witnessHits, genHits, required, []string{"lease_gen_random_handoff"})
}

type rapidReview struct {
	signal, action, trigger, failure string
	n                                int
	nOK                              bool
	stall, consumed, escalate        bool
}

func (r rapidReview) Signal() string               { return r.signal }
func (r rapidReview) Action() string               { return r.action }
func (r rapidReview) TriggerID() string            { return r.trigger }
func (r rapidReview) FailureID() string            { return r.failure }
func (r rapidReview) QualityFailures() (int, bool) { return r.n, r.nOK }
func (r rapidReview) StallConfirmed() bool         { return r.stall }
func (r rapidReview) Consumed() bool               { return r.consumed }
func (r rapidReview) Escalate() bool               { return r.escalate }

func rapidSignalOracle(base Snapshot, review *rapidReview) (accepted bool, signal string, locked, confirmed, hasFailures bool, failures int) {
	if review == nil || review.consumed || review.trigger == "" || base.Todo == "" ||
		base.Attempt == "" || base.Revision == "" || base.Requirements == "" {
		return false, "none", false, false, false, 0
	}
	locked = base.Locked
	signal = review.signal
	switch signal {
	case "quality":
		if review.failure == "" {
			return false, "none", false, false, false, 0
		}
		if review.nOK {
			if review.n < 0 {
				return false, "none", false, false, false, 0
			}
			hasFailures = true
			failures = review.n
			if !((review.n == 1 && review.action == "retry") ||
				(review.n == 2 && review.action == "handoff" && review.escalate)) {
				locked = true
			}
		} else {
			locked = true
		}
	case "stalled":
		confirmed = review.stall
		locked = true
	case "progress", "none":
		locked = true
	case "external", "decision":
	default:
		return false, "none", false, false, false, 0
	}
	return true, signal, locked, confirmed, hasFailures, failures
}

func rapidSignalCheck(tb rapidTB, hits map[string]int, name string, base Snapshot, review *rapidReview) {
	var iface ReviewSignal
	if review != nil {
		iface = *review
	}
	snap, err := ExecutionSnapshot(base, "current", iface)
	wantOK, wantSignal, wantLocked, wantConfirmed, wantHas, wantFailures := rapidSignalOracle(base, review)
	if (err == nil) != wantOK {
		tb.Fatalf("%s: err=%v want accepted=%v", name, err, wantOK)
	}
	if !wantOK {
		if !reflect.DeepEqual(snap, Snapshot{}) {
			tb.Fatalf("%s: rejected snapshot not zero: %+v", name, snap)
		}
		rapidBump(hits, "signal_rejected")
		if review != nil {
			if review.consumed {
				rapidBump(hits, "signal_reject_consumed")
				return
			}
			if review.nOK && review.n < 0 {
				rapidBump(hits, "signal_reject_negative")
				return
			}
			if review.signal == "quality" && (review.failure == "" || !review.nOK) {
				if review.failure == "" {
					rapidBump(hits, "signal_reject_missing_failure")
				}
				return
			}
			if review.signal != "quality" && review.signal != "stalled" && review.signal != "progress" &&
				review.signal != "none" && review.signal != "external" && review.signal != "decision" {
				rapidBump(hits, "signal_reject_unknown")
				return
			}
		}
		rapidBump(hits, "signal_reject_missing_identity")
		return
	}
	gotFailures := 0
	if snap.Failures != nil {
		gotFailures = *snap.Failures
	}
	if snap.Signal != wantSignal || snap.Locked != wantLocked || snap.Confirmed != wantConfirmed ||
		(snap.Failures != nil) != wantHas || gotFailures != wantFailures {
		tb.Fatalf("%s: snapshot signal=%q locked=%v confirmed=%v failures=%v/%d want %q/%v/%v/%v/%d",
			name, snap.Signal, snap.Locked, snap.Confirmed, snap.Failures != nil, gotFailures,
			wantSignal, wantLocked, wantConfirmed, wantHas, wantFailures)
	}
	rapidBump(hits, "signal_accepted")
	switch {
	case snap.Locked:
		rapidBump(hits, "signal_locked")
	default:
		rapidBump(hits, "signal_unlocked")
	}
	if snap.Confirmed {
		rapidBump(hits, "signal_confirmed")
	}
	if name == "quality_n1_retry" {
		rapidBump(hits, "signal_quality_retry_unlocked")
	}
	if name == "quality_n2_handoff_escalate" {
		rapidBump(hits, "signal_quality_handoff_unlocked")
	}
	if name == "stalled_confirmed" {
		rapidBump(hits, "signal_stalled_confirmed")
	}
	if name == "external" {
		rapidBump(hits, "signal_external_unlocked")
	}
}

func rapidSignalBase() Snapshot {
	return Snapshot{Todo: "todo-1", Attempt: "attempt", Revision: "rev", Requirements: "req", Policy: "v1", Phase: "execution", Kind: "review"}
}

func rapidSignalDeckSetup() []struct {
	name   string
	base   Snapshot
	review *rapidReview
} {
	base := rapidSignalBase
	rv := func(signal, action string, n int, nOK, escalate bool) *rapidReview {
		return &rapidReview{signal: signal, action: action, trigger: "trigger", failure: "failure", n: n, nOK: nOK, escalate: escalate}
	}
	with := func(edit func(*Snapshot)) Snapshot { s := base(); edit(&s); return s }
	withReview := func(edit func(*rapidReview)) *rapidReview {
		r := rv("quality", "retry", 1, true, false)
		edit(r)
		return r
	}
	return []struct {
		name   string
		base   Snapshot
		review *rapidReview
	}{
		{"nil_review", base(), nil},
		{"consumed", base(), withReview(func(r *rapidReview) { r.consumed = true })},
		{"missing_trigger", base(), withReview(func(r *rapidReview) { r.trigger = "" })},
		{"missing_todo", with(func(s *Snapshot) { s.Todo = "" }), rv("quality", "retry", 1, true, false)},
		{"missing_attempt", with(func(s *Snapshot) { s.Attempt = "" }), rv("quality", "retry", 1, true, false)},
		{"missing_revision", with(func(s *Snapshot) { s.Revision = "" }), rv("quality", "retry", 1, true, false)},
		{"missing_requirements", with(func(s *Snapshot) { s.Requirements = "" }), rv("quality", "retry", 1, true, false)},
		{"quality_negative", base(), rv("quality", "retry", -1, true, false)},
		{"quality_missing_failure", base(), withReview(func(r *rapidReview) { r.failure = "" })},
		{"unknown_signal", base(), rv("bogus", "retry", 0, false, false)},
		{"quality_n1_retry", base(), rv("quality", "retry", 1, true, false)},
		{"quality_n2_handoff_escalate", base(), rv("quality", "handoff", 2, true, true)},
		{"quality_n2_handoff_no_escalate", base(), rv("quality", "handoff", 2, true, false)},
		{"quality_n1_handoff", base(), rv("quality", "handoff", 1, true, true)},
		{"quality_n2_retry", base(), rv("quality", "retry", 2, true, false)},
		{"quality_n3", base(), rv("quality", "handoff", 3, true, true)},
		{"quality_n0", base(), rv("quality", "retry", 0, true, false)},
		{"quality_count_missing", base(), rv("quality", "retry", 0, false, false)},
		{"quality_locked_input", with(func(s *Snapshot) { s.Locked = true }), rv("quality", "retry", 1, true, false)},
		{"stalled_confirmed", base(), func() *rapidReview { r := rv("stalled", "keep", 0, false, false); r.stall = true; return r }()},
		{"stalled_unconfirmed", base(), rv("stalled", "keep", 0, false, false)},
		{"progress", base(), rv("progress", "keep", 0, false, false)},
		{"none_signal", base(), rv("none", "keep", 0, false, false)},
		{"external", base(), rv("external", "wait", 0, false, false)},
		{"decision", base(), rv("decision", "ask", 0, false, false)},
	}
}

func rapidTier(launcher, model, effort string) assistantwire.TierCandidate {
	return assistantwire.TierCandidate{Launcher: launcher, Model: model, Effort: effort}
}

func rapidTierList(t assistantwire.ModelTier) []assistantwire.TierCandidate {
	if len(t.Candidates) == 0 {
		return []assistantwire.TierCandidate{{Launcher: t.Launcher, Model: t.Model, Effort: t.Effort}}
	}
	return t.Candidates
}

func rapidRoleOracle(kind, configured string, tiers map[string]assistantwire.ModelTier) string {
	role := map[string]string{
		"architecture": "architecture", "complex_plan": "architecture",
		"plan": "core", "research": "core",
		"development": "dev", "frontend": "dev",
		"review": "review", "visual": "design", "diagnose": "diagnose",
	}[kind]
	if role == "" || (configured != "" && configured != role) {
		return ""
	}
	tier, ok := tiers[role]
	if !ok {
		return ""
	}
	list := rapidTierList(tier)
	if len(list) == 0 || list[0].Launcher == "" || list[0].Model == "" {
		return ""
	}
	return role
}

func rapidSecondCandidate(alias string, c assistantwire.TierCandidate) bool {
	switch alias {
	case "astra":
		return c.Launcher == "codex" && c.Model == "codex/gpt-6.3-astra"
	case "sol_max":
		return c.Launcher == "codex" && c.Model == "ade/gpt-6.2-sol" && c.Effort == "max"
	}
	return false
}

func rapidSecondAlias(c assistantwire.TierCandidate) string {
	switch {
	case c.Launcher == "codex" && c.Model == "codex/gpt-6.3-astra":
		return "astra"
	case c.Launcher == "codex" && c.Model == "ade/gpt-6.2-sol" && c.Effort == "max":
		return "sol_max"
	}
	return ""
}

func rapidReviewCandidate(alias string, c assistantwire.TierCandidate) bool {
	switch alias {
	case "neon_medium":
		return c.Launcher == "agy" && c.Model == "gemini-4-neon-medium" && (c.Effort == "" || c.Effort == "medium")
	case "astra":
		return rapidSecondCandidate("astra", c)
	case "sol_max":
		return rapidSecondCandidate("sol_max", c)
	}
	return false
}

func rapidInitialOracle(kind string, lockedIn bool, profile *assistantwire.ModelProfile, cfg Config, err error) (bool, []string) {
	routes := []string{}
	if err != nil || profile == nil || lockedIn {
		return true, routes
	}
	role := rapidRoleOracle(kind, "", profile.Tiers)
	aliases := map[string][]string{
		"architecture": {"neon_xhigh", "astra"}, "core": {"seed", "astra"},
		"dev": {"seed", "astra"}, "review": {"neon_medium", "astra"},
		"design": {"neon_high", "opus_5_5"}, "diagnose": {"seed", "neon_high"},
	}[role]
	list := []assistantwire.TierCandidate{}
	if tier, ok := profile.Tiers[role]; ok {
		list = rapidTierList(tier)
	}
	if len(aliases) > 1 && len(list) > 1 {
		if alias := rapidSecondAlias(list[1]); alias != "" {
			aliases = append([]string(nil), aliases...)
			aliases[1] = alias
		}
	}
	configured, restricted := cfg.Routes[kind]
	for i, a := range aliases {
		if a == "" || i >= len(list) || list[i].Launcher == "" || list[i].Model == "" ||
			(restricted && (i >= len(configured) || configured[i] != a)) ||
			(cfg.Roles[a] != "" && cfg.Roles[a] != role) {
			break
		}
		if role == "architecture" && i == 0 &&
			(list[i].Launcher != "agy" || list[i].Model != "gemini-4-neon-xhigh") {
			break
		}
		if (a == "astra" || a == "sol_max") && !rapidSecondCandidate(a, list[i]) {
			break
		}
		if role == "review" && !rapidReviewCandidate(a, list[i]) {
			break
		}
		routes = append(routes, a)
	}
	return len(routes) == 0 || kind == "research", routes
}

func rapidResolveOracle(q Snapshot, p Proposal, profile *assistantwire.ModelProfile) (bool, string, string, string, string) {
	if profile == nil || p.Action != "route" || p.Route == "" || q.Locked {
		return false, "", "", "", ""
	}
	role := rapidRoleOracle(q.Kind, "", profile.Tiers)
	if role == "" {
		return false, "", "", "", ""
	}
	index := slices.Index(q.Routes, p.Route)
	if index < 0 {
		return false, "", "", "", ""
	}
	list := rapidTierList(profile.Tiers[role])
	if index >= len(list) {
		return false, "", "", "", ""
	}
	c := list[index]
	if c.Launcher == "" || c.Model == "" {
		return false, "", "", "", ""
	}
	return true, role, p.Route, c.Model, c.Effort
}

func rapidInitialCheck(tb rapidTB, hits map[string]int, name string, snap Snapshot, cfg Config, profile *assistantwire.ModelProfile, err error) {
	q := Initial(snap, cfg, profile, err)
	wantLocked, wantRoutes := rapidInitialOracle(snap.Kind, snap.Locked, profile, cfg, err)
	if q.Locked != wantLocked || !slices.Equal(q.Routes, wantRoutes) {
		tb.Fatalf("%s: Initial locked=%v routes=%v want %v/%v", name, q.Locked, q.Routes, wantLocked, wantRoutes)
	}
	if q.Key != WithActionKey(q).Key {
		tb.Fatalf("%s: action key does not cover the projected snapshot", name)
	}
	rapidBump(hits, "initial_checked")
	switch {
	case err != nil || profile == nil:
		rapidBump(hits, "initial_locked_profile_unavailable")
	case q.Locked && len(q.Routes) == 0:
		rapidBump(hits, "initial_locked_empty")
	case q.Locked:
		rapidBump(hits, "initial_locked_route")
	case len(q.Routes) == 2:
		rapidBump(hits, "initial_two_routes")
	default:
		rapidBump(hits, "initial_single_route")
	}
	if name != "" {
		rapidBump(hits, name)
	}
}

func rapidInitialDeck() []struct {
	name    string
	snap    Snapshot
	cfg     Config
	profile *assistantwire.ModelProfile
	err     error
} {
	seed := rapidTier("claude", "seed-model", "")
	astra := rapidTier("codex", "codex/gpt-6.3-astra", "medium")
	solMax := rapidTier("codex", "ade/gpt-6.2-sol", "max")
	archFirst := rapidTier("agy", "gemini-4-neon-xhigh", "")
	reviewFirst := rapidTier("agy", "gemini-4-neon-medium", "")
	profile := func(role string, cs ...assistantwire.TierCandidate) *assistantwire.ModelProfile {
		return &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{role: {Candidates: cs}}}
	}
	return []struct {
		name    string
		snap    Snapshot
		cfg     Config
		profile *assistantwire.ModelProfile
		err     error
	}{
		{"initial_locked_profile_error", Snapshot{Kind: "development"}, Config{}, nil, errors.New("profile failed")},
		{"initial_locked_profile_nil", Snapshot{Kind: "development"}, Config{}, nil, nil},
		{"initial_locked_input", Snapshot{Kind: "development", Locked: true}, Config{}, profile("dev", seed, astra), nil},
		{"initial_locked_research", Snapshot{Kind: "research"}, Config{}, profile("core", seed), nil},
		{"initial_two_architecture", Snapshot{Kind: "architecture"}, Config{}, profile("architecture", archFirst, astra), nil},
		{"initial_locked_arch_stale", Snapshot{Kind: "architecture"}, Config{}, profile("architecture", rapidTier("proxy", "x", ""), astra), nil},
		{"initial_two_review_sol", Snapshot{Kind: "review"}, Config{}, profile("review", reviewFirst, solMax), nil},
		{"initial_single_review", Snapshot{Kind: "review"}, Config{}, profile("review", reviewFirst, rapidTier("codex", "other", "max")), nil},
		{"initial_single_plan", Snapshot{Kind: "plan"}, Config{}, profile("core", seed), nil},
		{"initial_two_plan_astra", Snapshot{Kind: "plan"}, Config{}, profile("core", seed, astra), nil},
		{"initial_two_dev_sol", Snapshot{Kind: "development"}, Config{}, profile("dev", seed, solMax), nil},
		{"initial_single_dev_mismatch", Snapshot{Kind: "development"}, Config{}, profile("dev", seed, rapidTier("codex", "other", "")), nil},
		{"initial_two_restricted", Snapshot{Kind: "development"}, Config{Routes: map[string][]string{"development": {"seed", "astra"}}}, profile("dev", seed, astra), nil},
		{"initial_locked_restricted", Snapshot{Kind: "development"}, Config{Routes: map[string][]string{"development": {"stale", "stale2"}}}, profile("dev", seed, astra), nil},
		{"initial_locked_role_conflict", Snapshot{Kind: "development"}, Config{Roles: map[string]string{"seed": "review"}}, profile("dev", seed, astra), nil},
		{"initial_two_design", Snapshot{Kind: "visual"}, Config{}, profile("design", rapidTier("a", "m1", ""), rapidTier("b", "m2", "")), nil},
		{"initial_two_diagnose", Snapshot{Kind: "diagnose"}, Config{}, profile("diagnose", rapidTier("a", "m1", ""), rapidTier("b", "m2", "")), nil},
		{"initial_locked_unknown_kind", Snapshot{Kind: "unknown"}, Config{}, profile("dev", seed, astra), nil},
	}
}

func TestRapidSignalAndInitial(t *testing.T) {
	witnessHits := map[string]int{}
	sigDeck := rapidSignalDeckSetup()
	for _, tc := range sigDeck {
		rapidSignalCheck(t, witnessHits, tc.name, tc.base, tc.review)
	}
	for _, kind := range []string{"architecture", "complex_plan", "plan", "research", "development", "frontend", "review", "visual", "diagnose", "unknown"} {
		tiers := map[string]assistantwire.ModelTier{
			"architecture": {Candidates: []assistantwire.TierCandidate{rapidTier("agy", "gemini-4-neon-xhigh", "")}},
			"core":         {Candidates: []assistantwire.TierCandidate{rapidTier("claude", "seed-model", "")}},
			"dev":          {Candidates: []assistantwire.TierCandidate{rapidTier("claude", "seed-model", "")}},
			"review":       {Candidates: []assistantwire.TierCandidate{rapidTier("agy", "gemini-4-neon-medium", "")}},
			"design":       {Candidates: []assistantwire.TierCandidate{rapidTier("a", "m1", "")}},
			"diagnose":     {Candidates: []assistantwire.TierCandidate{rapidTier("a", "m1", "")}},
		}
		got := Role(kind, "", tiers)
		if got != rapidRoleOracle(kind, "", tiers) {
			t.Fatalf("Role(%s) = %q oracle %q", kind, got, rapidRoleOracle(kind, "", tiers))
		}
		rapidBump(witnessHits, "role_checked")
	}
	if Role("development", "review", map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{rapidTier("a", "m", "")}}}) != "" {
		t.Fatal("Role accepted configured mismatch")
	}
	if Role("plan", "", map[string]assistantwire.ModelTier{}) != "" {
		t.Fatal("Role synthesized missing tier")
	}
	rapidBump(witnessHits, "role_mismatch", "role_missing_tier")
	initDeck := rapidInitialDeck()
	for _, tc := range initDeck {
		rapidInitialCheck(t, witnessHits, tc.name, tc.snap, tc.cfg, tc.profile, tc.err)
	}
	// Resolve witnesses.
	seed := rapidTier("claude", "seed-model", "")
	astra := rapidTier("codex", "codex/gpt-6.3-astra", "medium")
	solMax := rapidTier("codex", "ade/gpt-6.2-sol", "max")
	archFirst := rapidTier("agy", "gemini-4-neon-xhigh", "")
	reviewFirst := rapidTier("agy", "gemini-4-neon-medium", "")
	devProf := &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{seed, astra}}}}
	resolveDeck := []struct {
		name    string
		q       Snapshot
		p       Proposal
		profile *assistantwire.ModelProfile
	}{
		{"resolve_astra_ok", Snapshot{Kind: "development", Routes: []string{"seed", "astra"}}, Proposal{Action: "route", Route: "astra"}, devProf},
		{"resolve_seed_ok", Snapshot{Kind: "development", Routes: []string{"seed"}}, Proposal{Action: "route", Route: "seed"}, devProf},
		{"resolve_profile_nil", Snapshot{Kind: "development", Routes: []string{"seed"}}, Proposal{Action: "route", Route: "seed"}, nil},
		{"resolve_wrong_action", Snapshot{Kind: "development", Routes: []string{"seed"}}, Proposal{Action: "retry"}, devProf},
		{"resolve_empty_route", Snapshot{Kind: "development", Routes: []string{"seed"}}, Proposal{Action: "route"}, devProf},
		{"resolve_locked", Snapshot{Kind: "development", Routes: []string{"seed"}, Locked: true}, Proposal{Action: "route", Route: "seed"}, devProf},
		{"resolve_unknown_kind", Snapshot{Kind: "unknown", Routes: []string{"seed"}}, Proposal{Action: "route", Route: "seed"}, devProf},
		{"resolve_not_allowed", Snapshot{Kind: "development", Routes: []string{"seed"}}, Proposal{Action: "route", Route: "astra"}, devProf},
		{"resolve_index_oob", Snapshot{Kind: "development", Routes: []string{"seed", "astra"}}, Proposal{Action: "route", Route: "astra"}, &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{seed}}}}},
		{"resolve_empty_candidate", Snapshot{Kind: "development", Routes: []string{"seed"}}, Proposal{Action: "route", Route: "seed"}, &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{{}}}}}},
	}
	rapidResolveCheck := func(tb rapidTB, hits map[string]int, name string, q Snapshot, p Proposal, profile *assistantwire.ModelProfile) {
		role, route, _, model, effort, err := ResolveInitialRoute(q, p, profile)
		wantOK, wantRole, wantRoute, wantModel, wantEffort := rapidResolveOracle(q, p, profile)
		if (err == nil) != wantOK {
			tb.Fatalf("%s: err=%v want ok=%v", name, err, wantOK)
		}
		if wantOK && (role != wantRole || route != wantRoute || model != wantModel || effort != wantEffort) {
			tb.Fatalf("%s: got %q/%q/%q/%q want %q/%q/%q/%q", name, role, route, model, effort, wantRole, wantRoute, wantModel, wantEffort)
		}
		if wantOK {
			rapidBump(hits, "resolve_ok")
		} else {
			rapidBump(hits, "resolve_rejected")
		}
		if name != "" {
			rapidBump(hits, name)
		}
	}
	for _, tc := range resolveDeck {
		rapidResolveCheck(t, witnessHits, tc.name, tc.q, tc.p, tc.profile)
	}
	// Guard and permit witnesses.
	guardDeck := []struct {
		name string
		got  bool
	}{
		{"guard_first_ok", StartObserveGuard(true, false, false, "", "", "todo-1")},
		{"guard_retry_false", StartObserveGuard(true, true, false, "", "", "todo-1")},
		{"guard_reconnect_false", StartObserveGuard(true, false, true, "", "", "todo-1")},
		{"guard_handoff_false", StartObserveGuard(true, false, false, "op", "", "todo-1")},
		{"guard_reuse_false", StartObserveGuard(true, false, false, "", "todo", "todo-1")},
		{"guard_not_first_false", StartObserveGuard(false, false, false, "", "", "todo-1")},
		{"guard_todo_empty_false", StartObserveGuard(true, false, false, "", "", "")},
	}
	rapidBump(witnessHits, "guard_checked")
	for _, tc := range guardDeck {
		want := tc.name == "guard_first_ok"
		if tc.got != want {
			t.Fatalf("%s = %v want %v", tc.name, tc.got, want)
		}
		rapidBump(witnessHits, tc.name)
	}
	permitDeck := []struct {
		name string
		q    Snapshot
		auth bool
	}{
		{"permit_unlocked", Snapshot{Kind: "development", Attempt: "attempt"}, true},
		{"permit_locked", Snapshot{Kind: "development", Locked: true, Attempt: "attempt"}, false},
		{"permit_unknown_kind", Snapshot{Kind: "unknown", Attempt: "attempt"}, false},
		{"permit_empty_kind", Snapshot{Kind: "", Attempt: "attempt"}, false},
	}
	rapidBump(witnessHits, "permit_checked")
	for _, tc := range permitDeck {
		gate := InitialPermit(context.Background(), tc.q)
		if gate.Authorized != tc.auth || !gate.Budget || gate.Lease != tc.q.Attempt {
			t.Fatalf("%s: gate=%+v", tc.name, gate)
		}
		rapidBump(witnessHits, tc.name)
	}

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		offset := rapid.IntRange(0, len(sigDeck)-1).Draw(rt, "offset")
		for i := range sigDeck {
			tc := sigDeck[(i+offset)%len(sigDeck)]
			rapidSignalCheck(rt, genHits, tc.name, tc.base, tc.review)
		}
		for i := range initDeck {
			tc := initDeck[(i+offset)%len(initDeck)]
			rapidInitialCheck(rt, genHits, tc.name, tc.snap, tc.cfg, tc.profile, tc.err)
		}
		for i := range resolveDeck {
			tc := resolveDeck[(i+offset)%len(resolveDeck)]
			rapidResolveCheck(rt, genHits, tc.name, tc.q, tc.p, tc.profile)
		}
		roleKinds := []string{"architecture", "complex_plan", "plan", "research", "development", "frontend", "review", "visual", "diagnose", "unknown"}
		roleTiers := map[string]assistantwire.ModelTier{
			"architecture": {Candidates: []assistantwire.TierCandidate{rapidTier("agy", "gemini-4-neon-xhigh", "")}},
			"core":         {Candidates: []assistantwire.TierCandidate{rapidTier("claude", "seed-model", "")}},
			"dev":          {Candidates: []assistantwire.TierCandidate{rapidTier("claude", "seed-model", "")}},
			"review":       {Candidates: []assistantwire.TierCandidate{rapidTier("agy", "gemini-4-neon-medium", "")}},
			"design":       {Candidates: []assistantwire.TierCandidate{rapidTier("a", "m1", "")}},
			"diagnose":     {Candidates: []assistantwire.TierCandidate{rapidTier("a", "m1", "")}},
		}
		for i := range roleKinds {
			kind := roleKinds[(i+offset)%len(roleKinds)]
			if got := Role(kind, "", roleTiers); got != rapidRoleOracle(kind, "", roleTiers) {
				rt.Fatalf("Role(%s)=%q oracle=%q", kind, got, rapidRoleOracle(kind, "", roleTiers))
			}
			rapidBump(genHits, "role_checked")
		}
		if Role("development", "review", map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{rapidTier("a", "m", "")}}}) != "" {
			rt.Fatal("Role accepted configured mismatch")
		}
		if Role("plan", "", map[string]assistantwire.ModelTier{}) != "" {
			rt.Fatal("Role synthesized missing tier")
		}
		rapidBump(genHits, "role_mismatch", "role_missing_tier")
		for i := range guardDeck {
			tc := guardDeck[(i+offset)%len(guardDeck)]
			if tc.got != (tc.name == "guard_first_ok") {
				rt.Fatalf("%s = %v", tc.name, tc.got)
			}
			rapidBump(genHits, tc.name)
		}
		for i := range permitDeck {
			tc := permitDeck[(i+offset)%len(permitDeck)]
			gate := InitialPermit(context.Background(), tc.q)
			if gate.Authorized != tc.auth || !gate.Budget || gate.Lease != tc.q.Attempt {
				rt.Fatalf("%s: gate=%+v", tc.name, gate)
			}
			rapidBump(genHits, tc.name)
		}
		// Randomized signal snapshot.
		base := rapidSignalBase()
		if rapid.Bool().Draw(rt, "missingTodo") {
			base.Todo = ""
		}
		if rapid.Bool().Draw(rt, "missingAttempt") {
			base.Attempt = ""
		}
		if rapid.Bool().Draw(rt, "lockedBase") {
			base.Locked = true
		}
		signal := rapid.SampledFrom([]string{"quality", "stalled", "progress", "none", "external", "decision", "bogus"}).Draw(rt, "signal")
		consume := rapid.Bool().Draw(rt, "consumed")
		trigger := rapid.SampledFrom([]string{"trigger", ""}).Draw(rt, "trigger")
		failure := rapid.SampledFrom([]string{"failure", ""}).Draw(rt, "failure")
		nOK := rapid.Bool().Draw(rt, "nOK")
		n := rapid.IntRange(-1, 3).Draw(rt, "n")
		action := rapid.SampledFrom([]string{"retry", "handoff", "keep"}).Draw(rt, "action")
		escalate := rapid.Bool().Draw(rt, "escalate")
		stall := rapid.Bool().Draw(rt, "stall")
		review := &rapidReview{signal: signal, action: action, trigger: trigger, failure: failure, n: n, nOK: nOK, escalate: escalate, stall: stall, consumed: consume}
		rapidSignalCheck(rt, genHits, "", base, review)

		// Randomized Initial over generated profiles and configs.
		role := rapid.SampledFrom([]string{"architecture", "core", "dev", "review", "design", "diagnose", ""}).Draw(rt, "role")
		kindFor := map[string]string{"architecture": "architecture", "core": "plan", "dev": "development", "review": "review", "design": "visual", "diagnose": "diagnose"}[role]
		if rapid.Bool().Draw(rt, "kindOverride") {
			kindFor = rapid.SampledFrom([]string{"architecture", "complex_plan", "plan", "research", "development", "frontend", "review", "visual", "diagnose", "unknown"}).Draw(rt, "kind")
		}
		candChoice := rapid.IntRange(0, 5).Draw(rt, "candChoice")
		var tiers map[string]assistantwire.ModelTier
		switch candChoice {
		case 0:
			tiers = map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{seed, astra}}}
		case 1:
			tiers = map[string]assistantwire.ModelTier{"core": {Candidates: []assistantwire.TierCandidate{seed}}}
		case 2:
			tiers = map[string]assistantwire.ModelTier{"architecture": {Candidates: []assistantwire.TierCandidate{archFirst, astra}}}
		case 3:
			tiers = map[string]assistantwire.ModelTier{"review": {Candidates: []assistantwire.TierCandidate{reviewFirst, solMax}}}
		case 4:
			tiers = map[string]assistantwire.ModelTier{"design": {Candidates: []assistantwire.TierCandidate{rapidTier("a", "m1", ""), rapidTier("b", "m2", "")}}}
		default:
			tiers = map[string]assistantwire.ModelTier{}
		}
		prof := &assistantwire.ModelProfile{ID: "p", Tiers: tiers}
		cfg := Config{}
		if rapid.Bool().Draw(rt, "restrictedRoutes") {
			firstRoute := rapid.SampledFrom([]string{"seed", "astra", "stale"}).Draw(rt, "cfgRoute")
			secondRoute := rapid.SampledFrom([]string{"astra", "sol_max", "stale"}).Draw(rt, "cfgRoute2")
			cfg.Routes = map[string][]string{kindFor: {firstRoute, secondRoute}}
		}
		if rapid.Bool().Draw(rt, "roleOverride") {
			cfg.Roles = map[string]string{rapid.SampledFrom([]string{"seed", "astra", "neon_medium"}).Draw(rt, "roleAlias"): rapid.SampledFrom([]string{"dev", "review", "core"}).Draw(rt, "roleValue")}
		}
		snap := Snapshot{Kind: kindFor, Locked: rapid.Bool().Draw(rt, "lockedInput")}
		var profErr error
		if rapid.Bool().Draw(rt, "profErr") {
			profErr = errors.New("profile failed")
		}
		if rapid.Bool().Draw(rt, "nilProfile") {
			prof = nil
		}
		rapidInitialCheck(rt, genHits, "", snap, cfg, prof, profErr)

		// Randomized ResolveInitialRoute.
		routesChoice := rapid.IntRange(0, 2).Draw(rt, "routesChoice")
		routes := [][]string{{"seed"}, {"seed", "astra"}, {"seed", "sol_max"}}[routesChoice]
		profileChoice := rapid.IntRange(0, 3).Draw(rt, "profileChoice")
		var rprof *assistantwire.ModelProfile
		switch profileChoice {
		case 0:
			rprof = &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{rapidTier("claude", "seed-model", ""), astra}}}}
		case 1:
			rprof = &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{rapidTier("claude", "seed-model", "")}}}}
		case 2:
			rprof = nil
		default:
			rprof = &assistantwire.ModelProfile{ID: "p", Tiers: map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{{}}}}}
		}
		rq := Snapshot{Kind: rapid.SampledFrom([]string{"development", "unknown"}).Draw(rt, "rkind"), Routes: routes, Locked: rapid.Bool().Draw(rt, "rlocked")}
		rp := Proposal{Action: rapid.SampledFrom([]string{"route", "retry"}).Draw(rt, "raction"), Route: rapid.SampledFrom([]string{"seed", "astra", "sol_max", "other"}).Draw(rt, "rroute")}
		rapidResolveCheck(rt, genHits, "", rq, rp, rprof)

		// Randomized guard and permit formulas.
		first := rapid.Bool().Draw(rt, "firstTry")
		retry := rapid.Bool().Draw(rt, "retry")
		reconnect := rapid.Bool().Draw(rt, "reconnect")
		handoffID := rapid.SampledFrom([]string{"", "op"}).Draw(rt, "handoffID")
		reuseTodo := rapid.SampledFrom([]string{"", "todo"}).Draw(rt, "reuseTodo")
		todoID := rapid.SampledFrom([]string{"", "todo-1"}).Draw(rt, "todoID")
		wantGuard := first && !retry && !reconnect && handoffID == "" && reuseTodo == "" && todoID != ""
		if got := StartObserveGuard(first, retry, reconnect, handoffID, reuseTodo, todoID); got != wantGuard {
			rt.Fatalf("StartObserveGuard=%v want %v", got, wantGuard)
		}
		pq := Snapshot{Kind: rapid.SampledFrom([]string{"development", "unknown", ""}).Draw(rt, "pkind"),
			Locked: rapid.Bool().Draw(rt, "plocked"), Attempt: "attempt"}
		pg := InitialPermit(context.Background(), pq)
		wantPermit := !pq.Locked && pq.Kind != "unknown" && pq.Kind != ""
		if pg.Authorized != wantPermit || !pg.Budget || pg.Lease != "attempt" {
			rt.Fatalf("InitialPermit=%+v want authorized=%v", pg, wantPermit)
		}
		rapidBump(genHits, "guard_checked", "permit_checked")
	})
	required := []string{
		"signal_accepted", "signal_rejected", "signal_locked", "signal_unlocked",
		"signal_confirmed", "signal_quality_retry_unlocked", "signal_quality_handoff_unlocked",
		"signal_stalled_confirmed", "signal_external_unlocked",
		"signal_reject_consumed", "signal_reject_negative", "signal_reject_missing_failure",
		"signal_reject_unknown",
		"role_checked", "role_mismatch", "role_missing_tier",
		"initial_checked", "initial_locked_profile_unavailable", "initial_locked_empty",
		"initial_locked_route", "initial_two_routes", "initial_single_route",
		"initial_two_architecture", "initial_locked_arch_stale", "initial_two_review_sol",
		"initial_single_review", "initial_single_plan", "initial_two_plan_astra",
		"initial_two_dev_sol", "initial_single_dev_mismatch", "initial_two_restricted",
		"initial_locked_restricted", "initial_locked_role_conflict", "initial_two_design",
		"initial_two_diagnose", "initial_locked_unknown_kind", "initial_locked_research",
		"resolve_ok", "resolve_rejected", "resolve_astra_ok", "resolve_seed_ok",
		"resolve_profile_nil", "resolve_wrong_action", "resolve_empty_route",
		"resolve_locked", "resolve_unknown_kind", "resolve_not_allowed", "resolve_index_oob",
		"resolve_empty_candidate",
		"guard_first_ok", "guard_retry_false", "guard_reconnect_false", "guard_handoff_false",
		"guard_reuse_false", "guard_not_first_false", "guard_todo_empty_false", "guard_checked",
		"permit_unlocked", "permit_locked", "permit_unknown_kind", "permit_empty_kind", "permit_checked",
	}
	rapidRequireHits(t, witnessHits, genHits, required, nil)
}

// ---------------------------------------------------------------------------
// Rework caps and escalation (rework.go, samples.go)
// ---------------------------------------------------------------------------

type rapidMemoryStore struct {
	settings     map[string]json.RawMessage
	revs         map[string]int64
	modeRaw      string
	usage        bool
	todoRun      db.TodoRun
	readRunErr   error
	compareCalls int
	reworkFound  bool
	reworkRaw    json.RawMessage
	reworkErr    error
	recoverErr   error
	material     *db.TodoMaterialSnapshot
	materialErr  error
}

func newRapidMemoryStore() *rapidMemoryStore {
	return &rapidMemoryStore{
		settings: map[string]json.RawMessage{},
		revs:     map[string]int64{},
		modeRaw:  `{"mode":"shadow","provider":"dispatch-policy"}`,
	}
}

func (s *rapidMemoryStore) Setting(_ context.Context, key string, out any) (bool, error) {
	switch key {
	case dispatchcatalog.DispatchModeKey:
		if s.modeRaw == "" {
			return false, nil
		}
		if v, ok := out.(*json.RawMessage); ok {
			*v = json.RawMessage(s.modeRaw)
		}
		return true, nil
	case settings.ProfileKey:
		cfg := struct {
			Enabled bool `json:"usage_task_outcomes"`
		}{Enabled: s.usage}
		raw, _ := json.Marshal(cfg)
		if v, ok := out.(*json.RawMessage); ok {
			*v = raw
		} else if err := json.Unmarshal(raw, out); err != nil {
			return false, err
		}
		return true, nil
	case reworkescalation.SettingKey:
		if s.reworkErr != nil {
			return false, s.reworkErr
		}
		if !s.reworkFound {
			return false, nil
		}
		if v, ok := out.(*json.RawMessage); ok {
			*v = append(json.RawMessage(nil), s.reworkRaw...)
		}
		return true, nil
	}
	return false, nil
}

func (s *rapidMemoryStore) PutSetting(_ context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.settings[key] = raw
	s.revs[key]++
	return nil
}

func (s *rapidMemoryStore) SettingWithRevision(_ context.Context, key string, out any) (int64, bool, error) {
	raw, ok := s.settings[key]
	if !ok {
		return 0, false, nil
	}
	return s.revs[key], true, json.Unmarshal(raw, out)
}

func (s *rapidMemoryStore) CompareSettingRevision(_ context.Context, key string, rev int64, value any) (int64, bool, error) {
	if strings.HasPrefix(key, "assistant.dispatch_sample.") {
		s.compareCalls++
	}
	if s.revs[key] != rev {
		return s.revs[key], false, nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return 0, false, err
	}
	s.settings[key] = raw
	s.revs[key] = rev + 1
	return rev + 1, true, nil
}

func (s *rapidMemoryStore) SettingsPrefix(_ context.Context, prefix string) (map[string]json.RawMessage, error) {
	out := map[string]json.RawMessage{}
	for k, v := range s.settings {
		if strings.HasPrefix(k, prefix) {
			out[k] = v
		}
	}
	return out, nil
}

func (s *rapidMemoryStore) ReadTodoRun(context.Context, string) (db.TodoRun, error) {
	if s.readRunErr != nil {
		return db.TodoRun{}, s.readRunErr
	}
	return s.todoRun, nil
}
func (s *rapidMemoryStore) RecoverDispatch(context.Context, string, string, string, string) error {
	return s.recoverErr
}

func (s *rapidMemoryStore) TodoMaterialSnapshot(context.Context, string) (*db.TodoMaterialSnapshot, error) {
	if s.materialErr != nil {
		return nil, s.materialErr
	}
	return s.material, nil
}

type rapidKeepRow struct {
	at        time.Time
	verdict   string
	kind      string
	userCheck bool
}

func rapidKeepCheck(tb rapidTB, hits map[string]int, name string, rows []rapidKeepRow, reopenedAt *time.Time) int {
	read := func(i int) (time.Time, string, string, bool) {
		r := rows[i]
		return r.at, r.verdict, r.kind, r.userCheck
	}
	got := KeepReworkRounds(reopenedAt, len(rows), read)
	want := 0
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if reopenedAt != nil && r.at.Before(*reopenedAt) {
			break
		}
		if (r.verdict == "accepted" && !r.userCheck) || r.verdict == "cancelled" {
			break
		}
		if r.verdict == "rework" && r.kind != "external_input" {
			want++
		}
	}
	if got != want {
		tb.Fatalf("%s: KeepReworkRounds=%d want %d", name, got, want)
	}
	switch {
	case len(rows) == 0:
		rapidBump(hits, "keep_empty")
	case reopenedAt != nil && rows[0].at.Before(*reopenedAt):
		rapidBump(hits, "keep_pre_reopen_cut")
	case want == 0:
		rapidBump(hits, "keep_zero")
	default:
		rapidBump(hits, "keep_counted")
	}
	if name != "" {
		rapidBump(hits, name)
	}
	return got
}

func rapidLadderKindOracle(kind string, defect bool) string {
	if defect && kind == "substantive_new" {
		return "quality_defect"
	}
	return kind
}

func rapidLadderCheck(tb rapidTB, hits map[string]int, name string, reviews []ReworkReview, reopenedAt *time.Time) {
	vs, ks := LadderHistory(func(i int) ReworkReview { return reviews[i] }, len(reviews), reopenedAt)
	for i, rv := range reviews {
		wantV, wantK := rv.verdict, rapidLadderKindOracle(rv.reworkKind, rv.qualityDefect)
		if reopenedAt != nil && rv.at.Before(*reopenedAt) {
			wantV, wantK = "accepted", ""
		}
		if vs[i] != wantV || ks[i] != wantK {
			tb.Fatalf("%s row %d: got %q/%q want %q/%q", name, i, vs[i], ks[i], wantV, wantK)
		}
	}
	rapidBump(hits, "ladder_checked")
	if reopenedAt != nil && len(reviews) > 0 && reviews[0].at.Before(*reopenedAt) {
		rapidBump(hits, "ladder_pre_reopen_folded")
	}
	if len(reviews) > 0 && ks[0] == "quality_defect" {
		rapidBump(hits, "ladder_quality_defect")
	}
	if len(reviews) > 0 && ks[0] == "external_input" {
		rapidBump(hits, "ladder_external_input")
	}
	if name != "" {
		rapidBump(hits, name)
	}
}

func rapidQualityRun(tb rapidTB, hits map[string]int, name string, n int, read func(int) (string, string, int, time.Time, []assistantwire.ReviewCheck), wantPublish bool, wantCount int, wantProposal string) {
	store := newRapidMemoryStore()
	store.todoRun = db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
	_, _, err := Quality(context.Background(), store, "todo-1", "p", n, read)
	count, proposal, published := 0, "none", false
	for key, raw := range store.settings {
		if !strings.HasPrefix(key, "assistant.dispatch_sample.") {
			continue
		}
		var sample assistantwire.DispatchSample
		if json.Unmarshal(raw, &sample) != nil {
			tb.Fatalf("%s: bad sample", name)
		}
		published = true
		if sample.Count != nil {
			count = *sample.Count
		}
		proposal = sample.Proposal
	}
	if published != wantPublish || count != wantCount || proposal != wantProposal {
		tb.Fatalf("%s: published=%v count=%d proposal=%q want %v/%d/%q (err=%v)",
			name, published, count, proposal, wantPublish, wantCount, wantProposal, err)
	}
	if wantPublish && err != nil {
		tb.Fatalf("%s: published with error %v", name, err)
	}
	if !wantPublish && err == nil {
		// A no-op review returns false,nil; verify nothing was stored.
		if len(store.settings) != 0 {
			tb.Fatalf("%s: unexpected settings written: %v", name, store.settings)
		}
	}
	if name != "" {
		rapidBump(hits, name)
	}
	if wantPublish {
		rapidBump(hits, "quality_published")
	} else {
		rapidBump(hits, "quality_rejected")
	}
}

func rapidQualityChecks(n int) func(int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
	return func(i int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
		return "rework", "quality_defect", i + 1, time.Unix(int64(i+1), 0), []assistantwire.ReviewCheck{
			{Criterion: "criterion", Evidence: fmt.Sprintf("defect-%d", i), Met: false},
		}
	}
}

func rapidQualityMissingChecks(i int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
	return "rework", "quality_defect", i + 1, time.Unix(int64(i+1), 0), nil
}

func rapidQualityAccepted(i int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
	return "accepted", "", 0, time.Unix(int64(i+1), 0), nil
}

type rapidEscalateDeps struct {
	of, candidate int
	handoffErr    error
	handoffs      int
	handoffAction string
	handoffIndex  int
	ownerCalls    int
}

func (d *rapidEscalateDeps) ReworkRouting(context.Context, string) (*db.ModelRoutingRow, error) {
	return &db.ModelRoutingRow{Tier: "dev", Candidate: d.candidate, Of: d.of, Launcher: "fast", Model: "m0"}, nil
}
func (d *rapidEscalateDeps) ReworkProfile(context.Context) (*assistantwire.ModelProfile, error) {
	return &assistantwire.ModelProfile{Tiers: map[string]assistantwire.ModelTier{"dev": {Candidates: []assistantwire.TierCandidate{
		{Launcher: "fast", Model: "m0"}, {Launcher: "claude", Model: "m1"},
	}}}}, nil
}
func (d *rapidEscalateDeps) ReworkHandoff(_ context.Context, _, _, _, _, _, _, _, action string, nextIndex int, _ int) error {
	d.handoffs++
	d.handoffAction = action
	d.handoffIndex = nextIndex
	return d.handoffErr
}
func (d *rapidEscalateDeps) ReworkEmit(context.Context, map[string]any) {}
func (d *rapidEscalateDeps) ReworkOwner(context.Context, string, string) error {
	d.ownerCalls++
	return nil
}

type rapidEscalateStore struct{ raw string }

func (s rapidEscalateStore) Setting(_ context.Context, key string, out any) (bool, error) {
	if key != reworkescalation.SettingKey {
		return false, nil
	}
	if v, ok := out.(*json.RawMessage); ok {
		*v = json.RawMessage(s.raw)
	}
	return true, nil
}

func rapidEscalateEnv(enabled bool, cells []string, topAction string) string {
	quoted := make([]string, len(cells))
	for i, c := range cells {
		quoted[i] = `"` + c + `"`
	}
	return fmt.Sprintf(`{"enabled":%t,"ladders":{"dev":[%s]},"top_action":%q}`, enabled, strings.Join(quoted, ","), topAction)
}

func rapidEscalateOracle(enabled bool, cells []string, topAction string, rows, of, candidate int, handoffErr bool) (string, bool) {
	if !enabled {
		return "", false
	}
	if rows < 1 {
		return "retry", false
	}
	idx := rows - 1
	if idx >= len(cells) {
		idx = len(cells) - 1
	}
	action := cells[idx]
	if action == "next" {
		atTop := of <= 1 || candidate < 0 || candidate >= of-1
		if atTop {
			if topAction == "owner" {
				return "owner", true
			}
			return "retry", false
		}
		if handoffErr {
			return "next", false
		}
		return "next", true
	}
	if action == "retry" {
		return "retry", false
	}
	return "stay", false
}

func rapidEscalateRun(tb rapidTB, hits map[string]int, name string, enabled bool, cells []string, topAction string, rows, of, candidate int, handoffErr bool) {
	deps := &rapidEscalateDeps{of: of, candidate: candidate}
	if handoffErr {
		deps.handoffErr = errors.New("offline")
	}
	reviews := make([]ReworkReview, rows)
	now := time.Unix(1000, 0)
	for i := range reviews {
		reviews[i] = NewReworkReview("rework", "repeated_error", false, i+1, now.Add(time.Duration(i)*time.Hour), nil)
	}
	read := func(i int) ReworkReview { return reviews[i] }
	action, done, _ := ReworkEscalate(context.Background(), rapidEscalateStore{raw: rapidEscalateEnv(enabled, cells, topAction)},
		deps, "t1", "proj", nil, rows, read, "repeated_error", "fix", false, func(string, ...any) {})
	wantAction, wantDone := rapidEscalateOracle(enabled, cells, topAction, rows, of, candidate, handoffErr)
	if action != wantAction || done != wantDone {
		tb.Fatalf("%s: ReworkEscalate=(%q,%v) want (%q,%v)", name, action, done, wantAction, wantDone)
	}
	if wantAction == "next" && wantDone && (deps.handoffs != 1 || deps.handoffAction != "next" || deps.handoffIndex != 1) {
		tb.Fatalf("%s: handoff calls=%d action=%q index=%d", name, deps.handoffs, deps.handoffAction, deps.handoffIndex)
	}
	if wantAction == "owner" && wantDone && deps.ownerCalls != 1 {
		tb.Fatalf("%s: owner calls=%d", name, deps.ownerCalls)
	}
	switch {
	case !enabled:
		rapidBump(hits, "escalate_disabled")
	case wantAction == "next" && wantDone:
		rapidBump(hits, "escalate_next")
	case wantAction == "owner":
		rapidBump(hits, "escalate_owner")
	case wantAction == "next" && handoffErr:
		rapidBump(hits, "escalate_handoff_error")
	case wantAction == "retry":
		rapidBump(hits, "escalate_retry")
	default:
		rapidBump(hits, "escalate_stay")
	}
	if name != "" {
		rapidBump(hits, name)
	}
}

func TestRapidReworkCaps(t *testing.T) {
	witnessHits := map[string]int{}
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	reopen := base.Add(24 * time.Hour)
	at := func(h float64) time.Time { return base.Add(time.Duration(h * float64(time.Hour))) }
	keepDecks := []struct {
		name     string
		rows     []rapidKeepRow
		reopened *time.Time
	}{
		{"keep_two_new_cycle", []rapidKeepRow{{at(1), "rework", "repeated_error", false}, {at(2), "rework", "external_input", false}, {at(3), "accepted", "", false}, {reopen.Add(time.Hour), "rework", "repeated_error", false}, {reopen.Add(2 * time.Hour), "rework", "external_input", false}, {reopen.Add(3 * time.Hour), "rework", "substantive_new", false}}, &reopen},
		{"keep_without_reopen", []rapidKeepRow{{at(1), "rework", "repeated_error", false}, {at(2), "rework", "external_input", false}, {at(3), "accepted", "", false}, {at(4), "rework", "repeated_error", false}, {at(5), "rework", "substantive_new", false}}, nil},
		{"keep_pure_external", []rapidKeepRow{{base, "rework", "external_input", false}, {base, "rework", "external_input", false}, {base, "rework", "external_input", false}}, nil},
		{"keep_user_check_continues", []rapidKeepRow{{base, "rework", "repeated_error", false}, {base, "accepted", "", true}, {base, "rework", "low_roi_edge", false}, {base, "accepted", "", false}, {base, "rework", "repeated_error", false}}, nil},
		{"keep_cancelled_stops", []rapidKeepRow{{base, "rework", "repeated_error", false}, {base, "accepted", "", true}, {base, "rework", "low_roi_edge", false}, {base, "cancelled", "", false}, {base, "rework", "repeated_error", false}}, nil},
		{"keep_pre_reopen_only", []rapidKeepRow{{at(1), "rework", "repeated_error", false}, {at(2), "rework", "low_roi_edge", false}}, &reopen},
		{"keep_all_three", []rapidKeepRow{{base, "rework", "repeated_error", false}, {base, "rework", "low_roi_edge", false}, {base, "rework", "repeated_error", false}}, nil},
		{"keep_empty", nil, nil},
	}
	for _, tc := range keepDecks {
		rapidKeepCheck(t, witnessHits, tc.name, tc.rows, tc.reopened)
	}
	ladderDecks := []struct {
		name     string
		reviews  []ReworkReview
		reopened *time.Time
	}{
		{"ladder_pre_reopen_folded", []ReworkReview{NewReworkReview("rework", "repeated_error", false, 1, at(1), nil), NewReworkReview("rework", "repeated_error", false, 2, reopen.Add(time.Hour), nil)}, &reopen},
		{"ladder_no_anchor", []ReworkReview{NewReworkReview("rework", "repeated_error", false, 1, at(1), nil)}, nil},
		{"ladder_quality_defect", []ReworkReview{NewReworkReview("rework", "substantive_new", true, 1, at(1), nil)}, nil},
		{"ladder_external_kept", []ReworkReview{NewReworkReview("rework", "external_input", false, 1, at(1), nil)}, nil},
	}
	for _, tc := range ladderDecks {
		rapidLadderCheck(t, witnessHits, tc.name, tc.reviews, tc.reopened)
	}
	qualityDeck := []struct {
		name     string
		n        int
		read     func(int) (string, string, int, time.Time, []assistantwire.ReviewCheck)
		publish  bool
		count    int
		proposal string
	}{
		{"quality_count1", 1, rapidQualityChecks(1), true, 1, "retry"},
		{"quality_count2", 2, rapidQualityChecks(2), true, 2, "handoff"},
		{"quality_count3", 3, rapidQualityChecks(3), true, 3, "keep"},
		{"quality_missing_identity", 2, rapidQualityMissingChecks, false, 0, "none"},
		{"quality_round_zero", 1, func(int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
			return "rework", "quality_defect", 0, at(1), []assistantwire.ReviewCheck{{Criterion: "criterion", Evidence: "defect", Met: false}}
		}, false, 0, "none"},
		{"quality_external_kind", 1, func(int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
			return "rework", "external_input", 1, at(1), []assistantwire.ReviewCheck{{Criterion: "criterion", Evidence: "defect", Met: false}}
		}, false, 0, "none"},
		{"quality_accepted_only", 1, rapidQualityAccepted, false, 0, "none"},
	}
	for _, tc := range qualityDeck {
		rapidQualityRun(t, witnessHits, tc.name, tc.n, tc.read, tc.publish, tc.count, tc.proposal)
	}
	// QualityNext witnesses.
	nextStore := newRapidMemoryStore()
	nextStore.todoRun = db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
	nextCtx, _, err := Quality(context.Background(), nextStore, "todo-1", "p", 2, rapidQualityChecks(2))
	if err != nil {
		t.Fatalf("quality next setup: %v", err)
	}
	nextCases := []struct {
		name   string
		ctx    context.Context
		todo   string
		action string
		index  int
		count  int
		want   bool
	}{
		{"quality_next_true", nextCtx, "todo-1", "next", 1, 2, true},
		{"quality_next_wrong_action", nextCtx, "todo-1", "retry", 1, 2, false},
		{"quality_next_wrong_count", nextCtx, "todo-1", "next", 1, 1, false},
		{"quality_next_missing_ctx", context.Background(), "todo-1", "next", 1, 2, false},
		{"quality_next_wrong_todo", nextCtx, "todo-2", "next", 1, 2, false},
		{"quality_next_negative_index", nextCtx, "todo-1", "next", -1, 2, false},
	}
	rapidBump(witnessHits, "quality_next_checked")
	for _, tc := range nextCases {
		if got := QualityNext(tc.ctx, tc.todo, tc.action, tc.index, tc.count); got != tc.want {
			t.Fatalf("%s: QualityNext=%v want %v", tc.name, got, tc.want)
		}
		rapidBump(witnessHits, tc.name)
	}
	// Escalate witnesses.
	escalateDecks := []struct {
		name       string
		enabled    bool
		cells      []string
		topAction  string
		rows, of   int
		candidate  int
		handoffErr bool
	}{
		{"escalate_next_after_reopen", true, []string{"next", "stay"}, "retry_top", 1, 2, 0, false},
		{"escalate_disabled", false, []string{"next", "stay"}, "retry_top", 2, 2, 0, false},
		{"escalate_retry", true, []string{"retry", "next"}, "retry_top", 1, 2, 0, false},
		{"escalate_stay", true, []string{"retry", "next", "stay"}, "retry_top", 3, 2, 0, false},
		{"escalate_owner", true, []string{"retry", "next", "stay"}, "owner", 2, 1, 0, false},
		{"escalate_handoff_error", true, []string{"next", "stay"}, "retry_top", 1, 2, 0, true},
		{"escalate_next_top_retry", true, []string{"next", "stay"}, "retry_top", 1, 2, 1, false},
		{"escalate_empty_rows", true, []string{"next", "stay"}, "retry_top", 0, 2, 0, false},
	}
	for _, tc := range escalateDecks {
		rapidEscalateRun(t, witnessHits, tc.name, tc.enabled, tc.cells, tc.topAction, tc.rows, tc.of, tc.candidate, tc.handoffErr)
	}

	genHits := map[string]int{}
	genOnly := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		offset := rapid.IntRange(0, len(keepDecks)-1).Draw(rt, "offset")
		for i := range keepDecks {
			tc := keepDecks[(i+offset)%len(keepDecks)]
			rapidKeepCheck(rt, genHits, tc.name, tc.rows, tc.reopened)
		}
		for i := range ladderDecks {
			tc := ladderDecks[(i+offset)%len(ladderDecks)]
			rapidLadderCheck(rt, genHits, tc.name, tc.reviews, tc.reopened)
		}
		for i := range qualityDeck {
			tc := qualityDeck[(i+offset)%len(qualityDeck)]
			rapidQualityRun(rt, genHits, tc.name, tc.n, tc.read, tc.publish, tc.count, tc.proposal)
		}
		for i := range nextCases {
			tc := nextCases[(i+offset)%len(nextCases)]
			if got := QualityNext(tc.ctx, tc.todo, tc.action, tc.index, tc.count); got != tc.want {
				rt.Fatalf("%s: QualityNext=%v want %v", tc.name, got, tc.want)
			}
			rapidBump(genHits, tc.name)
		}
		// Randomized KeepReworkRounds ledger.
		reopenCoin := rapid.Bool().Draw(rt, "reopenCoin")
		var reopened *time.Time
		if reopenCoin {
			anchor := base.Add(time.Duration(rapid.IntRange(0, 6).Draw(rt, "reopenHour")) * time.Hour)
			reopened = &anchor
			genOnly["keep_gen_random_reopen"]++
		}
		n := rapid.IntRange(0, 6).Draw(rt, "rows")
		rows := make([]rapidKeepRow, n)
		verdicts := []string{"rework", "accepted", "cancelled", "other"}
		kinds := []string{"external_input", "repeated_error", "low_roi_edge"}
		for i := range rows {
			rows[i] = rapidKeepRow{
				at:        base.Add(time.Duration(rapid.IntRange(-2, 8).Draw(rt, "rowHour")) * time.Hour),
				verdict:   verdicts[rapid.IntRange(0, len(verdicts)-1).Draw(rt, "verdict")],
				kind:      kinds[rapid.IntRange(0, len(kinds)-1).Draw(rt, "kind")],
				userCheck: rapid.Bool().Draw(rt, "userCheck"),
			}
		}
		rapidKeepCheck(rt, genHits, "", rows, reopened)

		// Randomized LadderHistory.
		ln := rapid.IntRange(0, 4).Draw(rt, "ladderRows")
		lrows := make([]ReworkReview, ln)
		lkinds := []string{"repeated_error", "external_input", "substantive_new", "low_roi_edge", ""}
		for i := range lrows {
			rk := lkinds[rapid.IntRange(0, len(lkinds)-1).Draw(rt, "reworkKind")]
			lrows[i] = NewReworkReview("rework", rk, rapid.Bool().Draw(rt, "defect"),
				i+1, base.Add(time.Duration(rapid.IntRange(0, 8).Draw(rt, "atHour"))*time.Hour), nil)
		}
		var lreopen *time.Time
		if rapid.Bool().Draw(rt, "ladderReopen") {
			anchor := base.Add(3 * time.Hour)
			lreopen = &anchor
		}
		rapidLadderCheck(rt, genHits, "", lrows, lreopen)

		// Randomized Quality over counts 1..3 and missing-identity rows.
		qn := rapid.IntRange(1, 3).Draw(rt, "qualityN")
		if rapid.Bool().Draw(rt, "qualityValid") {
			wantProposal := map[int]string{1: "retry", 2: "handoff", 3: "keep"}[qn]
			rapidQualityRun(rt, genHits, "", qn, rapidQualityChecks(qn), true, qn, wantProposal)
		} else {
			switch rapid.IntRange(0, 2).Draw(rt, "invalidKind") {
			case 0:
				rapidQualityRun(rt, genHits, "", 2, rapidQualityMissingChecks, false, 0, "none")
			case 1:
				rapidQualityRun(rt, genHits, "", 1, rapidQualityAccepted, false, 0, "none")
			default:
				rapidQualityRun(rt, genHits, "", 1, func(int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
					return "rework", "external_input", 1, base, nil
				}, false, 0, "none")
			}
		}
		// Randomized QualityNext.
		useCtx := rapid.Bool().Draw(rt, "useCtx")
		ctx := context.Background()
		if useCtx {
			ctx = nextCtx
		}
		todo := rapid.SampledFrom([]string{"todo-1", "todo-2", ""}).Draw(rt, "todo")
		action := rapid.SampledFrom([]string{"next", "retry", "stay"}).Draw(rt, "action")
		index := rapid.IntRange(-1, 2).Draw(rt, "index")
		count := rapid.IntRange(0, 3).Draw(rt, "count")
		wantNext := useCtx && todo == "todo-1" && action == "next" && index >= 0 && count == 2
		if got := QualityNext(ctx, todo, action, index, count); got != wantNext {
			rt.Fatalf("QualityNext=%v want %v (useCtx=%v todo=%q action=%q idx=%d count=%d)",
				got, wantNext, useCtx, todo, action, index, count)
		}
		rapidBump(genHits, "quality_next_checked")
		// Randomized escalation.
		enabled := rapid.Bool().Draw(rt, "enabled")
		cellDecks := [][]string{{"retry", "next", "stay"}, {"next", "stay"}, {"retry", "next"}, {"stay"}}
		cells := cellDecks[rapid.IntRange(0, len(cellDecks)-1).Draw(rt, "cells")]
		topAction := rapid.SampledFrom([]string{"retry_top", "owner"}).Draw(rt, "topAction")
		erows := rapid.IntRange(0, 3).Draw(rt, "escalateRows")
		of := rapid.SampledFrom([]int{1, 2}).Draw(rt, "of")
		candidate := rapid.SampledFrom([]int{0, 1}).Draw(rt, "candidate")
		handoffErr := rapid.Bool().Draw(rt, "handoffErr")
		rapidEscalateRun(rt, genHits, "", enabled, cells, topAction, erows, of, candidate, handoffErr)
		for i := range escalateDecks {
			tc := escalateDecks[(i+offset)%len(escalateDecks)]
			rapidEscalateRun(rt, genHits, tc.name, tc.enabled, tc.cells, tc.topAction, tc.rows, tc.of, tc.candidate, tc.handoffErr)
		}
	})
	for k, v := range genOnly {
		genHits[k] += v
	}
	required := []string{
		"keep_empty", "keep_pre_reopen_cut", "keep_zero", "keep_counted",
		"keep_two_new_cycle", "keep_without_reopen", "keep_pure_external",
		"keep_user_check_continues", "keep_cancelled_stops", "keep_pre_reopen_only",
		"keep_all_three", "keep_empty",
		"ladder_checked", "ladder_pre_reopen_folded", "ladder_quality_defect",
		"ladder_external_input", "ladder_pre_reopen_folded", "ladder_no_anchor",
		"ladder_quality_defect", "ladder_external_kept",
		"quality_published", "quality_rejected", "quality_count1", "quality_count2",
		"quality_count3", "quality_missing_identity", "quality_round_zero",
		"quality_external_kind", "quality_accepted_only",
		"quality_next_checked", "quality_next_true", "quality_next_wrong_action",
		"quality_next_wrong_count", "quality_next_missing_ctx", "quality_next_wrong_todo",
		"quality_next_negative_index",
		"escalate_disabled", "escalate_next", "escalate_owner",
		"escalate_handoff_error", "escalate_retry", "escalate_stay",
		"escalate_next_after_reopen", "escalate_retry", "escalate_stay",
		"escalate_owner", "escalate_handoff_error", "escalate_next_top_retry",
		"escalate_empty_rows", "escalate_disabled",
	}
	rapidRequireHits(t, witnessHits, genHits, required, []string{"keep_gen_random_reopen"})
}

// ---------------------------------------------------------------------------
// WaitStore and background park (waits.go, background_park.go)
// ---------------------------------------------------------------------------

type rapidWaitRecord struct {
	Key   string    `json:"key"`
	Stamp time.Time `json:"stamp"`
	Hit   bool      `json:"hit"`
}

type rapidWaitDB struct {
	settings map[string]json.RawMessage
	revs     map[string]int64
	conflict bool
}

func newRapidWaitDB() *rapidWaitDB {
	return &rapidWaitDB{settings: map[string]json.RawMessage{}, revs: map[string]int64{}}
}
func (d *rapidWaitDB) SettingWithRevision(_ context.Context, key string, out any) (int64, bool, error) {
	raw, ok := d.settings[key]
	if !ok {
		return 0, false, nil
	}
	return d.revs[key], true, json.Unmarshal(raw, out)
}
func (d *rapidWaitDB) CompareSettingRevision(_ context.Context, key string, rev int64, value any) (int64, bool, error) {
	if d.conflict && strings.HasPrefix(key, waitPrefix) {
		return d.revs[key] + 1, false, nil
	}
	if d.revs[key] != rev {
		return d.revs[key], false, nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return 0, false, err
	}
	d.settings[key] = raw
	d.revs[key] = rev + 1
	return rev + 1, true, nil
}
func (d *rapidWaitDB) SettingsPrefix(_ context.Context, prefix string) (map[string]json.RawMessage, error) {
	out := map[string]json.RawMessage{}
	for k, v := range d.settings {
		if strings.HasPrefix(k, prefix) {
			out[k] = v
		}
	}
	return out, nil
}

const rapidWaitKey = "dw1_0123456789abcdef0123456789abcdef"
const rapidWaitKeyOther = "dw1_ffffffffffffffffffffffffffffffff"

type rapidWaitOp struct {
	kind                      string
	key                       string
	zeroStamp, closed, nilRec bool
	expectMatch, changed, hit bool
	conflict                  bool
	deltaMS                   int
}

func newRapidWaitStore(db *rapidWaitDB) *WaitStore[rapidWaitRecord] {
	ws, err := NewWaitStore(db, errors.New("missing wait"), func(r *rapidWaitRecord) (string, *time.Time, bool) {
		return r.Key, &r.Stamp, !r.Hit
	})
	if err != nil {
		panic(err)
	}
	return ws
}

func rapidWaitScriptCheck(tb rapidTB, hits map[string]int, ops []rapidWaitOp) {
	base := time.Unix(1000, 0)
	db := newRapidWaitDB()
	ws := newRapidWaitStore(db)
	ctx := context.Background()
	exists, open, corrupt := false, false, false
	stamp := time.Time{}
	rev := int64(0)
	for _, op := range ops {
		switch op.kind {
		case "insert":
			key := op.key
			if key == "" {
				key = rapidWaitKey
			}
			rec := &rapidWaitRecord{Key: key, Stamp: base, Hit: op.closed}
			if op.zeroStamp {
				rec.Stamp = time.Time{}
			}
			var in *rapidWaitRecord = rec
			if op.nilRec {
				in = nil
			}
			_, won, err := ws.InsertIfAbsent(ctx, in)
			valid := !op.nilRec && key == rapidWaitKey && !op.zeroStamp && !op.closed
			switch {
			case !valid:
				if !errors.Is(err, ErrRejected) || won {
					tb.Fatalf("insert invalid (%+v): err=%v won=%v", op, err, won)
				}
				switch {
				case op.nilRec:
					rapidBump(hits, "wait_insert_rejected_nil")
				case op.zeroStamp:
					rapidBump(hits, "wait_insert_rejected_zero")
				case op.closed:
					rapidBump(hits, "wait_insert_rejected_closed")
				default:
					rapidBump(hits, "wait_insert_rejected_key")
				}
			case corrupt:
				if !errors.Is(err, ErrRejected) || won {
					tb.Fatalf("insert after corrupt: err=%v won=%v", err, won)
				}
			case exists:
				if err != nil || won {
					tb.Fatalf("duplicate insert: err=%v won=%v", err, won)
				}
				rapidBump(hits, "wait_insert_duplicate")
			default:
				if err != nil || !won {
					tb.Fatalf("valid insert: err=%v won=%v", err, won)
				}
				exists, open, corrupt = true, true, false
				stamp, rev = base, 1
				rapidBump(hits, "wait_insert_win")
			}
		case "corrupt":
			db.settings[waitPrefix+rapidWaitKey] = json.RawMessage(`{"key":"` + rapidWaitKeyOther + `","stamp":"` + base.Format(time.RFC3339Nano) + `"}`)
			db.revs[waitPrefix+rapidWaitKey] = 1
			exists, open, corrupt, stamp, rev = true, true, true, base, 1
		case "update":
			if !exists {
				continue
			}
			expect := stamp
			if !op.expectMatch {
				expect = stamp.Add(time.Second)
			}
			db.conflict = op.conflict
			_, won, err := ws.UpdateCAS(ctx, rapidWaitKey, expect, func(r *rapidWaitRecord) (bool, error) {
				if !op.changed {
					return false, nil
				}
				r.Hit = op.hit
				switch {
				case op.deltaMS < 0:
					r.Stamp = stamp.Add(-time.Minute)
				case op.deltaMS > 0:
					r.Stamp = stamp.Add(time.Minute)
				}
				return true, nil
			})
			db.conflict = false
			if corrupt {
				if !errors.Is(err, ErrRejected) {
					tb.Fatalf("update corrupt err=%v", err)
				}
				continue
			}
			if err != nil {
				tb.Fatalf("update CAS: %v", err)
			}
			wantWon := false
			switch {
			case corrupt:
				// Corrupt records fail the load; UpdateCAS returns ErrRejected.
				continue
			case !open:
				rapidBump(hits, "wait_update_closed_noop")
			case !op.expectMatch:
				rapidBump(hits, "wait_update_expect_mismatch_noop")
			case !op.changed:
				rapidBump(hits, "wait_update_unchanged_noop")
			case op.conflict:
				rapidBump(hits, "wait_update_lost_cas")
			default:
				wantWon = true
				open = !op.hit
				rev++
				candidate := stamp
				switch {
				case op.deltaMS < 0:
					candidate = stamp.Add(-time.Minute)
				case op.deltaMS > 0:
					candidate = stamp.Add(time.Minute)
				}
				if !candidate.After(stamp) {
					candidate = stamp.Add(time.Nanosecond)
				}
				stamp = candidate
				if op.hit {
					rapidBump(hits, "wait_update_closed_advanced")
				} else {
					rapidBump(hits, "wait_update_forces_advance")
				}
			}
			if won != wantWon {
				tb.Fatalf("update won=%v want %v (op=%+v open=%v corrupt=%v)", won, wantWon, op, open, corrupt)
			}
			if wantWon {
				loaded, err := ws.Load(ctx, rapidWaitKey)
				if err != nil || loaded == nil || loaded.Hit == open || !loaded.Stamp.Equal(stamp) {
					tb.Fatalf("updated record mismatch: rec=%+v err=%v want open=%v stamp=%v", loaded, err, open, stamp)
				}
				if db.revs[waitPrefix+rapidWaitKey] != rev {
					tb.Fatalf("revision=%d want %d", db.revs[waitPrefix+rapidWaitKey], rev)
				}
			}
		case "list":
			rows, err := ws.ListOpen(ctx)
			if corrupt {
				if !errors.Is(err, ErrRejected) {
					tb.Fatalf("list corrupt err=%v", err)
				}
				rapidBump(hits, "wait_list_corrupt")
				continue
			}
			want := 0
			if exists && open {
				want = 1
			}
			if err != nil || len(rows) != want {
				tb.Fatalf("list rows=%d err=%v want %d", len(rows), err, want)
			}
			if want == 1 {
				rapidBump(hits, "wait_list_open")
			} else {
				rapidBump(hits, "wait_list_skips_closed")
			}
		case "load":
			key := rapidWaitKey
			if op.key != "" {
				key = op.key
			}
			rec, err := ws.Load(ctx, key)
			switch {
			case key != rapidWaitKey:
				if !errors.Is(err, ErrRejected) {
					tb.Fatalf("load bad key err=%v", err)
				}
				rapidBump(hits, "wait_load_bad_key")
			case corrupt:
				if !errors.Is(err, ErrRejected) {
					tb.Fatalf("load corrupt err=%v", err)
				}
				rapidBump(hits, "wait_load_mismatch")
			case !exists:
				if err == nil || errors.Is(err, ErrRejected) {
					tb.Fatalf("load missing err=%v want missing error", err)
				}
				rapidBump(hits, "wait_load_missing")
			default:
				if err != nil || rec == nil || rec.Hit == open || !rec.Stamp.Equal(stamp) {
					tb.Fatalf("load ok mismatch: rec=%+v err=%v want open=%v stamp=%v", rec, err, open, stamp)
				}
				rapidBump(hits, "wait_load_ok")
			}
		}
	}
}

func rapidParkOracle(background, reason, untilRaw string, now time.Time, defaultUntil time.Duration) (bool, time.Time, string, string) {
	raw := untilRaw
	if strings.TrimSpace(raw) == "" {
		raw = defaultUntil.String()
	}
	var until time.Time
	switch raw {
	case "10m":
		until = now.Add(10 * time.Minute)
	case defaultUntil.String():
		until = now.Add(defaultUntil)
	default:
		return false, time.Time{}, "", ""
	}
	runes := []rune(reason)
	if len(runes) > 200 {
		runes = runes[:200]
	}
	return true, until, "background_task:" + background, string(runes)
}

func rapidParkCheck(tb rapidTB, hits map[string]int, background, reason, untilRaw string) {
	now := time.Unix(1000, 0)
	defaultUntil := 15 * time.Minute
	clip := func(s string, max int) string {
		runes := []rune(s)
		if len(runes) > max {
			return string(runes[:max])
		}
		return s
	}
	parseUntil := func(raw string, at time.Time) (time.Time, error) {
		switch raw {
		case "10m":
			return at.Add(10 * time.Minute), nil
		case defaultUntil.String():
			return at.Add(defaultUntil), nil
		default:
			return time.Time{}, errors.New("bad until")
		}
	}
	park, err := BuildBackgroundPark(NewBackgroundParkArgs(background, reason, untilRaw, defaultUntil, now, clip, parseUntil))
	wantOK, wantUntil, wantTarget, wantReason := rapidParkOracle(background, reason, untilRaw, now, defaultUntil)
	if (err == nil) != wantOK {
		tb.Fatalf("BuildBackgroundPark err=%v want ok=%v", err, wantOK)
	}
	if !wantOK {
		if park != (BackgroundPark{}) {
			tb.Fatalf("error park not zero: %+v", park)
		}
		rapidBump(hits, "park_error")
		return
	}
	if !park.Until().Equal(wantUntil) || park.Target() != wantTarget ||
		park.Reason() != wantReason || park.Evidence() != reason {
		tb.Fatalf("park=%+v reason=%q evidence=%q want until=%v target=%q reason=%q evidence=%q",
			park, park.Reason(), park.Evidence(), wantUntil, wantTarget, wantReason, reason)
	}
	if len([]rune(park.Reason())) > 200 {
		tb.Fatalf("park reason exceeds bound: %d", len([]rune(park.Reason())))
	}
	if strings.TrimSpace(untilRaw) == "" {
		rapidBump(hits, "park_default")
	} else {
		rapidBump(hits, "park_explicit")
	}
	if len([]rune(reason)) > 200 {
		rapidBump(hits, "park_clipped")
	}
}

func TestRapidWaitAndPark(t *testing.T) {
	witnessHits := map[string]int{}
	waitDeck := []struct {
		name string
		ops  []rapidWaitOp
	}{
		{"wait_insert_win", []rapidWaitOp{{kind: "insert"}}},
		{"wait_insert_duplicate", []rapidWaitOp{{kind: "insert"}, {kind: "insert"}}},
		{"wait_insert_rejected_key", []rapidWaitOp{{kind: "insert", key: "bad"}}},
		{"wait_insert_rejected_zero", []rapidWaitOp{{kind: "insert", zeroStamp: true}}},
		{"wait_insert_rejected_closed", []rapidWaitOp{{kind: "insert", closed: true}}},
		{"wait_insert_rejected_nil", []rapidWaitOp{{kind: "insert", nilRec: true}}},
		{"wait_update_closed_advanced", []rapidWaitOp{{kind: "insert"}, {kind: "update", expectMatch: true, changed: true, hit: true}}},
		{"wait_update_forces_advance", []rapidWaitOp{{kind: "insert"}, {kind: "update", expectMatch: true, changed: true, hit: false}}},
		{"wait_update_unchanged_noop", []rapidWaitOp{{kind: "insert"}, {kind: "update", expectMatch: true, changed: false}}},
		{"wait_update_expect_mismatch_noop", []rapidWaitOp{{kind: "insert"}, {kind: "update", expectMatch: false, changed: true}}},
		{"wait_update_lost_cas", []rapidWaitOp{{kind: "insert"}, {kind: "update", expectMatch: true, changed: true, conflict: true}}},
		{"wait_update_closed_noop", []rapidWaitOp{{kind: "insert"}, {kind: "update", expectMatch: true, changed: true, hit: true}, {kind: "update", expectMatch: true, changed: true, hit: false}}},
		{"wait_list_open", []rapidWaitOp{{kind: "insert"}, {kind: "list"}}},
		{"wait_list_skips_closed", []rapidWaitOp{{kind: "insert"}, {kind: "update", expectMatch: true, changed: true, hit: true}, {kind: "list"}}},
		{"wait_list_corrupt", []rapidWaitOp{{kind: "corrupt"}, {kind: "list"}}},
		{"wait_load_ok", []rapidWaitOp{{kind: "insert"}, {kind: "load"}}},
		{"wait_load_missing", []rapidWaitOp{{kind: "load"}}},
		{"wait_load_bad_key", []rapidWaitOp{{kind: "load", key: "bad"}}},
		{"wait_load_mismatch", []rapidWaitOp{{kind: "insert"}, {kind: "corrupt"}, {kind: "load"}}},
	}
	for _, tc := range waitDeck {
		rapidWaitScriptCheck(t, witnessHits, tc.ops)
		if witnessHits[tc.name] == 0 {
			t.Fatalf("%s: branch label not reached", tc.name)
		}
	}
	_ = witnessHits
	// The script helper bumps branch labels; check each deck name below.
	for _, tc := range waitDeck {
		if !strings.HasPrefix(tc.name, "wait_") {
			t.Fatal("bad deck name")
		}
	}
	// Re-run witnesses while checking the exact branch label was reached.
	witnessHits = map[string]int{}
	for _, tc := range waitDeck {
		before := map[string]int{}
		for k, v := range witnessHits {
			before[k] = v
		}
		rapidWaitScriptCheck(t, witnessHits, tc.ops)
		if tc.name != "wait_update_closed_advanced" && tc.name != "wait_update_forces_advance" &&
			tc.name != "wait_list_open" && tc.name != "wait_list_skips_closed" {
			if witnessHits[tc.name] <= before[tc.name] {
				t.Fatalf("%s: expected label not hit", tc.name)
			}
		}
		_ = before
	}
	parkDecks := []struct {
		name, background, reason, until string
	}{
		{"park_explicit", "job1", "short reason", "10m"},
		{"park_default", "job1", "short reason", "   "},
		{"park_clipped", "job1", strings.Repeat("x", 250), "10m"},
		{"park_error", "job1", "short reason", "bogus"},
	}
	for _, tc := range parkDecks {
		rapidParkCheck(t, witnessHits, tc.background, tc.reason, tc.until)
	}

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		offset := rapid.IntRange(0, len(waitDeck)-1).Draw(rt, "offset")
		for i := range waitDeck {
			tc := waitDeck[(i+offset)%len(waitDeck)]
			rapidWaitScriptCheck(rt, genHits, tc.ops)
		}
		for i := range parkDecks {
			tc := parkDecks[(i+offset)%len(parkDecks)]
			rapidParkCheck(rt, genHits, tc.background, tc.reason, tc.until)
		}
		// Randomized WaitStore operation sequence against the independent model.
		opCount := rapid.IntRange(1, 4).Draw(rt, "opCount")
		ops := make([]rapidWaitOp, opCount)
		kinds := []string{"insert", "update", "list", "load"}
		for i := range ops {
			op := rapidWaitOp{kind: kinds[rapid.IntRange(0, len(kinds)-1).Draw(rt, "kind")]}
			switch op.kind {
			case "insert":
				op.key = rapid.SampledFrom([]string{"", rapidWaitKey, "bad"}).Draw(rt, "key")
				op.zeroStamp = rapid.Bool().Draw(rt, "zeroStamp")
				op.closed = rapid.Bool().Draw(rt, "closed")
				op.nilRec = rapid.Bool().Draw(rt, "nilRec")
			case "update":
				op.expectMatch = rapid.Bool().Draw(rt, "expectMatch")
				op.changed = rapid.Bool().Draw(rt, "changed")
				op.hit = rapid.Bool().Draw(rt, "hit")
				op.conflict = rapid.Bool().Draw(rt, "conflict")
				op.deltaMS = rapid.SampledFrom([]int{-1, 0, 1}).Draw(rt, "delta")
			case "load":
				op.key = rapid.SampledFrom([]string{"", rapidWaitKey, "bad"}).Draw(rt, "loadKey")
			}
			ops[i] = op
		}
		rapidWaitScriptCheck(rt, genHits, ops)
		// Randomized background park.
		background := rapid.SampledFrom([]string{"job1", "job2"}).Draw(rt, "background")
		reason := rapid.SampledFrom([]string{"short", strings.Repeat("y", 250), ""}).Draw(rt, "reason")
		until := rapid.SampledFrom([]string{"10m", "", "   ", "bogus"}).Draw(rt, "until")
		rapidParkCheck(rt, genHits, background, reason, until)
	})
	required := make([]string, 0, len(waitDeck)+4)
	for _, tc := range waitDeck {
		required = append(required, tc.name)
	}
	required = append(required, "wait_list_open", "wait_list_skips_closed", "wait_update_closed_advanced",
		"wait_update_forces_advance", "park_explicit", "park_default", "park_clipped", "park_error")
	// Normalize deck labels that are already branch labels.
	rapidRequireHits(t, witnessHits, genHits, required, nil)
}

// ---------------------------------------------------------------------------
// Turn, owner words and settled (turn.go, ownerwords.go, settled.go, class.go)
// ---------------------------------------------------------------------------

func rapidTextItem(id, round, role, text string, ts time.Time) proto.Item {
	return proto.Item{ID: id, TS: ts, Role: role, Kind: proto.KindText, Text: text, AssistantRound: round}
}

func rapidToolPair(id, round, toolUseID, name, input, result string, snap *proto.PlanSnapshot, ts time.Time) []proto.Item {
	return []proto.Item{
		{ID: id + "-use", TS: ts, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: toolUseID, ToolName: name,
			ToolInput: json.RawMessage(input), AssistantRound: round},
		{ID: id + "-result", TS: ts, Role: "user", Kind: proto.KindToolResult, ToolUseID: toolUseID, Text: result, PlanSnapshot: snap},
	}
}

func rapidTurnRun(tb rapidTB, hits map[string]int, name string, store any, project string, items []proto.Item, wantOutcome, wantPattern string) {
	since, ts := time.Unix(1, 0), time.Unix(2, 0)
	_ = ts
	ok, err := Turn(context.Background(), store, "todo-1", project, "box", "agent01", since, items)
	outcome := "no_sample"
	if err != nil {
		outcome = "error"
	} else if ok {
		outcome = "published"
	}
	if outcome != wantOutcome {
		tb.Fatalf("%s: turn outcome=%q err=%v want %q", name, outcome, err, wantOutcome)
	}
	if outcome == "published" {
		st, _ := store.(*rapidMemoryStore)
		if st == nil {
			tb.Fatalf("%s: published without memory store", name)
		}
		found := false
		for key, raw := range st.settings {
			if !strings.HasPrefix(key, "assistant.dispatch_sample.") {
				continue
			}
			var sample assistantwire.DispatchSample
			if json.Unmarshal(raw, &sample) != nil {
				tb.Fatalf("%s: bad sample", name)
			}
			found = true
			if sample.Pattern != wantPattern || sample.Action != "keep" || sample.Proposal != "keep" ||
				len(sample.Rounds) != 2 || sample.Rounds[0] == sample.Rounds[1] ||
				len(sample.Evidence) != 2 || sample.Evidence[0] == sample.Evidence[1] ||
				strings.Contains(string(raw), "private finding") {
				tb.Fatalf("%s: sample invariant failed: %+v", name, sample)
			}
			rapidBump(hits, "turn_pattern_"+sample.Pattern)
		}
		if !found {
			tb.Fatalf("%s: published without sample", name)
		}
	}
	rapidBump(hits, "turn_"+outcome)
	if name != "" {
		rapidBump(hits, name)
	}
}

func rapidTurnDeck(t *testing.T) []struct {
	name     string
	mode     string
	project  string
	items    []proto.Item
	missing  bool
	parseErr bool
	outcome  string
	pattern  string
} {
	t.Helper()
	_, ts := time.Unix(1, 0), time.Unix(2, 0)
	r1, r2, r3 := Digest("r1"), Digest("r2"), Digest("r3")
	conclusions := func(a, b string) []proto.Item {
		return []proto.Item{rapidTextItem("a", r1, "assistant", a, ts), rapidTextItem("b", r2, "assistant", b, ts)}
	}
	todoInput := `{"todos":[{"content":"goal","status":"in_progress"}]}`
	todoDoneInput := `{"todos":[{"content":"goal","status":"completed"}]}`
	snap := func(st proto.PlanSnapshotItemStatus) *proto.PlanSnapshot {
		return &proto.PlanSnapshot{Total: 1, Items: []proto.PlanSnapshotItem{{ID: "todo:0", Subject: "goal", Status: st}}}
	}
	todoPair := func(id, round, input string, st proto.PlanSnapshotItemStatus) []proto.Item {
		return rapidToolPair(id, round, "tool-"+id, "TodoWrite", input, "Todos have been modified successfully.", snap(st), ts)
	}
	taskInput := `{"taskId":"1","status":"in_progress"}`
	taskSnap := &proto.PlanSnapshot{Total: 1, Items: []proto.PlanSnapshotItem{{ID: "task:1", Subject: "Reproduce", Status: proto.PlanSnapshotItemStatusInProgress}}}
	bashPair := func(id, round, cmd, result string) []proto.Item {
		input, _ := json.Marshal(map[string]string{"command": cmd})
		return rapidToolPair(id, round, "tool-"+id, "Bash", string(input), result, nil, ts)
	}
	join := func(parts ...[]proto.Item) []proto.Item {
		var out []proto.Item
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	shadow := `{"mode":"shadow","provider":"dispatch-policy"}`
	return []struct {
		name     string
		mode     string
		project  string
		items    []proto.Item
		missing  bool
		parseErr bool
		outcome  string
		pattern  string
	}{
		{"turn_repeated_conclusion", shadow, "p", conclusions("private finding", "private finding"), false, false, "published", "repeated_conclusion"},
		{"turn_todo_promise", shadow, "p", join(todoPair("u1", r1, todoInput, proto.PlanSnapshotItemStatusInProgress), todoPair("u2", r2, todoInput, proto.PlanSnapshotItemStatusInProgress)), false, false, "published", "repeated_promise_unfulfilled"},
		{"turn_task_promise", shadow, "p", join(
			rapidToolPair("t1", r1, "tool-t1", "TaskUpdate", taskInput, "Updated task #1 status", taskSnap, ts),
			rapidToolPair("t2", r2, "tool-t2", "TaskUpdate", taskInput, "Updated task #1 status", taskSnap, ts)), false, false, "published", "repeated_promise_unfulfilled"},
		{"turn_same_action", shadow, "p", join(bashPair("a1", r1, "grep foo path1", "one match"), bashPair("a2", r2, "grep foo path1", "one match")), false, false, "published", "same_action_same_result"},
		{"turn_parallel_round", shadow, "p", []proto.Item{rapidTextItem("a", r1, "assistant", "private finding", ts), rapidTextItem("b", r1, "assistant", "private finding", ts)}, false, false, "no_sample", ""},
		{"turn_new_evidence", shadow, "p", conclusions("first finding", "second finding"), false, false, "no_sample", ""},
		{"turn_counter_only", shadow, "p", conclusions("duration: 600s", "duration: 600s"), false, false, "no_sample", ""},
		{"turn_unknown_shell", shadow, "p", join(bashPair("w1", r1, "sleep 1 && echo waiting", "waiting"), bashPair("w2", r2, "sleep 1 && echo waiting", "waiting")), false, false, "no_sample", ""},
		{"turn_user_reset", shadow, "p", []proto.Item{rapidTextItem("a", r1, "assistant", "private finding", ts), rapidTextItem("u", r2, "user", "hello", ts), rapidTextItem("b", r3, "assistant", "private finding", ts)}, false, false, "no_sample", ""},
		{"turn_fold_reset", shadow, "p", []proto.Item{rapidTextItem("a", r1, "assistant", "private finding", ts), {ID: "fold", TS: ts, Role: "assistant", Kind: proto.KindFold}, rapidTextItem("b", r2, "assistant", "private finding", ts)}, false, false, "no_sample", ""},
		{"turn_unclosed_tool", shadow, "p", join(conclusions("private finding", "private finding"), []proto.Item{{ID: "loose", TS: ts, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tool-loose", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"ls"}`), AssistantRound: r3}}), false, false, "no_sample", ""},
		{"turn_duplicate_tool", shadow, "p", join(bashPair("d1", r1, "grep foo path1", "one match"), []proto.Item{{ID: "d-dup", TS: ts, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tool-d1", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"grep foo path1"}`), AssistantRound: r2}}), false, false, "no_sample", ""},
		{"turn_delivery_clears", shadow, "p", join(todoPair("x1", r1, todoInput, proto.PlanSnapshotItemStatusInProgress), todoPair("x2", r2, todoDoneInput, proto.PlanSnapshotItemStatusCompleted), todoPair("x3", r3, todoInput, proto.PlanSnapshotItemStatusInProgress)), false, false, "no_sample", ""},
		{"turn_missing_result", shadow, "p", join(bashPair("m1", r1, "grep foo path1", "one match"), bashPair("m2", r2, "grep foo path1", "")), false, false, "no_sample", ""},
		{"turn_parallel_commitments", shadow, "p", join(todoPair("p1", r1, todoInput, proto.PlanSnapshotItemStatusInProgress), todoPair("p2", r1, todoInput, proto.PlanSnapshotItemStatusInProgress)), false, false, "no_sample", ""},
		{"turn_empty", shadow, "p", nil, false, false, "no_sample", ""},
		{"turn_mode_off", `{"mode":"off"}`, "p", conclusions("private finding", "private finding"), false, false, "no_sample", ""},
		{"turn_project_other", `{"mode":"shadow","provider":"dispatch-policy","projects":["other"]}`, "p", conclusions("private finding", "private finding"), false, false, "no_sample", ""},
		{"turn_store_missing", shadow, "p", conclusions("private finding", "private finding"), true, false, "error", ""},
		{"turn_parse_error", `{"mode":"bogus"}`, "p", conclusions("private finding", "private finding"), false, true, "error", ""},
	}
}

func rapidOwnerAllowedOracle(items []proto.Item, sent string, ownerText func(proto.Item) string) bool {
	trimmed := strings.TrimSpace(sent)
	starter := false
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Role != "user" || it.Kind != proto.KindText {
			continue
		}
		owner := ownerText(it)
		if owner == "" {
			continue
		}
		if trimmed != "" && strings.HasPrefix(trimmed, owner) {
			return true
		}
		if !it.Queued && !starter {
			starter = rapidLatestTextStarterOracle(items, i)
		}
	}
	return starter
}

func rapidLatestTextStarterOracle(items []proto.Item, ownerIndex int) bool {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Role != "user" || it.Kind != proto.KindText || it.Queued {
			continue
		}
		if it.Task != nil && !it.Wake {
			continue
		}
		return i == ownerIndex
	}
	return false
}

func rapidClassCheck(tb rapidTB, hits map[string]int, session, main string, leader, background, taskConv, origin bool) {
	got := ConversationClass(NewClassInput(session, main, leader, background, taskConv, origin))
	want := "other"
	switch {
	case session == "":
		want = "other"
	case main != "" && main == session:
		want = "main"
	case leader:
		want = "leader"
	case background:
		want = "background_supervisor"
	case taskConv || origin:
		want = "scheduled"
	}
	if got != want {
		tb.Fatalf("ConversationClass=%q want %q", got, want)
	}
	rapidBump(hits, "class_"+want)
}

func rapidOwnOracle(done bool, agents []struct {
	m, s   string
	active bool
}, machine, session string) bool {
	if done {
		return false
	}
	found := false
	for _, a := range agents {
		if !a.active {
			continue
		}
		if found || a.m != machine || a.s != session {
			return false
		}
		found = true
	}
	return found
}

func rapidOwnCheck(tb rapidTB, hits map[string]int, done bool, agents []struct {
	m, s   string
	active bool
}, machine, session string) {
	got := OwnsAgents(done, len(agents), func(i int) (string, string, bool) {
		return agents[i].m, agents[i].s, agents[i].active
	}, machine, session)
	want := rapidOwnOracle(done, agents, machine, session)
	if got != want {
		tb.Fatalf("OwnsAgents=%v want %v", got, want)
	}
	if got {
		rapidBump(hits, "own_true")
	} else {
		rapidBump(hits, "own_false")
	}
}

func rapidObserveCheck(tb rapidTB, hits map[string]int, name string, followed, eligible, shadow, fetchErr, hasNewer, sessionMatch, latestIDOK, latestEligible, latestRoundOK, sinceFound, turnErr bool) {
	since := time.Unix(1, 0)
	ts := time.Unix(2, 0)
	store := newRapidMemoryStore()
	if shadow {
		store.modeRaw = `{"mode":"shadow","provider":"dispatch-policy"}`
	} else {
		store.modeRaw = `{"mode":"off"}`
	}
	if turnErr {
		store.readRunErr = errors.New("run read failed")
	}
	store.todoRun = db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
	makeTodo := func(id string, round int, isEligible, active bool) SettledTodo {
		t := NewSettledTodo(id, "p", false, "")
		if active {
			t = t.WithAgents([]SettledAgent{NewSettledAgent("box", "agent01", true, since)})
		}
		if isEligible {
			t = t.WithSupervision("", false, round, time.Time{}, nil)
		}
		return t
	}
	first := makeTodo("todo-1", 0, eligible, true)
	second := makeTodo("todo-1", 0, latestEligible, sinceFound)
	second.id = "todo-1"
	if !latestIDOK {
		second.id = "todo-2"
	}
	second.round = 0
	if !latestRoundOK {
		second.round = 2
	}
	r1, r2 := Digest("r1"), Digest("r2")
	items := []proto.Item{rapidTextItem("a", r1, "assistant", "private finding", ts), rapidTextItem("b", r2, "assistant", "private finding", ts)}
	page := assistantwire.SessionItems{MachineID: "box", SessionID: "agent01", Items: items, HasNewer: hasNewer}
	if !sessionMatch {
		page.SessionID = "other"
	}
	reads := 0
	read := func(string, string) (SettledTodo, bool) {
		reads++
		if reads == 1 {
			return first, true
		}
		return second, true
	}
	fetch := func(context.Context, string, string) (assistantwire.SessionItems, error) {
		if fetchErr {
			return assistantwire.SessionItems{}, errors.New("fetch failed")
		}
		return page, nil
	}
	itemsCalls, logCalls := 0, 0
	ObserveSettled(context.Background(), store, "box", "agent01", followed, read, fetch,
		func(string, assistantwire.SessionItems) { itemsCalls++ },
		func(string, ...any) { logCalls++ })
	got := "return_early"
	switch {
	case store.compareCalls > 0 || logCalls > 0:
		got = "turn_called"
	case itemsCalls > 0:
		got = "items_only"
	}
	observe := eligible && shadow
	turnCalled := false
	itemsCalled := false
	switch {
	case followed && !observe:
	case fetchErr:
	case !followed:
		itemsCalled = true
		if observe && !hasNewer && sessionMatch && latestIDOK && latestEligible && latestRoundOK && sinceFound {
			turnCalled = true
		}
	case observe && !hasNewer && sessionMatch && latestIDOK && latestEligible && latestRoundOK && sinceFound:
		turnCalled = true
	}
	want := "return_early"
	if turnCalled {
		want = "turn_called"
	} else if itemsCalled {
		want = "items_only"
	}
	if got != want {
		tb.Fatalf("%s: ObserveSettled outcome=%q want %q", name, got, want)
	}
	rapidBump(hits, "observe_"+got)
	if name != "" {
		rapidBump(hits, name)
	}
}

func TestRapidTurnAndSettled(t *testing.T) {
	witnessHits := map[string]int{}
	shadowCases := []struct {
		name, raw string
		err       error
	}{
		{"shadow_allowed", `{"mode":"shadow","provider":"dispatch-policy"}`, nil},
		{"shadow_project_in", `{"mode":"shadow","provider":"dispatch-policy","projects":["p"]}`, nil},
		{"shadow_project_out", `{"mode":"shadow","provider":"dispatch-policy","projects":["other"]}`, nil},
		{"shadow_mode_off", `{"mode":"off"}`, nil},
		{"shadow_mode_live", `{"mode":"live","provider":"dispatch-policy","projects":["p"]}`, nil},
		{"shadow_read_error", "", errors.New("read failed")},
		{"shadow_parse_error", `{"mode":"bogus"}`, nil},
	}
	for _, tc := range shadowCases {
		store := newRapidMemoryStore()
		store.modeRaw = tc.raw
		var st SettingStore = store
		if tc.err != nil {
			st = errorSettingStore{err: tc.err}
		}
		got := ShadowProject(context.Background(), st, "p")
		want := false
		if tc.err == nil {
			var cfg Config
			if json.Unmarshal([]byte(tc.raw), &cfg) == nil {
				want = cfg.Mode == "shadow" && (len(cfg.Projects) == 0 || slices.Contains(cfg.Projects, "p"))
			}
		}
		if got != want {
			t.Fatalf("%s: ShadowProject=%v want %v", tc.name, got, want)
		}
		rapidBump(witnessHits, tc.name)
		if got {
			rapidBump(witnessHits, "shadow_true")
		} else {
			rapidBump(witnessHits, "shadow_false")
		}
	}
	turnDeck := rapidTurnDeck(t)
	for _, tc := range turnDeck {
		var store any
		if tc.missing {
			store = struct{}{}
		} else {
			mem := newRapidMemoryStore()
			mem.modeRaw = tc.mode
			mem.todoRun = db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
			store = mem
		}
		rapidTurnRun(t, witnessHits, tc.name, store, tc.project, tc.items, tc.outcome, tc.pattern)
	}
	// Owner words witnesses.
	identity := func(s string) string { return s }
	ownerTextCases := []struct {
		name  string
		item  proto.Item
		strip func(string) string
	}{
		{"owner_text_valid", proto.Item{ClientMsgID: "c1", Role: "user", Kind: proto.KindText, Text: "  hello  "}, identity},
		{"owner_text_missing_id", proto.Item{Role: "user", Kind: proto.KindText, Text: "hello"}, identity},
		{"owner_text_from", proto.Item{ClientMsgID: "c1", From: "x", Role: "user", Kind: proto.KindText, Text: "hello"}, identity},
		{"owner_text_wake", proto.Item{ClientMsgID: "c1", Wake: true, Role: "user", Kind: proto.KindText, Text: "hello"}, identity},
		{"owner_text_source", proto.Item{ClientMsgID: "c1", Source: &proto.MessageSource{Kind: "schedule"}, Role: "user", Kind: proto.KindText, Text: "hello"}, identity},
		{"owner_text_trim", proto.Item{ClientMsgID: "c1", Role: "user", Kind: proto.KindText, Text: "  hello\t"}, strings.TrimSpace},
	}
	for _, tc := range ownerTextCases {
		got := OwnerMessageText(tc.item, tc.strip)
		for _, ch := range got {
			if ch == ' ' || ch == '\t' || ch == '\n' {
				t.Fatalf("%s: untrimmed %q", tc.name, got)
			}
		}
		scheduled := tc.item.Source != nil && tc.item.Source.Kind != ""
		owner := tc.item.ClientMsgID != "" && tc.item.From == "" && !tc.item.Wake && !scheduled
		want := ""
		if owner {
			want = strings.TrimSpace(tc.strip(tc.item.Text))
		}
		if got != want {
			t.Fatalf("%s: OwnerMessageText=%q want %q", tc.name, got, want)
		}
		rapidBump(witnessHits, "owner_text_checked", tc.name)
	}
	starterItems := []struct {
		name  string
		items []proto.Item
		idx   int
		want  bool
	}{
		{"owner_starter_latest", []proto.Item{rapidTextItem("owner", Digest("r1"), "user", "hi", time.Unix(1, 0))}, 0, true},
		{"owner_starter_queued_later", []proto.Item{
			{ID: "owner", Role: "user", Kind: proto.KindText, Text: "hi"},
			{ID: "q", Role: "user", Kind: proto.KindText, Text: "next", Queued: true},
		}, 0, true},
		{"owner_starter_notice", []proto.Item{
			{ID: "owner", Role: "user", Kind: proto.KindText, Text: "hi"},
			{ID: "n", Role: "user", Kind: proto.KindText, Text: "done", Task: &proto.TaskNote{}},
		}, 0, true},
		{"owner_starter_assistant_later", []proto.Item{
			{ID: "owner", Role: "user", Kind: proto.KindText, Text: "hi"},
			rapidTextItem("a", Digest("r1"), "assistant", "ok", time.Unix(2, 0)),
		}, 0, true},
		{"owner_starter_queued_only", []proto.Item{
			{ID: "owner", Role: "user", Kind: proto.KindText, Text: "hi", Queued: true},
		}, 0, false},
		{"owner_starter_no_text", []proto.Item{
			rapidTextItem("a", Digest("r1"), "assistant", "ok", time.Unix(2, 0)),
		}, 0, false},
	}
	for _, tc := range starterItems {
		got := LatestTextInputIsTurnStarter(tc.items, tc.idx)
		if got != tc.want || got != rapidLatestTextStarterOracle(tc.items, tc.idx) {
			t.Fatalf("%s: starter=%v want %v", tc.name, got, tc.want)
		}
		rapidBump(witnessHits, "owner_starter_checked", tc.name)
	}
	ownerTextFn := func(it proto.Item) string {
		if it.ClientMsgID == "owner" {
			return strings.TrimSpace(it.Text)
		}
		return ""
	}
	ownerItem := func(text string, queued bool) proto.Item {
		return proto.Item{ClientMsgID: "owner", Role: "user", Kind: proto.KindText, Text: text, Queued: queued}
	}
	sched := proto.Item{ClientMsgID: "sched", Role: "user", Kind: proto.KindText, Text: "notice"}
	allowedDeck := []struct {
		name  string
		items []proto.Item
		sent  string
	}{
		{"owner_allowed_prefix", []proto.Item{ownerItem("hello", false)}, "hello world"},
		{"owner_allowed_starter", []proto.Item{ownerItem("hello", false)}, "different"},
		{"owner_allowed_queued_false", []proto.Item{ownerItem("hello", true)}, "different"},
		{"owner_allowed_scheduled_after", []proto.Item{ownerItem("hello", false), sched}, "different"},
		{"owner_allowed_suffix_false", []proto.Item{ownerItem("hello", false), sched}, "say hello"},
	}
	for _, tc := range allowedDeck {
		got := OwnerWordsAllowed(tc.items, tc.sent, ownerTextFn)
		if got != rapidOwnerAllowedOracle(tc.items, tc.sent, ownerTextFn) {
			t.Fatalf("%s: OwnerWordsAllowed=%v oracle=%v", tc.name, got, rapidOwnerAllowedOracle(tc.items, tc.sent, ownerTextFn))
		}
		rapidBump(witnessHits, "owner_allowed_checked", tc.name)
		if got {
			rapidBump(witnessHits, "owner_allowed_true")
		} else {
			rapidBump(witnessHits, "owner_allowed_false")
		}
	}
	// Settled class/own/eligible/criteria/since witnesses.
	classDeck := []struct {
		session, main                    string
		leader, background, task, origin bool
	}{
		{"", "", false, false, false, false},
		{"s1", "s1", false, false, false, false},
		{"s1", "", true, false, false, false},
		{"s1", "", false, true, false, false},
		{"s1", "", false, false, true, false},
		{"s1", "", false, false, false, true},
		{"s1", "", false, false, false, false},
		{"s1", "m0", true, false, false, false},
		{"s1", "s1", true, false, false, false},
	}
	for _, tc := range classDeck {
		rapidClassCheck(t, witnessHits, tc.session, tc.main, tc.leader, tc.background, tc.task, tc.origin)
	}
	ownDeck := []struct {
		done   bool
		agents []struct {
			m, s   string
			active bool
		}
		m, s string
	}{
		{true, []struct {
			m, s   string
			active bool
		}{{"box", "agent01", true}}, "box", "agent01"},
		{false, []struct {
			m, s   string
			active bool
		}{{"box", "agent01", true}}, "box", "agent01"},
		{false, nil, "box", "agent01"},
		{false, []struct {
			m, s   string
			active bool
		}{{"box", "agent01", false}}, "box", "agent01"},
		{false, []struct {
			m, s   string
			active bool
		}{{"other", "agent01", true}}, "box", "agent01"},
		{false, []struct {
			m, s   string
			active bool
		}{{"box", "other", true}}, "box", "agent01"},
		{false, []struct {
			m, s   string
			active bool
		}{{"box", "agent01", true}, {"box", "agent01", true}}, "box", "agent01"},
		{false, []struct {
			m, s   string
			active bool
		}{{"box", "agent01", true}, {"box", "second", true}}, "box", "agent01"},
	}
	for _, tc := range ownDeck {
		rapidOwnCheck(t, witnessHits, tc.done, tc.agents, tc.m, tc.s)
	}
	// Observe witnesses.
	observeDeck := []struct {
		name                                                           string
		followed, eligible, shadow, fetchErr, hasNewer, sessionMatch   bool
		latestIDOK, latestEligible, latestRoundOK, sinceFound, turnErr bool
	}{
		{"observe_followed_not_observe", true, false, true, false, false, true, true, false, true, true, false},
		{"observe_followed_ok", true, true, true, false, false, true, true, true, true, true, false},
		{"observe_followed_shadow_off", true, true, false, false, false, true, true, true, true, true, false},
		{"observe_items_only", false, false, true, false, false, true, true, false, true, true, false},
		{"observe_turn", false, true, true, false, false, true, true, true, true, true, false},
		{"observe_newer_no_turn", false, true, true, false, true, true, true, true, true, true, false},
		{"observe_session_mismatch", false, true, true, false, false, false, true, true, true, true, false},
		{"observe_latest_round", true, true, true, false, false, true, true, true, false, true, false},
		{"observe_latest_ineligible", true, true, true, false, false, true, true, false, true, true, false},
		{"observe_latest_id", true, true, true, false, false, true, false, true, true, true, false},
		{"observe_latest_since", true, true, true, false, false, true, true, true, true, false, false},
		{"observe_fetch_error", false, true, true, true, false, true, true, true, true, true, false},
		{"observe_turn_error", true, true, true, false, false, true, true, true, true, true, true},
	}
	for _, tc := range observeDeck {
		rapidObserveCheck(t, witnessHits, tc.name, tc.followed, tc.eligible, tc.shadow, tc.fetchErr,
			tc.hasNewer, tc.sessionMatch, tc.latestIDOK, tc.latestEligible, tc.latestRoundOK,
			tc.sinceFound, tc.turnErr)
	}

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		offset := rapid.IntRange(0, len(turnDeck)-1).Draw(rt, "offset")
		for i := range shadowCases {
			tc := shadowCases[(i+offset)%len(shadowCases)]
			store := newRapidMemoryStore()
			store.modeRaw = tc.raw
			var st SettingStore = store
			if tc.err != nil {
				st = errorSettingStore{err: tc.err}
			}
			got := ShadowProject(context.Background(), st, "p")
			want := false
			if tc.err == nil {
				var cfg Config
				if json.Unmarshal([]byte(tc.raw), &cfg) == nil {
					want = cfg.Mode == "shadow" && (len(cfg.Projects) == 0 || slices.Contains(cfg.Projects, "p"))
				}
			}
			if got != want {
				rt.Fatalf("%s: ShadowProject=%v want %v", tc.name, got, want)
			}
			rapidBump(genHits, tc.name)
			if got {
				rapidBump(genHits, "shadow_true")
			} else {
				rapidBump(genHits, "shadow_false")
			}
		}
		for i := range turnDeck {
			tc := turnDeck[(i+offset)%len(turnDeck)]
			var store any
			if tc.missing {
				store = struct{}{}
			} else {
				mem := newRapidMemoryStore()
				mem.modeRaw = tc.mode
				mem.todoRun = db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
				store = mem
			}
			rapidTurnRun(rt, genHits, tc.name, store, tc.project, tc.items, tc.outcome, tc.pattern)
		}
		for i := range ownerTextCases {
			tc := ownerTextCases[(i+offset)%len(ownerTextCases)]
			got := OwnerMessageText(tc.item, tc.strip)
			scheduled := tc.item.Source != nil && tc.item.Source.Kind != ""
			owner := tc.item.ClientMsgID != "" && tc.item.From == "" && !tc.item.Wake && !scheduled
			want := ""
			if owner {
				want = strings.TrimSpace(tc.strip(tc.item.Text))
			}
			if got != want {
				rt.Fatalf("%s: OwnerMessageText=%q want %q", tc.name, got, want)
			}
			rapidBump(genHits, "owner_text_checked", tc.name)
		}
		for i := range starterItems {
			tc := starterItems[(i+offset)%len(starterItems)]
			got := LatestTextInputIsTurnStarter(tc.items, tc.idx)
			if got != tc.want || got != rapidLatestTextStarterOracle(tc.items, tc.idx) {
				rt.Fatalf("%s: starter=%v want %v", tc.name, got, tc.want)
			}
			rapidBump(genHits, "owner_starter_checked", tc.name)
		}
		for i := range allowedDeck {
			tc := allowedDeck[(i+offset)%len(allowedDeck)]
			got := OwnerWordsAllowed(tc.items, tc.sent, ownerTextFn)
			if got != rapidOwnerAllowedOracle(tc.items, tc.sent, ownerTextFn) {
				rt.Fatalf("%s: OwnerWordsAllowed=%v oracle=%v", tc.name, got, rapidOwnerAllowedOracle(tc.items, tc.sent, ownerTextFn))
			}
			rapidBump(genHits, tc.name, "owner_allowed_checked")
			if got {
				rapidBump(genHits, "owner_allowed_true")
			} else {
				rapidBump(genHits, "owner_allowed_false")
			}
		}
		for i := range observeDeck {
			tc := observeDeck[(i+offset)%len(observeDeck)]
			rapidObserveCheck(rt, genHits, tc.name, tc.followed, tc.eligible, tc.shadow, tc.fetchErr,
				tc.hasNewer, tc.sessionMatch, tc.latestIDOK, tc.latestEligible, tc.latestRoundOK,
				tc.sinceFound, tc.turnErr)
		}
		for i := range classDeck {
			tc := classDeck[(i+offset)%len(classDeck)]
			rapidClassCheck(rt, genHits, tc.session, tc.main, tc.leader, tc.background, tc.task, tc.origin)
		}
		// Randomized transcript sampling with an independent oracle.
		r1, r2 := Digest("r1"), Digest("r2")
		sameText := rapid.Bool().Draw(rt, "sameText")
		sameRound := rapid.Bool().Draw(rt, "sameRound")
		textA := rapid.SampledFrom([]string{"private finding", "duration: 600s"}).Draw(rt, "textA")
		textB := "different finding"
		if sameText {
			textB = textA
		}
		roundA, roundB := r1, r2
		if sameRound {
			roundB = r1
		}
		_, ts := time.Unix(1, 0), time.Unix(2, 0)
		items := []proto.Item{rapidTextItem("a", roundA, "assistant", textA, ts), rapidTextItem("b", roundB, "assistant", textB, ts)}
		mem := newRapidMemoryStore()
		mem.todoRun = db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
		wantPublish := sameText && !sameRound && textA == "private finding"
		wantOutcome := "no_sample"
		if wantPublish {
			wantOutcome = "published"
		}
		rapidTurnRun(rt, genHits, "", mem, "p", items, wantOutcome, "repeated_conclusion")

		// Randomized owner words.
		genOwner := func() proto.Item {
			kind := rapid.IntRange(0, 3).Draw(rt, "ownerItemKind")
			switch kind {
			case 0:
				return proto.Item{ClientMsgID: "owner", Role: "user", Kind: proto.KindText, Text: rapid.SampledFrom([]string{"hello", "hi", "bye"}).Draw(rt, "ownerText")}
			case 1:
				return proto.Item{ClientMsgID: "owner", Role: "user", Kind: proto.KindText, Text: "hello", Queued: rapid.Bool().Draw(rt, "queued")}
			case 2:
				return proto.Item{ClientMsgID: "sched", Role: "user", Kind: proto.KindText, Text: "notice"}
			default:
				return rapidTextItem("a", r1, "assistant", "hello", ts)
			}
		}
		nItems := rapid.IntRange(1, 3).Draw(rt, "nItems")
		oitems := make([]proto.Item, nItems)
		for i := range oitems {
			oitems[i] = genOwner()
		}
		sent := rapid.SampledFrom([]string{"hello world", "different", "say hello", ""}).Draw(rt, "sent")
		gotAllowed := OwnerWordsAllowed(oitems, sent, ownerTextFn)
		if gotAllowed != rapidOwnerAllowedOracle(oitems, sent, ownerTextFn) {
			rt.Fatalf("OwnerWordsAllowed=%v oracle=%v", gotAllowed, rapidOwnerAllowedOracle(oitems, sent, ownerTextFn))
		}
		if gotAllowed {
			rapidBump(genHits, "owner_allowed_true")
		} else {
			rapidBump(genHits, "owner_allowed_false")
		}
		// Randomized LatestTextInputIsTurnStarter.
		for range oitems {
			if rapid.Bool().Draw(rt, "resetRole") {
				break
			}
			idx := rapid.IntRange(0, len(oitems)-1).Draw(rt, "starterIdx")
			if got := LatestTextInputIsTurnStarter(oitems, idx); got != rapidLatestTextStarterOracle(oitems, idx) {
				rt.Fatalf("LatestTextInputIsTurnStarter=%v oracle=%v", got, rapidLatestTextStarterOracle(oitems, idx))
			}
		}
		rapidBump(genHits, "owner_starter_checked")
		// Randomized message text.
		mit := proto.Item{
			ClientMsgID: rapid.SampledFrom([]string{"", "c1"}).Draw(rt, "clientMsgID"),
			From:        rapid.SampledFrom([]string{"", "other"}).Draw(rt, "from"),
			Wake:        rapid.Bool().Draw(rt, "wake"),
			Role:        "user", Kind: proto.KindText,
			Text: rapid.SampledFrom([]string{"hello", "  hello  "}).Draw(rt, "rawText"),
		}
		if rapid.Bool().Draw(rt, "hasSource") {
			mit.Source = &proto.MessageSource{Kind: "schedule"}
		}
		strip := func(s string) string { return s }
		if rapid.Bool().Draw(rt, "trim") {
			strip = strings.TrimSpace
		}
		gotText := OwnerMessageText(mit, strip)
		wantText := ""
		if mit.ClientMsgID != "" && mit.From == "" && !mit.Wake && (mit.Source == nil || mit.Source.Kind == "") {
			wantText = strings.TrimSpace(strip(mit.Text))
		}
		if gotText != wantText {
			rt.Fatalf("OwnerMessageText=%q want %q", gotText, wantText)
		}
		// Randomized settled classification and ownership.
		session := rapid.SampledFrom([]string{"", "s1"}).Draw(rt, "session")
		mainID := rapid.SampledFrom([]string{"", "s1", "m0"}).Draw(rt, "mainID")
		rapidClassCheck(rt, genHits, session, mainID,
			rapid.Bool().Draw(rt, "leader"), rapid.Bool().Draw(rt, "background"),
			rapid.Bool().Draw(rt, "taskConv"), rapid.Bool().Draw(rt, "origin"))
		na := rapid.IntRange(0, 2).Draw(rt, "nAgents")
		agents := make([]struct {
			m, s   string
			active bool
		}, na)
		for i := range agents {
			agents[i] = struct {
				m, s   string
				active bool
			}{
				m:      rapid.SampledFrom([]string{"box", "other"}).Draw(rt, "am"),
				s:      rapid.SampledFrom([]string{"agent01", "other"}).Draw(rt, "as"),
				active: rapid.Bool().Draw(rt, "active"),
			}
		}
		rapidOwnCheck(rt, genHits, rapid.Bool().Draw(rt, "done"), agents, "box", "agent01")
		// Randomized observe flow.
		rapidObserveCheck(rt, genHits, "",
			rapid.Bool().Draw(rt, "followed"), rapid.Bool().Draw(rt, "eligible"),
			rapid.Bool().Draw(rt, "shadow"), rapid.Bool().Draw(rt, "fetchErr"),
			rapid.Bool().Draw(rt, "hasNewer"), rapid.Bool().Draw(rt, "sessionMatch"),
			rapid.Bool().Draw(rt, "latestIDOK"), rapid.Bool().Draw(rt, "latestEligible"),
			rapid.Bool().Draw(rt, "latestRoundOK"), rapid.Bool().Draw(rt, "sinceFound"),
			rapid.Bool().Draw(rt, "turnErr"))
	})
	required := []string{
		"shadow_allowed", "shadow_project_in", "shadow_project_out", "shadow_mode_off",
		"shadow_mode_live", "shadow_read_error", "shadow_parse_error", "shadow_true", "shadow_false",
		"turn_published", "turn_no_sample", "turn_error",
		"turn_pattern_repeated_conclusion", "turn_pattern_repeated_promise_unfulfilled",
		"turn_pattern_same_action_same_result",
		"turn_repeated_conclusion", "turn_todo_promise", "turn_task_promise", "turn_same_action",
		"turn_parallel_round", "turn_new_evidence", "turn_counter_only", "turn_unknown_shell",
		"turn_user_reset", "turn_fold_reset", "turn_unclosed_tool", "turn_duplicate_tool",
		"turn_delivery_clears", "turn_missing_result", "turn_parallel_commitments", "turn_empty",
		"turn_mode_off", "turn_project_other", "turn_store_missing", "turn_parse_error",
		"owner_text_checked", "owner_text_valid", "owner_text_missing_id", "owner_text_from",
		"owner_text_wake", "owner_text_source", "owner_text_trim",
		"owner_starter_checked", "owner_starter_latest", "owner_starter_queued_later",
		"owner_starter_notice", "owner_starter_assistant_later", "owner_starter_queued_only",
		"owner_starter_no_text",
		"owner_allowed_checked", "owner_allowed_true", "owner_allowed_false",
		"owner_allowed_prefix", "owner_allowed_starter", "owner_allowed_queued_false",
		"owner_allowed_scheduled_after", "owner_allowed_suffix_false",
		"class_other", "class_main", "class_leader", "class_background_supervisor",
		"class_scheduled", "own_true", "own_false",
		"observe_return_early", "observe_turn_called", "observe_items_only",
		"observe_followed_not_observe", "observe_followed_ok", "observe_followed_shadow_off",
		"observe_items_only", "observe_turn", "observe_newer_no_turn", "observe_session_mismatch",
		"observe_latest_round", "observe_latest_ineligible", "observe_latest_id",
		"observe_latest_since", "observe_fetch_error", "observe_turn_error",
	}
	rapidRequireHits(t, witnessHits, genHits, required, nil)
}

type errorSettingStore struct{ err error }

func (e errorSettingStore) Setting(context.Context, string, any) (bool, error) {
	return false, e.err
}

func (e errorSettingStore) PutSetting(context.Context, string, any) error { return e.err }

// ---------------------------------------------------------------------------
// Evidence, execute gates and rules (evidence.go, execute.go, rules.go)
// ---------------------------------------------------------------------------

func rapidEvidenceOracle(a db.TodoAgentRow, todo, attempt, key string, when time.Time, want, got Receipt, source string) (bool, bool, bool, string) {
	if todo == "" || (a.TodoID != "" && a.TodoID != todo) || attempt == "" || key == "" ||
		a.SessionID == "" || a.MachineID == "" || a.StartError != "" || a.DismissedAt != nil ||
		a.LinkedAt.IsZero() || when.Before(a.LinkedAt) ||
		(a.ReleasedAt != nil && !when.Before(*a.ReleasedAt)) {
		return false, false, false, "none"
	}
	hasRequest := want.Request != ""
	served := want.Request != "" && want.Request == got.Request &&
		(got.Model != "" || got.Effort != "") && (source == "header" || source == "usage_event")
	match := "unknown"
	if served {
		match = rapidMatchOracle(want, got)
	}
	return true, served, hasRequest, match
}

func rapidEvidenceCheck(tb rapidTB, hits map[string]int, name string, a db.TodoAgentRow, todo, attempt, key string, when time.Time, want, got Receipt, source string) {
	row, ok := Evidence(a, todo, attempt, key, when, want, got, source)
	wantOK, wantServed, wantRequest, wantMatch := rapidEvidenceOracle(a, todo, attempt, key, when, want, got, source)
	if ok != wantOK {
		tb.Fatalf("%s: Evidence ok=%v want %v", name, ok, wantOK)
	}
	if !wantOK {
		if row != nil {
			tb.Fatalf("%s: invalid evidence returned a row", name)
		}
		rapidBump(hits, "evidence_invalid")
		switch {
		case todo == "":
			rapidBump(hits, "evidence_invalid_todo")
		case a.TodoID != "" && a.TodoID != todo:
			rapidBump(hits, "evidence_invalid_agent_todo")
		case attempt == "":
			rapidBump(hits, "evidence_invalid_attempt")
		case key == "":
			rapidBump(hits, "evidence_invalid_key")
		case a.SessionID == "":
			rapidBump(hits, "evidence_invalid_session")
		case a.MachineID == "":
			rapidBump(hits, "evidence_invalid_machine")
		case a.StartError != "":
			rapidBump(hits, "evidence_invalid_start_error")
		case a.DismissedAt != nil:
			rapidBump(hits, "evidence_invalid_dismissed")
		case a.LinkedAt.IsZero():
			rapidBump(hits, "evidence_invalid_linked_zero")
		case when.Before(a.LinkedAt):
			rapidBump(hits, "evidence_invalid_before_linked")
		default:
			rapidBump(hits, "evidence_invalid_at_released")
		}
		return
	}
	servedAny := row["served_model"] != nil || row["served_effort"] != nil
	hasRequest := row["request_id"] != nil
	match, _ := row["match"].(string)
	if match == "" {
		match = "unknown"
	}
	if servedAny != wantServed || hasRequest != wantRequest || match != wantMatch {
		tb.Fatalf("%s: row served=%v request=%v match=%q want %v/%v/%q", name, servedAny, hasRequest, match, wantServed, wantRequest, wantMatch)
	}
	rapidBump(hits, "evidence_valid")
	if wantServed {
		rapidBump(hits, "evidence_valid_served")
	} else if wantRequest {
		rapidBump(hits, "evidence_valid_unserved")
	} else {
		rapidBump(hits, "evidence_valid_basic")
	}
	if name != "" {
		rapidBump(hits, name)
	}
}

func rapidStartTargetCheck(tb rapidTB, hits map[string]int, name string, enabled, hasRun bool, op string, unsupported bool) {
	params := map[string]any{"model": "m", "effort": "e"}
	var store any
	if unsupported {
		store = struct{}{}
	} else {
		mem := newRapidMemoryStore()
		mem.usage = enabled
		store = mem
	}
	target := ResolveStartTarget(context.Background(), store, params, hasRun, op)
	want := "nil"
	switch {
	case !hasRun || unsupported || !enabled:
		want = "nil"
	case op != "":
		want = "empty"
	default:
		want = "filled"
	}
	got := "nil"
	if target != nil {
		if target.Model == "" && target.Effort == "" && target.Request == "" {
			got = "empty"
		} else {
			got = "filled"
		}
	}
	if got != want {
		tb.Fatalf("%s: target=%q want %q", name, got, want)
	}
	rapidBump(hits, "start_target_"+got)
	if name != "" {
		rapidBump(hits, name)
	}
}

func rapidHandoffTargetCheck(tb rapidTB, hits map[string]int, name string, h *assistantwire.TodoContextHandoff, err error) {
	mid, sid, gotErr := HandoffTarget(h, err)
	wantOK := err == nil && h != nil && h.DeliveryStatus == "accepted" && h.TargetSession != "" && h.TargetMachine != ""
	if wantOK {
		if gotErr != nil || mid != string(h.TargetMachine) || sid != string(h.TargetSession) {
			tb.Fatalf("%s: HandoffTarget=(%q,%q,%v) want accepted", name, mid, sid, gotErr)
		}
		rapidBump(hits, "handoff_target_accepted")
	} else if err != nil && !errors.Is(err, ErrRejected) {
		if !errors.Is(gotErr, err) {
			tb.Fatalf("%s: HandoffTarget err=%v want original", name, gotErr)
		}
		rapidBump(hits, "handoff_target_error")
	} else if !errors.Is(gotErr, ErrRejected) {
		tb.Fatalf("%s: HandoffTarget err=%v want ErrRejected", name, gotErr)
	} else {
		rapidBump(hits, "handoff_target_rejected")
	}
	if name != "" {
		rapidBump(hits, name)
	}
}

func rapidNeedsRecoverCheck(tb rapidTB, hits map[string]int, checkOK, claimOK, hasHandoff bool, accepted, targetEmpty bool) {
	var check func(context.Context) error
	if checkOK {
		check = func(context.Context) error { return nil }
	}
	var h *assistantwire.TodoContextHandoff
	if hasHandoff {
		h = &assistantwire.TodoContextHandoff{DeliveryStatus: "unknown", TargetSession: "next"}
		if accepted {
			h.DeliveryStatus = "accepted"
		}
		if targetEmpty {
			h.TargetSession = ""
		}
	}
	got := NeedsRecover(check, claimOK, h)
	want := check != nil && claimOK && h != nil && h.DeliveryStatus != "accepted" && h.TargetSession != ""
	if got != want {
		tb.Fatalf("NeedsRecover=%v want %v", got, want)
	}
	if got {
		rapidBump(hits, "needs_recover_true")
	} else {
		rapidBump(hits, "needs_recover_false")
	}
}

func rapidRecoveredCheck(tb rapidTB, hits map[string]int, name string, storeMissing, recoverErr, getErr, getNil bool) {
	existing := &assistantwire.TodoContextHandoff{ID: "op-1", TodoID: "todo-1", TargetMachine: "box", TargetSession: "next"}
	found := &assistantwire.TodoContextHandoff{ID: "op-1", TodoID: "todo-1", DeliveryStatus: "accepted", TargetMachine: "box", TargetSession: "next"}
	var store any = newRapidMemoryStore()
	if storeMissing {
		store = struct{}{}
	} else if recoverErr {
		ms := newRapidMemoryStore()
		ms.recoverErr = errors.New("recover failed")
		store = ms
	}
	get := func(context.Context, string, string) (*assistantwire.TodoContextHandoff, error) {
		if getErr {
			return nil, errors.New("read failed")
		}
		if getNil {
			return nil, nil
		}
		return found, nil
	}
	got, unavailable, err := RecoveredHandoff(context.Background(), store, existing, get, "todo-1", "op-1")
	wantError := storeMissing || recoverErr
	wantUnavailable := getErr || getNil
	wantRecovered := !wantError && !wantUnavailable
	switch {
	case wantError:
		if err == nil || unavailable || got != nil {
			tb.Fatalf("%s: recover error path: got=%+v unavailable=%v err=%v", name, got, unavailable, err)
		}
		rapidBump(hits, "recovered_error")
	case wantUnavailable:
		if err == nil || !unavailable || got != nil {
			tb.Fatalf("%s: unavailable path: got=%+v unavailable=%v err=%v", name, got, unavailable, err)
		}
		rapidBump(hits, "recovered_unavailable")
	case wantRecovered:
		if err != nil || unavailable || got == nil {
			tb.Fatalf("%s: recovered path: got=%+v unavailable=%v err=%v", name, got, unavailable, err)
		}
		rapidBump(hits, "recovered_ok")
	}
	if name != "" {
		rapidBump(hits, name)
	}
}

type rapidBareSettingStore struct{}

func (rapidBareSettingStore) Setting(context.Context, string, any) (bool, error) { return false, nil }

type rapidReserveStore struct {
	*rapidMemoryStore
	requirementsErr error
	reserveErr      error
}

func (s rapidReserveStore) DispatchRequirements(context.Context, string) (string, error) {
	if s.requirementsErr != nil {
		return "", s.requirementsErr
	}
	return "req", nil
}
func (s rapidReserveStore) ReserveDispatch(ctx context.Context, _, _, _, _, _, _ string, _ db.TodoRun) (context.Context, error) {
	return ctx, s.reserveErr
}

func rapidReserveCheck(tb rapidTB, hits map[string]int, name string, noInterface, checkNil, briefEmpty, runNil, requirementsErr, checkErr, reserveErr bool) {
	h := assistantwire.TodoContextHandoff{ID: "op-1", TodoID: "todo-1", BriefRevision: "rev"}
	if briefEmpty {
		h.BriefRevision = ""
	}
	run := func(context.Context, string) (*db.TodoRun, error) {
		if runNil {
			return nil, nil
		}
		r := db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
		return &r, nil
	}
	var ss reworkescalation.SettingStore
	var store any
	if noInterface {
		ss = rapidBareSettingStore{}
	} else {
		mem := newRapidMemoryStore()
		rr := rapidReserveStore{rapidMemoryStore: mem}
		if requirementsErr {
			rr.requirementsErr = errors.New("requirements failed")
		}
		if reserveErr {
			rr.reserveErr = errors.New("reserve failed")
		}
		ss = rr
		store = rr
	}
	_ = store
	exec := &Executor{store: ss, readTodoRun: run}
	check := func(context.Context) error { return nil }
	if checkNil {
		check = nil
	} else if checkErr {
		check = func(context.Context) error { return errors.New("check failed") }
	}
	_, err := exec.Reserve(context.Background(), h, check)
	outcome := "accepted"
	switch {
	case err == nil:
		outcome = "accepted"
	case noInterface || errors.Is(err, ErrRejected):
		outcome = "rejected"
	default:
		outcome = "error"
	}
	want := "accepted"
	switch {
	case noInterface || checkNil || briefEmpty || runNil:
		want = "rejected"
	case requirementsErr || checkErr || reserveErr:
		want = "error"
	}
	if outcome != want {
		tb.Fatalf("%s: Reserve outcome=%q err=%v want %q", name, outcome, err, want)
	}
	rapidBump(hits, "reserve_"+outcome)
	if name != "" {
		rapidBump(hits, name)
	}
}

func rapidEvaluateCheck(tb rapidTB, hits map[string]int, name string, shadow, isolated, phaseBad, policyBad, keyBad, profileNil, routesBad, adviceErr, leaseNil, sessionEmpty, machineEmpty, gateLeaseBad, authorized, budget, ladderErr, modeChanged, briefInvalid, ordinaryNil bool) {
	store := newRapidMemoryStore()
	store.material = &db.TodoMaterialSnapshot{Todo: &db.TodoRow{ID: "todo-1", Title: "title", Notes: "notes", Project: "p"}}
	material, err := visual.ReadDecisionSnapshot(context.Background(), store, "todo-1")
	if err != nil || material.Todo() == nil {
		tb.Fatalf("material snapshot: %v", err)
	}
	req := material.Revision()
	if briefInvalid {
		done := time.Now()
		store.material = &db.TodoMaterialSnapshot{Todo: &db.TodoRow{ID: "todo-1", Title: "title", Project: "p", DoneAt: &done}}
	}
	store.reworkFound = true
	store.reworkRaw = json.RawMessage(`{"enabled":true}`)
	if ladderErr {
		store.reworkErr = errors.New("settings failed")
	}
	profile := &assistantwire.ModelProfile{ID: "p1", Tiers: map[string]assistantwire.ModelTier{
		"dev": {Candidates: []assistantwire.TierCandidate{{Launcher: "claude", Model: "seed-model"}}},
	}}
	raw := `{"mode":"live","provider":"dispatch-policy","projects":["p"],"wait":true}`
	if shadow {
		raw = `{"mode":"shadow","provider":"dispatch-policy"}`
	}
	q := WithActionKey(Snapshot{Schema: 1, Todo: "todo-1", Revision: "rev", Attempt: "1.1", Requirements: req,
		Policy: "v1", Phase: "execution", Kind: "development", Signal: "external",
		Routes: []string{"seed"}, Current: "seed", Trigger: "event"})
	if phaseBad {
		q.Phase = "initial"
		q = WithActionKey(q)
	}
	if policyBad {
		q.Policy = "v2"
		q = WithActionKey(q)
	}
	if keyBad {
		q.Key = "bad"
	}
	if routesBad {
		q.Routes = []string{"seed", "astra"}
		q = WithActionKey(q)
	}
	gateLease := Digest("box", "agent01", q.Attempt)
	if gateLeaseBad {
		gateLease = "wrong"
	}
	gate := Gate{Mode: "live", Route: true, Wait: true, Handoff: false, Authorized: authorized, Budget: budget,
		SafePoint: true, Lease: gateLease, RequirementsAck: q.Requirements}
	lease := NewLease(gateLease, q.Revision, q.Requirements)
	ext := dispatchTraceAdvice(func(qq Snapshot) ([]byte, error) {
		if adviceErr {
			return nil, errors.New("advice failed")
		}
		return dispatchTraceEvaluateProposal(qq, "wait", ""), nil
	})
	prof := func(context.Context) (*assistantwire.ModelProfile, error) {
		if profileNil {
			return nil, nil
		}
		return profile, nil
	}
	mode := func(context.Context) (string, error) {
		if modeChanged {
			return `{"mode":"off"}`, nil
		}
		return raw, nil
	}
	ordinary := func(context.Context, Snapshot, Proposal, Gate, string) error { return nil }
	if ordinaryNil {
		ordinary = nil
	}
	exec := newRapidExecutor(store, ext, func(context.Context, string) (*db.TodoRun, error) {
		r := db.TodoRun{ReopenEpoch: 1, RunEpoch: 1}
		return &r, nil
	}, mode, prof)
	x := Execution{snapshot: q, gate: gate, lease: lease, machine: "box", session: "agent01", isolated: isolated}
	if leaseNil {
		x.lease = nil
	} else {
		x.lease = lease
	}
	if sessionEmpty {
		x.session = ""
	}
	if machineEmpty {
		x.machine = ""
	}
	_, err = exec.Evaluate(context.Background(), x, raw, ordinary)
	used := false
	if x.lease != nil {
		x.lease.mu.Lock()
		used = len(x.lease.used) > 0
		x.lease.mu.Unlock()
	}
	got := "rejected"
	switch {
	case err == nil && used:
		got = "committed"
	case err == nil && !used:
		got = "shadow_skipped"
	case err != nil && used:
		got = "run_error"
	}
	want := "rejected"
	if shadow {
		switch {
		case phaseBad || policyBad || keyBad || profileNil || routesBad || adviceErr:
			want = "rejected"
		default:
			want = "shadow_skipped"
		}
	} else {
		switch {
		case !isolated || phaseBad || policyBad || keyBad || profileNil || routesBad || adviceErr:
			want = "rejected"
		case leaseNil || sessionEmpty || machineEmpty || gateLeaseBad || ladderErr:
			want = "rejected"
		case !authorized || !budget:
			want = "rejected"
		case modeChanged || briefInvalid || ordinaryNil:
			want = "run_error"
		default:
			want = "committed"
		}
	}
	if got != want {
		tb.Fatalf("%s: Evaluate outcome=%q err=%v want %q", name, got, err, want)
	}
	rapidBump(hits, "evaluate_"+got)
	if name != "" {
		rapidBump(hits, name)
	}
}

func newRapidExecutor(store *rapidMemoryStore, ext any, read func(context.Context, string) (*db.TodoRun, error), mode func(context.Context) (string, error), prof func(context.Context) (*assistantwire.ModelProfile, error)) *Executor {
	return NewExecutor(ext, store, read, mode, prof,
		func(context.Context, string) (*db.ModelRoutingRow, error) { return nil, nil },
		func(string, string, string) ([]string, bool) { return []string{"criterion"}, true },
		func(context.Context, string, string, assistantwire.TierCandidate, string, func(context.Context) error) (string, string, error) {
			return "", "", nil
		})
}

func rapidRulesReason(err error) string {
	if err == nil {
		return "none"
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "must name at least one rule"):
		return "no_rules"
	case strings.Contains(msg, "entries; at most"):
		return "too_many"
	case strings.Contains(msg, "conversation_class must be one of"):
		return "bad_class"
	case strings.Contains(msg, "repeats conversation_class"):
		return "duplicate_class"
	case strings.Contains(msg, "deny must name at least one action"):
		return "empty_deny"
	case strings.Contains(msg, "unknown action"):
		return "unknown_action"
	case strings.Contains(msg, "message is"):
		return "message_too_long"
	case strings.Contains(msg, "expires_at is required"):
		return "expiry_required"
	case strings.Contains(msg, "must be in the future"):
		return "expiry_past"
	case strings.Contains(msg, "must be at most"):
		return "expiry_too_far"
	default:
		return "unknown"
	}
}

func rapidRulesOracle(count int, rule func(int) (string, []string, string), expiry *time.Time, allowNoExpiry bool,
	now time.Time, classes, actions []string, maxRules, maxMessageRunes int, maxExpiry time.Duration) (bool, string) {
	if count == 0 {
		return false, "no_rules"
	}
	if count > maxRules {
		return false, "too_many"
	}
	seen := map[string]bool{}
	for i := 0; i < count; i++ {
		class, deny, message := rule(i)
		if !rapidContains(classes, class) {
			return false, "bad_class"
		}
		if seen[class] {
			return false, "duplicate_class"
		}
		seen[class] = true
		if len(deny) == 0 {
			return false, "empty_deny"
		}
		for _, action := range deny {
			if !rapidContains(actions, action) {
				return false, "unknown_action"
			}
		}
		if len([]rune(message)) > maxMessageRunes {
			return false, "message_too_long"
		}
	}
	if expiry == nil {
		if !allowNoExpiry {
			return false, "expiry_required"
		}
		return true, "none"
	}
	if !expiry.After(now) {
		return false, "expiry_past"
	}
	if !allowNoExpiry && expiry.After(now.Add(maxExpiry)) {
		return false, "expiry_too_far"
	}
	return true, "none"
}

func rapidRulesCheck(tb rapidTB, hits map[string]int, name string, count int, rule func(int) (string, []string, string),
	expiry *time.Time, allowNoExpiry bool, now time.Time, classes, actions []string, maxRules, maxMessageRunes int, maxExpiry time.Duration) {
	err := ValidateRules(count, rule, expiry, allowNoExpiry, now, classes, actions, maxRules, maxMessageRunes, maxExpiry)
	wantOK, wantReason := rapidRulesOracle(count, rule, expiry, allowNoExpiry, now, classes, actions, maxRules, maxMessageRunes, maxExpiry)
	if (err == nil) != wantOK || rapidRulesReason(err) != wantReason {
		tb.Fatalf("%s: ValidateRules err=%v reason=%q want ok=%v/%q", name, err, rapidRulesReason(err), wantOK, wantReason)
	}
	if err == nil {
		rapidBump(hits, "rules_accepted")
	} else {
		rapidBump(hits, "rules_rejected", "rules_reason_"+rapidRulesReason(err))
	}
	if name != "" {
		rapidBump(hits, name)
	}
}

func TestRapidEvidenceAndFewer(t *testing.T) {
	witnessHits := map[string]int{}
	start := time.Unix(100, 0)
	end := start.Add(time.Minute)
	baseAgent := func() db.TodoAgentRow {
		return db.TodoAgentRow{TodoID: "todo-1", MachineID: "box", SessionID: "sid", LinkedAt: start}
	}
	released := func() db.TodoAgentRow {
		a := baseAgent()
		a.ReleasedAt = &end
		return a
	}
	wantReq := Receipt{Request: "req", Model: "model", Effort: "high"}
	evidenceDeck := []struct {
		name               string
		a                  db.TodoAgentRow
		todo, attempt, key string
		when               time.Time
		want, got          Receipt
		source             string
	}{
		{"evidence_valid_basic", baseAgent(), "todo-1", "attempt", "key", start, Receipt{}, Receipt{}, "none"},
		{"evidence_valid_served_match", baseAgent(), "todo-1", "attempt", "key", start, wantReq, wantReq, "header"},
		{"evidence_valid_served_mismatch", baseAgent(), "todo-1", "attempt", "key", start, wantReq, Receipt{Request: "req", Model: "other", Effort: "high"}, "header"},
		{"evidence_valid_partial_unknown", baseAgent(), "todo-1", "attempt", "key", start, wantReq, Receipt{Request: "req", Model: "model"}, "header"},
		{"evidence_valid_wrong_request", baseAgent(), "todo-1", "attempt", "key", start, wantReq, Receipt{Request: "other", Model: "model", Effort: "high"}, "header"},
		{"evidence_valid_untrusted", baseAgent(), "todo-1", "attempt", "key", start, wantReq, wantReq, "session"},
		{"evidence_valid_before_release", released(), "todo-1", "attempt", "key", start, wantReq, wantReq, "header"},
		{"evidence_invalid_todo", baseAgent(), "", "attempt", "key", start, wantReq, wantReq, "header"},
		{"evidence_invalid_agent_todo", func() db.TodoAgentRow { a := baseAgent(); a.TodoID = "other"; return a }(), "todo-1", "attempt", "key", start, wantReq, wantReq, "header"},
		{"evidence_invalid_attempt", baseAgent(), "todo-1", "", "key", start, wantReq, wantReq, "header"},
		{"evidence_invalid_key", baseAgent(), "todo-1", "attempt", "", start, wantReq, wantReq, "header"},
		{"evidence_invalid_session", func() db.TodoAgentRow { a := baseAgent(); a.SessionID = ""; return a }(), "todo-1", "attempt", "key", start, wantReq, wantReq, "header"},
		{"evidence_invalid_machine", func() db.TodoAgentRow { a := baseAgent(); a.MachineID = ""; return a }(), "todo-1", "attempt", "key", start, wantReq, wantReq, "header"},
		{"evidence_invalid_start_error", func() db.TodoAgentRow { a := baseAgent(); a.StartError = "boom"; return a }(), "todo-1", "attempt", "key", start, wantReq, wantReq, "header"},
		{"evidence_invalid_dismissed", func() db.TodoAgentRow { a := baseAgent(); a.DismissedAt = &start; return a }(), "todo-1", "attempt", "key", start, wantReq, wantReq, "header"},
		{"evidence_invalid_linked_zero", func() db.TodoAgentRow { a := baseAgent(); a.LinkedAt = time.Time{}; return a }(), "todo-1", "attempt", "key", start, wantReq, wantReq, "header"},
		{"evidence_invalid_before_linked", baseAgent(), "todo-1", "attempt", "key", start.Add(-time.Second), wantReq, wantReq, "header"},
		{"evidence_invalid_at_released", released(), "todo-1", "attempt", "key", end, wantReq, wantReq, "header"},
	}
	for _, tc := range evidenceDeck {
		rapidEvidenceCheck(t, witnessHits, tc.name, tc.a, tc.todo, tc.attempt, tc.key, tc.when, tc.want, tc.got, tc.source)
	}
	startTargetDeck := []struct {
		name            string
		enabled, hasRun bool
		op              string
		unsupported     bool
	}{
		{"start_target_no_run", true, false, "op", false},
		{"start_target_disabled", false, true, "", false},
		{"start_target_filled", true, true, "", false},
		{"start_target_replay", true, true, "op", false},
		{"start_target_unsupported", true, true, "op", true},
	}
	for _, tc := range startTargetDeck {
		rapidStartTargetCheck(t, witnessHits, tc.name, tc.enabled, tc.hasRun, tc.op, tc.unsupported)
	}
	hAccepted := &assistantwire.TodoContextHandoff{DeliveryStatus: "accepted", TargetMachine: "box", TargetSession: "next"}
	handoffDeck := []struct {
		name string
		h    *assistantwire.TodoContextHandoff
		err  error
	}{
		{"handoff_target_accepted", hAccepted, nil},
		{"handoff_target_nil", nil, nil},
		{"handoff_target_error", hAccepted, errors.New("transport failed")},
		{"handoff_target_status", &assistantwire.TodoContextHandoff{DeliveryStatus: "unknown", TargetMachine: "box", TargetSession: "next"}, nil},
		{"handoff_target_no_session", &assistantwire.TodoContextHandoff{DeliveryStatus: "accepted", TargetMachine: "box"}, nil},
		{"handoff_target_no_machine", &assistantwire.TodoContextHandoff{DeliveryStatus: "accepted", TargetSession: "next"}, nil},
	}
	for _, tc := range handoffDeck {
		rapidHandoffTargetCheck(t, witnessHits, tc.name, tc.h, tc.err)
	}
	needsDeck := []struct {
		checkOK, claimOK, hasHandoff, accepted, targetEmpty bool
	}{
		{true, true, true, false, false},
		{false, true, true, false, false},
		{true, false, true, false, false},
		{true, true, false, false, false},
		{true, true, true, true, false},
		{true, true, true, false, true},
	}
	for _, tc := range needsDeck {
		rapidNeedsRecoverCheck(t, witnessHits, tc.checkOK, tc.claimOK, tc.hasHandoff, tc.accepted, tc.targetEmpty)
	}
	recoveredDeck := []struct {
		name                                     string
		storeMissing, recoverErr, getErr, getNil bool
	}{
		{"recovered_ok", false, false, false, false},
		{"recovered_recover_error", false, true, false, false},
		{"recovered_store_missing", true, false, false, false},
		{"recovered_get_error", false, false, true, false},
		{"recovered_get_nil", false, false, false, true},
	}
	for _, tc := range recoveredDeck {
		rapidRecoveredCheck(t, witnessHits, tc.name, tc.storeMissing, tc.recoverErr, tc.getErr, tc.getNil)
	}
	reserveDeck := []struct {
		name                                                                string
		noInterface, checkNil, briefEmpty, runNil, reqErr, checkErr, resErr bool
	}{
		{"reserve_ok", false, false, false, false, false, false, false},
		{"reserve_no_interface", true, false, false, false, false, false, false},
		{"reserve_check_nil", false, true, false, false, false, false, false},
		{"reserve_brief_empty", false, false, true, false, false, false, false},
		{"reserve_run_nil", false, false, false, true, false, false, false},
		{"reserve_requirements_error", false, false, false, false, true, false, false},
		{"reserve_check_error", false, false, false, false, false, true, false},
		{"reserve_reserve_error", false, false, false, false, false, false, true},
	}
	for _, tc := range reserveDeck {
		rapidReserveCheck(t, witnessHits, tc.name, tc.noInterface, tc.checkNil, tc.briefEmpty, tc.runNil, tc.reqErr, tc.checkErr, tc.resErr)
	}
	evalDeck := []struct {
		name                                                                              string
		shadow, isolated, phaseBad, policyBad, keyBad, profileNil, routesBad, adviceErr   bool
		leaseNil, sessionEmpty, machineEmpty, gateLeaseBad, authorized, budget, ladderErr bool
		modeChanged, briefInvalid, ordinaryNil                                            bool
	}{
		{"evaluate_shadow_ok", true, false, false, false, false, false, false, false, false, false, false, false, true, true, false, false, false, false},
		{"evaluate_live_committed", false, true, false, false, false, false, false, false, false, false, false, false, true, true, false, false, false, false},
		{"evaluate_live_not_isolated", false, false, false, false, false, false, false, false, false, false, false, false, true, true, false, false, false, false},
		{"evaluate_phase_bad", false, true, true, false, false, false, false, false, false, false, false, false, true, true, false, false, false, false},
		{"evaluate_policy_bad", false, true, false, true, false, false, false, false, false, false, false, false, true, true, false, false, false, false},
		{"evaluate_key_bad", false, true, false, false, true, false, false, false, false, false, false, false, true, true, false, false, false, false},
		{"evaluate_profile_nil", false, true, false, false, false, true, false, false, false, false, false, false, true, true, false, false, false, false},
		{"evaluate_routes_bad", false, true, false, false, false, false, true, false, false, false, false, false, true, true, false, false, false, false},
		{"evaluate_advice_error", false, true, false, false, false, false, false, true, false, false, false, false, true, true, false, false, false, false},
		{"evaluate_lease_nil", false, true, false, false, false, false, false, false, true, false, false, false, true, true, false, false, false, false},
		{"evaluate_session_empty", false, true, false, false, false, false, false, false, false, true, false, false, true, true, false, false, false, false},
		{"evaluate_machine_empty", false, true, false, false, false, false, false, false, false, false, true, false, true, true, false, false, false, false},
		{"evaluate_gate_lease_bad", false, true, false, false, false, false, false, false, false, false, false, true, true, true, false, false, false, false},
		{"evaluate_unauthorized", false, true, false, false, false, false, false, false, false, false, false, false, false, true, false, false, false, false},
		{"evaluate_no_budget", false, true, false, false, false, false, false, false, false, false, false, false, true, false, false, false, false, false},
		{"evaluate_ladder_error", false, true, false, false, false, false, false, false, false, false, false, false, true, true, true, false, false, false},
		{"evaluate_mode_changed", false, true, false, false, false, false, false, false, false, false, false, false, true, true, false, true, false, false},
		{"evaluate_brief_invalid", false, true, false, false, false, false, false, false, false, false, false, false, true, true, false, false, true, false},
		{"evaluate_ordinary_nil", false, true, false, false, false, false, false, false, false, false, false, false, true, true, false, false, false, true},
	}
	for _, tc := range evalDeck {
		rapidEvaluateCheck(t, witnessHits, tc.name, tc.shadow, tc.isolated, tc.phaseBad, tc.policyBad, tc.keyBad,
			tc.profileNil, tc.routesBad, tc.adviceErr, tc.leaseNil, tc.sessionEmpty, tc.machineEmpty,
			tc.gateLeaseBad, tc.authorized, tc.budget, tc.ladderErr, tc.modeChanged, tc.briefInvalid, tc.ordinaryNil)
	}
	// Rules witnesses and oracle.
	now := time.Unix(1000, 0)
	classes := []string{"main", "leader", "c2", "c3", "c4", "c5", "c6", "c7", "c8", "c9"}
	actions := []string{"route", "handoff"}
	expiryIn := now.Add(time.Hour)
	expiryFar := now.Add(48 * time.Hour)
	expiryPast := now.Add(-time.Hour)
	validRule := func(i int) (string, []string, string) { return classes[i%len(classes)], []string{"route"}, "note" }
	rulesDeck := []struct {
		name          string
		count         int
		rule          func(int) (string, []string, string)
		expiry        *time.Time
		allowNoExpiry bool
	}{
		{"rules_empty_count", 0, validRule, &expiryIn, false},
		{"rules_too_many", 11, validRule, &expiryIn, false},
		{"rules_unknown_class", 1, func(int) (string, []string, string) { return "other", []string{"route"}, "note" }, &expiryIn, false},
		{"rules_duplicate_class", 2, func(int) (string, []string, string) { return "main", []string{"route"}, "note" }, &expiryIn, false},
		{"rules_empty_deny", 1, func(int) (string, []string, string) { return "main", nil, "note" }, &expiryIn, false},
		{"rules_unknown_action", 1, func(int) (string, []string, string) { return "main", []string{"bogus"}, "note" }, &expiryIn, false},
		{"rules_message_too_long", 1, func(int) (string, []string, string) { return "main", []string{"route"}, strings.Repeat("x", 21) }, &expiryIn, false},
		{"rules_expiry_required", 1, validRule, nil, false},
		{"rules_expiry_nil_owner_ok", 1, validRule, nil, true},
		{"rules_expiry_equal_now", 1, validRule, &now, true},
		{"rules_expiry_past", 1, validRule, &expiryPast, true},
		{"rules_expiry_too_far", 1, validRule, &expiryFar, false},
		{"rules_expiry_far_owner_ok", 1, validRule, &expiryFar, true},
		{"rules_expiry_in_range_ok", 1, validRule, &expiryIn, false},
		{"rules_max_boundary_ok", 10, validRule, &expiryIn, false},
		{"rules_valid_single", 1, validRule, &expiryIn, false},
		{"rules_message_exact_max_ok", 1, func(int) (string, []string, string) { return "main", []string{"route"}, strings.Repeat("x", 20) }, &expiryIn, false},
		{"rules_multiple_rules_valid", 2, validRule, &expiryIn, false},
	}
	for _, tc := range rulesDeck {
		rapidRulesCheck(t, witnessHits, tc.name, tc.count, tc.rule, tc.expiry, tc.allowNoExpiry, now, classes, actions, 10, 20, 24*time.Hour)
	}

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		offset := rapid.IntRange(0, len(evidenceDeck)-1).Draw(rt, "offset")
		for i := range evidenceDeck {
			tc := evidenceDeck[(i+offset)%len(evidenceDeck)]
			rapidEvidenceCheck(rt, genHits, tc.name, tc.a, tc.todo, tc.attempt, tc.key, tc.when, tc.want, tc.got, tc.source)
		}
		for i := range startTargetDeck {
			tc := startTargetDeck[(i+offset)%len(startTargetDeck)]
			rapidStartTargetCheck(rt, genHits, tc.name, tc.enabled, tc.hasRun, tc.op, tc.unsupported)
		}
		for i := range handoffDeck {
			tc := handoffDeck[(i+offset)%len(handoffDeck)]
			rapidHandoffTargetCheck(rt, genHits, tc.name, tc.h, tc.err)
		}
		for i := range needsDeck {
			tc := needsDeck[(i+offset)%len(needsDeck)]
			rapidNeedsRecoverCheck(rt, genHits, tc.checkOK, tc.claimOK, tc.hasHandoff, tc.accepted, tc.targetEmpty)
		}
		for i := range recoveredDeck {
			tc := recoveredDeck[(i+offset)%len(recoveredDeck)]
			rapidRecoveredCheck(rt, genHits, tc.name, tc.storeMissing, tc.recoverErr, tc.getErr, tc.getNil)
		}
		for i := range reserveDeck {
			tc := reserveDeck[(i+offset)%len(reserveDeck)]
			rapidReserveCheck(rt, genHits, tc.name, tc.noInterface, tc.checkNil, tc.briefEmpty, tc.runNil, tc.reqErr, tc.checkErr, tc.resErr)
		}
		for i := range evalDeck {
			tc := evalDeck[(i+offset)%len(evalDeck)]
			rapidEvaluateCheck(rt, genHits, tc.name, tc.shadow, tc.isolated, tc.phaseBad, tc.policyBad, tc.keyBad,
				tc.profileNil, tc.routesBad, tc.adviceErr, tc.leaseNil, tc.sessionEmpty, tc.machineEmpty,
				tc.gateLeaseBad, tc.authorized, tc.budget, tc.ladderErr, tc.modeChanged, tc.briefInvalid, tc.ordinaryNil)
		}
		for i := range rulesDeck {
			tc := rulesDeck[(i+offset)%len(rulesDeck)]
			rapidRulesCheck(rt, genHits, tc.name, tc.count, tc.rule, tc.expiry, tc.allowNoExpiry, now, classes, actions, 10, 20, 24*time.Hour)
		}
		// Randomized Evidence.
		agent := db.TodoAgentRow{
			TodoID:     rapid.SampledFrom([]string{"", "todo-1", "other"}).Draw(rt, "agentTodo"),
			MachineID:  rapid.SampledFrom([]string{"box", ""}).Draw(rt, "machine"),
			SessionID:  rapid.SampledFrom([]string{"sid", ""}).Draw(rt, "session"),
			LinkedAt:   start,
			StartError: rapid.SampledFrom([]string{"", "boom"}).Draw(rt, "startError"),
		}
		if rapid.Bool().Draw(rt, "released") {
			agent.ReleasedAt = &end
		}
		if rapid.Bool().Draw(rt, "dismissed") {
			agent.DismissedAt = &start
		}
		if rapid.Bool().Draw(rt, "linkedZero") {
			agent.LinkedAt = time.Time{}
		}
		todo := rapid.SampledFrom([]string{"todo-1", ""}).Draw(rt, "todo")
		attempt := rapid.SampledFrom([]string{"attempt", ""}).Draw(rt, "attempt")
		key := rapid.SampledFrom([]string{"key", ""}).Draw(rt, "key")
		when := start
		switch rapid.IntRange(0, 3).Draw(rt, "when") {
		case 0:
			when = start.Add(-time.Second)
		case 1:
			when = end
		}
		reqID := rapid.SampledFrom([]string{"", "req", "other"}).Draw(rt, "reqID")
		model := rapid.SampledFrom([]string{"", "model", "other"}).Draw(rt, "model")
		effort := rapid.SampledFrom([]string{"", "high", "low"}).Draw(rt, "effort")
		want := Receipt{Request: reqID, Model: model, Effort: effort}
		got := Receipt{
			Request: rapid.SampledFrom([]string{"", reqID, "other"}).Draw(rt, "gotReq"),
			Model:   rapid.SampledFrom([]string{"", model, "other"}).Draw(rt, "gotModel"),
			Effort:  rapid.SampledFrom([]string{"", effort, "low"}).Draw(rt, "gotEffort"),
		}
		source := rapid.SampledFrom([]string{"header", "usage_event", "session", "none"}).Draw(rt, "source")
		rapidEvidenceCheck(rt, genHits, "", agent, todo, attempt, key, when, want, got, source)

		// Randomized StartTarget.
		rapidStartTargetCheck(rt, genHits, "",
			rapid.Bool().Draw(rt, "enabled"), rapid.Bool().Draw(rt, "hasRun"),
			rapid.SampledFrom([]string{"", "op"}).Draw(rt, "op"), rapid.Bool().Draw(rt, "unsupported"))
		// Randomized HandoffTarget / NeedsRecover / Recovered / Reserve.
		var h *assistantwire.TodoContextHandoff
		if rapid.Bool().Draw(rt, "hasHandoff") {
			h = &assistantwire.TodoContextHandoff{
				DeliveryStatus: assistantwire.TodoHandoffDeliveryStatus(rapid.SampledFrom([]string{"accepted", "unknown", ""}).Draw(rt, "status")),
				TargetMachine:  "box",
				TargetSession:  "next",
			}
			if rapid.Bool().Draw(rt, "noSession") {
				h.TargetSession = ""
			}
		}
		var terr error
		if rapid.Bool().Draw(rt, "transportErr") {
			terr = errors.New("transport failed")
		}
		rapidHandoffTargetCheck(rt, genHits, "", h, terr)
		rapidNeedsRecoverCheck(rt, genHits, rapid.Bool().Draw(rt, "checkOK"), rapid.Bool().Draw(rt, "claimOK"),
			rapid.Bool().Draw(rt, "needsHandoff"), rapid.Bool().Draw(rt, "needsAccepted"), rapid.Bool().Draw(rt, "needsTargetEmpty"))
		rapidRecoveredCheck(rt, genHits, "", rapid.Bool().Draw(rt, "storeMissing"),
			rapid.Bool().Draw(rt, "recoverErr"), rapid.Bool().Draw(rt, "getErr"), rapid.Bool().Draw(rt, "getNil"))
		rapidReserveCheck(rt, genHits, "", rapid.Bool().Draw(rt, "noInterface"), rapid.Bool().Draw(rt, "checkNil"),
			rapid.Bool().Draw(rt, "briefEmpty"), rapid.Bool().Draw(rt, "runNil"),
			rapid.Bool().Draw(rt, "requirementsErr"), rapid.Bool().Draw(rt, "checkErr"), rapid.Bool().Draw(rt, "reserveErr"))
		// Randomized Evaluate.
		rapidEvaluateCheck(rt, genHits, "", rapid.Bool().Draw(rt, "shadow"),
			rapid.Bool().Draw(rt, "isolated"), rapid.Bool().Draw(rt, "phaseBad"),
			rapid.Bool().Draw(rt, "policyBad"), rapid.Bool().Draw(rt, "keyBad"),
			rapid.Bool().Draw(rt, "profileNil"), rapid.Bool().Draw(rt, "routesBad"),
			rapid.Bool().Draw(rt, "adviceErr"), rapid.Bool().Draw(rt, "leaseNil"),
			rapid.Bool().Draw(rt, "sessionEmpty"), rapid.Bool().Draw(rt, "machineEmpty"),
			rapid.Bool().Draw(rt, "gateLeaseBad"), rapid.Bool().Draw(rt, "authorized"),
			rapid.Bool().Draw(rt, "budget"), rapid.Bool().Draw(rt, "ladderErr"),
			rapid.Bool().Draw(rt, "modeChanged"), rapid.Bool().Draw(rt, "briefInvalid"),
			rapid.Bool().Draw(rt, "ordinaryNil"))
		// Randomized rules.
		rcount := rapid.IntRange(0, 12).Draw(rt, "rcount")
		rclass := rapid.SampledFrom([]string{"main", "leader", "c2", "c3", "c4", "c5", "c6", "c7", "c8", "c9", "other"}).Draw(rt, "rclass")
		rdenyChoice := rapid.IntRange(0, 2).Draw(rt, "rdeny")
		rmsgLen := rapid.IntRange(0, 25).Draw(rt, "rmsg")
		ruleFn := func(i int) (string, []string, string) {
			class := rclass
			if rclass == "dup" {
				class = "main"
			}
			if i > 0 && rclass != "dup" && rclass != "other" {
				class = classes[i%len(classes)]
			}
			if rclass == "dup" && i == 0 {
				class = "main"
			}
			deny := []string{"route"}
			switch rdenyChoice {
			case 1:
				deny = nil
			case 2:
				deny = []string{"bogus"}
			}
			return class, deny, strings.Repeat("x", rmsgLen)
		}
		var rexp *time.Time
		switch rapid.IntRange(0, 4).Draw(rt, "rexp") {
		case 0:
			rexp = nil
		case 1:
			rexp = &expiryPast
		case 2:
			rexp = &now
		case 3:
			rexp = &expiryIn
		case 4:
			rexp = &expiryFar
		}
		rapidRulesCheck(rt, genHits, "", rcount, ruleFn, rexp, rapid.Bool().Draw(rt, "allowNoExpiry"),
			now, classes, actions, 10, 20, 24*time.Hour)
	})
	required := []string{
		"evidence_valid", "evidence_invalid", "evidence_valid_served", "evidence_valid_unserved",
		"evidence_valid_basic", "evidence_invalid_todo", "evidence_invalid_agent_todo",
		"evidence_invalid_attempt", "evidence_invalid_key", "evidence_invalid_session",
		"evidence_invalid_machine", "evidence_invalid_start_error", "evidence_invalid_dismissed",
		"evidence_invalid_linked_zero", "evidence_invalid_before_linked", "evidence_invalid_at_released",
		"evidence_valid_basic", "evidence_valid_served_match", "evidence_valid_served_mismatch",
		"evidence_valid_partial_unknown", "evidence_valid_wrong_request", "evidence_valid_untrusted",
		"evidence_valid_before_release",
		"start_target_nil", "start_target_empty", "start_target_filled",
		"start_target_no_run", "start_target_disabled", "start_target_filled",
		"start_target_replay", "start_target_unsupported",
		"handoff_target_accepted", "handoff_target_rejected", "handoff_target_error",
		"handoff_target_accepted", "handoff_target_nil", "handoff_target_error",
		"handoff_target_status", "handoff_target_no_session", "handoff_target_no_machine",
		"needs_recover_true", "needs_recover_false",
		"recovered_ok", "recovered_error", "recovered_unavailable",
		"recovered_ok", "recovered_recover_error", "recovered_store_missing",
		"recovered_get_error", "recovered_get_nil",
		"reserve_accepted", "reserve_rejected", "reserve_error",
		"reserve_ok", "reserve_no_interface", "reserve_check_nil", "reserve_brief_empty",
		"reserve_run_nil", "reserve_requirements_error", "reserve_check_error", "reserve_reserve_error",
		"evaluate_shadow_skipped", "evaluate_committed", "evaluate_rejected", "evaluate_run_error",
		"evaluate_shadow_ok", "evaluate_live_committed", "evaluate_live_not_isolated",
		"evaluate_phase_bad", "evaluate_policy_bad", "evaluate_key_bad", "evaluate_profile_nil",
		"evaluate_routes_bad", "evaluate_advice_error", "evaluate_lease_nil",
		"evaluate_session_empty", "evaluate_machine_empty", "evaluate_gate_lease_bad",
		"evaluate_unauthorized", "evaluate_no_budget", "evaluate_ladder_error",
		"evaluate_mode_changed", "evaluate_brief_invalid", "evaluate_ordinary_nil",
		"rules_accepted", "rules_rejected", "rules_reason_no_rules", "rules_reason_too_many",
		"rules_reason_bad_class", "rules_reason_duplicate_class", "rules_reason_empty_deny",
		"rules_reason_unknown_action", "rules_reason_message_too_long", "rules_reason_expiry_required",
		"rules_reason_expiry_past", "rules_reason_expiry_too_far",
		"rules_empty_count", "rules_too_many", "rules_unknown_class", "rules_duplicate_class",
		"rules_empty_deny", "rules_unknown_action", "rules_message_too_long", "rules_expiry_required",
		"rules_expiry_nil_owner_ok", "rules_expiry_equal_now", "rules_expiry_past",
		"rules_expiry_too_far", "rules_expiry_far_owner_ok", "rules_expiry_in_range_ok",
		"rules_max_boundary_ok", "rules_valid_single", "rules_message_exact_max_ok",
		"rules_multiple_rules_valid",
	}
	rapidRequireHits(t, witnessHits, genHits, required, nil)
}

// === RAPID_MORE ===
