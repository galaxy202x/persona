package agentexec_test

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/agentdesc"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

func registerDynamicDescriptor(t *testing.T, r *agentexec.Registry, family string, d agentexec.DriverDescriptor) agentexec.AdapterKey {
	t.Helper()
	key := agentexec.AdapterKey{Family: agentexec.Family(family), Protocol: agentexec.ProtocolCLI}
	if d.Identity.Family == "" {
		d.Identity.Family = key.Family
	}
	if d.Identity.Protocol == "" {
		d.Identity.Protocol = key.Protocol
	}
	if d.Identity.RuntimeID == "" {
		d.Identity.RuntimeID = agentexec.RuntimeID(family)
	}
	if _, err := r.Descriptors.RegisterDynamic(key, d); err != nil {
		t.Fatalf("register dynamic descriptor %s: %v", family, err)
	}
	return key
}

func TestWireForLauncherProjectsDynamicCustomFamily(t *testing.T) {
	r := &agentexec.Registry{}
	const runtimeID = "ext.acme.myagent"
	registerDynamicDescriptor(t, r, runtimeID, agentexec.DriverDescriptor{
		Version: agentexec.DescriptorVersion,
		Identity: agentexec.Identity{
			ExtID:     "acme",
			RuntimeID: runtimeID,
		},
		Presentation: agentexec.Presentation{
			DisplayName: "Acme Agent",
			Icon:        agentexec.IconRef{Kind: agentexec.IconKindExtension, Key: "acme-icon"},
			Brand:       agentexec.Brand{Accent: "#123456", Glyph: "A"},
			SearchTerms: []string{"acme", "custom"},
		},
		Vocabulary: agentexec.Vocabulary{
			PermissionModes: []agentexec.PermissionMode{agentexec.PermissionModeDefault, agentexec.PermissionModeAccept},
			EffortLevels:    []agentexec.EffortLevel{agentexec.EffortLevelLow, agentexec.EffortLevelHigh},
			DefaultEffort:   agentexec.EffortLevelMedium,
			AllowAutoEffort: true,
		},
		Behaviors: agentexec.SessionBehaviors{FirstMessageDirectStart: true, ModelRun: true},
	})

	// Agent collides with a built-in, but the runtime source is authoritative
	// and must win before the agent/name fallback.
	l := proto.Launcher{Name: "acme-local", Agent: "codex", Source: runtimeID, PromptOptional: true}
	w := r.WireForLauncher(l)
	if w == nil {
		t.Fatal("WireForLauncher returned nil for a live dynamic runtime")
	}
	if w.Family != proto.DriverFamily(runtimeID) {
		t.Errorf("family = %q, want %q", w.Family, runtimeID)
	}
	if w.ExtID != "acme" || w.RuntimeID != proto.DriverRuntimeID(runtimeID) {
		t.Errorf("identity = ext %q runtime %q, want acme/%s", w.ExtID, w.RuntimeID, runtimeID)
	}
	if w.DisplayName != "Acme Agent" {
		t.Errorf("display name = %q, want Acme Agent", w.DisplayName)
	}
	if w.Icon == nil || w.Icon.Key != "acme-icon" {
		t.Errorf("icon = %+v, want acme-icon", w.Icon)
	}
	if w.Brand == nil || w.Brand.Accent != "#123456" || w.Brand.Glyph != "A" {
		t.Errorf("brand = %+v, want accent/glyph", w.Brand)
	}
	wantModes := []proto.DriverPermissionMode{proto.DriverPermissionModeDefault, proto.DriverPermissionModeAcceptEdits}
	if !reflect.DeepEqual(w.PermissionModes, wantModes) {
		t.Errorf("permission modes = %v, want %v", w.PermissionModes, wantModes)
	}
	wantEfforts := []proto.DriverEffortLevel{proto.DriverEffortLow, proto.DriverEffortHigh}
	if !reflect.DeepEqual(w.EffortLevels, wantEfforts) {
		t.Errorf("effort levels = %v, want %v", w.EffortLevels, wantEfforts)
	}
	if w.DefaultEffort != proto.DriverEffortMedium || !w.AllowAutoEffort {
		t.Errorf("effort defaults = %q auto=%v, want medium/true", w.DefaultEffort, w.AllowAutoEffort)
	}
	if w.Behaviors == nil || !w.Behaviors.FirstMessageDirectStart || !w.Behaviors.ModelRun {
		t.Errorf("behaviors = %+v, want direct-start and model-run", w.Behaviors)
	}

	// Every projection is a fresh tree: mutating it cannot reach the registry.
	w.DisplayName = "mutated"
	w.Behaviors.ModelRun = false
	again := r.WireForLauncher(l)
	if again.DisplayName != "Acme Agent" || !again.Behaviors.ModelRun {
		t.Fatalf("projection aliases stored descriptor: %+v", again)
	}
}

func TestDescriptorByFamilyMatchesRuntimeID(t *testing.T) {
	r := &agentexec.Registry{}
	registerDynamicDescriptor(t, r, "ext.acme.bridge", agentexec.DriverDescriptor{
		Identity: agentexec.Identity{
			// A descriptor may retain its inner canonical family while the
			// bridged runtime id is the namespaced source.
			Family:    agentexec.FamilyTraex,
			RuntimeID: "ext.acme.runtime",
		},
		Presentation: agentexec.Presentation{DisplayName: "Acme Runtime"},
	})
	if d, ok := r.DescriptorByFamily("ext.acme.runtime"); !ok || d.Presentation.DisplayName != "Acme Runtime" {
		t.Fatalf("runtime id lookup = ok %v, descriptor %+v", ok, d)
	}
	if _, ok := r.DescriptorByFamily("traex"); !ok {
		t.Fatal("inner canonical family no longer resolves")
	}
}

func TestWireForLauncherSkipsDiscoverySourcesAsRuntimeIDs(t *testing.T) {
	r := &agentexec.Registry{}
	sources := []string{"", "zshrc", "path", "persona", "claude_desktop", "codex_app", "agy-profile", "agy-profile:work", proto.ExternalLauncherSource, "builtin"}
	for i, source := range sources {
		runtimeID := source
		if runtimeID == "" {
			runtimeID = "legacy-empty"
		}
		registerDynamicDescriptor(t, r, "ext.acme.source"+string(rune('a'+i)), agentexec.DriverDescriptor{
			Identity:     agentexec.Identity{RuntimeID: agentexec.RuntimeID(runtimeID)},
			Presentation: agentexec.Presentation{DisplayName: "must not be selected by source"},
		})
		l := proto.Launcher{Name: "local-wrapper", Source: source}
		if w := r.WireForLauncher(l); w != nil {
			t.Errorf("source %q selected descriptor through runtime-id path: %+v", source, w)
		}
	}
}

func TestWireForLauncherBuiltinParityAndCodexPromptOptional(t *testing.T) {
	r := &agentexec.Registry{}
	if err := agentexec.RegisterBuiltins(r); err != nil {
		t.Fatalf("register builtins: %v", err)
	}
	cases := []proto.Launcher{
		{Name: "claude", Agent: "claude", Source: "zshrc"},
		{Name: "codex", Agent: "codex", Source: "zshrc", PromptOptional: false},
		{Name: "codex", Agent: "codex", Source: "zshrc", PromptOptional: true},
		{Name: "codex-app", Agent: "codex", Source: "codex_app", PromptOptional: false},
		{Name: "agy", Agent: "agy", Source: "agy"},
		{Name: "traex", Agent: "traex", Source: "path"},
		{Name: "mystery", Source: "path"},
	}
	var nilRegistry *agentexec.Registry
	for _, l := range cases {
		want := agentdesc.WireForLauncher(l)
		got := r.WireForLauncher(l)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("WireForLauncher(%+v) = %+v, want static %+v", l, got, want)
		}
		if nilGot := nilRegistry.WireForLauncher(l); !reflect.DeepEqual(nilGot, want) {
			t.Errorf("nil registry WireForLauncher(%+v) = %+v, want %+v", l, nilGot, want)
		}
	}

	codex := r.WireForLauncher(proto.Launcher{Name: "codex", Agent: "codex", PromptOptional: false})
	if codex == nil || codex.Behaviors == nil || codex.Behaviors.FirstMessageDirectStart {
		t.Fatalf("codex without prompt_optional keeps direct start bit: %+v", codex)
	}
	optional := r.WireForLauncher(proto.Launcher{Name: "codex", Agent: "codex", PromptOptional: true})
	if optional == nil || optional.Behaviors == nil || !optional.Behaviors.FirstMessageDirectStart {
		t.Fatalf("codex with prompt_optional lost direct start bit: %+v", optional)
	}
}

func TestTypedLaunchersAgentTypeAndDedup(t *testing.T) {
	list := []proto.Launcher{
		{Name: "omp"},
		{Name: "claude"},
		{Name: "codex", PromptOptional: true},
		{Name: "codex-app", Agent: "codex"},
		{Name: "traex"},
		{Name: "mystery"},
		{Name: "claude", Agent: "ignored-duplicate"},
	}
	got := agentexec.TypedLaunchers(list, nil)
	if len(got) != 6 {
		t.Fatalf("got %d launchers, want 6 deduplicated: %+v", len(got), got)
	}
	wantType := []string{"omp", "claude", "codex", "codex", "traex", "claude"}
	wantDriver := []bool{false, true, true, true, true, false}
	for i, l := range got {
		if l.AgentType != wantType[i] {
			t.Errorf("%s agent_type = %q, want %q", l.Name, l.AgentType, wantType[i])
		}
		if (l.Driver != nil) != wantDriver[i] {
			t.Errorf("%s driver present = %v, want %v", l.Name, l.Driver != nil, wantDriver[i])
		}
	}
	if got[2].Driver == nil || !got[2].Driver.Behaviors.FirstMessageDirectStart {
		t.Fatal("optional codex launcher lost direct-start behavior")
	}
	if got[3].Driver == nil || got[3].Driver.Behaviors.FirstMessageDirectStart {
		t.Fatal("codex-app without prompt_optional kept direct-start behavior")
	}
}
