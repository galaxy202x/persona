package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type recordedModelInvoke struct {
	Launcher  string `json:"launcher"`
	Model     string `json:"model"`
	Prompt    string `json:"prompt"`
	System    string `json:"system"`
	Effort    string `json:"effort"`
	TimeoutMS int    `json:"timeout_ms"`
}

// TestDynamicModelRunReachesDriverInvoke drives the real RuntimeHost socket,
// node RPC and bridge registration. The node must mark the launcher itself and
// dispatch the run through driver.invoke, not a built-in CLI family.
func TestDynamicModelRunReachesDriverInvoke(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PERSONA_HOME", "")
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(home, "herdr.sock"))

	cfg := node.LocalConfig{
		DataDir:     filepath.Join(home, ".persona"),
		AttachPath:  filepath.Join(home, "attach.sock"),
		HookPath:    filepath.Join(home, "hook.sock"),
		RuntimePath: filepath.Join(home, "runtime.sock"),
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	transport, err := node.OpenResidentTransport(ctx, cfg)
	if err != nil {
		t.Fatalf("open resident transport: %v", err)
	}
	defer transport.Close()

	registry := &agentexec.Registry{}
	if err := agentexec.RegisterBuiltins(registry); err != nil {
		t.Fatalf("register builtins: %v", err)
	}
	rh := node.NewRuntimeHost("test", cfg.DataDir, cfg.RuntimePath)
	rh.SetDriverRegistry(registry)

	hubConn, nodeConn := net.Pipe()
	extra := make(chan net.Conn, 1)
	extra <- nodeConn
	doneAttach := make(chan struct{})
	go func() {
		defer close(doneAttach)
		_ = node.AttachWithTransport(ctx, func() (*node.Node, error) {
			n, err := node.New("test")
			if err == nil {
				n.SetDriverRegistry(registry)
			}
			return n, err
		}, extra, rh, transport)
	}()

	hub := rpc.New("hub", hubConn)
	hub.Cancels = map[string]bool{"model.run": true}
	hub.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
		return map[string]any{}, nil
	}
	doneHub := make(chan struct{})
	go func() {
		defer close(doneHub)
		_ = hub.Serve(ctx, hubConn)
	}()
	defer func() {
		cancel()
		_ = hubConn.Close()
		_ = nodeConn.Close()
		transport.Close()
		select {
		case <-doneAttach:
		case <-time.After(5 * time.Second):
		}
		select {
		case <-doneHub:
		case <-time.After(5 * time.Second):
		}
	}()

	callCtx, callCancel := context.WithTimeout(ctx, 10*time.Second)
	var bindReply map[string]any
	if err := hub.Call(callCtx, "launchers.list", map[string]any{"cache_only": true}, &bindReply); err != nil {
		callCancel()
		t.Fatalf("bind node with launchers.list: %v", err)
	}
	callCancel()

	runtimeConn := dialRuntimeSocket(t, cfg.RuntimePath)
	defer runtimeConn.Close()
	runtimePeer := rpc.New("model-driver", runtimeConn)
	invokes := make(chan recordedModelInvoke, 4)
	invokeStarted := make(chan struct{}, 1)
	invokeCanceled := make(chan struct{}, 1)
	runtimePeer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "driver.invoke":
			var req recordedModelInvoke
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
			invokes <- req
			if req.Prompt == "block-until-cancel" {
				invokeStarted <- struct{}{}
				<-ctx.Done()
				invokeCanceled <- struct{}{}
				return nil, ctx.Err()
			}
			return map[string]any{"ok": true, "text": "dynamic answer", "model": "ext.acme.myagent"}, nil
		case "session.start":
			return nil, errors.New("start reached selected runtime")
		default:
			return map[string]any{"ok": true}, nil
		}
	}
	go func() { _ = runtimePeer.Serve(ctx, runtimeConn) }()

	descriptor := &proto.DriverDescriptorWire{
		Version:      1,
		DisplayName:  "Acme Model Driver",
		ExtID:        "acme",
		RuntimeID:    "ext.acme.myagent",
		EffortLevels: []proto.DriverEffortLevel{proto.DriverEffortHigh},
		Uses:         &proto.DriverUsesWire{ModelInvocation: true},
		Behaviors:    &proto.DriverBehaviorsWire{ModelRun: true},
	}
	hello := map[string]any{
		"runtime":  "ext.acme.myagent",
		"agent":    "acme",
		"name":     "Acme Model Runtime",
		"launcher": "ext.acme.myagent",
		"launchers": []map[string]any{
			{"name": "ext.acme.myagent", "agent": "acme", "display_name": "Acme Model"},
		},
		"caps":   map[string]any{"start": true, "send": true, "interrupt": true, "close": true, "driver_spi": true},
		"driver": descriptor,
	}
	callCtx, callCancel = context.WithTimeout(ctx, 10*time.Second)
	var helloReply map[string]any
	if err := runtimePeer.Call(callCtx, "runtime.hello", hello, &helloReply); err != nil {
		callCancel()
		t.Fatalf("runtime.hello: %v", err)
	}
	callCancel()

	listed := listLaunchers(t, ctx, hub)
	launcher := findLauncher(listed, "ext.acme.myagent")
	if launcher == nil || !launcher.ModelRun {
		t.Fatalf("verified dynamic launcher ModelRun = %v, want true: %+v", launcher, listed)
	}

	callCtx, callCancel = context.WithTimeout(ctx, 20*time.Second)
	var answer proto.ModelRunAnswer
	err = hub.Call(callCtx, "model.run", map[string]any{
		"launcher":   "ext.acme.myagent",
		"model":      "ext.acme.myagent",
		"prompt":     "hello driver",
		"system":     "be concise",
		"effort":     "high",
		"timeout_ms": 900000,
	}, &answer)
	callCancel()
	if err != nil {
		t.Fatalf("model.run: %v", err)
	}
	if answer.Text != "dynamic answer" || answer.Model != "ext.acme.myagent" {
		t.Fatalf("model.run answer = %+v", answer)
	}
	select {
	case req := <-invokes:
		if req.Launcher != "ext.acme.myagent" || req.Model != "ext.acme.myagent" || req.Prompt != "hello driver" || req.System != "be concise" || req.Effort != "high" {
			t.Fatalf("driver.invoke request = %+v", req)
		}
		if req.TimeoutMS <= 0 || req.TimeoutMS > 600000 {
			t.Fatalf("driver.invoke timeout_ms = %d, want remaining node deadline capped at 600000", req.TimeoutMS)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("model.run did not reach driver.invoke")
	}

	callCtx, callCancel = context.WithTimeout(ctx, 10*time.Second)
	err = hub.Call(callCtx, "model.run", map[string]any{
		"launcher": "ext.acme.myagent",
		"prompt":   "unsupported effort",
		"effort":   "low",
	}, &answer)
	callCancel()
	if err == nil {
		t.Fatal("model.run accepted an effort absent from the dynamic descriptor")
	}
	select {
	case req := <-invokes:
		t.Fatalf("invalid effort reached driver.invoke: %+v", req)
	default:
	}

	callCtx, callCancel = context.WithTimeout(ctx, 10*time.Second)
	var options map[string]any
	if err := hub.Call(callCtx, "session.start.options", map[string]any{"name": "ext.acme.myagent"}, &options); err != nil {
		callCancel()
		t.Fatalf("runtime-owned namespaced launcher was rejected by start options: %v", err)
	}
	callCancel()

	callCtx, callCancel = context.WithTimeout(ctx, 10*time.Second)
	var started map[string]any
	err = hub.Call(callCtx, "session.start.work", map[string]any{
		"cwd": home, "workspace_id": "w1", "launcher": "ext.acme.myagent", "agent_type": "acme", "prompt": "start", "async": true,
	}, &started)
	callCancel()
	if err == nil || !strings.Contains(err.Error(), "start reached selected runtime") {
		t.Fatalf("work start did not pass launcher validation and reach runtime: %v", err)
	}

	runCtx, runCancel := context.WithCancel(ctx)
	runErr := make(chan error, 1)
	go func() {
		var answer proto.ModelRunAnswer
		runErr <- hub.Call(runCtx, "model.run", map[string]any{
			"launcher": "ext.acme.myagent", "prompt": "block-until-cancel",
		}, &answer)
	}()
	select {
	case <-invokeStarted:
	case <-time.After(5 * time.Second):
		runCancel()
		t.Fatal("blocking driver.invoke did not start")
	}
	runCancel()
	select {
	case <-invokeCanceled:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelling model.run did not cancel the runtime driver.invoke")
	}
	select {
	case err := <-runErr:
		if err == nil {
			t.Fatal("cancelled model.run returned success")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled model.run did not return")
	}

	_ = runtimeConn.Close()
	waitForRegistryDescriptor(t, registry, "ext.acme.myagent", false)
	if _, _, _, ok := agentexec.LookupDynamicModelInvoker(registry, "ext.acme.myagent", "acme"); ok {
		t.Fatal("dynamic model invoker remained admitted after runtime disconnect")
	}
}
