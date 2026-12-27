package recordingext

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/capturelive"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/livealgo"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/transcribeport"
	"github.com/nwverse/persona/sdk/go/wire"
)

// voiceHost is a transcription service that hears a sentence every five seconds, said by three people in turn, and
// closes a window every five minutes, as Volcengine's job with speakers does.
type voiceHost struct {
	info    []string // the features of /info
	ready   []string // and of a job
	said    func(at float64) bool
	labels  func(at float64) bool   // whether a sentence there is labelled
	failAt  []float64               // where the n-th job fails for good (0: it does not)
	onAudio func(job int, to int64) // told the end of each frame of audio

	mu   sync.Mutex
	jobs []*voiceJob
}

type voiceJob struct {
	start    wire.TranscriptionFrame
	refs     []string
	from, to int64 // the audio it was sent, holes included
	samples  int64 // and how much that was
}

var allSpeakers = []string{wire.TranscriptionReplay, wire.TranscriptionExactTimes, wire.TranscriptionSpeakers}

func always(float64) bool { return true }

func (h *voiceHost) all() []*voiceJob {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.jobs)
}

// starts are the seconds the jobs started at.
func (h *voiceHost) starts() []float64 {
	var out []float64
	for _, j := range h.all() {
		out = append(out, *j.start.At)
	}
	return out
}

func newVoiceRig(t *testing.T, seconds float64, h *voiceHost, held ...[2]float64) *finalRig {
	t.Helper()
	if held == nil {
		held = [][2]float64{{0, seconds}}
	}
	if h.said == nil {
		h.said = always
	}
	if h.labels == nil {
		h.labels = always
	}
	rig := newFinalRig(t, seconds, time.Hour, held...)
	dir, err := os.MkdirTemp("", "voice-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc(transcribeport.PathWS, h.serve)
	mux.HandleFunc(transcribeport.PathInfo, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(wire.TranscriptionInfo{Protocol: 1, Features: h.info})
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	client, err := transcribeport.New(ln.Addr().String(), "test-token")
	if err != nil {
		t.Fatal(err)
	}
	start := rig.start
	rig.start = func() {
		start()
		rig.app.transcribe = client
		rig.app.policySnapshot = func(context.Context, string) (sessionport.PolicySnapshot, error) {
			return sessionport.PolicySnapshot{Glossary: []string{"Persona"}}, nil
		}
	}
	rig.start()
	return rig
}

func (h *voiceHost) serve(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(1 << 20)
	send := func(f wire.TranscriptionFrame) {
		raw, _ := json.Marshal(f)
		_ = c.Write(r.Context(), websocket.MessageText, raw)
	}
	const rate, step = audioRate, 5 * audioRate
	job, n := &voiceJob{}, 0
	var heard, window, acked int64 // sentences are handed on up to heard, windows up to window
	chars := 0
	closeWindow := func(to int64) {
		if to > window {
			from, end := float64(window)/rate, float64(to)/rate
			send(wire.TranscriptionFrame{Type: wire.TFWindow, From: &from, To: &end})
			window, chars = to, 0
		}
	}
	hear := func(ended bool) {
		for heard+step <= job.to || ended && heard < job.to {
			end := min((heard/step+1)*step, job.to)
			at := float64(heard) / rate
			if h.said(at) {
				f := wire.TranscriptionFrame{Type: wire.TFSentence, Start: &at, End: wire.F(float64(end) / rate), Text: wire.F(fmt.Sprintf("said at %v", at))}
				if h.labels(at) {
					f.Speaker = fmt.Sprintf("1:%d", (heard/step)%3)
				}
				send(f)
				chars++
				if end-window >= 300*rate {
					closeWindow(end)
				}
			}
			heard = end
		}
	}
	for {
		typ, raw, err := c.Read(r.Context())
		if err != nil {
			return
		}
		if typ == websocket.MessageBinary {
			h.mu.Lock()
			job.to += int64(len(raw) / 2)
			job.samples += int64(len(raw) / 2)
			h.mu.Unlock()
			if h.onAudio != nil {
				h.onAudio(n, job.to)
			}
			hear(false)
			if job.to-acked >= step {
				acked = job.to
				send(wire.TranscriptionFrame{Type: wire.TFUsage, Seconds: float64(job.samples) / rate}) // the job's total so far
				send(wire.TranscriptionFrame{Type: wire.TFAck, At: wire.F(float64(acked) / rate)})
			}
			if n < len(h.failAt) && h.failAt[n] > 0 && float64(job.to)/rate >= h.failAt[n] {
				send(wire.TranscriptionFrame{Type: wire.TFUsage, Seconds: float64(job.samples) / rate})
				send(wire.TranscriptionFrame{Type: wire.TFError, Code: wire.TEUpstreamFailed, Fatal: true})
				return
			}
			continue
		}
		var f wire.TranscriptionFrame
		if json.Unmarshal(raw, &f) != nil {
			return
		}
		h.mu.Lock()
		switch f.Type {
		case wire.TFStart:
			job.start = f
			job.from = int64(*f.At * rate)
			job.to, heard, window, acked = job.from, job.from, job.from, job.from
			n = len(h.jobs)
			h.jobs = append(h.jobs, job)
		case wire.TFReference:
			job.refs = append(job.refs, *f.Text)
		case wire.TFSeek:
			job.to = int64(*f.At * rate)
			heard, acked = job.to, job.to
		}
		h.mu.Unlock()
		switch f.Type {
		case wire.TFStart:
			ready := h.ready
			if !f.Speakers {
				ready = slices.DeleteFunc(slices.Clone(ready), func(s string) bool { return s == wire.TranscriptionSpeakers })
			}
			send(wire.TranscriptionFrame{Type: wire.TFReady, Features: ready})
		case wire.TFEnd:
			hear(true)
			closeWindow(job.to)
			send(wire.TranscriptionFrame{Type: wire.TFUsage, Seconds: float64(job.samples) / rate})
			send(wire.TranscriptionFrame{Type: wire.TFDone})
		}
	}
}

// voicesOf are the labels of the one timeline stored, by the second each turn starts at.
func voicesOf(t *testing.T, d *finalDocs) map[float64]string {
	t.Helper()
	if len(d.imports) != 1 {
		t.Fatalf("%d speaker timelines stored, want one", len(d.imports))
	}
	out := map[float64]string{}
	for _, turn := range d.imports[0].Turns {
		out[turn.Start] = turn.Cluster
	}
	return out
}

// textOnce checks that the final transcript has every five-second sentence of [0, seconds) once.
func textOnce(t *testing.T, d *finalDocs, seconds float64) {
	t.Helper()
	at := 0.0
	for _, sg := range d.finalText() {
		if sg.Start != at || sg.Speaker != "" {
			t.Fatalf("sentence %+v, want the one at %v without a voice label", sg, at)
		}
		at = sg.End
	}
	if at != seconds {
		t.Fatalf("the final transcript ends at %v, want %v", at, seconds)
	}
}

// The final pass of a meeting asks for speakers, has one job hear all of it so that a voice keeps its label over the
// windows, and stores who spoke when before the state says final.
func TestFinalPassStoresWhoSpoke(t *testing.T) {
	h := &voiceHost{info: allSpeakers, ready: allSpeakers}
	rig := newVoiceRig(t, 700, h, [2]float64{0, 400}, [2]float64{500, 700})
	rig.docs.meta.Language, rig.docs.meta.Title = "zh-CN", "Weekly sync"
	rig.docs.record = []docwriter.Segment{{Start: 1, End: 4, Text: "one"}, {Start: 39, End: 45, Text: "two"}, {Start: 600, End: 610, Text: "three"}}
	rig.look(t)

	jobs := h.all()
	if len(jobs) != 1 || !jobs[0].start.Speakers || jobs[0].samples != 600*audioRate {
		t.Fatalf("jobs = %+v, want one that asks for speakers and gets the 600 s held once", jobs)
	}
	if s := jobs[0].start; s.Language != "zh-CN" || !slices.Equal(s.Glossary, []string{"Weekly sync", "Persona"}) ||
		!slices.Equal(jobs[0].refs, []string{"one", "two", "three"}) {
		t.Fatalf("start = %+v with references %v", s, jobs[0].refs)
	}
	voices := voicesOf(t, rig.docs)
	if len(voices) != 120 {
		t.Fatalf("%d turns, want one for each of 120 sentences", len(voices))
	}
	for at, voice := range voices {
		if want := fmt.Sprintf("1-1:%d", int(at/5)%3); voice != want {
			t.Fatalf("at %v the voice is %q, want %q", at, voice, want)
		}
	}
	got := rig.docs.imports[0]
	if want := [][2]float64{{0, 400}, {500, 700}}; !slices.Equal(got.Covered, want) || got.Signals["voices"].Number != 3 {
		t.Fatalf("covered %v with %v voices, want %v with 3", got.Covered, got.Signals["voices"], want)
	}
	if rig.docs.stateAt[0] != "finishing final" {
		t.Fatalf("stored when the state and transcript were %q", rig.docs.stateAt[0])
	}
	if tr := rig.docs.transcription(); tr.State != "final" || math.Abs(tr.UsageSeconds-600) > 0.001 {
		t.Fatalf("state %q, %v s billed, want final and 600", tr.State, tr.UsageSeconds)
	}
}

// Cut off in the middle of a window, a pass goes on from its last sentence: no more audio is sent again than when it
// went window by window, nothing is lost or said twice, and no voice of one job is taken for one of another.
func TestFinalPassCutOffInAWindowGoesOnAfterItsLastSentence(t *testing.T) {
	for _, restart := range []bool{false, true} {
		h := &voiceHost{info: allSpeakers, ready: allSpeakers, failAt: []float64{203}}
		rig := newVoiceRig(t, 450, h)
		if wait := rig.look(t); wait != time.Minute {
			t.Fatalf("next try after %v, want 1m", wait)
		}
		if restart {
			rig.start()
		}
		rig.look(t)
		jobs := h.all()
		if len(jobs) != 2 || jobs[1].from != 200*audioRate {
			t.Fatalf("restart %v: jobs started at %v, want the second at 200", restart, h.starts())
		}
		if again := jobs[0].to - jobs[1].from; again < 0 || again > capturelive.FinalWindowSamples {
			t.Fatalf("restart %v: %.1f s sent again", restart, float64(again)/audioRate)
		}
		textOnce(t, rig.docs, 450)
		for at, voice := range voicesOf(t, rig.docs) {
			try := 1
			if at >= 200 {
				try = 2
			}
			if want := fmt.Sprintf("%d-1:%d", try, int(at/5)%3); voice != want {
				t.Fatalf("restart %v: at %v the voice is %q, want %q", restart, at, voice, want)
			}
		}
	}
}

// A stretch without a sentence costs no more either: of what was sent only a window's audio is sent again, holes not
// counted, and what is passed over keeps the live text. The same holds, at any moment, for what a dying process leaves.
func TestFinalPassSendsAWindowOfAudioAgainAtMost(t *testing.T) {
	hole := [][2]int64{{100 * audioRate, 180 * audioRate}}
	for _, failAt := range []float64{95, 190, 250} {
		h := &voiceHost{info: allSpeakers, ready: allSpeakers, failAt: []float64{failAt},
			said: func(at float64) bool { return at < 40 || at >= 300 }}
		rig := newVoiceRig(t, 400, h, [2]float64{0, 100}, [2]float64{180, 400})
		rig.docs.hub = docwriter.HubTranscript{Rev: 1, Pass: docwriter.HubPassLive, Segments: []docwriter.HubSegment{{Start: 45, End: 47, Text: "live"}}}
		var worst int64
		h.onAudio = func(_ int, to int64) {
			done := int64(0)
			rig.docs.mu.Lock()
			if rig.docs.hub.Replay != nil {
				done = rig.docs.hub.Replay.Done
			}
			rig.docs.mu.Unlock()
			worst = max(worst, livealgo.UnackedSamples(done, to, hole))
		}
		rig.look(t)
		rig.look(t)
		jobs := h.all()
		if len(jobs) != 2 {
			t.Fatalf("jobs started at %v, want two", h.starts())
		}
		if again := livealgo.UnackedSamples(jobs[1].from, jobs[0].to, hole); again > capturelive.FinalWindowSamples || again < 20*audioRate {
			t.Fatalf("cut off at %v: %.1f s sent again from %v, want 20 to %.1f", failAt, float64(again)/audioRate, *jobs[1].start.At,
				float64(capturelive.FinalWindowSamples)/audioRate)
		}
		if worst > capturelive.FinalWindowSamples {
			t.Fatalf("cut off at %v: %.1f s of audio were sent and not saved at one point", failAt, float64(worst)/audioRate)
		}
		if tr := rig.docs.transcription(); tr.State != "final" || !slices.ContainsFunc(rig.docs.finalText(), func(sg docwriter.HubSegment) bool { return sg.Text == "live" }) {
			t.Fatalf("cut off at %v: state %q, want final with the live text of what was passed over", failAt, tr.State)
		}
	}
}

// A drained extension lets the job answer for what it was sent: nothing is sent again.
func TestFinalPassDrainedMidJobSendsNothingAgain(t *testing.T) {
	h := &voiceHost{info: allSpeakers, ready: allSpeakers}
	rig := newVoiceRig(t, 450, h)
	h.onAudio = func(job int, to int64) {
		if job == 0 && to >= 50*audioRate {
			rig.app.capture.BeginQuiesce()
		}
	}
	rig.look(t)
	rig.start()
	rig.look(t)
	jobs := h.all()
	if len(jobs) != 2 || jobs[1].from != jobs[0].to || jobs[1].from == 450*audioRate {
		t.Fatalf("jobs started at %v, the first ended at %.1f: want the second there", h.starts(), float64(jobs[0].to)/audioRate)
	}
	if tr := rig.docs.transcription(); tr.State != "final" || math.Abs(tr.UsageSeconds-450) > 0.001 {
		t.Fatalf("state %q, %v s billed, want final and 450", tr.State, tr.UsageSeconds)
	}
}

// Who is not asked, and what is not given: the pass goes window by window as before, once, without a timeline.
func TestFinalPassWithoutSpeakersGoesWindowByWindow(t *testing.T) {
	const w = finalWindowSeconds
	windows := []float64{0, w, 2 * w}
	noExact := []string{wire.TranscriptionReplay, wire.TranscriptionSpeakers}
	for name, tc := range map[string]struct {
		host  *voiceHost
		setup func(*finalDocs)
		want  []float64
	}{
		"not listed":       {host: &voiceHost{info: allSpeakers[:2], ready: allSpeakers[:2]}, want: windows},
		"no exact times":   {host: &voiceHost{info: noExact, ready: noExact}, want: windows},
		"speakers deleted": {host: &voiceHost{info: allSpeakers, ready: allSpeakers}, setup: func(d *finalDocs) { d.cleared = true }, want: windows},
		"an all-day recording": {host: &voiceHost{info: allSpeakers, ready: allSpeakers},
			setup: func(d *finalDocs) { d.meta.Kind = docwriter.KindDay }, want: windows},
		"the last try":      {host: &voiceHost{info: allSpeakers, ready: allSpeakers}, setup: func(d *finalDocs) { d.tr.FinalTries = 2 }, want: windows},
		"listed, not given": {host: &voiceHost{info: allSpeakers, ready: allSpeakers[:2]}, want: append([]float64{0}, windows...)},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newVoiceRig(t, 3*w, tc.host)
			if tc.setup != nil {
				tc.setup(rig.docs)
			}
			rig.look(t)
			if got := tc.host.starts(); !slices.Equal(got, tc.want) {
				t.Fatalf("jobs started at %v, want %v", got, tc.want)
			}
			if tr := rig.docs.transcription(); tr.State != "final" || math.Abs(tr.UsageSeconds-3*w) > 0.001 || len(rig.docs.imports) != 0 {
				t.Fatalf("state %q, %v s billed, %d timelines, want final, %v and none", tr.State, tr.UsageSeconds, len(rig.docs.imports), 3*w)
			}
		})
	}
}

// A job that stops telling voices apart keeps the speakers it told; the rest goes window by window, none of it twice.
func TestFinalPassGoesOnWithoutSpeakersOnceTheJobGivesThemUp(t *testing.T) {
	h := &voiceHost{info: allSpeakers, ready: allSpeakers, labels: func(at float64) bool { return at < 300 }}
	rig := newVoiceRig(t, 900, h)
	rig.look(t)
	if first := h.all()[0]; first.to > 660*audioRate {
		t.Fatalf("the job without labels from 300 s on was sent audio up to %.1f s", float64(first.to)/audioRate)
	}
	var sent int64
	for i, j := range h.all() {
		if j.start.Speakers != (i == 0) || j.from != sent {
			t.Fatalf("job %d starts at %.1f, speakers %v; %.1f s were sent before", i, float64(j.from)/audioRate, j.start.Speakers, float64(sent)/audioRate)
		}
		sent = j.to
	}
	if sent != 900*audioRate {
		t.Fatalf("%.1f s sent, want 900", float64(sent)/audioRate)
	}
	if voices := voicesOf(t, rig.docs); len(voices) != 60 {
		t.Fatalf("%d turns, want the 60 of the first window", len(voices))
	}
	if covered := rig.docs.imports[0].Covered; !slices.Equal(covered, [][2]float64{{0, 300}}) {
		t.Fatalf("covered = %v", covered)
	}
}

// The apps are told how far the pass is, and a try after a restart goes on from there.
func TestFinalPassTellsItsProgress(t *testing.T) {
	h := &voiceHost{info: allSpeakers[:2], ready: allSpeakers[:2], failAt: make([]float64, 20)}
	h.failAt[19] = 1 // the 20th window
	rig := newVoiceRig(t, 1200, h)
	rig.look(t)
	first := rig.docs.transcription().FinalDone
	if first < 480 || first > 19*finalWindowSeconds {
		t.Fatalf("final_done = %v after %v s", first, 19*finalWindowSeconds)
	}
	rig.start()
	var low float64 = math.Inf(1)
	h.onAudio = func(int, int64) { low = min(low, rig.docs.transcription().FinalDone) }
	rig.look(t)
	if low < first {
		t.Fatalf("final_done went back to %v from %v", low, first)
	}
}

// Each line of the transcript of record is told to the one window that has its middle.
func TestFinalPassChecksEachWindowAgainstItsLines(t *testing.T) {
	const w = finalWindowSeconds
	h := &voiceHost{info: allSpeakers[:2], ready: allSpeakers[:2]}
	rig := newVoiceRig(t, 2*w, h)
	rig.docs.record = []docwriter.Segment{{Start: 1, End: 3, Text: "a"}, {Start: w - 3, End: w + 1, Text: "b"}, {Start: w - 1, End: w + 3, Text: "c"}, {Start: 40, End: 41}}
	rig.look(t)
	var got []string
	for _, j := range h.all() {
		got = append(got, strings.Join(j.refs, ""))
	}
	if !slices.Equal(got, []string{"ab", "c"}) {
		t.Fatalf("references by window = %q", got)
	}
}
