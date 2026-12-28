//go:build linux || darwin

package local

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
)

type ownedWorktreeTestHost struct {
	home    string
	busy    bool
	agentIn string
	termIn  string
	removed []string
}

func (h *ownedWorktreeTestHost) RealPath(p string) (string, error)  { return realPath(p), nil }
func (h *ownedWorktreeTestHost) VisiblePath(p string) string        { return p }
func (h *ownedWorktreeTestHost) OffLimits(string) error             { return nil }
func (h *ownedWorktreeTestHost) OffLimitsResolved(string) error     { return nil }
func (h *ownedWorktreeTestHost) GuardRepoPath(string, string) error { return nil }
func (h *ownedWorktreeTestHost) GitIdentity(context.Context, string) (proto.RepositoryIdentity, error) {
	return proto.RepositoryIdentity{}, nil
}
func (h *ownedWorktreeTestHost) ProcessBusy(context.Context, string) (bool, error) {
	return h.busy, nil
}
func (h *ownedWorktreeTestHost) AgentRunningIn(dir string) (string, string, bool) {
	if h.agentIn != "" && realPath(dir) == realPath(h.agentIn) {
		return "sess", h.agentIn, true
	}
	return "", "", false
}
func (h *ownedWorktreeTestHost) WorkspaceTerminalIn(dir string) bool {
	return h.termIn != "" && realPath(dir) == realPath(h.termIn)
}
func (h *ownedWorktreeTestHost) CheckoutOwner(string) string              { return "" }
func (h *ownedWorktreeTestHost) Refresh(context.Context) error            { return nil }
func (h *ownedWorktreeTestHost) RuntimeSessions() []proto.Session         { return nil }
func (h *ownedWorktreeTestHost) Sessions(context.Context) []proto.Session { return nil }
func (h *ownedWorktreeTestHost) AgentCwd(context.Context, string, string) (string, bool) {
	return "", false
}
func (h *ownedWorktreeTestHost) DesktopLauncher(string) bool { return false }
func (h *ownedWorktreeTestHost) StartFailed(error) bool      { return false }
func (h *ownedWorktreeTestHost) LaunchStopped(context.Context, string, string, bool, bool) bool {
	return true
}
func (h *ownedWorktreeTestHost) StartSession(context.Context, json.RawMessage) (*proto.Session, any, error) {
	return nil, nil, nil
}
func (h *ownedWorktreeTestHost) GitCall(context.Context, string, json.RawMessage) (any, error) {
	return nil, nil
}
func (h *ownedWorktreeTestHost) LocalStatus(ctx context.Context, path string) (proto.WorktreeStatus, error) {
	repo, err := RepoAt(ctx, path)
	if err != nil {
		return proto.WorktreeStatus{}, nil
	}
	st := proto.WorktreeStatus{
		Path:      repo.Root(),
		Branch:    repo.Branch(),
		Checkouts: filepath.Join(h.home, ".herdr", "worktrees", repo.Name()),
	}
	gitDir, err1 := AbsGit(ctx, st.Path, "--git-dir")
	common, err2 := AbsGit(ctx, st.Path, "--git-common-dir")
	if err1 != nil || err2 != nil || gitDir == common {
		return st, nil
	}
	st.Worktree = true
	st.Ours = Within(realPath(st.Path), realPath(st.Checkouts))
	ReadStatus(ctx, &st, false)
	return st, nil
}
func (h *ownedWorktreeTestHost) RemoveWorktree(ctx context.Context, path string) (proto.WorktreeRemoved, error) {
	st, err := h.LocalStatus(ctx, path)
	if err != nil {
		return proto.WorktreeRemoved{}, err
	}
	if _, err := Git(ctx, st.Root, "worktree", "remove", "--", st.Path); err != nil {
		return proto.WorktreeRemoved{}, err
	}
	h.removed = append(h.removed, st.Path)
	return proto.WorktreeRemoved{Removed: true}, nil
}
func (h *ownedWorktreeTestHost) WorktreeOpened(context.Context, host.Host, *host.Created) {}
func (h *ownedWorktreeTestHost) Unsupported(host.Host) error                              { return nil }
func (h *ownedWorktreeTestHost) PaneID(p string) string                                   { return p }

func runOwnedGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestOwnedWorktreeInventoryAndSafeReclaim(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	dataDir := filepath.Join(home, ".persona")
	origin := filepath.Join(tmp, "origin.git")
	mainRepo := filepath.Join(tmp, "app")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mainRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	runOwnedGit(t, tmp, "init", "--bare", origin)
	runOwnedGit(t, mainRepo, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(mainRepo, "README.md"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runOwnedGit(t, mainRepo, "add", ".")
	runOwnedGit(t, mainRepo, "commit", "-m", "initial")
	runOwnedGit(t, mainRepo, "remote", "add", "origin", origin)
	runOwnedGit(t, mainRepo, "push", "origin", "main")

	worktreesDir := filepath.Join(home, ".herdr", "worktrees", "app")
	if err := os.MkdirAll(worktreesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cleanWT := filepath.Join(worktreesDir, "persona-clean")
	dirtyWT := filepath.Join(worktreesDir, "persona-dirty")
	unpushedWT := filepath.Join(worktreesDir, "persona-unpushed")
	lockedWT := filepath.Join(worktreesDir, "persona-locked")
	outsideWT := filepath.Join(tmp, "outside-wt")

	runOwnedGit(t, mainRepo, "worktree", "add", "-b", "persona/clean", cleanWT)
	runOwnedGit(t, mainRepo, "worktree", "add", "-b", "persona/dirty", dirtyWT)
	runOwnedGit(t, mainRepo, "worktree", "add", "-b", "persona/unpushed", unpushedWT)
	runOwnedGit(t, mainRepo, "worktree", "add", "-b", "persona/locked", lockedWT)
	runOwnedGit(t, mainRepo, "worktree", "add", "-b", "persona/outside", outsideWT)

	if err := os.WriteFile(filepath.Join(dirtyWT, "untracked.txt"), []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unpushedWT, "local.txt"), []byte("unpushed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runOwnedGit(t, unpushedWT, "add", "local.txt")
	runOwnedGit(t, unpushedWT, "commit", "-m", "local only")
	runOwnedGit(t, mainRepo, "worktree", "lock", "--reason", "pinned", lockedWT)

	th := &ownedWorktreeTestHost{home: home}
	var state State
	svc := New(&state, home, dataDir, nil, false, th)

	report, err := svc.MachineGitStorage(ctx, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]repository.StorageResource{}
	for _, item := range report.ManagedWorktrees {
		byPath[realPath(item.Path)] = item
	}
	if _, found := byPath[realPath(outsideWT)]; found {
		t.Fatal("worktree outside host worktrees dir must not be inventoried as owned")
	}
	cleanItem, ok := byPath[realPath(cleanWT)]
	if !ok || cleanItem.Kind != repository.StorageOwnedWorktree || !cleanItem.CanReclaim || cleanItem.SkipReason != "" || cleanItem.ExpectedVersion == "" || cleanItem.EstimatedBytes <= 0 {
		t.Fatalf("clean owned worktree: %+v (ok=%t)", cleanItem, ok)
	}
	if dirty := byPath[realPath(dirtyWT)]; dirty.CanReclaim || dirty.SkipReason != "dirty_files" {
		t.Fatalf("dirty worktree must be refused with dirty_files: %+v", dirty)
	}
	if unpushed := byPath[realPath(unpushedWT)]; unpushed.CanReclaim || unpushed.SkipReason != "unpushed_commits" {
		t.Fatalf("unpushed worktree must be refused with unpushed_commits: %+v", unpushed)
	}
	if locked := byPath[realPath(lockedWT)]; locked.CanReclaim || locked.SkipReason != "worktree_locked" {
		t.Fatalf("locked worktree must be refused with worktree_locked: %+v", locked)
	}

	// Active process blocks reclaim even with a valid target.
	th.busy = true
	resBusy, err := svc.ReclaimOwnedWorktree(ctx, repository.ReclaimOwnedWorktreeRequest{
		Target: cleanItem.StorageTarget,
		Path:   cleanWT,
	})
	if err != nil || resBusy.Removed || resBusy.SkipReason != "busy_process" {
		t.Fatalf("busy process refusal: %+v %v", resBusy, err)
	}
	th.busy = false

	// Outside worktree is refused even if called directly.
	resOutside, err := svc.ReclaimOwnedWorktree(ctx, repository.ReclaimOwnedWorktreeRequest{
		Target: repository.StorageTarget{Kind: repository.StorageOwnedWorktree},
		Path:   outsideWT,
	})
	if err != nil || resOutside.Removed || resOutside.SkipReason != "unknown_ownership" {
		t.Fatalf("outside worktree refusal: %+v %v", resOutside, err)
	}

	// Clean owned worktree is safely removed while dirty/unpushed/locked/outside stay untouched.
	resOK, err := svc.ReclaimOwnedWorktree(ctx, repository.ReclaimOwnedWorktreeRequest{
		Target: cleanItem.StorageTarget,
		Path:   cleanWT,
	})
	if err != nil || !resOK.Removed || resOK.SkipReason != "" {
		t.Fatalf("clean owned worktree reclaim: %+v %v", resOK, err)
	}
	if !StoragePathMissing(cleanWT) {
		t.Fatal("clean worktree still on disk")
	}
	for _, kept := range []string{dirtyWT, unpushedWT, lockedWT, outsideWT} {
		if StoragePathMissing(kept) {
			t.Fatalf("protected worktree %s was removed", kept)
		}
	}
}
