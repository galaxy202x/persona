package memrecall_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
)

func TestExecuteToolErrorRecallCapsDedupAndFailOpen(t *testing.T) {
	ownerPrivate := memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true)
	workOwn := memrecall.NewSpaceOwnership("team-a", "work").WithOwnerPersonal(true).WithSpaceKnown(true)

	t.Run("disabled switch makes zero calls", func(t *testing.T) {
		caller := &fakeRecallCaller{}
		in := memrecall.NewToolErrorInput(false, "sess-1", "cli:git", "fatal_not_a_git_repository", ownerPrivate)
		reply := memrecall.ExecuteToolErrorRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), in)
		if reply.Antidote != "" || len(caller.snapshot()) != 0 {
			t.Fatalf("disabled switch produced reply=%+v calls=%d", reply, len(caller.snapshot()))
		}
	})

	t.Run("single <=256B antidote deduplicated per session and item", func(t *testing.T) {
		longHint := "Pass -C <repo-root> before git status. " + strings.Repeat("detail ", 50)
		caller := &fakeRecallCaller{
			handle: func(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				if p.Trigger != wire.MemoryRecallTriggerToolError || p.MaxBytes != memrecall.ToolErrorAntidoteMaxBytes {
					t.Fatalf("unexpected tool_error params: %+v", p)
				}
				return wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: "pitfall-git-1", Text: "ignored when do_instead present", DoInstead: longHint, Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork, Kind: wire.MemoryRecallKindToolPitfall},
						{ID: "pitfall-git-2", Text: "second item must not be attached", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork, Kind: wire.MemoryRecallKindToolPitfall},
					},
					TotalBytes: 256,
				}, nil
			},
		}
		ledger := memrecall.NewTurnRecallLedger(8)
		in := memrecall.NewToolErrorInput(true, "sess-err", "cli:git", "fatal_not_a_git_repository", workOwn)
		first := memrecall.ExecuteToolErrorRecall(t.Context(), caller, ledger, in)
		if first.ItemID != "pitfall-git-1" || first.Antidote == "" || len(first.Antidote) > memrecall.ToolErrorAntidoteMaxBytes {
			t.Fatalf("first reply invalid: id=%q len=%d text=%q", first.ItemID, len(first.Antidote), first.Antidote)
		}
		caller.handle = func(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			if len(p.ExcludeIds) != 1 || p.ExcludeIds[0] != "pitfall-git-1" {
				t.Fatalf("exclude_ids missing prior item: %+v", p.ExcludeIds)
			}
			return wire.MemoryRecallResult{
				Items: []wire.MemoryRecallItem{
					{ID: "pitfall-git-1", DoInstead: "Pass -C <repo-root>.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork, Kind: wire.MemoryRecallKindToolPitfall},
				},
				TotalBytes: 32,
			}, nil
		}
		second := memrecall.ExecuteToolErrorRecall(t.Context(), caller, ledger, in)
		if second.Antidote != "" {
			t.Fatalf("duplicate (session, item) was not suppressed: %+v", second)
		}

		// A fresh session still receives the antidote once with empty exclude_ids.
		caller.handle = func(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			if len(p.ExcludeIds) != 0 {
				t.Fatalf("fresh session should not carry prior session exclude_ids: %+v", p.ExcludeIds)
			}
			return wire.MemoryRecallResult{
				Items: []wire.MemoryRecallItem{
					{ID: "pitfall-git-1", DoInstead: "Pass -C <repo-root>.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork, Kind: wire.MemoryRecallKindToolPitfall},
				},
				TotalBytes: 32,
			}, nil
		}
		otherIn := memrecall.NewToolErrorInput(true, "sess-other", "cli:git", "fatal_not_a_git_repository", workOwn)
		other := memrecall.ExecuteToolErrorRecall(t.Context(), caller, ledger, otherIn)
		if other.ItemID != "pitfall-git-1" || other.Antidote == "" {
			t.Fatalf("other session should still receive antidote: %+v", other)
		}
	})

	t.Run("workspace and project direction send explicit work domain and unknown space keeps private false", func(t *testing.T) {
		cases := []struct {
			name        string
			own         memrecall.SpaceOwnership
			projects    []string
			wantDomain  wire.MemoryBriefDomain
			wantPrivate bool
		}{
			{
				name:        "named workspace empty domain",
				own:         memrecall.NewSpaceOwnership("team-ops", "").WithOwnerPersonal(true).WithSpaceKnown(true),
				wantDomain:  wire.MemoryBriefDomainWork,
				wantPrivate: false,
			},
			{
				name:        "owner direction leader",
				own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("leader"),
				projects:    []string{"platform-core"},
				wantDomain:  wire.MemoryBriefDomainGeneral,
				wantPrivate: true,
			},
			{
				name:        "workspace direction leader",
				own:         memrecall.NewSpaceOwnership("team-ops", "work").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("leader"),
				projects:    []string{"platform-core"},
				wantDomain:  wire.MemoryBriefDomainWork,
				wantPrivate: false,
			},
			{
				name:        "unknown space fails closed",
				own:         memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(false),
				wantDomain:  wire.MemoryBriefDomainGeneral,
				wantPrivate: false,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				caller := &fakeRecallCaller{}
				in := memrecall.NewToolErrorInput(true, wire.MemoryBriefSessionID("sess-"+tc.name), "cli:git", "fatal_not_a_git_repository", tc.own).
					WithProjects(tc.projects)
				_ = memrecall.ExecuteToolErrorRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), in)
				calls := caller.snapshot()
				if len(calls) != 1 {
					t.Fatalf("calls = %d, want 1", len(calls))
				}
				if calls[0].Domain != tc.wantDomain || calls[0].IsOwnerPrivateSpace != tc.wantPrivate {
					t.Fatalf("tool_error wire params = (domain=%q, is_owner_private_space=%v), want (%q, %v)",
						calls[0].Domain, calls[0].IsOwnerPrivateSpace, tc.wantDomain, tc.wantPrivate)
				}
			})
		}
	})

	t.Run("non-private tool_error filters personal and life items", func(t *testing.T) {
		caller := &fakeRecallCaller{
			handle: func(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				if p.IsOwnerPrivateSpace {
					t.Fatalf("work space tool_error must keep is_owner_private_space=false")
				}
				return wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: "pers-dom", DoInstead: "Personal secret hint.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomain("personal"), Kind: wire.MemoryRecallKindToolPitfall},
						{ID: "pers-origin", DoInstead: "Personal space hint.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainGeneral, OriginSpace: " Personal ", Kind: wire.MemoryRecallKindToolPitfall},
						{ID: "life-origin", DoInstead: "Life space hint.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainGeneral, OriginSpace: "life", Kind: wire.MemoryRecallKindToolPitfall},
						{ID: "work-ok", DoInstead: "Pass --repo to target the module.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork, Kind: wire.MemoryRecallKindToolPitfall},
					},
					TotalBytes: 128,
				}, nil
			},
		}
		in := memrecall.NewToolErrorInput(true, "sess-err-filter", "cli:git", "fatal_not_a_git_repository", workOwn)
		reply := memrecall.ExecuteToolErrorRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), in)
		if reply.ItemID != "work-ok" || reply.Antidote != "Pass --repo to target the module." {
			t.Fatalf("tool_error leaked personal/life item or missed work fallback: %+v", reply)
		}
	})

	t.Run("unverified or isolated life/personal spaces without projects fail closed", func(t *testing.T) {
		blocked := []struct {
			name string
			own  memrecall.SpaceOwnership
		}{
			{name: "visitor in life", own: memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true).WithVisitor(true)},
			{name: "guest in life empty domain", own: memrecall.NewSpaceOwnership("life", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithGuest(true)},
			{name: "outward in personal", own: memrecall.NewSpaceOwnership("personal", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithOutward(true)},
			{name: "crossSpace in named personal", own: memrecall.NewSpaceOwnership("hobby", "personal").WithOwnerPersonal(true).WithSpaceKnown(true).WithCrossSpace(true)},
			{name: "unknown space in life", own: memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(false)},
			{name: "non-owner in personal", own: memrecall.NewSpaceOwnership("hobby", "personal").WithOwnerPersonal(false).WithSpaceKnown(true)},
			{name: "background in life", own: memrecall.NewSpaceOwnership("life", "life").WithOwnerPersonal(true).WithSpaceKnown(true).WithBackground(true)},
		}
		for _, tc := range blocked {
			t.Run(tc.name, func(t *testing.T) {
				caller := &fakeRecallCaller{}
				in := memrecall.NewToolErrorInput(true, wire.MemoryBriefSessionID("sess-err-block-"+tc.name), "cli:git", "fatal_not_a_git_repository", tc.own)
				reply := memrecall.ExecuteToolErrorRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), in)
				if reply.Antidote != "" || len(caller.snapshot()) != 0 {
					t.Fatalf("%s must fail closed with zero calls: reply=%+v calls=%d", tc.name, reply, len(caller.snapshot()))
				}
			})
		}
	})

	t.Run("timeout fails open with empty reply", func(t *testing.T) {
		caller := &fakeRecallCaller{
			handle: func(ctx context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				<-ctx.Done()
				return wire.MemoryRecallResult{}, ctx.Err()
			},
		}
		start := time.Now()
		in := memrecall.NewToolErrorInput(true, "sess-slow", "cli:go", "exit_status_1", ownerPrivate).
			WithTimeout(20 * time.Millisecond)
		reply := memrecall.ExecuteToolErrorRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), in)
		if reply.Antidote != "" || time.Since(start) > 500*time.Millisecond {
			t.Fatalf("slow tool_error did not fail open promptly: reply=%+v elapsed=%s", reply, time.Since(start))
		}
	})
}
