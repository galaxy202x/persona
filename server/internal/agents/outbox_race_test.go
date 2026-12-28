package agents

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type hookSource struct {
	name      string
	sessions  []AgentSession

	onList    func(ctx context.Context)
	onPrepare func(ctx context.Context, clientID, text string) error
	onSend    func(ctx context.Context, key, clientID, text string) (json.RawMessage, error)
	onDelete  func(ctx context.Context, key, clientID string) error
}

func (h *hookSource) prepareSend(ctx context.Context, clientID, text string) error {
	if h.onPrepare != nil {
		return h.onPrepare(ctx, clientID, text)
	}
	return nil
}

func (h *hookSource) Name() string { return h.name }
func (h *hookSource) Status(context.Context) (Status, error) {
	return Status{Source: h.name, Enabled: true}, nil
}
func (h *hookSource) Sessions(ctx context.Context) ([]Session, error) {
	if h.onList != nil {
		h.onList(ctx)
	}
	out := make([]Session, 0, len(h.sessions))
	for _, s := range h.sessions {
		out = append(out, Wrap(h.name, s, ""))
	}
	return out, nil
}
func (h *hookSource) Search(context.Context, string) ([]SearchHit, error) { return nil, nil }
func (h *hookSource) Messages(context.Context, string, string, int) (*MessagePage, error) {
	return &MessagePage{}, nil
}
func (h *hookSource) Send(ctx context.Context, key, clientID, text string) (json.RawMessage, error) {
	if h.onSend != nil {
		return h.onSend(ctx, key, clientID, text)
	}
	return nil, nil
}
func (h *hookSource) DeleteMessage(ctx context.Context, key, clientID string) error {
	if h.onDelete != nil {
		return h.onDelete(ctx, key, clientID)
	}
	return nil
}
func (h *hookSource) MarkRead(context.Context, string) error { return nil }

func TestSendConcurrentConflictRejectedAtomically(t *testing.T) {
	FollowUps = nil
	ctx := context.Background()

	// Synchronize two concurrent Sends right inside Session() so both pass the fast-path outbox check before claiming.
	bothInSession := make(chan struct{})
	var listCount atomic.Int32
	var sendCalls atomic.Int32
	src := &hookSource{
		name: "hook",
		sessions: []AgentSession{
			{SessionKey: "s1", CanSend: true},
			{SessionKey: "s2", CanSend: true},
		},
		onList: func(context.Context) {
			if listCount.Add(1) == 2 {
				close(bothInSession)
			}
			<-bothInSession
		},
		onSend: func(context.Context, string, string, string) (json.RawMessage, error) {
			sendCalls.Add(1)
			return nil, nil
		},
	}

	// Disable list caching effect by ensuring both callers enter List concurrently (no prior warm cache).
	// Because Service.sessions coalesces concurrent List calls via inflight, use two distinct sources so both
	// callers block inside Session() concurrently while racing on the exact same clientID across sessions.
	src2 := &hookSource{
		name:     "hook2",
		sessions: []AgentSession{{SessionKey: "s2", CanSend: true}},
		onList: func(context.Context) {
			if listCount.Add(1) == 2 {
				close(bothInSession)
			}
			<-bothInSession
		},
		onSend: func(context.Context, string, string, string) (json.RawMessage, error) {
			sendCalls.Add(1)
			return nil, nil
		},
	}

	svc := NewService(nil, nil, nil, src, src2)
	cid := NewClientID()

	type outcome struct {
		res *SendResult
		err error
	}
	ch := make(chan outcome, 2)
	go func() {
		r, err := svc.Send(ctx, "hook:s1", cid, "payload-one", "app")
		ch <- outcome{r, err}
	}()
	go func() {
		r, err := svc.Send(ctx, "hook2:s2", cid, "payload-two", "app")
		ch <- outcome{r, err}
	}()

	o1, o2 := <-ch, <-ch
	var okCount, conflictCount int
	for _, o := range []outcome{o1, o2} {
		if o.err == nil {
			okCount++
		} else if HTTPStatus(o.err) == http.StatusConflict {
			conflictCount++
		} else {
			t.Fatalf("unexpected error: %v", o.err)
		}
	}
	if okCount != 1 || conflictCount != 1 {
		t.Fatalf("got ok=%d conflict=%d, want ok=1 conflict=1 (o1=%+v o2=%+v)", okCount, conflictCount, o1, o2)
	}
	if got := sendCalls.Load(); got != 1 {
		t.Fatalf("upstream Send called %d times for conflicting concurrent clientID, want 1", got)
	}
}

func TestSendConcurrentSameSessionDuplicateAndPayloadConflict(t *testing.T) {
	FollowUps = nil
	ctx := context.Background()

	t.Run("different payloads same session", func(t *testing.T) {
		bothPrepared := make(chan struct{})
		var prepCount atomic.Int32
		var sendCalls atomic.Int32
		src := &hookSource{
			name:     "hook",
			sessions: []AgentSession{{SessionKey: "s1", CanSend: true}},
			onPrepare: func(context.Context, string, string) error {
				if prepCount.Add(1) == 2 {
					close(bothPrepared)
				}
				<-bothPrepared
				return nil
			},
			onSend: func(context.Context, string, string, string) (json.RawMessage, error) {
				sendCalls.Add(1)
				return nil, nil
			},
		}
		svc := NewService(nil, nil, nil, src)
		cid := NewClientID()

		type outcome struct {
			res *SendResult
			err error
		}
		ch := make(chan outcome, 2)
		go func() {
			r, err := svc.Send(ctx, "hook:s1", cid, "first text", "app")
			ch <- outcome{r, err}
		}()
		go func() {
			r, err := svc.Send(ctx, "hook:s1", cid, "second text", "app")
			ch <- outcome{r, err}
		}()
		o1, o2 := <-ch, <-ch
		var okCount, conflictCount int
		for _, o := range []outcome{o1, o2} {
			if o.err == nil {
				okCount++
			} else if HTTPStatus(o.err) == http.StatusConflict {
				conflictCount++
			} else {
				t.Fatalf("unexpected error: %v", o.err)
			}
		}
		if okCount != 1 || conflictCount != 1 {
			t.Fatalf("got ok=%d conflict=%d, want 1/1 (o1=%+v o2=%+v)", okCount, conflictCount, o1, o2)
		}
		if got := sendCalls.Load(); got != 1 {
			t.Fatalf("upstream Send called %d times, want 1", got)
		}
	})

	t.Run("duplicate after sibling already sent", func(t *testing.T) {
		firstInPrepare := make(chan struct{})
		releaseFirst := make(chan struct{})
		var prepCount atomic.Int32
		var sendCalls atomic.Int32
		src := &hookSource{
			name:     "hook",
			sessions: []AgentSession{{SessionKey: "s1", CanSend: true}},
			onPrepare: func(context.Context, string, string) error {
				if prepCount.Add(1) == 1 {
					close(firstInPrepare)
					<-releaseFirst
				}
				return nil
			},
			onSend: func(context.Context, string, string, string) (json.RawMessage, error) {
				sendCalls.Add(1)
				return nil, nil
			},
		}
		svc := NewService(nil, nil, nil, src)
		cid := NewClientID()

		type outcome struct {
			res *SendResult
			err error
		}
		ch1 := make(chan outcome, 1)
		go func() {
			r, err := svc.Send(ctx, "hook:s1", cid, "same text", "app")
			ch1 <- outcome{r, err}
		}()
		<-firstInPrepare

		res2, err2 := svc.Send(ctx, "hook:s1", cid, "same text", "app")
		if err2 != nil || res2.Duplicate || res2.Entry.Status != OutSent {
			t.Fatalf("call 2: res=%+v err=%v", res2, err2)
		}

		close(releaseFirst)
		o1 := <-ch1
		if o1.err != nil || o1.res == nil || !o1.res.Duplicate || o1.res.Entry.Status != OutSent {
			t.Fatalf("call 1 after sibling sent: res=%+v err=%v", o1.res, o1.err)
		}
		if got := sendCalls.Load(); got != 1 {
			t.Fatalf("upstream Send called %d times, want 1", got)
		}
	})
}

func TestSendLateFailureDoesNotRegressSentOrNewerAttempt(t *testing.T) {
	FollowUps = nil
	ctx := context.Background()

	attempt1Started := make(chan struct{})
	releaseAttempt1 := make(chan struct{})
	var callNum atomic.Int32
	src := &hookSource{
		name:     "hook",
		sessions: []AgentSession{{SessionKey: "s1", CanSend: true}},
		onSend: func(context.Context, string, string, string) (json.RawMessage, error) {
			n := callNum.Add(1)
			if n == 1 {
				close(attempt1Started)
				<-releaseAttempt1
				return nil, errors.New("attempt 1 timed out")
			}
			return json.RawMessage(`{"ok":true}`), nil
		},
	}

	svc := NewService(nil, nil, nil, src)
	cid := NewClientID()

	attempt1Done := make(chan error, 1)
	go func() {
		_, err := svc.Send(ctx, "hook:s1", cid, "hello", "app")
		attempt1Done <- err
	}()

	<-attempt1Started

	// Client retries with the same clientID while attempt 1 is still stuck; attempt 2 succeeds.
	res2, err := svc.Send(ctx, "hook:s1", cid, "hello", "app")
	if err != nil || res2.Duplicate || res2.Entry.Status != OutSent || res2.Entry.Attempts != 2 {
		t.Fatalf("attempt 2: res=%+v err=%v", res2, err)
	}

	// Now stalled attempt 1 fails.
	close(releaseAttempt1)
	if err := <-attempt1Done; err == nil {
		t.Fatal("expected attempt 1 to return its upstream error")
	}

	rows := svc.Outbox(ctx, "hook:s1", 0)
	if len(rows) != 1 {
		t.Fatalf("outbox len=%d, want 1", len(rows))
	}
	if rows[0].Status != OutSent || rows[0].Attempts != 2 || rows[0].Error != "" {
		t.Fatalf("late failure regressed outbox row: %+v", rows[0])
	}

	// A subsequent retry must be answered as a duplicate without sending again.
	res3, err := svc.Send(ctx, "hook:s1", cid, "hello", "app")
	if err != nil || !res3.Duplicate || res3.Entry.Status != OutSent {
		t.Fatalf("post-recovery retry: res=%+v err=%v", res3, err)
	}
	if got := callNum.Load(); got != 2 {
		t.Fatalf("source called %d times, want 2 (no resend after OutSent)", got)
	}
}

func TestSendLateFailureDoesNotOverwriteNewerInFlightAttempt(t *testing.T) {
	FollowUps = nil
	ctx := context.Background()

	attempt1Started := make(chan struct{})
	releaseAttempt1 := make(chan struct{})
	attempt2Started := make(chan struct{})
	releaseAttempt2 := make(chan struct{})
	var callNum atomic.Int32
	src := &hookSource{
		name:     "hook",
		sessions: []AgentSession{{SessionKey: "s1", CanSend: true}},
		onSend: func(context.Context, string, string, string) (json.RawMessage, error) {
			switch callNum.Add(1) {
			case 1:
				close(attempt1Started)
				<-releaseAttempt1
				return nil, errors.New("attempt 1 timeout")
			default:
				close(attempt2Started)
				<-releaseAttempt2
				return nil, nil
			}
		},
	}

	svc := NewService(nil, nil, nil, src)
	cid := NewClientID()

	err1Ch := make(chan error, 1)
	go func() {
		_, err := svc.Send(ctx, "hook:s1", cid, "hello", "app")
		err1Ch <- err
	}()
	<-attempt1Started

	var res2 *SendResult
	var err2 error
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		res2, err2 = svc.Send(ctx, "hook:s1", cid, "hello", "app")
	}()
	<-attempt2Started

	// Attempt 1 fails while attempt 2 is still in flight.
	close(releaseAttempt1)
	if err := <-err1Ch; err == nil {
		t.Fatal("expected attempt 1 error")
	}

	rows := svc.Outbox(ctx, "hook:s1", 0)
	if len(rows) != 1 || rows[0].Status != OutSending || rows[0].Attempts != 2 {
		t.Fatalf("attempt 1 failure clobbered in-flight attempt 2: %+v", rows)
	}

	close(releaseAttempt2)
	<-done2
	if err2 != nil || res2 == nil || res2.Entry.Status != OutSent || res2.Entry.Attempts != 2 {
		t.Fatalf("attempt 2 outcome: res=%+v err=%v", res2, err2)
	}
}

func TestSendLateCompletionDoesNotOverwriteDeleted(t *testing.T) {
	FollowUps = nil
	ctx := context.Background()

	for _, sendErr := range []error{nil, errors.New("late failure")} {
		name := "success"
		if sendErr != nil {
			name = "failure"
		}
		t.Run(name, func(t *testing.T) {
			sendStarted := make(chan struct{})
			releaseSend := make(chan struct{})
			src := &hookSource{
				name:     "hook",
				sessions: []AgentSession{{SessionKey: "s1", CanSend: true}},
				onSend: func(context.Context, string, string, string) (json.RawMessage, error) {
					close(sendStarted)
					<-releaseSend
					return nil, sendErr
				},
			}
			svc := NewService(nil, nil, nil, src)
			cid := NewClientID()

			done := make(chan error, 1)
			go func() {
				_, err := svc.Send(ctx, "hook:s1", cid, "hello", "app")
				done <- err
			}()

			<-sendStarted
			if err := svc.DeleteMessage(ctx, "hook:s1", cid); err != nil {
				t.Fatalf("DeleteMessage: %v", err)
			}
			close(releaseSend)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for Send")
			}

			rows := svc.Outbox(ctx, "hook:s1", 0)
			if len(rows) != 1 || rows[0].Status != OutDeleted {
				t.Fatalf("late Send completion overwrote OutDeleted: %+v", rows)
			}
			res, err := svc.Send(ctx, "hook:s1", cid, "hello", "app")
			if err != nil || !res.Duplicate || res.Entry.Status != OutDeleted {
				t.Fatalf("retry after delete: res=%+v err=%v", res, err)
			}
		})
	}
}

func TestOutboxStateMachineInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		o := &outbox{}
		cid := NewClientID()
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

		sessions := []string{"s:a", "s:b"}
		payloads := []string{"alpha", "beta"}

		var (
			boundSession string
			boundSum     string
			inFlight     []OutboxEntry
			maxAttempts  int
			wasSent      bool
			wasDeleted   bool
		)

		steps := rapid.IntRange(1, 30).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			now = now.Add(time.Second)
			op := rapid.IntRange(0, 3).Draw(rt, "op")
			switch op {
			case 0: // beginSend (matching or conflicting session/payload)
				sess := rapid.SampledFrom(sessions).Draw(rt, "sess")
				text := rapid.SampledFrom(payloads).Draw(rt, "text")
				sum := textSHA256(text)
				e, dup, conflict, perr := o.beginSend(ctx, sess, cid, text, sum, "app", now)
				if perr != nil {
					rt.Fatalf("unexpected persistErr: %v", perr)
				}
				if boundSession == "" {
					if conflict != nil || dup {
						rt.Fatalf("first claim failed: dup=%v conflict=%v", dup, conflict)
					}
					boundSession = sess
					boundSum = sum
					maxAttempts = e.Attempts
					inFlight = append(inFlight, e)
				} else if sess != boundSession || sum != boundSum {
					if conflict == nil || HTTPStatus(conflict) != http.StatusConflict {
						rt.Fatalf("conflicting claim (%s,%s) against (%s,%s) was not rejected with 409: dup=%v err=%v",
							sess, sum, boundSession, boundSum, dup, conflict)
					}
				} else if wasSent || wasDeleted {
					if !dup || conflict != nil {
						rt.Fatalf("matching claim after terminal state (sent=%v deleted=%v) was not duplicate: dup=%v conflict=%v",
							wasSent, wasDeleted, dup, conflict)
					}
				} else {
					if dup || conflict != nil {
						rt.Fatalf("matching retry while non-terminal failed: dup=%v conflict=%v", dup, conflict)
					}
					if e.Attempts <= maxAttempts {
						rt.Fatalf("attempts did not strictly increase: got %d, prev max %d", e.Attempts, maxAttempts)
					}
					maxAttempts = e.Attempts
					inFlight = append(inFlight, e)
				}
			case 1, 2: // finishSend (out-of-order completion of any started attempt)
				if len(inFlight) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(inFlight)-1).Draw(rt, "attemptIdx")
				attempt := inFlight[idx]
				inFlight = append(inFlight[:idx], inFlight[idx+1:]...)

				var sendErr error
				if op == 2 {
					sendErr = errors.New("upstream error")
				}
				before, _ := o.get(ctx, cid)
				_, perr := o.finishSend(ctx, attempt, sendErr, now)
				if perr != nil {
					rt.Fatalf("unexpected finishSend persistErr: %v", perr)
				}
				after, ok := o.get(ctx, cid)
				if !ok {
					rt.Fatal("row disappeared after finishSend")
				}
				if after.Attempts < before.Attempts || after.Attempts < maxAttempts {
					rt.Fatalf("attempts regressed: before=%d after=%d max=%d", before.Attempts, after.Attempts, maxAttempts)
				}
				if wasDeleted && after.Status != OutDeleted {
					rt.Fatalf("OutDeleted regressed to %s", after.Status)
				}
				if wasSent && !wasDeleted && after.Status != OutSent {
					rt.Fatalf("OutSent regressed to %s", after.Status)
				}
				if sendErr != nil && attempt.Attempts < before.Attempts && before.Status == OutSending && after.Status != OutSending {
					rt.Fatalf("stale attempt %d failure clobbered newer in-flight attempt %d: status=%s",
						attempt.Attempts, before.Attempts, after.Status)
				}
				if sendErr == nil && !wasDeleted {
					wasSent = true
					if after.Status != OutSent {
						rt.Fatalf("successful send left non-deleted row in status %s", after.Status)
					}
				}
			case 3: // markDeleted
				sess := rapid.SampledFrom(sessions).Draw(rt, "delSess")
				if err := o.markDeleted(ctx, sess, cid, now); err != nil {
					rt.Fatalf("markDeleted error: %v", err)
				}
				if boundSession != "" && sess == boundSession {
					wasDeleted = true
				}
			}

			// Global invariants after every step.
			if cur, ok := o.get(ctx, cid); ok {
				if cur.SessionID != boundSession || cur.TextSHA256 != boundSum {
					rt.Fatalf("row binding mutated: got (%s,%s), want (%s,%s)", cur.SessionID, cur.TextSHA256, boundSession, boundSum)
				}
				if cur.Attempts != maxAttempts {
					rt.Fatalf("row attempts=%d, want %d", cur.Attempts, maxAttempts)
				}
				if wasDeleted && cur.Status != OutDeleted {
					rt.Fatalf("row status=%s after delete", cur.Status)
				}
				if wasSent && !wasDeleted && cur.Status != OutSent {
					rt.Fatalf("row status=%s after sent", cur.Status)
				}
			}
		}
	})
}
