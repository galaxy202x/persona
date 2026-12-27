package extmgr

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// allowedIPhoneHub is a manager with phone control set up: the extension on, the computer "mac" chosen and both its
// iPhones consented.
func allowedIPhoneHub(t *testing.T) (*Manager, *Machine, func() []phoneCallSeen) {
	t.Helper()
	h, _ := extensionTestHub(t)
	ctx := context.Background()
	other := proto.IPhoneDevice{ID: "dev-b2", Name: "Other iPhone", ProductType: "iPhone16,2", IOS: "26.0", Connected: true, Ready: true}
	mac, seen := iphoneMac(t, h, "mac", []proto.IPhoneDevice{testIPhone, other}, nil)
	if err := h.extensions.reg.SetEnabled(ctx, iphoneExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, iphoneExtensionID, json.RawMessage(
		`{"machines": ["mac"], "phones": ["dev-a1", "dev-b2"], "self_apps": ["app.example.persona"], "self_names": ["Persona"], "confirm": true}`), "test"); err != nil {
		t.Fatal(err)
	}
	h.refreshIPhoneMacs(ctx)
	if len(h.iphoneTools()) != 3 {
		t.Fatal("set up and on: the tools are offered")
	}
	return h, mac, seen
}

// With the phone-extra module switched off, phone control answers as switched off everywhere, whatever the extension's
// own switch says: the machine, the list, the routes, the tools and a tool called directly. The node is not asked and
// nothing says its version is too old.
func TestIPhoneFollowsPhoneExtraSwitch(t *testing.T) {
	h, mac, seen := allowedIPhoneHub(t)
	ctx := context.Background()
	mux := h.routes()
	phone := deviceToken("dev_phone", roleFull)
	h.SyncModules(moduleswitch.Off(testPhoneExtraModule))
	before := len(seen())

	if p := h.iphoneOf(mac); p != nil {
		t.Errorf("the machine still carries its iPhones: %+v", p)
	}
	if p := h.refreshIPhone(ctx, mac); p != nil {
		t.Errorf("a refresh answers with iPhones: %+v", p)
	}
	if p := shownIPhone(t, h, mac); p != nil {
		t.Errorf("the hub is still told about the iPhones: %+v", p)
	}
	if tools := h.iphoneTools(); tools != nil {
		t.Errorf("the tools are still offered: %v", tools)
	}
	code, out := call(t, mux, "GET", "/api/v1/iphone", phone, "")
	if devs, _ := out["devices"].([]any); code != 200 || out["on"] != false || len(devs) != 0 {
		t.Errorf("the list: %d %v", code, out)
	}
	off := i18n.T(i18n.Default, "hub-iphone.err_off")
	for _, r := range []struct{ method, path, token, body string }{
		{"GET", "/api/v1/machines/mac/iphone", h.cfg.Token, ""},
		{"GET", "/api/v1/machines/mac/iphone?fresh=1", h.cfg.Token, ""},
		{"PUT", "/api/v1/machines/mac/iphone", h.cfg.Token, `{"enabled": false}`},
		{"POST", "/api/v1/machines/mac/iphone/pair", h.cfg.Token, `{"device": "dev-a1"}`},
		{"POST", "/api/v1/machines/mac/iphone/install", h.cfg.Token, ""},
		{"POST", "/api/v1/iphone/try", phone, `{"device": "dev-a1"}`},
		{"PUT", "/api/v1/iphone/consent", phone, `{"device": "dev-c3", "allowed": true}`},
	} {
		if code, out := call(t, mux, r.method, r.path, r.token, r.body); code != 404 || out["error"] != off {
			t.Errorf("%s %s: %d %v", r.method, r.path, code, out)
		}
	}

	// A tool called directly, by a turn that still has it, and a call already past the tool's own check.
	for name, args := range map[string]string{
		"iphone_status": `{}`, "iphone_look": `{}`, "iphone_do": `{"steps": [{"action": "tap", "target": {"n": 1}}]}`,
	} {
		res := h.callIPhoneTool(ctx, "conv1234x", name, json.RawMessage(args))
		text := res.Content[0].Text
		if !res.IsError || !strings.Contains(text, "switched off") || strings.Contains(text, setupLink) || strings.Contains(text, "too old") {
			t.Errorf("%s: %+v", name, res)
		}
	}
	_, err := h.iphoneCall(ctx, mac, proto.IPhoneCall{Device: "dev-a1", Op: "look"})
	if err == nil || iphoneSentOf(err) != proto.IPhoneNotSent || strings.Contains(err.Error(), "too old") {
		t.Errorf("a call to the node: %v", err)
	} else if res := iphoneFailure(err); strings.Contains(res.Content[0].Text, setupLink) {
		t.Errorf("the guided setup cannot finish while the module is off: %+v", res)
	}
	// The guided setup is not offered for the extension's setting either.
	text, err := h.toolPersonaSettings(ctx, "server", "s1", json.RawMessage(`{"action":"get","key":"extension.iphone"}`))
	if err != nil || strings.Contains(text, setupLink) {
		t.Errorf("persona_settings: %v %s", err, text)
	}
	if calls := seen()[before:]; len(calls) != 0 {
		t.Errorf("the node was asked: %+v", calls)
	}
}

// Consent can be withdrawn while the module is off. With the module back on, everything else is as it was: the
// computer, the other iPhone's consent and the settings, with nothing to allow again.
func TestIPhoneConsentWithdrawnWhileModuleOff(t *testing.T) {
	h, mac, _ := allowedIPhoneHub(t)
	ctx := context.Background()
	mux := h.routes()
	phone := deviceToken("dev_phone", roleFull)
	before := h.iphone()
	h.SyncModules(moduleswitch.Off(testPhoneExtraModule))

	code, out := call(t, mux, "PUT", "/api/v1/iphone/consent", phone, `{"device": "dev-b2", "allowed": false}`)
	if code != 200 || out["id"] != "dev-b2" || out["consented"] != false {
		t.Fatalf("withdrawing with the module off: %d %v", code, out)
	}
	if p := h.extensions.reg.Snapshot(iphoneExtensionID); p == nil || !p.Record.Enabled {
		t.Fatal("the module's switch changed the extension's own")
	}

	h.SyncModules(moduleswitch.Set{})
	after := h.iphone()
	if !after.On || !slices.Equal(after.Phones, []string{"dev-a1"}) {
		t.Fatalf("only the withdrawn consent goes: %+v", after)
	}
	if !slices.Equal(after.Machines, before.Machines) || !slices.Equal(after.SelfApps, before.SelfApps) ||
		!slices.Equal(after.SelfNames, before.SelfNames) || after.Confirm != before.Confirm {
		t.Fatalf("settings changed: %+v, were %+v", after, before)
	}
	p := h.iphoneOf(mac)
	if p == nil || !p.Enabled || len(p.Devices) != 2 || !p.Devices[0].Allowed || p.Devices[1].Allowed {
		t.Fatalf("back on: %+v", p)
	}
	if len(h.iphoneTools()) != 3 {
		t.Fatal("back on: the tools return without a new consent")
	}
	if res := h.callIPhoneTool(ctx, "conv1234x", "iphone_look", json.RawMessage(`{}`)); res.IsError {
		t.Fatalf("back on: %+v", res)
	}
}

// Phone control follows what the node says it has, by the rule computer and browser control use
// (TestSurfacesFollowNodeAdvertisedPrograms): a list without iphone has no phone control, an old node that sends no
// list is unknown and keeps it.
func TestIPhoneFollowsNodeAdvertisedPrograms(t *testing.T) {
	for _, tc := range []struct {
		name     string
		programs []string
		handoffs []string
		want     bool
	}{
		{"node lists iphone", []string{"cua", iphoneExtensionID}, nil, true},
		{"node lists other programs", []string{"cua", egoExtensionID}, nil, false},
		{"legacy node sends no list", nil, nil, true},
		{"modern node sends an empty list", []string{}, []string{"imessage"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, mac, _ := allowedIPhoneHub(t)
			mac.mu.Lock()
			mac.info.BuiltinPrograms, mac.info.BuiltinHandoffs = tc.programs, tc.handoffs
			mac.mu.Unlock()
			if got := h.iphoneOf(mac) != nil; got != tc.want {
				t.Errorf("iphoneOf present=%v, want %v", got, tc.want)
			}
			if got := h.iphoneTools() != nil; got != tc.want {
				t.Errorf("iphoneTools present=%v, want %v", got, tc.want)
			}
		})
	}
}
