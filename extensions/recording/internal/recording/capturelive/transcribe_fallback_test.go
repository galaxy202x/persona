package capturelive

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
)

// liveRig is one recording transcribed live, on a clock the test moves.
type liveRig struct {
	s     *Service
	docs  *fakeDocs
	p     *liveProvider
	clock *testClock
	w     *eventWaiter
	pos   int64
	away  bool // nobody who brings audio is attached
}

func newLiveRig(t *testing.T, p *liveProvider, opts ...Option) *liveRig {
	t.Helper()
	r := &liveRig{p: p, w: newEventWaiter()}
	r.s, _, r.docs = newTestService(t, append(opts, WithTranscriber(p), WithLiveEventSink(r.w.sink))...)
	r.clock = newTestClock(r.s)
	return r
}

// hear gives the recording n seconds of audio, a second at a time.
func (r *liveRig) hear(n int) {
	for range n {
		r.s.writeLiveAudio(context.Background(), "rec", r.pos, make([]byte, audioRate*2))
		r.pos += audioRate
	}
}

// pass moves the clock and has the sweep look.
func (r *liveRig) pass(d time.Duration) {
	r.clock.add(d)
	r.s.SweepIdleLiveTranscriptions(context.Background(), r.s.now(), func(string) bool { return !r.away }, 24*time.Hour, 24*time.Hour)
}

// job waits until the n-th job was told ready.
func (r *liveRig) job(t *testing.T, n int) *providerSession {
	t.Helper()
	sess := r.p.session(t, n)
	lt := storedLiveRun(r.s, "rec")
	for deadline := time.Now().Add(5 * time.Second); ; {
		lt.mu.Lock()
		ready := lt.ready
		lt.mu.Unlock()
		if ready {
			return sess
		}
		if time.Now().After(deadline) {
			t.Fatal("the job is not ready")
		}
		<-time.After(time.Millisecond)
	}
}

func (r *liveRig) wantProblem(t *testing.T, want string) {
	t.Helper()
	if ev := r.w.waitEvent(t, "problem"); ev.Code != want {
		t.Fatalf("problem = %q, want %q", ev.Code, want)
	}
}

func (r *liveRig) wantFallback(t *testing.T, want bool) {
	t.Helper()
	if _, on, _ := r.docs.standing(); on != want {
		t.Fatalf("fallback = %v, want %v", on, want)
	}
}

// What a job starts with may be slow to read while the service is fine: the job
// is opened all the same, and nothing is held against the service.
func TestSlowPreparationIsNotAFailedService(t *testing.T) {
	r := newLiveRig(t, &liveProvider{}, WithLiveHints(func(ctx context.Context, _ string) (string, []string) {
		<-ctx.Done()
		return "", nil
	}))
	r.s.livePrepareWait = 10 * time.Millisecond
	r.hear(1)
	if dials, open, _ := r.p.counts(); dials != 1 || open != 1 {
		t.Fatalf("dials = %d, open = %d; want the job opened", dials, open)
	}
	if m := r.s.liveMarkOf("rec"); !m.redialAt.IsZero() || m.problem != "" {
		t.Fatalf("mark = %+v, want no wait and no problem", m)
	}
}

// The old connection is still closed first, however long that takes, and that is
// no failure of the service either.
func TestTheOldConnectionClosesBeforeTheNextOpens(t *testing.T) {
	r := newLiveRig(t, &liveProvider{})
	r.s.livePrepareWait = 10 * time.Millisecond
	old := &LiveTranscriber{s: r.s, id: "rec", degraded: true, closed: true, done: make(chan struct{})}
	r.s.liveRuns["rec"] = old
	r.hear(1)
	if dials, _, _ := r.p.counts(); dials != 0 {
		t.Fatalf("dials = %d beside the old connection, want none", dials)
	}
	close(old.done)
	r.hear(1)
	if dials, _, _ := r.p.counts(); dials != 1 {
		t.Fatalf("dials once it closed = %d, want 1 without a wait", dials)
	}
}

func TestAJobThatNeverAnswersItsStartIsGivenUp(t *testing.T) {
	r := newLiveRig(t, &liveProvider{mute: true})
	r.hear(1)
	sess := r.p.session(t, 0)
	r.pass(29 * time.Second)
	if _, open, _ := r.p.counts(); open != 1 {
		t.Fatal("the job was given up before 30 seconds")
	}
	r.pass(time.Second)
	waitClosed(t, sess)
	r.wantProblem(t, problemUnavailable)
	r.pass(29 * time.Second)
	r.wantFallback(t, false)
	r.pass(time.Second)
	r.wantFallback(t, true)
	r.hear(20)
	if dials, _, _ := r.p.counts(); dials != 1 {
		t.Fatalf("dials within the minute = %d, want 1: the fallback adds none", dials)
	}
	r.pass(30 * time.Second)
	r.hear(20)
	if dials, open, most := r.p.counts(); dials != 2 || open != 1 || most != 1 {
		t.Fatalf("dials = %d, open = %d, most = %d after the minute; want 2, 1, 1", dials, open, most)
	}
}

// A connected job that acknowledges nothing is given at most 30 seconds of audio
// and, after 30 more, has failed.
func TestAJobThatTakesNoAudioIsGivenUp(t *testing.T) {
	r := newLiveRig(t, &liveProvider{deaf: true})
	r.hear(1)
	sess := r.job(t, 0)
	r.hear(40)
	r.p.mu.Lock()
	given := sess.samples / audioRate
	r.p.mu.Unlock()
	if given != 31 { // the frame that passes the limit is the last one
		t.Fatalf("the job was given %d s of audio, want 31", given)
	}
	r.pass(29 * time.Second)
	if _, open, _ := r.p.counts(); open != 1 {
		t.Fatal("the job was given up before 30 seconds")
	}
	r.pass(time.Second)
	waitClosed(t, sess)
	r.wantProblem(t, problemFailed)
	r.pass(30 * time.Second)
	r.wantFallback(t, true)
	at := float64(r.pos) / audioRate
	r.hear(1)
	if start := r.p.session(t, 1).frame(t, wire.TFStart); *start.At != at {
		t.Fatalf("the next job starts at %v s, want the live edge %v", *start.At, at)
	}
}

// A slow job that acknowledges is not given up: it goes on, past what it missed.
func TestAJobThatCatchesUpGoesOn(t *testing.T) {
	r := newLiveRig(t, &liveProvider{deaf: true})
	r.hear(1)
	sess := r.job(t, 0)
	r.hear(40)
	sess.frames <- wire.TranscriptionFrame{Type: wire.TFAck, At: wire.F(25.0)}
	lt := storedLiveRun(r.s, "rec")
	for {
		lt.mu.Lock()
		acked := lt.ackedTo
		lt.mu.Unlock()
		if acked == 25*audioRate {
			break
		}
		<-time.After(time.Millisecond)
	}
	r.hear(1)
	r.pass(time.Minute)
	if f := sess.frame(t, wire.TFSeek); *f.At != 41 {
		t.Fatalf("seek = %v, want on from 41 s", *f.At)
	}
	if _, open, _ := r.p.counts(); open != 1 {
		t.Fatal("a job that caught up was given up")
	}
	// A long hole is passed over, not waited for.
	r.pos += 600 * audioRate
	r.hear(3)
	r.p.mu.Lock()
	at := sess.at
	r.p.mu.Unlock()
	if at != r.pos {
		t.Fatalf("the job heard up to %d, want %d", at, r.pos)
	}
}

func TestWhenThePhonesTextFillsIn(t *testing.T) {
	fatal := wire.TranscriptionFrame{Type: wire.TFError, Code: wire.TEUpstreamForbidden, Fatal: true}
	for name, tc := range map[string]struct {
		do      func(*testing.T, *liveRig)
		wait    time.Duration
		problem string
	}{
		"a fatal error": {problem: problemForbidden, do: func(t *testing.T, r *liveRig) {
			r.job(t, 0).frames <- fatal
			r.wantProblem(t, problemForbidden)
			waitClosed(t, r.p.session(t, 0))
			waitRunDone(t, storedLiveRun(r.s, "rec"))
		}},
		"a dropped job": {problem: problemFailed, wait: 30 * time.Second, do: func(t *testing.T, r *liveRig) {
			r.job(t, 0).frames <- wire.TranscriptionFrame{Type: wire.TFDone}
			r.wantProblem(t, problemFailed)
		}},
		"nobody brings audio": {wait: 30 * time.Second, do: func(_ *testing.T, r *liveRig) {
			r.away = true
			r.pass(0)
		}},
		"an upload and no audio": {wait: 30 * time.Second, do: func(_ *testing.T, r *liveRig) {
			r.s.liveMarks = map[string]liveMark{}
			r.away = true
			r.s.DeviceUploaded(context.Background(), "rec")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLiveRig(t, &liveProvider{})
			r.hear(1)
			r.job(t, 0)
			tc.do(t, r)
			if tc.wait > 0 {
				r.pass(tc.wait - time.Second)
				r.wantFallback(t, false)
				r.pass(time.Second)
			}
			r.wantFallback(t, true)
			if problem, _, _ := r.docs.standing(); problem != tc.problem {
				t.Errorf("stored problem = %q, want %q", problem, tc.problem)
			}
			r.pass(time.Minute)
			if _, _, starts := r.docs.standing(); starts != 1 {
				t.Errorf("the fallback was started %d times, want once", starts)
			}
			// The next job's sentence ends it, and the phone is told.
			r.away = false
			r.hear(1)
			r.p.mu.Lock()
			sess := r.p.sessions[len(r.p.sessions)-1]
			r.p.mu.Unlock()
			sess.frames <- wire.TranscriptionFrame{Type: wire.TFSentence, Start: wire.F(1.0), End: wire.F(2.0), Text: wire.F("back")}
			r.wantProblem(t, "")
			r.wantFallback(t, false)
			if m := r.s.liveMarkOf("rec"); m.problem != "" || m.fallback || !m.failedAt.IsZero() {
				t.Errorf("mark = %+v, want nothing standing", m)
			}
		})
	}
}

// A bot told that it gets no live audio is not waited for.
func TestRefusedLiveAudioFallsBackAtOnce(t *testing.T) {
	r := newLiveRig(t, &liveProvider{})
	c := dialFeed(t, r.s, "rec")
	_ = readFeedEvent(t, c)
	c.writeText(`{"type":"speak_unavailable","reason":"voice_outdated"}`)
	c.writeText(`{"type":"seek","at":-1}`) // refused: the frame before it was handled
	_ = readFeedEvent(t, c)
	r.wantFallback(t, false)

	c = dialFeed(t, r.s, "rec")
	_ = readFeedEvent(t, c)
	c.writeText(`{"type":"speak_unavailable","reason":"realtime_refused"}`)
	c.writeText(`{"type":"seek","at":-1}`)
	_ = readFeedEvent(t, c)
	r.wantFallback(t, true)
}

// A recording that is over is looked at once more, then never again.
func TestAFinishedRecordingDoesNotFallBack(t *testing.T) {
	r := newLiveRig(t, &liveProvider{})
	r.docs.over, r.away = true, true
	r.hear(1)
	for range 10 {
		r.pass(time.Minute)
	}
	if _, on, starts := r.docs.standing(); on || starts != 1 {
		t.Fatalf("fallback = %v after %d tries, want none after 1", on, starts)
	}
}

// A dropped job that had lasted is opened again at once: nobody is told, and
// nothing falls back.
func TestAJobOpenedAgainAtOnceIsNoProblem(t *testing.T) {
	r := newLiveRig(t, &liveProvider{})
	r.hear(1)
	sess := r.job(t, 0)
	r.clock.add(time.Hour)
	sess.frames <- wire.TranscriptionFrame{Type: wire.TFDone}
	waitClosed(t, sess)
	r.hear(1)
	r.job(t, 1)
	r.pass(time.Minute)
	if problem, on, _ := r.docs.standing(); problem != "" || on {
		t.Fatalf("problem = %q, fallback = %v; want neither", problem, on)
	}
}

// A sentence that could not be stored gets no line. The listeners are told, and
// told again once the next one is stored.
func TestASentenceThatWasNotStoredIsAProblem(t *testing.T) {
	r := newLiveRig(t, &liveProvider{})
	r.hear(1)
	sess := r.job(t, 0)
	r.docs.mu.Lock()
	r.docs.cmdErr = errors.New("the knowledge base is away")
	r.docs.mu.Unlock()
	say := func(text string) {
		sess.frames <- wire.TranscriptionFrame{Type: wire.TFSentence, Start: wire.F(0.0), End: wire.F(1.0), Text: &text}
	}
	say("lost")
	r.wantProblem(t, problemPersist)
	r.docs.mu.Lock()
	r.docs.cmdErr = nil
	r.docs.mu.Unlock()
	say("kept")
	r.wantProblem(t, "")
	if ev := r.w.waitEvent(t, "line"); ev.Text != "kept" || ev.N != 0 {
		t.Fatalf("line = %+v, want the stored one at 0", ev)
	}
}

// Audio of a socket that outlives its job opens no other one while the extension
// drains. If it stays after all, the next audio does, at once.
func TestNoJobIsOpenedWhileDraining(t *testing.T) {
	r := newLiveRig(t, &liveProvider{})
	r.hear(1)
	sess := r.job(t, 0)
	r.s.BeginQuiesce()
	if err := r.s.EndLiveTranscriptions(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, sess)
	r.hear(5)
	if dials, _, _ := r.p.counts(); dials != 1 {
		t.Fatalf("dials while draining = %d, want 1", dials)
	}
	r.s.Resume()
	r.hear(1)
	if dials, open, _ := r.p.counts(); dials != 2 || open != 1 {
		t.Fatalf("dials = %d, open = %d after the resume; want 2 and 1", dials, open)
	}
}

// What the phone's text filled is not the hub's: a final pass without a window
// ends with no sentence.
func TestTheFinalPassTakesNoTextOfThePhones(t *testing.T) {
	s, _, _ := newTestService(t)
	s.publishLive("rec", docwriter.Live{Segments: []docwriter.LiveSegment{{End: 1, Text: "the phone's", Source: "device"}}})
	res, err := s.RunFinalPass(context.Background(), "rec", &fakeFinalRunner{})
	if err != nil || len(res.Segments) != 0 {
		t.Fatalf("final = %+v, %v; want no sentence", res, err)
	}
}
