package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const detachedWriteTimeout = 30 * time.Second

type reviewArgs struct {
	Project string `json:"project"`
	Repo    string `json:"repo"`
	ID      int64  `json:"id"`
}

func (in reviewArgs) validate() error {
	if err := validProjectRepo(in.Project, in.Repo); err != nil {
		return err
	}
	if in.ID <= 0 {
		return errors.New("PR ID must be positive")
	}
	return nil
}

type writeReceiptKey struct {
	Action  string `json:"action"`
	ID      int64  `json:"id"`
	Project string `json:"project"`
	Repo    string `json:"repo"`
}

type actionMeta struct {
	Name    string `json:"name"`
	Visible string `json:"visible"`
}

type actionDescribeResult struct {
	Action  actionMeta `json:"action"`
	Summary string     `json:"summary"`
}

type actionDoResult struct {
	Text string `json:"text"`
}

func describeAction(name string, raw json.RawMessage) (actionDescribeResult, error) {
	var in reviewArgs
	if err := decode(raw, &in); err != nil {
		return actionDescribeResult{}, err
	}
	if err := in.validate(); err != nil {
		return actionDescribeResult{}, err
	}
	var summary string
	switch name {
	case "bitbucket_approve":
		summary = fmt.Sprintf("Approve PR #%d in %s/%s", in.ID, in.Project, in.Repo)
	case "bitbucket_unapprove":
		summary = fmt.Sprintf("Remove approval from PR #%d in %s/%s", in.ID, in.Project, in.Repo)
	default:
		return actionDescribeResult{}, fmt.Errorf("unknown action %q", name)
	}
	return actionDescribeResult{
		Action:  actionMeta{Name: name, Visible: "owner"},
		Summary: sanitizeInline(summary),
	}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (actionDoResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return actionDoResult{}, err
	}
	if err := validRequestID(requestID); err != nil {
		return actionDoResult{}, err
	}
	var in reviewArgs
	if err := decode(raw, &in); err != nil {
		return actionDoResult{}, err
	}
	if err := in.validate(); err != nil {
		return actionDoResult{}, err
	}
	c, hub, receipts := a.snapshot()
	if receipts == nil {
		return actionDoResult{}, errors.New("Bitbucket write receipt store is unavailable")
	}
	keyData, err := json.Marshal(writeReceiptKey{Action: name, ID: in.ID, Project: in.Project, Repo: in.Repo})
	if err != nil {
		return actionDoResult{}, err
	}
	baseCtx := context.WithoutCancel(ctx)
	var fn func() (string, error)
	switch name {
	case "bitbucket_approve":
		fn = func() (string, error) {
			writeCtx, cancelWrite := context.WithTimeout(baseCtx, detachedWriteTimeout)
			defer cancelWrite()
			err := c.approve(writeCtx, in.Project, in.Repo, in.ID)
			a.recordFor(c, err)
			if err != nil {
				return "", err
			}
			if hub != nil {
				_ = hub.Invalidate(pageUI)
			}
			return fmt.Sprintf("Approved PR #%d", in.ID), nil
		}
	case "bitbucket_unapprove":
		fn = func() (string, error) {
			writeCtx, cancelWrite := context.WithTimeout(baseCtx, detachedWriteTimeout)
			defer cancelWrite()
			err := c.unapprove(writeCtx, in.Project, in.Repo, in.ID)
			a.recordFor(c, err)
			if err != nil {
				return "", err
			}
			if hub != nil {
				_ = hub.Invalidate(pageUI)
			}
			return fmt.Sprintf("Removed approval from PR #%d", in.ID), nil
		}
	default:
		return actionDoResult{}, fmt.Errorf("unknown action %q", name)
	}
	text, _, err := receipts.commitCtx(ctx, requestID, string(keyData), fn)
	if err != nil {
		return actionDoResult{}, err
	}
	return actionDoResult{Text: text}, nil
}
