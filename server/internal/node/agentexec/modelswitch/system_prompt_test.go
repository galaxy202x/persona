package modelswitch

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestExecutionSystemPromptLayerAndFingerprintIsolation(t *testing.T) {
	base := Execution{Model: "m1", SupervisionInstructions: "sup", StyleInstructions: "style"}
	baseFP := FingerprintBytes(base, "m1", proto.ManagedLauncher{}, false)

	// Empty custom prompt preserves SystemLayer and fingerprint byte-for-byte.
	empty := ""
	withEmpty := base.WithSystemPrompt(&empty)
	if !withEmpty.SystemPromptResolved || withEmpty.SystemPrompt != "" {
		t.Fatalf("empty WithSystemPrompt state: %+v", withEmpty)
	}
	if withEmpty.SystemLayer() != base.SystemLayer() {
		t.Fatalf("empty prompt altered SystemLayer: %q vs %q", withEmpty.SystemLayer(), base.SystemLayer())
	}
	if got := FingerprintBytes(withEmpty, "m1", proto.ManagedLauncher{}, false); got != baseFP {
		t.Fatalf("empty prompt altered fingerprint: %s vs %s", got, baseFP)
	}

	// Router SessionProfile alone isolates the execution fingerprint even with an empty prompt.
	routerOnly := base.WithSessionProfile(assistantwire.SessionProfileRouter)
	if !routerOnly.IsRouter() {
		t.Fatal("expected IsRouter() true")
	}
	if got := FingerprintBytes(routerOnly, "m1", proto.ManagedLauncher{}, false); got == baseFP {
		t.Fatal("router session_profile must isolate the execution fingerprint from non-router sessions")
	}

	// Non-empty custom prompt appends after supervision and style and isolates the fingerprint.
	custom := "Router triage rules."
	withCustom := routerOnly.WithSystemPrompt(&custom)
	wantLayer := "sup\n\nstyle\n\nRouter triage rules."
	if got := withCustom.SystemLayer(); got != wantLayer {
		t.Fatalf("SystemLayer = %q, want %q", got, wantLayer)
	}
	if got := FingerprintBytes(withCustom, "m1", proto.ManagedLauncher{}, false); got == baseFP {
		t.Fatal("router custom system_prompt must isolate the execution fingerprint from non-router sessions")
	}

	// Custom prompt alone (ordinary router without supervision or tone card).
	alone := (Execution{}).WithSystemPrompt(&custom)
	if got := alone.SystemLayer(); got != custom {
		t.Fatalf("alone SystemLayer = %q, want %q", got, custom)
	}
}

func TestResolveRuntimeSystemPromptFailClosedOnStartResumeAndSwitch(t *testing.T) {
	// Supported runtime passes through requested or stored prompt.
	prompt, unsupported := ResolveRuntimeSystemPrompt(true, false, "Router rules", "")
	if prompt != "Router rules" || unsupported {
		t.Fatalf("supported start: prompt=%q unsupported=%v", prompt, unsupported)
	}
	prompt, unsupported = ResolveRuntimeSystemPrompt(true, false, "", "Stored router rules")
	if prompt != "Stored router rules" || unsupported {
		t.Fatalf("supported resume: prompt=%q unsupported=%v", prompt, unsupported)
	}

	// Unsupported runtime refuses whenever requested OR stored prompt is non-empty (start, resume, or model switch).
	prompt, unsupported = ResolveRuntimeSystemPrompt(false, false, "Router rules", "")
	if prompt != "" || !unsupported {
		t.Fatalf("unsupported requested prompt must fail closed: prompt=%q unsupported=%v", prompt, unsupported)
	}
	prompt, unsupported = ResolveRuntimeSystemPrompt(false, false, "", "Stored router rules")
	if prompt != "" || !unsupported {
		t.Fatalf("unsupported stored prompt on resume/switch must fail closed: prompt=%q unsupported=%v", prompt, unsupported)
	}

	// Unsupported runtime without any custom prompt degrades cleanly.
	prompt, unsupported = ResolveRuntimeSystemPrompt(false, false, "", "")
	if prompt != "" || unsupported {
		t.Fatalf("unsupported empty prompt should degrade cleanly: prompt=%q unsupported=%v", prompt, unsupported)
	}

	// Guests and visitors never receive custom system prompts.
	prompt, unsupported = ResolveRuntimeSystemPrompt(true, true, "Router rules", "Stored")
	if prompt != "" || unsupported {
		t.Fatalf("guest/visitor isolation violated: prompt=%q unsupported=%v", prompt, unsupported)
	}
}

func TestRouterSessionStateModeSandboxAndDecode(t *testing.T) {
	// New router start is allowed; stored router stays router; existing non-router cannot switch in place.
	if ok, err := ResolveRouterSessionState(assistantwire.SessionProfileRouter, "", false); err != nil || !ok {
		t.Fatalf("new router start: ok=%v err=%v", ok, err)
	}
	if ok, err := ResolveRouterSessionState(assistantwire.SessionProfileDefault, "router", true); err != nil || !ok {
		t.Fatalf("stored router must stay router: ok=%v err=%v", ok, err)
	}
	if _, err := ResolveRouterSessionState(assistantwire.SessionProfileRouter, "", true); err == nil {
		t.Fatal("existing non-router session must not switch to router in place")
	}

	// Router permission mode defaults to default and refuses bypassPermissions escalation.
	if mode, err := ResolveRouterMode(true, "", false); err != nil || mode != proto.ModeDefault {
		t.Fatalf("router implicit mode: mode=%q err=%v", mode, err)
	}
	if mode, err := ResolveRouterMode(true, proto.ModeBypass, false); err != nil || mode != proto.ModeDefault {
		t.Fatalf("router inherited bypass must clamp to default: mode=%q err=%v", mode, err)
	}
	if _, err := ResolveRouterMode(true, proto.ModeBypass, true); err == nil {
		t.Fatal("explicit bypassPermissions on router must be refused")
	}

	// DecodeAssistantModel preserves both session_profile and system_prompt across recovery.
	raw := json.RawMessage(`{"launcher":"claude","model":"m1","session_profile":"router","system_prompt":"Framed rules"}`)
	launcher, exec, err := DecodeAssistantModel(raw, nil)
	if err != nil || launcher != "claude" || !exec.IsRouter() || exec.SystemPrompt != "Framed rules" {
		t.Fatalf("DecodeAssistantModel: launcher=%q exec=%+v err=%v", launcher, exec, err)
	}
}

func TestUnknownSessionProfileFailsClosedOnNodeRecovery(t *testing.T) {
	// Stored unknown non-empty profile must fail closed, never fall back to ordinary.
	if router, err := ResolveRouterSessionState(assistantwire.SessionProfileDefault, "future-restricted", true); err == nil || router {
		t.Fatalf("ResolveRouterSessionState(stored=future-restricted) = (%v, %v), want error", router, err)
	}
	// Requested unknown non-empty profile must fail closed.
	if router, err := ResolveRouterSessionState(assistantwire.SessionProfile("future-restricted"), "", false); err == nil || router {
		t.Fatalf("ResolveRouterSessionState(requested=future-restricted) = (%v, %v), want error", router, err)
	}
	// WithSessionProfile must preserve an unknown profile so ResolveRouterSessionState sees and rejects it.
	exec := (Execution{}).WithSessionProfile(assistantwire.SessionProfile("future-restricted"))
	if exec.SessionProfile != assistantwire.SessionProfile("future-restricted") {
		t.Fatalf("WithSessionProfile dropped unknown profile: got %q", exec.SessionProfile)
	}
	if _, err := ResolveRouterSessionState(exec.SessionProfile, "", false); err == nil {
		t.Fatal("expected preserved unknown profile to fail closed in ResolveRouterSessionState")
	}
	// DecodeAssistantModel must reject an unknown non-empty session_profile from a newer manager.
	raw := json.RawMessage(`{"launcher":"claude","model":"m1","session_profile":"future-restricted"}`)
	if _, _, err := DecodeAssistantModel(raw, nil); err == nil {
		t.Fatal("DecodeAssistantModel accepted unknown session_profile future-restricted")
	}
	// Empty/default profile keeps ordinary behavior.
	if router, err := ResolveRouterSessionState(assistantwire.SessionProfileDefault, "", true); err != nil || router {
		t.Fatalf("ordinary session = (%v, %v), want (false, nil)", router, err)
	}
}

func TestDecodeAssistantModelCategories(t *testing.T) {
	t.Run("attested categories", func(t *testing.T) {
		raw := json.RawMessage(`{"launcher":"claude","origin_known":true,"categories":["health","finance"]}`)
		_, exec, err := DecodeAssistantModel(raw, nil)
		if err != nil {
			t.Fatalf("DecodeAssistantModel: %v", err)
		}
		if exec.Categories == nil || len(*exec.Categories) != 2 || (*exec.Categories)[0] != "health" || (*exec.Categories)[1] != "finance" || exec.CategoriesUnknown {
			t.Fatalf("categories = %v unknown=%v, want [health finance] false", exec.Categories, exec.CategoriesUnknown)
		}
	})

	t.Run("empty categories list is explicit general", func(t *testing.T) {
		raw := json.RawMessage(`{"launcher":"claude","origin_known":true,"categories":[]}`)
		_, exec, err := DecodeAssistantModel(raw, nil)
		if err != nil {
			t.Fatalf("DecodeAssistantModel: %v", err)
		}
		if exec.Categories == nil || len(*exec.Categories) != 0 || exec.CategoriesUnknown {
			t.Fatalf("categories = %v unknown=%v, want non-nil empty slice false", exec.Categories, exec.CategoriesUnknown)
		}
	})

	t.Run("categories_unknown", func(t *testing.T) {
		raw := json.RawMessage(`{"launcher":"claude","origin_known":true,"categories_unknown":true}`)
		_, exec, err := DecodeAssistantModel(raw, nil)
		if err != nil {
			t.Fatalf("DecodeAssistantModel: %v", err)
		}
		if exec.Categories != nil || !exec.CategoriesUnknown {
			t.Fatalf("categories = %v unknown=%v, want nil true", exec.Categories, exec.CategoriesUnknown)
		}
	})

	t.Run("empty reply leaves categories nil and not unknown", func(t *testing.T) {
		raw := json.RawMessage(`{}`)
		_, exec, err := DecodeAssistantModel(raw, nil)
		if err != nil {
			t.Fatalf("DecodeAssistantModel: %v", err)
		}
		if exec.Categories != nil || exec.CategoriesUnknown {
			t.Fatalf("categories = %v unknown=%v, want nil false", exec.Categories, exec.CategoriesUnknown)
		}
	})
}
