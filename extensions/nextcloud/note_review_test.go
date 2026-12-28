package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

type reviewNoteTransport func(*http.Request) (*http.Response, error)

func (f reviewNoteTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func noteReviewApp(t *testing.T, dir string, upload func(string, string) int) *app {
	t.Helper()
	c := newClient("https://cloud.example.com", testUsername, testPassword)
	c.http.Transport = reviewNoteTransport(func(r *http.Request) (*http.Response, error) {
		user, pass, ok := r.BasicAuth()
		if r.Method != "PUT" || !ok || user != testUsername || pass != testPassword || r.Header.Get("If-None-Match") != "*" || r.URL.RawQuery != "" {
			t.Fatal("expected only a no-overwrite upload")
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		status := upload(r.URL.Path, string(raw))
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return &app{client: c, receipts: store}
}

func noteCall(t *testing.T, a *app, method, name string, args any, id string) (any, error) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"name": name, "args": args, "request_id": id, "contribution": connectorID})
	if err != nil {
		t.Fatal(err)
	}
	return a.connector(t.Context(), method, data)
}

func prepareLongNote(t *testing.T, a *app, note createArgs) noteReviewPlan {
	t.Helper()
	out, err := noteCall(t, a, "tools.call", prepareNoteTool, note, "")
	if err != nil {
		t.Fatal(err)
	}
	raw := out.(connectorTextResponse).Text
	var plan noteReviewPlan
	if json.Unmarshal([]byte(raw), &plan) != nil || len(plan.Review) != 32 || plan.Parts < 2 || strings.Contains(raw, note.Path) ||
		strings.Contains(raw, "private-body") || plan.Next != 1 || plan.Bytes != len(note.Text) || plan.Characters != utf8.RuneCountInString(note.Text) {
		t.Fatal(raw)
	}
	return plan
}

func TestLongNoteConfirmedAsOneConditionalUploadAndReplayedAfterRestart(t *testing.T) {
	dir := t.TempDir()
	note := createArgs{Path: "Notes/Trip 1.md", Text: "private-body\n" + strings.Repeat("a", 11980) + "\n\n" + strings.Repeat("b", 13900) + "終\n" + strings.Repeat("c", 3200) + "\n"}
	calls := 0
	check := func(path, body string) int {
		calls++
		if path != "/remote.php/dav/files/"+testUsername+"/"+note.Path || body != note.Text {
			t.Fatal("upload did not preserve the path and content")
		}
		return 201
	}
	a := noteReviewApp(t, dir, check)
	plan := prepareLongNote(t, a, note)
	if plan.Parts != 3 {
		t.Fatal(plan)
	}
	if _, err := noteCall(t, a, "actions.describe", "nextcloud_create_note", note, ""); err == nil {
		t.Fatal("one card cannot show the full note")
	}
	if _, err := noteCall(t, a, "actions.do", "nextcloud_create_note", note, "raw"); err == nil {
		t.Fatal("unreviewable creation")
	}
	var reviewed strings.Builder
	var finalResult string
	for i := 1; i <= plan.Parts; i++ {
		step := reviewArgs(note, plan.Review, i)
		out, err := noteCall(t, a, "actions.describe", createNoteAction, step, "")
		if err != nil {
			t.Fatal(err)
		}
		card := out.(actionDescription)
		if card.Action.Name != createNoteAction || card.Action.Visible != "owner" ||
			utf8.RuneCountInString(card.Summary) > 16000 || !strings.Contains(card.Summary, note.Path) || calls != 0 {
			t.Fatal(i, calls)
		}
		_, fragment, ok := strings.Cut(card.Summary, "\n\n")
		if !ok || fragment == "" || !utf8.ValidString(fragment) {
			t.Fatal("incomplete review")
		}
		reviewed.WriteString(fragment)
		req := fmt.Sprintf("review-%d", i)
		result, err := noteCall(t, a, "actions.do", createNoteAction, step, req)
		same, replayErr := noteCall(t, a, "actions.do", createNoteAction, step, req)
		if i < plan.Parts {
			requireNoteProgress(t, err, i+1)
			requireNoteProgress(t, replayErr, i+1)
			if err.Error() != replayErr.Error() || calls != 0 {
				t.Fatal("inconsistent local replay", i, calls)
			}
			next := currentNoteProgress(t, a, plan.Review)
			if next.Next != i+1 || next.Parts != plan.Parts {
				t.Fatal(next)
			}
		} else {
			if err != nil || replayErr != nil || result != same {
				t.Fatal("inconsistent final receipt", err, replayErr)
			}
			finalResult = result.(actionResult).Text
		}
	}
	if calls != 1 || reviewed.String() != note.Text || !strings.Contains(finalResult, note.Path) {
		t.Fatal(calls, len(reviewed.String()))
	}
	data, err := os.ReadFile(a.receipts.path)
	if err != nil || strings.Contains(string(data), plan.Review) || strings.Contains(string(data), "private-body") || len(a.receipts.entries) != 1 {
		t.Fatal("private or multiple receipts", err)
	}
	restored := noteReviewApp(t, dir, check)
	last := reviewArgs(note, plan.Review, plan.Parts)
	retry, err := noteCall(t, restored, "actions.do", createNoteAction, last, "review-3")
	if err != nil || retry.(actionResult).Text != finalResult || calls != 1 {
		t.Fatal(retry, err, calls)
	}
	if _, err := noteCall(t, restored, "actions.do", createNoteAction, last, "other"); err == nil || calls != 1 {
		t.Fatal("stale action reapplied", err)
	}
}

func TestNoteDisplayBoundaryIncludesThePathAndUnicode(t *testing.T) {
	calls := 0
	a := noteReviewApp(t, "", func(path, text string) int { calls++; return 201 })
	defer func() { a.mu.Lock(); defer a.mu.Unlock(); a.dropNoteLocked("") }()
	in := createArgs{Path: "Notes/読み物.md"}
	allowance := noteCardLimit - utf8.RuneCountInString(createSummary(in))
	in.Text = strings.Repeat("a", allowance-1) + "🌐"
	out, err := noteCall(t, a, "tools.call", prepareNoteTool, in, "")
	if err != nil {
		t.Fatal(err)
	}
	var single noteReviewPlan
	if json.Unmarshal([]byte(out.(connectorTextResponse).Text), &single) != nil || single.Parts != 1 || single.Review != "" ||
		single.Action != "nextcloud_create_note" || len(a.noteDrafts) != 0 {
		t.Fatal(single)
	}
	card, err := noteCall(t, a, "actions.describe", single.Action, in, "")
	if err != nil || utf8.RuneCountInString(card.(actionDescription).Summary) != noteCardLimit {
		t.Fatal(err)
	}
	if _, err := noteCall(t, a, "actions.do", single.Action, in, "small"); err != nil || calls != 1 {
		t.Fatal(err, calls)
	}
	in.Text += "x"
	larger := prepareLongNote(t, a, in)
	if larger.Parts != 2 || larger.Ranges[0].First != 1 || larger.Ranges[1].First != larger.Ranges[0].Last+1 ||
		larger.Ranges[1].Last != allowance+1 || calls != 1 {
		t.Fatal(larger)
	}
	if _, err := noteCall(t, a, "actions.describe", single.Action, in, ""); err == nil {
		t.Fatal("oversized one-step card accepted")
	}
	for _, line := range []string{
		strings.Repeat("a", 30000), strings.Repeat("x\n", 15000),
		strings.Repeat(" ", 13999) + "🍵" + strings.Repeat("a", 14997),
		strings.Repeat("abc\n\t", 5800),
	} {
		parts, ranges := splitForReview(line)
		if len(parts) > maxNoteParts || len(ranges) != len(parts) || strings.Join(parts, "") != line {
			t.Fatal("incorrect split")
		}
		prev := 0
		for i, p := range parts {
			if !utf8.ValidString(p) || utf8.RuneCountInString(p) > notePartLimit || ranges[i].First != prev+1 ||
				ranges[i].Last-prev != utf8.RuneCountInString(p) {
				t.Fatal(i, ranges[i])
			}
			prev = ranges[i].Last
		}
	}
}

func TestNoteStepIdentityExpiryAndConflictingIDs(t *testing.T) {
	now := time.Date(2028, 2, 29, 8, 0, 0, 0, time.UTC)
	for _, kind := range []string{"order", "other_draft", "late", "earlier", "client", "expired", "evicted", "canceled", "raw_id", "repeated"} {
		t.Run(kind, func(t *testing.T) {
			a := noteReviewApp(t, "", func(string, string) int { t.Fatal("unexpected upload"); return 500 })
			defer func() { a.mu.Lock(); defer a.mu.Unlock(); a.dropNoteLocked("") }()
			clock := now
			a.reviewClock = func() time.Time { return clock }
			in := createArgs{Path: "Notes/New.md", Text: strings.Repeat("a", 18000)}
			plan := prepareLongNote(t, a, in)
			first, last := reviewArgs(in, plan.Review, 1), reviewArgs(in, plan.Review, 2)
			if kind == "order" {
				if _, err := noteCall(t, a, "actions.describe", createNoteAction, last, ""); err == nil {
					t.Fatal("skipped review step")
				}
				if _, err := noteCall(t, a, "actions.do", createNoteAction, last, "skip"); err == nil {
					t.Fatal("skipped confirmation")
				}
				return
			}
			_, progressErr := noteCall(t, a, "actions.do", createNoteAction, first, "step")
			requireNoteProgress(t, progressErr, 2)
			if _, err := noteCall(t, a, "actions.do", createNoteAction, first, "another"); err == nil {
				t.Fatal("part accepted twice")
			}
			id := "finish"
			switch kind {
			case "other_draft":
				in.Path = "Notes/Other.md"
				last.Review = prepareLongNote(t, a, in).Review
			case "late":
				clock = clock.Add(noteReviewTTL)
			case "earlier":
				clock = clock.Add(-time.Second)
			case "client":
				a.mu.Lock()
				a.client = newClient("https://cloud.example.com", testUsername, "replacement")
				a.mu.Unlock()
			case "expired":
				a.mu.Lock()
				a.dropNoteLocked(plan.Review)
				a.mu.Unlock()
			case "evicted":
				for range maxNoteDrafts {
					prepareLongNote(t, a, in)
				}
				if len(a.noteDrafts) != maxNoteDrafts {
					t.Fatal("draft bound exceeded")
				}
			case "raw_id":
				if _, err := noteCall(t, a, "actions.do", "nextcloud_create_note", createArgs{Path: in.Path, Text: "Other"}, "step"); err == nil {
					t.Fatal("shared request ID")
				}
				return
			case "repeated":
				id = "step"
			case "canceled":
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				raw, _ := json.Marshal(last)
				if _, err := a.commitConnectorNote(ctx, id, createNoteAction, raw); !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				return
			}
			if _, err := noteCall(t, a, "actions.do", createNoteAction, last, id); err == nil {
				t.Fatal("accepted invalid continuation")
			}
			if len(a.receipts.entries) != 0 {
				t.Fatal("local step used a durable write receipt")
			}
		})
	}
}

func TestFinalApprovalsCompeteForExactlyOneUpload(t *testing.T) {
	var mu sync.Mutex
	writes := 0
	note := createArgs{Path: "Notes/one.md", Text: strings.Repeat("x", 19000)}
	a := noteReviewApp(t, "", func(path, body string) int {
		mu.Lock()
		defer mu.Unlock()
		writes++
		return 201
	})
	plan := prepareLongNote(t, a, note)
	sequential := func(part int, id string) (actionResult, error) {
		data, _ := json.Marshal(reviewArgs(note, plan.Review, part))
		return a.commitConnectorNote(t.Context(), id, createNoteAction, data)
	}
	_, progressErr := sequential(1, "first")
	requireNoteProgress(t, progressErr, 2)
	ids := []string{"finish", "finish", "finish", "another"}
	var wg sync.WaitGroup
	results, failures := make([]actionResult, len(ids)), make([]error, len(ids))
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], failures[i] = sequential(2, id)
		}()
	}
	wg.Wait()
	winner := ""
	for i, id := range ids {
		if failures[i] == nil {
			if winner != "" && winner != id || !strings.Contains(results[i].Text, note.Path) {
				t.Fatal("mixed results")
			}
			winner = id
		}
	}
	for i, id := range ids {
		if (id == winner) != (failures[i] == nil) {
			t.Fatal("same request received inconsistent outcomes", winner, failures)
		}
	}
	if winner == "" || writes != 1 || len(a.noteDrafts) != 0 {
		t.Fatal(winner, writes)
	}
}

func TestUncertainFinalUploadDoesNotSendAgain(t *testing.T) {
	dir := t.TempDir()
	attempts := 0
	respond := func(string, string) int { attempts++; return http.StatusServiceUnavailable }
	a := noteReviewApp(t, dir, respond)
	note := createArgs{Path: "Notes/one.md", Text: strings.Repeat("x", 17000)}
	p := prepareLongNote(t, a, note)
	first, final := reviewArgs(note, p.Review, 1), reviewArgs(note, p.Review, 2)
	_, progressErr := noteCall(t, a, "actions.do", createNoteAction, first, "approve")
	requireNoteProgress(t, progressErr, 2)
	if _, err := noteCall(t, a, "actions.do", createNoteAction, final, "send"); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatal(err)
	}
	for _, instance := range []*app{a, noteReviewApp(t, dir, respond)} {
		if _, err := noteCall(t, instance, "actions.do", createNoteAction, final, "send"); err == nil || !strings.Contains(err.Error(), "unknown") {
			t.Fatal(err)
		}
		if _, err := noteCall(t, instance, "actions.do", createNoteAction, final, "retry"); err == nil {
			t.Fatal("replayed expired review")
		}
	}
	if attempts != 1 {
		t.Fatal(attempts)
	}
}

func TestLongNoteFromAnEarlierClientReplaysOnlyAnExistingReceipt(t *testing.T) {
	dir := t.TempDir()
	count := 0
	response := func(string, string) int { count++; return 201 }
	a := noteReviewApp(t, dir, response)
	note := createArgs{Path: "Notes/existing.md", Text: strings.Repeat("x", 20500)}
	// Construct a receipt with the previous one-call parameter identity.
	key, _, err := hashNoteReceiptKey("nextcloud_create_note", note)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.receipts.commit("old", key, func() (string, error) { return "already saved", nil }); err != nil {
		t.Fatal(err)
	}
	restored := noteReviewApp(t, dir, response)
	replay, err := noteCall(t, restored, "actions.do", "nextcloud_create_note", note, "old")
	if err != nil || replay.(actionResult).Text != "already saved" || count != 0 {
		t.Fatal(replay, err, count)
	}
	note.Text += "!"
	if _, err := noteCall(t, restored, "actions.do", "nextcloud_create_note", note, "old"); err == nil || count != 0 {
		t.Fatal(err, count)
	}
}

func TestReviewHandlesEscapedInputAndLocalizesProgress(t *testing.T) {
	for _, language := range []string{"en", "zh-Hans", "ja"} {
		a := noteReviewApp(t, "", func(path, body string) int { t.Fatal("review sent a file"); return 0 })
		a.client.locale = language
		labels := textsFor(language)
		in := createArgs{Path: "Notes/large.md", Text: strings.Repeat("<&>", 10000)}
		p := prepareLongNote(t, a, in)
		if p.Parts != 3 || p.Bytes != maxNoteBytes {
			t.Fatal(p)
		}
		if _, err := noteCall(t, a, "actions.describe", "nextcloud_create_note", createArgs{Path: in.Path, Text: strings.Repeat("a", 20000)}, ""); err == nil || err.Error() != labels.noteLong {
			t.Fatal(language, err)
		}
		for i := 1; i <= p.Parts; i++ {
			step := reviewArgs(in, p.Review, i)
			desc, err := noteCall(t, a, "actions.describe", createNoteAction, step, "")
			if err != nil {
				t.Fatal(language, err)
			}
			text := desc.(actionDescription).Summary
			if !strings.Contains(text, in.Path) || strings.Contains(text, "%!") || utf8.RuneCountInString(text) > noteCardLimit {
				t.Fatal(language, i)
			}
			if i == p.Parts {
				if !strings.HasPrefix(text, labels.noteFinal) {
					t.Fatal(language, i)
				}
				break
			}
			if !strings.HasPrefix(text, labels.noteIntermediate) {
				t.Fatal(language, i)
			}
			_, progressErr := noteCall(t, a, "actions.do", createNoteAction, step, fmt.Sprint(i))
			requireNoteProgress(t, progressErr, i+1)
			if !strings.Contains(progressErr.Error(), labels.noteNext) {
				t.Fatal("unlocalized next step", language)
			}
		}
		in.Text += "x"
		if _, err := noteCall(t, a, "tools.call", prepareNoteTool, in, ""); err == nil {
			t.Fatal("accepted a decoded oversized note")
		}
		a.mu.Lock()
		a.dropNoteLocked("")
		a.mu.Unlock()
	}
}

func TestReviewCannotSubstituteContentOrPathAtConfirmation(t *testing.T) {
	a := noteReviewApp(t, "", func(string, string) int { t.Fatal("unexpected upload"); return 0 })
	defer func() { a.mu.Lock(); defer a.mu.Unlock(); a.dropNoteLocked("") }()
	plan := prepareLongNote(t, a, createArgs{Path: "Notes/review.md", Text: strings.Repeat("a", 18000)})
	for _, fields := range []string{
		`"part":0`, `"part":4`, `"part":1.0`, `"Part":1`, `"part":null`, `"part":true`,
		`"part":1,"part":1`, `"part":1,"path":"Notes/other.md"`, `"part":1,"text":"other"`, `"part":1,"review":"other"`,
	} {
		raw := json.RawMessage(fmt.Sprintf(`{"review":%q,%s}`, plan.Review, fields))
		if _, err := a.describeConnectorNote(createNoteAction, raw); err == nil {
			t.Error(fields)
		}
		if _, err := a.commitConnectorNote(t.Context(), "same", createNoteAction, raw); err == nil {
			t.Error(fields)
		}
	}
	if len(a.noteDrafts) != 1 || a.noteDrafts[0].plan.Next != 1 || len(a.receipts.entries) != 0 {
		t.Fatal("bad input advanced the review")
	}
}

func TestAccountReplacementDuringUploadDoesNotPublishOldSuccess(t *testing.T) {
	var a *app
	a = noteReviewApp(t, "", func(path, body string) int {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.client = newClient("https://cloud.example.com", "replacement", testPassword)
		a.receipts = newWriteStore("")
		return 201
	})
	note := createArgs{Path: "Notes/review.md", Text: strings.Repeat("x", 18000)}
	p := prepareLongNote(t, a, note)
	_, progressErr := noteCall(t, a, "actions.do", createNoteAction, reviewArgs(note, p.Review, 1), "step")
	requireNoteProgress(t, progressErr, 2)
	if _, err := noteCall(t, a, "actions.do", createNoteAction, reviewArgs(note, p.Review, 2), "finish"); err == nil || strings.Contains(err.Error(), "review.md") {
		t.Fatal(err)
	}
	if a.status()["last_sync"] != nil || len(a.noteDrafts) != 0 {
		t.Fatal("old result applied to new account")
	}
}

func TestLongReviewAndSingleCreationAreBothExplicitOwnerActions(t *testing.T) {
	a := noteReviewApp(t, "", func(string, string) int { t.Fatal("discovery or expiry sent a request"); return 0 })
	seen := map[string]string{}
	for _, method := range []string{"tools.list", "actions.list"} {
		result, err := a.connector(t.Context(), method, []byte("{}"))
		if err != nil {
			t.Fatal(err)
		}
		for _, definition := range result.(connectorToolsResponse).Tools {
			if seen[definition.Name] != "" {
				t.Fatal("duplicate contribution", definition.Name)
			}
			seen[definition.Name] = method
		}
	}
	if seen[prepareNoteTool] != "tools.list" || seen[noteStatusTool] != "tools.list" || seen[retiredReviewAction] != "" || seen[createNoteAction] != "actions.list" {
		t.Fatal(seen)
	}
	note := createArgs{Path: "Notes/one.md", Text: strings.Repeat("x", 17000)}
	plan := prepareLongNote(t, a, note)
	defer func() { a.mu.Lock(); defer a.mu.Unlock(); a.dropNoteLocked("") }()
	if _, err := noteCall(t, a, "tools.call", createNoteAction, reviewArgs(note, plan.Review, 1), ""); err == nil {
		t.Fatal("review step exposed as read")
	}
	if _, err := noteCall(t, a, "actions.do", prepareNoteTool, note, "not-a-write"); err == nil {
		t.Fatal("preparation exposed as write")
	}
	held, err := a.noteSlot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	data, _ := json.Marshal(reviewArgs(note, plan.Review, 1))
	_, err = a.commitConnectorNote(ctx, "held", createNoteAction, data)
	held()
	if !errors.Is(err, context.Canceled) || a.noteDrafts[0].plan.Next != 1 {
		t.Fatal("canceled wait advanced draft", err)
	}
}
