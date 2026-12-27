package orcahost

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// ProjectGroups reads the native catalog or changes it once. Serialize writers on this
// host so a second device cannot apply an edit based on the same old catalog. Orca's
// desktop can also edit it, so both the receipt and a fresh read must agree.
func (h *Host) ProjectGroups(ctx context.Context, req proto.ProjectGroupsRequest) (proto.ProjectGroupsResult, error) {
	var empty proto.ProjectGroupsResult
	if req.Kind != "orca" || req.WorkspaceID == "" {
		return empty, composerError(ctx, "group_invalid")
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	if req.Op != proto.ProjectGroupOperationList {
		select {
		case h.groupWrites <- struct{}{}:
			defer func() { <-h.groupWrites }()
		case <-ctx.Done():
			return empty, ctx.Err()
		}
	}
	before, err := h.readGroupCatalog(ctx, req.WorkspaceID)
	if err != nil {
		return empty, err
	}
	if req.Op == proto.ProjectGroupOperationList {
		return before.ProjectGroupsResult, nil
	}
	if before.Revision != req.Revision {
		return empty, composerError(ctx, "group_changed")
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	changed, err := before.apply(ctx, h.c, req)
	if err != nil {
		return empty, err
	}
	after, err := h.readGroupCatalog(ctx, req.WorkspaceID)
	if err != nil || after.runtime != before.runtime || !before.confirmed(req, changed, after) {
		return empty, composerError(ctx, "group_unconfirmed")
	}
	after.ChangedGroupID = changed
	return after.ProjectGroupsResult, nil
}

type groupCreate struct {
	Name     string               `json:"name"`
	ParentID proto.ProjectGroupID `json:"parentGroupId,omitempty"`
}

type groupRename struct {
	GroupID proto.ProjectGroupID `json:"groupId"`
	Updates struct {
		Name string `json:"name"`
	} `json:"updates"`
}

type groupDelete struct {
	GroupID proto.ProjectGroupID `json:"groupId"`
}

type groupMove struct {
	Repo         string                `json:"repo"`
	GroupID      *proto.ProjectGroupID `json:"groupId"`      // explicit null to ungroup
	ConnectionID *string               `json:"connectionId"` // null selects this computer
}

func (c groupCatalog) apply(ctx context.Context, client *orcart.Client, req proto.ProjectGroupsRequest) (proto.ProjectGroupID, error) {
	id := req.GroupID
	group, exists := c.group(id)
	if id != "" && !exists {
		return "", composerError(ctx, "group_changed")
	}
	var err error
	var ok bool
	switch req.Op {
	case proto.ProjectGroupOperationCreate, proto.ProjectGroupOperationRename:
		if strings.TrimSpace(req.Name) == "" {
			return "", composerError(ctx, "group_invalid")
		}
		var reply struct {
			Group projectGroup `json:"group"`
		}
		parent := req.ParentID
		if req.Op == proto.ProjectGroupOperationCreate {
			// Orca accepts even a missing parent, leaving an unreachable group.
			if _, found := c.group(parent); parent != "" && !found {
				return "", composerError(ctx, "group_changed")
			}
			params := groupCreate{Name: req.Name, ParentID: parent}
			err = client.ChangeProjectGroup(ctx, c.runtime, "projectGroup.create", params, &reply)
			id = proto.ProjectGroupID(reply.Group.ID)
			_, exists = c.group(id)
			ok = !exists
		} else {
			if !exists {
				return "", composerError(ctx, "group_invalid")
			}
			parent = group.ParentID
			params := groupRename{GroupID: id}
			params.Updates.Name = req.Name
			err = client.ChangeProjectGroup(ctx, c.runtime, "projectGroup.update", params, &reply)
			ok = reply.Group.ID == string(id)
		}
		ok = ok && reply.Group.local() && reply.Group.Name == req.Name && reply.Group.Parent == string(parent)
	case proto.ProjectGroupOperationDelete:
		if !req.Confirm || !exists || !group.CanDelete {
			return "", composerError(ctx, "group_protected")
		}
		var reply struct {
			Deleted bool `json:"deleted"`
		}
		err = client.ChangeProjectGroup(ctx, c.runtime, "projectGroup.delete", groupDelete{GroupID: id}, &reply)
		ok = reply.Deleted
	case proto.ProjectGroupOperationMove, proto.ProjectGroupOperationUngroup:
		// A non-existent destination silently ungroups a project on Orca. Only
		// the explicit ungroup action may pass a null group id.
		if (req.Op == proto.ProjectGroupOperationMove) != exists {
			return "", composerError(ctx, "group_invalid")
		}
		project, found := c.project(req.ProjectID)
		if !found || project.GroupID == id {
			return "", composerError(ctx, "group_changed")
		}
		params := groupMove{Repo: "id:" + string(project.ID)}
		if exists {
			params.GroupID = &id
		}
		var reply struct {
			Repo projectMember `json:"repo"`
		}
		err = client.ChangeProjectGroup(ctx, c.runtime, "projectGroup.moveProject", params, &reply)
		ok = reply.Repo.local() && reply.Repo.ID == string(project.ID) && reply.Repo.Group == string(id) && reply.Repo.Path == project.Path
	default:
		return "", composerError(ctx, "group_invalid")
	}
	if orcaNoMethod(err) {
		return "", composerError(ctx, "group_unsupported")
	}
	if err != nil || !ok {
		return "", composerError(ctx, "group_unconfirmed")
	}
	return id, nil
}

func (c groupCatalog) confirmed(req proto.ProjectGroupsRequest, id proto.ProjectGroupID, after groupCatalog) bool {
	g, found := after.group(id)
	switch req.Op {
	case proto.ProjectGroupOperationCreate:
		return found && g.Name == req.Name && g.ParentID == req.ParentID
	case proto.ProjectGroupOperationRename:
		was, _ := c.group(id)
		return found && g.Name == req.Name && g.ParentID == was.ParentID
	case proto.ProjectGroupOperationMove, proto.ProjectGroupOperationUngroup:
		was, _ := c.project(req.ProjectID)
		p, ok := after.project(req.ProjectID)
		return ok && p.Path == was.Path && p.GroupID == id
	case proto.ProjectGroupOperationDelete:
		if found {
			return false
		}
		for _, p := range c.Projects {
			if p.GroupID == id {
				now, ok := after.project(p.ID)
				if !ok || now.Path != p.Path || now.GroupID != "" {
					return false
				}
			}
		}
		return true
	}
	return false
}
