package upgrade

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/update"
)

func cutoverManifestIntent(t *testing.T, home string) SwitchIntent {
	t.Helper()
	intent := testSwitchIntent(t, home)
	plan := CutoverPlan{changes: []databaseChange{{Part: "hub", Identity: "db-hub-id", From: 4, To: 6}}}
	return intent.WithCutover(plan, 42)
}

func fenceAttemptWithManifest(t *testing.T, s InstallState, intent SwitchIntent) (AttemptID, InstallStatus, *recoveryManifest) {
	t.Helper()
	id, err := s.Begin(intent)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkQuiesced(id); err != nil {
		t.Fatal(err)
	}
	status, err := s.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	plan := status.Intent().Cutover()
	backup, _, _ := status.Intent().RecoveryMaterial()
	previous := []string{filepath.Join(s.home, "persona-hub.prev")}
	candidate := filepath.Join(t.TempDir(), "personad")
	if err := os.WriteFile(candidate, []byte("candidate-artifact-bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := s.newRecoveryManifest(status, plan, backup, "v0.27.0",
		[]update.Swapped{{Target: candidate, Prev: previous[0]}}, previous)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := s.markCutoverMayCommit(ctx, status, manifest, minimumCommitBudget); err != nil {
		t.Fatal(err)
	}
	return id, status, manifest
}

func TestRecoveryManifestPersistedAtCommitFence(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	s := InstallStateAt(home)
	intent := cutoverManifestIntent(t, home)
	id, _, _ := fenceAttemptWithManifest(t, s, intent)

	status, err := s.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	if status.Phase() != MayCommit() || !status.BlocksRollback() {
		t.Fatalf("fence phase=%s blocks=%v, want may_commit blocked", status.Phase(), status.BlocksRollback())
	}
	got := status.record.Recovery
	if got == nil {
		t.Fatal("commit fence did not persist the paired recovery manifest")
	}
	if got.CandidateID != id.String() && got.CandidateID != intent.CandidateID().String() {
		t.Fatalf("candidate id %q does not match attempt %q / intent %q", got.CandidateID, id, intent.CandidateID())
	}
	if got.CandidateLabel != "v0.27.0" || got.CandidateBuild != 42 {
		t.Fatalf("candidate label/build = %q/%d, want v0.27.0/42", got.CandidateLabel, got.CandidateBuild)
	}
	if got.Stage != mayCommit {
		t.Fatalf("stage = %q, want may_commit", got.Stage)
	}
	if len(got.Generations) != 1 || got.Generations[0].Part != "hub" ||
		got.Generations[0].From != 4 || got.Generations[0].To != 6 || got.Generations[0].Identity != "db-hub-id" {
		t.Fatalf("generations = %+v, want hub 4->6 identity snapshot", got.Generations)
	}
	if len(got.Artifacts) != 1 {
		t.Fatalf("artifacts = %+v, want one candidate digest", got.Artifacts)
	}
	sum := sha256.Sum256([]byte("candidate-artifact-bytes"))
	if got.Artifacts[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("artifact digest = %q, want %x", got.Artifacts[0].SHA256, sum)
	}
	if got.BackupManifest != filepath.Join(got.BackupPath, "manifest.json") {
		t.Fatalf("backup manifest = %q, want <backup>/manifest.json", got.BackupManifest)
	}
	if len(got.PreviousPrograms) != 1 || got.PreviousPrograms[0] != filepath.Join(home, "persona-hub.prev") {
		t.Fatalf("previous programs = %+v", got.PreviousPrograms)
	}
	if len(got.ReconcilePaths) != 2 || got.ReconcilePaths[0] != s.path(attemptFile) || got.ReconcilePaths[1] != got.BackupManifest {
		t.Fatalf("reconcile paths = %+v, want attempt journal and backup manifest", got.ReconcilePaths)
	}

	// The manifest is in the private atomic journal and survives a reload from disk.
	raw, err := os.ReadFile(s.path(attemptFile))
	if err != nil {
		t.Fatal(err)
	}
	var reloaded installRecord
	if err := json.Unmarshal(raw, &reloaded); err != nil {
		t.Fatal(err)
	}
	if reloaded.Recovery == nil || reloaded.Recovery.CandidateLabel != "v0.27.0" {
		t.Fatalf("manifest did not round-trip through JSON: %+v", reloaded.Recovery)
	}
	for _, want := range []string{"recovery_manifest", "v0.27.0", "db_generations", "backup_manifest", "sha256", "reconcile_paths"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("journal JSON missing %q", want)
		}
	}
}

func TestRecoveryManifestMigrationFailureIsFailClosedAndComplete(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	s := InstallStateAt(home)
	id, _, _ := fenceAttemptWithManifest(t, s, cutoverManifestIntent(t, home))

	if err := s.recordCutoverFailure(id, "hub/000123_add_index"); err != nil {
		t.Fatal(err)
	}
	status, err := s.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	if status.Phase() != CommitUnknown() || !status.BlocksRollback() {
		t.Fatalf("post-failure phase=%s blocks=%v, want commit_unknown blocked", status.Phase(), status.BlocksRollback())
	}
	r := status.record.Recovery
	if r == nil || r.Stage != "migration_failed" || r.Detail != "hub/000123_add_index" {
		t.Fatalf("failure manifest = %+v, want migration_failed/hub step", r)
	}
	if r.CandidateLabel != "v0.27.0" || len(r.Generations) != 1 || r.BackupManifest == "" || len(r.PreviousPrograms) != 1 {
		t.Fatalf("failure lost diagnostic evidence: %+v", r)
	}
	// Fail closed: no automatic rollback claim is granted past the fence.
	if verdict, err := s.ClaimRollback(id); verdict != RollbackBlocked() || err != nil {
		t.Fatalf("claim after migration failure = %v, %v; want blocked", verdict, err)
	}
}

func TestRecoveryManifestCommitUnknownIsFailClosed(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	s := InstallStateAt(home)
	id, _, _ := fenceAttemptWithManifest(t, s, cutoverManifestIntent(t, home))

	if err := s.recordCommitOutcomeUnknown(id, "commit_receipt_unconfirmed"); err != nil {
		t.Fatal(err)
	}
	status, err := s.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	if status.Phase() != CommitUnknown() || !status.BlocksRollback() {
		t.Fatalf("phase=%s blocks=%v, want commit_unknown blocked", status.Phase(), status.BlocksRollback())
	}
	if status.record.Recovery == nil || status.record.Recovery.Stage != commitUnknown {
		t.Fatalf("commit-unknown manifest stage = %+v", status.record.Recovery)
	}
	if verdict, _ := s.ClaimRollback(id); verdict != RollbackBlocked() {
		t.Fatalf("commit-unknown claim verdict = %v, want blocked", verdict)
	}
}

func TestRecoveryManifestFailureLazilyBuiltForLegacyRecord(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	s := InstallStateAt(home)
	intent := testSwitchIntent(t, home)
	id, err := s.Begin(intent)
	if err != nil {
		t.Fatal(err)
	}
	// A pre-existing journal written before recovery_manifest existed reaches a fenced failure.
	if err := s.MarkMayCommit(id); err != nil {
		t.Fatal(err)
	}
	if err := s.recordCutoverFailure(id, "hub/legacy_step"); err != nil {
		t.Fatal(err)
	}
	status, err := s.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	if status.record.Recovery == nil || status.record.Recovery.Stage != "migration_failed" {
		t.Fatalf("legacy record should gain a minimal manifest on failure: %+v", status.record.Recovery)
	}
	if status.record.Recovery.BackupPath != filepath.Join(home, "backup") {
		t.Fatalf("lazy manifest backup = %q", status.record.Recovery.BackupPath)
	}
}

func TestSHA256File(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "artifact")
	content := []byte("digest-me")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(content)
	if got := sha256File(path); got != hex.EncodeToString(want[:]) {
		t.Fatalf("sha256File = %q, want %x", got, want)
	}
	if got := sha256File(filepath.Join(dir, "missing")); got != "" {
		t.Fatalf("missing file digest = %q, want empty (best effort)", got)
	}
}
