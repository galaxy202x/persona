package extmgr

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// savedDevicePrograms are the rows an earlier release saved for the three programs, as its database gives them back.
var savedDevicePrograms = map[string]string{
	cuaExtensionID: `{"backend": "auto", "confirm": true, "machines": ["mac", "studio"], "keep_awake": false, "screen_x264": ["studio"], ` +
		`"show_cursor": false, "no_auto_lock": ["mac"]}`,
	egoExtensionID:    `{"confirm": true, "machines": ["mac"]}`,
	iphoneExtensionID: `{"phones": ["dev-a1", "dev-b2"], "confirm": true, "machines": ["mac"], "self_apps": ["app.example.persona"], "self_names": ["Persona"]}`,
}

// deviceProgramsHub is a manager started on store, with the computer mac online.
func deviceProgramsHub(t *testing.T, store *extensionStore) (*Manager, *Machine) {
	t.Helper()
	h := newTestManager(t)
	h.store = store
	startTestExtensions(t, h)
	mac, _ := computerMac(t, h, "mac")
	return h, mac
}

func savedDeviceProgramStore() *extensionStore {
	store := newExtensionStore()
	for id, config := range savedDevicePrograms {
		store.rows[id] = extension.Record{ID: id, Source: extension.SourceBuiltin, Version: "0.0.1", Enabled: true, Config: json.RawMessage(config)}
	}
	return store
}

func (s *extensionStore) row(id string) extension.Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rows[id]
}

// An upgrade reads the rows an earlier release saved and writes none of them: not at the start, while they are read, or
// when the modules go off and on.
func TestDeviceSettingsSurviveUpgrade(t *testing.T) {
	store := savedDeviceProgramStore()
	h, mac := deviceProgramsHub(t, store)
	unchanged := func(when string) {
		t.Helper()
		for id, config := range savedDevicePrograms {
			if row := store.row(id); string(row.Config) != config || !row.Enabled || row.Version != "0.0.1" {
				t.Fatalf("%s: %s was written: %s", when, id, row.Config)
			}
		}
	}
	check := func(when string) {
		t.Helper()
		cua, ego, phone := h.cua(), h.machineExtension(egoExtensionID), h.iphone()
		if !cua.On || !cua.Confirm || cua.awake() || cua.cursor() || !cua.approval() || cua.backend() != "auto" || !slices.Equal(cua.Machines, []string{"mac", "studio"}) ||
			!slices.Equal(cua.NoAutoLock, []string{"mac"}) || !slices.Equal(cua.ScreenX264, []string{"studio"}) {
			t.Fatalf("%s: cua reads %+v", when, cua)
		}
		if !ego.On || !ego.Confirm || !slices.Equal(ego.Machines, []string{"mac"}) {
			t.Fatalf("%s: ego reads %+v", when, ego)
		}
		if !phone.On || !phone.Confirm || !slices.Equal(phone.Machines, []string{"mac"}) || !slices.Equal(phone.Phones, []string{"dev-a1", "dev-b2"}) ||
			!slices.Equal(phone.SelfApps, []string{"app.example.persona"}) || !slices.Equal(phone.SelfNames, []string{"Persona"}) {
			t.Fatalf("%s: iphone reads %+v", when, phone)
		}
		unchanged(when)
	}
	check("after the upgrade")
	if deviceTools(h, "computer_state") == 0 {
		t.Fatal("computer control offers no tool")
	}

	h.SyncModules(moduleswitch.Off(testComputerUseModule, testPhoneExtraModule))
	if h.computerOf(mac) != nil || h.browserOf(mac) != nil || h.iphone().On || deviceTools(h, "computer_state")+deviceTools(h, "browser_run")+deviceTools(h, "iphone_do") != 0 {
		t.Fatal("a tool or an entry stays with the modules off")
	}
	unchanged("with the modules off")
	h.SyncModules(moduleswitch.Set{})
	check("with the modules on again")
	if deviceTools(h, "computer_state") == 0 {
		t.Fatal("the tools do not return with the module")
	}
}

// Each page's switch and an iPhone's consent write the same bytes an earlier release did (the literals are its output),
// so an earlier release reads them after a downgrade, and the extension routes and extension.<id> show them now.
func TestDeviceSettingsWriteTheSameRow(t *testing.T) {
	store := savedDeviceProgramStore()
	h, mac := deviceProgramsHub(t, store)
	mac.mu.Lock()
	mac.iphone = &proto.IPhone{Devices: []proto.IPhoneDevice{testIPhone}}
	mac.mu.Unlock()
	mux := h.routes()
	phone := deviceToken("dev_phone", roleFull)
	for _, step := range []struct{ id, path, token, body, want string }{
		{cuaExtensionID, "/api/v1/machines/mac/computer", h.cfg.Token, `{"no_auto_lock": false}`,
			`{"app_approval":true,"backend":"auto","click_sound":"none","confirm":true,"keep_awake":false,"machines":["mac","studio"],"no_auto_lock":[],"screen_x264":["studio"],"show_cursor":false}`},
		{cuaExtensionID, "/api/v1/machines/mac/computer", h.cfg.Token, `{"enabled": false, "screen_x264": true}`,
			`{"app_approval":true,"backend":"auto","click_sound":"none","confirm":true,"keep_awake":false,"machines":["studio"],"no_auto_lock":[],"screen_x264":["studio","mac"],"show_cursor":false}`},
		{egoExtensionID, "/api/v1/machines/mac/browser", h.cfg.Token, `{"enabled": false}`,
			`{"confirm":true,"machines":[]}`},
		{iphoneExtensionID, "/api/v1/iphone/consent", phone, `{"device": "dev-b2", "allowed": false}`,
			`{"confirm":true,"machines":["mac"],"phones":["dev-a1"],"self_apps":["app.example.persona"],"self_names":["Persona"]}`},
		{iphoneExtensionID, "/api/v1/iphone/consent", phone, `{"device": "dev-c3", "allowed": true, "app": {"bundle_id": "app.example.two", "name": "Persona"}}`,
			`{"confirm":true,"machines":["mac"],"phones":["dev-a1","dev-c3"],"self_apps":["app.example.persona","app.example.two"],"self_names":["Persona"]}`},
		// The extension route saves the whole form; what the iPhones said themselves is put back.
		{iphoneExtensionID, "/api/v1/extensions/iphone/-/config", h.cfg.Token, `{"config": {"machines": [], "confirm": false, "phones": ["dev-x"]}}`,
			`{"confirm":false,"machines":[],"phones":["dev-a1","dev-c3"],"self_apps":["app.example.persona","app.example.two"],"self_names":["Persona"]}`},
	} {
		if code, out := call(t, mux, "PUT", step.path, step.token, step.body); code != 200 {
			t.Fatalf("PUT %s %s: %d %v", step.path, step.body, code, out)
		}
		if row := store.row(step.id); string(row.Config) != step.want || !row.Enabled {
			t.Errorf("PUT %s %s wrote\n%s, want\n%s", step.path, step.body, row.Config, step.want)
		}
	}
	// The old addresses read what the pages wrote.
	_, out := call(t, mux, "GET", "/api/v1/extensions/cua/-/", h.cfg.Token, "")
	config, _ := out["config"].(map[string]any)
	if list, _ := config["machines"].([]any); len(list) != 1 || list[0] != "studio" {
		t.Errorf("the extension route reads %v", out["config"])
	}
	text, err := h.toolPersonaSettings(context.Background(), "server", "s1", json.RawMessage(`{"action":"get","key":"extension.ego"}`))
	if err != nil || !strings.Contains(text, "- machines (") || !strings.Contains(text, "; now []") {
		t.Errorf("extension.ego: %v %s", err, text)
	}
}

// deviceTools counts the assistant's tools named name.
func deviceTools(h *Manager, name string) int {
	n := 0
	for _, tools := range [][]proto.Tool{h.computerTools(), h.browserTools(), h.iphoneTools()} {
		for _, tool := range tools {
			if tool.Name == name {
				n++
			}
		}
	}
	return n
}

// Computer, browser and iPhone control reach what is stored for them through deviceSettings alone.
func TestDeviceSettingsAreReadInOnePlace(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	scanned := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || !strings.HasPrefix(name, "computer") && !strings.HasPrefix(name, "browser") && !strings.HasPrefix(name, "iphone") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		scanned++
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				switch m := sel.Sel.Name; {
				case m == "Config", m == "SavedConfig", m == "ConfigSnapshot", strings.HasPrefix(m, "SaveConfig"), strings.HasPrefix(m, "SetConfig"):
					t.Errorf("%s: %s: read and save a device program's settings through deviceSettings", fset.Position(sel.Pos()), m)
				}
			}
			return true
		})
	}
	if scanned < 3 {
		t.Fatalf("only %d files scanned", scanned)
	}
}
