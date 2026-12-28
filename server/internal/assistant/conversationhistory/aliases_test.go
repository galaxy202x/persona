package conversationhistory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type aliasComputers struct {
	canon map[string]string
}

func (c aliasComputers) Canonical(machine string) string {
	if v, ok := c.canon[machine]; ok {
		return v
	}
	return machine
}

type aliasComputersWithExtra struct {
	aliasComputers
	extra map[string][]string
}

func (c aliasComputersWithExtra) PhysicalAliases(machine string) []string {
	return c.extra[machine]
}

func aliasTestMachines() aliasComputers {
	return aliasComputers{canon: map[string]string{
		"alias-a": "m1",
		"alias-b": "m1",
		"alias-c": "m2",
	}}
}

func TestSamePhysicalMachineAndRootMachineProperties(t *testing.T) {
	pool := []string{"", "m1", "m2", "alias-a", "alias-b", "alias-c"}
	sawSameAlias, sawDifferent, sawRewrite, sawKeep := false, false, false, false
	{
		d := aliasTestMachines()
		if !SamePhysicalMachine(d, "m1", "alias-a") {
			t.Fatal("alias machines were not the same physical machine")
		}
		sawSameAlias = true
		if SamePhysicalMachine(d, "m1", "m2") {
			t.Fatal("different machines were the same physical machine")
		}
		sawDifferent = true
		c := logicalFixtureConversation("m1", "s1", time.Time{}, false)
		if got := RootMachine(d, c, "alias-a", "s1"); got != "m1" {
			t.Fatalf("RootMachine rewrite = %q, want m1", got)
		}
		sawRewrite = true
		if got := RootMachine(nil, nil, "m1", "s1"); got != "m1" {
			t.Fatalf("RootMachine keep = %q, want m1", got)
		}
		sawKeep = true
	}

	rapid.Check(t, func(rt *rapid.T) {
		a := rapid.SampledFrom(pool).Draw(rt, "a")
		b := rapid.SampledFrom(pool).Draw(rt, "b")
		var d Computers
		if rapid.Bool().Draw(rt, "with_devices") {
			d = aliasTestMachines()
		}
		got := SamePhysicalMachine(d, a, b)
		var want bool
		if a != "" && b != "" {
			if d == nil {
				want = a == b
			} else {
				want = d.Canonical(a) == d.Canonical(b)
			}
		}
		if got != want {
			rt.Fatalf("SamePhysicalMachine(%q, %q) = %v, want %v", a, b, got, want)
		}
		if got != SamePhysicalMachine(d, b, a) {
			rt.Fatalf("SamePhysicalMachine is not symmetric for %q/%q", a, b)
		}
		if a != "" && !SamePhysicalMachine(d, a, a) {
			rt.Fatalf("SamePhysicalMachine(%q, %q) is not reflexive", a, a)
		}
		if a != b && got {
			sawSameAlias = true
		}
		if a != "" && b != "" && !got {
			sawDifferent = true
		}

		machine := rapid.SampledFrom(pool).Draw(rt, "machine")
		session := rapid.SampledFrom([]string{"", "s1", "s2"}).Draw(rt, "session")
		var c *db.LogicalConversation
		if rapid.Bool().Draw(rt, "has_logical") {
			c = logicalFixtureConversation(rapid.SampledFrom(pool).Draw(rt, "logical_machine"),
				rapid.SampledFrom([]string{"", "s1", "s2"}).Draw(rt, "logical_session"), time.Time{}, false)
		}
		wantRoot := machine
		if c != nil && c.SessionID == session && SamePhysicalMachine(d, c.MachineID, machine) {
			wantRoot = c.MachineID
		}
		if gotRoot := RootMachine(d, c, machine, session); gotRoot != wantRoot {
			rt.Fatalf("RootMachine(c=%+v, machine=%q, session=%q) = %q, want %q", c, machine, session, gotRoot, wantRoot)
		} else if c != nil && c.SessionID == session && wantRoot == c.MachineID && c.MachineID != machine {
			sawRewrite = true
		} else if gotRoot == machine {
			sawKeep = true
		}
	})
	if !sawSameAlias || !sawDifferent || !sawRewrite || !sawKeep {
		t.Fatalf("coverage missing: sameAlias=%v different=%v rewrite=%v keep=%v", sawSameAlias, sawDifferent, sawRewrite, sawKeep)
	}
}

func TestPhysicalAliasesProperties(t *testing.T) {
	pool := []string{"", "m1", "alias-a", "alias-b", "m2"}
	sawExtra, sawDedupe, sawNil := false, false, false
	{
		if got := PhysicalAliases(nil, "m1"); !slices.Equal(got, []string{"m1"}) {
			t.Fatalf("PhysicalAliases(nil) = %v", got)
		}
		sawNil = true
		d := aliasComputersWithExtra{aliasComputers: aliasTestMachines(), extra: map[string][]string{"m1": {"m1", "alias-a"}}}
		if got := PhysicalAliases(d, "m1"); !slices.Equal(got, []string{"alias-a", "m1"}) {
			t.Fatalf("PhysicalAliases extra = %v", got)
		}
		sawExtra, sawDedupe = true, true
	}

	rapid.Check(t, func(rt *rapid.T) {
		machine := rapid.SampledFrom(pool).Draw(rt, "machine")
		mode := rapid.IntRange(0, 2).Draw(rt, "mode")
		var d Computers
		var extra []string
		switch mode {
		case 1:
			d = aliasTestMachines()
		case 2:
			extra = make([]string, rapid.IntRange(0, 3).Draw(rt, "extra_count"))
			for i := range extra {
				extra[i] = rapid.SampledFrom(pool).Draw(rt, "extra")
			}
			d = aliasComputersWithExtra{aliasComputers: aliasTestMachines(), extra: map[string][]string{machine: extra}}
		default:
			sawNil = true
		}
		want := []string{machine}
		if d != nil {
			want = append(want, d.Canonical(machine))
			if provider, ok := d.(interface{ PhysicalAliases(string) []string }); ok {
				want = append(want, provider.PhysicalAliases(machine)...)
			}
		}
		slices.Sort(want)
		want = slices.Compact(want)
		got := PhysicalAliases(d, machine)
		if !slices.Equal(got, want) {
			rt.Fatalf("PhysicalAliases(mode=%d, machine=%q) = %v, want %v", mode, machine, got, want)
		}
		if !slices.IsSorted(got) {
			rt.Fatalf("PhysicalAliases result is not sorted: %v", got)
		}
		for i := 1; i < len(got); i++ {
			if got[i] == got[i-1] {
				rt.Fatalf("PhysicalAliases result has duplicates: %v", got)
			}
		}
		if !slices.Contains(got, machine) {
			rt.Fatalf("PhysicalAliases dropped the machine: %v", got)
		}
		if len(extra) > 0 && mode == 2 {
			sawExtra = true
		}
		if len(got) < 1+len(extra)+boolInt(d != nil) {
			sawDedupe = true
		}
	})
	if !sawExtra || !sawDedupe || !sawNil {
		t.Fatalf("coverage missing: extra=%v dedupe=%v nil=%v", sawExtra, sawDedupe, sawNil)
	}
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func TestPhysicalConversationProperties(t *testing.T) {
	ctx := context.Background()
	errLookup := errors.New("lookup failed")
	rootA := logicalFixtureConversation("m1", "root-a", time.Time{}, false)
	rootB := logicalFixtureConversation("m2", "root-b", time.Time{}, false)
	deleted := logicalFixtureConversation("m1", "root-del", time.Time{}, true)
	aliasPool := []string{"a1", "a2", "a3"}
	sawFound, sawDeleted, sawConflict, sawError, sawEmpty := false, false, false, false, false
	{
		if got, err := PhysicalConversation(ctx, func(context.Context, string, string) (*db.LogicalConversation, error) {
			return rootA, nil
		}, []string{"a1"}, "s1"); err != nil || got == nil || got.SessionID != rootA.SessionID {
			t.Fatalf("PhysicalConversation found = %+v, %v", got, err)
		}
		sawFound = true
		if got, err := PhysicalConversation(ctx, func(context.Context, string, string) (*db.LogicalConversation, error) {
			return deleted, nil
		}, []string{"a1"}, "s1"); !errors.Is(err, db.ErrConversationDeleted) || got != nil {
			t.Fatalf("PhysicalConversation deleted = %+v, %v", got, err)
		}
		sawDeleted = true
		if got, err := PhysicalConversation(ctx, func(context.Context, string, string) (*db.LogicalConversation, error) {
			return nil, errLookup
		}, []string{"a1"}, "s1"); !errors.Is(err, errLookup) || got != nil {
			t.Fatalf("PhysicalConversation error = %+v, %v", got, err)
		}
		sawError = true
	}

	rapid.Check(t, func(rt *rapid.T) {
		aliases := make([]string, rapid.IntRange(2, 4).Draw(rt, "aliases"))
		aliases[0], aliases[1] = "a1", "a2"
		for i := 2; i < len(aliases); i++ {
			aliases[i] = rapid.SampledFrom(aliasPool).Draw(rt, "alias")
		}
		outcomes := map[string]int{}
		for _, alias := range aliasPool {
			outcomes[alias] = rapid.IntRange(0, 4).Draw(rt, "outcome_"+alias)
		}
		lookup := func(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
			if session != "s1" {
				rt.Fatalf("unexpected session %q", session)
			}
			switch outcomes[machine] {
			case 1:
				return nil, errLookup
			case 2:
				return deleted, nil
			case 3:
				return rootA, nil
			case 4:
				return rootB, nil
			default:
				return nil, nil
			}
		}
		got, err := PhysicalConversation(ctx, lookup, aliases, "s1")

		var want *db.LogicalConversation
		var wantErr error
		for _, alias := range aliases {
			switch outcomes[alias] {
			case 1:
				wantErr = errLookup
			case 2:
				wantErr = db.ErrConversationDeleted
			case 3, 4:
				row := rootA
				if outcomes[alias] == 4 {
					row = rootB
				}
				if want != nil && (want.MachineID != row.MachineID || want.SessionID != row.SessionID) {
					wantErr = db.ErrConversationEpoch
					goto modeled
				}
				want = row
			}
			if wantErr != nil {
				break
			}
		}
	modeled:
		if wantErr != nil {
			if !errors.Is(err, wantErr) {
				rt.Fatalf("error = %v, want %v", err, wantErr)
			}
			if got != nil {
				rt.Fatalf("returned row %+v alongside error %v", got, err)
			}
			switch {
			case errors.Is(wantErr, errLookup):
				sawError = true
			case errors.Is(wantErr, db.ErrConversationDeleted):
				sawDeleted = true
			case errors.Is(wantErr, db.ErrConversationEpoch):
				sawConflict = true
			}
			return
		}
		if err != nil {
			rt.Fatalf("unexpected error %v", err)
		}
		if want == nil {
			if got != nil {
				rt.Fatalf("got %+v, want nil", got)
			}
			sawEmpty = true
			return
		}
		if got == nil || got.MachineID != want.MachineID || got.SessionID != want.SessionID {
			rt.Fatalf("got %+v, want %+v", got, want)
		}
		sawFound = true
	})
	if c, err := PhysicalConversation(ctx, func(_ context.Context, machine, _ string) (*db.LogicalConversation, error) {
		if machine == "a1" {
			return rootA, nil
		}
		return rootB, nil
	}, []string{"a1", "a2"}, "s1"); !errors.Is(err, db.ErrConversationEpoch) || c != nil {
		t.Fatalf("alias conflict = %+v, %v; want ErrConversationEpoch", c, err)
	} else {
		sawConflict = true
	}
	if c, err := PhysicalConversation(ctx, func(context.Context, string, string) (*db.LogicalConversation, error) {
		t.Fatal("lookup called with no aliases")
		return nil, nil
	}, nil, "s1"); err != nil || c != nil {
		t.Fatalf("empty aliases = %+v, %v; want nil, nil", c, err)
	} else {
		sawEmpty = true
	}
	if !sawFound || !sawDeleted || !sawConflict || !sawError || !sawEmpty {
		t.Fatalf("coverage missing: found=%v deleted=%v conflict=%v error=%v empty=%v",
			sawFound, sawDeleted, sawConflict, sawError, sawEmpty)
	}
}

func TestIndexLookupProperties(t *testing.T) {
	rootA := logicalFixtureConversation("m1", "root-a", time.Time{}, false)
	rootB := logicalFixtureConversation("m2", "root-b", time.Time{}, false)
	deleted := logicalFixtureConversation("m1", "root-del", time.Time{}, true)
	aliases := func(machine string) []string {
		if machine == "m" {
			return []string{"m", "a1", "a2"}
		}
		return []string{machine}
	}
	lookup := IndexLookup(map[[2]string]*db.LogicalConversation{
		{"m", "s-ok"}:    rootA,
		{"a1", "s-ok"}:   rootA,
		{"a2", "s-ok"}:   rootA,
		{"a1", "s-bad"}:  rootA,
		{"a2", "s-bad"}:  rootB,
		{"a1", "s-del"}:  deleted,
		{"a2", "s-del"}:  deleted,
		{"m", "s-other"}: rootB,
	}, aliases)

	got, err := lookup("m", "s-ok")
	if err != nil || got != rootA {
		t.Fatalf("lookup(s-ok) = %+v, %v; want rootA", got, err)
	}
	if _, err := lookup("m", "s-bad"); !errors.Is(err, db.ErrConversationEpoch) {
		t.Fatalf("lookup(s-bad) error = %v, want ErrConversationEpoch", err)
	}
	got, err = lookup("m", "s-del")
	if err != nil || got != deleted || !got.Deleted {
		t.Fatalf("lookup(s-del) = %+v, %v; want the deleted row unchanged", got, err)
	}
	if got, err := lookup("m", "missing"); err != nil || got != nil {
		t.Fatalf("lookup(missing) = %+v, %v; want nil, nil", got, err)
	}
	if got, err := lookup("unknown", "s-ok"); err != nil || got != nil {
		t.Fatalf("lookup(unknown machine) = %+v, %v; want nil, nil", got, err)
	}
}

func TestResolveLogicalRootOrderInvarianceProperties(t *testing.T) {
	errOther := errors.New("index read failed")
	rootA := logicalFixtureConversation("m1", "root-a", time.Time{}, false)
	rootB := logicalFixtureConversation("m2", "root-a", time.Time{}, false)
	otherSession := logicalFixtureConversation("m1", "root-b", time.Time{}, false)
	deleted := logicalFixtureConversation("m1", "root-del", time.Time{}, true)
	sawNil, sawRoot, sawUnavailable, sawError := false, false, false, false
	{
		same := func(a, b string) bool { return a == b }
		if c, err := ResolveLogicalRoot(func(string, string) (*db.LogicalConversation, error) {
			return nil, nil
		}, same, []string{"m1", "m2"}, "s1"); c != nil || err != nil {
			t.Fatalf("ResolveLogicalRoot nil = %+v, %v", c, err)
		}
		sawNil = true
		if c, err := ResolveLogicalRoot(func(string, string) (*db.LogicalConversation, error) {
			return rootA, nil
		}, same, []string{"m1", "m2"}, "s1"); err != nil || c == nil || c.SessionID != rootA.SessionID {
			t.Fatalf("ResolveLogicalRoot root = %+v, %v", c, err)
		}
		sawRoot = true
		if c, err := ResolveLogicalRoot(func(machine, _ string) (*db.LogicalConversation, error) {
			if machine == "m1" {
				return rootA, nil
			}
			return rootB, nil
		}, same, []string{"m1", "m2"}, "s1"); !errors.Is(err, ErrLogicalUnavailable) || c != nil {
			t.Fatalf("ResolveLogicalRoot unavailable = %+v, %v", c, err)
		}
		sawUnavailable = true
		if c, err := ResolveLogicalRoot(func(string, string) (*db.LogicalConversation, error) {
			return nil, errOther
		}, same, []string{"m1", "m2"}, "s1"); !errors.Is(err, errOther) || c != nil {
			t.Fatalf("ResolveLogicalRoot error = %+v, %v", c, err)
		}
		sawError = true
	}

	classify := func(c *db.LogicalConversation, err error) string {
		switch {
		case err == nil && c == nil:
			return "nil"
		case err == nil:
			return "root:" + c.SessionID
		case errors.Is(err, ErrLogicalUnavailable):
			return "unavailable"
		default:
			return "error"
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		// outcome per machine: 0 none, 1 rootA, 2 rootB(same session), 3 otherSession, 4 deleted,
		// 5 ErrConversationDeleted, 6 ErrConversationEpoch, 7 other error.
		outcomes := [2]int{
			rapid.IntRange(0, 7).Draw(rt, "m1_outcome"),
			rapid.IntRange(0, 7).Draw(rt, "m2_outcome"),
		}
		sameAlias := rapid.Bool().Draw(rt, "same_alias")
		sameMachine := func(a, b string) bool {
			return a == b || sameAlias && (a == "m1" && b == "m2" || a == "m2" && b == "m1")
		}
		lookupFor := func(machines []string) LogicalLookup {
			return func(machine, session string) (*db.LogicalConversation, error) {
				if session != "s1" {
					rt.Fatalf("unexpected session %q", session)
				}
				idx := 0
				if machine == "m2" {
					idx = 1
				}
				switch outcomes[idx] {
				case 1:
					return rootA, nil
				case 2:
					return rootB, nil
				case 3:
					return otherSession, nil
				case 4:
					return deleted, nil
				case 5:
					return nil, db.ErrConversationDeleted
				case 6:
					return nil, db.ErrConversationEpoch
				case 7:
					return nil, errOther
				default:
					return nil, nil
				}
			}
		}
		forward := []string{"m1", "m2"}
		reverse := []string{"m2", "m1"}
		c1, e1 := ResolveLogicalRoot(lookupFor(forward), sameMachine, forward, "s1")
		c2, e2 := ResolveLogicalRoot(lookupFor(reverse), sameMachine, reverse, "s1")
		got := classify(c1, e1)
		back := classify(c2, e2)

		modelOrder := func(order []string) string {
			var found *db.LogicalConversation
			for _, machine := range order {
				o := outcomes[0]
				if machine == "m2" {
					o = outcomes[1]
				}
				switch o {
				case 4, 5, 6:
					return "unavailable"
				case 7:
					return "error"
				case 1, 2, 3:
					row := rootA
					switch o {
					case 2:
						row = rootB
					case 3:
						row = otherSession
					}
					if found != nil {
						sameRoot := found.MachineID == row.MachineID || sameMachine(found.MachineID, row.MachineID)
						if found.SessionID != row.SessionID || !sameRoot {
							return "unavailable"
						}
					}
					found = row
				}
			}
			if found == nil {
				return "nil"
			}
			return "root:" + found.SessionID
		}
		if want := modelOrder(forward); got != want {
			rt.Fatalf("forward outcome = %s, want %s (outcomes %v alias=%v)", got, want, outcomes, sameAlias)
		}
		if want := modelOrder(reverse); back != want {
			rt.Fatalf("reverse outcome = %s, want %s (outcomes %v alias=%v)", back, want, outcomes, sameAlias)
		}
		if outcomes[0] != 7 && outcomes[1] != 7 && got != back {
			rt.Fatalf("machine order changed outcome: %s vs %s (outcomes %v alias=%v)", got, back, outcomes, sameAlias)
		}
		switch got {
		case "nil":
			sawNil = true
		case "unavailable":
			sawUnavailable = true
		case "error":
			sawError = true
		default:
			sawRoot = true
		}
	})
	if !sawNil || !sawRoot || !sawUnavailable || !sawError {
		t.Fatalf("coverage missing: nil=%v root=%v unavailable=%v error=%v", sawNil, sawRoot, sawUnavailable, sawError)
	}

	calls := 0
	lookup := func(string, string) (*db.LogicalConversation, error) {
		calls++
		return rootA, nil
	}
	if c, err := ResolveLogicalRoot(nil, nil, []string{"m1"}, "s1"); c != nil || err != nil || calls != 0 {
		t.Fatalf("nil lookup = %+v, %v, calls=%d", c, err, calls)
	}
	if c, err := ResolveLogicalRoot(lookup, nil, []string{"m1"}, ""); c != nil || err != nil || calls != 0 {
		t.Fatalf("empty session = %+v, %v, calls=%d", c, err, calls)
	}
}

func TestLookupPrefixProperties(t *testing.T) {
	ctx := context.Background()
	sawExact, sawPrefix, sawNone, sawFiltered := false, false, false, false
	{
		rows := []proto.Session{
			{MachineID: "m1", SessionID: "session-0001", Assistant: true},
			{MachineID: "m1", SessionID: "hidden-0001", Assistant: true, Space: "hidden"},
		}
		lookup := func(query string, allow func(proto.Session) bool) (proto.Session, error) {
			return Lookup([]string{"m1"}, query, true, allow,
				func(string) ([]proto.Session, error) { return rows, nil },
				func(string) []proto.Session { return nil },
				func(m string) string { return m },
				func(in []proto.Session) []proto.Session { return in })
		}
		if got, err := lookup("session-0001", nil); err != nil || got.SessionID != "session-0001" {
			t.Fatalf("Lookup exact = %+v, %v", got, err)
		}
		sawExact = true
		if got, err := lookup("session-", nil); err != nil || got.SessionID != "session-0001" {
			t.Fatalf("Lookup prefix = %+v, %v", got, err)
		}
		sawPrefix = true
		if got, err := lookup("missing-0000", nil); err == nil || got.SessionID != "" {
			t.Fatalf("Lookup none = %+v, %v", got, err)
		}
		sawNone = true
		allow := func(c proto.Session) bool { return c.Space != "hidden" }
		if got, err := lookup("hidden-0001", allow); err == nil || got.SessionID != "" {
			t.Fatalf("Lookup filtered = %+v, %v", got, err)
		}
		sawFiltered = true
	}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 6).Draw(rt, "sessions")
		rows := make([]proto.Session, n)
		for i := range rows {
			rows[i] = proto.Session{
				MachineID: rapid.SampledFrom([]string{"", "m1"}).Draw(rt, "row_machine"),
				SessionID: fmt.Sprintf("id-%02d-%04d", i, i),
				Assistant: rapid.Bool().Draw(rt, "assistant"),
				Space:     rapid.SampledFrom([]string{"", "hidden"}).Draw(rt, "space"),
			}
		}
		var query string
		switch rapid.IntRange(0, 2).Draw(rt, "query_kind") {
		case 0:
			if n == 0 {
				query = "missing-0000"
			} else {
				query = rows[rapid.IntRange(0, n-1).Draw(rt, "exact_row")].SessionID
			}
		case 1:
			if n == 0 {
				query = "missing-0000"
			} else {
				id := rows[rapid.IntRange(0, n-1).Draw(rt, "prefix_row")].SessionID
				query = id[:rapid.IntRange(8, len(id)-1).Draw(rt, "prefix_len")]
			}
		default:
			query = fmt.Sprintf("none-%04d", rapid.IntRange(0, 9999).Draw(rt, "none"))
		}
		var allow func(proto.Session) bool
		if rapid.Bool().Draw(rt, "with_allow") {
			allow = func(c proto.Session) bool { return c.Space != "hidden" }
		}
		call := func() (proto.Session, error) {
			return Lookup([]string{"m1"}, query, true, allow,
				func(string) ([]proto.Session, error) { return rows, nil },
				func(string) []proto.Session { return nil },
				func(m string) string { return m },
				func(in []proto.Session) []proto.Session { return in })
		}
		got, err := call()

		var eligible []proto.Session
		for _, row := range rows {
			if !row.Assistant || allow != nil && !allow(row) {
				continue
			}
			row.MachineID = cmpOr(row.MachineID, "m1")
			eligible = append(eligible, row)
		}
		var want *proto.Session
		var found []proto.Session
		for i := range eligible {
			c := eligible[i]
			if c.SessionID == query {
				want = &c
				break
			}
			if len(query) >= 8 && strings.HasPrefix(c.SessionID, query) {
				found = append(found, c)
			}
		}
		if want == nil {
			switch len(found) {
			case 0:
				if err == nil || !strings.Contains(err.Error(), "no conversation") {
					rt.Fatalf("query %q: error = %v, want no conversation", query, err)
				}
				sawNone = true
				return
			case 1:
				want = &found[0]
			default:
				rt.Fatalf("unexpected ambiguous generated prefix %q matched %d", query, len(found))
			}
		}
		if err != nil {
			rt.Fatalf("query %q: unexpected error %v", query, err)
		}
		if got.SessionID != want.SessionID || got.MachineID != want.MachineID || !got.Assistant {
			rt.Fatalf("query %q: got %+v, want %+v", query, got, *want)
		}
		if got.SessionID == query {
			sawExact = true
		} else {
			sawPrefix = true
		}
		if allow != nil && len(rows) > 0 {
			for _, row := range rows {
				if row.Space == "hidden" {
					sawFiltered = true
				}
			}
		}
		again, errAgain := call()
		if errAgain != nil || !sameSession(again, got) {
			rt.Fatalf("Lookup is not deterministic: %+v/%v vs %+v/%v", again, errAgain, got, err)
		}
	})
	if !sawExact || !sawPrefix || !sawNone || !sawFiltered {
		t.Fatalf("coverage missing: exact=%v prefix=%v none=%v filtered=%v", sawExact, sawPrefix, sawNone, sawFiltered)
	}
	_ = ctx
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func sameSession(a, b proto.Session) bool {
	return a.MachineID == b.MachineID && a.SessionID == b.SessionID && a.Assistant == b.Assistant
}

func TestLookupDeduplicatesCanonicalMachinesAndRegistrations(t *testing.T) {
	ctx := context.Background()
	canon := func(m string) string {
		if m == "alias" {
			return "m1"
		}
		return m
	}
	row := proto.Session{SessionID: "conv-abcdef12", Assistant: true, Title: "from m1"}
	aliasRow := row
	aliasRow.MachineID = "alias"
	aliasRow.Title = "from alias"
	dedupe := func(rows []proto.Session) []proto.Session {
		seen := map[string]bool{}
		var out []proto.Session
		for _, c := range rows {
			if seen[c.SessionID] {
				continue
			}
			seen[c.SessionID] = true
			out = append(out, c)
		}
		return out
	}

	// One session listed through two machine ids with the same canonical machine collapses before matching.
	got, err := Lookup([]string{"m1", "alias"}, "conv-abcdef", false, nil,
		func(machine string) ([]proto.Session, error) {
			if machine == "alias" {
				return []proto.Session{aliasRow}, nil
			}
			return []proto.Session{row}, nil
		},
		func(string) []proto.Session { return nil },
		canon, dedupe)
	if err != nil || got.MachineID != "m1" || got.Title != "from m1" {
		t.Fatalf("canonical-deduped Lookup = %+v, %v; want first canonical row", got, err)
	}

	// The same session id on two canonical machines collapses through dedupe.
	other := row
	other.MachineID = "m2"
	got, err = Lookup([]string{"m1", "m2"}, "conv-abcdef", false, nil,
		func(machine string) ([]proto.Session, error) {
			if machine == "m2" {
				return []proto.Session{other}, nil
			}
			return []proto.Session{row}, nil
		},
		func(string) []proto.Session { return nil },
		canon, dedupe)
	if err != nil || got.MachineID != "m1" || got.SessionID != "conv-abcdef12" {
		t.Fatalf("dedupe-collapsed Lookup = %+v, %v; want first machine's row", got, err)
	}

	// Distinct sessions that both start with the prefix stay ambiguous.
	second := proto.Session{SessionID: "conv-abcdef34", Assistant: true, MachineID: "m2"}
	_, err = Lookup([]string{"m1", "m2"}, "conv-abcdef", false, nil,
		func(machine string) ([]proto.Session, error) {
			if machine == "m2" {
				return []proto.Session{second}, nil
			}
			return []proto.Session{row}, nil
		},
		func(string) []proto.Session { return nil },
		canon, dedupe)
	if err == nil || !strings.Contains(err.Error(), "is the start of") {
		t.Fatalf("ambiguous machines error = %v, want ambiguity", err)
	}

	// Exact match on a later machine beats an earlier machine's prefix matches.
	prefix := proto.Session{SessionID: "conv-abcdef12-old", Assistant: true, MachineID: "m1"}
	exact := proto.Session{SessionID: "conv-abcdef12", Assistant: true, MachineID: "m2"}
	got, err = Lookup([]string{"m1", "m2"}, "conv-abcdef12", false, nil,
		func(machine string) ([]proto.Session, error) {
			if machine == "m2" {
				return []proto.Session{exact}, nil
			}
			return []proto.Session{prefix}, nil
		},
		func(string) []proto.Session { return nil },
		canon, dedupe)
	if err != nil || got.SessionID != "conv-abcdef12" || got.MachineID != "m2" {
		t.Fatalf("exact-beats-prefix Lookup = %+v, %v", got, err)
	}

	// Registrations are a fallback only when no listed row matched, and allow filters them too.
	registered := proto.Session{SessionID: "conv-abcdef12", Assistant: true, MachineID: "m3"}
	got, err = Lookup([]string{"m1"}, "conv-abcdef12", true,
		func(c proto.Session) bool { return c.MachineID != "m3" },
		func(string) ([]proto.Session, error) { return nil, nil },
		func(id string) []proto.Session {
			if id == "conv-abcdef12" {
				return []proto.Session{registered}
			}
			return nil
		},
		canon, dedupe)
	if err == nil || !strings.Contains(err.Error(), "no conversation") {
		t.Fatalf("filtered registration Lookup = %+v, %v; want not found", got, err)
	}
	got, err = Lookup([]string{"m1"}, "conv-abcdef12", true, nil,
		func(string) ([]proto.Session, error) { return nil, nil },
		func(id string) []proto.Session {
			if id == "conv-abcdef12" || id == "agy-conv-abcdef12" {
				return []proto.Session{registered}
			}
			return nil
		},
		canon, dedupe)
	if err != nil || got.SessionID != "conv-abcdef12" || got.MachineID != "m3" {
		t.Fatalf("registration fallback Lookup = %+v, %v", got, err)
	}

	// The first machine's list error surfaces only when nothing else answered.
	sentinel := errors.New("list failed")
	_, err = Lookup([]string{"m1"}, "conv-abcdef12", false, nil,
		func(string) ([]proto.Session, error) { return nil, sentinel },
		func(string) []proto.Session { return nil },
		canon, dedupe)
	if !errors.Is(err, sentinel) {
		t.Fatalf("first list error = %v, want %v", err, sentinel)
	}
	_, err = Lookup([]string{"m1", "m2"}, "conv-abcdef12", false, nil,
		func(machine string) ([]proto.Session, error) {
			if machine == "m1" {
				return nil, sentinel
			}
			return nil, errors.New("second list failed")
		},
		func(string) []proto.Session { return nil },
		canon, dedupe)
	if !errors.Is(err, sentinel) {
		t.Fatalf("first list error with a failing second machine = %v, want %v", err, sentinel)
	}
	_, err = Lookup([]string{"m1", "m2"}, "conv-abcdef12", false, nil,
		func(machine string) ([]proto.Session, error) {
			if machine == "m2" {
				return nil, errors.New("second list failed")
			}
			return nil, nil
		},
		func(string) []proto.Session { return nil },
		canon, dedupe)
	if err == nil || !strings.Contains(err.Error(), "no conversation") {
		t.Fatalf("second list error = %v, want generic not found", err)
	}
	_ = ctx
}
