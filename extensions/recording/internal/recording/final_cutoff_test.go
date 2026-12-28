package recordingext

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/transcribeport"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Restarts in the middle of the final pass are no failures: after more of them than a pass has tries, it still asks
// for speakers, and still has its tries when the service fails then.
func TestRestartsAreNoFailedTries(t *testing.T) {
	const restarts = 4
	h := &voiceHost{info: allSpeakers, ready: allSpeakers, failAt: slices.Repeat([]float64{0}, restarts)}
	h.failAt = append(h.failAt, 203)
	stops := make([]context.CancelFunc, restarts)
	h.onAudio = func(job int, to int64) {
		if job < restarts && to >= int64(20+40*job)*audioRate {
			stops[job]()
		}
	}
	rig := newVoiceRig(t, 400, h)
	for i := range restarts {
		ctx, stop := context.WithCancel(t.Context())
		stops[i] = stop
		rig.app.final.run(ctx)
		if err := rig.app.final.drain(t.Context()); err != nil {
			t.Fatal(err)
		}
		if ctx.Err() == nil {
			t.Fatal("the pass ended before the restart")
		}
		rig.start()
	}
	if wait := rig.look(t); wait != time.Minute {
		t.Fatalf("after the first failure the next try comes after %v, want 1m", wait)
	}
	rig.look(t)
	jobs := h.all()
	for i, j := range jobs {
		if !j.start.Speakers {
			t.Errorf("job %d asked for no speakers", i)
		}
	}
	tr := rig.docs.transcription()
	if len(jobs) != restarts+2 || tr.State != "final" || rig.docs.failed != 1 {
		t.Fatalf("%d jobs, state %q, %d failed; want %d, final, 1", len(jobs), tr.State, rig.docs.failed, restarts+2)
	}
	textOnce(t, rig.docs, 400)
	labels := map[string]bool{}
	for _, voice := range voicesOf(t, rig.docs) {
		job, _, _ := strings.Cut(voice, "-")
		labels[job] = true
	}
	if len(labels) < restarts {
		t.Fatalf("labels of tries %v: two tries share a number", labels)
	}
}

// A failure while the extension drains is the hub stopping, which stops the speech service too.
func TestAFailureWhileDrainingIsNoFailedTry(t *testing.T) {
	rig := newFinalRig(t, 10, time.Hour, [2]float64{0, 10})
	rig.replay.script = func(int) replayEnd {
		rig.app.capture.BeginQuiesce()
		return replayEnd{fatal: wire.TEUpstreamFailed}
	}
	if wait := rig.look(t); wait != 0 {
		t.Fatalf("the next try waits %v", wait)
	}
	if tr := rig.docs.transcription(); rig.docs.failed != 0 || tr.State != "finishing" {
		t.Fatalf("transcription = %+v, want no failure", tr)
	}
}

// A service that says it has no replay makes the live text final at once, after the windows an earlier service was
// paid for. It is no failure, and the job is never opened.
func TestAServiceWithoutReplayMakesTheLiveTextFinalAtOnce(t *testing.T) {
	live := []docwriter.HubSegment{{Start: 1, End: 4, Text: "live one", Source: "hub"}, {Start: 41, End: 44, Text: "live two", Source: "hub"}}
	paid := &docwriter.HubReplay{Done: 40 * audioRate, Windows: []docwriter.HubReplayWindow{
		{From: 0, To: 40, Exact: true, Segments: []docwriter.HubSegment{{Start: 1, End: 4, Text: "paid one", Source: "hub"}}}}}
	for name, tc := range map[string]struct {
		replay *docwriter.HubReplay
		want   []string
	}{
		"nothing paid for": {nil, []string{"live one", "live two"}},
		"a window is":      {paid, []string{"paid one", "live two"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := &voiceHost{info: []string{wire.TranscriptionLive}}
			rig := newVoiceRig(t, 60, h)
			rig.docs.hub = docwriter.HubTranscript{Rev: 1, Pass: "live", Timing: "spread", Segments: live, Replay: tc.replay}
			if wait := rig.look(t); wait != 0 {
				t.Fatalf("the pass waits %v for another try", wait)
			}
			var text []string
			for _, sg := range rig.docs.finalText() {
				text = append(text, sg.Text)
			}
			tr := rig.docs.transcription()
			if tr.State != "final" || rig.docs.failed != 0 || tr.FinalUnreachable != 0 || !slices.Equal(text, tc.want) || len(h.all()) != 0 {
				t.Fatalf("state %q, %d failed, %d unreachable, text %q, %d jobs; want final with %q", tr.State, rig.docs.failed,
					tr.FinalUnreachable, text, len(h.all()), tc.want)
			}
			if tc.replay == nil && rig.docs.hub.Timing != "spread" {
				t.Fatalf("the live text's timing became %q", rig.docs.hub.Timing)
			}
		})
	}
}

// Without the number of failed tries no try starts, which would be paid for: not when it cannot be read, nor while the
// last failure could not be stored. The tries go on from it once it can, and are no more than three.
func TestNoTryStartsWithoutTheNumberOfFailedOnes(t *testing.T) {
	rig := newFinalRig(t, 10, time.Hour, [2]float64{0, 10})
	rig.replay.script = func(int) replayEnd { return replayEnd{fatal: wire.TEUpstreamFailed} }
	set := func(unread, unsaved bool) {
		rig.docs.mu.Lock()
		rig.docs.unread, rig.docs.unsaved = unread, unsaved
		rig.docs.mu.Unlock()
	}
	look := func(jobs, failed int, state string) {
		t.Helper()
		rig.look(t)
		if tr := rig.docs.transcription(); len(rig.replay.paid()) != jobs || rig.docs.failed != failed || tr.State != state {
			t.Fatalf("%d jobs, %d failed, state %q; want %d, %d, %q", len(rig.replay.paid()), rig.docs.failed, tr.State, jobs, failed, state)
		}
	}
	set(true, false)
	look(0, 0, "live")
	set(false, true)
	look(1, 0, "finishing")
	look(1, 0, "finishing")
	set(false, false)
	look(2, 2, "finishing")
	look(3, 3, "failed")
}

// A pass whose last try is over, but whose end could not be stored, ends without another job.
func TestAPassWithoutTriesLeftOpensNoJob(t *testing.T) {
	h := &voiceHost{info: allSpeakers, ready: allSpeakers}
	rig := newVoiceRig(t, 60, h)
	rig.docs.hub = docwriter.HubTranscript{Rev: 1, Pass: "live", Timing: "spread", Segments: []docwriter.HubSegment{{Start: 1, End: 4, Text: "live"}},
		Replay: &docwriter.HubReplay{Failed: 3}}
	rig.look(t)
	if text := rig.docs.finalText(); rig.docs.transcription().State != "final" || len(text) != 1 || text[0].Text != "live" || len(h.all()) != 0 {
		t.Fatalf("state %q, text %v, %d jobs; want final with the live text and none", rig.docs.transcription().State, text, len(h.all()))
	}
}

// changed tells the program that recording id changed, as the host does after a write, a deletion or a trim. The host
// delivers event.kb.changed, which the SDK routes to Namespaces["event"] with the full event name as method.
func changed(t *testing.T, app *runtimeApp, id string) {
	t.Helper()
	p := ProgramWithManifest(nil)
	p.HTTP.(*recordingGateway).app.Store(app)
	raw, _ := json.Marshal(wire.KBChangedEvent{Kind: "recordings", ID: id, What: "metadata"})
	if _, err := p.Namespaces["event"](t.Context(), "kb.changed", raw); err != nil {
		t.Fatal(err)
	}
}

// goneDocs are a recording's documents that can be deleted or trimmed.
type goneDocs struct {
	*finalDocs
	how atomic.Pointer[string]
}

func (d *goneDocs) ReadRecordingState(ctx context.Context, id string) (*docwriter.RecordingState, error) {
	st, err := d.finalDocs.ReadRecordingState(ctx, id)
	switch how := d.how.Load(); {
	case how == nil:
	case *how == "deleted":
		return nil, docwriter.ErrRecordingDeleted
	case *how == "gone":
		return nil, docwriter.ErrNotFound
	case *how == "trimmed":
		st.Trimmed = true
	}
	return st, err
}

// The final pass of a recording that is deleted or trimmed ends at once, its job closed with no more audio, and is no
// failure. A pass whose recording only changed goes on.
func TestFinalPassEndsAtOnceWhenItsRecordingGoes(t *testing.T) {
	for _, how := range []string{"deleted", "gone", "trimmed"} {
		for _, told := range []bool{true, false} {
			rig := newFinalRig(t, 3*finalWindowSeconds, time.Hour, [2]float64{0, 3 * finalWindowSeconds})
			docs := &goneDocs{finalDocs: rig.docs}
			rig.app.docs, rig.app.background = docs, newBackgroundRunner(nil, nil)
			started := make(chan struct{}, 8)
			rig.replay.script = func(int) replayEnd { started <- struct{}{}; return replayEnd{hang: true} }
			rig.app.final.run(t.Context())
			<-started
			changed(t, rig.app, audioTestID)
			if _, active := rig.app.final.status(); active != 1 {
				t.Fatal("a change ended the pass of a recording that is still there")
			}
			docs.how.Store(&how)
			if told {
				changed(t, rig.app, audioTestID)
			} else {
				rig.app.final.run(t.Context()) // the next look finds it
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			if err := rig.app.final.drain(ctx); err != nil {
				t.Fatalf("%s, told %v: the pass goes on: %v", how, told, err)
			}
			cancel()
			if tr := rig.docs.transcription(); len(rig.replay.paid()) != 1 || rig.docs.failed != 0 || tr.State != "finishing" {
				t.Fatalf("%s, told %v: %d jobs, transcription %+v", how, told, len(rig.replay.paid()), tr)
			}
		}
	}
}

// The live job of a meeting that is deleted closes at once, though no phone is connected; one that only changed stays.
func TestLiveJobClosesAtOnceWhenItsRecordingIsDeleted(t *testing.T) {
	host, speech := newCaptureHost(t), newSpeechHost(t)
	app := host.start(t)
	upload(t, app, botMeeting, phoneSays(1))
	events := listen(t, app)
	hear(app, 0)
	job := speech.job(t)
	job.say(0, 1, "said before the deletion")
	events.next(t, "line")
	changed(t, app, botMeeting)
	select {
	case <-job.gone:
		t.Fatal("a change closed the live job")
	case <-time.After(50 * time.Millisecond):
	}
	speech.set(false, "said after it") // what the job would say if it were asked to end
	host.mu.Lock()
	delete(host.recs, botMeeting)
	host.mu.Unlock()
	changed(t, app, botMeeting)
	select {
	case <-job.gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the live job is still open")
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if host.recs[botMeeting] != nil {
		t.Fatal("the deleted recording came back")
	}
}

// After a restart the speech extension may start later than this one. That is no try: the pass asks again in a moment.
func TestFinalPassWaitsForTheSpeechExtensionToStart(t *testing.T) {
	h := &voiceHost{info: allSpeakers, ready: allSpeakers}
	rig := newVoiceRig(t, 10, h)
	up := rig.app.transcribe
	away, err := transcribeport.New("/nonexistent/s.sock", "test-token")
	if err != nil {
		t.Fatal(err)
	}
	rig.app.transcribe, rig.app.final.startedAt = away, time.Now()
	if wait := rig.look(t); wait != 0 {
		t.Fatalf("the pass waits %v", wait)
	}
	if tr := rig.docs.transcription(); tr.FinalTries != 0 || !tr.FinalFrom.IsZero() {
		t.Fatalf("transcription = %+v, want no try yet", tr)
	}
	rig.app.transcribe = up
	rig.look(t)
	if tr := rig.docs.transcription(); tr.State != "final" || tr.FinalTries != 1 {
		t.Fatalf("transcription = %+v, want final after one try", tr)
	}
	// Later on it is out of reach like any other service.
	late := newVoiceRig(t, 10, &voiceHost{info: allSpeakers, ready: allSpeakers})
	late.app.transcribe, late.app.final.startedAt = away, time.Now().Add(-finalStartWait)
	if wait := late.look(t); wait != time.Minute || late.docs.transcription().FinalUnreachable != 1 {
		t.Fatalf("next try after %v, transcription %+v; want 1m, one unreachable", wait, late.docs.transcription())
	}
}

// The next try comes when it is due, not at the tick after that.
func TestTheNextTryComesWhenItIsDue(t *testing.T) {
	h := &voiceHost{info: allSpeakers, ready: allSpeakers, failAt: []float64{5}}
	rig := newVoiceRig(t, 10, h)
	rig.app.final.retry.normal = []time.Duration{10 * time.Millisecond}
	rig.app.final.start(t.Context()) // without ticks
	waitUntil(t, 10*time.Second, "the second try", func() bool { return rig.docs.transcription().State == "final" })
	if got := h.starts(); len(got) != 2 {
		t.Fatalf("jobs started at %v, want two", got)
	}
}
