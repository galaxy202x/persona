package node

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
)

type workspaceDeletionInput struct {
	Preview       bool   `json:"preview"`
	Reconcile     bool   `json:"reconcile"`
	RevokePreview bool   `json:"revoke_preview"`
	Requester     string `json:"preview_device"`
	Token         string `json:"preview_token"`
	Force         bool   `json:"force"`
	DeleteBranch  bool   `json:"delete_branch"`
	CloseOnly     bool   `json:"close_only"`
}

func (n *Node) worktreeDelete(ctx context.Context, kind, id string, raw json.RawMessage) (any, error) {
	var in workspaceDeletionInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	if err := localws.ValidateDeleteInput(ctx, kind, in.Preview, in.Reconcile, in.RevokePreview, in.Token, in.Force, in.DeleteBranch, in.CloseOnly); err != nil {
		return nil, err
	}
	if kind == "herdr" {
		return n.herdrWorktreeDelete(ctx, id, in)
	}
	if _, _, runtime := n.runtimeEngine(kind); runtime && kind != "" { // Paseo's (runtimeworkspaces_manage.go)
		return n.runtimeWorktreeDelete(ctx, kind, id, in)
	}
	if in.CloseOnly {
		return nil, localws.ComposerError(ctx, "close_unsupported")
	}
	ws := n.localWorkspace()
	var prior *localws.DeletePreviewEntry
	var priorWorkspace orcahost.Worktree
	if !in.Preview {
		var dispatched bool
		prior, dispatched = ws.LookupDeletePreview(in.Token)
		var ok bool
		if prior != nil {
			priorWorkspace, ok = prior.Payload().(orcahost.Worktree)
		}
		if prior == nil || !ok || kind != "orca" || priorWorkspace.WorktreeID != id {
			return nil, localws.ComposerError(ctx, "preview_required")
		}
		if in.Reconcile {
			return n.reconcileComposerDeletion(ctx, priorWorkspace), nil
		}
		if dispatched {
			return nil, localws.ComposerError(ctx, "delete_dispatched")
		}
	}
	o, w, trees, refresh, err := n.orcaWorkspace(ctx, kind, id)
	if err != nil {
		return nil, err
	}
	if err := ws.GuardBackendDeletion(w.Path); err != nil {
		return nil, err
	}
	if prior != nil && !orcahost.SameWorkspace(priorWorkspace, w) {
		return nil, localws.ComposerError(ctx, "preview_stale")
	}
	if err := o.CheckDeletion(ctx, w, trees); err != nil {
		return nil, err
	}
	current, err := localws.InspectWorktreeDeletion(ctx, w.Path, orcahost.FolderWorkspace(w))
	if err != nil {
		return nil, err
	}
	dirty := current.Dirty()
	if in.Preview {
		key, err := ws.RememberDeletePreview(current, "", w)
		if err != nil {
			return nil, err
		}
		return proto.WorktreeDeletePreview{WorkspaceID: proto.PaneWorkspaceID(id), Kind: proto.WorktreeDeletePreviewKind(kind), HostID: "local",
			InstanceID: proto.WorktreeInstanceID(w.InstanceID), Path: w.Path, Branch: strings.TrimPrefix(w.Branch, "refs/heads/"), Dirty: dirty,
			Folder: orcahost.FolderWorkspace(w), PreviewToken: key}, nil
	}
	if !ws.PreviewFresh(prior) || !prior.Snapshot().SameCheckout(current) {
		return nil, localws.ComposerError(ctx, "preview_stale")
	}
	if dirty > 0 && !in.Force {
		return nil, refusal("worktree_dirty", i18n.T(i18n.From(ctx), "worktree-composer.dirty"), map[string]any{"dirty": dirty})
	}
	if orcahost.FolderWorkspace(w) && in.DeleteBranch {
		return nil, localws.ComposerError(ctx, "folder_branch")
	}
	if err := ws.ClaimDeleteDispatch(ctx, prior); err != nil {
		return nil, err
	}

	var removedCommonDir string
	var removed, removing, branchDeleted bool
	folder := orcahost.FolderWorkspace(w) && strings.HasPrefix(id, "folder:")
	if !folder && o.ProjectRootAt(ctx, &w) != "" {
		// A project's own folder (a folder project's worktree Persona made with Git, #13363): Orca's worktree.rm
		// refuses it, so it goes the way worktree.remove takes it (git, then Orca forgets the project).
		result, rerr := n.worktreeRemove(ctx, kind, w.Path, in.DeleteBranch, in.Force)
		if rerr != nil {
			return nil, rerr
		}
		removed, branchDeleted = result.Removed, result.BranchDeleted
	} else {
		var clearSeeded func() bool
		if !folder {
			ws.HarvestWorktreeTargetCache(ctx, w.Path)
			removedCommonDir, _, _ = localws.ResolveWorktreeGitInfo(ctx, w.Path)
			seeded := localws.PrepareSeededWorktreeRemoval(w.Path)
			clearSeeded = func() bool {
				if len(seeded) == 0 || o.ReconcileDeletion(ctx, w).State != proto.WorktreeDeleteResultStatePresent {
					return false
				}
				latest, err := localws.InspectWorktreeDeletion(ctx, w.Path, orcahost.FolderWorkspace(w))
				return err == nil && current.SameCheckout(latest) && localws.RemoveSeededPaths(seeded)
			}
		}
		result, err := o.DeleteWorkspace(ctx, w, folder, in.DeleteBranch, in.Force, clearSeeded)
		if err != nil {
			return nil, err
		}
		if result.Unknown {
			return proto.WorktreeDeleteResult{WorkspaceID: proto.PaneWorkspaceID(id), State: proto.WorktreeDeleteResultStateUnknown}, nil
		}
		removed, removing, branchDeleted = result.Removed, result.Removing, result.BranchDeleted
	}
	if removing || !removed {
		state := proto.WorktreeDeleteResultStateUnknown
		if removing {
			state = proto.WorktreeDeleteResultStateRemoving
		}
		// Folder unregister replies may omit removed; catalog reconciliation is authoritative for folders.
		if orcahost.FolderWorkspace(w) {
			return n.reconcileComposerDeletion(ctx, priorWorkspace), nil
		}
		return proto.WorktreeDeleteResult{WorkspaceID: proto.PaneWorkspaceID(id), State: state}, nil
	}
	// Even a runtime completion acknowledgement must agree with the host-owned catalog and checkout disappearance.
	completed := n.reconcileComposerDeletion(ctx, priorWorkspace)
	if completed.Removed && removedCommonDir != "" {
		ws.PruneOrphanWorktreeCacheByCommon(ctx, removedCommonDir)
	}
	completed.BranchDeleted = branchDeleted
	refresh()
	return completed, nil
}

func (n *Node) reconcileComposerDeletion(ctx context.Context, w orcahost.Worktree) proto.WorktreeDeleteResult {
	res := proto.WorktreeDeleteResult{WorkspaceID: proto.PaneWorkspaceID(w.WorktreeID), State: proto.WorktreeDeleteResultStateUnknown}
	h, err := n.hostOfKind("orca")
	if err != nil {
		return res
	}
	o, ok := h.(*orcaHost)
	if !ok {
		return res
	}
	return o.ReconcileDeletion(ctx, w)
}
