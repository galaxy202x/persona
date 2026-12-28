package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const retiredReviewAction = "nextcloud_create_reviewed_note"

// Only a creation with the complete, top-level rule fields can return
// success. These are the fields the manager also uses for sent text.
func TestNoteCreationRetainsTheGateArgumentsThroughTheLastStep(t *testing.T) {
	note := createArgs{Path: "Notes/plan.md", Text: "private-body" + strings.Repeat("y", 29000)}
	uploads := 0
	a := noteReviewApp(t, "", func(path, text string) int {
		if !strings.HasSuffix(path, note.Path) || text != note.Text {
			t.Fatal("wrong upload")
		}
		uploads++
		return http.StatusCreated
	})
	defer func() { a.mu.Lock(); defer a.mu.Unlock(); a.dropNoteLocked("") }()
	p := prepareLongNote(t, a, note)
	if p.Action != "nextcloud_create_note" || p.Parts < 2 {
		t.Fatal(p)
	}
	success := 0
	for part := 1; part <= p.Parts; part++ {
		input := reviewArgs(note, p.Review, part)
		raw, _ := json.Marshal(input)
		var fields map[string]any
		if json.Unmarshal(raw, &fields) != nil || fields["path"] != note.Path || fields["text"] != note.Text {
			t.Fatal("missing top-level gate fields")
		}
		desc, err := noteCall(t, a, "actions.describe", p.Action, input, "")
		if err != nil || desc.(actionDescription).Action.Name != p.Action {
			t.Fatal(err)
		}
		result, err := noteCall(t, a, "actions.do", p.Action, input, "approve-"+string(rune('a'+part)))
		if err == nil {
			success++
		}
		if part < p.Parts {
			requireNoteProgress(t, err, part+1)
			if uploads != 0 || success != 0 || len(a.receipts.entries) != 0 {
				t.Fatal("local review recorded as a send")
			}
		} else if err != nil || !strings.Contains(result.(actionResult).Text, note.Path) {
			t.Fatal(err)
		}
	}
	if success != 1 || uploads != 1 || len(a.receipts.entries) != 1 {
		t.Fatal(success, uploads)
	}
}

func reviewArgs(in createArgs, review string, part int) noteSubmission {
	return noteSubmission{createArgs: in, noteStep: noteStep{Review: review, Part: part}}
}

func requireNoteProgress(t *testing.T, err error, next int) {
	t.Helper()
	var pending *ext.Error
	if !errors.As(err, &pending) || pending.Code != notePendingCode ||
		!strings.HasSuffix(pending.Message, "next_part="+strconv.Itoa(next)) {
		t.Fatalf("expected an incomplete creation needing part %d, got %v", next, err)
	}
}

func currentNoteProgress(t *testing.T, a *app, id string) noteReviewProgress {
	t.Helper()
	result, err := noteCall(t, a, "tools.call", noteStatusTool, map[string]string{"review": id}, "")
	if err != nil {
		t.Fatal(err)
	}
	var data noteReviewProgress
	text := result.(connectorTextResponse).Text
	if err := json.Unmarshal([]byte(text), &data); err != nil || data.Created || data.Expires == nil ||
		data.Next != data.Approved+1 || strings.Contains(text, id) || strings.Contains(text, "Notes/") {
		t.Fatal("invalid or private progress", err)
	}
	return data
}

func TestOldOrSubstitutedInputsCannotAdvanceOrUpload(t *testing.T) {
	a := noteReviewApp(t, "", func(string, string) int { t.Fatal("unexpected upload"); return 500 })
	defer func() { a.mu.Lock(); defer a.mu.Unlock(); a.dropNoteLocked("") }()
	note := createArgs{Path: "Notes/plan.md", Text: "private-body" + strings.Repeat("a", 17000)}
	plan := prepareLongNote(t, a, note)
	for part := 1; part <= plan.Parts; part++ {
		step := reviewArgs(note, plan.Review, part)
		otherPath, otherText := step, step
		otherPath.Path = "Notes/another.md"
		otherText.Text = step.Text[:len(step.Text)-1] + "b"
		for _, test := range []struct {
			name  string
			input any
		}{
			{retiredReviewAction, step.noteStep}, {retiredReviewAction, step},
			{createNoteAction, step.noteStep}, {createNoteAction, otherPath}, {createNoteAction, otherText},
			{createNoteAction, map[string]any{"review": plan.Review, "part": part, "text": note.Text}},
			{createNoteAction, map[string]any{"review": plan.Review, "part": part, "path": note.Path}},
		} {
			for _, method := range []string{"actions.describe", "actions.do"} {
				_, err := noteCall(t, a, method, test.name, test.input, "bad")
				var pending *ext.Error
				if err == nil || errors.As(err, &pending) && pending.Code == notePendingCode ||
					strings.Contains(err.Error(), "private-body") || strings.Contains(err.Error(), note.Path) {
					t.Fatal("changed input was accepted or exposed", method, err)
				}
			}
		}
		if got := currentNoteProgress(t, a, plan.Review); got.Next != part || len(a.receipts.entries) != 0 {
			t.Fatal(got)
		}
		if part == 1 {
			_, err := noteCall(t, a, "actions.do", createNoteAction, step, "part-one")
			requireNoteProgress(t, err, 2)
			if _, err := noteCall(t, a, "actions.do", createNoteAction, otherPath, "part-one"); err == nil || strings.Contains(err.Error(), "next_part=") {
				t.Fatal("replayed a step for a different path")
			}
		}
	}
}

func TestReviewStatusReadIsBoundedReadOnlyAndExpires(t *testing.T) {
	a := noteReviewApp(t, "", func(string, string) int { t.Fatal("status contacted the server"); return 0 })
	now := time.Date(2028, 3, 1, 10, 0, 0, 0, time.UTC)
	a.reviewClock = func() time.Time { return now }
	note := createArgs{Path: "Notes/plan.md", Text: strings.Repeat("a", 19000)}
	plan := prepareLongNote(t, a, note)
	for range 2 {
		status := currentNoteProgress(t, a, plan.Review)
		if status.Next != 1 || status.Approved != 0 || status.Parts != plan.Parts || !status.Expires.Equal(*plan.Expires) {
			t.Fatal(status)
		}
	}
	for _, arg := range []any{
		map[string]string{"review": "missing"}, map[string]any{"review": plan.Review, "part": 1},
		map[string]any{"review": plan.Review, "path": note.Path}, map[string]int{"review": 1},
		map[string]string{"review": strings.Repeat("a", 513)}, map[string]string{"Review": plan.Review},
	} {
		if _, err := noteCall(t, a, "tools.call", noteStatusTool, arg, ""); err == nil {
			t.Fatal("invalid progress query accepted")
		}
	}
	query := map[string]string{"review": plan.Review}
	if _, err := noteCall(t, a, "actions.do", noteStatusTool, query, "not-a-write"); err == nil {
		t.Fatal("status accepted as a write")
	}
	now = now.Add(noteReviewTTL)
	if _, err := noteCall(t, a, "tools.call", noteStatusTool, query, ""); err == nil || len(a.noteDrafts) != 0 {
		t.Fatal("expired local review survived")
	}
	if len(a.receipts.entries) != 0 || a.lastErr != nil || !a.lastOK.IsZero() {
		t.Fatal("local status changed persistent or service state")
	}
}

func TestReviewedReplayMatchesFullInputsAndConnection(t *testing.T) {
	dir := t.TempDir()
	note := createArgs{Path: "Notes/plan.md", Text: strings.Repeat("<&>", 10000)}
	calls := 0
	put := func(path, body string) int {
		calls++
		if body != note.Text {
			t.Fatal("escaped input changed")
		}
		return http.StatusCreated
	}
	first := noteReviewApp(t, dir, put)
	plan := prepareLongNote(t, first, note)
	for part := 1; part < plan.Parts; part++ {
		_, err := noteCall(t, first, "actions.do", createNoteAction, reviewArgs(note, plan.Review, part), "step-"+strconv.Itoa(part))
		requireNoteProgress(t, err, part+1)
	}
	final := reviewArgs(note, plan.Review, plan.Parts)
	if _, err := noteCall(t, first, "actions.do", createNoteAction, final, "final"); err != nil {
		t.Fatal(err)
	}
	restored := noteReviewApp(t, dir, put)
	if _, err := noteCall(t, restored, "actions.do", createNoteAction, final, "final"); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*noteSubmission){
		func(s *noteSubmission) { s.Text = "z" + s.Text[1:] }, func(s *noteSubmission) { s.Path = "Notes/changed.md" },
		func(s *noteSubmission) { s.Part = 1 }, func(s *noteSubmission) { s.Review = strings.Repeat("a", 32) },
	} {
		replacement := final
		mutate(&replacement)
		if _, err := noteCall(t, restored, "actions.do", createNoteAction, replacement, "final"); err == nil {
			t.Fatal("mismatched replay")
		}
	}
	restored.client.username = "another"
	if _, err := noteCall(t, restored, "actions.do", createNoteAction, final, "final"); err == nil || calls != 1 {
		t.Fatal(err, calls)
	}
}

func TestCanceledNotePUTLeavesHealthUnchangedButReceiptUncertain(t *testing.T) {
	a := noteReviewApp(t, "", func(string, string) int { t.Fatal("unexpected transport"); return 0 })
	lastOK := time.Date(2028, 2, 29, 12, 0, 0, 0, time.UTC)
	a.lastOK = lastOK
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	a.client.http.Transport = reviewNoteTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodPut {
			t.Fatal(r.Method)
		}
		cancel()
		return nil, context.Canceled
	})
	raw := json.RawMessage(`{"path":"Notes/one.md","text":"private"}`)
	_, err := a.commitConnectorNote(ctx, "cancel-in-flight", createNoteAction, raw)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "unknown") || calls != 1 {
		t.Fatal(err, calls)
	}
	if out := a.status(); out["state"] != "ok" || out["error"] != nil || a.lastErr != nil || !a.lastOK.Equal(lastOK) {
		t.Fatal(out)
	}
	if _, err := a.commitConnectorNote(t.Context(), "cancel-in-flight", createNoteAction, raw); err == nil ||
		!strings.Contains(err.Error(), "unknown") || calls != 1 {
		t.Fatal("cancelled PUT retried", err, calls)
	}
	a.noteOutcome(a.client, errRateLimited)
	a.noteOutcome(a.client, errors.Join(errUnavailable, context.Canceled))
	if a.status()["state"] != "rate_limited" {
		t.Fatal("cancellation erased a real failure")
	}
	a.noteOutcome(a.client, errToken)
	if a.status()["state"] != "not_signed_in" {
		t.Fatal("authentication failure suppressed")
	}
}
