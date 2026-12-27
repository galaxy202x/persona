package capturelive

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/kbport"
)

// oneRecordStore holds one recording's documents, as much of the store as the
// document writer needs to keep a meeting's live text.
type oneRecordStore struct {
	kbport.Store
	mu    sync.Mutex
	rev   int64
	parts map[kbdoc.DocKind][]byte
	files map[string][]byte
}

func (s *oneRecordStore) ReadSnapshot(_ context.Context, id kbdoc.DomainID, _ ...kbdoc.DocKind) (kbdoc.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rev == 0 {
		return kbdoc.Snapshot{}, &kbdoc.Error{Code: kbdoc.CodeNotFound}
	}
	snap := kbdoc.Snapshot{DomainID: id, Revision: s.rev}
	for kind, raw := range s.parts {
		snap.Parts = append(snap.Parts, kbdoc.DocPart{Kind: kind, Content: raw})
	}
	return snap, nil
}

func (s *oneRecordStore) ReadPart(_ context.Context, _ kbdoc.DomainID, kind kbdoc.DocKind) (kbdoc.DocPart, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.parts[kind] == nil {
		return kbdoc.DocPart{}, &kbdoc.Error{Code: kbdoc.CodeNotFound}
	}
	return kbdoc.DocPart{Kind: kind, Content: s.parts[kind]}, nil
}

func (s *oneRecordStore) Commit(_ context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.BaseRevision != s.rev {
		return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "base_revision"}
	}
	s.rev++
	for _, p := range c.Docs {
		s.parts[p.Kind] = p.Content
	}
	return kbdoc.CommitReceipt{DomainID: c.DomainID, Revision: s.rev}, nil
}

func (s *oneRecordStore) AuxRead(_ context.Context, _, file string) (bool, []byte, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, found := s.files[file]
	return found, raw, "", nil
}

func (s *oneRecordStore) AuxWrite(_ context.Context, _, file string, data []byte, _ string, _ bool) (string, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[file] = data
	return "", len(data), nil
}

// countedDocs is the real document writer, counting how often the fallback starts.
type countedDocs struct {
	*docwriter.Service
	starts int
}

func (d *countedDocs) StartLiveFallback(ctx context.Context, id string) (bool, error) {
	d.starts++
	return d.Service.StartLiveFallback(ctx, id)
}

// hangRig is a meeting whose audio comes at the speed it is said.
type hangRig struct {
	*liveRig
	docs  *countedDocs
	dials []time.Time // when each job was opened
	phone []segmentWire
}

func newHangRig(t *testing.T) *hangRig {
	t.Helper()
	docs := &countedDocs{Service: docwriter.New(&oneRecordStore{parts: map[kbdoc.DocKind][]byte{}, files: map[string][]byte{}})}
	r := &hangRig{liveRig: newLiveRig(t, &liveProvider{}, WithDocWriter(docs)), docs: docs}
	r.upload(t)
	return r
}

// live lets n seconds pass, each with its second of audio and a look of the sweep.
func (r *hangRig) live(t *testing.T, n int) {
	t.Helper()
	for range n {
		r.hear(1)
		if dials, _, _ := r.p.counts(); dials > len(r.dials) {
			r.dials = append(r.dials, r.s.now())
			r.job(t, dials-1)
		}
		r.p.mu.Lock()
		deaf := r.p.deaf
		r.p.mu.Unlock()
		for lt := storedLiveRun(r.s, "rec"); !deaf; <-time.After(time.Millisecond) {
			lt.mu.Lock()
			caughtUp := lt.ackedTo == lt.sentTo
			lt.mu.Unlock()
			if caughtUp {
				break
			}
		}
		r.pass(time.Second)
	}
}

// hang has the service keep its connections and acknowledge nothing from now on.
func (r *hangRig) hang() {
	r.p.mu.Lock()
	defer r.p.mu.Unlock()
	r.p.deaf = true
}

// upload stores the phone's whole text so far, with segs added.
func (r *hangRig) upload(t *testing.T, segs ...segmentWire) {
	t.Helper()
	r.phone = append(r.phone, segs...)
	rec := doJSON(t, r.s.Handler(), http.MethodPut, "/capture/recordings/rec", testToken, putRequest{
		Revision: int64(len(r.phone) + 1), StartedAt: r.s.now(), Device: "phone", Kind: "meeting", Transcription: "hub",
		Room: &roomWire{Attendance: "listener"}, Segments: r.phone,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("upload = %d %s", rec.Code, rec.Body)
	}
}

func (r *hangRig) wantState(t *testing.T, when, problem string, fallback bool, dials int) {
	t.Helper()
	st, err := r.docs.ReadRecordingState(context.Background(), "rec")
	if err != nil {
		t.Fatal(err)
	}
	if tr := st.Transcription; tr.Problem != problem || tr.Fallback != fallback {
		t.Fatalf("%s: problem = %q, fallback = %v; want %q, %v", when, tr.Problem, tr.Fallback, problem, fallback)
	}
	if len(r.dials) != dials {
		t.Fatalf("%s: %d jobs opened, want %d", when, len(r.dials), dials)
	}
}

func (r *hangRig) wantLog(t *testing.T, want ...string) {
	t.Helper()
	l, err := r.docs.ReadLiveDoc(context.Background(), "rec")
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, sg := range l.Segments {
		got = append(got, sg.Source+": "+sg.Text)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("live log = %q, want %q", got, want)
	}
}

// A service that keeps its connections but takes no audio is noticed a minute
// after it stopped, when another job may be opened at once. It is a problem all
// the same: the phone's text fills in, also when the next jobs hang too, until
// the hub's next sentence.
func TestAServiceThatHangsIsAProblemAtTheSpeedOfSpeech(t *testing.T) {
	for name, worked := range map[string]int{"from the first job's start": 0, "after 90 s that went well": 90} {
		t.Run(name, func(t *testing.T) {
			r := newHangRig(t)
			at := func(from, to int, text string) segmentWire {
				return segmentWire{Start: float64(worked + from), End: float64(worked + to), Text: text}
			}
			say := func(sg segmentWire) {
				r.p.session(t, len(r.dials)-1).frames <- wire.TranscriptionFrame{Type: wire.TFSentence, Start: &sg.Start, End: &sg.End, Text: &sg.Text}
			}
			var log []string
			if worked > 0 {
				r.live(t, worked)
				say(segmentWire{Start: 0, End: 2, Text: "before it hung"})
				r.w.waitEvent(t, "line")
				log = append(log, "hub: before it hung")
			}
			r.hang()
			r.upload(t, at(10, 12, "the phone's first"))

			r.live(t, 60)
			r.wantState(t, "before it is given up", "", false, 1)
			r.live(t, 1)
			r.wantState(t, "given up", problemFailed, false, 1)
			r.live(t, 29)
			r.wantState(t, "29 s later, with the next job open", problemFailed, false, 2)
			r.wantLog(t, log...)
			r.live(t, 1)
			r.wantState(t, "30 s later", problemFailed, true, 2)
			log = append(log, "device: the phone's first")
			r.wantLog(t, log...)

			r.live(t, 40) // the second job was given up as well, and a third one opened
			r.wantState(t, "the next job hung too", problemFailed, true, 3)
			r.upload(t, at(70, 72, "the phone's second"))
			log = append(log, "device: the phone's second")
			r.wantLog(t, log...)
			if r.docs.starts != 1 {
				t.Errorf("the fallback was started %d times, want once", r.docs.starts)
			}
			for i := 1; i < len(r.dials); i++ {
				if apart := r.dials[i].Sub(r.dials[i-1]); apart < time.Minute {
					t.Errorf("jobs %d and %d were opened %s apart, want a minute at least", i, i+1, apart)
				}
			}

			say(at(70, 73, "the phone's second, as the hub heard it"))
			say(at(128, 130, "the hub is back"))
			r.wantProblem(t, problemFailed) // told once, however many jobs hung
			r.wantProblem(t, "")
			if ev := r.w.waitEvent(t, "line"); ev.N != len(log) || ev.Text != "the hub is back" {
				t.Errorf("line = %+v, want the hub's new sentence at %d", ev, len(log))
			}
			r.upload(t, at(128, 130, "back, as the phone heard it"), at(140, 142, "the phone's later"))
			r.wantState(t, "back", "", false, 3)
			r.wantLog(t, append(log, "hub: the hub is back")...)
		})
	}
}
