package node

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// A Cursor runtime modes readback applies model and effort independently: a
// model-only report clears the effort, an effort-only report keeps the model.
func TestCursorPartialSelection(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["name"], hello["launcher"], hello["agent"] = "cursor-cli", "Cursor CLI", "cursor", cursorAgent
	hello["caps"].(map[string]any)["modes"] = true
	hello["caps"].(map[string]any)["model"] = true
	host := dialRuntime(t, n, hello)
	id := "cursor-rt-partial"
	n.state.put(id, sessionState{Launcher: cursorAgent, Cwd: "/tmp/proj", AppMode: proto.ModeDefault, Model: "m1", ModelEffort: "high"})
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.modes" {
			return map[string]any{"model": "m2"}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	conn := n.runtimes.ready()[0]
	call := func(params map[string]any) {
		b, _ := json.Marshal(params)
		if _, err, handled := n.runtimeHandle(t.Context(), conn, "session.modes", b); !handled || err != nil {
			t.Fatalf("runtimeHandle session.modes = handled=%v err=%v", handled, err)
		}
	}
	call(map[string]any{"session_id": id, "model": "m2"})
	if st, ok := n.state.get(id); !ok || st.Model != "m2" || st.ModelEffort != "" {
		t.Fatalf("model-only readback = %+v ok=%v", st, ok)
	}
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.modes" {
			return map[string]any{"effort": "low"}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	call(map[string]any{"session_id": id, "effort": "low"})
	if st, ok := n.state.get(id); !ok || st.Model != "m2" || st.ModelEffort != "low" {
		t.Fatalf("effort-only readback = %+v ok=%v", st, ok)
	}
}

func TestAutoDegradedEndToEnd(t *testing.T) {
	t.Run("assistant start auto degraded vs native bypass and mode clear", func(t *testing.T) {
		n, hub := runtimeNode(t)
		assistantHub(hub)
		hello := assistantRuntimeHello()
		hello["runtime"], hello["name"], hello["launcher"], hello["agent"] = "agy", "Antigravity", "agy", "agy"
		hello["caps"].(map[string]any)["modes"] = true
		host := dialRuntime(t, n, hello)
		cwd := identity.AssistantDir(n.home)
		nextID := "agy-degraded-1"
		host.answer = func(method string, params json.RawMessage) (any, error) {
			switch method {
			case "session.start":
				return map[string]any{"session": map[string]any{
					"session_id": nextID, "cwd": cwd, "status": "idle", "agent": "agy",
					"permission_mode": proto.ModeBypass,
					"capabilities": map[string]any{
						"rewind":           false,
						"permission_modes": []string{proto.ModeDefault, "acceptEdits", proto.ModePlan, proto.ModeBypass},
					},
				}}, nil
			case "session.modes":
				var p struct {
					PermissionMode string `json:"permission_mode"`
				}
				_ = json.Unmarshal(params, &p)
				if p.PermissionMode == "auto" {
					return map[string]any{"permission_mode": proto.ModeBypass}, nil
				}
				return map[string]any{"permission_mode": p.PermissionMode}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		}

		// 1. Explicit "auto" degraded to bypassPermissions sets AutoDegraded=true and persists it.
		if _, err := nodeCall(t, n, "assistant.send", map[string]any{
			"cwd": cwd, "launcher": "agy", "text": "hello",
			"permission_mode": "auto", "permission_mode_explicit": true,
		}); err != nil {
			t.Fatalf("assistant.send(auto): %v", err)
		}
		if !n.autoDegradedOf("agy-degraded-1") {
			t.Fatalf("expected autoDegradedOf=true after auto start degraded to bypass")
		}
		if st, _ := n.state.get("agy-degraded-1"); !st.AutoDegraded {
			t.Fatalf("expected persisted st.AutoDegraded=true, got %+v", st)
		}

		// 2. Native/explicit bypassPermissions start keeps AutoDegraded=false.
		nextID = "agy-native-bypass-1"
		if _, err := nodeCall(t, n, "assistant.send", map[string]any{
			"cwd": cwd, "launcher": "agy", "text": "hello",
			"permission_mode": proto.ModeBypass, "permission_mode_explicit": true,
		}); err != nil {
			t.Fatalf("assistant.send(bypass): %v", err)
		}
		if n.autoDegradedOf("agy-native-bypass-1") {
			t.Fatalf("native bypass start unexpectedly set auto_degraded=true")
		}
		if st, _ := n.state.get("agy-native-bypass-1"); st.AutoDegraded {
			t.Fatalf("native bypass start persisted AutoDegraded=true: %+v", st)
		}

		// 3. Explicitly choosing bypassPermissions on the degraded session clears AutoDegraded.
		if _, err := nodeCall(t, n, "session.modes", map[string]any{
			"session_id": "agy-degraded-1", "permission_mode": proto.ModeBypass,
		}); err != nil {
			t.Fatalf("session.modes(bypass): %v", err)
		}
		if n.autoDegradedOf("agy-degraded-1") {
			t.Fatalf("explicit bypassPermissions did not clear auto_degraded")
		}

		// 4. Re-requesting auto re-flags AutoDegraded; switching to default clears it.
		if _, err := nodeCall(t, n, "session.modes", map[string]any{
			"session_id": "agy-degraded-1", "permission_mode": "auto",
		}); err != nil {
			t.Fatalf("session.modes(auto): %v", err)
		}
		if !n.autoDegradedOf("agy-degraded-1") {
			t.Fatalf("auto degradation via session.modes did not set auto_degraded")
		}
		if _, err := nodeCall(t, n, "session.modes", map[string]any{
			"session_id": "agy-degraded-1", "permission_mode": proto.ModeDefault,
		}); err != nil {
			t.Fatalf("session.modes(default): %v", err)
		}
		if n.autoDegradedOf("agy-degraded-1") {
			t.Fatalf("switching to default did not clear auto_degraded")
		}
	})

	t.Run("recordAgyRuntimeStart and external session non-fabrication", func(t *testing.T) {
		n, _ := runtimeNode(t)
		h := &runtimeConn{hello: runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent}}

		nativeBypass := &proto.Session{SessionID: "agy-rt-native", Agent: agyAgent, PermissionMode: proto.ModeBypass}
		n.recordAgyRuntimeStart(h, nativeBypass, runtimeStartParams{Cwd: "/tmp/proj", Launcher: agyAgent, PermissionMode: proto.ModeBypass}, readonlyStartEvidence{})
		if nativeBypass.AutoDegraded || n.autoDegradedOf(nativeBypass.SessionID) {
			t.Fatalf("native bypass runtime start unexpectedly flagged auto_degraded")
		}

		degraded := &proto.Session{SessionID: "agy-rt-degraded", Agent: agyAgent, PermissionMode: proto.ModeBypass}
		n.recordAgyRuntimeStart(h, degraded, runtimeStartParams{Cwd: "/tmp/proj", Launcher: agyAgent, PermissionMode: "auto"}, readonlyStartEvidence{})
		if !degraded.AutoDegraded || !n.autoDegradedOf(degraded.SessionID) {
			t.Fatalf("degraded auto runtime start was not flagged auto_degraded")
		}
		// Reset in-memory n.modes to simulate restart: persisted state still reports auto_degraded=true.
		n.mu.Lock()
		n.modes = map[string]sessionModes{}
		n.mu.Unlock()
		if !n.autoDegradedOf(degraded.SessionID) {
			t.Fatalf("auto_degraded did not survive in-memory n.modes reset")
		}

		// External session without state record stays in-memory only (no fabricated personaStart).
		n.setAutoDegraded("agy-external-1", true)
		if !n.autoDegradedOf("agy-external-1") {
			t.Fatalf("in-memory auto_degraded not recorded")
		}
		if _, ok := n.state.personaStart("agy-external-1"); ok {
			t.Fatalf("setAutoDegraded fabricated personaStart for external session")
		}
	})

	t.Run("non-assistant runtime session.modes sets and clears auto_degraded", func(t *testing.T) {
		n, _ := runtimeNode(t)
		hello := assistantRuntimeHello()
		hello["runtime"], hello["name"], hello["launcher"], hello["agent"] = agyRuntimeID, "Antigravity", "agy", agyAgent
		hello["caps"].(map[string]any)["modes"] = true
		host := dialRuntime(t, n, hello)
		n.state.put("agy-rt-mode-1", sessionState{Launcher: agyAgent, Cwd: "/tmp/proj", AppMode: proto.ModeDefault})
		host.answer = func(method string, params json.RawMessage) (any, error) {
			if method != "session.modes" {
				return map[string]any{"ok": true}, nil
			}
			var p struct {
				PermissionMode string `json:"permission_mode"`
			}
			_ = json.Unmarshal(params, &p)
			if p.PermissionMode == "auto" {
				return map[string]any{"permission_mode": proto.ModeBypass}, nil
			}
			return map[string]any{"permission_mode": p.PermissionMode}, nil
		}
		ready := n.runtimes.ready()
		var conn *runtimeConn
		if len(ready) > 0 {
			conn = ready[0]
		}
		if conn == nil {
			t.Fatalf("runtime %q not registered", agyRuntimeID)
		}
		callModes := func(mode string) {
			b, _ := json.Marshal(map[string]any{"session_id": "agy-rt-mode-1", "permission_mode": mode})
			if _, err, handled := n.runtimeHandle(context.Background(), conn, "session.modes", b); !handled || err != nil {
				t.Fatalf("runtimeHandle session.modes(%q): handled=%v err=%v", mode, handled, err)
			}
		}
		callModes("auto")
		if !n.autoDegradedOf("agy-rt-mode-1") {
			t.Fatalf("expected auto_degraded=true after runtime auto degrade")
		}
		callModes(proto.ModeBypass)
		if n.autoDegradedOf("agy-rt-mode-1") {
			t.Fatalf("expected auto_degraded=false after explicit bypassPermissions")
		}
		callModes("auto")
		callModes(proto.ModeDefault)
		if n.autoDegradedOf("agy-rt-mode-1") {
			t.Fatalf("expected auto_degraded=false after default")
		}
	})
}
