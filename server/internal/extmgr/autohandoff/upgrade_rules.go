package autohandoff

// Upgrade states of a newer version (ExtensionUpgrade.State). They mirror the
// hub's upgrade state strings; the candidate state machine is pure so its
// precedence stays testable without a manager.
const (
	UpgradeAvailable    = "available"
	UpgradeWaitingIdle  = "waiting_idle"
	UpgradeOff          = "off"
	UpgradeSkipped      = "skipped"
	UpgradeFailed       = "failed"
	UpgradeIncompatible = "incompatible"
)

type candidateFacts struct {
	NoPackage      bool
	Incompatible   bool
	Blocked        bool
	SkippedVersion bool
	Disabled       bool
	Rename         bool
	AutoOff        bool
	NeedsConsent   bool
	BundleConsent  bool
	Failed         bool
	Busy           bool
}

// CandidateFacts are the ordering inputs of the manager's candidate state switch.
type CandidateFacts = candidateFacts

// CandidateState is the pure precedence of the candidate state machine. It
// must stay in the same order as the manager's switch so a property test can
// pin the ordering invariants (blocked slots never become available, a skipped
// version wins over consent, disabled wins over consent notices, etc.).
func CandidateState(f CandidateFacts) string {
	switch {
	case f.NoPackage, f.Incompatible:
		return UpgradeIncompatible
	case f.Blocked:
		return UpgradeFailed
	case f.SkippedVersion:
		return UpgradeSkipped
	case f.Disabled:
		return UpgradeOff
	case f.Rename && f.AutoOff:
		return UpgradeOff
	case f.Rename:
		return NeedsPermission
	case f.NeedsConsent, f.BundleConsent:
		return NeedsPermission
	case f.AutoOff:
		return UpgradeOff
	case f.Failed:
		return UpgradeFailed
	case f.Busy:
		return UpgradeWaitingIdle
	default:
		return UpgradeAvailable
	}
}

// Watch verdict numbers match the extmgr watch* verdicts the manager switches
// on: 0 confirmed, 1 rolled back, 2 uncertain, 3 rollback failed, 4 restore
// failed, 5 superseded.
const (
	VerdictConfirmed      = 0
	VerdictRolledBack     = 1
	VerdictUncertain      = 2
	VerdictRollbackFailed = 3
	VerdictRestoreFailed  = 4
	VerdictSuperseded     = 5
)

// Block reasons persisted when a rollback or restore cannot leave the slot.
const (
	BlockRestoreFailed  = "restore_failed"
	BlockRollbackFailed = "rollback_failed"
)

type rollbackEffect struct {
	SkipVersion string // "*" for the watched version; "" none
	BlockReason string // BlockRollbackFailed / BlockRestoreFailed / "" none
	MarkFailed  bool   // keep an in-memory failed marker for a fresh-index retry
	ClearBlock  bool   // a confirmed upgrade cleared the slot block
}

// RollbackEffect is the durable settings effect of a watch verdict.
type RollbackEffect = rollbackEffect

// RollbackTransition maps the startup/rollback verdict to the persisted
// transition. Clean rollback skips exactly the withdrawn version; commit and
// restore failures block the whole slot; an uncertain startup only marks the
// attempt failed for retry; a confirmed upgrade clears an earlier block.
func RollbackTransition(verdict int) RollbackEffect {
	switch verdict {
	case VerdictRolledBack:
		return RollbackEffect{SkipVersion: "*"}
	case VerdictRestoreFailed:
		return RollbackEffect{BlockReason: BlockRestoreFailed}
	case VerdictRollbackFailed:
		return RollbackEffect{BlockReason: BlockRollbackFailed}
	case VerdictUncertain:
		return RollbackEffect{MarkFailed: true}
	case VerdictConfirmed:
		return RollbackEffect{ClearBlock: true}
	default: // VerdictSuperseded: ownership moved; record nothing
		return RollbackEffect{}
	}
}
