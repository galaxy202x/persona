package program

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/mailwire"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestActionsDoIdempotencyAndCrossActionConflict(t *testing.T) {
	srv := newTestIMAPCaps(t, imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapMove: {}})
	s := newServiceWithAccount(t, srv)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var sends atomic.Int32
	s.sendMail = func(context.Context, *MailAccount, string, []string, []byte) error {
		sends.Add(1)
		return nil
	}
	run := s.Methods()

	callDoRaw := func(raw []byte) (mailwire.Result, error) {
		v, err := run(ctx, "actions.do", raw)
		if err != nil {
			return mailwire.Result{}, err
		}
		res, ok := v.(mailwire.Result)
		if !ok {
			return mailwire.Result{}, fmt.Errorf("unexpected result type %T", v)
		}
		return res, nil
	}

	callDo := func(p mailwire.Apply) (mailwire.Result, error) {
		raw, err := json.Marshal(p)
		if err != nil {
			return mailwire.Result{}, err
		}
		return callDoRaw(raw)
	}

	argsA := json.RawMessage(`{"account_id":"acc_test","to":[{"email":"alice@example.com"}],"subject":"Hello","text":"Body"}`)
	argsDifferentRecipient := json.RawMessage(`{"account_id":"acc_test","to":[{"email":"bob@example.com"}],"subject":"Hello","text":"Body"}`)

	// 1. Empty and whitespace-only request_id are rejected with unsupported before execution.
	for _, badID := range []string{"", "   "} {
		_, err := callDo(mailwire.Apply{
			ConnectorDoParams: wire.ConnectorDoParams{Contribution: id, Name: ToolSend, Args: argsA, RequestID: badID},
		})
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != "unsupported" || sends.Load() != 0 {
			t.Fatalf("bad request_id %q err=%#v sends=%d, want unsupported and 0 sends", badID, err, sends.Load())
		}
	}

	// 2. First execution succeeds once.
	first, err := callDo(mailwire.Apply{
		ConnectorDoParams: wire.ConnectorDoParams{
			Contribution: id,
			Name:         ToolSend,
			Args:         argsA,
			RequestID:    "req-idempotent-1",
		},
		Language: "en",
	})
	if err != nil || first.Failed || first.MessageRef == "" {
		t.Fatalf("first actions.do = %+v, %v", first, err)
	}
	if sends.Load() != 1 {
		t.Fatalf("sends after first call = %d, want 1", sends.Load())
	}

	// 3. Retry with raw uncompacted JSON (extra whitespace + reordered keys + different language) hits cache.
	rawEquiv := []byte(`{"contribution":"mail","name":"mail_send","request_id":"req-idempotent-1","Language":"zh-Hans","args":{  "text" : "Body" , "subject" : "Hello", "to" : [ { "email" : "alice@example.com" } ], "account_id" : "acc_test" }}`)
	replay, err := callDoRaw(rawEquiv)
	if err != nil {
		t.Fatalf("idempotent raw whitespace/reordered retry err = %v", err)
	}
	if !reflect.DeepEqual(replay, first) {
		t.Fatalf("idempotent retry = %+v, want %+v", replay, first)
	}
	if sends.Load() != 1 {
		t.Fatalf("sends after retry = %d, want 1", sends.Load())
	}

	// 4. Reusing same request_id with a DIFFERENT action (mail_move) MUST return conflict error.
	moveArgs := json.RawMessage(`{"account_id":"acc_test","mailbox":"INBOX","uid":1,"uid_validity":1,"to":"archive"}`)
	_, err = callDo(mailwire.Apply{
		ConnectorDoParams: wire.ConnectorDoParams{
			Contribution: id,
			Name:         ToolMove,
			Args:         moveArgs,
			RequestID:    "req-idempotent-1",
		},
	})
	var extErr *ext.Error
	if !errors.As(err, &extErr) || extErr.Code != "conflict" {
		t.Fatalf("cross-action replay err = %#v, want ext.Error code conflict", err)
	}

	// 5. Reusing same request_id with SAME action but DIFFERENT recipient MUST return conflict error.
	_, err = callDo(mailwire.Apply{
		ConnectorDoParams: wire.ConnectorDoParams{
			Contribution: id,
			Name:         ToolSend,
			Args:         argsDifferentRecipient,
			RequestID:    "req-idempotent-1",
		},
	})
	extErr = nil
	if !errors.As(err, &extErr) || extErr.Code != "conflict" {
		t.Fatalf("cross-param replay err = %#v, want ext.Error code conflict", err)
	}
	if sends.Load() != 1 {
		t.Fatalf("sends after conflicts = %d, want 1", sends.Load())
	}

	// 6. Reusing same request_id with FilesApproved flipped MUST return conflict error.
	_, err = callDo(mailwire.Apply{
		ConnectorDoParams: wire.ConnectorDoParams{
			Contribution: id,
			Name:         ToolSend,
			Args:         argsA,
			RequestID:    "req-idempotent-1",
		},
		FilesApproved: true,
	})
	extErr = nil
	if !errors.As(err, &extErr) || extErr.Code != "conflict" {
		t.Fatalf("files_approved flip replay err = %#v, want ext.Error code conflict", err)
	}

	// 7. Invalid JSON args (top-level null) on BOTH an existing and fresh request_id returns invalid_params
	// without poisoning either request_id.
	for _, rid := range []string{"req-idempotent-1", "req-fresh-bad"} {
		_, err = callDo(mailwire.Apply{
			ConnectorDoParams: wire.ConnectorDoParams{
				Contribution: id,
				Name:         ToolSend,
				Args:         json.RawMessage(`null`),
				RequestID:    rid,
			},
		})
		extErr = nil
		if !errors.As(err, &extErr) || extErr.Code != "invalid_params" {
			t.Fatalf("null args on %s err = %#v, want invalid_params", rid, err)
		}
	}
	// Existing request_id still replays original result cleanly.
	again, err := callDo(mailwire.Apply{
		ConnectorDoParams: wire.ConnectorDoParams{Contribution: id, Name: ToolSend, Args: argsA, RequestID: "req-idempotent-1"},
	})
	if err != nil || !reflect.DeepEqual(again, first) {
		t.Fatalf("replay after null attempt = %+v, %v, want %+v", again, err, first)
	}
	// Fresh request_id that saw invalid null args was NOT poisoned and now succeeds on valid args.
	freshRes, err := callDo(mailwire.Apply{
		ConnectorDoParams: wire.ConnectorDoParams{Contribution: id, Name: ToolSend, Args: argsA, RequestID: "req-fresh-bad"},
	})
	if err != nil || freshRes.Failed || sends.Load() != 2 {
		t.Fatalf("req-fresh-bad after prior null error = %+v, %v, sends=%d", freshRes, err, sends.Load())
	}

	// 8. mail_move end-to-end: FIRST actions.do with uncompacted whitespace + reordered keys matches
	// pending approval token cleanly; second call replays cache; changing action or token conflicts.
	uid, mreq := testMoveRequest(t, srv, "INBOX")
	realMoveArgs := json.RawMessage(fmt.Sprintf(`{"account_id":"acc_test","mailbox":"INBOX","uid":%d,"uid_validity":%d,"to":"archive"}`, uid, mreq.UIDValidity))
	descRaw, _ := json.Marshal(mailwire.Call{ConnectorCallParams: wire.ConnectorCallParams{Contribution: id, Name: ToolMove, Args: realMoveArgs}})
	descV, err := run(ctx, "actions.describe", descRaw)
	if err != nil {
		t.Fatalf("actions.describe mail_move: %v", err)
	}
	approval := descV.(mailwire.Approval)
	rawFirstMove := []byte(fmt.Sprintf(
		`{"contribution":"mail","name":"mail_move","request_id":"req-move-1","Token":%q,"args":{ "to" : "archive", "uid_validity" : %d, "uid" : %d, "mailbox" : "INBOX", "account_id" : "acc_test" }}`,
		approval.Token, mreq.UIDValidity, uid))
	moveFirst, err := callDoRaw(rawFirstMove)
	if err != nil || moveFirst.Failed || moveFirst.Text == "" {
		t.Fatalf("first mail_move with reformatted args = %+v, %v", moveFirst, err)
	}
	if moveBoxCount(t, srv, "Archive") != 1 {
		t.Fatalf("Archive count = %d, want 1", moveBoxCount(t, srv, "Archive"))
	}
	moveReplay, err := callDo(mailwire.Apply{
		ConnectorDoParams: wire.ConnectorDoParams{Contribution: id, Name: ToolMove, Args: realMoveArgs, RequestID: "req-move-1"},
		Token:             approval.Token,
	})
	if err != nil || !reflect.DeepEqual(moveReplay, moveFirst) {
		t.Fatalf("replayed mail_move = %+v, %v, want %+v", moveReplay, err, moveFirst)
	}
	_, err = callDo(mailwire.Apply{
		ConnectorDoParams: wire.ConnectorDoParams{Contribution: id, Name: ToolSend, Args: argsA, RequestID: "req-move-1"},
	})
	extErr = nil
	if !errors.As(err, &extErr) || extErr.Code != "conflict" {
		t.Fatalf("mail_move->mail_send replay err = %#v, want conflict", err)
	}
	_, err = callDo(mailwire.Apply{
		ConnectorDoParams: wire.ConnectorDoParams{Contribution: id, Name: ToolMove, Args: realMoveArgs, RequestID: "req-move-1"},
		Token:             approval.Token + "-other",
	})
	extErr = nil
	if !errors.As(err, &extErr) || extErr.Code != "conflict" {
		t.Fatalf("mail_move token change err = %#v, want conflict", err)
	}

	// 9. Concurrent in-flight conflict: while req-inflight-1 runs mail_send, a concurrent call
	// with the same request_id and different args must get conflict immediately without waiting or double-sending.
	var wg sync.WaitGroup
	defer wg.Wait()
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce, releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	s.sendMail = func(sendCtx context.Context, _ *MailAccount, _ string, _ []string, _ []byte) error {
		sends.Add(1)
		startOnce.Do(func() { close(started) })
		select {
		case <-release:
			return nil
		case <-sendCtx.Done():
			return sendCtx.Err()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	var primaryRes mailwire.Result
	var primaryErr error
	wg.Go(func() {
		primaryRes, primaryErr = callDo(mailwire.Apply{
			ConnectorDoParams: wire.ConnectorDoParams{
				Contribution: id,
				Name:         ToolSend,
				Args:         argsA,
				RequestID:    "req-inflight-1",
			},
		})
	})
	select {
	case <-started:
	case <-ctx.Done():
		releaseOnce.Do(func() { close(release) })
		wg.Wait()
		t.Fatalf("timed out waiting for in-flight send to start: %v (primary=%+v, err=%v)", ctx.Err(), primaryRes, primaryErr)
	}
	_, conflictErr := callDo(mailwire.Apply{
		ConnectorDoParams: wire.ConnectorDoParams{
			Contribution: id,
			Name:         ToolSend,
			Args:         argsDifferentRecipient,
			RequestID:    "req-inflight-1",
		},
	})
	releaseOnce.Do(func() { close(release) })
	wg.Wait()
	if primaryErr != nil || primaryRes.Failed {
		t.Fatalf("primary in-flight send = %+v, %v", primaryRes, primaryErr)
	}
	extErr = nil
	if !errors.As(conflictErr, &extErr) || extErr.Code != "conflict" {
		t.Fatalf("concurrent conflict err = %#v, want ext.Error code conflict", conflictErr)
	}
	if sends.Load() != 3 {
		t.Fatalf("total sends = %d, want 3", sends.Load())
	}
}

func TestWritesCacheBoundsEvictionAndPanicCleanup(t *testing.T) {
	var w writes[int]
	const total = 600
	for i := range total {
		id := fmt.Sprintf("req-%d", i)
		v, err := w.do(id, "mail_send", fmt.Sprintf("fp-%d", i), func() (int, error) { return i, nil })
		if err != nil || v != i {
			t.Fatalf("req-%d: got %d, %v", i, v, err)
		}
	}
	if len(w.requests) != 256 || len(w.finished) != 256 {
		t.Fatalf("cache size = requests:%d finished:%d, want 256, 256", len(w.requests), len(w.finished))
	}
	if cap(w.finished) > 512 {
		t.Fatalf("finished backing capacity grew unbounded: cap=%d", cap(w.finished))
	}
	// Oldest entry (req-0) was evicted; boundary entry (req-344) and newest (req-599) remain protected.
	if _, ok := w.requests["req-0"]; ok {
		t.Fatal("req-0 was not evicted")
	}
	if _, err := w.do("req-344", "mail_move", "fp-344", func() (int, error) { return -1, nil }); !errors.Is(err, ErrActionConflict) {
		t.Fatalf("boundary retained entry cross-action err = %v, want ErrActionConflict", err)
	}
	if _, err := w.do("req-599", "mail_send", "fp-other", func() (int, error) { return -1, nil }); !errors.Is(err, ErrActionConflict) {
		t.Fatalf("recent cross-param err = %v, want ErrActionConflict", err)
	}
	if v, err := w.do("req-599", "mail_send", "fp-599", func() (int, error) { return -1, nil }); err != nil || v != 599 {
		t.Fatalf("recent exact replay = %d, %v, want 599", v, err)
	}

	// A panicking run must NOT leak or permanently poison its request_id in w.requests.
	panicked := false
	func() {
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		_, _ = w.do("req-panic", "mail_send", "fp-panic", func() (int, error) {
			panic("boom")
		})
	}()
	if !panicked {
		t.Fatal("expected panic to propagate")
	}
	if _, ok := w.requests["req-panic"]; ok {
		t.Fatal("panicked request_id leaked in w.requests")
	}
	if v, err := w.do("req-panic", "mail_send", "fp-panic", func() (int, error) { return 42, nil }); err != nil || v != 42 {
		t.Fatalf("retry after panic = %d, %v, want 42", v, err)
	}
}
