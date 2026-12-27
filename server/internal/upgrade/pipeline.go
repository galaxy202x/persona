package upgrade

import (
	"fmt"
	"math"
	"slices"

	"github.com/nwverse/persona/server/internal/db"
)

func validatePredecessor(track db.MigrationTrack, from int64) error {
	if from < 0 || from == math.MaxInt64 {
		return fmt.Errorf("%w: invalid %s predecessor %d", db.ErrMigrationPrerequisite, track, from)
	}
	return nil
}

// ResolveMigrationRange plans one track from a read snapshot. The release declares
// the last predecessor, or zero for direct startup. Selection grants no permission
// to execute a step. Each step still needs its own locked prerequisite check.
func (r Registry) ResolveMigrationRange(policy db.CompatibilityPolicy, fromGeneration int64, ledger db.MigrationLedger) ([]MigrationUnit, error) {
	track := policy.Track
	if err := r.requireKnownLayout(track, ledger); err != nil {
		return nil, err
	}
	live := ledger.Generation(track)
	steps, err := r.resolveMigrationRange(policy, fromGeneration, live, ledger.Fresh(), ledger.Receipts(track), ledger.ClassifyAt)
	if err == nil && len(steps) != 0 && !steps[0].migration.Matches(ledger) {
		return nil, fmt.Errorf("%w: %s/%s cannot start at generation %d", db.ErrMigrationPrerequisite, track, steps[0].ID(), live)
	}
	return steps, err
}

// steps is every step this candidate can explain: the ones it may run and the history its catalog declares.
func (r Registry) steps(track db.MigrationTrack) []db.ControlledMigration {
	catalog := r.catalog
	if catalog == nil {
		catalog = db.MigrationSteps
	}
	steps := slices.Clone(catalog(track))
	for _, unit := range r.units {
		if unit.migration.Track == track {
			steps = append(steps, unit.migration)
		}
	}
	return steps
}

func (r Registry) requireKnownLayout(track db.MigrationTrack, ledger db.MigrationLedger) error {
	if track != db.ManagerMigrationTrack() {
		return nil
	}
	return ledger.RequireKnownManagerLayout(r.steps(track))
}

type classifyAt func(db.CompatibilityPolicy, int64) (db.Compatibility, error)

func (p HubPolicy) predecessor(track db.MigrationTrack) int64 {
	if track == db.ManagerMigrationTrack() {
		return p.rules.ManagerFrom
	}
	return p.rules.HubFrom
}

func startupTarget(live, from int64) int64 {
	return max(live, from+1)
}

// CheckStartup checks the generation selected by the Hub against the release's
// declaration. A probe authorizes no writes.
func (r Registry) CheckStartup(policy db.CompatibilityPolicy, release HubPolicy, target int64, ledger db.MigrationLedger) error {
	live, from := ledger.Generation(policy.Track), release.predecessor(policy.Track)
	if !ledger.Fresh() && target != startupTarget(live, from) {
		return db.ErrMigrationPrerequisite
	}
	if err := r.requireKnownLayout(policy.Track, ledger); err != nil {
		return err
	}
	receipts := ledger.Receipts(policy.Track)
	if target-live > 1 || policy.Track == db.ManagerMigrationTrack() && len(receipts) != 0 {
		_, err := r.ResolveMigrationRange(policy, from, ledger)
		return err
	}
	return r.checkShortStartup(policy, live, target, ledger.ClassifyAt)
}

func (r Registry) checkCandidateStartup(policy db.CompatibilityPolicy, from, target int64, ledger *candidateLedger) error {
	live := ledger.Generation
	if !ledger.Fresh && target != startupTarget(live, from) {
		return db.ErrMigrationPrerequisite
	}
	if policy.Track == db.ManagerMigrationTrack() && !ledger.Fresh && live > db.BaselineGeneration && len(ledger.Receipts) == 0 {
		// A generation above the baseline exists only because a receipt records it. Without one, refuse.
		return db.ErrMigrationPrerequisite
	}
	if !ledger.needsChain(from) && len(ledger.Receipts) == 0 {
		return r.checkShortStartup(policy, live, target, ledger.ClassifyAt)
	}
	if ledger.LatestMigration <= 0 {
		return db.ErrMigrationPrerequisite
	}
	receipts := make([]db.MigrationReceipt, len(ledger.Receipts))
	for i, receipt := range ledger.Receipts {
		receipts[i] = db.MigrationReceipt{Track: policy.Track, Generation: receipt.Generation, UnitID: receipt.Unit}
	}
	_, err := r.resolveMigrationRange(policy, from, live, ledger.Fresh, receipts, ledger.ClassifyAt)
	return err
}

// Legacy direct and single-hop probes carry no receipt history. The compiled
// declaration already proves registration. Still check the selected step's
// ordinary milestones, including on a generation above the baseline.
func (r Registry) checkShortStartup(policy db.CompatibilityPolicy, live, target int64, classify classifyAt) error {
	if err := checkWriteWindow(policy, target, classify); err != nil || target == live {
		return err
	}
	for _, unit := range r.units {
		if unit.migration.Track == policy.Track && unit.migration.Covers(live) {
			return unit.checkMilestones(policy, target, classify)
		}
	}
	return nil
}

func checkWriteWindow(policy db.CompatibilityPolicy, target int64, classify classifyAt) error {
	result, err := classify(policy, target)
	if err != nil {
		return err
	}
	if !result.Writable {
		return fmt.Errorf("%w: %s generation %d, missing milestones %v", db.ErrUnsupportedGeneration, policy.Track, target, result.MissingMigrations)
	}
	return nil
}

func (u MigrationUnit) checkMilestones(policy db.CompatibilityPolicy, target int64, classify classifyAt) error {
	if len(u.migration.RequiredMigrations) == 0 {
		return nil
	}
	policy.RequiredMigrations = u.migration.RequiredMigrations
	if check, err := classify(policy, target); err != nil || !check.Writable {
		return fmt.Errorf("%w: %s/%s requires %v", db.ErrMigrationPrerequisite, policy.Track, u.ID(), check.MissingMigrations)
	}
	return nil
}

// claimedManager recognizes the owner-confirmed Health claim, which no executable step records.
func claimedManager(track db.MigrationTrack, receipts []db.MigrationReceipt) bool {
	return track == db.ManagerMigrationTrack() && db.HealthAuthorityClaimedReceipts(receipts)
}

// Both ledger views classify ordinary milestones at the final generation,
// never at an intermediate generation the candidate need not support.
func (r Registry) resolveMigrationRange(policy db.CompatibilityPolicy, from, live int64, fresh bool, receipts []db.MigrationReceipt,
	classify classifyAt) ([]MigrationUnit, error) {
	if err := validatePredecessor(policy.Track, from); err != nil {
		return nil, err
	}
	if claimedManager(policy.Track, receipts) {
		policy = db.HealthAuthorityCompatibility(policy)
	}
	target := startupTarget(live, from)
	if err := checkWriteWindow(policy, target, classify); err != nil || fresh {
		return nil, err
	}
	steps, err := r.resolveSteps(policy.Track, receipts, target)
	if err != nil {
		return nil, err
	}
	recorded := int64(db.BaselineGeneration)
	for _, receipt := range receipts {
		recorded = max(recorded, receipt.Generation)
	}
	if recorded != live {
		return nil, fmt.Errorf("%w: %s receipts disagree with generation %d", db.ErrMigrationPrerequisite, policy.Track, live)
	}
	for _, unit := range steps {
		if err := unit.checkMilestones(policy, target, classify); err != nil {
			return nil, err
		}
	}
	return steps, nil
}

// resolveSteps walks the ordered receipts before selecting any future steps. A joining step is one step
// however many generations it covers, so the number of steps says nothing about the generations crossed.
func (r Registry) resolveSteps(track db.MigrationTrack, receipts []db.MigrationReceipt, target int64) ([]MigrationUnit, error) {
	var units []MigrationUnit
	known := make(map[string]db.ControlledMigration)
	for _, unit := range r.units {
		m := unit.migration
		if m.Track != track {
			continue
		}
		if slices.ContainsFunc(units, func(u MigrationUnit) bool { return conflicts(u.migration, m) }) {
			return nil, fmt.Errorf("%w: conflicting %s unit %q at generation %d", db.ErrMigrationPrerequisite, track, m.ID, m.FromGeneration)
		}
		units = append(units, unit)
		known[m.ID] = m
	}
	// A catalog entry proves historical identity even when the installation
	// hasn't registered that step for execution.
	for _, m := range r.steps(track) {
		if slices.ContainsFunc(units, func(u MigrationUnit) bool {
			same := u.ID() == m.ID && u.migration.FromGeneration == m.FromGeneration && u.migration.JoinsFrom == m.JoinsFrom
			return !same && conflicts(u.migration, m)
		}) {
			return nil, fmt.Errorf("%w: %s registry conflicts with catalog unit %q at generation %d", db.ErrMigrationPrerequisite, track, m.ID, m.FromGeneration)
		}
		known[m.ID] = m
	}

	live := int64(db.BaselineGeneration)
	if claimedManager(track, receipts) {
		// The claim's exact receipts are all known: the optional generation-2 Manager cutover, the generation-3 marker
		// and the generation-4 to-do split, in whichever order they committed. None is a pending executable unit. Every
		// other receipt history takes the ordinary validation loop below.
		for _, receipt := range receipts {
			live = max(live, receipt.Generation)
		}
	} else {
		for i, receipt := range receipts {
			// A legacy fresh installation replaces only the initial prefix.
			if i == 0 && receipt.IsFreshInstallReceipt() {
				live = receipt.Generation
				continue
			}
			step, ok := known[receipt.UnitID]
			if !ok || !step.StartsFrom(live, receipts) || step.TargetGeneration() != receipt.Generation {
				return nil, fmt.Errorf("%w: %s receipt %q at generation %d does not follow generation %d", db.ErrMigrationPrerequisite, track, receipt.UnitID, receipt.Generation, live)
			}
			live = receipt.Generation
		}
	}

	var steps []MigrationUnit
	for live < target {
		i := slices.IndexFunc(units, func(u MigrationUnit) bool { return u.migration.StartsFrom(live, receipts) })
		if i < 0 {
			return nil, fmt.Errorf("%w: no %s step registered from generation %d", db.ErrMigrationPrerequisite, track, live)
		}
		unit := units[i]
		if !unit.RequiresStoppedBackup() {
			return nil, fmt.Errorf("%w: %s/%s does not require a stopped backup", db.ErrMigrationPrerequisite, track, unit.ID())
		}
		steps = append(steps, unit)
		live = unit.migration.TargetGeneration()
	}
	if len(steps) != 0 && live != target {
		return nil, fmt.Errorf("%w: %s steps end at generation %d, want %d", db.ErrMigrationPrerequisite, track, live, target)
	}
	return steps, nil
}
