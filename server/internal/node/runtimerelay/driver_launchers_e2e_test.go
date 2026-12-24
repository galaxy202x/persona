package runtimerelay_test

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestDriverDescriptorChangedRefreshesLaunchers drives the real RuntimeHost
// socket and hub RPC path: a direct external runtime registers a custom
// descriptor, launchers.list projects it, and driver.descriptor.changed both
// notifies the hub and makes the next list read return the new presentation.
func TestDriverDescriptorChangedRefreshesLaunchers(t *testing.T) {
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

	changed := make(chan struct{}, 8)
	hub := rpc.New("hub", hubConn)
	hub.OnEvent = func(event string, _ json.RawMessage) {
		if event == "launchers.changed" {
			select {
			case changed <- struct{}{}:
			default:
			}
		}
	}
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
	runtimePeer := rpc.New("external-driver", runtimeConn)
	runtimePeer.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	}
	go func() { _ = runtimePeer.Serve(ctx, runtimeConn) }()

	v1 := &proto.DriverDescriptorWire{
		Version:         1,
		DisplayName:     "Acme Agent v1",
		ExtID:           "acme",
		RuntimeID:       "acme",
		PermissionModes: []proto.DriverPermissionMode{proto.DriverPermissionModeDefault, proto.DriverPermissionModeAcceptEdits},
		EffortLevels:    []proto.DriverEffortLevel{proto.DriverEffortLow, proto.DriverEffortHigh},
		Behaviors:       &proto.DriverBehaviorsWire{FirstMessageDirectStart: true},
	}
	hello := map[string]any{
		"runtime":  "acme",
		"agent":    "acme",
		"name":     "Acme Runtime",
		"launcher": "acme-local",
		"launchers": []map[string]any{
			{"name": "acme-local", "agent": "acme", "display_name": "Acme Local"},
		},
		"caps":   map[string]any{"start": true, "send": true, "interrupt": true, "close": true, "driver_spi": true},
		"driver": v1,
	}
	callCtx, callCancel = context.WithTimeout(ctx, 10*time.Second)
	var helloReply map[string]any
	if err := runtimePeer.Call(callCtx, "runtime.hello", hello, &helloReply); err != nil {
		callCancel()
		t.Fatalf("runtime.hello: %v", err)
	}
	callCancel()

	// The hello itself announces a launcher change. Drain that initial signal
	// so the next wait observes only the descriptor update.
	drainChanges(changed)

	listed := listLaunchers(t, ctx, hub)
	got := findLauncher(listed, "acme-local")
	if got == nil || got.Driver == nil {
		t.Fatalf("custom runtime launcher missing driver in launchers.list: %+v", listed)
	}
	if got.Driver.DisplayName != "Acme Agent v1" || got.Driver.ExtID != "acme" {
		t.Fatalf("initial driver = %+v, want v1/acme", got.Driver)
	}

	v2 := &proto.DriverDescriptorWire{
		Version:         2,
		DisplayName:     "Acme Agent v2",
		ExtID:           "acme",
		RuntimeID:       "acme",
		PermissionModes: []proto.DriverPermissionMode{proto.DriverPermissionModeDefault},
		EffortLevels:    []proto.DriverEffortLevel{proto.DriverEffortHigh},
		Behaviors:       &proto.DriverBehaviorsWire{FirstMessageDirectStart: true, ModelRun: true},
	}
	if err := runtimePeer.Notify("driver.descriptor.changed", map[string]any{"descriptor": v2}); err != nil {
		t.Fatalf("notify descriptor change: %v", err)
	}
	select {
	case <-changed:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for launchers.changed after descriptor update")
	}

	listed = listLaunchers(t, ctx, hub)
	got = findLauncher(listed, "acme-local")
	if got == nil || got.Driver == nil {
		t.Fatalf("custom runtime launcher missing after descriptor update: %+v", listed)
	}
	if got.Driver.DisplayName != "Acme Agent v2" {
		t.Fatalf("updated display name = %q, want Acme Agent v2", got.Driver.DisplayName)
	}
	if len(got.Driver.EffortLevels) != 1 || got.Driver.EffortLevels[0] != proto.DriverEffortHigh {
		t.Fatalf("updated efforts = %v, want [high]", got.Driver.EffortLevels)
	}

	// RuntimeHost detaches the peer on disconnect and revokes the dynamic slot.
	_ = runtimeConn.Close()
	waitForRegistryDescriptor(t, registry, "acme", false)
}

type launcherListReply struct {
	Launchers []proto.Launcher `json:"launchers"`
}

func listLaunchers(t *testing.T, ctx context.Context, hub *rpc.Peer) []proto.Launcher {
	t.Helper()
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var reply launcherListReply
	if err := hub.Call(callCtx, "launchers.list", map[string]any{"cache_only": true}, &reply); err != nil {
		t.Fatalf("launchers.list: %v", err)
	}
	return reply.Launchers
}

func findLauncher(list []proto.Launcher, name string) *proto.Launcher {
	for i := range list {
		if list[i].Name == name {
			return &list[i]
		}
	}
	return nil
}

func drainChanges(ch <-chan struct{}) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func dialRuntimeSocket(t *testing.T, path string) net.Conn {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			return conn
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("dial runtime socket: %v", err)
		}
		select {
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func waitForRegistryDescriptor(t *testing.T, registry *agentexec.Registry, family string, want bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_, ok := registry.DescriptorByFamily(family)
		if ok == want {
			return
		}
		select {
		case <-time.After(20 * time.Millisecond):
		}
	}
	_, ok := registry.DescriptorByFamily(family)
	t.Fatalf("descriptor %s present = %v, want %v", family, ok, want)
}
