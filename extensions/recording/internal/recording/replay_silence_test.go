package recordingext

import (
	"testing"
	"time"
)

// The service hears the two quiet ends of the clip on the original timeline.
// A one-bit sample on either side of the pause is still signal.
func TestReplaySkipsLongSilenceWithoutMovingSpeech(t *testing.T) {
	h := &voiceHost{ready: allSpeakers}
	rig := newVoiceRig(t, 30, h)
	r := &finalReplayRunner{app: rig.app, client: rig.app.transcribe, replyWait: 5 * time.Second}
	pcm := quietEnds()
	windows, err := r.RunAt(t.Context(), audioTestID, 10*audioRate, pcm)
	if err != nil {
		t.Fatal(err)
	}
	jobs := h.all()
	if len(jobs) != 1 {
		t.Fatalf("got %d jobs, want one", len(jobs))
	}
	if j := jobs[0]; j.from != 10*audioRate || j.to != 30*audioRate || j.samples != 10*audioRate {
		t.Fatalf("from %d to %d, sent %d samples; want 10s to 30s, 10s sent", j.from, j.to, j.samples)
	}
	if len(windows) != 1 || len(windows[0].Sentences) != 2 || windows[0].Sentences[0].Start != 10 || windows[0].Sentences[1].Start != 25 {
		t.Fatalf("windows = %+v, want speech at 10s and 25s", windows)
	}
}

func TestReplayPartKeepsShortPausesAndQuietAudio(t *testing.T) {
	const second = 2 * audioRate
	pcm := make([]byte, 10*second)
	for _, n := range []int{0, 2, 5*second - 2} {
		if send, next := replayPart(pcm[:n]); send != n || next != n {
			t.Fatalf("short clip %d: send %d, next %d", n, send, next)
		}
	}
	if send, next := replayPart(pcm); send != second || next != 9*second {
		t.Fatalf("silent clip: send %d, next %d", send, next)
	}
	pcm[4*second+1], pcm[8*second] = 1, 1
	if send, next := replayPart(pcm); send != len(pcm) || next != len(pcm) {
		t.Fatalf("quiet clip: send %d, next %d", send, next)
	}
}

func quietEnds() []byte {
	pcm := make([]byte, 2*20*audioRate)
	for i := 0; i < 4*audioRate; i++ {
		pcm[2*i] = 1
		pcm[2*(16*audioRate+i)+1] = 1
	}
	return pcm
}

// A failed speaker job can resume before the pause. Only samples actually
// sent count against the retry budget, even if the service heard no sentence.
func TestReplayRetryAcrossSilence(t *testing.T) {
	h := &voiceHost{ready: allSpeakers, said: func(float64) bool { return false }, failAt: []float64{16}}
	rig := newVoiceRig(t, 20, h)
	r := &finalReplayRunner{app: rig.app, client: rig.app.transcribe, replyWait: 5 * time.Second}
	j := &replayJob{r: r, id: audioTestID, speakers: true, to: 20 * audioRate}
	pcm := quietEnds()
	if err := j.run(t.Context(), pcm, finalStreamAhead, nil); err == nil {
		t.Fatal("expected the speaker job to fail")
	}
	if jobs := h.all(); len(jobs) != 1 || jobs[0].to < 16*audioRate {
		t.Fatal("job did not reach the failure point after the pause")
	}
	_, done := j.heard(6 * audioRate)
	if done != j.pos-16*audioRate || done < 0 || done > 4*audioRate {
		t.Fatalf("sent through %d, resuming at %d; want six seconds of audio plus the ten-second gap", j.pos, done)
	}
	if _, err := r.RunAt(t.Context(), audioTestID, done, pcm[2*done:]); err != nil {
		t.Fatal(err)
	}
	if jobs := h.all(); len(jobs) != 2 || jobs[1].from != done || jobs[1].to != 20*audioRate || jobs[1].samples != 10*audioRate-done {
		t.Fatalf("resume at %d: jobs %+v", done, jobs)
	}
}
