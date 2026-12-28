package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"pgregory.net/rapid"
)

func TestRollbackRequiresWriterDrainAndStopsBeforeCommit(t *testing.T) {
	h, mux, phone, mk, dir, mid := upgradeHubWith(t, func(m map[string]any) {
		m["upgrade"] = map[string]any{"writer_drain": true}
	})
	ctx := context.Background()

	// Upgrade from 1.0.0 -> 1.1.0 with an accepting drain writer so 1.1.0 has a valid rollback target.
	acceptUpgrade := &fakePackageWriter{}
	acceptUpgrade.generation.Store(7)
	h.extensions.packageWriterForDrain = func(*hubExtension) packageWriterProcess { return acceptUpgrade }

	setUIVersion(t, dir, "1.1.0")
	mk.publish(dir)
	if _, err := h.marketRead(ctx, mid); err != nil {
		t.Fatal(err)
	}
	code, pv := call(t, mux, "POST", "/api/v1/extensions/-/catalog/preview", phone,
		fmt.Sprintf(`{"market":%q,"plugin":"example-ui"}`, mid))
	if code != 200 {
		t.Fatalf("upgrade preview: %d %v", code, pv)
	}
	code, out := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/upgrade", phone,
		fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, pv["preview_id"], pv["permissions_digest"]))
	if code != 200 {
		t.Fatalf("upgrade: %d %v", code, out)
	}
	waitLong(t, "example-ui 1.1.0 running", func() bool {
		return installedVersion(h) == "1.1.0" && h.extensions.view(ctx, h.extensions.reg.Get("example-ui")).Status == "running"
	})

	// 1. Refuse rollback when an explicit stateful writer does not support drain.
	before := h.extensions.runtimeAt("example-ui")
	if before == nil || before.proc == nil || !before.proc.Ready() {
		t.Fatal("example-ui 1.1.0 process is not running")
	}
	unsupported := &fakePackageWriter{drain: func(context.Context, extension.DrainParams) (extension.DrainResult, bool, error) {
		return extension.DrainResult{}, false, nil
	}}
	unsupported.generation.Store(9)
	h.extensions.packageWriterForDrain = func(*hubExtension) packageWriterProcess { return unsupported }

	code, out = call(t, mux, "POST", "/api/v1/extensions/example-ui/-/rollback", phone, `{}`)
	if code == 200 {
		t.Fatalf("rollback bypassed the writer drain gate: %v", out)
	}
	if got := installedVersion(h); got != "1.1.0" {
		t.Fatalf("refused rollback changed installed version to %s, want 1.1.0", got)
	}
	drainCalls, resumeCalls, stopCalls := unsupported.counts()
	if drainCalls != 1 || resumeCalls != 0 || stopCalls != 0 {
		t.Fatalf("unsupported rollback writer counts: drain=%d resume=%d stop=%d, want 1/0/0", drainCalls, resumeCalls, stopCalls)
	}
	if after := h.extensions.runtimeAt("example-ui"); after != before || after.proc == nil || !after.proc.Ready() {
		t.Fatal("refused rollback stopped or replaced the running 1.1.0 process")
	}

	// 2. Allow rollback once the writer returns a safe drain receipt, stopping it before commit.
	var stoppedBeforeVersionChange atomic.Bool
	acceptRollback := &fakePackageWriter{}
	acceptRollback.generation.Store(9)
	acceptRollback.drain = func(context.Context, extension.DrainParams) (extension.DrainResult, bool, error) {
		if installedVersion(h) == "1.1.0" {
			stoppedBeforeVersionChange.Store(true)
		}
		return extension.DrainResult{Drained: true, SafeToCutover: true}, true, nil
	}
	h.extensions.packageWriterForDrain = func(*hubExtension) packageWriterProcess { return acceptRollback }

	code, out = call(t, mux, "POST", "/api/v1/extensions/example-ui/-/rollback", phone, `{}`)
	if code != 200 {
		t.Fatalf("drained rollback failed: %d %v", code, out)
	}
	if got := installedVersion(h); got != "1.0.0" {
		t.Fatalf("rolled back version = %s, want 1.0.0", got)
	}
	if !stoppedBeforeVersionChange.Load() {
		t.Fatal("drain was not invoked while version 1.1.0 was still active")
	}
	drainCalls, resumeCalls, stopCalls = acceptRollback.counts()
	if drainCalls != 1 || resumeCalls != 0 || stopCalls != 1 {
		t.Fatalf("accepted rollback writer counts: drain=%d resume=%d stop=%d, want 1/0/1", drainCalls, resumeCalls, stopCalls)
	}
}

func TestRollbackWithoutTargetDoesNotDisruptRunningWriter(t *testing.T) {
	h, mux, phone, _, _, _ := upgradeHubWith(t, func(m map[string]any) {
		m["upgrade"] = map[string]any{"writer_drain": true}
	})
	w := &fakePackageWriter{}
	w.generation.Store(7)
	h.extensions.packageWriterForDrain = func(*hubExtension) packageWriterProcess { return w }

	code, _ := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/rollback", phone, `{}`)
	if code == 200 {
		t.Fatal("rollback without previous version unexpectedly succeeded")
	}
	drainCalls, resumeCalls, stopCalls := w.counts()
	if drainCalls != 0 || resumeCalls != 0 || stopCalls != 0 {
		t.Fatalf("no-target rollback touched writer: drain=%d resume=%d stop=%d, want 0/0/0", drainCalls, resumeCalls, stopCalls)
	}
}

func writeStaticWriterPkg(t testing.TB, dir, id, version string, explicitDrain bool) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "run"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := map[string]any{
		"manifest_version": 1,
		"id":               id,
		"name":             "Writer",
		"version":          version,
		"description":      "Stateful writer test package",
		"engines":          map[string]any{"plugin_protocol": 1},
		"runtime": map[string]any{
			"command": map[string]string{extension.Platform(): "bin/run"},
			"http":    true,
		},
		"activation_events": []string{"on_startup"},
		"contributes": map[string]any{
			"api": []map[string]any{
				{"id": "import", "prefix": "import"},
			},
		},
	}
	if explicitDrain {
		manifest["upgrade"] = map[string]any{"writer_drain": true}
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRapidRollbackWriterDrainStateMachine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		hasTarget := rapid.Bool().Draw(rt, "has_target")
		explicitDrain := rapid.Bool().Draw(rt, "explicit_drain")
		mode := rapid.SampledFrom([]string{
			"ok",
			"unsupported",
			"committing_cancel",
			"generation_change",
			"stop_fail",
		}).Draw(rt, "writer_mode")

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		root := t.TempDir()
		store := newExtensionStore()
		reg := extension.NewRegistry(root, store, nil, 1)
		pkgV1 := filepath.Join(root, "src-v1")
		writeStaticWriterPkg(t, pkgV1, "writer-ext", "1.0.0", explicitDrain)
		pv1, err := reg.Preview(ctx, pkgV1, "")
		if err != nil {
			rt.Fatalf("preview v1: %v", err)
		}
		if _, err := reg.Install(ctx, pv1.ID, pv1.Digest, "test"); err != nil {
			rt.Fatalf("install v1: %v", err)
		}
		wantStartVersion := "1.0.0"
		if hasTarget {
			pkgV2 := filepath.Join(root, "src-v2")
			writeStaticWriterPkg(t, pkgV2, "writer-ext", "2.0.0", explicitDrain)
			pv2, err := reg.Preview(ctx, pkgV2, "writer-ext")
			if err != nil {
				rt.Fatalf("preview v2: %v", err)
			}
			if _, err := reg.Upgrade(ctx, "writer-ext", pv2.ID, pv2.Digest, "test"); err != nil {
				rt.Fatalf("upgrade v2: %v", err)
			}
			wantStartVersion = "2.0.0"
		}

		writer := &fakePackageWriter{}
		writer.generation.Store(11)
		var drainSawCurrentVersion atomic.Bool
		switch mode {
		case "ok":
			writer.drain = func(context.Context, extension.DrainParams) (extension.DrainResult, bool, error) {
				if cur := reg.Get("writer-ext"); cur != nil && cur.Record.Version == wantStartVersion {
					drainSawCurrentVersion.Store(true)
				}
				return extension.DrainResult{Drained: true, SafeToCutover: true}, true, nil
			}
		case "unsupported":
			writer.drain = func(context.Context, extension.DrainParams) (extension.DrainResult, bool, error) {
				return extension.DrainResult{}, false, nil
			}
		case "committing_cancel":
			writer.drain = func(context.Context, extension.DrainParams) (extension.DrainResult, bool, error) {
				cancel()
				return extension.DrainResult{Drained: false, Committing: true}, true, nil
			}
		case "generation_change":
			writer.drain = func(context.Context, extension.DrainParams) (extension.DrainResult, bool, error) {
				writer.generation.Add(1)
				return extension.DrainResult{Drained: true, SafeToCutover: true}, true, nil
			}
		case "stop_fail":
			writer.drain = func(context.Context, extension.DrainParams) (extension.DrainResult, bool, error) {
				// Return safe receipt, then mutate generation on the subsequent read so Stop fails.
				return extension.DrainResult{Drained: true, SafeToCutover: true}, true, nil
			}
		}

		h := &Manager{}
		ps := &extensions{
			h:    h,
			reg:  reg,
			root: root,
			logf: func(string, ...any) {},
			byID: map[string]*hubExtension{"writer-ext": {id: "writer-ext"}},
		}
		ps.sandboxes.noDefault = true
		if hasTarget {
			if err := reg.SetEnabled(ctx, "writer-ext", false, "test"); err != nil {
				rt.Fatalf("disable writer-ext: %v", err)
			}
		}
		if mode == "stop_fail" {
			ps.packageWriterForDrain = func(*hubExtension) packageWriterProcess {
				return &stopFailingWriter{fakePackageWriter: writer}
			}
		} else {
			ps.packageWriterForDrain = func(*hubExtension) packageWriterProcess { return writer }
		}
		h.extensions = ps

		ps.packageMu.Lock()
		got, rbErr := h.rollbackExtension(ctx, "writer-ext", "owner")
		ps.packageMu.Unlock()

		drainCalls, resumeCalls, stopCalls := writer.counts()
		cur := reg.Get("writer-ext")
		if cur == nil {
			rt.Fatal("extension vanished from registry")
		}

		if !hasTarget {
			if rbErr == nil || !errors.Is(rbErr, extension.ErrNoRollback) {
				rt.Fatalf("no-target rollback err = %v, want ErrNoRollback", rbErr)
			}
			if drainCalls != 0 || resumeCalls != 0 || stopCalls != 0 {
				rt.Fatalf("no-target touched writer: drain=%d resume=%d stop=%d", drainCalls, resumeCalls, stopCalls)
			}
			if cur.Record.Version != "1.0.0" {
				rt.Fatalf("version mutated to %s", cur.Record.Version)
			}
			return
		}

		shouldSucceed := mode == "ok" || (mode == "unsupported" && !explicitDrain)
		if shouldSucceed {
			if rbErr != nil {
				rt.Fatalf("mode=%s explicit=%t: unexpected rollback error: %v", mode, explicitDrain, rbErr)
			}
			if got == nil || got.Record.Version != "1.0.0" || cur.Record.Version != "1.0.0" {
				rt.Fatalf("mode=%s explicit=%t: version=%s, want 1.0.0", mode, explicitDrain, cur.Record.Version)
			}
			if drainCalls != 1 || stopCalls != 1 || resumeCalls != 0 {
				rt.Fatalf("mode=%s explicit=%t: drain=%d resume=%d stop=%d, want 1/0/1", mode, explicitDrain, drainCalls, resumeCalls, stopCalls)
			}
			if mode == "ok" && !drainSawCurrentVersion.Load() {
				rt.Fatal("drain did not execute before rollback committed")
			}
			return
		}

		// Failure cases must fail closed and leave version 2.0.0 intact.
		if rbErr == nil {
			rt.Fatalf("mode=%s explicit=%t: rollback bypassed drain gate", mode, explicitDrain)
		}
		if cur.Record.Version != "2.0.0" {
			rt.Fatalf("mode=%s explicit=%t: failed rollback changed version to %s", mode, explicitDrain, cur.Record.Version)
		}
		if stopCalls != 0 {
			rt.Fatalf("mode=%s explicit=%t: failed drain stopped writer %d times", mode, explicitDrain, stopCalls)
		}
		if mode == "committing_cancel" && resumeCalls != 1 {
			rt.Fatalf("committing_cancel did not resume paused writer: resume=%d", resumeCalls)
		}
	})
}

type stopFailingWriter struct {
	*fakePackageWriter
}

func (w *stopFailingWriter) Stop(uint64) bool { return false }
