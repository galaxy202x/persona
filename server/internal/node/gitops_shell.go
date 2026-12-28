package node

import (
	"context"
	"encoding/json"
	"os/exec"
	"time"

	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
	"github.com/nwverse/persona/server/internal/proto"
)

// gitResult is the node boundary's view of a Git write result. The orchestration keeps its own unexported result
// DTO; the shell converts the exported fields into this wire-facing shape.
type gitResult struct {
	Status *gitops.GitStatus      `json:"status"`
	Commit *gitops.GitCommit      `json:"commit,omitempty"`
	Output string                 `json:"output,omitempty"`
	Stash  []gitops.GitStashEntry `json:"stashes,omitempty"`
}

func makeGitResult(status *gitops.GitStatus, commit *gitops.GitCommit, output string, stash []gitops.GitStashEntry) *gitResult {
	return &gitResult{Status: status, Commit: commit, Output: output, Stash: stash}
}

// git primitives the rest of the node root still calls directly (checkpoint rewind, workspace and delivery reads).
// They are the same local workspace Git runners the gitops package uses, so there is one implementation.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	return localws.Git(ctx, dir, args...)
}

func gitCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	return localws.GitCmd(ctx, dir, args...)
}

func gitTimed(ctx context.Context, dir string, timeout time.Duration, args ...string) (string, error) {
	return localws.GitTimed(ctx, dir, timeout, args...)
}

func gitFailed(ctx context.Context, args []string, stderr string, err error) error {
	return localws.GitFailed(ctx, args, stderr, err)
}

// ---- thin RPC boundary shells invoked by node.go and root integration tests ----

func (n *Node) gitDir(cwd string) (string, error) { return gitopsService(n).GitDir(cwd) }

func (n *Node) gitStatus(ctx context.Context, cwd string) (*gitops.GitStatus, error) {
	return gitopsService(n).GitStatus(ctx, cwd)
}

func (n *Node) gitPull(ctx context.Context, cwd string) (*gitops.GitPullResult, error) {
	return gitopsService(n).GitPull(ctx, cwd)
}

func (n *Node) gitDiff(ctx context.Context, cwd, path string, staged bool) (map[string]any, error) {
	out, truncated, err := gitopsService(n).GitDiff(ctx, cwd, path, staged)
	if err != nil {
		return nil, err
	}
	return map[string]any{"path": path, "diff": out, "truncated": truncated}, nil
}

func (n *Node) gitShow(ctx context.Context, cwd, hash string) (*gitops.GitShow, error) {
	return gitopsService(n).GitShow(ctx, cwd, hash)
}

func (n *Node) gitLog(ctx context.Context, cwd string, skip, limit int) ([]gitops.GitCommit, error) {
	return gitopsService(n).GitLog(ctx, cwd, skip, limit)
}

func (n *Node) gitBlob(ctx context.Context, p proto.GitBlobRequest) (*proto.GitBlob, error) {
	return gitopsService(n).GitBlob(ctx, p)
}

func (n *Node) gitReview(ctx context.Context, p proto.GitReviewRequest) (*proto.GitReview, error) {
	return gitopsService(n).GitReview(ctx, p)
}

func (n *Node) gitIdentity(ctx context.Context, cwd string) (proto.RepositoryIdentity, error) {
	return gitopsService(n).GitIdentity(ctx, cwd)
}

func (n *Node) gitStage(ctx context.Context, cwd string, paths []string, unstage bool) (*gitResult, error) {
	r, err := gitopsService(n).GitStage(ctx, cwd, paths, unstage)
	if err != nil {
		return nil, err
	}
	return makeGitResult(r.Status, r.Commit, r.Output, r.Stash), nil
}

func (n *Node) gitCommit(ctx context.Context, cwd, message string) (*gitResult, error) {
	r, err := gitopsService(n).GitCommit(ctx, cwd, message)
	if err != nil {
		return nil, err
	}
	return makeGitResult(r.Status, r.Commit, r.Output, r.Stash), nil
}

func (n *Node) gitPush(ctx context.Context, cwd string, setUpstream bool) (*gitResult, error) {
	r, err := gitopsService(n).GitPush(ctx, cwd, setUpstream)
	if err != nil {
		return nil, err
	}
	return makeGitResult(r.Status, r.Commit, r.Output, r.Stash), nil
}

func (n *Node) gitSwitch(ctx context.Context, cwd, branch string, create bool, from string) (*gitResult, error) {
	r, err := gitopsService(n).GitSwitch(ctx, cwd, branch, create, from)
	if err != nil {
		return nil, err
	}
	return makeGitResult(r.Status, r.Commit, r.Output, r.Stash), nil
}

func (n *Node) gitStash(ctx context.Context, cwd, op string, index int, message string, untracked bool, oid string) (*gitResult, error) {
	r, err := gitopsService(n).GitStash(ctx, cwd, op, index, message, untracked, oid)
	if err != nil {
		return nil, err
	}
	return makeGitResult(r.Status, r.Commit, r.Output, r.Stash), nil
}

func (n *Node) gitBranches(ctx context.Context, cwd string) (map[string]any, error) {
	branches, defaultBranch, err := gitopsService(n).GitBranches(ctx, cwd)
	if err != nil {
		return nil, err
	}
	res := map[string]any{"branches": branches}
	if defaultBranch != "" {
		res["default"] = defaultBranch
	}
	return res, nil
}

// prWireMap rebuilds the legacy git.pr map. An absent PR is an untyped nil so the wire and the white-box assertion
// out["pr"] == nil hold; a present PR is the value (not a pointer) the existing tests type-assert.
func prWireMap(pr *gitops.GitPR, branch string) map[string]any {
	m := map[string]any{"branch": branch}
	if pr == nil {
		m["pr"] = nil
	} else {
		m["pr"] = *pr
	}
	return m
}

// gitWrite is the Git panel write/PR dispatcher. The parameter shape and method switch stay in the node boundary; the
// operations themselves run directly on gitops.Service.
func (n *Node) gitWrite(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var p struct {
		Cwd         string   `json:"cwd"`
		Paths       []string `json:"paths"`
		Patch       string   `json:"patch"`
		Unstage     bool     `json:"unstage"`
		Discard     bool     `json:"discard"`
		Message     string   `json:"message"`
		SetUpstream bool     `json:"set_upstream"`
		Branch      string   `json:"branch"`
		Create      bool     `json:"create"`
		From        string   `json:"from"`
		Op          string   `json:"op"`
		Index       *int     `json:"index"`
		OID         string   `json:"oid"`
		Untracked   bool     `json:"untracked"`
		Title       string   `json:"title"`
		Body        string   `json:"body"`
		Base        string   `json:"base"`
		Draft       bool     `json:"draft"`
		Number      int      `json:"number"`
		Method      string   `json:"method"`
		Auto        bool     `json:"auto"`
		AutoOff     bool     `json:"auto_off"`
		Ownership   bool     `json:"ownership"`
		URLOnly     bool     `json:"url_only"`
		PRURL       string   `json:"pr_url"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	switch method {
	case methodGitStage:
		if p.Patch != "" || p.Discard {
			r, err := gitopsService(n).GitStageHunk(ctx, p.Cwd, p.Paths, p.Patch, p.Unstage, p.Discard)
			if err != nil {
				return nil, err
			}
			return makeGitResult(r.Status, r.Commit, r.Output, r.Stash), nil
		}
		return n.gitStage(ctx, p.Cwd, p.Paths, p.Unstage)
	case methodGitCommit:
		return n.gitCommit(ctx, p.Cwd, p.Message)
	case methodGitPush:
		return n.gitPush(ctx, p.Cwd, p.SetUpstream)
	case methodGitBranches:
		return n.gitBranches(ctx, p.Cwd)
	case methodGitSwitch:
		return n.gitSwitch(ctx, p.Cwd, p.Branch, p.Create, p.From)
	case methodGitStash:
		index := -1
		if p.Index != nil {
			index = *p.Index
		}
		return n.gitStash(ctx, p.Cwd, p.Op, index, p.Message, p.Untracked, p.OID)
	case methodGitPR:
		if p.Ownership {
			if p.URLOnly {
				o, err := gitopsService(n).GitPRURLIdentity(ctx, p.PRURL)
				if err != nil {
					return nil, err
				}
				return map[string]any{
					"url_verified": o.URLVerified,
					"viewer":       o.Viewer,
					"pr": map[string]string{
						"url": o.PR.URL, "author": o.PR.Author, "head": o.PR.Head, "head_oid": o.PR.OID,
					},
				}, nil
			}
			o, err := gitopsService(n).GitPROwnership(ctx, p.Cwd, p.PRURL)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"branch":   o.Branch,
				"head_oid": o.HeadOID,
				"viewer":   o.Viewer,
				"pr": map[string]string{
					"url": o.PR.URL, "author": o.PR.Author, "head": o.PR.Head, "head_oid": o.PR.OID,
				},
			}, nil
		}
		pr, branch, err := gitopsService(n).GitPR(ctx, p.Cwd)
		if err != nil {
			return nil, err
		}
		return prWireMap(pr, branch), nil
	case methodGitPRCreate:
		pr, branch, err := gitopsService(n).GitPRCreate(ctx, p.Cwd, p.Title, p.Body, p.Base, p.Draft)
		if err != nil {
			return nil, err
		}
		return prWireMap(pr, branch), nil
	default: // git.pr_merge
		pr, branch, err := gitopsService(n).GitPRMerge(ctx, p.Cwd, p.Number, p.Method, p.Auto, p.AutoOff)
		if err != nil {
			return nil, err
		}
		return prWireMap(pr, branch), nil
	}
}
