package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

type createArgs struct {
	SpaceID string `json:"space_id"`
	TypeKey string `json:"type_key"`
	Name    string `json:"name"`
	Body    string `json:"body"`
}

type actionMeta struct {
	Name    string `json:"name"`
	Visible string `json:"visible"`
}

type actionDescription struct {
	Action  actionMeta `json:"action"`
	Summary string     `json:"summary"`
}

// maxNameChars, maxBodyChars and maxTypePages bound object creation inputs and type discovery.
const (
	maxNameChars = 255
	maxBodyChars = 30000
	maxTypePages = 20
)

func (in createArgs) validate() error {
	if err := validObjectID(in.SpaceID); err != nil {
		return err
	}
	if in.TypeKey != "page" && in.TypeKey != "note" {
		return errors.New("type_key must be page or note")
	}
	if !utf8.ValidString(in.Name) || strings.TrimSpace(in.Name) == "" || len([]rune(in.Name)) > maxNameChars {
		return errors.New("object name must be nonempty and at most 255 characters")
	}
	for _, r := range in.Name {
		if hasUnsafeInlineChar(r) {
			return errors.New("object name contains unsupported control characters")
		}
	}
	if !utf8.ValidString(in.Body) || strings.TrimSpace(in.Body) == "" || len([]rune(in.Body)) > maxBodyChars {
		return errors.New("object body must be nonempty and at most 30000 characters")
	}
	for _, r := range in.Body {
		if hasUnsafeBodyChar(r) {
			return errors.New("object body contains unsupported control characters")
		}
	}
	return nil
}

func hashCreateReceiptKey(name string, in createArgs) (string, string, error) {
	keyData, err := json.Marshal(in)
	if err != nil {
		return "", "", err
	}
	legacyKey := string(keyData)
	sum := sha256.Sum256([]byte(name + ":" + legacyKey))
	return name + ":sha256:" + hex.EncodeToString(sum[:]), legacyKey, nil
}

func describeAction(name string, raw json.RawMessage) (actionDescription, error) {
	if name != "anytype_create_object" {
		return actionDescription{}, fmt.Errorf("unknown action %q", name)
	}
	var in createArgs
	if err := decodeStrictObject(raw, maxArgsBytes, &in, "space_id", "type_key", "name", "body"); err != nil {
		return actionDescription{}, err
	}
	if err := in.validate(); err != nil {
		return actionDescription{}, err
	}
	return actionDescription{
		Action:  actionMeta{Name: name, Visible: "owner"},
		Summary: "Create Anytype object in space " + in.SpaceID + "\nTitle: " + in.Name + "\n\n" + in.Body,
	}, nil
}

const actionWriteTimeout = 30 * time.Second

func detachedWriteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), actionWriteTimeout)
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	if a == nil {
		return nil, errors.New("Anytype extension is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validRequestID(requestID); err != nil {
		return nil, err
	}
	if name != "anytype_create_object" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	var in createArgs
	if err := decodeStrictObject(raw, maxArgsBytes, &in, "space_id", "type_key", "name", "body"); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	c, hub, receipts := a.deps()
	if receipts == nil {
		return nil, errors.New("Anytype write store is not initialized")
	}
	key, legacyKey, err := hashCreateReceiptKey(name, in)
	if err != nil {
		return nil, err
	}
	preflight := func() error {
		if c == nil || c.base == "" || c.token == "" {
			return errors.New("Anytype API key is not configured")
		}
		if !validAPIKey(c.token) {
			a.recordFor(c, errToken)
			return errToken
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		found := false
		for offset, pages := 0, 0; offset < 1000 && pages < maxTypePages; pages++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			page, err := c.types(ctx, in.SpaceID, offset)
			if err != nil {
				a.recordFor(c, err)
				return err
			}
			for _, item := range page.Data {
				if item.TypeKey == in.TypeKey && (item.Layout == "basic" || item.Layout == "note") {
					found = true
					break
				}
			}
			if found || !page.Pagination.HasMore || len(page.Data) == 0 {
				break
			}
			offset += len(page.Data)
		}
		if !found {
			return errors.New("the selected space has no compatible page/note type; no object was created")
		}
		return nil
	}
	text, _, err := receipts.commitWithKeys(ctx, requestID, key, legacyKey, preflight, func() (string, error) {
		writeCtx, cancelWrite := detachedWriteContext(ctx)
		defer cancelWrite()
		item, err := c.createObject(writeCtx, in.SpaceID, in.Name, in.Body, in.TypeKey)
		a.recordFor(c, err)
		if err != nil {
			return "", err
		}
		if hub != nil {
			_ = hub.Invalidate(pageUI)
		}
		return "Created Anytype object " + sanitizeSingleLine(item.ID) + ": " + sanitizeSingleLine(item.Name), nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}
