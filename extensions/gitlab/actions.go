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

const actionWriteTimeout = 30 * time.Second

func detachedWriteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	return context.WithTimeout(base, actionWriteTimeout)
}

type reviewArgs struct {
	Project string `json:"project"`
	IID     int64  `json:"iid"`
}

type commentArgs struct {
	Project string `json:"project"`
	IID     int64  `json:"iid"`
	Body    string `json:"body"`
}

func (in commentArgs) validate() error {
	if err := (reviewArgs{Project: in.Project, IID: in.IID}).validate(); err != nil {
		return err
	}
	return validComment(in.Body)
}

func (in reviewArgs) validate() error {
	if err := validProjectID(in.Project); err != nil {
		return err
	}
	if in.IID <= 0 {
		return errors.New("merge request IID must be positive")
	}
	return nil
}

func isBiDiControl(r rune) bool {
	switch {
	case r >= 0x202a && r <= 0x202e:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	case r == 0x200e || r == 0x200f || r == 0x061c:
		return true
	default:
		return false
	}
}

func isLineSeparator(r rune) bool {
	return r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029'
}

func sanitizeSingleLine(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := true
	for _, r := range s {
		if isBiDiControl(r) || r == 0 || (unicode.IsControl(r) && !unicode.IsSpace(r)) {
			continue
		}
		if unicode.IsSpace(r) || isLineSeparator(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

func validComment(body string) error {
	if !utf8.ValidString(body) {
		return errors.New("comment must be valid UTF-8")
	}
	if strings.TrimSpace(body) == "" || len([]rune(body)) > 10000 {
		return errors.New("comment must be nonempty and at most 10000 characters")
	}
	for _, r := range body {
		if r == 0 || isBiDiControl(r) || r == '\u2028' || r == '\u2029' || (unicode.IsControl(r) && r != '\n' && r != '\t') {
			return errors.New("comment contains unsupported control characters")
		}
	}
	return nil
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	if name == "gitlab_comment" {
		var in commentArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": fmt.Sprintf("Comment on MR !%d in project %s\n\n%s", in.IID, in.Project, in.Body)}, nil
	}
	if name != "gitlab_approve" && name != "gitlab_unapprove" {
		return nil, fmt.Errorf("unknown action %q", name)
	}
	var in reviewArgs
	if err := decode(raw, &in); err != nil {
		return nil, err
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	var summary string
	switch name {
	case "gitlab_approve":
		summary = fmt.Sprintf("Approve MR !%d in project %s", in.IID, in.Project)
	case "gitlab_unapprove":
		summary = fmt.Sprintf("Remove approval from MR !%d in project %s", in.IID, in.Project)
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	text, err := a.executeAction(ctx, requestID, name, raw)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}

func (a *app) executeAction(ctx context.Context, requestID, name string, raw json.RawMessage) (string, error) {
	if err := validRequestID(requestID); err != nil {
		return "", err
	}
	var in reviewArgs
	var body string
	switch name {
	case "gitlab_comment":
		var comment commentArgs
		if err := decode(raw, &comment); err != nil {
			return "", err
		}
		if err := comment.validate(); err != nil {
			return "", err
		}
		in, body = reviewArgs{Project: comment.Project, IID: comment.IID}, comment.Body
	case "gitlab_approve", "gitlab_unapprove":
		if err := decode(raw, &in); err != nil {
			return "", err
		}
		if err := in.validate(); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("unknown action %q", name)
	}
	var keyData []byte
	if name == "gitlab_comment" {
		keyData, _ = json.Marshal(struct {
			Action  string `json:"action"`
			Project string `json:"project"`
			IID     int64  `json:"iid"`
			Body    string `json:"body"`
		}{name, in.Project, in.IID, body})
	} else {
		keyData, _ = json.Marshal(struct {
			Action  string `json:"action"`
			Project string `json:"project"`
			IID     int64  `json:"iid"`
		}{name, in.Project, in.IID})
	}
	rawKey := string(keyData)
	keyDigest := hashReceiptKey(rawKey)
	c, hub, receipts := a.deps()
	var fn func() (string, error)
	switch name {
	case "gitlab_approve":
		fn = func() (string, error) {
			writeCtx, cancel := detachedWriteContext(ctx)
			defer cancel()
			if err := c.approve(writeCtx, in.Project, in.IID); err != nil {
				a.recordFor(c, err)
				return "", err
			}
			a.recordFor(c, nil)
			if hub != nil {
				_ = hub.Invalidate(pageUI)
			}
			return fmt.Sprintf("Approved MR !%d", in.IID), nil
		}
	case "gitlab_unapprove":
		fn = func() (string, error) {
			writeCtx, cancel := detachedWriteContext(ctx)
			defer cancel()
			if err := c.unapprove(writeCtx, in.Project, in.IID); err != nil {
				a.recordFor(c, err)
				return "", err
			}
			a.recordFor(c, nil)
			if hub != nil {
				_ = hub.Invalidate(pageUI)
			}
			return fmt.Sprintf("Removed approval from MR !%d", in.IID), nil
		}
	case "gitlab_comment":
		fn = func() (string, error) {
			writeCtx, cancel := detachedWriteContext(ctx)
			defer cancel()
			if err := c.comment(writeCtx, in.Project, in.IID, body); err != nil {
				a.recordFor(c, err)
				return "", err
			}
			a.recordFor(c, nil)
			if hub != nil {
				_ = hub.Invalidate(pageUI)
			}
			return fmt.Sprintf("Commented on MR !%d", in.IID), nil
		}
	}
	text, _, err := receipts.commitWithKeys(ctx, requestID, keyDigest, rawKey, c.ready, fn)
	if err != nil {
		return "", err
	}
	return text, nil
}
