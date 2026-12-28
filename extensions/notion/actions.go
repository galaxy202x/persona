package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const actionWriteTimeout = 30 * time.Second

func detachedWriteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), actionWriteTimeout)
}

type appendArgs struct {
	PageID string `json:"page_id"`
	Kind   string `json:"kind"`
	Text   string `json:"text"`
}

type createArgs struct {
	ParentID string `json:"parent_id"`
	Title    string `json:"title"`
	Content  string `json:"content"`
}

// Receipt key payloads preserve the exact alphabetical JSON key order of
// legacy map-encoded receipt keys so pre-existing persisted receipts still match.
type appendReceiptPayload struct {
	Action string `json:"action"`
	Kind   string `json:"kind"`
	PageID string `json:"page_id"`
	Text   string `json:"text"`
}

type createReceiptPayload struct {
	Action   string `json:"action"`
	Content  string `json:"content"`
	ParentID string `json:"parent_id"`
	Title    string `json:"title"`
}

type actionMeta struct {
	Name    string `json:"name"`
	Visible string `json:"visible"`
}

type actionDescription struct {
	Action  actionMeta `json:"action"`
	Summary string     `json:"summary"`
}

type actionResult struct {
	Text string `json:"text"`
}

func hashReceiptKey(payload any) (string, string, error) {
	legacyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(legacyBytes)
	return "sha256:" + hex.EncodeToString(sum[:]), string(legacyBytes), nil
}

func describeAction(name string, raw json.RawMessage) (actionDescription, error) {
	var summary string
	switch name {
	case "notion_append":
		var in appendArgs
		if err := decode(raw, &in); err != nil {
			return actionDescription{}, err
		}
		if err := validNotionID(in.PageID); err != nil {
			return actionDescription{}, err
		}
		if in.Kind != "paragraph" && in.Kind != "todo" {
			return actionDescription{}, errors.New("kind must be paragraph or todo")
		}
		if err := validNote(in.Text, 2000); err != nil {
			return actionDescription{}, err
		}
		summary = "Append " + in.Kind + " to Notion page " + in.PageID + ":\n" + in.Text
	case "notion_create":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return actionDescription{}, err
		}
		if err := validNotionID(in.ParentID); err != nil {
			return actionDescription{}, err
		}
		if err := validTitle(in.Title, 500); err != nil {
			return actionDescription{}, err
		}
		if in.Content != "" {
			if err := validNote(in.Content, 2000); err != nil {
				return actionDescription{}, err
			}
		}
		summary = "Create Notion child page: " + in.Title + "\nParent ID: " + in.ParentID
		if in.Content != "" {
			summary += "\n" + in.Content
		}
	default:
		return actionDescription{}, fmt.Errorf("unknown action %q", name)
	}
	return actionDescription{Action: actionMeta{Name: name, Visible: "owner"}, Summary: summary}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (actionResult, error) {
	if err := validRequestID(requestID); err != nil {
		return actionResult{}, err
	}
	cl, hub, receipts := a.snapshot()
	if receipts == nil {
		return actionResult{}, errors.New("Notion write store is not initialized")
	}
	var key, legacyKey string
	var fn func() (string, error)
	switch name {
	case "notion_append":
		var in appendArgs
		if err := decode(raw, &in); err != nil {
			return actionResult{}, err
		}
		if err := validNotionID(in.PageID); err != nil {
			return actionResult{}, err
		}
		if in.Kind != "paragraph" && in.Kind != "todo" {
			return actionResult{}, errors.New("kind must be paragraph or todo")
		}
		if err := validNote(in.Text, 2000); err != nil {
			return actionResult{}, err
		}
		var err error
		key, legacyKey, err = hashReceiptKey(appendReceiptPayload{
			Action: name,
			Kind:   in.Kind,
			PageID: in.PageID,
			Text:   in.Text,
		})
		if err != nil {
			return actionResult{}, err
		}
		fn = func() (string, error) {
			writeCtx, cancel := detachedWriteContext(ctx)
			defer cancel()
			child := paragraphRequest(in.Text)
			if in.Kind == "todo" {
				child = todoRequest(in.Text)
			}
			if err := cl.append(writeCtx, in.PageID, []blockRequest{child}); err != nil {
				a.recordFor(cl, err)
				return "", err
			}
			a.recordFor(cl, nil)
			if hub != nil {
				_ = hub.Invalidate(pageUI)
			}
			return "Appended " + in.Kind + " to Notion page " + in.PageID, nil
		}
	case "notion_create":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return actionResult{}, err
		}
		if err := validNotionID(in.ParentID); err != nil {
			return actionResult{}, err
		}
		if err := validTitle(in.Title, 500); err != nil {
			return actionResult{}, err
		}
		if in.Content != "" {
			if err := validNote(in.Content, 2000); err != nil {
				return actionResult{}, err
			}
		}
		var err error
		key, legacyKey, err = hashReceiptKey(createReceiptPayload{
			Action:   name,
			Content:  in.Content,
			ParentID: in.ParentID,
			Title:    in.Title,
		})
		if err != nil {
			return actionResult{}, err
		}
		fn = func() (string, error) {
			writeCtx, cancel := detachedWriteContext(ctx)
			defer cancel()
			page, err := cl.create(writeCtx, in.ParentID, in.Title, in.Content)
			if err != nil {
				a.recordFor(cl, err)
				return "", err
			}
			if page.ID == "" {
				return "", errors.New("Notion returned no page ID")
			}
			a.recordFor(cl, nil)
			if hub != nil {
				_ = hub.Invalidate(pageUI)
			}
			return "Created Notion page: " + clipText(pageTitle(page), 500), nil
		}
	default:
		return actionResult{}, fmt.Errorf("unknown action %q", name)
	}
	preflight := func() error {
		if cl == nil || cl.token == "" {
			return errors.New("Notion integration secret is not configured")
		}
		if !validToken(cl.token) {
			a.recordFor(cl, errToken)
			return errToken
		}
		return nil
	}
	text, _, err := receipts.commitWithKeys(ctx, requestID, key, legacyKey, preflight, fn)
	if err != nil {
		return actionResult{}, err
	}
	return actionResult{Text: text}, nil
}
