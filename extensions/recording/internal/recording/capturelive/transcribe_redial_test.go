package capturelive

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/transcribeport"
)

// liveProvider stands in for the transcription service. Like the real one it
// counts a job's audio from the start frame's at, moves with seek, and answers
// end with the job's last sentence and done.
type liveProvider struct {
	mu       sync.Mutex
	dialErr  error
	sendErr  error
	silent   bool // never answers end
	mute     bool // never answers start
	deaf     bool // acknowledges no audio
	sessions []*providerSession
	dials    int
	open     int
	mostOpen int
}

type providerSession struct {
	p      *liveProvider
	frames chan wire.TranscriptionFrame
	closed chan struct{}
	once   sync.Once

	sent    []wire.TranscriptionFrame // under p.mu
	from    int64                     // under p.mu: where the sentence being heard began
	at      int64                     // under p.mu: the end of the audio heard
	samples int64                     // under p.mu
}

func (p *liveProvider) Dial(ctx context.Context) (TranscriptionSession, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dials++
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if p.dialErr != nil {
		return nil, p.dialErr
	}
	p.open++
	p.mostOpen = max(p.mostOpen, p.open)
	sess := &providerSession{p: p, frames: make(chan wire.TranscriptionFrame, 1024), closed: make(chan struct{})}
	p.sessions = append(p.sessions, sess)
	return sess, nil
}

func (s *providerSession) Send(_ context.Context, f wire.TranscriptionFrame) error {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	s.sent = append(s.sent, f)
	switch f.Type {
	case wire.TFStart, wire.TFSeek:
		if f.At != nil {
			s.from = int64(*f.At * audioRate)
			s.at = s.from
		}
		if f.Type == wire.TFStart && !s.p.mute {
			s.frames <- wire.TranscriptionFrame{Type: wire.TFReady}
		}
	case wire.TFEnd:
		if s.p.silent {
			return nil
		}
		if s.at > s.from {
			s.frames <- wire.TranscriptionFrame{Type: wire.TFSentence, Text: wire.F("last words"),
				Start: wire.F(float64(s.from) / audioRate), End: wire.F(float64(s.at) / audioRate)}
		}
		s.frames <- wire.TranscriptionFrame{Type: wire.TFDone}
	}
	return nil
}

func (s *providerSession) SendAudio(_ context.Context, pcm []byte) error {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	if s.p.sendErr != nil {
		return s.p.sendErr
	}
	s.at += int64(len(pcm) / 2)
	s.samples += int64(len(pcm) / 2)
	if !s.p.deaf {
		select {
		case s.frames <- wire.TranscriptionFrame{Type: wire.TFAck, At: wire.F(float64(s.at) / audioRate)}:
		case <-s.closed:
		}
	}
	return nil
}

func (s *providerSession) Read(ctx context.Context) (wire.TranscriptionFrame, error) {
	select {
	case f := <-s.frames:
		return f, nil
	case <-s.closed:
		return wire.TranscriptionFrame{}, errors.New("closed")
	case <-ctx.Done():
		return wire.TranscriptionFrame{}, ctx.Err()
	}
}

func (s *providerSession) Close() error {
	s.once.Do(func() {
		s.p.mu.Lock()
		s.p.open--
		s.p.mu.Unlock()
		close(s.closed)
	})
	return nil
}

func (p *liveProvider) counts() (dials, open, mostOpen int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dials, p.open, p.mostOpen
}

func (p *liveProvider) session(t *testing.T, n int) *providerSession {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if n >= len(p.sessions) {
		t.Fatalf("transcription sessions = %d, want more than %d", len(p.sessions), n)
	}
	return p.sessions[n]
}

func (s *providerSession) frame(t *testing.T, typ string) wire.TranscriptionFrame {
	t.Helper()
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	i := slices.IndexFunc(s.sent, func(f wire.TranscriptionFrame) bool { return f.Type == typ })
	if i < 0 {
		t.Fatalf("no %s frame in %+v", typ, s.sent)
	}
	return s.sent[i]
}

func waitClosed(t *testing.T, s *providerSession) {
	t.Helper()
	select {
	case <-s.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the transcription connection was not closed")
	}
}

// speak sends n frames of 100 ms and waits for each one's durable ack.
func speak(t *testing.T, c *wsClient, n int) {
	t.Helper()
	for range n {
		c.writeBinary(make([]byte, audioRate/10*2))
		if _, raw := c.readRaw(); !containsAck(raw) {
			t.Fatalf("audio was not acknowledged: %s", raw)
		}
	}
}

func openAudio(t *testing.T, s *Service, id string) *wsClient {
	t.Helper()
	c := dialWS(t, s, "/capture/audio/"+id)
	c.writeText(`{"type":"start"}`)
	_, _ = c.readRaw()
	return c
}

func liveLines(s *Service, id string) []liveSegment {
	s.recMu.RLock()
	defer s.recMu.RUnlock()
	if st := s.recs[id]; st != nil {
		return slices.Clone(st.live)
	}
	return nil
}

func waitLines(t *testing.T, s *Service, w *eventWaiter, id string, n int) []liveSegment {
	t.Helper()
	for len(liveLines(s, id)) < n {
		w.waitEvent(t, "line")
	}
	return liveLines(s, id)
}

func TestUnreachableServiceIsNotDialedForEveryFrame(t *testing.T) {
	p := &liveProvider{dialErr: errors.New("connection refused")}
	s, audio, _ := newTestService(t, WithTranscriber(p))
	speak(t, openAudio(t, s, "rec"), 20)
	if dials, _, _ := p.counts(); dials != 1 {
		t.Fatalf("dials for 20 frames = %d, want 1", dials)
	}
	if got := audio.lenBytes("rec"); got != 20*audioRate/10*2 {
		t.Fatalf("stored audio = %d bytes, want all 20 frames", got)
	}
}

func TestBrokenConnectionIsClosedAndNotDialedForEveryFrame(t *testing.T) {
	for name, breakIt := range map[string]func(*liveProvider, *providerSession){
		"fatal error": func(_ *liveProvider, sess *providerSession) {
			sess.frames <- wire.TranscriptionFrame{Type: wire.TFError, Code: wire.TEUpstreamBusy, Fatal: true}
		},
		"ended by the service": func(_ *liveProvider, sess *providerSession) {
			sess.frames <- wire.TranscriptionFrame{Type: wire.TFDone}
		},
		"audio refused": func(p *liveProvider, _ *providerSession) {
			p.mu.Lock()
			p.sendErr = errors.New("broken pipe")
			p.mu.Unlock()
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := &liveProvider{}
			s, audio, _ := newTestService(t, WithTranscriber(p))
			c := openAudio(t, s, "rec")
			speak(t, c, 1)
			first := p.session(t, 0)
			breakIt(p, first)
			if name != "audio refused" {
				waitClosed(t, first)
			}
			speak(t, c, 20)
			waitClosed(t, first)
			if dials, open, _ := p.counts(); dials != 1 || open != 0 {
				t.Fatalf("dials = %d, open = %d after 20 more frames; want 1 and 0", dials, open)
			}
			if got := audio.lenBytes("rec"); got != 21*audioRate/10*2 {
				t.Fatalf("stored audio = %d bytes, want all 21 frames", got)
			}
		})
	}
}

// A pause ends the job; the next one starts where the audio goes on, so its
// sentences follow the earlier ones.
func TestSentencesKeepRecordingTimeAcrossJobs(t *testing.T) {
	p := &liveProvider{}
	w := newEventWaiter()
	s, _, _ := newTestService(t, WithTranscriber(p), WithLiveEventSink(w.sink))
	c := openAudio(t, s, "rec")
	speak(t, c, 10)
	if n := s.SweepIdleLiveTranscriptions(context.Background(), time.Now().Add(time.Hour), nil, 0, 0); n != 1 {
		t.Fatalf("idle jobs ended = %d, want 1", n)
	}
	speak(t, c, 10)
	c.writeText(`{"type":"end"}`)
	if _, status := c.collectUntilClose(); status != websocket.StatusNormalClosure {
		t.Fatalf("close status = %v", status)
	}
	got := waitLines(t, s, w, "rec", 2)
	if len(got) != 2 || got[0].Start != 0 || got[0].End != 1 || got[1].Start != 1 || got[1].End != 2 {
		t.Fatalf("lines = %+v, want 0-1 s and 1-2 s", got)
	}
	if _, open, most := p.counts(); open != 0 || most != 1 {
		t.Fatalf("connections open = %d, at most %d at once; want 0 and 1", open, most)
	}
}

// Audio sent again is not transcribed, or paid for, again; a jump forward
// reaches the job as a seek.
func TestHeardAudioIsNotTranscribedAgain(t *testing.T) {
	p := &liveProvider{}
	s, _, _ := newTestService(t, WithTranscriber(p))
	c := openAudio(t, s, "rec")
	speak(t, c, 10)
	c.writeText(`{"type":"seek","at":0.5}`)
	speak(t, c, 6)
	sess := p.session(t, 0)
	p.mu.Lock()
	samples, at := sess.samples, sess.at
	p.mu.Unlock()
	if want := int64(1.1 * audioRate); samples != want || at != want {
		t.Fatalf("job heard %d samples up to %d, want %d once", samples, at, want)
	}
	c.writeText(`{"type":"seek","at":3}`)
	speak(t, c, 1)
	if f := sess.frame(t, wire.TFSeek); f.At == nil || *f.At != 3 {
		t.Fatalf("seek = %+v, want 3 s", f)
	}
}

func TestEndKeepsTheLastSentence(t *testing.T) {
	for name, end := range map[string]func(*testing.T, *Service, *fakeDocs){
		"audio socket": func(t *testing.T, s *Service, _ *fakeDocs) {
			c := openAudio(t, s, "rec")
			speak(t, c, 10)
			c.writeText(`{"type":"end"}`)
			_, _ = c.collectUntilClose()
		},
		"feed": func(t *testing.T, s *Service, _ *fakeDocs) {
			c := dialFeed(t, s, "rec")
			_ = readFeedEvent(t, c)
			speak(t, c, 10)
			c.writeText(`{"type":"end"}`)
			_, _ = c.collectUntilClose()
		},
		"stop": func(t *testing.T, s *Service, docs *fakeDocs) {
			docs.stopOut = &docwriter.WriteOutcome{Status: docwriter.StatusStored, Changed: true, Stopped: true, Complete: true}
			speak(t, openAudio(t, s, "rec"), 10)
			rec := doJSON(t, s.Handler(), http.MethodPost, "/capture/recordings/rec/stop", testToken, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("stop = %d %s", rec.Code, rec.Body)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := &liveProvider{}
			w := newEventWaiter()
			s, _, docs := newTestService(t, WithTranscriber(p), WithLiveEventSink(w.sink))
			end(t, s, docs)
			got := waitLines(t, s, w, "rec", 1)
			if got[0].Text != "last words" || got[0].End != 1 {
				t.Fatalf("lines = %+v, want the last sentence", got)
			}
			waitClosed(t, p.session(t, 0))
		})
	}
}

// testClock is the service's clock, moved by the test.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock(s *Service) *testClock {
	c := &testClock{now: time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)}
	s.now = func() time.Time {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.now
	}
	return c
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func TestRedialWait(t *testing.T) {
	refuse := func(p *liveProvider, err error) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.dialErr = err
	}
	hangUp := wire.TranscriptionFrame{Type: wire.TFDone}
	fatal := wire.TranscriptionFrame{Type: wire.TFError, Code: wire.TEUpstreamFailed, Fatal: true}
	for name, tc := range map[string]struct {
		lasted time.Duration // how long the first job ran; none was opened when it is 0
		broke  wire.TranscriptionFrame
		wait   time.Duration
	}{
		"not opened":             {wait: time.Minute},
		"fatal after an hour":    {lasted: time.Hour, broke: fatal, wait: time.Minute},
		"dropped after 20 s":     {lasted: 20 * time.Second, broke: hangUp, wait: 40 * time.Second},
		"dropped after 1 minute": {lasted: time.Minute, broke: hangUp},
	} {
		t.Run(name, func(t *testing.T) {
			p := &liveProvider{}
			s, _, _ := newTestService(t, WithTranscriber(p))
			clock := newTestClock(s)
			var pos int64
			frame := func() {
				s.writeLiveAudio(context.Background(), "rec", pos, make([]byte, 3200))
				pos += 1600
			}
			if tc.lasted == 0 {
				refuse(p, errors.New("connection refused"))
				frame()
				refuse(p, nil)
			} else {
				frame()
				clock.add(tc.lasted)
				first := p.session(t, 0)
				first.frames <- tc.broke
				waitClosed(t, first)
			}
			if tc.wait > 0 {
				clock.add(tc.wait - time.Second)
				for range 20 {
					frame()
				}
				if dials, _, _ := p.counts(); dials != 1 {
					t.Fatalf("dials before the wait was over = %d, want 1", dials)
				}
				clock.add(time.Second)
			}
			at := float64(pos) / audioRate
			for range 20 {
				frame()
			}
			dials, open, most := p.counts()
			if dials != 2 || open != 1 || most != 1 {
				t.Fatalf("dials = %d, open = %d, at most %d at once; want 2, 1, 1", dials, open, most)
			}
			p.mu.Lock()
			sess := p.sessions[len(p.sessions)-1]
			p.mu.Unlock()
			if start := sess.frame(t, wire.TFStart); start.At == nil || *start.At != at {
				t.Fatalf("start = %+v, want at %v s", start, at)
			}
		})
	}
}

// The phone and a capture feed may both bring audio when the wait is over.
func TestOneCallerRedials(t *testing.T) {
	p := &liveProvider{dialErr: errors.New("connection refused")}
	s, _, _ := newTestService(t, WithTranscriber(p))
	clock := newTestClock(s)
	s.writeLiveAudio(context.Background(), "rec", 0, make([]byte, 3200))
	p.mu.Lock()
	p.dialErr = nil
	p.mu.Unlock()
	clock.add(time.Minute)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() { s.writeLiveAudio(context.Background(), "rec", int64(1600*(i+1)), make([]byte, 3200)) })
	}
	wg.Wait()
	if dials, open, _ := p.counts(); dials != 2 || open != 1 {
		t.Fatalf("dials = %d, open = %d; want one redial", dials, open)
	}
}

func TestPhoneLeavingIsNotAFailedService(t *testing.T) {
	p := &liveProvider{}
	s, _, _ := newTestService(t, WithTranscriber(p))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.writeLiveAudio(ctx, "rec", 0, make([]byte, 3200))
	if _, open, _ := p.counts(); open != 1 {
		t.Fatalf("open connections = %d, want 1", open)
	}
}

func TestSilentServiceIsReleasedAfterTheEndWait(t *testing.T) {
	p := &liveProvider{silent: true}
	s, _, _ := newTestService(t, WithTranscriber(p))
	s.writeLiveAudio(context.Background(), "rec", 0, make([]byte, 3200))
	sess := p.session(t, 0)
	lt := storedLiveRun(s, "rec")

	closed := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { closed <- s.CloseLiveTranscription(ctx, "rec") }()
	for !lt.finishing() {
		select {
		case err := <-closed:
			t.Fatalf("closed before the last sentence could come: %v", err)
		case <-time.After(time.Millisecond):
		}
	}
	// Audio that comes meanwhile neither reaches the ended job nor opens another.
	s.writeLiveAudio(context.Background(), "rec", 1600, make([]byte, 3200))
	if dials, _, _ := p.counts(); dials != 1 {
		t.Fatalf("dials while the job was finishing = %d, want 1", dials)
	}
	cancel()
	<-closed
	waitClosed(t, sess)

	s.liveEndWait = 10 * time.Millisecond
	s.writeLiveAudio(context.Background(), "rec", 3200, make([]byte, 3200))
	if err := s.CloseLiveTranscription(context.Background(), "rec"); err != nil {
		t.Fatalf("close after the wait: %v", err)
	}
	waitClosed(t, p.session(t, 1))
	if lt := storedLiveRun(s, "rec"); lt != nil {
		t.Fatal("the ended run was kept")
	}
}

// Over the real client: the start frame's hints, and an end the service answers.
func TestLiveJobOverTheBridge(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	starts := make(chan string, 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		reply := func(f wire.TranscriptionFrame) {
			raw, _ := json.Marshal(f)
			_ = c.Write(r.Context(), websocket.MessageText, raw)
		}
		for {
			typ, raw, err := c.Read(r.Context())
			if err != nil {
				return
			}
			var f wire.TranscriptionFrame
			if typ == websocket.MessageText {
				_ = json.Unmarshal(raw, &f)
			}
			switch f.Type {
			case wire.TFStart:
				starts <- string(raw)
				reply(wire.TranscriptionFrame{Type: wire.TFReady})
			case wire.TFEnd:
				reply(wire.TranscriptionFrame{Type: wire.TFSentence, Start: wire.F(2.0), End: wire.F(2.1), Text: wire.F("bye")})
				reply(wire.TranscriptionFrame{Type: wire.TFDone})
				_ = c.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	client, err := transcribeport.New(socket, "token")
	if err != nil {
		t.Fatal(err)
	}
	s, _, _ := newTestService(t, WithTranscriptionClient(client),
		WithLiveHints(func(_ context.Context, id string) (string, []string) { return "zh-CN", []string{id, "Persona"} }))
	s.writeLiveAudio(context.Background(), "rec", 2*audioRate, make([]byte, 3200))
	if got, want := <-starts, `{"type":"start","mode":"live","language":"zh-CN","glossary":["rec","Persona"],"at":2}`; got != want {
		t.Fatalf("start = %s, want %s", got, want)
	}
	if err := s.CloseLiveTranscription(context.Background(), "rec"); err != nil {
		t.Fatalf("close: %v", err)
	}
	if got := liveLines(s, "rec"); len(got) != 1 || got[0].Text != "bye" {
		t.Fatalf("lines = %+v, want the last sentence", got)
	}
}
