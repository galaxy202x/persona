package extmgr

import "github.com/nwverse/persona/server/internal/extension"

// autoHandoffFacts are the fail-closed eligibility facts for one built-in
// slot. They are the pure projection of Manager.autoHandoffEligible so the
// transition rules can be property-tested without a database or processes.
type autoHandoffFacts struct {
	OptedIn        bool // the extension's StandardExtension.AutoHandoff
	PersistedRow   bool // a real SourceBuiltin row exists in the store
	Enabled        bool // the live row is enabled
	Finalized      bool // InstalledAt and UpdatedAt are both set (not an uninstalled shell)
	BootstrapOK    bool // no bootstrap failure
	NoPendingGrant bool // no PendingBuiltin awaiting approval
	NotSuperseded  bool // no SupersedesPackage proxy row
	ModuleOn       bool // the module switch allows the module
	NotReadOnly    bool // no identity/bootstrap read-only problem
}

// Reasons why a built-in is not on its way to the official market
// (ExtensionView.MarketHandoff). With the states of a newer version
// (upgradeAvailable and the rest) they are the field's closed set.
const (
	handoffDisabled    = autoUpgradePausedDisabled // switched off: it waits until it is on again
	handoffNotSaved    = "not_saved"               // runs as compiled in: the owner never changed it, so there is no installation to continue
	handoffModuleOff   = "module_off"              // the module it belongs to is switched off
	handoffHubJSON     = "hub_json"                // written in hub.json by hand: changed there only
	handoffManual      = "manual"                  // its official package goes in only when the owner installs it
	handoffBuiltinOnly = "builtin_only"            // no market package may take its place
	handoffNotOffered  = "not_offered"             // the official market is not registered, not read yet, or does not list it
	handoffBlocked     = "blocked"                 // its saved installation cannot be verified (identity conflict, failed migration, changed row)
)

// autoHandoffHold is the single eligibility rule: why the slot is not handed
// off by itself, "" when it may be. Every negative fact holds it: zero silent
// installs is a hard invariant. A pending grant is upgradeNeedsConsent, the same
// answer as for a market package that asks for more.
func autoHandoffHold(f autoHandoffFacts) string {
	switch {
	case !f.OptedIn:
		return handoffManual
	case !f.ModuleOn:
		return handoffModuleOff
	case !f.BootstrapOK, !f.NotReadOnly:
		return handoffBlocked
	case !f.PersistedRow && !f.Enabled:
		return handoffDisabled // off, and never saved: off is what the owner sees
	case !f.PersistedRow, !f.Finalized:
		return handoffNotSaved
	case !f.NotSuperseded:
		return handoffBlocked
	case !f.Enabled:
		return handoffDisabled
	case !f.NoPendingGrant:
		return upgradeNeedsConsent
	}
	return ""
}

// AutoHandoffAllowed reports whether nothing holds the slot (autoHandoffHold).
func AutoHandoffAllowed(f autoHandoffFacts) bool { return autoHandoffHold(f) == "" }

// HandoffVersionAccepted decides whether a market release may be offered for a
// slot. The first SourceBuiltin -> market handoff skips cross-source SemVer
// ordering: an equal or lower market version still replaces the compiled
// implementation. Once the row is a market installation, only NewerVersion
// accepts. A malformed version is never accepted on the market path.
func HandoffVersionAccepted(firstHandoff bool, marketVersion, installedVersion string) bool {
	if marketVersion == "" {
		return false
	}
	if firstHandoff {
		return true
	}
	return extension.NewerVersion(marketVersion, installedVersion)
}

// candidateFacts are the ordering inputs of candidateIn's state switch.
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

// CandidateState is the pure precedence of the candidate state machine. It
// must stay in the same order as candidateIn's switch so a property test can
// pin the ordering invariants (blocked slots never become available, a skipped
// version wins over consent, disabled wins over consent notices, etc.).
func CandidateState(f candidateFacts) string {
	switch {
	case f.NoPackage, f.Incompatible:
		return upgradeIncompatible
	case f.Blocked:
		return upgradeFailed
	case f.SkippedVersion:
		return upgradeSkipped
	case f.Disabled:
		return upgradeOff
	case f.Rename && f.AutoOff:
		return upgradeOff
	case f.Rename:
		return upgradeNeedsConsent
	case f.NeedsConsent, f.BundleConsent:
		return upgradeNeedsConsent
	case f.AutoOff:
		return upgradeOff
	case f.Failed:
		return upgradeFailed
	case f.Busy:
		return upgradeWaitingIdle
	default:
		return upgradeAvailable
	}
}

// rollbackTransition is the durable settings effect of a watch verdict.
type rollbackTransition struct {
	SkipVersion string // version to persist in Skipped ("" none)
	BlockReason string // blockedRollbackFailed / blockedRestoreFailed / "" none
	MarkFailed  bool   // keep an in-memory failed marker for a fresh-index retry
	ClearBlock  bool   // a confirmed upgrade cleared the slot block
}

// RollbackTransition maps the startup/rollback verdict to the persisted
// transition. Clean rollback skips exactly the withdrawn version; commit and
// restore failures block the whole slot; an uncertain startup only marks the
// attempt failed for retry; a confirmed upgrade clears an earlier block.
func RollbackTransition(v int) rollbackTransition {
	switch v {
	case watchRolledBack:
		return rollbackTransition{SkipVersion: "*"}
	case watchRestoreFailed:
		return rollbackTransition{BlockReason: blockedRestoreFailed}
	case watchRollbackFailed:
		return rollbackTransition{BlockReason: blockedRollbackFailed}
	case watchUncertain:
		return rollbackTransition{MarkFailed: true}
	case watchConfirmed:
		return rollbackTransition{ClearBlock: true}
	default: // watchSuperseded: ownership moved; record nothing
		return rollbackTransition{}
	}
}
