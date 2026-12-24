package orchestrator

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/remotedriver"
	"github.com/nwverse/persona/server/internal/proto"
)

type driverUsageReaderFunc func(context.Context, proto.Launcher) ([]proto.UsageNodeAccount, error)

func (f driverUsageReaderFunc) ReadUsage(ctx context.Context, launcher proto.Launcher) ([]proto.UsageNodeAccount, error) {
	return f(ctx, launcher)
}

func registerDriverUsageReader(t *testing.T, registry *agentexec.Registry, family string, reader agentexec.UsageReader) {
	t.Helper()
	key := agentexec.AdapterKey{Family: agentexec.Family(family), Protocol: agentexec.ProtocolCLI}
	if err := registry.UsageReaders.Register(key, reader); err != nil {
		t.Fatalf("register %s usage reader: %v", family, err)
	}
}

func driverUsageTestAccount(provider, sourceKey string, now time.Time) proto.UsageNodeAccount {
	reset := now.Add(time.Hour)
	return proto.UsageNodeAccount{
		UsageAccount: proto.UsageAccount{
			Provider:  provider,
			Name:      "Fixture account",
			Plan:      "pro",
			SampledAt: now,
			Windows:   []proto.UsageWindow{{WindowMinutes: 300, UsedPercent: 25, ResetsAt: &reset}},
		},
		SourceKey: sourceKey,
	}
}

func TestCollectDriverUsageNormalizesAccountAndLauncher(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	registry := &agentexec.Registry{}
	var received proto.Launcher
	registerDriverUsageReader(t, registry, "remote-agent", driverUsageReaderFunc(
		func(_ context.Context, launcher proto.Launcher) ([]proto.UsageNodeAccount, error) {
			received = launcher
			expired := now.Add(-time.Minute)
			account := driverUsageTestAccount("custom", "account/1", now)
			account.Windows = append(account.Windows, proto.UsageWindow{WindowMinutes: 10080, ResetsAt: &expired})
			return []proto.UsageNodeAccount{account}, nil
		}))
	launchers := []proto.Launcher{
		{Name: "shell", Source: "path", Agent: "claude"},
		{Name: "remote-one", Source: "runtime", Agent: "REMOTE-AGENT"},
	}

	got := CollectDriverUsage(context.Background(), registry, launchers, nil, now)
	if received.Name != "remote-one" {
		t.Fatalf("reader received launcher %q, want remote-one", received.Name)
	}
	wantKey := "driver:remote-agent:account/1"
	if len(got) != 1 {
		t.Fatalf("got %d accounts, want 1: %#v", len(got), got)
	}
	account, ok := got[wantKey]
	if !ok {
		t.Fatalf("missing %q in %#v", wantKey, got)
	}
	if account.SourceKey != wantKey || account.Provider != "custom" {
		t.Fatalf("account identity = %q/%q, want %q/custom", account.SourceKey, account.Provider, wantKey)
	}
	if len(account.Windows) != 1 || account.Windows[0].WindowMinutes != 300 {
		t.Fatalf("windows = %#v, want only the live 300-minute window", account.Windows)
	}
}

func TestCollectDriverUsageTimesOutOneReaderWithoutBlockingOthers(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	registry := &agentexec.Registry{}
	registerDriverUsageReader(t, registry, "a-slow", driverUsageReaderFunc(
		func(ctx context.Context, _ proto.Launcher) ([]proto.UsageNodeAccount, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}))
	registerDriverUsageReader(t, registry, "b-fast", driverUsageReaderFunc(
		func(_ context.Context, _ proto.Launcher) ([]proto.UsageNodeAccount, error) {
			return []proto.UsageNodeAccount{driverUsageTestAccount("fast", "one", now)}, nil
		}))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	started := time.Now()
	got := collectDriverUsage(ctx, registry, nil, nil, now, 25*time.Millisecond)
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("collection took %v after the slow reader's timeout", elapsed)
	}
	if len(got) != 1 {
		t.Fatalf("got %d accounts, want the fast reader's account: %#v", len(got), got)
	}
	if _, ok := got["driver:b-fast:one"]; !ok {
		t.Fatalf("fast reader account missing: %#v", got)
	}
}

func TestCollectDriverUsageSkipsUnsupportedAndAwayReaders(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
	}{
		{name: "unsupported", err: remotedriver.ErrUnsupported},
		{name: "runtime away", err: remotedriver.ErrRuntimeAway},
	} {
		t.Run(test.name, func(t *testing.T) {
			now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
			registry := &agentexec.Registry{}
			registerDriverUsageReader(t, registry, "a-broken", driverUsageReaderFunc(
				func(context.Context, proto.Launcher) ([]proto.UsageNodeAccount, error) {
					return nil, test.err
				}))
			registerDriverUsageReader(t, registry, "b-good", driverUsageReaderFunc(
				func(context.Context, proto.Launcher) ([]proto.UsageNodeAccount, error) {
					return []proto.UsageNodeAccount{driverUsageTestAccount("good", "one", now)}, nil
				}))

			got := CollectDriverUsage(context.Background(), registry, nil, nil, now)
			if len(got) != 1 {
				t.Fatalf("got %d accounts, want only the good reader: %#v", len(got), got)
			}
		})
	}
}

func TestCollectDriverUsageFiltersDisabledFamiliesAndProviders(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	registry := &agentexec.Registry{}
	blockedFamilyCalled := false
	registerDriverUsageReader(t, registry, "blocked-family", driverUsageReaderFunc(
		func(context.Context, proto.Launcher) ([]proto.UsageNodeAccount, error) {
			blockedFamilyCalled = true
			return []proto.UsageNodeAccount{driverUsageTestAccount("blocked-family", "one", now)}, nil
		}))
	registerDriverUsageReader(t, registry, "visible", driverUsageReaderFunc(
		func(context.Context, proto.Launcher) ([]proto.UsageNodeAccount, error) {
			blocked := driverUsageTestAccount("hidden-provider", "hidden", now)
			allowed := driverUsageTestAccount("allowed-provider", "allowed", now)
			return []proto.UsageNodeAccount{blocked, allowed}, nil
		}))

	got := CollectDriverUsage(context.Background(), registry, nil,
		[]string{" BLOCKED-FAMILY ", " hidden-provider "}, now)
	if blockedFamilyCalled {
		t.Fatal("disabled family reader was called")
	}
	if len(got) != 1 {
		t.Fatalf("got %d accounts, want only the allowed provider: %#v", len(got), got)
	}
	if _, ok := got["driver:visible:allowed"]; !ok {
		t.Fatalf("allowed account missing: %#v", got)
	}
}

func TestCollectDriverUsageConfinesExternalNamespaces(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	registry := &agentexec.Registry{}
	var received proto.Launcher
	registerDriverUsageReader(t, registry, "ext.acme.myagent", driverUsageReaderFunc(
		func(_ context.Context, launcher proto.Launcher) ([]proto.UsageNodeAccount, error) {
			received = launcher
			spoofed := driverUsageTestAccount("claude", "claude:default", now)
			emptyProvider := driverUsageTestAccount("", "   ", now)
			emptyProvider.Name = "fixture"
			custom := driverUsageTestAccount("custom", "driver:ext.acme.myagent:already", now)
			return []proto.UsageNodeAccount{spoofed, emptyProvider, custom}, nil
		}))

	got := CollectDriverUsage(context.Background(), registry, nil, nil, now)
	if received.Source != "ext.acme.myagent" || received.Agent != "ext.acme.myagent" {
		t.Fatalf("fallback launcher = %#v", received)
	}
	spoofedKey := "driver:ext.acme.myagent:claude:default"
	spoofed, ok := got[spoofedKey]
	if !ok {
		t.Fatalf("spoofed account was not confined: %#v", got)
	}
	if spoofed.Provider != "ext.acme.myagent" {
		t.Fatalf("spoofed provider = %q, want ext.acme.myagent", spoofed.Provider)
	}
	if _, ok := got["claude:default"]; ok {
		t.Fatalf("external reader wrote the reserved claude:default key: %#v", got)
	}
	if empty, ok := got["driver:ext.acme.myagent:fixture"]; !ok || empty.Provider != "ext.acme.myagent" {
		t.Fatalf("empty provider/source was not normalized: %#v", got)
	}
	if custom, ok := got["driver:ext.acme.myagent:already"]; !ok || custom.Provider != "custom" {
		t.Fatalf("custom provider or existing namespace was changed: %#v", got)
	}

	builtIn := proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{Provider: "claude", Plan: "max"}}
	merged := map[string]proto.UsageNodeAccount{"claude:default": builtIn}
	for key, account := range got {
		merged[key] = account
	}
	if merged["claude:default"].Plan != "max" {
		t.Fatal("driver collection replaced the built-in claude:default account")
	}
}

func TestDriverUsageSourceKeyFallsBackToAccountIndex(t *testing.T) {
	const prefix = "driver:ext.acme.myagent:"
	if got := driverUsageSourceKey("", prefix, "", 2); got != prefix+"account-3" {
		t.Fatalf("empty source fallback = %q, want %saccount-3", got, prefix)
	}
}

func TestCollectDriverUsageEmptyRegistry(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	if got := CollectDriverUsage(context.Background(), nil, nil, nil, now); got != nil {
		t.Fatalf("nil registry returned %#v, want nil", got)
	}
	if got := CollectDriverUsage(context.Background(), &agentexec.Registry{}, nil, nil, now); len(got) != 0 {
		t.Fatalf("empty registry returned %#v", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := CollectDriverUsage(ctx, &agentexec.Registry{}, nil, nil, now); got != nil {
		t.Fatalf("canceled context returned %#v, want nil", got)
	}
}
