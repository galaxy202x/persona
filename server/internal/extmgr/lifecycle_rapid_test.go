package extmgr

// Property tests for extension lifecycle rules: install/module gating,
// upgrade/rollback settings and version guards, package swap identity and
// drain receipts, uninstall guards, and the job runner's generation and queue
// lifecycle. Pure and deterministic: injected clock, in-memory stores, no
// goroutines, sleeps, database or network.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	contract "github.com/nwverse/persona/server/internal/extension/hostmodule"
	"github.com/nwverse/persona/server/internal/extmgr/autohandoff"
	hostmodule "github.com/nwverse/persona/server/internal/extmgr/hostmodule"
	"github.com/nwverse/persona/server/internal/extmgr/jobrunner"
	"pgregory.net/rapid"
)

// The market handoff/version guard is monotonic: after cutover only a strictly
// newer parseable version is accepted, so a sequence of accepted upgrades
// strictly increases the installed version and a downgrade or equal version is
// refused. The first handoff accepts any non-empty version.
func TestRapidHandoffVersionGateMonotonic(t *testing.T) {
	versionGen := func(rt *rapid.T, tag string) string {
		return fmt.Sprintf("%d.%d.%d",
			rapid.IntRange(0, 5).Draw(rt, tag+"_major"),
			rapid.IntRange(0, 5).Draw(rt, tag+"_minor"),
			rapid.IntRange(0, 5).Draw(rt, tag+"_patch"))
	}
	rapid.Check(t, func(rt *rapid.T) {
		a, b, c := versionGen(rt, "a"), versionGen(rt, "b"), versionGen(rt, "c")
		pa, errA := extension.ParseVersion(a)
		pb, errB := extension.ParseVersion(b)
		pc, errC := extension.ParseVersion(c)
		if errA != nil || errB != nil || errC != nil {
			rt.Fatalf("ParseVersion failed: %v %v %v", errA, errB, errC)
		}
		// Post-cutover acceptance is exactly strictly-newer SemVer.
		if got, want := extension.HandoffVersionAccepted(false, b, a), pb.Compare(pa) > 0; got != want {
			rt.Fatalf("post-cutover acceptance for %s -> %s = %v, want %v", a, b, got, want)
		}
		if extension.HandoffVersionAccepted(false, a, a) {
			rt.Fatalf("equal version %s accepted as an upgrade", a)
		}
		if extension.HandoffVersionAccepted(false, b, a) && extension.HandoffVersionAccepted(false, a, b) {
			rt.Fatalf("both %s -> %s and %s -> %s accepted", a, b, b, a)
		}
		if pb.Compare(pa) > 0 && extension.HandoffVersionAccepted(false, a, b) {
			rt.Fatalf("downgrade %s -> %s accepted", b, a)
		}
		// Ordering is transitive.
		if pb.Compare(pa) > 0 && pc.Compare(pb) > 0 && !(pc.Compare(pa) > 0) {
			rt.Fatalf("version ordering not transitive: %s < %s < %s", a, b, c)
		}
		// First handoff accepts every non-empty market version.
		for _, market := range []string{"", a, b, "not-a-version"} {
			if got, want := extension.HandoffVersionAccepted(true, market, b), market != ""; got != want {
				rt.Fatalf("first handoff acceptance(%q) = %v, want %v", market, got, want)
			}
		}
		// A sequence of accepted post-cutover upgrades strictly increases.
		installed := "0.0.0"
		prev, _ := extension.ParseVersion(installed)
		for step := range rapid.IntRange(0, 6).Draw(rt, "steps") {
			candidate := versionGen(rt, fmt.Sprintf("cand_%d", step))
			parsed, err := extension.ParseVersion(candidate)
			if err != nil {
				rt.Fatalf("ParseVersion(%q): %v", candidate, err)
			}
			if extension.HandoffVersionAccepted(false, candidate, installed) {
				if parsed.Compare(prev) <= 0 {
					rt.Fatalf("accepted non-increasing upgrade %s -> %s", installed, candidate)
				}
				installed, prev = candidate, parsed
			} else if parsed.Compare(prev) > 0 {
				rt.Fatalf("refused newer version %s over %s", candidate, installed)
			}
		}
	})
}

// Upgrade settings and rollback transitions: blocked slots stay failed until a
// confirmed upgrade clears them, rolled-back/uncertain/superseded verdicts are
// exclusive, auto-off is the global or per-plugin switch, and clones do not
// share maps or slices.
func TestRapidUpgradeSettingsRollbackPrecedence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		plugins := []string{"ext-a", "ext-b", "ext-c"}
		off := make([]string, 0, len(plugins))
		for _, id := range plugins {
			if rapid.Bool().Draw(rt, "off_"+id) {
				off = append(off, id)
			}
		}
		var auto *bool
		autoVal := rapid.Bool().Draw(rt, "auto")
		if rapid.Bool().Draw(rt, "explicit_auto") {
			auto = &autoVal
		}
		orig := extensionUpgradeSettings{
			Auto: auto, Off: off,
			Skipped:   map[string]string{"ext-a": "1.0.0"},
			Notified:  map[string]string{"ext-b": "2.0.0"},
			SkippedBy: map[string]string{"ext-a": skippedByUser},
			Blocked:   map[string]string{"ext-c": blockedRollbackFailed},
			Last:      map[string]ExtensionUpgradeNote{"ext-a": {Kind: "rolled_back", From: "0.9.0", To: "1.0.0"}},
		}
		for _, id := range plugins {
			want := (auto != nil && !*auto) || slices.Contains(off, id)
			if got := orig.autoOff(id); got != want {
				rt.Fatalf("autoOff(%q) = %v, want %v (auto=%v off=%v)", id, got, want, auto, off)
			}
		}
		cloned := orig.clone()
		if !slices.Equal(cloned.Off, orig.Off) || cloned.Auto != orig.Auto {
			rt.Fatal("clone did not preserve switches")
		}
		cloned.Off = append(cloned.Off, "ext-cloned")
		if len(cloned.Off) != len(off)+1 || len(orig.Off) != len(off) {
			rt.Fatal("clone shares the Off slice")
		}
		cloned.Skipped["ext-a"] = "changed"
		cloned.Notified["ext-b"] = "changed"
		cloned.SkippedBy["ext-a"] = "changed"
		cloned.Blocked["ext-c"] = "changed"
		cloned.Last["ext-a"] = ExtensionUpgradeNote{Kind: "changed"}
		if orig.Skipped["ext-a"] != "1.0.0" || orig.Notified["ext-b"] != "2.0.0" ||
			orig.SkippedBy["ext-a"] != skippedByUser || orig.Blocked["ext-c"] != blockedRollbackFailed ||
			orig.Last["ext-a"].Kind != "rolled_back" {
			rt.Fatalf("clone mutation leaked into original: %+v", orig)
		}
		cloned.Skipped["ext-new"] = "3.0.0"
		if _, leaked := orig.Skipped["ext-new"]; leaked {
			rt.Fatal("clone and original share a map")
		}

		// Apply rollback verdicts as a small state machine: at most one durable
		// effect per verdict; a block persists until watchConfirmed clears it.
		verdicts := []int{watchConfirmed, watchRolledBack, watchUncertain, watchRollbackFailed, watchRestoreFailed, watchSuperseded}
		blocked, skipped, failed := false, false, false
		for step := range rapid.IntRange(1, 12).Draw(rt, "steps") {
			v := rapid.SampledFrom(verdicts).Draw(rt, "verdict")
			tr := autohandoff.RollbackTransition(v)
			effects := 0
			if tr.SkipVersion != "" {
				effects++
			}
			if tr.BlockReason != "" {
				effects++
				if tr.BlockReason != blockedRollbackFailed && tr.BlockReason != blockedRestoreFailed {
					rt.Fatalf("step %d: unknown block reason %q", step, tr.BlockReason)
				}
			}
			if tr.MarkFailed {
				effects++
			}
			if tr.ClearBlock {
				effects++
			}
			if effects > 1 {
				rt.Fatalf("step %d: verdict %d produced combined effects %+v", step, v, tr)
			}
			switch v {
			case watchSuperseded:
				if tr != (autohandoff.RollbackEffect{}) {
					rt.Fatalf("step %d: superseded verdict recorded %+v", step, tr)
				}
			case watchConfirmed:
				if !tr.ClearBlock || tr.BlockReason != "" || tr.SkipVersion != "" || tr.MarkFailed {
					rt.Fatalf("step %d: confirmed verdict = %+v", step, tr)
				}
			case watchRolledBack:
				if tr.SkipVersion == "" || tr.BlockReason != "" || tr.MarkFailed || tr.ClearBlock {
					rt.Fatalf("step %d: clean rollback = %+v", step, tr)
				}
			case watchUncertain:
				if !tr.MarkFailed || tr.BlockReason != "" || tr.SkipVersion != "" || tr.ClearBlock {
					rt.Fatalf("step %d: uncertain verdict = %+v", step, tr)
				}
			case watchRollbackFailed:
				if tr.BlockReason != blockedRollbackFailed || tr.SkipVersion != "" || tr.MarkFailed || tr.ClearBlock {
					rt.Fatalf("step %d: rollback commit failure = %+v", step, tr)
				}
			case watchRestoreFailed:
				if tr.BlockReason != blockedRestoreFailed || tr.SkipVersion != "" || tr.MarkFailed || tr.ClearBlock {
					rt.Fatalf("step %d: restore failure = %+v", step, tr)
				}
			}
			if tr.SkipVersion != "" {
				skipped = true
			}
			if tr.BlockReason != "" {
				blocked = true
			}
			if tr.ClearBlock {
				blocked = false
			}
			if tr.MarkFailed {
				failed = true
			}

			// Real production checks on the transition outputs: a blocking
			// failure blocks the slot above every lower-priority signal, a clear
			// block leaves an otherwise clear slot available, and a clean rollback
			// skips the withdrawn version.
			switch {
			case tr.BlockReason != "":
				if got := autohandoff.CandidateState(autohandoff.CandidateFacts{
					Blocked: true, SkippedVersion: true, Disabled: true, Rename: true, AutoOff: true,
					NeedsConsent: true, BundleConsent: true, Failed: true, Busy: true,
				}); got != upgradeFailed {
					rt.Fatalf("step %d: blocking failure %q did not block the slot: %q", step, tr.BlockReason, got)
				}
			case tr.ClearBlock:
				if got := autohandoff.CandidateState(autohandoff.CandidateFacts{}); got != upgradeAvailable {
					rt.Fatalf("step %d: confirmed upgrade left a clear slot %q, want available", step, got)
				}
			case tr.SkipVersion != "":
				if got := autohandoff.CandidateState(autohandoff.CandidateFacts{SkippedVersion: true, Disabled: true, Failed: true, Busy: true}); got != upgradeSkipped {
					rt.Fatalf("step %d: rolled-back version %q did not skip the slot: %q", step, tr.SkipVersion, got)
				}
			}

			// Candidate precedence: bias the generator toward the high-priority
			// tail states (available, failed, waiting_idle) while still checking
			// the persisted block/skip state and the earlier precedence arms.
			var facts autohandoff.CandidateFacts
			switch rapid.SampledFrom([]string{
				"available", "available", "available",
				"failed", "failed", "failed",
				"busy", "busy", "busy",
				"persisted", "persisted",
				"incompatible", "disabled", "skipped", "rename", "consent", "auto_off", "blocked",
			}).Draw(rt, "candidate_kind") {
			case "available":
				facts = autohandoff.CandidateFacts{}
			case "failed":
				facts = autohandoff.CandidateFacts{Failed: true, Busy: rapid.Bool().Draw(rt, "failed_busy")}
			case "busy":
				facts = autohandoff.CandidateFacts{Busy: true}
			case "persisted":
				facts = autohandoff.CandidateFacts{
					NoPackage:      rapid.Bool().Draw(rt, "no_package"),
					Incompatible:   rapid.Bool().Draw(rt, "incompatible"),
					Blocked:        blocked,
					SkippedVersion: skipped,
					Disabled:       rapid.Bool().Draw(rt, "disabled"),
					Rename:         rapid.Bool().Draw(rt, "rename"),
					AutoOff:        rapid.Bool().Draw(rt, "candidate_auto_off"),
					NeedsConsent:   rapid.Bool().Draw(rt, "needs_consent"),
					BundleConsent:  rapid.Bool().Draw(rt, "bundle_consent"),
					Failed:         failed,
					Busy:           rapid.Bool().Draw(rt, "busy"),
				}
			case "incompatible":
				facts = autohandoff.CandidateFacts{NoPackage: rapid.Bool().Draw(rt, "no_package"), Incompatible: true, Blocked: blocked, SkippedVersion: skipped, Failed: true, Busy: true}
				if rapid.Bool().Draw(rt, "incompatible_swap") {
					facts.NoPackage, facts.Incompatible = true, rapid.Bool().Draw(rt, "incompatible_also")
				}
			case "disabled":
				facts = autohandoff.CandidateFacts{Disabled: true, Rename: rapid.Bool().Draw(rt, "rename"), NeedsConsent: true, AutoOff: true, Failed: true, Busy: true}
			case "skipped":
				facts = autohandoff.CandidateFacts{SkippedVersion: true, Disabled: true, Rename: true, AutoOff: true, NeedsConsent: true, BundleConsent: true, Failed: true, Busy: true}
			case "rename":
				facts = autohandoff.CandidateFacts{Rename: true, AutoOff: rapid.Bool().Draw(rt, "rename_auto_off"), Failed: true, Busy: true}
			case "consent":
				facts = autohandoff.CandidateFacts{NeedsConsent: true, BundleConsent: rapid.Bool().Draw(rt, "bundle"), Failed: true, Busy: true}
				if rapid.Bool().Draw(rt, "bundle_only") {
					facts.NeedsConsent, facts.BundleConsent = false, true
				}
			case "auto_off":
				facts = autohandoff.CandidateFacts{AutoOff: true, Failed: true, Busy: true}
			case "blocked":
				facts = autohandoff.CandidateFacts{Blocked: true, SkippedVersion: skipped, Disabled: true, Rename: true, AutoOff: true, NeedsConsent: true, BundleConsent: true, Failed: failed, Busy: true}
			}
			got := autohandoff.CandidateState(facts)
			valid := map[string]bool{
				upgradeAvailable: true, upgradeWaitingIdle: true, upgradeNeedsConsent: true,
				upgradeOff: true, upgradeSkipped: true, upgradeFailed: true, upgradeIncompatible: true,
			}
			if !valid[got] {
				rt.Fatalf("step %d: CandidateState returned unknown state %q", step, got)
			}
			want := upgradeAvailable
			switch {
			case facts.NoPackage || facts.Incompatible:
				want = upgradeIncompatible
			case facts.Blocked:
				want = upgradeFailed
			case facts.SkippedVersion:
				want = upgradeSkipped
			case facts.Disabled:
				want = upgradeOff
			case facts.Rename && facts.AutoOff:
				want = upgradeOff
			case facts.Rename:
				want = upgradeNeedsConsent
			case facts.NeedsConsent || facts.BundleConsent:
				want = upgradeNeedsConsent
			case facts.AutoOff:
				want = upgradeOff
			case facts.Failed:
				want = upgradeFailed
			case facts.Busy:
				want = upgradeWaitingIdle
			}
			if got != want {
				rt.Fatalf("step %d: autohandoff.CandidateState(%+v) = %q, want %q", step, facts, got, want)
			}
			// A disabled candidate outranks every lower-priority signal.
			negative := facts
			negative.NoPackage, negative.Incompatible = false, false
			negative.Blocked, negative.SkippedVersion = false, false
			negative.Disabled = true
			if got := autohandoff.CandidateState(negative); got != upgradeOff {
				rt.Fatalf("step %d: disabled candidate = %q, want off", step, got)
			}
		}
	})
}

// Package swap identity, drain receipts, module switches and uninstall guards
// fail closed: settings edits keep the package identity, package replacements
// change it, an incomplete or committing drain receipt never permits cutover.
func TestRapidPackageSwapIdentityAndGuards(t *testing.T) {
	baseTime := time.Unix(1_700_000_000, 0).UTC()
	base := func() *extension.Extension {
		return &extension.Extension{
			Record: extension.Record{
				ID: "ext-1", StorageID: "ext-1-storage", Version: "1.2.3", PreviousVersion: "1.2.2",
				Source: extension.SourceInstalled, Origin: "market-a", PackageDigest: "sha256:abc",
				InstalledAt: baseTime, Enabled: true, Config: json.RawMessage(`{"k":1}`),
				UpdatedAt: baseTime, DisabledContributions: []string{"tool/a"},
			},
			Dir: "/data/ext-1",
		}
	}
	rapid.Check(t, func(rt *rapid.T) {
		if !sameExtensionPackage(base(), base()) {
			rt.Fatal("a package is not identical to itself")
		}
		if sameExtensionPackage(base(), nil) || sameExtensionPackage(nil, base()) {
			rt.Fatal("a nil package was treated as identical")
		}
		settingsMutations := []struct {
			name string
			fn   func(*extension.Extension)
		}{
			{"enabled", func(e *extension.Extension) { e.Record.Enabled = !e.Record.Enabled }},
			{"config", func(e *extension.Extension) { e.Record.Config = json.RawMessage(`{"k":2}`) }},
			{"updated_at", func(e *extension.Extension) { e.Record.UpdatedAt = baseTime.Add(time.Second) }},
			{"disabled_contributions", func(e *extension.Extension) { e.Record.DisabledContributions = nil }},
			{"pack_off", func(e *extension.Extension) { e.Record.PackOff = []string{"m1"} }},
			{"manifest", func(e *extension.Extension) { e.Manifest = &extension.Manifest{ID: "ext-1"} }},
		}
		for _, mut := range settingsMutations {
			other := base()
			mut.fn(other)
			if !sameExtensionPackage(base(), other) {
				rt.Fatalf("settings mutation %s lifted the old-runtime barrier", mut.name)
			}
		}
		identityMutations := []struct {
			name string
			fn   func(*extension.Extension)
		}{
			{"id", func(e *extension.Extension) { e.Record.ID = "ext-2" }},
			{"storage_id", func(e *extension.Extension) { e.Record.StorageID = "ext-2-storage" }},
			{"version", func(e *extension.Extension) { e.Record.Version = "1.2.4" }},
			{"previous_version", func(e *extension.Extension) { e.Record.PreviousVersion = "1.2.1" }},
			{"source", func(e *extension.Extension) { e.Record.Source = extension.SourceBuiltin }},
			{"origin", func(e *extension.Extension) { e.Record.Origin = "market-b" }},
			{"digest", func(e *extension.Extension) { e.Record.PackageDigest = "sha256:def" }},
			{"installed_at", func(e *extension.Extension) { e.Record.InstalledAt = baseTime.Add(time.Second) }},
			{"dir", func(e *extension.Extension) { e.Dir = "/data/ext-2" }},
		}
		for _, mut := range identityMutations {
			other := base()
			mut.fn(other)
			if sameExtensionPackage(base(), other) {
				rt.Fatalf("package identity mutation %s kept the old-runtime barrier", mut.name)
			}
		}

		// Drain receipts are strict: zero/partial/committing never permits cutover.
		result := extension.DrainResult{
			Drained:          rapid.Bool().Draw(rt, "drained"),
			SafeToCutover:    rapid.Bool().Draw(rt, "safe"),
			Committing:       rapid.Bool().Draw(rt, "committing"),
			Resumed:          rapid.Bool().Draw(rt, "resumed"),
			EstimatedDrainMS: rapid.IntRange(0, 1000).Draw(rt, "estimate"),
			Detail:           rapid.SampledFrom([]string{"", "ok", "busy"}).Draw(rt, "detail"),
		}
		want := result.Drained && result.SafeToCutover && !result.Committing
		if got := validPackageDrainReceipt(result); got != want {
			rt.Fatalf("validPackageDrainReceipt(%+v) = %v, want %v", result, got, want)
		}
		if validPackageDrainReceipt(extension.DrainResult{}) {
			rt.Fatal("zero drain receipt was accepted")
		}

		// Module switch: an unowned program is core-provided, an absent module
		// provider is off, and the switch decides only when owned and present.
		owned, present, switched := rapid.Bool().Draw(rt, "owned"), rapid.Bool().Draw(rt, "present"), rapid.Bool().Draw(rt, "switched")
		wantModule := !owned || present && switched
		if got := programModuleEnabled(owned, present, switched); got != wantModule {
			rt.Fatalf("programModuleEnabled(%v,%v,%v) = %v, want %v", owned, present, switched, got, wantModule)
		}

		// Only an installed, non-remote package can be uninstalled by a device.
		sources := []string{extension.SourceInstalled, extension.SourceBuiltin, extension.SourceHubJSON, "other"}
		source := rapid.SampledFrom(sources).Draw(rt, "source")
		var remote *extension.Remote
		if rapid.Bool().Draw(rt, "remote") {
			remote = &extension.Remote{}
		}
		ext := &extension.Extension{Record: extension.Record{Source: source, Remote: remote}}
		wantUninstall := source == extension.SourceInstalled && remote == nil
		if got := deviceCanUninstall(ext); got != wantUninstall {
			rt.Fatalf("deviceCanUninstall(source=%q, remote=%v) = %v, want %v", source, remote != nil, got, wantUninstall)
		}
		if deviceCanUninstall(nil) {
			rt.Fatal("deviceCanUninstall(nil) = true")
		}
	})
}

type rapidJobTarget struct {
	eligible   bool
	dispatched []jobrunner.ClaimedJob
	handler    func(ctx context.Context, claimed jobrunner.ClaimedJob) (jobrunner.Outcome, error)
}

func (t *rapidJobTarget) IsHubOnCall(contract.ModuleExtensionID, string) bool { return t.eligible }

func (t *rapidJobTarget) DispatchJob(ctx context.Context, claimed jobrunner.ClaimedJob) (jobrunner.Outcome, error) {
	t.dispatched = append(t.dispatched, claimed)
	if t.handler != nil {
		return t.handler(ctx, claimed)
	}
	return jobrunner.AckOutcome(), nil
}

func rapidInvokeGuard(guard *hostmodule.Guard, ext contract.ModuleExtensionID, inv contract.InvocationID, gen contract.Generation) (bool, error) {
	cctx, err := contract.NewContext(ext, inv, contract.Method(jobrunner.MethodDispatch), gen, jobrunner.PermissionDispatch)
	if err != nil {
		return false, err
	}
	called := false
	err = guard.Invoke(context.Background(), cctx, func(context.Context) error {
		called = true
		return nil
	})
	return called, err
}

// Runner lifecycle: disabled by default; EnableExtension mints strictly
// increasing generations; disable/remove/set-enabled(false) withdraw them
// (old generations stay stale or disabled); invalid declarations are refused
// without changing state; RunOnce dispatches only eligible due pending jobs
// exactly once; terminal jobs never revisit pending.
func TestRapidJobRunnerGenerationAndQueueLifecycle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		t0 := time.Unix(1_700_000_000, 0).UTC()
		now := t0
		store := jobrunner.NewStateStore()
		target := &rapidJobTarget{eligible: true}
		guard := hostmodule.NewGuard(nil)
		runner := jobrunner.NewRunner(store, target,
			jobrunner.WithClock(func() time.Time { return now }),
			jobrunner.WithOwner("rapid-owner"),
			jobrunner.WithGuard(guard))
		exts := []contract.ModuleExtensionID{"ext-a", "ext-b"}
		keys := []string{"queue/a", "queue/b"}

		type jobInfo struct {
			ext, key, id, state string
		}
		jobs := map[string]*jobInfo{}
		var jobOrder []string
		for _, ext := range exts {
			for _, key := range keys {
				for i := 0; i < rapid.IntRange(0, 2).Draw(rt, "jobs"); i++ {
					id, err := store.Enqueue(context.Background(), ext, key,
						fmt.Sprintf("dedup-%s-%s-%d", ext, key, i), []byte("payload"), t0.UnixMilli(), t0)
					if err != nil {
						rt.Fatalf("Enqueue error = %v", err)
					}
					jobs[id] = &jobInfo{ext: string(ext), key: key, id: id, state: "pending"}
					jobOrder = append(jobOrder, id)
				}
			}
		}

		runnerEnabled := false
		extActive := map[contract.ModuleExtensionID]bool{}
		currentGen := map[contract.ModuleExtensionID]contract.Generation{}
		declared := map[contract.ModuleExtensionID]map[string]bool{}
		acked := map[string]bool{}
		lastGen := contract.Generation(0)
		invSeq := 0
		nextInv := func() contract.InvocationID {
			invSeq++
			return contract.InvocationID(fmt.Sprintf("rapid-inv-%d", invSeq))
		}
		checkStates := func() {
			rt.Helper()
			for _, id := range jobOrder {
				info := jobs[id]
				state, ok := store.StoredJobState(contract.ModuleExtensionID(info.ext), info.key, id)
				if !ok || state != info.state {
					rt.Fatalf("job %s stored state = (%q,%v), model %q", id, state, ok, info.state)
				}
				if info.state == "completed" && !acked[id] {
					rt.Fatalf("job %s completed without an ack", id)
				}
			}
		}

		for step := 0; step < rapid.IntRange(1, 18).Draw(rt, "steps"); step++ {
			switch rapid.SampledFrom([]string{
				"set_enabled", "set_enabled", "enable", "enable", "disable", "remove",
				"declare", "declare", "declare_invalid", "run", "run", "advance", "fence",
			}).Draw(rt, "op") {
			case "set_enabled":
				v := rapid.Bool().Draw(rt, "enabled")
				runner.SetEnabled(v)
				runnerEnabled = v
				if !v {
					for ext, gen := range currentGen {
						extActive[ext] = false
						if _, err := rapidInvokeGuard(guard, ext, nextInv(), gen); !errors.Is(err, hostmodule.ErrDisabled) {
							rt.Fatalf("step %d: disabled runner admitted generation %d of %s: %v", step, gen, ext, err)
						}
					}
					clear(currentGen)
				}
			case "enable":
				ext := rapid.SampledFrom(exts).Draw(rt, "ext")
				oldGen, hadOld := currentGen[ext]
				gen, err := runner.EnableExtension(ext)
				if !runnerEnabled {
					if !errors.Is(err, jobrunner.ErrRunnerDisabled) || gen != 0 {
						rt.Fatalf("step %d: EnableExtension while disabled = (%d, %v), want ErrRunnerDisabled", step, gen, err)
					}
				} else {
					if err != nil || !gen.Valid() || gen <= lastGen {
						rt.Fatalf("step %d: EnableExtension(%s) = (%d, %v), last generation %d", step, ext, gen, err, lastGen)
					}
					lastGen = gen
					currentGen[ext] = gen
					extActive[ext] = true
					if hadOld && oldGen != 0 {
						called, err := rapidInvokeGuard(guard, ext, nextInv(), oldGen)
						if called || !errors.Is(err, hostmodule.ErrStaleGeneration) {
							rt.Fatalf("step %d: old generation %d admitted after re-enable to %d: called=%v err=%v", step, oldGen, gen, called, err)
						}
					}
					if called, err := rapidInvokeGuard(guard, ext, nextInv(), gen); err != nil || !called {
						rt.Fatalf("step %d: current generation %d refused: called=%v err=%v", step, gen, called, err)
					}
				}
			case "disable":
				ext := rapid.SampledFrom(exts).Draw(rt, "ext")
				gen, hadGen := currentGen[ext]
				runner.DisableExtension(ext)
				extActive[ext] = false
				delete(currentGen, ext)
				if hadGen && runnerEnabled {
					called, err := rapidInvokeGuard(guard, ext, nextInv(), gen)
					if called || !errors.Is(err, hostmodule.ErrDisabled) {
						rt.Fatalf("step %d: disabled extension generation %d admitted: called=%v err=%v", step, gen, called, err)
					}
				}
			case "remove":
				ext := rapid.SampledFrom(exts).Draw(rt, "ext")
				gen, hadGen := currentGen[ext]
				runner.RemoveExtension(ext)
				extActive[ext] = false
				delete(currentGen, ext)
				delete(declared, ext)
				if hadGen && runnerEnabled {
					called, err := rapidInvokeGuard(guard, ext, nextInv(), gen)
					if called || !errors.Is(err, hostmodule.ErrDisabled) {
						rt.Fatalf("step %d: removed extension generation %d admitted: called=%v err=%v", step, gen, called, err)
					}
				}
			case "declare":
				ext := rapid.SampledFrom(exts).Draw(rt, "ext")
				key := rapid.SampledFrom(keys).Draw(rt, "key")
				dispatch := rapid.Bool().Draw(rt, "dispatch")
				lease := rapid.SampledFrom([]int{0, 1, jobrunner.DefaultLeaseSeconds, jobrunner.MaxLeaseSeconds}).Draw(rt, "lease")
				conc := rapid.SampledFrom([]int{0, 1, jobrunner.MaxQueueConcurrency}).Draw(rt, "conc")
				decl, err := jobrunner.NewQueueDeclaration(ext, key, dispatch, lease, conc, "")
				if err != nil {
					rt.Fatalf("step %d: valid declaration error = %v", step, err)
				}
				if err := runner.DeclareQueue(decl); err != nil {
					rt.Fatalf("step %d: DeclareQueue error = %v", step, err)
				}
				if declared[ext] == nil {
					declared[ext] = map[string]bool{}
				}
				if dispatch {
					declared[ext][key] = true
				} else {
					delete(declared[ext], key)
				}
			case "declare_invalid":
				if err := runner.DeclareQueue(jobrunner.QueueDeclaration{}); !errors.Is(err, jobrunner.ErrInvalidQueue) {
					rt.Fatalf("step %d: zero declaration error = %v, want ErrInvalidQueue", step, err)
				}
				ext := rapid.SampledFrom(exts).Draw(rt, "ext")
				if _, err := jobrunner.NewQueueDeclaration(ext, "queue/a", true, 30, 1, "node"); !errors.Is(err, jobrunner.ErrUnsupportedTarget) {
					rt.Fatalf("step %d: non-hub target error = %v, want ErrUnsupportedTarget", step, err)
				}
			case "run":
				want := map[string]bool{}
				for _, id := range jobOrder {
					info := jobs[id]
					ext := contract.ModuleExtensionID(info.ext)
					if info.state == "pending" && runnerEnabled && extActive[ext] && declared[ext][info.key] && target.eligible {
						want[id] = true
					}
				}
				before := len(target.dispatched)
				got, err := runner.RunOnce(context.Background())
				if err != nil {
					rt.Fatalf("step %d: RunOnce error = %v", step, err)
				}
				if got != len(want) || len(target.dispatched)-before != len(want) {
					rt.Fatalf("step %d: RunOnce dispatched %d (observed %d), want %d", step, got, len(target.dispatched)-before, len(want))
				}
				seen := map[string]bool{}
				for _, claimed := range target.dispatched[before:] {
					id := claimed.Job().ID
					if !want[id] || seen[id] || acked[id] {
						rt.Fatalf("step %d: ineligible or duplicate dispatch of job %s", step, id)
					}
					seen[id] = true
					info := jobs[id]
					if contract.ModuleExtensionID(info.ext) != claimed.Extension() || info.key != claimed.Queue() {
						rt.Fatalf("step %d: job %s dispatched under %s/%s, want %s/%s", step, id, claimed.Extension(), claimed.Queue(), info.ext, info.key)
					}
					info.state = "completed"
					acked[id] = true
				}
				// A second immediate pass has nothing left to dispatch.
				if again, err := runner.RunOnce(context.Background()); err != nil || again != 0 {
					rt.Fatalf("step %d: repeat RunOnce = (%d, %v), want (0, nil)", step, again, err)
				}
			case "advance":
				now = now.Add(time.Duration(rapid.IntRange(1, 3600).Draw(rt, "secs")) * time.Second)
			case "fence":
				ext := rapid.SampledFrom(exts).Draw(rt, "ext")
				if err := runner.FencePreviousRuns(context.Background(), ext); err != nil {
					rt.Fatalf("step %d: FencePreviousRuns error = %v", step, err)
				}
			}
			if runner.Enabled() != runnerEnabled {
				rt.Fatalf("step %d: runner enabled=%v, model=%v", step, runner.Enabled(), runnerEnabled)
			}
			checkStates()
			// For every extension, the guard admits only the currently active
			// generation while the runner is enabled.
			for _, ext := range exts {
				if runnerEnabled && extActive[ext] {
					if called, err := rapidInvokeGuard(guard, ext, nextInv(), currentGen[ext]); err != nil || !called {
						rt.Fatalf("step %d: active generation of %s refused: called=%v err=%v", step, ext, called, err)
					}
				} else if called, err := rapidInvokeGuard(guard, ext, nextInv(), 1); called || !errors.Is(err, hostmodule.ErrDisabled) {
					rt.Fatalf("step %d: inactive %s admitted a call: called=%v err=%v", step, ext, called, err)
				}
			}
		}

		// Drain: enable the runner and every extension, opt every queue into
		// dispatch, and verify all pending jobs complete exactly once.
		if !runnerEnabled {
			runner.SetEnabled(true)
			runnerEnabled = true
		}
		for _, ext := range exts {
			if !extActive[ext] {
				gen, err := runner.EnableExtension(ext)
				if err != nil || !gen.Valid() || gen <= lastGen {
					rt.Fatalf("drain EnableExtension(%s) = (%d, %v), last %d", ext, gen, err, lastGen)
				}
				lastGen = gen
				extActive[ext] = true
				currentGen[ext] = gen
			}
			for _, key := range keys {
				decl, err := jobrunner.NewQueueDeclaration(ext, key, true, 30, 1, "")
				if err != nil {
					rt.Fatalf("drain declaration error = %v", err)
				}
				if err := runner.DeclareQueue(decl); err != nil {
					rt.Fatalf("drain DeclareQueue error = %v", err)
				}
				if declared[ext] == nil {
					declared[ext] = map[string]bool{}
				}
				declared[ext][key] = true
			}
		}
		got, err := runner.RunOnce(context.Background())
		if err != nil {
			rt.Fatalf("drain RunOnce error = %v", err)
		}
		pending := 0
		for _, info := range jobs {
			if info.state == "pending" {
				pending++
			}
		}
		if got != pending {
			rt.Fatalf("drain dispatched %d jobs, want %d pending", got, pending)
		}
		for _, id := range jobOrder {
			jobs[id].state = "completed"
			acked[id] = true
		}
		checkStates()
		if again, err := runner.RunOnce(context.Background()); err != nil || again != 0 {
			rt.Fatalf("final RunOnce = (%d, %v), want (0, nil)", again, err)
		}
		// Every job was dispatched at most once across the entire run.
		seenJob := map[string]bool{}
		for _, claimed := range target.dispatched {
			id := claimed.Job().ID
			if seenJob[id] {
				rt.Fatalf("job %s was dispatched more than once", id)
			}
			seenJob[id] = true
		}
		if len(seenJob) != len(jobOrder) {
			rt.Fatalf("dispatched %d distinct jobs, want %d", len(seenJob), len(jobOrder))
		}
	})
}

// Unknown outcomes and disable-during-dispatch fail closed: the lease is
// frozen as unknown (never auto-replayed even after the lease expires and a new
// generation is enabled), and a re-enable gets a strictly newer generation.
func TestRapidJobRunnerUnknownAndFenceFailClosed(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		t0 := time.Unix(1_700_000_000, 0).UTC()
		now := t0
		store := jobrunner.NewStateStore()
		ext := contract.ModuleExtensionID("ext-fence")
		key := "queue/jobs"
		n := rapid.IntRange(1, 4).Draw(rt, "n")
		jobIDs := make([]string, n)
		modeOf := map[string]string{}
		for i := range n {
			id, err := store.Enqueue(context.Background(), ext, key, fmt.Sprintf("d-%d", i), []byte("payload"), t0.UnixMilli(), t0)
			if err != nil {
				rt.Fatalf("Enqueue error = %v", err)
			}
			jobIDs[i] = id
			modeOf[id] = rapid.SampledFrom([]string{"ack", "unknown", "fence"}).Draw(rt, "mode")
		}
		dispatches := map[string]int{}
		var runner *jobrunner.Runner
		target := &rapidJobTarget{eligible: true}
		target.handler = func(_ context.Context, claimed jobrunner.ClaimedJob) (jobrunner.Outcome, error) {
			id := claimed.Job().ID
			dispatches[id]++
			switch modeOf[id] {
			case "ack":
				return jobrunner.AckOutcome(), nil
			case "unknown":
				return jobrunner.UnknownOutcome(), nil
			default:
				runner.DisableExtension(claimed.Extension())
				return jobrunner.AckOutcome(), nil
			}
		}
		runner = jobrunner.NewRunner(store, target,
			jobrunner.WithClock(func() time.Time { return now }),
			jobrunner.WithOwner("rapid-outcome"))
		runner.SetEnabled(true)
		decl, err := jobrunner.NewQueueDeclaration(ext, key, true, 30, 1, "")
		if err != nil {
			rt.Fatalf("NewQueueDeclaration error = %v", err)
		}
		if err := runner.DeclareQueue(decl); err != nil {
			rt.Fatalf("DeclareQueue error = %v", err)
		}
		gen, err := runner.EnableExtension(ext)
		if err != nil {
			rt.Fatalf("EnableExtension error = %v", err)
		}
		lastGen := gen
		extEnabled := true
		terminal := map[string]string{}
		for round := 0; round < n+4; round++ {
			pending := 0
			for _, id := range jobIDs {
				if terminal[id] == "" {
					pending++
				}
			}
			if pending == 0 {
				break
			}
			if !extEnabled {
				next, err := runner.EnableExtension(ext)
				if err != nil || !next.Valid() || next <= lastGen {
					rt.Fatalf("re-enable = (%d, %v), last %d", next, err, lastGen)
				}
				lastGen = next
				extEnabled = true
			}
			countsBefore := map[string]int{}
			totalBefore := 0
			for _, c := range dispatches {
				totalBefore += c
			}
			for _, id := range jobIDs {
				countsBefore[id] = dispatches[id]
			}
			got, err := runner.RunOnce(context.Background())
			if err != nil {
				rt.Fatalf("RunOnce error = %v", err)
			}
			totalAfter := 0
			for _, c := range dispatches {
				totalAfter += c
			}
			if got != totalAfter-totalBefore || got == 0 {
				rt.Fatalf("round %d: RunOnce = %d, observed %d dispatches", round, got, totalAfter-totalBefore)
			}
			for _, id := range jobIDs {
				if dispatches[id] == countsBefore[id] {
					continue
				}
				if dispatches[id] != 1 {
					rt.Fatalf("job %s dispatched %d times", id, dispatches[id])
				}
				wantState := "completed"
				if modeOf[id] != "ack" {
					wantState = "unknown"
				}
				terminal[id] = wantState
				state, ok := store.StoredJobState(ext, key, id)
				if !ok || state != wantState {
					rt.Fatalf("job %s (%s) state = (%q,%v), want %q", id, modeOf[id], state, ok, wantState)
				}
				if modeOf[id] == "fence" {
					extEnabled = false
				}
			}
			// Advance beyond the lease timeout: unknown jobs must never become
			// due again or be redispatched.
			now = now.Add(2 * time.Hour)
		}
		for _, id := range jobIDs {
			if terminal[id] == "" || dispatches[id] != 1 {
				rt.Fatalf("job %s terminal=%q dispatches=%d", id, terminal[id], dispatches[id])
			}
			view, ok := store.InspectJob(ext, key, id, now)
			if !ok || view.State != terminal[id] {
				rt.Fatalf("job %s inspect = (%+v, %v), want state %q", id, view, ok, terminal[id])
			}
		}
		if !extEnabled {
			next, err := runner.EnableExtension(ext)
			if err != nil || next <= lastGen {
				rt.Fatalf("final re-enable = (%d, %v), last %d", next, err, lastGen)
			}
		}
		if got, err := runner.RunOnce(context.Background()); err != nil || got != 0 {
			rt.Fatalf("terminal RunOnce = (%d, %v), want (0, nil)", got, err)
		}
	})
}
