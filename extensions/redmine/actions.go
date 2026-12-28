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

// maxSubjectChars and maxDescriptionChars bound issue drafts, counted in characters.
const (
	maxSubjectChars     = 255
	maxDescriptionChars = 30000
	maxSummaryDescChars = 300
)

type createArgs struct {
	ProjectID   int64  `json:"project_id"`
	Subject     string `json:"subject"`
	Description string `json:"description,omitempty"`
}

type actionMeta struct {
	Name    string `json:"name"`
	Visible string `json:"visible"`
}

type actionDescribeResult struct {
	Action  actionMeta `json:"action"`
	Summary string     `json:"summary"`
}

func validText(value string, limit int, multiline bool) error {
	if !utf8.ValidString(value) {
		return errors.New("issue text must be valid UTF-8")
	}
	if utf8.RuneCountInString(value) > limit {
		return errors.New("issue text exceeds the extension limit")
	}
	for _, r := range value {
		if r == 0 || isBiDiControl(r) || (!multiline && isLineSeparator(r)) ||
			(unicode.IsControl(r) && (!multiline || (r != '\n' && r != '\t'))) {
			return errors.New("issue text contains unsupported control characters")
		}
	}
	return nil
}

func (in createArgs) validate() error {
	if in.ProjectID <= 0 {
		return errors.New("project ID must be positive")
	}
	if strings.TrimSpace(in.Subject) == "" || utf8.RuneCountInString(in.Subject) > maxSubjectChars || utf8.RuneCountInString(in.Description) > maxDescriptionChars {
		return errors.New("subject must be nonempty and at most 255 characters; description is at most 30000 characters")
	}
	if err := validText(in.Subject, maxSubjectChars, false); err != nil {
		return errors.New("subject contains unsupported control characters")
	}
	if err := validText(in.Description, maxDescriptionChars, true); err != nil {
		return errors.New("description contains unsupported control characters")
	}
	return nil
}

func describeAction(name string, raw json.RawMessage) (actionDescribeResult, error) {
	if name != "redmine_create_issue" {
		return actionDescribeResult{}, fmt.Errorf("unknown action %q", name)
	}
	var in createArgs
	if err := decode(raw, &in); err != nil {
		return actionDescribeResult{}, err
	}
	if err := in.validate(); err != nil {
		return actionDescribeResult{}, err
	}
	summary := fmt.Sprintf("Create Redmine issue in project %d\nSubject: %s", in.ProjectID, sanitizeInline(in.Subject))
	if desc := clipText(sanitizeInline(in.Description), maxSummaryDescChars); desc != "" {
		summary += "\nDescription: " + desc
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
	if name != "redmine_create_issue" {
		return toolCallResult{}, fmt.Errorf("unknown action %q", name)
	}
	var in createArgs
	if err := decode(raw, &in); err != nil {
		return toolCallResult{}, err
	}
	if err := in.validate(); err != nil {
		return toolCallResult{}, err
	}
	c, hub, receipts, gen := a.snapshot()
	keyData, _ := json.Marshal(in)
	legacyKey := name + ":" + string(keyData)
	text, _, err := receipts.commitCtx(ctx, requestID, legacyKey, legacyKey, func() (string, error) {
		if c == nil {
			return "", asPreWriteErr(errNotConfigured)
		}
		if c.tokenInvalid {
			return "", asPreWriteErr(errInvalidToken)
		}
		if !c.configured() {
			return "", asPreWriteErr(errNotConfigured)
		}
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if _, err := c.project(writeCtx, in.ProjectID); err != nil {
			return "", asPreWriteErr(err)
		}
		item, err := c.createIssue(writeCtx, in.ProjectID, in.Subject, in.Description)
		if err != nil {
			return "", err
		}
		a.record(gen, nil)
		if hub != nil {
			_ = hub.Invalidate(pageUI)
		}
		return fmt.Sprintf("Created Redmine issue #%d: %s", item.ID, sanitizeInline(item.Subject)), nil
	})
	if err != nil {
		return toolCallResult{}, err
	}
	return toolCallResult{Text: text}, nil
}
