package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

type commentArgs struct {
	Owner  string `json:"owner"`
	Repo   string `json:"repo"`
	Number int64  `json:"number"`
	Body   string `json:"body"`
}

func (in commentArgs) validate() error {
	if err := validRepo(in.Owner, in.Repo); err != nil {
		return err
	}
	if in.Number <= 0 {
		return errors.New("pull request number must be positive")
	}
	return validComment(in.Body)
}

const maxCommentChars = 10000

func validComment(body string) error {
	if strings.TrimSpace(body) == "" || len([]rune(body)) > maxCommentChars {
		return errors.New("comment must be nonempty and at most 10000 characters")
	}
	for _, r := range body {
		if r == 0 || (unicode.IsControl(r) && r != '\n' && r != '\t') {
			return errors.New("comment contains unsupported control characters")
		}
	}
	return nil
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	if name != "graft_comment" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	var in commentArgs
	if err := decode(raw, &in); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	summary := fmt.Sprintf("Comment on PR #%d in %s/%s\n\n%s", in.Number, in.Owner, in.Repo, in.Body)
	return map[string]any{
		"action":  map[string]any{"name": name, "visible": "owner"},
		"summary": summary,
	}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	if name != "graft_comment" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	var in commentArgs
	if err := decode(raw, &in); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	fn := func() (string, error) {
		if _, err := a.client.comment(ctx, in.Owner, in.Repo, in.Number, in.Body); err != nil {
			return "", err
		}
		return fmt.Sprintf("Commented on PR #%d", in.Number), nil
	}
	keyData, _ := json.Marshal(in)
	sum := sha256.Sum256(keyData)
	receiptKey := name + ":sha256:" + hex.EncodeToString(sum[:])
	text, err := a.receipts.commit(requestID, receiptKey, fn)
	if err != nil {
		return nil, err
	}
	a.record(nil)
	if a.hub != nil {
		_ = a.hub.Invalidate(pageUI)
	}
	return map[string]any{"text": text}, nil
}
