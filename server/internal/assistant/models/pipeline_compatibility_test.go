package models

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

type recordedPlacementHit struct {
	machine string
	key     string
	args    i18n.Args
}

type pipelineCompatHost struct {
	*roleLaunchTestHost
	mu   sync.Mutex
	hits []recordedPlacementHit
	devs DeviceLayer
}

func (h *pipelineCompatHost) DeviceLayer() DeviceLayer { return h.devs }

func (*pipelineCompatHost) LogicalLiveTarget(string) (string, string, bool) { return "", "", false }

func (h *pipelineCompatHost) PlacementHit(_ context.Context, machine, key string, args i18n.Args) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hits = append(h.hits, recordedPlacementHit{machine: machine, key: key, args: args})
}

func (h *pipelineCompatHost) takeHits() []recordedPlacementHit {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := append([]recordedPlacementHit(nil), h.hits...)
	h.hits = nil
	return out
}

type pipelineCompatDevs struct {
	kindDevs
}

func (pipelineCompatDevs) UsageAccounts(context.Context) []proto.UsageAccount { return nil }
func (pipelineCompatDevs) UsageGatewayAccounts() proto.GatewayAccounts {
	return proto.GatewayAccounts{}
}
func (pipelineCompatDevs) UsageGatewaySourceForURL(string) (string, bool)     { return "", false }
func (pipelineCompatDevs) GatewayRetryAt(string, string, time.Time) time.Time { return time.Time{} }
func (pipelineCompatDevs) CapacitySnapshot(context.Context) proto.CapacitySnapshot {
	return proto.CapacitySnapshot{}
}

func newPipelineCompatComponent(t *testing.T, tiers map[string]ModelTier, extraLaunchers map[string][]proto.Launcher) (*Component, *pipelineCompatHost) {
	t.Helper()
	base := &roleLaunchTestHost{
		tierAliasHost: tierAliasHost{newApplyBindingHost(t)},
		settings:      NewSettingsView("hub-local", "main", "hub-local", "claude", "", nil, true),
	}
	h := &pipelineCompatHost{
		roleLaunchTestHost: base,
		devs: pipelineCompatDevs{kindDevs{
			kinds:  map[string]string{"hub-local": "local", "hub-link": "link", "remote-mac": "link", "remote-ssh": "ssh", "remote-offline": "link"},
			hubOwn: map[string]bool{"hub-link": true},
		}},
	}
	h.SetHello(assistantwire.Hello{Locale: string(i18n.En)})
	h.SetDevices(
		assistantwire.Device{ID: "hub-local", Name: "Hub Local", Kind: "local", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		assistantwire.Device{ID: "hub-link", Name: "Hub Co-Located", Kind: "link", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		assistantwire.Device{ID: "remote-mac", Name: "Remote Mac", Kind: "link", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		assistantwire.Device{ID: "remote-ssh", Name: "Remote SSH", Kind: "ssh", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		assistantwire.Device{ID: "remote-offline", Name: "Remote Offline", Kind: "link", Online: false, Reachable: false, ClaudeVersion: "2.1.0"},
	)
	defaultLaunchers := func(machine string) []proto.Launcher {
		list := []proto.Launcher{
			{Name: "claude", Agent: "claude", Source: "zshrc"},
			{Name: "codex", Agent: "codex", Source: "zshrc"},
			{Name: "remote-gw", Agent: "claude", Source: "persona"},
		}
		if machine == "hub-local" || machine == "hub-link" {
			list = append(list, proto.Launcher{Name: "loopback-gw", Agent: "claude", Source: "persona"})
		}
		if extra := extraLaunchers[machine]; len(extra) > 0 {
			list = append(list, extra...)
		}
		return list
	}
	h.HandleCalls(func(_ context.Context, machine, method string, _ any) (any, error) {
		if method == assistantwire.DeviceLaunchersList {
			return map[string]any{"launchers": defaultLaunchers(machine)}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})
	ctx := t.Context()
	if err := h.MemStore().PutSetting(ctx, ModelProfilesKey, ModelProfiles{
		Revision: 1,
		Profiles: []ModelProfile{{ID: "test", Name: "Test", Tiers: tiers}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.MemStore().PutSetting(ctx, ModelProfileStateKey, ModelProfileState{Active: "test"}); err != nil {
		t.Fatal(err)
	}
	c := New(h)
	c.discoveredAllowAll = true
	putLaunchers(t, c,
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "remote-gw", Agent: "claude", BaseURL: "https://gw.example.com", Model: "m-remote"}},
		StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "loopback-gw", Agent: "claude", BaseURL: "http://127.0.0.1:8088", Model: "m-loopback"}},
	)
	return c, h
}

func TestPipelineStageCompatibilityLaterStageLoopbackRefusedOnRemoteAllowedOnLocalAndHubOwn(t *testing.T) {
	c, h := newPipelineCompatComponent(t, map[string]ModelTier{
		"codeinsight": {Launcher: "remote-gw", Readonly: true},
		"dev":         {Launcher: "loopback-gw"},
		"review":      {Launcher: "remote-gw", Readonly: true},
	}, nil)
	stages := []assistantwire.RolePipelineStage{
		{ID: "stage-1", Role: "@codeinsight", ReadOnly: true},
		{ID: "stage-2", Role: "@dev", ReadOnly: false},
		{ID: "stage-3", Role: "@review", ReadOnly: true},
	}
	baseReq := LaunchResolveReq{
		Draft: assistantwire.LaunchDraftInput{
			Workdir:              "/code/app",
			ReadonlyWork:         true,
			Capability:           "readonly",
			LegacyPermissionMode: "plan",
		},
		EntryPoint: "task_plan",
		Lang:       i18n.En,
	}

	// Remote machine: Stage 0 is reachable, Stage 1 is loopback-only -> must fail fast naming Stage 2 (@dev) and URL.
	for _, remote := range []string{"remote-mac", "remote-ssh"} {
		h.takeHits()
		err := c.PipelineStageCompatibility(t.Context(), baseReq, stages, remote, true, false)
		if err == nil {
			t.Fatalf("%s: expected loopback scope refusal on stage 2, got nil", remote)
		}
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeLauncherOutOfScope {
			t.Fatalf("%s: err = %v, want wrapped rpc.Error %s", remote, err, proto.CodeLauncherOutOfScope)
		}
		if !strings.Contains(err.Error(), "pipeline stage 2 (@dev)") || !strings.Contains(err.Error(), "http://127.0.0.1:8088") {
			t.Fatalf("%s: err = %q, want stage 2 (@dev) and loopback URL", remote, err.Error())
		}
		hits := h.takeHits()
		if len(hits) != 1 || hits[0].machine != remote || hits[0].key != "pipeline_stage_incompatible" {
			t.Fatalf("%s: hits = %+v, want single pipeline_stage_incompatible hit without duplicate launcher_missing", remote, hits)
		}
		if hits[0].args["stage"] != 2 || hits[0].args["role"] != "@dev" {
			t.Fatalf("%s: hit args = %+v, want stage=2 role=@dev", remote, hits[0].args)
		}
	}

	// Local hub machine and co-located HubOwn link machine (#36529) must both pass.
	// Passing baseReq with Stage 0's readonly/plan flags also proves writable Stage 1 is not poisoned.
	for _, allowed := range []string{"hub-local", "hub-link"} {
		if err := c.PipelineStageCompatibility(t.Context(), baseReq, stages, allowed, true, false); err != nil {
			t.Fatalf("%s: unexpected error for local/HubOwn node: %v", allowed, err)
		}
	}
}

func TestPipelineStageCompatibilityParallelRolesValidated(t *testing.T) {
	c, h := newPipelineCompatComponent(t, map[string]ModelTier{
		"codeinsight": {Launcher: "remote-gw", Readonly: true},
		"dev":         {Launcher: "remote-gw"},
		"review":      {Launcher: "remote-gw", Readonly: true},
		"audit":       {Launcher: "loopback-gw", Readonly: true},
	}, nil)
	stages := []assistantwire.RolePipelineStage{
		{ID: "stage-1", Role: "@codeinsight", ReadOnly: true},
		{ID: "stage-2", Role: "@dev", ReadOnly: false},
		{ID: "stage-3", Role: "@review", ReadOnly: true, ParallelRoles: []assistantwire.CollaborationRoleSlug{"@review", "@audit"}},
	}
	baseReq := LaunchResolveReq{Draft: assistantwire.LaunchDraftInput{Workdir: "/code/app"}, EntryPoint: "task_plan", Lang: i18n.En}

	err := c.PipelineStageCompatibility(t.Context(), baseReq, stages, "remote-mac", false, false)
	if err == nil {
		t.Fatal("expected remote-mac to fail on parallel seat @audit")
	}
	if !strings.Contains(err.Error(), "pipeline stage 3 (@audit)") || !strings.Contains(err.Error(), "http://127.0.0.1:8088") {
		t.Fatalf("parallel refusal = %q, want pipeline stage 3 (@audit) and loopback URL", err.Error())
	}
	if hits := h.takeHits(); len(hits) != 1 || hits[0].key != "pipeline_stage_incompatible" || hits[0].args["stage"] != 3 || hits[0].args["role"] != "@audit" {
		t.Fatalf("parallel hits = %+v", hits)
	}
	for _, allowed := range []string{"hub-local", "hub-link"} {
		if err := c.PipelineStageCompatibility(t.Context(), baseReq, stages, allowed, true, false); err != nil {
			t.Fatalf("%s: parallel roles unexpectedly failed: %v", allowed, err)
		}
	}
}

func TestPipelineStageCompatibilitySkipsPersonalStagesAndChecksPresenceAndOffline(t *testing.T) {
	c, _ := newPipelineCompatComponent(t, map[string]ModelTier{
		"codeinsight": {Launcher: "remote-gw", Readonly: true},
		"dev":         {Launcher: "remote-gw"},
		"special":     {Launcher: "custom-cli", Readonly: true},
		"loop":        {Launcher: "loopback-gw", Readonly: true},
	}, map[string][]proto.Launcher{
		"hub-local": {{Name: "custom-cli", Agent: "claude", Source: "zshrc"}},
	})
	baseReq := LaunchResolveReq{Draft: assistantwire.LaunchDraftInput{Workdir: "/code/app"}, EntryPoint: "task_plan", Lang: i18n.En}

	// Personal stage is ignored even if its role/fields are empty; remote-compatible stage 2 passes.
	personalOnly := []assistantwire.RolePipelineStage{
		{ID: "stage-1", Role: "@codeinsight", PersonalAgent: &assistantwire.RolePersonalAgent{AccountID: "acct-1"}},
		{ID: "stage-2", Role: "@dev"},
	}
	if err := c.PipelineStageCompatibility(t.Context(), baseReq, personalOnly, "remote-mac", true, false); err != nil {
		t.Fatalf("personal + remote-compatible stages failed on remote-mac: %v", err)
	}

	// Missing non-managed launcher on remote-mac is caught.
	missingStages := []assistantwire.RolePipelineStage{
		{ID: "stage-1", Role: "@dev"},
		{ID: "stage-2", Role: "@special", ReadOnly: true},
	}
	if err := c.PipelineStageCompatibility(t.Context(), baseReq, missingStages, "remote-mac", true, false); err == nil || !strings.Contains(err.Error(), "pipeline stage 2 (@special)") {
		t.Fatalf("missing launcher on remote-mac = %v, want stage 2 (@special) error", err)
	}
	if err := c.PipelineStageCompatibility(t.Context(), baseReq, missingStages, "hub-local", true, false); err != nil {
		t.Fatalf("hub-local with custom-cli failed: %v", err)
	}

	// Offline machine: in-scope stages are allowed when allowOffline=true, refused when allowOffline=false.
	inScopeStages := []assistantwire.RolePipelineStage{
		{ID: "stage-1", Role: "@codeinsight", ReadOnly: true},
		{ID: "stage-2", Role: "@dev"},
	}
	if err := c.PipelineStageCompatibility(t.Context(), baseReq, inScopeStages, "remote-offline", false, true); err != nil {
		t.Fatalf("allowOffline=true rejected in-scope offline machine: %v", err)
	}
	if err := c.PipelineStageCompatibility(t.Context(), baseReq, inScopeStages, "remote-offline", false, false); !errors.Is(err, apierr.ErrOffline) {
		t.Fatalf("allowOffline=false on offline machine = %v, want ErrOffline", err)
	}

	// Offline remote machine with loopback-only Stage 2 STILL fails fast even when allowOffline=true.
	loopStages := []assistantwire.RolePipelineStage{
		{ID: "stage-1", Role: "@dev"},
		{ID: "stage-2", Role: "@loop", ReadOnly: true},
	}
	if err := c.PipelineStageCompatibility(t.Context(), baseReq, loopStages, "remote-offline", false, true); err == nil || !strings.Contains(err.Error(), "pipeline stage 2 (@loop)") || !strings.Contains(err.Error(), "http://127.0.0.1:8088") {
		t.Fatalf("offline remote machine with loopback stage 2 = %v, want stage 2 loopback refusal", err)
	}
}

func TestPipelineStageCompatibilityMultiCandidateRoleFallbackPassesOnRemote(t *testing.T) {
	c, _ := newPipelineCompatComponent(t, map[string]ModelTier{
		"codeinsight": {Launcher: "remote-gw", Readonly: true},
		"dev": {
			Candidates: []TierCandidate{
				{Launcher: "loopback-gw", Model: "m-loopback"},
				{Launcher: "remote-gw", Model: "m-remote"},
			},
		},
	}, nil)
	stages := []assistantwire.RolePipelineStage{
		{ID: "stage-1", Role: "@codeinsight", ReadOnly: true},
		{ID: "stage-2", Role: "@dev"},
	}
	baseReq := LaunchResolveReq{Draft: assistantwire.LaunchDraftInput{Workdir: "/code/app"}, EntryPoint: "task_plan", Lang: i18n.En}
	if err := c.PipelineStageCompatibility(t.Context(), baseReq, stages, "remote-mac", true, false); err != nil {
		t.Fatalf("multi-candidate fallback to remote-gw failed: %v", err)
	}
}

// Property test (server/REVIEW.md): across arbitrary multi-stage pipelines (including personal stages and
// parallel verification seats) and machine classes (local, HubOwn link, remote link/ssh), PipelineStageCompatibility
// rejects a machine if and only if the machine is remote and at least one non-personal stage or parallel seat
// requires a loopback-only provider, and always names the first incompatible stage and role.
func TestPipelineStageCompatibilityRapid(t *testing.T) {
	c, _ := newPipelineCompatComponent(t, map[string]ModelTier{
		"ok_ro":   {Launcher: "remote-gw", Readonly: true},
		"ok_rw":   {Launcher: "remote-gw"},
		"loop_ro": {Launcher: "loopback-gw", Readonly: true},
		"loop_rw": {Launcher: "loopback-gw"},
	}, nil)
	baseReq := LaunchResolveReq{Draft: assistantwire.LaunchDraftInput{Workdir: "/code/app"}, EntryPoint: "task_plan", Lang: i18n.En}

	rapid.Check(t, func(rt *rapid.T) {
		machine := rapid.SampledFrom([]string{"hub-local", "hub-link", "remote-mac", "remote-ssh"}).Draw(rt, "machine")
		isRemote := machine == "remote-mac" || machine == "remote-ssh"
		checkPresence := rapid.Bool().Draw(rt, "checkPresence")
		nStages := rapid.IntRange(1, 5).Draw(rt, "nStages")

		stages := make([]assistantwire.RolePipelineStage, 0, nStages)
		wantFailStage := 0
		wantFailRole := ""
		for i := range nStages {
			kind := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("stage_%d_kind", i))
			switch kind {
			case 0: // personal agent stage (never depends on machine providers)
				stages = append(stages, assistantwire.RolePipelineStage{
					ID:            assistantwire.RolePipelineStageID(fmt.Sprintf("p-%d", i)),
					Role:          "@loop_ro",
					ReadOnly:      true,
					PersonalAgent: &assistantwire.RolePersonalAgent{AccountID: "acct-personal"},
				})
			case 1: // single-role stage
				useLoop := rapid.Bool().Draw(rt, fmt.Sprintf("stage_%d_loop", i))
				ro := rapid.Bool().Draw(rt, fmt.Sprintf("stage_%d_ro", i))
				role := assistantwire.CollaborationRoleSlug("@ok_rw")
				switch {
				case useLoop && ro:
					role = "@loop_ro"
				case useLoop && !ro:
					role = "@loop_rw"
				case !useLoop && ro:
					role = "@ok_ro"
				}
				stages = append(stages, assistantwire.RolePipelineStage{
					ID:       assistantwire.RolePipelineStageID(fmt.Sprintf("s-%d", i)),
					Role:     role,
					ReadOnly: ro,
				})
				if isRemote && useLoop && wantFailStage == 0 {
					wantFailStage = i + 1
					wantFailRole = string(role)
				}
			case 2: // parallel verification seats
				seatCount := rapid.IntRange(2, 3).Draw(rt, fmt.Sprintf("stage_%d_seats", i))
				seats := make([]assistantwire.CollaborationRoleSlug, 0, seatCount)
				for j := range seatCount {
					useLoop := rapid.Bool().Draw(rt, fmt.Sprintf("stage_%d_seat_%d_loop", i, j))
					seatRole := assistantwire.CollaborationRoleSlug("@ok_ro")
					if useLoop {
						seatRole = "@loop_ro"
					}
					seats = append(seats, seatRole)
					if isRemote && useLoop && wantFailStage == 0 {
						wantFailStage = i + 1
						wantFailRole = string(seatRole)
					}
				}
				stages = append(stages, assistantwire.RolePipelineStage{
					ID:            assistantwire.RolePipelineStageID(fmt.Sprintf("par-%d", i)),
					Role:          seats[0],
					ReadOnly:      true,
					ParallelRoles: seats,
				})
			}
		}

		err := c.PipelineStageCompatibility(t.Context(), baseReq, stages, machine, checkPresence, false)
		if wantFailStage == 0 {
			if err != nil {
				rt.Fatalf("machine=%s checkPresence=%v stages=%+v: unexpected error %v", machine, checkPresence, stages, err)
			}
			return
		}
		if err == nil {
			rt.Fatalf("machine=%s checkPresence=%v stages=%+v: expected failure at stage %d (%s), got nil", machine, checkPresence, stages, wantFailStage, wantFailRole)
		}
		wantPrefix := fmt.Sprintf("pipeline stage %d (%s):", wantFailStage, wantFailRole)
		if !strings.Contains(err.Error(), wantPrefix) || !strings.Contains(err.Error(), "http://127.0.0.1:8088") {
			rt.Fatalf("machine=%s: err = %q, want %q and loopback URL", machine, err.Error(), wantPrefix)
		}
	})
}
