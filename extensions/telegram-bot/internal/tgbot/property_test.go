package tgbot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestConcurrencyStalePairLockoutDoesNotClearNewPair verifies that a slow pollPair
// locking out on an older pendingPair never clears a newer pairing session.
func TestConcurrencyStalePairLockoutDoesNotClearNewPair(t *testing.T) {
	pollEntered := make(chan struct{}, 1)
	releasePoll := make(chan struct{})
	var getUpdatesCount atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: User{ID: 999, IsBot: true, Username: "test_bot"}})
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			n := getUpdatesCount.Add(1)
			// Call 1: drain for pair 1; Call 2: poll for pair 1 (blocks and returns 5 wrong codes); Call 3+: drain for pair 2.
			if n == 2 {
				select {
				case pollEntered <- struct{}{}:
				default:
				}
				<-releasePoll
				wrong := make([]Update, pairMaxWrong)
				for i := range pairMaxWrong {
					wrong[i] = Update{
						UpdateID: int64(i + 1),
						Message:  &Message{MessageID: int64(i + 1), Chat: Chat{ID: 55, Type: "private"}, From: &User{ID: 55}, Text: "999999"},
					}
				}
				writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: wrong})
				return
			}
			writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: []Update{}})
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: msgIDResult{MessageID: 1}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	bot := New(Options{BaseURL: srv.URL, Lang: "en"}, &memSecrets{})
	if _, err := bot.LoginStep(t.Context(), stepToken, map[string]string{"token": validTestToken}); err != nil {
		t.Fatal(err)
	}

	oldPollDone := make(chan struct{})
	go func() {
		defer close(oldPollDone)
		_, _ = bot.LoginStep(t.Context(), stepPair, nil)
	}()

	select {
	case <-pollEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("first pollPair did not start")
	}

	// Start a brand-new pairing attempt while old pollPair is still blocked.
	newPrompt, err := bot.LoginStep(t.Context(), stepToken, map[string]string{"token": validTestToken})
	if err != nil || newPrompt.Step != stepPair {
		t.Fatalf("second submitToken failed: %+v %v", newPrompt, err)
	}
	bot.mu.Lock()
	secondPair := bot.pair
	bot.mu.Unlock()

	close(releasePoll)
	<-oldPollDone

	bot.mu.Lock()
	curPair := bot.pair
	bot.mu.Unlock()
	if curPair != secondPair || curPair == nil {
		t.Fatal("stale pollPair lockout wiped out newer pendingPair")
	}
}

// TestSentRefsBoundedSeededProperty is a bounded seeded property test verifying
// deduplication, eviction safety, re-keying serialization, cancellation, and panic
// recovery invariants on sentRefs, with anti-vacuity assertions.
func TestSentRefsBoundedSeededProperty(t *testing.T) {
	const (
		seed        = 20261227
		waves       = 40
		evictTarget = doneMost + 20
	)
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))

	var r sentRefs
	var (
		dedupHits       atomic.Int64
		failRetryHits   atomic.Int64
		rekeyHits       atomic.Int64
		cancelHits      atomic.Int64
		evictionCount   atomic.Int64
		panicRecoveries atomic.Int64
	)

	// Phase 1: Seeded concurrent waves over shared refs with same-key dedup,
	// fail-then-retry, re-keying, waiter cancellation, and panic recovery.
	for w := range waves {
		ref := fmt.Sprintf("wave-%d", w%10)
		mode := rng.IntN(5)

		switch mode {
		case 0: // Concurrent same-key wave: send() must execute at most once.
			key := fmt.Sprintf("same-%d", w)
			wantID := fmt.Sprintf("msg-%d", w)
			var execs atomic.Int32
			gate := make(chan struct{})
			entered := make(chan struct{}, 1)

			const waiters = 4
			results := make(chan wire.ChannelSendResult, waiters)
			errs := make(chan error, waiters)
			var wg sync.WaitGroup
			for range waiters {
				wg.Add(1)
				go func() {
					defer wg.Done()
					res, err := r.do(t.Context(), ref, key, func() (wire.ChannelSendResult, error) {
						execs.Add(1)
						select {
						case entered <- struct{}{}:
						default:
						}
						<-gate
						return wire.ChannelSendResult{MessageID: wantID}, nil
					})
					results <- res
					errs <- err
				}()
			}
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatalf("wave %d: primary send did not enter", w)
			}
			close(gate)
			wg.Wait()
			close(results)
			close(errs)

			if got := execs.Load(); got != 1 {
				t.Fatalf("wave %d: same-key concurrent send executed %d times, want 1", w, got)
			}
			for err := range errs {
				if err != nil {
					t.Fatalf("wave %d: unexpected error %v", w, err)
				}
			}
			for res := range results {
				if res.MessageID != wantID {
					t.Fatalf("wave %d: got MessageID %q, want %q", w, res.MessageID, wantID)
				}
			}
			dedupHits.Add(waiters - 1)

		case 1: // Fail then retry with same key: must execute again and succeed.
			key := fmt.Sprintf("retry-%d", w)
			_, err := r.do(t.Context(), ref, key, func() (wire.ChannelSendResult, error) {
				return wire.ChannelSendResult{}, errors.New("transient failure")
			})
			if err == nil {
				t.Fatalf("wave %d: expected failure", w)
			}
			wantID := fmt.Sprintf("retry-ok-%d", w)
			res, err := r.do(t.Context(), ref, key, func() (wire.ChannelSendResult, error) {
				return wire.ChannelSendResult{MessageID: wantID}, nil
			})
			if err != nil || res.MessageID != wantID {
				t.Fatalf("wave %d: retry failed: res=%+v err=%v", w, res, err)
			}
			failRetryHits.Add(1)

		case 2: // Re-key on same ref: second key must never receive first key's result.
			keyA := fmt.Sprintf("rekey-a-%d", w)
			keyB := fmt.Sprintf("rekey-b-%d", w)
			resA, err := r.do(t.Context(), ref, keyA, func() (wire.ChannelSendResult, error) {
				return wire.ChannelSendResult{MessageID: "id-A"}, nil
			})
			if err != nil || resA.MessageID != "id-A" {
				t.Fatalf("wave %d: keyA failed: %+v %v", w, resA, err)
			}
			resB, err := r.do(t.Context(), ref, keyB, func() (wire.ChannelSendResult, error) {
				return wire.ChannelSendResult{MessageID: "id-B"}, nil
			})
			if err != nil || resB.MessageID != "id-B" {
				t.Fatalf("wave %d: keyB got stale result %+v err=%v", w, resB, err)
			}
			rekeyHits.Add(1)

		case 3: // Waiter cancellation while primary is in-flight.
			key := fmt.Sprintf("cancel-%d", w)
			entered := make(chan struct{}, 1)
			release := make(chan struct{})
			primaryDone := make(chan error, 1)
			waiterQueued := make(chan struct{}, 1)

			r.mu.Lock()
			r.waiting = func(string) {
				select {
				case waiterQueued <- struct{}{}:
				default:
				}
			}
			r.mu.Unlock()

			go func() {
				_, err := r.do(t.Context(), ref, key, func() (wire.ChannelSendResult, error) {
					select {
					case entered <- struct{}{}:
					default:
					}
					<-release
					return wire.ChannelSendResult{MessageID: "primary-ok"}, nil
				})
				primaryDone <- err
			}()
			<-entered

			waitCtx, waitCancel := context.WithCancel(t.Context())
			waitErr := make(chan error, 1)
			go func() {
				_, err := r.do(waitCtx, ref, key, func() (wire.ChannelSendResult, error) {
					return wire.ChannelSendResult{MessageID: "should-not-run"}, nil
				})
				waitErr <- err
			}()
			<-waiterQueued
			waitCancel()
			if err := <-waitErr; !errors.Is(err, errStillSending) {
				close(release)
				<-primaryDone
				t.Fatalf("wave %d: canceled waiter returned %v, want errStillSending", w, err)
			}
			cancelHits.Add(1)
			close(release)
			if err := <-primaryDone; err != nil {
				t.Fatalf("wave %d: primary failed: %v", w, err)
			}
			r.mu.Lock()
			r.waiting = nil
			r.mu.Unlock()

		case 4: // Panic recovery does not wedge ref.
			key := fmt.Sprintf("panic-%d", w)
			func() {
				defer func() {
					if recover() != nil {
						panicRecoveries.Add(1)
					}
				}()
				_, _ = r.do(t.Context(), ref, key, func() (wire.ChannelSendResult, error) {
					panic("synthetic send panic")
				})
			}()
			res, err := r.do(t.Context(), ref, key, func() (wire.ChannelSendResult, error) {
				return wire.ChannelSendResult{MessageID: "recovered"}, nil
			})
			if err != nil || res.MessageID != "recovered" {
				t.Fatalf("wave %d: post-panic retry failed: %+v %v", w, res, err)
			}
		}
	}

	// Phase 2: Eviction pressure beyond doneMost verifying bounded order and unique entries.
	for i := range evictTarget {
		ref := fmt.Sprintf("evict-%d", i)
		key := fmt.Sprintf("ek-%d", i)
		want := fmt.Sprintf("em-%d", i)
		res, err := r.do(t.Context(), ref, key, func() (wire.ChannelSendResult, error) {
			return wire.ChannelSendResult{MessageID: want}, nil
		})
		if err != nil || res.MessageID != want {
			t.Fatalf("evict %d failed: %+v %v", i, res, err)
		}
		evictionCount.Add(1)
	}

	// Structural invariants on sentRefs.
	r.mu.Lock()
	orderLen := len(r.order)
	sentLen := len(r.sent)
	seenOrder := make(map[string]struct{}, orderLen)
	for _, ref := range r.order {
		if _, dup := seenOrder[ref]; dup {
			r.mu.Unlock()
			t.Fatalf("duplicate ref %q in sentRefs.order", ref)
		}
		seenOrder[ref] = struct{}{}
	}
	for ref, e := range r.sent {
		select {
		case <-e.done:
		default:
			r.mu.Unlock()
			t.Fatalf("ref %q still has unclosed done channel at rest", ref)
		}
		if e.err != nil {
			r.mu.Unlock()
			t.Fatalf("failed entry %q leaked in sentRefs.sent: %v", ref, e.err)
		}
	}
	r.mu.Unlock()

	if orderLen > doneMost || sentLen > doneMost {
		t.Fatalf("sentRefs exceeded cap %d: order=%d sent=%d", doneMost, orderLen, sentLen)
	}

	// Anti-vacuity assertions: every state transition class must have executed.
	if dedupHits.Load() == 0 {
		t.Fatal("vacuous property test: zero dedup hits")
	}
	if failRetryHits.Load() == 0 {
		t.Fatal("vacuous property test: zero fail-retry hits")
	}
	if rekeyHits.Load() == 0 {
		t.Fatal("vacuous property test: zero re-key hits")
	}
	if cancelHits.Load() == 0 {
		t.Fatal("vacuous property test: zero waiter cancellation hits")
	}
	if panicRecoveries.Load() == 0 {
		t.Fatal("vacuous property test: zero panic recoveries")
	}
	if evictionCount.Load() <= doneMost {
		t.Fatalf("vacuous property test: evictionCount=%d did not exceed doneMost=%d", evictionCount.Load(), doneMost)
	}
}

// TestBotLifecycleAndSessionIsolationSeededProperty exercises concurrent Run polling,
// pairing/re-pairing across two owners, Logout, channel.send, Typing, and Status
// under a bounded deterministic seed, verifying owner isolation, zero secret leakage,
// and clean shutdown draining with anti-vacuity assertions.
func TestBotLifecycleAndSessionIsolationSeededProperty(t *testing.T) {
	const (
		seed        = 20261228
		ownerA      = int64(701)
		ownerB      = int64(702)
		strangerID  = int64(999)
		groupChatID = int64(-100)
	)
	rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))

	var (
		srvMu        sync.Mutex
		nextUpdateID int64 = 1
		queued       []Update
		activeCode   string
		pairOwner    int64 = ownerA
		strangerSent atomic.Int64
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: User{ID: 900, IsBot: true, Username: "prop_bot"}})
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			var req getUpdatesBody
			_ = json.Unmarshal(body, &req)
			srvMu.Lock()
			if req.Offset == -1 {
				srvMu.Unlock()
				writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: []Update{}})
				return
			}
			var out []Update
			if activeCode != "" {
				uid := nextUpdateID
				nextUpdateID++
				out = append(out, Update{
					UpdateID: uid,
					Message: &Message{
						MessageID: uid,
						Chat:      Chat{ID: pairOwner, Type: "private"},
						From:      &User{ID: pairOwner, FirstName: fmt.Sprintf("Owner%d", pairOwner)},
						Text:      activeCode,
					},
				})
				activeCode = ""
			} else if len(queued) > 0 {
				for _, u := range queued {
					if u.UpdateID >= req.Offset {
						out = append(out, u)
					}
				}
				queued = nil
			}
			srvMu.Unlock()
			writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: out})
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: msgIDResult{MessageID: 501}})
		case strings.HasSuffix(r.URL.Path, "/sendChatAction"):
			writeJSONResp(w, http.StatusOK, apiRespEnvelope{OK: true, Result: true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var (
		ownerDeliveries atomic.Int64
		firstDelivered  = make(chan struct{}, 1)
		violationMu     sync.Mutex
		violations      []string
	)
	recordViolation := func(msg string) {
		violationMu.Lock()
		violations = append(violations, msg)
		violationMu.Unlock()
	}

	hub := &hookHub{
		onReceive: func(_ context.Context, m wire.ChannelMessage) error {
			if m.Owner == nil || !*m.Owner || m.ChatKind != "direct" {
				recordViolation(fmt.Sprintf("non-owner or non-direct message reached hub: %+v", m))
				return nil
			}
			if m.ChatID != strconv.FormatInt(ownerA, 10) && m.ChatID != strconv.FormatInt(ownerB, 10) {
				recordViolation(fmt.Sprintf("stranger/group chat %q reached hub", m.ChatID))
				return nil
			}
			ownerDeliveries.Add(1)
			select {
			case firstDelivered <- struct{}{}:
			default:
			}
			return nil
		},
	}

	sec := &monotonicSecrets{onViolation: recordViolation}
	bot := New(Options{Hub: hub, BaseURL: srv.URL, Lang: "en"}, sec)
	p := &program{bot: bot}

	runCtx, stopRun := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		bot.Run(runCtx)
	}()

	var (
		pairSuccesses   atomic.Int64
		logoutCount     atomic.Int64
		sendSuccesses   atomic.Int64
		cannotSendCount atomic.Int64
		typingStarts    atomic.Int64
		typingStops     atomic.Int64
		statusReads     atomic.Int64
		canceledTypings atomic.Int64
	)

	enqueueMixedUpdates := func(owner int64) {
		srvMu.Lock()
		defer srvMu.Unlock()
		uid1 := nextUpdateID
		nextUpdateID++
		uid2 := nextUpdateID
		nextUpdateID++
		uid3 := nextUpdateID
		nextUpdateID++
		queued = append(queued,
			Update{UpdateID: uid1, Message: &Message{MessageID: uid1, Chat: Chat{ID: strangerID, Type: "private"}, From: &User{ID: strangerID}, Text: "stranger"}},
			Update{UpdateID: uid2, Message: &Message{MessageID: uid2, Chat: Chat{ID: groupChatID, Type: "group"}, From: &User{ID: owner}, Text: "group"}},
			Update{UpdateID: uid3, Message: &Message{MessageID: uid3, Chat: Chat{ID: owner, Type: "private"}, From: &User{ID: owner}, Text: fmt.Sprintf("hello-%d", uid3)}},
		)
		strangerSent.Add(1)
	}

	// Drive deterministic seeded schedule with concurrent observer/sender goroutines.
	const steps = 40
	var bgWG sync.WaitGroup
	bgStop := make(chan struct{})
	for w := range 3 {
		bgWG.Add(1)
		go func(workerID int) {
			defer bgWG.Done()
			for step := range 25 {
				select {
				case <-bgStop:
					return
				default:
				}
				switch (workerID + step) % 4 {
				case 0:
					st := bot.Status(t.Context())
					if strings.Contains(st.Error, validTestToken) {
						recordViolation("bot token leaked into Status.Error: " + st.Error)
					}
					statusReads.Add(1)
				case 1:
					raw, _ := json.Marshal(wire.ChannelSendParams{
						Contribution: ID,
						Ref:          fmt.Sprintf("bg-%d-%d", workerID, step),
						Text:         "ping",
						Kind:         wire.ChannelSendKindNote,
					})
					_, err := p.channel(t.Context(), "send", raw)
					if err == nil {
						sendSuccesses.Add(1)
					} else {
						var xe *ext.Error
						if errors.As(err, &xe) && xe.Code == wire.ChannelErrorCodeCannotSend {
							cannotSendCount.Add(1)
						}
						if strings.Contains(err.Error(), validTestToken) {
							recordViolation("bot token leaked into send error: " + err.Error())
						}
					}
				case 2:
					if err := bot.Typing(t.Context(), true); err == nil {
						typingStarts.Add(1)
					}
					_ = bot.Typing(t.Context(), false)
					typingStops.Add(1)
				case 3:
					cctx, ccancel := context.WithCancel(t.Context())
					ccancel()
					if err := bot.Typing(cctx, true); errors.Is(err, context.Canceled) {
						canceledTypings.Add(1)
					}
				}
			}
		}(w)
	}

	for i := range steps {
		switch rng.IntN(4) {
		case 0, 1: // Pair or re-pair to Owner A or Owner B, then enqueue mixed updates.
			target := ownerA
			if i%2 == 1 {
				target = ownerB
			}
			pr, err := bot.LoginStep(t.Context(), stepToken, map[string]string{"token": validTestToken})
			if err != nil || pr.Step != stepPair {
				t.Fatalf("step %d submitToken failed: %+v %v", i, pr, err)
			}
			srvMu.Lock()
			pairOwner = target
			activeCode = pr.UserCode
			srvMu.Unlock()
			donePrompt, err := bot.LoginStep(t.Context(), stepPair, nil)
			if err != nil {
				t.Fatalf("step %d pollPair error: %v", i, err)
			}
			if donePrompt.Done {
				pairSuccesses.Add(1)
				enqueueMixedUpdates(target)
				bot.kick()
			}
		case 2: // Logout.
			if err := bot.Logout(t.Context()); err != nil {
				t.Fatalf("step %d Logout error: %v", i, err)
			}
			logoutCount.Add(1)
		case 3: // Explicit send attempt (exercises both bound success and unbound cannot_send).
			raw, _ := json.Marshal(wire.ChannelSendParams{
				Contribution: ID,
				Ref:          fmt.Sprintf("main-%d", i),
				Text:         "hello",
				Kind:         wire.ChannelSendKindNote,
			})
			_, err := p.channel(t.Context(), "send", raw)
			if err == nil {
				sendSuccesses.Add(1)
			} else {
				var xe *ext.Error
				if errors.As(err, &xe) && xe.Code == wire.ChannelErrorCodeCannotSend {
					cannotSendCount.Add(1)
				}
			}
		}
	}

	// Ensure at least one final bound delivery is observed deterministically before final Logout.
	pr, err := bot.LoginStep(t.Context(), stepToken, map[string]string{"token": validTestToken})
	if err != nil || pr.Step != stepPair {
		t.Fatalf("final submitToken failed: %+v %v", pr, err)
	}
	srvMu.Lock()
	pairOwner = ownerA
	activeCode = pr.UserCode
	srvMu.Unlock()
	donePrompt, err := bot.LoginStep(t.Context(), stepPair, nil)
	if err != nil || !donePrompt.Done {
		t.Fatalf("final pollPair failed: %+v %v", donePrompt, err)
	}
	pairSuccesses.Add(1)
	enqueueMixedUpdates(ownerA)
	bot.kick()

	select {
	case <-firstDelivered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for at least one owner delivery")
	}

	close(bgStop)
	bgWG.Wait()

	// Final Logout + Run shutdown drain invariant.
	if err := bot.Logout(t.Context()); err != nil {
		t.Fatal(err)
	}
	logoutCount.Add(1)
	stopRun()
	<-runDone

	bot.mu.Lock()
	leakedTyping := bot.typing
	leakedPoll := bot.pollCancel
	finalCreds := bot.st.Creds
	bot.mu.Unlock()
	if leakedTyping != nil {
		t.Fatal("typingLoop leaked after Run shutdown")
	}
	if leakedPoll != nil {
		t.Fatal("pollCancel leaked after Run shutdown")
	}
	if finalCreds != nil {
		t.Fatal("credentials remained after final Logout")
	}
	if raw, _ := sec.Load(t.Context()); len(raw) != 0 {
		t.Fatalf("secret store not empty after final Logout: %s", string(raw))
	}
	if st := bot.Status(t.Context()); st.State != wire.ConnectorStateNotSignedIn {
		t.Fatalf("expected NotSignedIn after final Logout, got %+v", st)
	}

	violationMu.Lock()
	foundViolations := append([]string(nil), violations...)
	violationMu.Unlock()
	if len(foundViolations) > 0 {
		t.Fatalf("property violations: %v", foundViolations)
	}

	// Anti-vacuity assertions.
	if pairSuccesses.Load() == 0 || logoutCount.Load() == 0 {
		t.Fatalf("vacuous lifecycle: pairs=%d logouts=%d", pairSuccesses.Load(), logoutCount.Load())
	}
	if ownerDeliveries.Load() == 0 || strangerSent.Load() == 0 || sec.offsetAdvances.Load() == 0 {
		t.Fatalf("vacuous message routing: ownerDeliveries=%d strangerBatches=%d offsetAdvances=%d",
			ownerDeliveries.Load(), strangerSent.Load(), sec.offsetAdvances.Load())
	}
	if sendSuccesses.Load() == 0 || cannotSendCount.Load() == 0 {
		t.Fatalf("vacuous send outcomes: successes=%d cannotSend=%d", sendSuccesses.Load(), cannotSendCount.Load())
	}
	if typingStarts.Load() == 0 || typingStops.Load() == 0 || canceledTypings.Load() == 0 || statusReads.Load() == 0 {
		t.Fatalf("vacuous typing/status coverage: starts=%d stops=%d canceled=%d status=%d",
			typingStarts.Load(), typingStops.Load(), canceledTypings.Load(), statusReads.Load())
	}
}

// TestSecurityPathFilenameAndButtonsSeededProperty is a bounded seeded property test
// over download path validation, filename sanitization, and button callback encoding,
// with anti-vacuity assertions.
func TestSecurityPathFilenameAndButtonsSeededProperty(t *testing.T) {
	const (
		seed       = 20261229
		iterations = 200
	)
	rng := rand.New(rand.NewPCG(seed, seed^0x2545f4914f6cdd1d))

	pathTokens := []string{
		"photos", "docs", "file_1.jpg", "my file.png", "a-b_c.txt",
		"..", ".", "%2e%2e", "%2E%2E", ".%2e", "%2f", "%5c", "%3f", "%23", "%0a", "%00", "%ZZ",
		"x?y=1", "x#frag", `a\b`, "a\nb", "", " ",
	}
	var pathAccepted, pathRejected int
	for range iterations {
		segCount := 1 + rng.IntN(4)
		segs := make([]string, segCount)
		for j := range segCount {
			segs[j] = pathTokens[rng.IntN(len(pathTokens))]
		}
		candidate := strings.Join(segs, "/")
		if rng.IntN(5) == 0 {
			candidate = "/" + candidate
		}
		escaped, ok := cleanTelegramFilePath(candidate)
		if !ok {
			pathRejected++
			continue
		}
		pathAccepted++
		u, err := url.Parse(DefaultBaseURL + "/file/bot" + validTestToken + "/" + escaped)
		if err != nil {
			t.Fatalf("accepted path %q produced unparseable URL: %v", candidate, err)
		}
		prefix := "/file/bot" + validTestToken + "/"
		if !strings.HasPrefix(u.Path, prefix) || u.RawQuery != "" || u.Fragment != "" {
			t.Fatalf("accepted path %q escaped prefix or injected query/fragment: %s", candidate, u.String())
		}
		rel := strings.TrimPrefix(u.Path, prefix)
		for _, seg := range strings.Split(rel, "/") {
			if seg == "" || seg == "." || seg == ".." {
				t.Fatalf("accepted path %q contained unsafe segment %q in %q", candidate, seg, u.Path)
			}
			for _, r := range seg {
				if r < 0x20 || r == 0x7f || r == '\\' || r == '?' || r == '#' {
					t.Fatalf("accepted path %q retained unsafe rune %U in %q", candidate, r, seg)
				}
			}
		}
	}
	if pathAccepted == 0 || pathRejected == 0 {
		t.Fatalf("vacuous path property: accepted=%d rejected=%d", pathAccepted, pathRejected)
	}

	nameParts := []string{"..", ".", "etc", "dir", "file.txt", "evil\r\nname.png", "a\x00b", "   ", ""}
	var nameKept, nameFallback int
	for range iterations {
		sep := "/"
		if rng.IntN(2) == 1 {
			sep = `\`
		}
		raw := nameParts[rng.IntN(len(nameParts))] + sep + nameParts[rng.IntN(len(nameParts))]
		got := sanitizeFileName(raw, "attachment")
		if got == "" || got == "." || got == ".." || strings.ContainsAny(got, `/\`) {
			t.Fatalf("sanitizeFileName(%q) returned unsafe %q", raw, got)
		}
		for _, r := range got {
			if r < 0x20 || r == 0x7f {
				t.Fatalf("sanitizeFileName(%q) retained control rune %U in %q", raw, r, got)
			}
		}
		if got == "attachment" {
			nameFallback++
		} else {
			nameKept++
		}
	}
	if nameKept == 0 || nameFallback == 0 {
		t.Fatalf("vacuous filename property: kept=%d fallback=%d", nameKept, nameFallback)
	}

	tokPool := []string{cardToken, "", "a:b", strings.Repeat("t", 64)}
	actPool := []string{"allow", "deny", "", "bad:action", strings.Repeat("x", 60)}
	titlePool := []string{"Allow", "Deny", "   ", ""}
	var kbAccepted, kbRejected int
	for range iterations {
		count := rng.IntN(4)
		actions := make([]wire.MessagingAction, count)
		for j := range count {
			actions[j] = wire.MessagingAction{
				ID:          actPool[rng.IntN(len(actPool))],
				Title:       titlePool[rng.IntN(len(titlePool))],
				Destructive: rng.IntN(2) == 1,
			}
		}
		ask := &wire.ChannelAsk{
			Token:   tokPool[rng.IntN(len(tokPool))],
			Actions: actions,
		}
		kb := keyboardOf(ask)
		if kb == nil {
			kbRejected++
			continue
		}
		kbAccepted++
		if len(kb.Rows) != len(actions) || len(kb.Rows) == 0 {
			t.Fatalf("keyboardOf returned unexpected row count %d for %d actions", len(kb.Rows), len(actions))
		}
		for j, row := range kb.Rows {
			if len(row) != 1 || strings.TrimSpace(row[0].Text) == "" || len(row[0].Data) > maxCallbackData {
				t.Fatalf("keyboardOf produced invalid button %+v", row)
			}
			gotTok, gotAct, confirmed, ok := readButtonData(row[0].Data)
			if !ok || confirmed || gotTok != ask.Token || gotAct != actions[j].ID {
				t.Fatalf("button data round-trip mismatch: got (%q,%q,%v,%v) want (%q,%q,false,true)",
					gotTok, gotAct, confirmed, ok, ask.Token, actions[j].ID)
			}
		}
	}
	if kbAccepted == 0 || kbRejected == 0 {
		t.Fatalf("vacuous keyboard property: accepted=%d rejected=%d", kbAccepted, kbRejected)
	}
}

type monotonicSecrets struct {
	mu             sync.Mutex
	data           []byte
	activeOwner    int64
	lastOffset     int64
	offsetAdvances atomic.Int64
	onViolation    func(string)
}

func (m *monotonicSecrets) Load(context.Context) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.data...), nil
}

func (m *monotonicSecrets) Save(_ context.Context, d []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var st state
	if err := json.Unmarshal(d, &st); err != nil {
		m.onViolation("saved corrupt state JSON: " + err.Error())
		return err
	}
	if st.Creds != nil {
		if m.activeOwner == st.Creds.OwnerID {
			if st.Offset < m.lastOffset {
				m.onViolation(fmt.Sprintf("persisted offset regressed for owner %d: %d -> %d", st.Creds.OwnerID, m.lastOffset, st.Offset))
			} else if st.Offset > m.lastOffset {
				m.offsetAdvances.Add(1)
			}
		} else {
			m.activeOwner = st.Creds.OwnerID
			if st.Offset > 0 {
				m.offsetAdvances.Add(1)
			}
		}
		m.lastOffset = st.Offset
	}
	m.data = append([]byte(nil), d...)
	return nil
}

func (m *monotonicSecrets) Delete(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data = nil
	m.activeOwner = 0
	m.lastOffset = 0
	return nil
}
