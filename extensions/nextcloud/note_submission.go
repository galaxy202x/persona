package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

const (
	createNoteAction = "nextcloud_create_note"
	noteStatusTool   = "nextcloud_note_review_status"
	notePendingCode  = "review_required"
)

type noteSubmission struct {
	createArgs
	noteStep
}

func validReviewToken(s string) bool {
	if len(s) != 32 || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// The connector gate evaluates top-level fields and the ledger reads
// text from the original arguments. The review ID is an additional
// constraint, never a substitute for the path or the note body.
func parseConnectorNote(name string, raw json.RawMessage, labels *texts) (noteSubmission, error) {
	var none noteSubmission
	if name != createNoteAction {
		return none, errors.New("unknown Nextcloud note action")
	}
	var input struct {
		Path   string          `json:"path"`
		Text   string          `json:"text"`
		Review json.RawMessage `json:"review"`
		Part   json.RawMessage `json:"part"`
	}
	if len(raw) > maxNoteInputBytes || !utf8.Valid(raw) ||
		decodeStrictObject(raw, maxNoteInputBytes, &input, "path", "text", "review", "part") != nil {
		return none, errors.New(labels.noteOrder)
	}
	result := noteSubmission{createArgs: createArgs{Path: input.Path, Text: input.Text}}
	if err := result.validate(); err != nil {
		return none, err
	}
	if input.Review == nil && input.Part == nil {
		return result, nil
	}
	if json.Unmarshal(input.Review, &result.Review) != nil || !validReviewToken(result.Review) ||
		json.Unmarshal(input.Part, &result.Part) != nil || result.Part < 1 || result.Part > maxNoteParts || singleCard(result.createArgs) {
		return none, errors.New(labels.noteOrder)
	}
	return result, nil
}

func (a *app) reviewedDraftLocked(cl *client, in noteSubmission) (*noteDraft, error) {
	labels := textsFor(cl.locale)
	draft := a.draftLocked(cl, in.Review)
	if draft == nil {
		return nil, errors.New(labels.noteExpired)
	}
	if draft.request != in.createArgs {
		return nil, errors.New(labels.noteMismatch)
	}
	return draft, nil
}

// Expose progress independently of a write call. No progress token,
// title, destination or part text is returned. Missing drafts are not
// evidence that an upload happened.
func (a *app) noteStatus(ctx context.Context, cl *client, raw json.RawMessage) (string, error) {
	if cl == nil {
		return "", errors.New("Nextcloud is not configured")
	}
	labels := textsFor(cl.locale)
	var query struct {
		Review string `json:"review"`
	}
	if decodeStrictObject(raw, 512, &query, "review") != nil || !validReviewToken(query.Review) {
		return "", errors.New(labels.noteOrder)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	draft := a.draftLocked(cl, query.Review)
	if draft == nil {
		return "", errors.New(labels.noteExpired)
	}
	progress := noteReviewProgress{
		Approved: draft.plan.Next - 1, Next: draft.plan.Next, Parts: draft.plan.Parts, Expires: draft.plan.Expires,
	}
	data, err := json.Marshal(progress)
	return string(data), err
}
