package assistant

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A manager.json that stops reading while the manager runs keeps the sections it last read: the next hello does not
// fall back to the bare defaults. And a manager does not start with one whose hello sections do not fit.
func TestOwnConfigKeepsTheLastThatRead(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "manager.json")
	if err := os.WriteFile(file, []byte(`{"assistant":{"owner":"Example"},"kb":{"enabled":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b := NewBusHub(BusOptions{ConfigFile: file, Logf: t.Logf})
	if h := b.setHello(Hello{}); h.Owner != "Example" || h.KB == nil || !h.KB.Off {
		t.Fatalf("first hello %+v", h)
	}
	if err := os.WriteFile(file, []byte(`{"assistant":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if h := b.setHello(Hello{}); h.Owner != "Example" || h.KB == nil || !h.KB.Off {
		t.Fatalf("after a bad edit %+v", h)
	}
	if err := os.WriteFile(file, []byte(`{"assistant":{"owner":"Other"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if h := b.setHello(Hello{}); h.Owner != "Other" || h.KB.Off {
		t.Fatalf("fixed %+v", h)
	}
	if err := os.WriteFile(file, []byte(`{"agents":{"triage":"often"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := moveConfig(dir, file, nil, t.Logf); err == nil {
		t.Fatal("a manager started with agents of the wrong shape")
	}
}

func (b *BusHub) setHello(h Hello) Hello {
	b.sourceMu.Lock()
	defer b.sourceMu.Unlock()
	h, _ = b.mergeHello(context.Background(), nil, h, false)
	b.markHelloed()
	return h
}

// kb.speaker_turns_import defaults to false, is read once when the manager starts, and does not change if
// manager.json is edited while running or when a new hello arrives.
func TestSpeakerTurnsImportReadAtStart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "manager.json")
	bOff := NewBusHub(BusOptions{ConfigFile: file, Logf: t.Logf})
	svcOff := New(Options{Hub: bOff, Logf: t.Logf})
	if bOff.speakerTurnsImport || svcOff.speakerTurnsImport.Load() || (recordingHost{s: svcOff}).MeetingPolicy(context.Background()).SpeakerTurnsImport {
		t.Fatal("kb.speaker_turns_import defaulted to true")
	}
	// Editing manager.json after start and processing a hello must not flip the switch on.
	if err := os.WriteFile(file, []byte(`{"kb":{"speaker_turns_import":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bOff.setHello(Hello{})
	if bOff.speakerTurnsImport || svcOff.speakerTurnsImport.Load() || (recordingHost{s: svcOff}).MeetingPolicy(context.Background()).SpeakerTurnsImport {
		t.Fatal("editing manager.json after start turned kb.speaker_turns_import on")
	}

	// Starting a fresh manager with kb.speaker_turns_import: true enables it, and clearing manager.json while
	// running does not turn it off until restart.
	bOn := NewBusHub(BusOptions{ConfigFile: file, Logf: t.Logf})
	svcOn := New(Options{Hub: bOn, Logf: t.Logf})
	if !bOn.speakerTurnsImport || !svcOn.speakerTurnsImport.Load() || !(recordingHost{s: svcOn}).MeetingPolicy(context.Background()).SpeakerTurnsImport {
		t.Fatal("kb.speaker_turns_import: true was not read at start")
	}
	if err := os.WriteFile(file, []byte(`{"kb":{"speaker_turns_import":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bOn.setHello(Hello{})
	if !bOn.speakerTurnsImport || !svcOn.speakerTurnsImport.Load() || !(recordingHost{s: svcOn}).MeetingPolicy(context.Background()).SpeakerTurnsImport {
		t.Fatal("editing manager.json after start turned kb.speaker_turns_import off")
	}
}

// The optional "todos" section defaults to nil (every switch off) when omitted, and overlays cleanly onto Hello when
// present in manager.json.
func TestOwnConfigTodosDefaultsAndOverlay(t *testing.T) {
	// Missing todos section: all switches default to false and timeout defaults to 5s.
	emptyFile := filepath.Join(t.TempDir(), "manager.json")
	if err := os.WriteFile(emptyFile, []byte(`{"assistant":{"owner":"Example"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := ownconfig.Read(emptyFile, maxSupervisionBatchMinutes)
	if err != nil {
		t.Fatal(err)
	}
	h := c.Over(Hello{})
	if h.Todos != nil || h.Todos.SoftBindingOn() || h.Todos.AllowMultiAgentReuseOn() {
		t.Fatalf("expected nil/off todos config, got %+v", h.Todos)
	}
	var nilBridge *assistantwire.DecisionBridgeConfig
	if nilBridge.On() || nilBridge.SyncApprovalsOn() || nilBridge.SyncTodoDecisionsOn() ||
		nilBridge.Timeout() != assistantwire.DefaultDecisionBridgeTimeout {
		t.Fatalf("unexpected nil bridge defaults")
	}

	// Explicit todos section in manager.json overlays onto Hello.
	cfgFile := filepath.Join(t.TempDir(), "manager.json")
	cfgJSON := `{
		"todos": {
			"soft_binding": true,
			"allow_multi_agent_reuse": true,
			"decision_bridge": {
				"enabled": true,
				"endpoint": "http://127.0.0.1:8790/api/cockpit/decision/approve",
				"token_file": "/tmp/example.token",
				"timeout_ms": 2500,
				"sync_approvals": true,
				"sync_todo_decisions": true
			}
		}
	}`
	if err := os.WriteFile(cfgFile, []byte(cfgJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = ownconfig.Read(cfgFile, maxSupervisionBatchMinutes)
	if err != nil {
		t.Fatal(err)
	}
	h = c.Over(Hello{})
	if !h.Todos.SoftBindingOn() || !h.Todos.AllowMultiAgentReuseOn() {
		t.Fatalf("todos switches not enabled: %+v", h.Todos)
	}
	b := h.Todos.DecisionBridge
	if !b.On() || !b.SyncApprovalsOn() || !b.SyncTodoDecisionsOn() ||
		b.Endpoint != "http://127.0.0.1:8790/api/cockpit/decision/approve" ||
		b.TokenFile != "/tmp/example.token" ||
		b.Timeout().Milliseconds() != 2500 {
		t.Fatalf("decision_bridge overlay mismatch: %+v", b)
	}
}

// Invalid opt-in values must fail through the current manager config reader instead of silently enabling behavior.
func TestOwnConfigTodosRejectsInvalidTypes(t *testing.T) {
	for _, section := range []string{
		`{"soft_binding":"true"}`,
		`{"allow_multi_agent_reuse":1}`,
		`{"decision_bridge":{"enabled":"true"}}`,
		`{"decision_bridge":{"sync_approvals":1}}`,
		`{"decision_bridge":{"sync_todo_decisions":"false"}}`,
		`{"decision_bridge":{"timeout_ms":"2500"}}`,
	} {
		t.Run(section, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "manager.json")
			if err := os.WriteFile(file, []byte(`{"todos":`+section+`}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ownconfig.Read(file, maxSupervisionBatchMinutes); err == nil {
				t.Fatal("invalid todos config was accepted")
			}
		})
	}
}
