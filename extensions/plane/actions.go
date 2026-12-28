package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type createArgs struct {
	WorkspaceSlug string `json:"workspace_slug,omitempty"`
	ProjectID     string `json:"project_id"`
	Name          string `json:"name"`
	Description   string `json:"description,omitempty"`
	Priority      string `json:"priority,omitempty"`
	TargetDate    string `json:"target_date,omitempty"`
	StateID       string `json:"state_id,omitempty"`
}

type updateArgs struct {
	WorkspaceSlug string `json:"workspace_slug,omitempty"`
	ProjectID     string `json:"project_id"`
	WorkItemID    string `json:"work_item_id"`
	Priority      string `json:"priority,omitempty"`
	StateID       string `json:"state_id,omitempty"`
}

type createWorkItemBody struct {
	Name            string `json:"name"`
	DescriptionHTML string `json:"description_html,omitempty"`
	Priority        string `json:"priority,omitempty"`
	TargetDate      string `json:"target_date,omitempty"`
	State           string `json:"state,omitempty"`
}

type updateWorkItemBody struct {
	Priority string `json:"priority,omitempty"`
	State    string `json:"state,omitempty"`
}

type actionMeta struct {
	Name    string `json:"name"`
	Visible string `json:"visible"`
}

type actionDescribeResult struct {
	Action  actionMeta `json:"action"`
	Summary string     `json:"summary"`
}

const (
	maxProjectNameChars  = 255
	maxNameChars         = 255
	maxDescriptionChars  = 10000
	maxSummaryDescChars  = 300
	maxProjectIdentChars = 32
	maxProjectIdentBytes = 128
	detachedWriteTimeout = 30 * time.Second
)

func validText(value string, limit int, multiline bool) error {
	if !utf8.ValidString(value) {
		return errors.New("work item text must be valid UTF-8")
	}
	if len([]rune(value)) > limit {
		return errors.New("work item text exceeds the extension limit")
	}
	for _, r := range value {
		if r == 0 || isBiDiControl(r) || (unicode.IsControl(r) && (!multiline || (r != '\n' && r != '\t'))) {
			return errors.New("work item text contains unsupported control characters")
		}
	}
	return nil
}

func (in createArgs) validate() error {
	if err := validID(in.ProjectID); err != nil {
		return err
	}
	if strings.TrimSpace(in.Name) == "" || validText(in.Name, maxNameChars, false) != nil || validText(in.Description, maxDescriptionChars, true) != nil {
		return errors.New("name must be nonempty, one line and at most 255 characters; description is at most 10000 characters")
	}
	if in.Priority != "" && !validPriority(in.Priority) {
		return errors.New("invalid priority")
	}
	if err := validDate(in.TargetDate); err != nil {
		return err
	}
	if in.StateID != "" {
		return validID(in.StateID)
	}
	return nil
}

func (in updateArgs) validate() error {
	if err := validID(in.ProjectID); err != nil {
		return err
	}
	if err := validID(in.WorkItemID); err != nil {
		return err
	}
	if in.Priority == "" && in.StateID == "" {
		return errors.New("at least one of priority or state_id is required")
	}
	if in.Priority != "" && !validPriority(in.Priority) {
		return errors.New("invalid priority")
	}
	if in.StateID != "" {
		return validID(in.StateID)
	}
	return nil
}

func (in createArgs) body() createWorkItemBody {
	out := createWorkItemBody{
		Name:       in.Name,
		Priority:   in.Priority,
		TargetDate: in.TargetDate,
		State:      in.StateID,
	}
	if in.Description != "" {
		out.DescriptionHTML = htmlFromPlain(in.Description)
	}
	return out
}

func (in updateArgs) body() updateWorkItemBody {
	return updateWorkItemBody{
		Priority: in.Priority,
		State:    in.StateID,
	}
}

func describeAction(name string, raw json.RawMessage) (actionDescribeResult, error) {
	var summary string
	switch name {
	case "plane_create_work_item":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return actionDescribeResult{}, err
		}
		if err := in.validate(); err != nil {
			return actionDescribeResult{}, err
		}
		if in.WorkspaceSlug != "" {
			if err := validSlug(in.WorkspaceSlug); err != nil {
				return actionDescribeResult{}, err
			}
		}
		summary = "Create Plane work item in project " + sanitizeInline(in.ProjectID) + "\nTitle: " + sanitizeInline(in.Name)
		if in.WorkspaceSlug != "" {
			summary += "\nWorkspace: " + in.WorkspaceSlug
		}
		if desc := clipText(sanitizeInline(in.Description), maxSummaryDescChars); desc != "" {
			summary += "\nDescription: " + desc
		}
		if in.Priority != "" {
			summary += "\nPriority: " + in.Priority
		}
		if in.StateID != "" {
			summary += "\nState ID: " + sanitizeInline(in.StateID)
		}
		if in.TargetDate != "" {
			summary += "\nDue: " + in.TargetDate
		}
	case "plane_update_work_item":
		var in updateArgs
		if err := decode(raw, &in); err != nil {
			return actionDescribeResult{}, err
		}
		if err := in.validate(); err != nil {
			return actionDescribeResult{}, err
		}
		if in.WorkspaceSlug != "" {
			if err := validSlug(in.WorkspaceSlug); err != nil {
				return actionDescribeResult{}, err
			}
		}
		summary = "Update Plane work item " + sanitizeInline(in.WorkItemID) + " in project " + sanitizeInline(in.ProjectID)
		if in.WorkspaceSlug != "" {
			summary += "\nWorkspace: " + in.WorkspaceSlug
		}
		if in.Priority != "" {
			summary += "\nPriority: " + in.Priority
		}
		if in.StateID != "" {
			summary += "\nState ID: " + sanitizeInline(in.StateID)
		}
	default:
		return actionDescribeResult{}, fmt.Errorf("unknown action %q", name)
	}
	return actionDescribeResult{
		Action:  actionMeta{Name: name, Visible: "owner"},
		Summary: summary,
	}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (toolCallResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validRequestID(requestID); err != nil {
		return toolCallResult{}, err
	}
	c, defaultWS, hub, receipts, gen := a.snapshot()
	var workspace string
	var canonicalKey string
	var legacyKey string
	var fn func() (string, error)
	switch name {
	case "plane_create_work_item":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return toolCallResult{}, err
		}
		if err := in.validate(); err != nil {
			return toolCallResult{}, err
		}
		var err error
		workspace, err = resolveWorkspace(in.WorkspaceSlug, defaultWS)
		if err != nil {
			return toolCallResult{}, err
		}
		legacyBytes, _ := json.Marshal(in)
		legacyKey = name + ":" + string(legacyBytes)
		canonArgs := in
		canonArgs.WorkspaceSlug = workspace
		canonBytes, _ := json.Marshal(canonArgs)
		canonicalKey = name + ":" + string(canonBytes)
		body := in.body()
		fn = func() (string, error) {
			if c == nil {
				return "", asPreWriteErr(errNotConfigured)
			}
			if c.tokenInvalid {
				return "", asPreWriteErr(errInvalidToken)
			}
			if !c.configured() {
				return "", asPreWriteErr(errNotConfigured)
			}
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachedWriteTimeout)
			defer cancel()
			if in.StateID != "" {
				if err := checkState(writeCtx, c, workspace, in.ProjectID, in.StateID); err != nil {
					return "", asPreWriteErr(err)
				}
			}
			item, err := c.create(writeCtx, workspace, in.ProjectID, body)
			if err != nil {
				return "", err
			}
			a.record(gen, nil)
			if hub != nil {
				_ = hub.Invalidate(pageUI)
			}
			return fmt.Sprintf("Created Plane work item #%d: %s", item.SequenceID, sanitizeInline(item.Name)), nil
		}
	case "plane_update_work_item":
		var in updateArgs
		if err := decode(raw, &in); err != nil {
			return toolCallResult{}, err
		}
		if err := in.validate(); err != nil {
			return toolCallResult{}, err
		}
		var err error
		workspace, err = resolveWorkspace(in.WorkspaceSlug, defaultWS)
		if err != nil {
			return toolCallResult{}, err
		}
		legacyBytes, _ := json.Marshal(in)
		legacyKey = name + ":" + string(legacyBytes)
		canonArgs := in
		canonArgs.WorkspaceSlug = workspace
		canonBytes, _ := json.Marshal(canonArgs)
		canonicalKey = name + ":" + string(canonBytes)
		body := in.body()
		fn = func() (string, error) {
			if c == nil {
				return "", asPreWriteErr(errNotConfigured)
			}
			if c.tokenInvalid {
				return "", asPreWriteErr(errInvalidToken)
			}
			if !c.configured() {
				return "", asPreWriteErr(errNotConfigured)
			}
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachedWriteTimeout)
			defer cancel()
			if in.StateID != "" {
				if err := checkState(writeCtx, c, workspace, in.ProjectID, in.StateID); err != nil {
					return "", asPreWriteErr(err)
				}
			}
			if _, err := c.update(writeCtx, workspace, in.ProjectID, in.WorkItemID, body); err != nil {
				return "", err
			}
			a.record(gen, nil)
			if hub != nil {
				_ = hub.Invalidate(pageUI)
			}
			return "Updated Plane work item " + sanitizeInline(in.WorkItemID), nil
		}
	default:
		return toolCallResult{}, fmt.Errorf("unknown action %q", name)
	}
	text, _, err := receipts.commitCtx(ctx, requestID, canonicalKey, legacyKey, fn)
	if err != nil {
		return toolCallResult{}, err
	}
	return toolCallResult{Text: text}, nil
}

func checkState(ctx context.Context, c *client, workspace, project, id string) error {
	states, err := c.states(ctx, workspace, project)
	if err != nil {
		return err
	}
	for _, state := range states {
		if state.ID == id {
			return nil
		}
	}
	return errors.New("state ID does not belong to this Plane project; no work item was changed")
}
