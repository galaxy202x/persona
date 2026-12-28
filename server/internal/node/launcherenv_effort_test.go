//go:build !node_shard || node_launcher

package node

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// modelDefaultEffortLauncher is a gateway whose two models carry different default thinking levels. The launcher
// itself names no effort, so the session model's own default must reach `personad launch` as --effort.
func modelDefaultEffortLauncher() proto.ManagedLauncher {
	return proto.ManagedLauncher{
		Name: "effort-gateway", Kind: "api", BaseURL: "https://gw.example.com", APIKey: "sk-test-k",
		Model: "model-a",
		Models: []proto.ProviderModel{
			{ID: "model-a", Efforts: []string{"high", "max"}, DefaultEffort: "high"},
			{ID: "model-b", Efforts: []string{"high", "max"}, DefaultEffort: "max"},
			{ID: "model-flat", NoEffort: true},
			{ID: "model-flat-default", NoEffort: true, DefaultEffort: "max"},
		},
	}
}

// The effort `personad launch` passes follows the model the start actually runs: the last --model, a [1m] spelling
// and a tier alias all resolve to that model's DefaultEffort. The launcher's own effort, an explicit caller --effort
// and no-effort models keep their existing precedence.
func TestLauncherEnvEffortFollowsSessionModel(t *testing.T) {
	t.Parallel()
	l := modelDefaultEffortLauncher()
	n := managedNode(l)

	raw, err := json.Marshal(n.launcherEnv(l.Name))
	if err != nil {
		t.Fatal(err)
	}
	var resp launcherEnvResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}

	argv := func(args ...string) []string {
		t.Helper()
		got, err := resp.claudeArgs(args, t.TempDir(), func(msg string) { t.Fatal(msg) })
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	effortFlag := func(a []string) string {
		for i, arg := range a {
			if arg == "--effort" && i+1 < len(a) {
				return a[i+1]
			}
			if strings.HasPrefix(arg, "--effort=") {
				return strings.TrimPrefix(arg, "--effort=")
			}
		}
		return ""
	}

	for _, tc := range []struct {
		name string
		args []string
		want string // "" means no --effort flag
	}{
		{"the default model keeps its default", nil, "high"},
		{"another model uses its own default", []string{"--model", "model-b"}, "max"},
		{"the equals form resolves too", []string{"--model=model-b"}, "max"},
		{"a trailing [1m] marker matches the stored id", []string{"--model", "model-b[1m]"}, "max"},
		{"a model with no default effort adds none", []string{"--model", "model-flat"}, ""},
		{"a no-effort model ignores its reported default", []string{"--model", "model-flat-default"}, ""},
		{"the caller's own --effort wins", []string{"--model", "model-b", "--effort", "low"}, "low"},
		{"the caller's equals form wins", []string{"--model", "model-b", "--effort=low"}, "low"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := argv(tc.args...)
			if v := effortFlag(got); v != tc.want {
				t.Fatalf("effort=%q, want %q (argv %v)", v, tc.want, got)
			}
		})
	}

	// A tier alias resolves through the provider's tier variable to the model it names, and that model's default wins.
	l.OpusModel = "model-b"
	n = managedNode(l)
	raw, err = json.Marshal(n.launcherEnv(l.Name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if got := effortFlag(argv("--model", "opus")); got != "max" {
		t.Fatalf("opus alias effort=%q, want max", got)
	}

	// With no launcher effort and no per-model defaults, behavior is unchanged: no --effort is appended.
	plain := modelDefaultEffortLauncher()
	plain.Models = []proto.ProviderModel{{ID: "model-a"}, {ID: "model-b"}}
	plainNode := managedNode(plain)
	raw, err = json.Marshal(plainNode.launcherEnv(plain.Name))
	if err != nil {
		t.Fatal(err)
	}
	var plainResp launcherEnvResponse
	if err := json.Unmarshal(raw, &plainResp); err != nil {
		t.Fatal(err)
	}
	got, err := plainResp.claudeArgs([]string{"--model", "model-b"}, t.TempDir(), func(msg string) { t.Fatal(msg) })
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(got, "--effort") {
		t.Fatalf("no model defaults: argv %v must not carry --effort", got)
	}

	// A launcher-wide effort stays the starting point for every model and wins over a model default.
	pinned := modelDefaultEffortLauncher()
	pinned.Effort = "low"
	pinnedNode := managedNode(pinned)
	raw, err = json.Marshal(pinnedNode.launcherEnv(pinned.Name))
	if err != nil {
		t.Fatal(err)
	}
	var pinnedResp launcherEnvResponse
	if err := json.Unmarshal(raw, &pinnedResp); err != nil {
		t.Fatal(err)
	}
	got, err = pinnedResp.claudeArgs([]string{"--model", "model-b"}, t.TempDir(), func(msg string) { t.Fatal(msg) })
	if err != nil {
		t.Fatal(err)
	}
	if v := effortFlag(got); v != "low" {
		t.Fatalf("launcher effort wins: effort=%q, want low (argv %v)", v, got)
	}
}

// A local launcher (the computer's own CLI) may still carry its model list and per-model defaults: checkLocal does
// not reject Models and applyProvider persists them. Its argv follows the same session-model rule as a managed one.
func TestLocalLauncherEffortFollowsSessionModel(t *testing.T) {
	t.Parallel()
	l := proto.ManagedLauncher{
		Name: "local-cli", Kind: "launcher", Agent: "claude", Local: true, Program: "claude",
		Model: "model-a",
		Models: []proto.ProviderModel{
			{ID: "model-a", Efforts: []string{"high", "max"}, DefaultEffort: "high"},
			{ID: "model-b", Efforts: []string{"high", "max"}, DefaultEffort: "max"},
		},
	}
	n := managedNode(l)

	raw, err := json.Marshal(n.launcherEnv(l.Name))
	if err != nil {
		t.Fatal(err)
	}
	var resp launcherEnvResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Local {
		t.Fatal("local launcher response lost its local flag")
	}

	argv := func(args ...string) []string {
		t.Helper()
		got, err := resp.claudeArgs(args, t.TempDir(), func(msg string) { t.Fatal(msg) })
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	effortFlag := func(a []string) string {
		for i, arg := range a {
			if arg == "--effort" && i+1 < len(a) {
				return a[i+1]
			}
			if strings.HasPrefix(arg, "--effort=") {
				return strings.TrimPrefix(arg, "--effort=")
			}
		}
		return ""
	}

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"the registered default model", nil, "high"},
		{"the caller's model wins", []string{"--model", "model-b"}, "max"},
		{"the caller's explicit effort wins", []string{"--model", "model-b", "--effort", "low"}, "low"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := argv(tc.args...)
			if v := effortFlag(got); v != tc.want {
				t.Fatalf("local launcher effort=%q, want %q (argv %v)", v, tc.want, got)
			}
		})
	}
}

// The configuration fingerprint must change when a non-default model's reported default effort changes, because a
// running session on that model starts with the level from launchEffort. Launchers with no model default keep the
// exact previous fingerprint (the new map is omitted), so the upgrade itself does not restart them.
func TestManagedClaudeFingerprintFollowsModelDefaultEfforts(t *testing.T) {
	t.Parallel()
	base := proto.ManagedLauncher{
		Name: "p", Kind: "api", BaseURL: "https://gw.example.com", Model: "model-a",
		Models: []proto.ProviderModel{
			{ID: "model-a", DefaultEffort: "high"},
			{ID: "model-b", DefaultEffort: "max"},
		},
	}
	withB := managedClaudeFingerprint(base)
	changed := base
	changed.Models = []proto.ProviderModel{
		{ID: "model-a", DefaultEffort: "high"},
		{ID: "model-b", DefaultEffort: "high"},
	}
	if got := managedClaudeFingerprint(changed); got == withB {
		t.Fatal("fingerprint did not change when model-b's default effort changed")
	}

	// A launcher-wide effort still drives the fingerprint, and a model-less launcher keeps the stable path.
	plain := proto.ManagedLauncher{Name: "p", Kind: "api", BaseURL: "https://gw.example.com", Model: "model-a"}
	effort := plain
	effort.Effort = "high"
	if got := managedClaudeFingerprint(effort); got == managedClaudeFingerprint(plain) {
		t.Fatal("launcher effort must change the fingerprint")
	}
}
