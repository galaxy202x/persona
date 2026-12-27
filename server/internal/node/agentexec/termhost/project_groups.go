package termhost

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Only a host that owns a project catalog can manage its groups.
type projectGroupManager interface {
	ProjectGroups(context.Context, proto.ProjectGroupsRequest) (proto.ProjectGroupsResult, error)
}

// ProjectGroups dispatches one user action to the chosen host. A session-scoped node cannot enumerate
// or modify the computer's projects. A missing host never falls back to the computer's default.
func ProjectGroups(ctx context.Context, hosts *host.Registry, scoped bool, raw json.RawMessage) (proto.ProjectGroupsResult, error) {
	var req proto.ProjectGroupsRequest
	if json.Unmarshal(raw, &req) != nil || !validGroupRequest(req) {
		return proto.ProjectGroupsResult{}, errors.New(i18n.T(i18n.From(ctx), "worktree-composer.group_invalid"))
	}
	manager, ok := hosts.Get(string(req.Kind)).(projectGroupManager)
	if scoped || !ok {
		return proto.ProjectGroupsResult{}, errors.New(i18n.T(i18n.From(ctx), "worktree-composer.group_unsupported"))
	}
	req.Name = strings.TrimSpace(req.Name)
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	return manager.ProjectGroups(ctx, req)
}

func validGroupRequest(r proto.ProjectGroupsRequest) bool {
	if !proto.PaneHostKind(r.Kind).Valid() || !r.Op.Valid() || r.WorkspaceID == "" {
		return false
	}
	for _, value := range []string{r.WorkspaceID.String(), string(r.GroupID), string(r.ParentID), string(r.ProjectID), r.Revision} {
		if value != strings.TrimSpace(value) || strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return false
		}
	}
	if r.Op == proto.ProjectGroupOperationList {
		return !r.Confirm && r.Revision == "" && r.Name == "" && r.GroupID == "" && r.ParentID == "" && r.ProjectID == ""
	}
	if r.Revision == "" || r.Confirm != (r.Op == proto.ProjectGroupOperationDelete) {
		return false
	}
	if r.Op == proto.ProjectGroupOperationCreate || r.Op == proto.ProjectGroupOperationRename {
		name := strings.TrimSpace(r.Name)
		if name == "" || utf8.RuneCountInString(name) > 120 || strings.IndexFunc(r.Name, unicode.IsControl) >= 0 {
			return false
		}
	} else if r.Name != "" {
		return false
	}
	switch r.Op {
	case proto.ProjectGroupOperationCreate:
		return r.ProjectID == "" && r.GroupID == ""
	case proto.ProjectGroupOperationRename, proto.ProjectGroupOperationDelete:
		return r.ProjectID == "" && r.ParentID == "" && r.GroupID != ""
	case proto.ProjectGroupOperationMove:
		return r.ProjectID != "" && r.ParentID == "" && r.GroupID != ""
	case proto.ProjectGroupOperationUngroup:
		return r.ProjectID != "" && r.ParentID == "" && r.GroupID == ""
	default:
		return false
	}
}
