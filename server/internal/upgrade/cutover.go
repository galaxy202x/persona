package upgrade

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/update"
)

// CutoverPlan binds each selected generation range to the identity of its active database.
// It contains no connection information and can be persisted across the process handoff.
type CutoverPlan struct{ changes []databaseChange }

type databaseChange struct {
	Part     string `json:"part"`
	Identity string `json:"identity"`
	From     int64  `json:"from_generation"`
	To       int64  `json:"to_generation,omitempty"`
}

func (p CutoverPlan) Empty() bool { return len(p.changes) == 0 }

// IncludesDatabase checks the identity observed by a stopped writer against the selected database.
func (p CutoverPlan) IncludesDatabase(track db.MigrationTrack, identity string) bool {
	return slices.ContainsFunc(p.changes, func(c databaseChange) bool {
		return c.Part == track.String() && c.Identity == identity
	})
}

func (p CutoverPlan) Parts() []string {
	parts := make([]string, len(p.changes))
	for i, c := range p.changes {
		parts[i] = c.Part
	}
	return parts
}

// Records written before range support can authorize exactly one generation.
func (c databaseChange) target() int64 {
	if c.To == 0 {
		return c.From + 1
	}
	return c.To
}

// Select records the live generation and the release's declared destination.
// Only the candidate can prove that every intervening step exists.
func (p *CutoverPlan) Select(ctx context.Context, active *db.DB, ledger db.MigrationLedger, track db.MigrationTrack, from int64) error {
	if from == 0 || ledger.Fresh() {
		return nil
	}
	if err := validatePredecessor(track, from); err != nil {
		return err
	}
	if track == db.ManagerMigrationTrack() {
		if err := ledger.RequireKnownManagerLayout(db.MigrationSteps(track)); err != nil {
			return err
		}
	}
	live := ledger.Generation(track)
	if live > from {
		return nil
	}
	identity, err := active.Identity(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(p.changes, func(c databaseChange) bool {
		return db.SamePhysicalDatabase(c.Identity, identity) || c.Part == track.String()
	}) {
		return errors.New("controlled migrations require one active database per track")
	}
	p.changes = append(p.changes, databaseChange{Part: track.String(), Identity: identity, From: live, To: from + 1})
	return nil
}

// StartupGeneration is the generation this candidate would open after applying the selected transitions.
func (p CutoverPlan) StartupGeneration(track db.MigrationTrack, live int64) int64 {
	if change := p.changeFor(track.String()); change.From != 0 {
		return change.target()
	}
	return live
}

func (p CutoverPlan) changeFor(part string) databaseChange {
	for _, change := range p.changes {
		if change.Part == part {
			return change
		}
	}
	return databaseChange{}
}

// VerifySplitManager proves that the configured Manager is the separate database with the live Manager data.
// A fresh split has no copy in the Hub. A move from a shared database must identify both peers.
func VerifySplitManager(ctx context.Context, hub, manager *db.DB) error {
	hubID, err := hub.Identity(ctx)
	if err != nil {
		return err
	}
	managerID, err := manager.Identity(ctx)
	if err != nil {
		return err
	}
	_, out, err := hub.ManagerMovePeers(ctx)
	if err != nil {
		return err
	}
	in, _, err := manager.ManagerMovePeers(ctx)
	if err != nil {
		return err
	}
	if !db.SamePhysicalDatabase(hubID, managerID) {
		if in == hubID && out == managerID {
			return nil
		}
		if in == "fresh install" && out == "" {
			shared, err := hub.HasManagerData(ctx)
			if err != nil || !shared {
				return err
			}
		}
	}
	return errors.New("active Hub and Manager databases do not have matching move records")
}

// BackupRoot is owned by the installation journal. Operators retain it separately from Web Development backups.
func (s InstallState) BackupRoot() string { return s.path("backups") }

func (s InstallState) BackupPath(candidate CandidateID, now time.Time) string {
	return filepath.Join(s.BackupRoot(), "snapshot-"+now.UTC().Format("20060102T150405.000000000Z")+"-"+candidate.String())
}

type cutoverDatabase struct {
	database *db.DB
	policy   db.CompatibilityPolicy
	steps    []MigrationUnit
}

// CutoverStartupReserve leaves time for the candidate to serve after the cutover or report a pre-commit failure.
const CutoverStartupReserve = 30 * time.Second

const minimumCommitBudget = 30 * time.Second

// commitBudget is the time the selected steps need after the boundary. They run one after another under one deadline.
func commitBudget(databases ...cutoverDatabase) time.Duration {
	var total time.Duration
	for _, database := range databases {
		for _, unit := range database.steps {
			total += unit.migration.MinCommitBudget
		}
	}
	return max(total, minimumCommitBudget)
}

// ExecuteCutover backs up the stopped databases and crosses the durable commit boundary once. All validation and
// backup failures before MarkMayCommit leave rollback available. A transaction error after that marker preserves
// the fence and recovery material. The caller supplies the candidate's compiled policy, every active track it will
// open, and a single deadline covering lock waits, backup and all transactions.
func (s InstallState) ExecuteCutover(ctx context.Context, id AttemptID, registry Registry, published func() (json.RawMessage, error),
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy, targets []backup.Target,
	archive backup.ControlledBackup, programs []update.Swapped, progress func(int), mayCommit func(), logf func(string, ...any)) error {
	// Use a separate lock from the journal: a rolling-back supervisor must be able to claim the attempt while
	// a backup is in flight, and a second candidate must never publish or commit the same attempt concurrently.
	if err := backup.PrepareControlledBackupRoot(s.BackupRoot()); err != nil {
		return err
	}
	unlock, err := managerconf.LockDir(s.BackupRoot())
	if err != nil {
		return err
	}
	defer unlock()
	status, err := s.Inspect()
	if err != nil {
		return err
	}
	if status.AttemptID() != id || status.Phase() != Quiesced() || status.Intent().Cutover().Empty() {
		return ErrInstallTransition
	}
	if err := checkCommitBudget(ctx, minimumCommitBudget); err != nil {
		return err
	}
	// Use the candidate's release declaration, never a destination inferred
	// from the journal or the highest registered (possibly dormant) unit.
	raw, err := published()
	if err != nil {
		return err
	}
	release, err := ParseHubPolicy(raw)
	if err != nil {
		return err
	}
	plan := status.Intent().Cutover()
	if !slices.Equal(plan.Parts(), status.record.Databases) {
		return ErrInstallTransition
	}
	var databases []backup.ControlledDatabase
	var selected []cutoverDatabase
	for _, change := range plan.changes {
		i := slices.IndexFunc(targets, func(target backup.Target) bool { return target.Part == change.Part })
		if i < 0 {
			return ErrInstallState
		}
		target := targets[i]
		active, err := change.open(ctx, target, registry, release, compatibility)
		if err != nil {
			return err
		}
		active.database.Close()
		selected = append(selected, active)
		databases = append(databases, backup.NewControlledDatabase(target, change.Identity, change.From, change.target()))
	}
	// The backup only spends more of the deadline, so stop now if the steps no longer fit in it.
	if err := checkCommitBudget(ctx, commitBudget(selected...)); err != nil {
		return err
	}
	destination, _, previous := status.Intent().RecoveryMaterial()
	var sources []string
	var archivePrograms []backup.ControlledProgram
	for _, program := range programs {
		if !filepath.IsAbs(program.Target) {
			return ErrInstallState
		}
		if program.Prev != "" {
			sources = append(sources, program.Prev)
		}
		archivePrograms = append(archivePrograms, backup.NewControlledProgram(program.Target, program.Prev))
	}
	if filepath.Dir(destination) != s.BackupRoot() || !slices.Equal(previous, sources) {
		return ErrInstallState
	}
	if err := archive.Save(ctx, destination, archivePrograms, databases, progress); err != nil {
		return err
	}
	if logf == nil {
		logf = log.Printf
	}
	if err := backup.RotateControlledBackups(s.BackupRoot(), destination); err != nil {
		logf("rotate controlled upgrade backups: %v", err)
	}
	// Build the paired recovery checklist from the verified backup and the candidate artifacts before crossing the
	// commit fence. It is persisted atomically with may_commit so a crash at the boundary still leaves complete
	// evidence for offline reconciliation instead of an opaque blind rollback.
	manifest := s.newRecoveryManifest(status, plan, destination, archive.ToVersion(), programs, previous)
	// Reopen only after Save has verified stopped writers. Discard all
	// pre-backup snapshots and check unchanged tracks for direct startup too.
	migrations := make(map[string]cutoverDatabase, len(plan.changes))
	for _, target := range targets {
		change := plan.changeFor(target.Part)
		active, err := change.open(ctx, target, registry, release, compatibility)
		if err != nil {
			return err
		}
		defer active.database.Close()
		if len(active.steps) != 0 {
			migrations[change.Part] = active
		}
	}
	if len(migrations) != len(plan.changes) {
		return ErrInstallTransition
	}
	if err := s.markCutoverMayCommit(ctx, status, manifest, commitBudget(slices.Collect(maps.Values(migrations))...)); err != nil {
		return err
	}
	if mayCommit != nil {
		mayCommit()
	}
	for _, change := range plan.changes {
		m := migrations[change.Part]
		for i, unit := range m.steps {
			permission := AuthorizeMigration(m.database, unit, true)
			if i == len(m.steps)-1 {
				permission.final = &m.policy
			}
			started := time.Now()
			_, err := unit.Apply(ctx, m.database, permission)
			elapsed := time.Since(started)
			if err != nil {
				failure := fmt.Sprintf("%s/%s", change.Part, unit.ID())
				journalErr := s.recordCutoverFailure(id, failure)
				message := fmt.Sprintf("controlled migration %s failed after %s (recovery set %s, previous programs %q)", failure, elapsed, destination, previous)
				logf("%s", message)
				return errors.Join(fmt.Errorf("%s: %w", message, err), journalErr)
			}
			logf("controlled migration %s/%s committed in %s", change.Part, unit.ID(), elapsed)
		}
	}
	if err := s.RecordCommitted(id); err != nil {
		// The database commit may already be durable even though the receipt write failed. Keep the fence and persist
		// the paired manifest at commit_unknown; never infer a blind automatic rollback from an unproved outcome.
		unknownErr := s.recordCommitOutcomeUnknown(id, "commit_receipt_unconfirmed")
		return errors.Join(fmt.Errorf("controlled migration commit could not be confirmed: %w", err), unknownErr)
	}
	return nil
}

// newRecoveryManifest assembles the complete paired recovery checklist for one cutover attempt. Candidate artifact
// digests are best-effort: an unreadable target is recorded with an empty digest rather than blocking the fence, and
// the backup manifest remains the authoritative checksum inventory.
func (s InstallState) newRecoveryManifest(status InstallStatus, plan CutoverPlan, destination, label string,
	programs []update.Swapped, previous []string) *recoveryManifest {
	artifacts := make([]recoveryArtifact, 0, len(programs))
	for _, program := range programs {
		artifacts = append(artifacts, recoveryArtifact{Target: program.Target, SHA256: sha256File(program.Target)})
	}
	backupManifest := filepath.Join(destination, backup.ManifestFileName)
	return &recoveryManifest{
		CandidateID:      status.CandidateID().String(),
		CandidateLabel:   label,
		CandidateBuild:   status.record.Build,
		Artifacts:        artifacts,
		Stage:            mayCommit,
		Generations:      recoveryGenerations(plan.changes),
		BackupPath:       destination,
		BackupManifest:   backupManifest,
		PreviousPrograms: slices.Clone(previous),
		ReconcilePaths:   []string{s.path(attemptFile), backupManifest},
		RecordedAt:       time.Now().UTC(),
	}
}

func recoveryGenerations(changes []databaseChange) []recoveryGeneration {
	out := make([]recoveryGeneration, 0, len(changes))
	for _, change := range changes {
		out = append(out, recoveryGeneration{
			Part:     change.Part,
			Identity: change.Identity,
			From:     change.From,
			To:       change.target(),
		})
	}
	return out
}

// sha256File returns the lowercase hex SHA-256 of a regular file, or "" when it cannot be read or hashed.
func sha256File(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// open resolves the steps again from the live ledger and runs their prechecks. ExecuteCutover calls it before the
// backup and before the commit boundary, so neither a stale plan nor data a step cannot convert crosses it.
func (c databaseChange) open(ctx context.Context, target backup.Target, registry Registry, release HubPolicy,
	compatibility func(db.MigrationTrack) db.CompatibilityPolicy) (cutoverDatabase, error) {
	var track db.MigrationTrack
	var sets db.Sets
	var from int64
	switch target.Part {
	case db.HubMigrationTrack().String():
		track, sets, from = db.HubMigrationTrack(), db.HubSet, release.rules.HubFrom
	case db.ManagerMigrationTrack().String():
		track, sets, from = db.ManagerMigrationTrack(), db.ManagerSet, release.rules.ManagerFrom
	default:
		return cutoverDatabase{}, ErrInstallState
	}
	d, err := db.Attach(ctx, target.URL, sets)
	if err != nil {
		return cutoverDatabase{}, err
	}
	policy := compatibility(track)
	steps, err := c.resolve(ctx, d, registry, policy, from)
	if err != nil {
		d.Close()
		return cutoverDatabase{}, err
	}
	for _, unit := range steps {
		if err := db.PrecheckControlledMigration(ctx, d, unit.migration); err != nil {
			d.Close()
			return cutoverDatabase{}, err
		}
	}
	return cutoverDatabase{database: d, policy: policy, steps: steps}, nil
}

func (c databaseChange) resolve(ctx context.Context, d *db.DB, registry Registry, policy db.CompatibilityPolicy, from int64) ([]MigrationUnit, error) {
	ledger, err := db.ReadMigrationLedger(ctx, d)
	if err != nil {
		return nil, err
	}
	steps, err := registry.ResolveMigrationRange(policy, from, ledger)
	if err != nil {
		return nil, err
	}
	if len(steps) == 0 && c.Part == "" {
		return nil, nil
	}
	live := ledger.Generation(policy.Track)
	to := live
	if len(steps) != 0 {
		to = steps[len(steps)-1].migration.TargetGeneration()
	}
	if len(steps) == 0 || c.Part != policy.Track.String() || c.From != live || c.target() != to {
		return nil, fmt.Errorf("%w: %s candidate needs %d to %d, journal selects %d to %d", ErrInstallTransition, policy.Track, live, to, c.From, c.To)
	}
	identity, err := d.Identity(ctx)
	if err != nil {
		return nil, err
	}
	if identity != c.Identity {
		return nil, errors.New("configured database no longer matches the database admitted for cutover")
	}
	return steps, nil
}

func checkCommitBudget(ctx context.Context, needed time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) < needed {
		return fmt.Errorf("controlled migration needs at least %s to commit: %w", needed, context.DeadlineExceeded)
	}
	return nil
}
