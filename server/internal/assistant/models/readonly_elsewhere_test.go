package models

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func readonlyStageRequest(d assistantwire.LaunchDraftInput) LaunchResolveReq {
	d.Machine, d.ReadonlyWork, d.Capability, d.LegacyPermissionMode, d.ReadonlyElsewhere = "box", true, "readonly", "plan", true
	return LaunchResolveReq{Lang: i18n.En, Draft: d, DraftFn: launchadapt.DraftFromTaskPlan, TaskDispatch: true, FailClosedReadonly: true,
		Caller: assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"}}
}

func launchersOnly(launchers []proto.Launcher) func(context.Context, string, string, any) (any, error) {
	return func(_ context.Context, _, method string, _ any) (any, error) {
		if method == assistantwire.DeviceLaunchersList {
			return map[string]any{"launchers": launchers}, nil
		}
		return nil, assistantwire.ErrNoDevice
	}
}

func refusedReadonly(err error) bool {
	var refusal *rpc.Error
	return errors.As(err, &refusal) && refusal.Code == "readonly_unsupported"
}

// A review whose role has no Agent that can be held to read-only runs on another one of the same computer, and says so.
func TestReadonlyWorkMovesToAnotherAgentOfTheComputer(t *testing.T) {
	c, h := newRoleLaunchComponent(t, proto.Launcher{Name: "agy-first", Agent: "agy", Source: "zshrc"},
		proto.Launcher{Name: "codex-open", Agent: "codex", Source: "zshrc", ReadonlyUnsupported: true})
	for _, tc := range []struct {
		name  string
		role  []string
		draft assistantwire.LaunchDraftInput
		asked bool // without ReadonlyElsewhere
		moved bool
	}{
		{name: "the role's only Agent", role: []string{"agy-first"}, moved: true},
		{name: "every Agent of the role", role: []string{"agy-first", "codex-open"}, moved: true},
		{name: "one of the role's own can", role: []string{"agy-first", "codex"}},
		{name: "an entry that does not ask for it", role: []string{"agy-first"}, asked: true},
		{name: "a launcher the caller chose", role: []string{"claude"}, draft: assistantwire.LaunchDraftInput{Launcher: "agy-first"}},
		{name: "a model the caller chose", role: []string{"agy-first"}, draft: assistantwire.LaunchDraftInput{Model: "their-model"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tier := ModelTier{CandidatePolicy: CandidatePolicyOrdered}
			for _, name := range tc.role {
				tier.Candidates = append(tier.Candidates, TierCandidate{Launcher: name, Model: "the-role-s-model"})
			}
			tier.Normalize()
			putRoleLaunchProfile(t, h, map[string]ModelTier{"core": tier})
			tc.draft.Preset = "@core"
			req := readonlyStageRequest(tc.draft)
			req.Draft.ReadonlyElsewhere = !tc.asked
			wire, _, err := c.ResolveTaskPlacement(t.Context(), req)
			switch {
			case tc.moved:
				other := wire.ReadonlyFallback
				if err != nil || wire.Capability != "readonly" || wire.Machine != "box" || !slices.Contains([]string{"claude", "codex"}, wire.LegacyLauncher) || wire.EffectiveModel() == "the-role-s-model" || strings.TrimPrefix(wire.RequestedPreset, "@") != "core" {
					t.Fatalf("launch = %+v, %v", wire, err)
				}
				if other == nil || other.Preferred != "Antigravity" || other.Actual != KindName(wire.Runtime) {
					t.Fatalf("the change is not on record: %+v", other)
				}
			case tc.asked || tc.draft != assistantwire.LaunchDraftInput{Preset: "@core"}:
				if !refusedReadonly(err) {
					t.Fatalf("launch = %+v, %v; want the refusal", wire, err)
				}
			default:
				if err != nil || wire.LegacyLauncher != "codex" || wire.EffectiveModel() != "the-role-s-model" {
					t.Fatalf("launch = %+v, %v; want the role's own", wire, err)
				}
			}
		})
	}
}

// The Agent that is replaced is the one that was refused, whichever place it has in the role.
func TestWhatAStandInReplaces(t *testing.T) {
	c, _ := newRoleLaunchComponent(t, proto.Launcher{Name: "agy-first", Agent: "agy", Source: "zshrc"})
	role := []TierCandidate{{Launcher: "elsewhere-only"}, {Launcher: "claude"}, {Launcher: "agy-first"}, {Launcher: "codex"}}
	for _, tc := range []struct{ data, want string }{{`{"launcher":"codex"}`, "codex"}, {`{}`, "agy-first"}, {"", "agy-first"}} {
		if got := c.refusedReadonly(t.Context(), "box", &rpc.Error{Code: "readonly_unsupported", Data: []byte(tc.data)}, role); got != tc.want {
			t.Errorf("a refusal with %q is about %q, want %q", tc.data, got, tc.want)
		}
	}
}

// Whatever a computer has and whatever the role lists: read-only work starts read-only, there, on an Agent that can be
// held to it, whenever there is one; otherwise nothing starts.
func TestReadonlyWorkNeverStartsWritable(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		enforces, launchers := map[string]bool{}, []proto.Launcher{}
		for i, n := 0, rapid.IntRange(1, 5).Draw(rt, "launchers"); i < n; i++ {
			l := proto.Launcher{Name: fmt.Sprintf("l%d", i), Agent: rapid.SampledFrom([]string{"agy", "claude", "codex"}).Draw(rt, "agent"), Source: "zshrc"}
			l.ReadonlyUnsupported = l.Agent != "agy" && rapid.Bool().Draw(rt, "options against read-only")
			enforces[l.Name], launchers = l.Agent != "agy" && !l.ReadonlyUnsupported, append(launchers, l)
		}
		c, h := newRoleLaunchComponent(t)
		h.HandleCalls(launchersOnly(launchers))
		c.models.Zshrc = map[string][]proto.Launcher{"box": launchers}
		has := func() (out []string) {
			for _, l := range launchers {
				out = append(out, fmt.Sprintf("%s:%s:%v", l.Name, l.Agent, enforces[l.Name]))
			}
			return out
		}
		tier, own, ownCan := ModelTier{CandidatePolicy: CandidatePolicyOrdered}, []string{}, false
		for _, l := range rapid.SliceOfNDistinct(rapid.SampledFrom(launchers), 1, len(launchers), func(l proto.Launcher) string { return l.Name }).Draw(rt, "role") {
			tier.Candidates = append(tier.Candidates, TierCandidate{Launcher: l.Name})
			own, ownCan = append(own, l.Name), ownCan || enforces[l.Name]
		}
		tier.Normalize()
		putRoleLaunchProfile(t, h, map[string]ModelTier{"core": tier})
		wire, _, err := c.ResolveTaskPlacement(t.Context(), readonlyStageRequest(assistantwire.LaunchDraftInput{Preset: "@core"}))
		if err != nil {
			if ownCan || !refusedReadonly(err) {
				rt.Fatalf("role %v of %v: %v", own, has(), err)
			}
			for name, can := range enforces {
				if can {
					rt.Fatalf("role %v of %v: refused, though %s can: %v", own, has(), name, err)
				}
			}
			return
		}
		if wire.Capability != "readonly" || wire.Machine != "box" || !enforces[wire.LegacyLauncher] {
			rt.Fatalf("role %v of %v started %+v", own, has(), wire)
		}
		if ownCan != slices.Contains(own, wire.LegacyLauncher) {
			rt.Fatalf("role %v of %v: ran on %s", own, has(), wire.LegacyLauncher)
		}
		if !ownCan && (wire.ReadonlyFallback == nil || strings.TrimSpace(wire.ReadonlyFallback.Preferred) == "") {
			rt.Fatal("the change is not on record")
		}
	})
}

// Which Agent stands in, and when none does: what the owner hid, what cannot start now and what is no Agent to start
// unasked are left alone, and a role picked in a swap is not an Agent picked.
func TestWhoStandsInForReadonlyWork(t *testing.T) {
	// The web's swap names a role with the runtime filled in, which the stored role leaves out.
	own := assistantwire.LaunchDraftInput{Launcher: "agy-first", Runtime: "agy", Model: "the-role-s-model"}
	for _, tc := range []struct {
		name      string
		role      []string
		launchers []proto.Launcher
		draft     assistantwire.LaunchDraftInput
		hidden    []string
		signedOut []string
		limited   []string
		want      string // the launcher; "" for the refusal
		outside   bool   // it is not one of the role's
		chosen    bool   // the refusal is about the Agent somebody chose, not about the computer
		unsure    bool   // or that may be the role as the page showed it
	}{
		{name: "in the order launchers replace each other", want: "claude", outside: true},
		{name: "a hidden one is left alone", hidden: []string{"claude"}, want: "codex", outside: true},
		{name: "all of them hidden", hidden: []string{"claude", "codex"}},
		{name: "one that is signed out", signedOut: []string{"claude"}, want: "codex", outside: true},
		{name: "one that is over its limit", limited: []string{"claude"}, want: "codex", outside: true},
		{name: "all of them over their limits", limited: []string{"claude", "codex"}},
		{name: "all of them signed out", signedOut: []string{"claude", "codex"}},
		{name: "a desktop app", hidden: []string{"claude", "codex"}, launchers: []proto.Launcher{{Name: "codex-app", Agent: "codex", Source: "codex_app"}}},
		{name: "the role's own that could is over its limit", role: []string{"claude", "agy-first"}, limited: []string{"claude"}, want: "codex", outside: true},
		{name: "the role's first one is not on this computer", role: []string{"elsewhere-only", "agy-first"}, want: "claude", outside: true},
		{name: "a swap to the role", draft: own, want: "claude", outside: true},
		{name: "a swap to the role as it is stored", draft: assistantwire.LaunchDraftInput{Launcher: "agy-first", Model: "the-role-s-model"}, want: "claude", outside: true},
		{name: "a swap to the role on another Agent", draft: assistantwire.LaunchDraftInput{Launcher: "agy-first", Runtime: "codex"}, chosen: true},
		{name: "a swap to a role with another candidate", role: []string{"agy-first", "codex"}, draft: own, want: "codex"},
		{name: "a swap to the role with another model", draft: assistantwire.LaunchDraftInput{Launcher: "agy-first", Model: "their-model"}, chosen: true, unsure: true},
		{name: "a swap to an Agent that is not the role's", launchers: []proto.Launcher{{Name: "agy-other", Agent: "agy", Source: "zshrc"}},
			draft: assistantwire.LaunchDraftInput{Launcher: "agy-other"}, chosen: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launchers := append([]proto.Launcher{{Name: "agy-first", Agent: "agy", Source: "zshrc"}, {Name: "codex", Agent: "codex", Source: "zshrc"},
				{Name: "claude", Agent: "claude", Source: "zshrc"}}, tc.launchers...)
			c, h := newRoleLaunchComponent(t)
			h.HandleCalls(launchersOnly(launchers))
			c.models.Zshrc = map[string][]proto.Launcher{"box": launchers}
			tier := ModelTier{CandidatePolicy: CandidatePolicyOrdered}
			for _, name := range append(tc.role, "agy-first")[:max(1, len(tc.role))] {
				tier.Candidates = append(tier.Candidates, TierCandidate{Launcher: name, Model: "the-role-s-model"})
			}
			tier.Normalize()
			putRoleLaunchProfile(t, h, map[string]ModelTier{"core": tier})
			var health HealthStore
			for _, name := range tc.signedOut {
				health.Records = append(health.Records, LauncherHealth{Machine: "box", Launcher: name, Agent: name, Channel: proto.NativeChannel(name),
					ChannelKind: proto.ChannelNative, State: HealthNotLoggedIn, Kind: ErrKindNotLoggedIn, Source: HealthSourceCheck, CheckedAt: time.Now()})
			}
			for key, value := range map[string]any{LaunchersHiddenKey: tc.hidden, LaunchersHealthKey: health} {
				if err := h.MemStore().PutSetting(t.Context(), key, value); err != nil {
					t.Fatal(err)
				}
			}
			reset := time.Now().Add(time.Hour)
			for _, name := range tc.limited {
				c.RecordHealth(t.Context(), "box", name, HealthResult{Err: "You've hit your usage limit", Source: HealthSourceCheck, Kind: ErrKindUsageLimit, ResetsAt: &reset})
			}
			tc.draft.Preset = "@core"
			wire, _, err := c.ResolveTaskPlacement(t.Context(), readonlyStageRequest(tc.draft))
			if tc.want == "" {
				var none *assistantwire.NoReadonlyAgentError
				var cut *assistantwire.ReadonlySearchCutError
				if tc.chosen == errors.As(err, &none) || tc.unsure != errors.As(err, &cut) || !tc.chosen && !refusedReadonly(err) || wire.LegacyLauncher != "" {
					t.Fatalf("launch = %s %+v, %v; want the refusal", wire.LegacyLauncher, wire.ReadonlyFallback, err)
				}
				return
			}
			other := wire.ReadonlyFallback
			if err != nil || wire.LegacyLauncher != tc.want || wire.Capability != "readonly" ||
				tc.outside != (other != nil && other.Reason == assistantwire.ReadonlyFallbackOutsideRole && other.Preferred == "Antigravity") {
				t.Fatalf("launch = %s %+v, %v", wire.LegacyLauncher, other, err)
			}
		})
	}
}

// slowComputer is a computer whose first look-up, which every launch begins with, is what looked does; a setting named
// unread cannot be read there.
type slowComputer struct {
	*roleLaunchTestHost
	looked func(context.Context)
	unread string
}

func (h *slowComputer) MachineByName(ctx context.Context, name string) (assistantwire.Device, bool) {
	if looked := h.looked; looked != nil {
		h.looked = nil
		looked(ctx)
	}
	return h.roleLaunchTestHost.MachineByName(ctx, name)
}

func (h *slowComputer) Store() platform.Store {
	return unreadSetting{h.roleLaunchTestHost.Store(), h.unread}
}

// invalidatingComputer drops the launcher-list cache on every launch lookup, standing in for a computer that stops
// answering after its list was read and before the stand-in is tried.
type invalidatingComputer struct {
	*roleLaunchTestHost
	c *Component
}

func (h *invalidatingComputer) MachineByName(ctx context.Context, name string) (assistantwire.Device, bool) {
	h.c.InvalidateLauncherListCache(name)
	return h.roleLaunchTestHost.MachineByName(ctx, name)
}

type unreadSetting struct {
	platform.Store
	key string
}

func (s unreadSetting) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == s.key {
		return false, errors.New("the setting cannot be read")
	}
	return s.Store.Setting(ctx, key, out)
}

// After a while no other launcher is tried, and the one being tried is seen through. Only a search that asked them all
// says that none can: what could not be read, or was not tried any more, leaves the refusal as it was.
func TestSearchForAStandInStopsGoingOn(t *testing.T) {
	const slow, quick = readonlyElsewhereMost + time.Second, readonlyElsewhereMost - time.Millisecond
	for _, tc := range []struct {
		name      string
		first     time.Duration // the first launcher takes this long
		signedOut []string      // these cannot
		only      bool          // Claude Code is the only one
		noList    bool
		unread    string        // a setting
		leaves    time.Duration // the caller
		want      string
		none      bool // it is said that none can
	}{
		{name: "the first is slow and cannot, the second is not tried", first: slow, signedOut: []string{"claude"}},
		{name: "exactly at the end", first: readonlyElsewhereMost, signedOut: []string{"claude"}},
		{name: "the first cannot, in time for the second", first: quick, signedOut: []string{"claude"}, want: "codex"},
		{name: "the first is slow and can", first: slow, want: "claude"},
		{name: "the only one is slow and cannot", first: slow, signedOut: []string{"claude"}, only: true, none: true},
		{name: "all of them cannot, in time", signedOut: []string{"claude", "codex"}, none: true},
		{name: "the list cannot be read", noList: true},
		{name: "what is hidden cannot be read", unread: LaunchersHiddenKey},
		{name: "the caller leaves", first: slow, leaves: time.Second, signedOut: []string{"claude"}, only: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				launchers := []proto.Launcher{{Name: "claude", Agent: "claude", Source: "zshrc"}, {Name: "codex", Agent: "codex", Source: "zshrc"}}
				if tc.only {
					launchers = launchers[:1]
				}
				c, h := newRoleLaunchComponent(t)
				answer := launchersOnly(launchers)
				h.HandleCalls(func(ctx context.Context, machine, method string, params any) (any, error) {
					if tc.noList && method == assistantwire.DeviceLaunchersList {
						return nil, errors.New("the computer does not answer")
					}
					return answer(ctx, machine, method, params)
				})
				c.models.Zshrc = map[string][]proto.Launcher{"box": launchers}
				putRoleLaunchProfile(t, h, map[string]ModelTier{"core": {Launcher: "agy-first"}})
				var health HealthStore
				for _, name := range tc.signedOut {
					health.Records = append(health.Records, LauncherHealth{Machine: "box", Launcher: name, Agent: name, Channel: proto.NativeChannel(name),
						ChannelKind: proto.ChannelNative, State: HealthNotLoggedIn, Kind: ErrKindNotLoggedIn, Source: HealthSourceCheck, CheckedAt: time.Now()})
				}
				if err := h.MemStore().PutSetting(t.Context(), LaunchersHealthKey, health); err != nil {
					t.Fatal(err)
				}
				tried := false
				c.host = &slowComputer{roleLaunchTestHost: h, unread: tc.unread, looked: func(ctx context.Context) {
					tried = true
					if deadline, ok := ctx.Deadline(); ok || ctx.Value(PickerDiscoveryDeadline{}) != nil {
						t.Errorf("the launch is resolved under a deadline of ours: %v", deadline)
					}
					select {
					case <-ctx.Done():
					case <-time.After(tc.first):
					}
				}}
				ctx, leave := context.WithCancel(t.Context())
				defer leave()
				if tc.leaves > 0 {
					time.AfterFunc(tc.leaves, leave)
				}
				refusal := &rpc.Error{Code: "readonly_unsupported", Message: "Antigravity cannot enforce read-only access on box."}
				wire, _, err := c.readonlyElsewhere(ctx, readonlyStageRequest(assistantwire.LaunchDraftInput{Preset: "@core"}), refusal)
				var none *assistantwire.NoReadonlyAgentError
				var cut *assistantwire.ReadonlySearchCutError // every search that ends without an answer says so
				if said, unsure := errors.As(err, &none), errors.As(err, &cut); wire.LegacyLauncher != tc.want || said != tc.none || unsure != (tc.want == "" && !tc.none) ||
					tc.want != "" && err != nil || tc.want == "" && !errors.Is(err, refusal) {
					t.Errorf("launch = %q, %T; want %q, or the refusal (said that none can: %v)", wire.LegacyLauncher, err, tc.want, tc.none)
				}
				if tried == (tc.noList || tc.unread != "") {
					t.Errorf("a launcher was tried: %v", tried)
				}
			})
		})
	}
}

// A read that fails while the stand-ins are being tried leaves the search uncertain: the computer dropped off after its
// list was read, so the owner must not be told that no Agent there can start. The original refusal stays the cause and
// the search may retry.
func TestTransientReadFailureCutsTheStandInSearch(t *testing.T) {
	launchers := []proto.Launcher{{Name: "agy-first", Agent: "agy", Source: "zshrc"}}
	c, h := newRoleLaunchComponent(t, launchers...)
	c.models.Zshrc = map[string][]proto.Launcher{"box": launchers}
	putRoleLaunchProfile(t, h, map[string]ModelTier{"core": {Launcher: "agy-first"}})
	c.host = &invalidatingComputer{roleLaunchTestHost: h, c: c}
	listCalls := 0
	h.HandleCalls(func(ctx context.Context, _, method string, _ any) (any, error) {
		if method == assistantwire.DeviceLaunchersList {
			listCalls++
			if listCalls == 1 {
				return map[string]any{"launchers": launchers}, nil
			}
			return nil, &rpc.Error{Code: devicewire.CodeMachineOffline, Message: "the node is gone"}
		}
		return nil, assistantwire.ErrNoDevice
	})
	refusal := &rpc.Error{Code: "readonly_unsupported", Message: "Antigravity cannot enforce read-only access on box."}
	wire, _, err := c.readonlyElsewhere(t.Context(), readonlyStageRequest(assistantwire.LaunchDraftInput{Preset: "@core"}), refusal)
	var none *assistantwire.NoReadonlyAgentError
	var cut *assistantwire.ReadonlySearchCutError
	if wire.LegacyLauncher != "" {
		t.Fatalf("launch = %+v, %v; nothing should start", wire, err)
	}
	if !errors.As(err, &cut) || errors.As(err, &none) {
		t.Fatalf("err = %T %v; want ReadonlySearchCutError and not NoReadonlyAgentError", err, err)
	}
	if !errors.Is(err, refusal) {
		t.Fatalf("the original refusal must remain the cause: %v", err)
	}
	// The transient read failure stays in the cause chain, not just the cut type.
	var codes []string
	var walk func(error)
	walk = func(e error) {
		if e == nil {
			return
		}
		var node *rpc.Error
		if errors.As(e, &node) {
			codes = append(codes, node.Code)
		}
		if joined, ok := e.(interface{ Unwrap() []error }); ok {
			for _, child := range joined.Unwrap() {
				walk(child)
			}
			return
		}
		walk(errors.Unwrap(e))
	}
	walk(err)
	if !slices.Contains(codes, devicewire.CodeMachineOffline) {
		t.Fatalf("the transient read error must stay in the cause chain (%v): %v", codes, err)
	}
}

// The stand-in budget starts after the launcher list and the role's own Agents have been read. A slow query before the
// search must not leave the first stand-in untried, while the search still stops launching new ones after the budget.
func TestStandInBudgetIsForTheSearchNotTheDiscovery(t *testing.T) {
	slow := readonlyElsewhereMost + 500*time.Millisecond
	launchers := []proto.Launcher{
		{Name: "agy-first", Agent: "agy", Source: "zshrc"},
		{Name: "claude", Agent: "claude", Source: "zshrc"},
	}
	for _, tc := range []struct {
		name     string
		slowList bool
		slowSelf bool
		draft    assistantwire.LaunchDraftInput
	}{
		{name: "the launcher list takes the budget", slowList: true},
		{name: "the role's own Agents after a swap take the budget", slowSelf: true,
			draft: assistantwire.LaunchDraftInput{Launcher: "agy-first", Runtime: "agy", Model: "the-role-s-model"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, h := newRoleLaunchComponent(t, launchers...)
				c.models.Zshrc = map[string][]proto.Launcher{"box": launchers}
				tier := ModelTier{CandidatePolicy: CandidatePolicyOrdered}
				tier.Candidates = append(tier.Candidates, TierCandidate{Launcher: "agy-first", Model: "the-role-s-model"})
				tier.Normalize()
				putRoleLaunchProfile(t, h, map[string]ModelTier{"core": tier})
				listCalls := 0
				if tc.slowList {
					h.HandleCalls(func(ctx context.Context, _, method string, _ any) (any, error) {
						if method == assistantwire.DeviceLaunchersList {
							listCalls++
							select {
							case <-ctx.Done():
								return nil, ctx.Err()
							case <-time.After(slow):
							}
							return map[string]any{"launchers": launchers}, nil
						}
						return nil, assistantwire.ErrNoDevice
					})
				} else {
					h.HandleCalls(launchersOnly(launchers))
					c.host = &slowComputer{roleLaunchTestHost: h, looked: func(ctx context.Context) {
						select {
						case <-ctx.Done():
						case <-time.After(slow):
						}
					}}
				}
				refusal := &rpc.Error{Code: "readonly_unsupported", Message: "Antigravity cannot enforce read-only access on box."}
				draft := tc.draft
				draft.Preset = "@core"
				wire, _, err := c.readonlyElsewhere(t.Context(), readonlyStageRequest(draft), refusal)
				if err != nil || wire.LegacyLauncher != "claude" || wire.Capability != "readonly" || wire.ReadonlyFallback == nil {
					t.Fatalf("launch = %+v, %v; want the claude stand-in", wire, err)
				}
				if tc.slowList && listCalls != 1 {
					t.Fatalf("the list was read %d times", listCalls)
				}
			})
		})
	}
}

// A web swap sends the launcher, runtime and the default model the page showed. If that default changed by a later
// retry, the carried model is still the role's default and another Agent may stand in. Without the runtime the model is
// not provably a default, so the pick stays uncertain and no Agent is switched.
func TestWebSwapWithAChangedDefaultModelStillStandsIn(t *testing.T) {
	launchers := []proto.Launcher{
		{Name: "agy-first", Agent: "agy", Source: "zshrc"},
		{Name: "claude", Agent: "claude", Source: "zshrc"},
	}
	for _, tc := range []struct {
		name    string
		draft   assistantwire.LaunchDraftInput
		standin bool
	}{
		{name: "the full web projection carries a stale default", standin: true,
			draft: assistantwire.LaunchDraftInput{Launcher: "agy-first", Runtime: "agy", Model: "the-model-the-page-showed"}},
		{name: "launcher and model without the runtime stay uncertain",
			draft: assistantwire.LaunchDraftInput{Launcher: "agy-first", Model: "the-model-the-page-showed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h := newRoleLaunchComponent(t, launchers...)
			c.models.Zshrc = map[string][]proto.Launcher{"box": launchers}
			tier := ModelTier{CandidatePolicy: CandidatePolicyOrdered}
			tier.Candidates = append(tier.Candidates, TierCandidate{Launcher: "agy-first", Model: "the-role-s-model"})
			tier.Normalize()
			putRoleLaunchProfile(t, h, map[string]ModelTier{"core": tier})
			tc.draft.Preset = "@core"
			wire, _, err := c.ResolveTaskPlacement(t.Context(), readonlyStageRequest(tc.draft))
			if tc.standin {
				if err != nil || wire.LegacyLauncher != "claude" || wire.Capability != "readonly" || wire.ReadonlyFallback == nil {
					t.Fatalf("launch = %+v, %v; want the claude stand-in", wire, err)
				}
				return
			}
			var cut *assistantwire.ReadonlySearchCutError
			if !errors.As(err, &cut) || wire.LegacyLauncher != "" {
				t.Fatalf("launch = %+v, %v; want the search cut short and no start", wire, err)
			}
		})
	}
}

// Whatever the role's carried model is, a swap that reaches another Agent stays read-only on this computer, and no
// writable launch is ever returned from the relaxed model boundary.
func TestSwappedModelSearchNeverStartsWritable(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		enforcing := []string{"claude", "codex"}
		launchers := []proto.Launcher{
			{Name: "agy-first", Agent: "agy", Source: "zshrc"},
			{Name: "claude", Agent: "claude", Source: "zshrc"},
		}
		if rapid.Bool().Draw(rt, "add codex") {
			launchers = append(launchers, proto.Launcher{Name: "codex", Agent: "codex", Source: "zshrc"})
		}
		c, h := newRoleLaunchComponent(t, launchers...)
		c.models.Zshrc = map[string][]proto.Launcher{"box": launchers}
		tier := ModelTier{CandidatePolicy: CandidatePolicyOrdered}
		tier.Candidates = append(tier.Candidates, TierCandidate{Launcher: "agy-first", Model: "role-default"})
		tier.Normalize()
		putRoleLaunchProfile(t, h, map[string]ModelTier{"core": tier})
		runtime := rapid.SampledFrom([]string{"agy", ""}).Draw(rt, "runtime the page sent")
		model := rapid.SampledFrom([]string{"role-default", "stale-page-model", ""}).Draw(rt, "model the page sent")
		draft := assistantwire.LaunchDraftInput{Preset: "@core", Launcher: "agy-first", Runtime: runtime, Model: model}
		wire, _, err := c.ResolveTaskPlacement(t.Context(), readonlyStageRequest(draft))
		if err != nil {
			if wire.LegacyLauncher != "" {
				rt.Fatalf("a refused launch names %q", wire.LegacyLauncher)
			}
			return
		}
		if wire.Capability != "readonly" || wire.Machine != "box" || !slices.Contains(enforcing, wire.LegacyLauncher) {
			rt.Fatalf("the stand-in started %+v", wire)
		}
		if wire.ReadonlyFallback == nil || strings.TrimSpace(wire.ReadonlyFallback.Preferred) == "" {
			rt.Fatalf("the stand-in must be recorded: %+v", wire)
		}
	})
}
