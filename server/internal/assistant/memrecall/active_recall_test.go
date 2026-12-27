package memrecall

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

type fakeActiveCaller struct {
	mu      sync.Mutex
	calls   []wire.MemoryRecallParams
	budgets []time.Duration
	fn      func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error)
}

func (f *fakeActiveCaller) MemoryRecall(ctx context.Context, provider string, params wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, params)
	if dl, ok := ctx.Deadline(); ok {
		f.budgets = append(f.budgets, time.Until(dl))
	}
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, provider, params)
	}
	return wire.MemoryRecallResult{}, nil
}

func (f *fakeActiveCaller) snapshot() []wire.MemoryRecallParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]wire.MemoryRecallParams(nil), f.calls...)
}

func TestActiveRecallEnabledKillSwitch(t *testing.T) {
	env := func(pairs ...string) func(string) string {
		m := map[string]string{}
		for i := 0; i+1 < len(pairs); i += 2 {
			m[pairs[i]] = pairs[i+1]
		}
		return func(k string) string { return m[k] }
	}
	cases := []struct {
		name   string
		getenv func(string) string
		want   bool
	}{
		{"nil getenv fails closed", nil, false},
		{"both unset follows master off", env(), false},
		{"unset active follows master on", env(EnvMemoryRecall, "1"), true},
		{"blank active follows master on", env(EnvMemoryRecall, "true", EnvMemoryActiveRecall, "   "), true},
		{"unset active follows master off", env(EnvMemoryRecall, "0"), false},
		{"explicit active 1 overrides master off", env(EnvMemoryRecall, "0", EnvMemoryActiveRecall, "1"), true},
		{"explicit active true overrides master unset", env(EnvMemoryActiveRecall, "true"), true},
		{"explicit active 0 kill-switches master on", env(EnvMemoryRecall, "1", EnvMemoryActiveRecall, "0"), false},
		{"explicit active false kill-switches master on", env(EnvMemoryRecall, "true", EnvMemoryActiveRecall, "false"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ActiveRecallEnabled(tc.getenv); got != tc.want {
				t.Fatalf("ActiveRecallEnabled = %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("disabled input short-circuits with recall_unsupported and zero RPC", func(t *testing.T) {
		caller := &fakeActiveCaller{}
		own := NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
		out := ExecuteActiveRecall(t.Context(), caller, NewTurnRecallLedger(16), NewActiveRecallInput(false, "sess-off", "deploy rule", own), nil, nil)
		if out.Called() || len(out.Items()) != 0 || out.Omitted() != ActiveRecallOmittedUnsupported || len(caller.snapshot()) != 0 {
			t.Fatalf("disabled outcome = %+v calls=%d", out, len(caller.snapshot()))
		}
	})
}

type fakeProviderActiveCaller struct {
	fakeActiveCaller
	extID string
}

func (f *fakeProviderActiveCaller) MemoryRecallWithProvider(ctx context.Context, provider string, params wire.MemoryRecallParams) (wire.MemoryRecallResult, string, error) {
	res, err := f.MemoryRecall(ctx, provider, params)
	if err != nil {
		return wire.MemoryRecallResult{}, "", err
	}
	return res, f.extID, nil
}

func TestExecuteActiveRecallProviderExtensionID(t *testing.T) {
	caller := &fakeProviderActiveCaller{
		extID: "verified-ext-id",
		fakeActiveCaller: fakeActiveCaller{
			fn: func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: "p-1", Text: "provider verified rule", Status: wire.MemoryRecallItemStatusActive},
					},
				}, nil
			},
		},
	}
	own := NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
	out := ExecuteActiveRecall(t.Context(), caller, NewTurnRecallLedger(16), NewActiveRecallInput(true, "sess-prov", "rule", own), nil, nil)
	if !out.Called() || out.Extension() != "verified-ext-id" || len(out.Items()) != 1 {
		t.Fatalf("outcome = items=%v ext=%q called=%v", out.Items(), out.Extension(), out.Called())
	}
}

func TestExecuteActiveRecallContractAndLimits(t *testing.T) {
	t.Run("whitespace query skips RPC", func(t *testing.T) {
		caller := &fakeActiveCaller{}
		own := NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
		out := ExecuteActiveRecall(t.Context(), caller, NewTurnRecallLedger(16), NewActiveRecallInput(true, "sess-empty", "   \t\n ", own), nil, nil)
		if out.Called() || len(out.Items()) != 0 || out.Omitted() != "" || len(caller.snapshot()) != 0 {
			t.Fatalf("unexpected outcome for blank query: %+v calls=%d", out, len(caller.snapshot()))
		}
	})

	t.Run("truncates query to 1024 UTF-8 bytes and passes turn_open max_bytes 1400 relaxed timeout", func(t *testing.T) {
		caller := &fakeActiveCaller{
			fn: func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: "item-1", Text: "rule one", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
						{ID: "item-2", Text: "rule two", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
						{ID: "item-3", Text: "rule three", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
						{ID: "item-4", Text: "rule four exceeds max 3", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
					},
				}, nil
			},
		}
		// Build a multi-byte UTF-8 string exceeding 1024 bytes with leading/trailing spaces.
		longQuery := "  " + strings.Repeat("αβγ ", 300) + "  "
		own := NewSpaceOwnership("eng-space", "work").WithOwnerPersonal(true).WithSpaceKnown(true)
		in := NewActiveRecallInput(true, "sess-main", longQuery, own).
			WithProjects(MergeRecallProjects([]string{"proj-a", "proj-b"}, "  Proj-C  "))
		out := ExecuteActiveRecall(t.Context(), caller, NewTurnRecallLedger(16), in, nil, nil)
		if !out.Called() || out.Omitted() != "" {
			t.Fatalf("unexpected outcome: called=%v omitted=%q", out.Called(), out.Omitted())
		}
		calls := caller.snapshot()
		if len(calls) != 1 {
			t.Fatalf("calls = %d, want 1", len(calls))
		}
		got := calls[0]
		if got.Trigger != wire.MemoryRecallTriggerTurnOpen {
			t.Fatalf("trigger = %q, want %q", got.Trigger, wire.MemoryRecallTriggerTurnOpen)
		}
		if got.MaxBytes != 1400 {
			t.Fatalf("max_bytes = %d, want 1400", got.MaxBytes)
		}
		if got.BudgetMs < 1500 || got.BudgetMs > 2000 {
			t.Fatalf("budget_ms = %d, want in [1500, 2000]", got.BudgetMs)
		}
		if len(caller.budgets) != 1 || caller.budgets[0] < 1400*time.Millisecond {
			t.Fatalf("callCtx timeout = %v, want relaxed >= 1.5s", caller.budgets)
		}
		if len(got.Query) > 1024 || !utf8.ValidString(got.Query) || strings.HasPrefix(got.Query, " ") {
			t.Fatalf("query len=%d valid=%v", len(got.Query), utf8.ValidString(got.Query))
		}
		if !slices.Equal(got.Projects, []string{"proj-a", "proj-b", "proj-c"}) {
			t.Fatalf("projects = %v, want [proj-a proj-b proj-c]", got.Projects)
		}
		if len(out.Items()) != 3 {
			t.Fatalf("items = %d, want cap 3", len(out.Items()))
		}
	})

	t.Run("enforces 1400 byte cap while packing smaller following items", func(t *testing.T) {
		caller := &fakeActiveCaller{
			fn: func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: "big-1", Text: strings.Repeat("a", 900), Status: wire.MemoryRecallItemStatusActive},
						{ID: "too-big", Text: strings.Repeat("b", 600), Status: wire.MemoryRecallItemStatusActive},
						{ID: "fits-2", Text: strings.Repeat("c", 400), Status: wire.MemoryRecallItemStatusActive},
					},
				}, nil
			},
		}
		own := NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
		out := ExecuteActiveRecall(t.Context(), caller, NewTurnRecallLedger(16), NewActiveRecallInput(true, "sess-cap", "deploy", own), nil, nil)
		items := out.Items()
		if len(items) != 2 || items[0].ID() != "big-1" || items[1].ID() != "fits-2" {
			t.Fatalf("byte-capped items = %+v, want [big-1, fits-2]", items)
		}
	})
}

func TestMergeRecallProjectsOrderAndDedup(t *testing.T) {
	got := MergeRecallProjects([]string{" Scope:Project:Alpha ", "beta", "global", "alpha", ""}, "  PROJECT:Beta ")
	if !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Fatalf("merged = %v, want [alpha beta]", got)
	}
	got2 := MergeRecallProjects([]string{"alpha", "beta"}, "Gamma")
	if !slices.Equal(got2, []string{"alpha", "beta", "gamma"}) {
		t.Fatalf("merged = %v, want [alpha beta gamma]", got2)
	}
	many := make([]string, 0, 20)
	for i := range 20 {
		many = append(many, fmt.Sprintf("proj-%02d", i))
	}
	capped := MergeRecallProjects(many, "proj-extra")
	if len(capped) != ActiveRecallProjectsMost || capped[0] != "proj-00" || capped[15] != "proj-15" {
		t.Fatalf("capped projects = len %d (%v), want 16 items proj-00..proj-15", len(capped), capped)
	}
}

func TestExecuteActiveRecallFailureReasonCodes(t *testing.T) {
	own := NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
	in := NewActiveRecallInput(true, "sess-fail", "release checklist", own)

	t.Run("nil caller returns recall_unsupported", func(t *testing.T) {
		out := ExecuteActiveRecall(t.Context(), nil, NewTurnRecallLedger(16), in, nil, nil)
		if len(out.Items()) != 0 || out.Omitted() != ActiveRecallOmittedUnsupported {
			t.Fatalf("got items=%v omitted=%q", out.Items(), out.Omitted())
		}
	})

	t.Run("unsupported error returns recall_unsupported", func(t *testing.T) {
		errUndeclared := errors.New("method undeclared")
		caller := &fakeActiveCaller{
			fn: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{}, errUndeclared
			},
		}
		out := ExecuteActiveRecall(t.Context(), caller, NewTurnRecallLedger(16), in, func(err error) bool {
			return errors.Is(err, errUndeclared)
		}, nil)
		if len(out.Items()) != 0 || out.Omitted() != ActiveRecallOmittedUnsupported {
			t.Fatalf("got items=%v omitted=%q", out.Items(), out.Omitted())
		}
	})

	t.Run("slow RPC returns recall_timeout", func(t *testing.T) {
		caller := &fakeActiveCaller{
			fn: func(ctx context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				<-ctx.Done()
				return wire.MemoryRecallResult{}, ctx.Err()
			},
		}
		out := ExecuteActiveRecall(t.Context(), caller, NewTurnRecallLedger(16), in.WithTimeout(25*time.Millisecond), nil, nil)
		if len(out.Items()) != 0 || out.Omitted() != ActiveRecallOmittedTimeout {
			t.Fatalf("got items=%v omitted=%q", out.Items(), out.Omitted())
		}
	})

	t.Run("generic error returns recall_error", func(t *testing.T) {
		caller := &fakeActiveCaller{
			fn: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{}, errors.New("backend unavailable")
			},
		}
		out := ExecuteActiveRecall(t.Context(), caller, NewTurnRecallLedger(16), in, nil, nil)
		if len(out.Items()) != 0 || out.Omitted() != ActiveRecallOmittedError {
			t.Fatalf("got items=%v omitted=%q", out.Items(), out.Omitted())
		}
	})
}

func TestTurnRecallLedgerBidirectionalDedup(t *testing.T) {
	ledger := NewTurnRecallLedger(16)
	session := "sess-bidir"

	// Seed turn-open Context() delivered entries (with memory-extension: prefix)
	// plus unified recall injected IDs (with one overlap).
	seed := NewTurnDedup()
	seed.Add("memory-extension:stand-1", "standing note alpha")
	seed.Add("memory-extension:overlap-1", "overlap note")
	ledger.BeginTurn(session, seed)
	ledger.CommitUnifiedRecall(session, []wire.MemoryRecallItemID{"uni-1", "overlap-1", "memory-extension:prefixed-uni"})

	// Pre-call: ExcludeIds prioritizes current-turn slot.delivered, then fills from
	// unified.injectedOrder in reverse (most-recent-first) order with prefix stripped.
	gotExcludes := ledger.ActiveRecallExcludeIDs(session)
	wantExcludes := []wire.MemoryRecallItemID{"overlap-1", "stand-1", "prefixed-uni", "uni-1"}
	if !slices.Equal(gotExcludes, wantExcludes) {
		t.Fatalf("ActiveRecallExcludeIDs = %v, want %v", gotExcludes, wantExcludes)
	}

	// Extension ignores ExcludeIds and echoes prior items (including prefixed unified ID) + duplicate normalized text + fresh item.
	caller := &fakeActiveCaller{
		fn: func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			return wire.MemoryRecallResult{
				Items: []wire.MemoryRecallItem{
					{ID: "stand-1", Text: "different text same id", Status: wire.MemoryRecallItemStatusActive},
					{ID: "uni-1", Text: "unified echo", Status: wire.MemoryRecallItemStatusActive},
					{ID: "prefixed-uni", Text: "prefixed unified echo", Status: wire.MemoryRecallItemStatusActive},
					{ID: "new-dup-text", Text: "  STANDING   NOTE alpha  ", Status: wire.MemoryRecallItemStatusActive},
					{ID: "active-1", Text: "Fresh active rule", Status: wire.MemoryRecallItemStatusActive},
					{ID: "active-2", Text: "fresh active rule", Status: wire.MemoryRecallItemStatusActive}, // same norm text in response
				},
			}, nil
		},
	}
	own := NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
	out := ExecuteActiveRecall(t.Context(), caller, ledger, NewActiveRecallInput(true, wire.MemoryBriefSessionID(session), "rules", own), nil, nil)
	if len(out.Items()) != 1 || out.Items()[0].ID() != "active-1" {
		t.Fatalf("accepted = %+v, want only active-1", out.Items())
	}
	// Verify ExcludeIds were sent to RPC.
	if calls := caller.snapshot(); len(calls) != 1 || !slices.Equal(calls[0].ExcludeIds, wantExcludes) {
		t.Fatalf("sent ExcludeIds = %v, want %v", calls[0].ExcludeIds, wantExcludes)
	}

	// Dual-write check 1: legacy SelectAndCommit sees both raw/prefixed ID and norm(line).
	var seenRaw, seenPrefixed, seenNorm bool
	ledger.SelectAndCommit(session, func(delivered func(id, normText string) bool, _ func(id, normText string)) {
		seenRaw = delivered("active-1", "")
		seenPrefixed = delivered("memory-extension:active-1", "")
		seenNorm = delivered("", "fresh active rule")
	})
	if !seenRaw || !seenPrefixed || !seenNorm {
		t.Fatalf("dual-write to slot.delivered/normTexts missing: raw=%v prefixed=%v norm=%v", seenRaw, seenPrefixed, seenNorm)
	}

	// Dual-write check 2: subsequent unified recall receives active-1 in ExcludeIds.
	trigger, unifiedExcludes := ledger.PlanUnifiedRecall(session)
	if trigger != wire.MemoryRecallTriggerPhaseShift || !slices.Contains(unifiedExcludes, wire.MemoryRecallItemID("active-1")) {
		t.Fatalf("PlanUnifiedRecall = (%q, %v), want phase_shift containing active-1", trigger, unifiedExcludes)
	}

	// Dual-write check 3: unopened session does not prematurely flip unified.opened.
	unopened := "sess-unopened"
	out2 := ExecuteActiveRecall(t.Context(), caller, ledger, NewActiveRecallInput(true, wire.MemoryBriefSessionID(unopened), "rules", own), nil, nil)
	if len(out2.Items()) == 0 {
		t.Fatalf("expected items on unopened session")
	}
	trigUnopened, exclUnopened := ledger.PlanUnifiedRecall(unopened)
	if trigUnopened != wire.MemoryRecallTriggerTurnOpen || !slices.Contains(exclUnopened, wire.MemoryRecallItemID("stand-1")) {
		t.Fatalf("unopened PlanUnifiedRecall = (%q, %v), want turn_open with recorded IDs", trigUnopened, exclUnopened)
	}
}

func TestActiveRecallExcludeIDsBoundedTo64(t *testing.T) {
	t.Run("prioritizes current-turn delivered and fills remaining from injectedOrder newest-first", func(t *testing.T) {
		ledger := NewTurnRecallLedger(16)
		session := "sess-many"
		seed := NewTurnDedup()
		for i := range 50 {
			seed.Add(fmt.Sprintf("memory-extension:del-%02d", i), "")
		}
		ledger.BeginTurn(session, seed)
		var unified []wire.MemoryRecallItemID
		for i := range 40 {
			unified = append(unified, wire.MemoryRecallItemID(fmt.Sprintf("uni-%02d", i)))
		}
		ledger.CommitUnifiedRecall(session, unified)

		got := ledger.ActiveRecallExcludeIDs(session)
		if len(got) != maxUnifiedSessionIDs {
			t.Fatalf("ExcludeIds len = %d, want cap %d", len(got), maxUnifiedSessionIDs)
		}
		for i := range 50 {
			want := wire.MemoryRecallItemID(fmt.Sprintf("del-%02d", i))
			if got[i] != want {
				t.Fatalf("got[%d] = %q, want current-turn delivered %q", i, got[i], want)
			}
		}
		for i := range 14 {
			want := wire.MemoryRecallItemID(fmt.Sprintf("uni-%02d", 39-i))
			if got[50+i] != want {
				t.Fatalf("got[%d] = %q, want newest unified %q", 50+i, got[50+i], want)
			}
		}
		if slices.Contains(got, wire.MemoryRecallItemID("uni-00")) || slices.Contains(got, wire.MemoryRecallItemID("uni-25")) {
			t.Fatalf("stale unified IDs were not evicted: %v", got)
		}
	})

	t.Run("full 64-entry history never evicts current-turn delivered entries", func(t *testing.T) {
		ledger := NewTurnRecallLedger(16)
		session := "sess-full-history"
		var unified []wire.MemoryRecallItemID
		for i := range maxUnifiedSessionIDs {
			unified = append(unified, wire.MemoryRecallItemID(fmt.Sprintf("hist-%02d", i)))
		}
		ledger.CommitUnifiedRecall(session, unified)
		seed := NewTurnDedup()
		seed.Add("memory-extension:turn-a", "")
		seed.Add("memory-extension:turn-b", "")
		seed.Add("memory-extension:turn-c", "")
		ledger.BeginTurn(session, seed)

		got := ledger.ActiveRecallExcludeIDs(session)
		if len(got) != maxUnifiedSessionIDs {
			t.Fatalf("len = %d, want %d", len(got), maxUnifiedSessionIDs)
		}
		if !slices.Equal(got[:3], []wire.MemoryRecallItemID{"turn-a", "turn-b", "turn-c"}) {
			t.Fatalf("head = %v, want current-turn delivered first", got[:3])
		}
		if got[3] != "hist-63" || got[63] != "hist-03" {
			t.Fatalf("tail bounds = (%q, %q), want (hist-63, hist-03)", got[3], got[63])
		}
	})
}

func TestExecuteActiveRecallConcurrentZeroDuplicates(t *testing.T) {
	ledger := NewTurnRecallLedger(16)
	session := "sess-race"
	ledger.BeginTurn(session, nil)
	caller := &fakeActiveCaller{
		fn: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			return wire.MemoryRecallResult{
				Items: []wire.MemoryRecallItem{
					{ID: "r1", Text: "shared rule one", Status: wire.MemoryRecallItemStatusActive},
					{ID: "r2", Text: "shared rule two", Status: wire.MemoryRecallItemStatusActive},
				},
			}, nil
		},
	}
	own := NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")

	var wg sync.WaitGroup
	var mu sync.Mutex
	counts := map[string]int{}
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out := ExecuteActiveRecall(t.Context(), caller, ledger, NewActiveRecallInput(true, wire.MemoryBriefSessionID(session), "shared rule", own), nil, nil)
			mu.Lock()
			for _, it := range out.Items() {
				counts[it.ID()]++
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if counts["r1"] != 1 || counts["r2"] != 1 {
		t.Fatalf("concurrent delivery counts = %v, want each delivered exactly once", counts)
	}
}

func TestExecuteActiveRecallVisibilityZeroRelaxation(t *testing.T) {
	mixedItems := wire.MemoryRecallResult{
		Items: []wire.MemoryRecallItem{
			{ID: "h1", Text: "health domain", Domain: wire.MemoryBriefDomainHealth, Status: wire.MemoryRecallItemStatusActive},
			{ID: "h2", Text: "health origin", OriginSpace: "health", Status: wire.MemoryRecallItemStatusActive},
			{ID: "h3", Text: "health subject", Domain: wire.MemoryBriefDomainGeneral, Subjects: []string{"Track:Health"}, Status: wire.MemoryRecallItemStatusActive},
			{ID: "l1", Text: "life item", Domain: wire.MemoryBriefDomainLife, Status: wire.MemoryRecallItemStatusActive},
			{ID: "p1", Text: "private subkind", SubKind: "private_note", Status: wire.MemoryRecallItemStatusActive},
			{ID: "p2", Text: "private origin", Domain: wire.MemoryBriefDomainGeneral, OriginSpace: "private", Status: wire.MemoryRecallItemStatusActive},
			{ID: "p3", Text: "life subject", Domain: wire.MemoryBriefDomainGeneral, Subjects: []string{"track:life"}, Status: wire.MemoryRecallItemStatusActive},
			{ID: "w1", Text: "work item", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive},
			{ID: "g1", Text: "general item", Domain: wire.MemoryBriefDomainGeneral, Status: wire.MemoryRecallItemStatusActive},
		},
	}

	makeCaller := func() *fakeActiveCaller {
		return &fakeActiveCaller{
			fn: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return mixedItems, nil
			},
		}
	}

	mainOwn := NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
	lifeOwn := NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true)
	workOwn := NewSpaceOwnership("ops", "work").WithOwnerPersonal(true).WithSpaceKnown(true)
	healthOwn := NewSpaceOwnership("health", "health").WithOwnerPersonal(true).WithSpaceKnown(true)

	t.Run("health space and owner health domain allowed while life and work cannot widen to health", func(t *testing.T) {
		// Owner health space reads health and blocks life.
		callerHealth := makeCaller()
		outHealth := ExecuteActiveRecall(t.Context(), callerHealth, NewTurnRecallLedger(16), NewActiveRecallInput(true, "s-health-space", "labs", healthOwn), nil, nil)
		hCalls := callerHealth.snapshot()
		if len(hCalls) != 1 || hCalls[0].CallerScene != wire.MemoryCallerSceneOwnerPrivateSpace || hCalls[0].Domain != wire.MemoryBriefDomainHealth || !hCalls[0].IsOwnerPrivateSpace {
			t.Fatalf("health space params = %+v", hCalls)
		}
		for _, it := range outHealth.Items() {
			if it.ID() == "l1" || it.ID() == "p1" || it.ID() == "p2" || it.ID() == "p3" {
				t.Fatalf("life item leaked into health space: %+v", it)
			}
		}
		if len(outHealth.Items()) == 0 || outHealth.Items()[0].ID() != "h1" {
			t.Fatalf("health space items = %+v, want h1 included", outHealth.Items())
		}

		// Owner main explicitly asking health reads health and drops life.
		callerMainHealth := makeCaller()
		outMainHealth := ExecuteActiveRecall(t.Context(), callerMainHealth, NewTurnRecallLedger(16), NewActiveRecallInput(true, "s-main-health", "labs", mainOwn).WithDomain("health"), nil, nil)
		mhCalls := callerMainHealth.snapshot()
		if len(mhCalls) != 1 || mhCalls[0].CallerScene != wire.MemoryCallerSceneOwnerMain || mhCalls[0].Domain != wire.MemoryBriefDomainHealth || !mhCalls[0].IsOwnerPrivateSpace {
			t.Fatalf("main+health params = %+v", mhCalls)
		}
		for _, it := range outMainHealth.Items() {
			if it.ID() == "l1" || it.ID() == "p1" || it.ID() == "p2" || it.ID() == "p3" {
				t.Fatalf("life item leaked into main+health query: %+v", it)
			}
		}
		if len(outMainHealth.Items()) == 0 || outMainHealth.Items()[0].ID() != "h1" {
			t.Fatalf("main+health items = %+v, want h1 included", outMainHealth.Items())
		}

		// Life space and work space asking health stay blocked before RPC.
		for _, tc := range []struct {
			name string
			own  SpaceOwnership
			dom  string
		}{
			{"life asking health", lifeOwn, "health"},
			{"work asking health", workOwn, "health"},
		} {
			caller := makeCaller()
			out := ExecuteActiveRecall(t.Context(), caller, NewTurnRecallLedger(16), NewActiveRecallInput(true, wire.MemoryBriefSessionID("s-"+tc.name), "labs", tc.own).WithDomain(tc.dom), nil, nil)
			if len(out.Items()) != 0 || len(caller.snapshot()) != 0 {
				t.Fatalf("%s: got items=%v calls=%d, want 0", tc.name, out.Items(), len(caller.snapshot()))
			}
		}
	})

	t.Run("work space blocks life and private items and refuses domain widening to life", func(t *testing.T) {
		// Work space trying to widen to life -> blocked before RPC.
		callerWiden := makeCaller()
		outWiden := ExecuteActiveRecall(t.Context(), callerWiden, NewTurnRecallLedger(16), NewActiveRecallInput(true, "s-widen", "notes", workOwn).WithDomain("life"), nil, nil)
		if len(outWiden.Items()) != 0 || len(callerWiden.snapshot()) != 0 {
			t.Fatalf("work widening to life must not call RPC: items=%v calls=%d", outWiden.Items(), len(callerWiden.snapshot()))
		}

		// Work space normal active query -> open, IsOwnerPrivateSpace=false, drops health/life/private/track:health.
		callerWork := makeCaller()
		outWork := ExecuteActiveRecall(t.Context(), callerWork, NewTurnRecallLedger(16), NewActiveRecallInput(true, "s-work", "notes", workOwn), nil, nil)
		calls := callerWork.snapshot()
		if len(calls) != 1 || calls[0].IsOwnerPrivateSpace || calls[0].Domain != wire.MemoryBriefDomainWork {
			t.Fatalf("work params = %+v", calls)
		}
		var ids []string
		for _, it := range outWork.Items() {
			ids = append(ids, it.ID())
		}
		if !slices.Equal(ids, []string{"w1", "g1"}) {
			t.Fatalf("work items = %v, want [w1 g1]", ids)
		}
	})

	t.Run("owner private space allows life and private origin but always drops health and track:health", func(t *testing.T) {
		caller := makeCaller()
		out := ExecuteActiveRecall(t.Context(), caller, NewTurnRecallLedger(16), NewActiveRecallInput(true, "s-life", "notes", lifeOwn), nil, nil)
		calls := caller.snapshot()
		if len(calls) != 1 || !calls[0].IsOwnerPrivateSpace || calls[0].Domain != wire.MemoryBriefDomainLife {
			t.Fatalf("life params = %+v", calls)
		}
		for _, it := range out.Items() {
			if it.ID() == "h1" || it.ID() == "h2" || it.ID() == "h3" {
				t.Fatalf("health item leaked into private space: %+v", it)
			}
		}
		if len(out.Items()) == 0 || out.Items()[0].ID() != "l1" {
			t.Fatalf("life items = %+v, want l1 included", out.Items())
		}
		// Verify OriginSpace=private is allowed in private space while track:health is still dropped.
		callerPriv := &fakeActiveCaller{
			fn: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: "h3", Text: "health subject", Domain: wire.MemoryBriefDomainGeneral, Subjects: []string{"track:health"}, Status: wire.MemoryRecallItemStatusActive},
						{ID: "p2", Text: "private origin", Domain: wire.MemoryBriefDomainGeneral, OriginSpace: "private", Status: wire.MemoryRecallItemStatusActive},
					},
				}, nil
			},
		}
		outPriv := ExecuteActiveRecall(t.Context(), callerPriv, NewTurnRecallLedger(16), NewActiveRecallInput(true, "s-life-priv", "notes", lifeOwn), nil, nil)
		if len(outPriv.Items()) != 1 || outPriv.Items()[0].ID() != "p2" {
			t.Fatalf("private-space defense-in-depth items = %+v, want only [p2]", outPriv.Items())
		}
	})

	t.Run("domain only narrows never widens", func(t *testing.T) {
		// Main narrowing to work -> IsOwnerPrivateSpace=false, drops life/private/health.
		callerMainWork := makeCaller()
		outMainWork := ExecuteActiveRecall(t.Context(), callerMainWork, NewTurnRecallLedger(16), NewActiveRecallInput(true, "s-mw", "notes", mainOwn).WithDomain("work"), nil, nil)
		calls := callerMainWork.snapshot()
		if len(calls) != 1 || calls[0].IsOwnerPrivateSpace || calls[0].Domain != wire.MemoryBriefDomainWork {
			t.Fatalf("main+work params = %+v", calls)
		}
		var mwIDs []string
		for _, it := range outMainWork.Items() {
			mwIDs = append(mwIDs, it.ID())
		}
		if !slices.Equal(mwIDs, []string{"w1", "g1"}) {
			t.Fatalf("main+work items = %v, want [w1 g1]", mwIDs)
		}

		// Work narrowing to general -> drops work, life, private, health; keeps only general.
		callerWorkGen := makeCaller()
		outWorkGen := ExecuteActiveRecall(t.Context(), callerWorkGen, NewTurnRecallLedger(16), NewActiveRecallInput(true, "s-wg", "notes", workOwn).WithDomain("general"), nil, nil)
		var wgIDs []string
		for _, it := range outWorkGen.Items() {
			wgIDs = append(wgIDs, it.ID())
		}
		if !slices.Equal(wgIDs, []string{"g1"}) {
			t.Fatalf("work+general items = %v, want [g1]", wgIDs)
		}

		// Life space asking work -> disjoint, blocked before RPC.
		callerLifeWork := makeCaller()
		outLifeWork := ExecuteActiveRecall(t.Context(), callerLifeWork, NewTurnRecallLedger(16), NewActiveRecallInput(true, "s-lw", "notes", lifeOwn).WithDomain("work"), nil, nil)
		if len(outLifeWork.Items()) != 0 || len(callerLifeWork.snapshot()) != 0 {
			t.Fatalf("life+work must not call RPC: items=%v calls=%d", outLifeWork.Items(), len(callerLifeWork.snapshot()))
		}

		// Life space narrowing to general -> keeps only general, drops life/private/health/work.
		callerLifeGen := makeCaller()
		outLifeGen := ExecuteActiveRecall(t.Context(), callerLifeGen, NewTurnRecallLedger(16), NewActiveRecallInput(true, "s-lg", "notes", lifeOwn).WithDomain("general"), nil, nil)
		var lgIDs []string
		for _, it := range outLifeGen.Items() {
			lgIDs = append(lgIDs, it.ID())
		}
		if !slices.Equal(lgIDs, []string{"g1"}) {
			t.Fatalf("life+general items = %v, want [g1]", lgIDs)
		}
	})

	t.Run("guest visitor and outward blocked", func(t *testing.T) {
		for _, own := range []SpaceOwnership{
			mainOwn.WithGuest(true),
			mainOwn.WithVisitor(true),
			mainOwn.WithOutward(true),
			mainOwn.WithOwnerPersonal(false),
		} {
			caller := makeCaller()
			out := ExecuteActiveRecall(t.Context(), caller, NewTurnRecallLedger(16), NewActiveRecallInput(true, "s-deny", "notes", own), nil, nil)
			if len(out.Items()) != 0 || len(caller.snapshot()) != 0 {
				t.Fatalf("blocked ownership called RPC: %+v", own)
			}
		}
	})
}
