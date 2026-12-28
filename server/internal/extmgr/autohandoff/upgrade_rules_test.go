package autohandoff_test

// Property tests of the upgrade candidate state precedence and rollback
// transitions. Pure and deterministic: no time.Sleep, goroutines, database or
// wall clock. Oracles are written from the stated invariants, not copied from
// the implementation.

import (
	"testing"

	"github.com/nwverse/persona/server/internal/extmgr/autohandoff"
	"pgregory.net/rapid"
)

// Candidate state precedence is total: the highest-priority true fact decides,
// and no state can be both a blocking failure and an available upgrade.
func TestRapidCandidateStatePrecedence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		f := autohandoff.CandidateFacts{
			NoPackage:      rapid.Bool().Draw(rt, "noPackage"),
			Incompatible:   rapid.Bool().Draw(rt, "incompatible"),
			Blocked:        rapid.Bool().Draw(rt, "blocked"),
			SkippedVersion: rapid.Bool().Draw(rt, "skipped"),
			Disabled:       rapid.Bool().Draw(rt, "disabled"),
			Rename:         rapid.Bool().Draw(rt, "rename"),
			AutoOff:        rapid.Bool().Draw(rt, "autoOff"),
			NeedsConsent:   rapid.Bool().Draw(rt, "needsConsent"),
			BundleConsent:  rapid.Bool().Draw(rt, "bundleConsent"),
			Failed:         rapid.Bool().Draw(rt, "failed"),
			Busy:           rapid.Bool().Draw(rt, "busy"),
		}
		got := autohandoff.CandidateState(f)
		switch {
		case f.NoPackage || f.Incompatible:
			if got != autohandoff.UpgradeIncompatible {
				rt.Fatalf("incompatible must win, got %q", got)
			}
		case f.Blocked:
			if got != autohandoff.UpgradeFailed {
				rt.Fatalf("blocked slot must surface as failed, got %q", got)
			}
		case f.SkippedVersion:
			if got != autohandoff.UpgradeSkipped {
				rt.Fatalf("skipped version must win, got %q", got)
			}
		case f.Disabled:
			if got != autohandoff.UpgradeOff {
				rt.Fatalf("disabled must pause, got %q", got)
			}
		case f.Rename:
			want := autohandoff.NeedsPermission
			if f.AutoOff {
				want = autohandoff.UpgradeOff
			}
			if got != want {
				rt.Fatalf("rename precedence wrong: %q want %q", got, want)
			}
		case f.NeedsConsent || f.BundleConsent:
			if got != autohandoff.NeedsPermission {
				rt.Fatalf("consent needed, got %q", got)
			}
		case f.AutoOff:
			if got != autohandoff.UpgradeOff {
				rt.Fatalf("auto-off must win over failed/busy, got %q", got)
			}
		case f.Failed:
			if got != autohandoff.UpgradeFailed {
				rt.Fatalf("failed must be retried-state, got %q", got)
			}
		case f.Busy:
			if got != autohandoff.UpgradeWaitingIdle {
				rt.Fatalf("busy must wait, got %q", got)
			}
		default:
			if got != autohandoff.UpgradeAvailable {
				rt.Fatalf("all-clear must be available, got %q", got)
			}
		}
	})
}

// Rollback transitions are exclusive and persistent: clean rollback skips the
// version; commit/restore failures block the slot; uncertainty only fails the
// attempt; confirmation clears blocks; supersession writes nothing.
func TestRapidRollbackTransitions(t *testing.T) {
	verdicts := []int{
		autohandoff.VerdictConfirmed, autohandoff.VerdictRolledBack,
		autohandoff.VerdictUncertain, autohandoff.VerdictRollbackFailed,
		autohandoff.VerdictRestoreFailed, autohandoff.VerdictSuperseded,
	}
	rapid.Check(t, func(rt *rapid.T) {
		v := rapid.SampledFrom(verdicts).Draw(rt, "verdict")
		tr := autohandoff.RollbackTransition(v)
		switch v {
		case autohandoff.VerdictRolledBack:
			if tr.SkipVersion != "*" || tr.BlockReason != "" || tr.MarkFailed || tr.ClearBlock {
				rt.Fatalf("clean rollback transition wrong: %+v", tr)
			}
		case autohandoff.VerdictRestoreFailed:
			if tr.BlockReason != autohandoff.BlockRestoreFailed || tr.SkipVersion != "" {
				rt.Fatalf("restore failure must block without skipping: %+v", tr)
			}
		case autohandoff.VerdictRollbackFailed:
			if tr.BlockReason != autohandoff.BlockRollbackFailed || tr.SkipVersion != "" {
				rt.Fatalf("commit failure must block without skipping: %+v", tr)
			}
		case autohandoff.VerdictUncertain:
			if !tr.MarkFailed || tr.BlockReason != "" || tr.SkipVersion != "" || tr.ClearBlock {
				rt.Fatalf("uncertain startup must only mark failed: %+v", tr)
			}
		case autohandoff.VerdictConfirmed:
			if !tr.ClearBlock || tr.BlockReason != "" || tr.SkipVersion != "" || tr.MarkFailed {
				rt.Fatalf("confirmed upgrade must clear block: %+v", tr)
			}
		default:
			if tr != (autohandoff.RollbackEffect{}) {
				rt.Fatalf("superseded verdict must record nothing: %+v", tr)
			}
		}
	})
}
