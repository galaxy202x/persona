package capturelive

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona/sdk/go/wire"
)

// dialFeed opens the capture feed with the bearer token.
func dialFeed(t *testing.T, s *Service, id string) *wsClient {
	t.Helper()
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/capture/recordings/" + id + "/feed"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader: map[string][]string{"Authorization": {"Bearer " + testToken}},
	})
	if err != nil {
		t.Fatalf("dial feed: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return &wsClient{t: t, conn: conn}
}

func readFeedEvent(t *testing.T, c *wsClient) feedEvent {
	t.Helper()
	_, raw := c.readRaw()
	var ev feedEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		t.Fatalf("decode event %q: %v", raw, err)
	}
	return ev
}

// TestFeedReadyAndEndFlush verifies the OpenFeed frame protocol: ready on
// connect, start accepted, end flushes final line + ack and closes 1000.
func TestFeedReadyAndEndFlush(t *testing.T) {
	s, _, docs := newTestService(t)
	docs.live = map[string][]docwriter.LiveSegment{"rec-feed": {{Start: 0, End: 1, Text: "before the feed"}}}

	c := dialFeed(t, s, "rec-feed")
	ready := readFeedEvent(t, c)
	if ready.Type != "ready" || ready.Next != 1 {
		t.Fatalf("ready = %+v", ready)
	}
	docs.mu.Lock()
	docs.live["rec-feed"] = append(docs.live["rec-feed"],
		docwriter.LiveSegment{Start: 1, End: 2, Text: "the phone's", Source: "device"}, docwriter.LiveSegment{Start: 1, End: 2, Text: "final"})
	docs.mu.Unlock()
	c.writeText(`{"type":"start"}`)
	c.writeText(`{"type":"end","at":2.5}`)
	texts, status := c.collectUntilClose()
	if status != websocket.StatusNormalClosure {
		t.Fatalf("feed close status %v texts=%v", status, texts)
	}
	var sawLine, sawAck bool
	for _, raw := range texts {
		var ev feedEvent
		_ = json.Unmarshal([]byte(raw), &ev)
		if ev.Type == "line" {
			if ev.Text != "final" || ev.N != 2 {
				t.Errorf("line = %+v, want only the final one, at 2", ev)
			}
			sawLine = true
		}
		if ev.Type == "ack" && ev.At == 2.5 {
			sawAck = true
		}
	}
	if !sawLine || !sawAck {
		t.Fatalf("missing flush line/ack: %v", texts)
	}
}

// TestFeedBinaryAudioPersistsAndAcks verifies feed Audio() binary frames go
// through AudioStore and get an ack after durable sync.
// The stop is looked for only once EndFeeds would reach the feed, so none falls between the two.
func TestFeedLooksForAStopOnceItCanBeTold(t *testing.T) {
	var s *Service
	known := make(chan bool, 1)
	s, _, _ = newTestService(t, WithStopped(func(_ context.Context, id string) bool {
		known <- s.hasActiveFeed(id)
		return true
	}))
	if ev := readFeedEvent(t, dialFeed(t, s, "rec-1")); ev.Type != "error" || ev.Code != codeRecordingStopped || !ev.Fatal {
		t.Errorf("the bot was told %+v, want to leave", ev)
	}
	if !<-known {
		t.Error("the stop was looked for before the feed could be told of one")
	}
}

func TestFeedBinaryAudioPersistsAndAcks(t *testing.T) {
	s, audio, _ := newTestService(t)
	c := dialFeed(t, s, "rec-audio")
	ready := readFeedEvent(t, c)
	if ready.Type != "ready" {
		t.Fatalf("ready %+v", ready)
	}
	pcm := []byte{1, 0, 2, 0, 3, 0}
	c.writeBinary(pcm)
	ev := readFeedEvent(t, c)
	if ev.Type != "ack" || ev.At != float64(len(pcm)/2)/audioRate {
		t.Fatalf("ack = %+v", ev)
	}
	if audio.lenBytes("rec-audio") != len(pcm) {
		t.Fatalf("audio not persisted: %d bytes", audio.lenBytes("rec-audio"))
	}
}

// TestFeedResumeContinuesAtConfirmedSampleOffset reproduces the reconnect
// defect: ready advertises N samples and the Core client resumes there, so the
// server's first binary append and ack must also use N, not zero.
func TestFeedResumeContinuesAtConfirmedSampleOffset(t *testing.T) {
	s, audio, _ := newTestService(t)
	const resumeSamples = int64(16000)
	if _, err := audio.Append(context.Background(), "rec-resume", 0, make([]byte, resumeSamples*2)); err != nil {
		t.Fatalf("seed audio: %v", err)
	}

	c := dialFeed(t, s, "rec-resume")
	ready := readFeedEvent(t, c)
	wantFrom := float64(resumeSamples) / audioRate
	if ready.Type != "ready" || ready.From != wantFrom {
		t.Fatalf("ready = %+v, want type=ready from=%v", ready, wantFrom)
	}

	pcm := []byte{1, 0, 2, 0, 3, 0}
	c.writeBinary(pcm)
	ack := readFeedEvent(t, c)
	wantPos := resumeSamples + int64(len(pcm)/2)
	if ack.Type != "ack" || ack.At != float64(wantPos)/audioRate {
		t.Fatalf("ack = %+v, want type=ack at=%v", ack, float64(wantPos)/audioRate)
	}
	call, ok := audio.lastAppend("rec-resume")
	if !ok {
		t.Fatal("no audio append recorded")
	}
	if call.from != resumeSamples {
		t.Fatalf("append from = %d, want resume offset %d", call.from, resumeSamples)
	}
	if len(call.pcm) != len(pcm) {
		t.Fatalf("append pcm bytes = %d, want %d", len(call.pcm), len(pcm))
	}
}

// TestFeedBadAudioFrameCloses1008 verifies odd/oversize binary on the feed.
func TestFeedBadAudioFrameCloses1008(t *testing.T) {
	s, _, _ := newTestService(t)
	c := dialFeed(t, s, "rec-bad")
	_ = readFeedEvent(t, c)
	c.writeBinary(make([]byte, maxAudioFrame+2))
	ev := readFeedEvent(t, c)
	if ev.Type != "error" || ev.Code != codeBadFrame || !ev.Fatal {
		t.Fatalf("error event = %+v", ev)
	}
	if st := c.readClose(); st != websocket.StatusPolicyViolation {
		t.Fatalf("status %v want 1008", st)
	}
}

// TestFeedRequiresAuth verifies unauthenticated feed dial is rejected.
func TestFeedRequiresAuth(t *testing.T) {
	s, _, _ := newTestService(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/capture/recordings/r/feed"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := websocket.Dial(ctx, url, nil); err == nil {
		t.Fatal("unauthenticated feed dial succeeded")
	}
}

// TestFeedQuiesceRefuses verifies BeginQuiesce closes new feed admission with
// 503 at the HTTP upgrade stage.
func TestFeedQuiesceRefuses(t *testing.T) {
	s, _, _ := newTestService(t)
	s.BeginQuiesce()
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/capture/recordings/r/feed"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader: map[string][]string{"Authorization": {"Bearer " + testToken}},
	})
	if err == nil {
		t.Fatal("quiescing feed dial succeeded")
	}
	if resp != nil && resp.StatusCode != 503 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

// TestFeedControlFramesDoNotCrash covers seek/role/speaking/can_speak.
func TestFeedControlFramesDoNotCrash(t *testing.T) {
	s, _, _ := newTestService(t)
	c := dialFeed(t, s, "rec-ctrl")
	_ = readFeedEvent(t, c)
	for _, frame := range []string{
		`{"type":"start"}`,
		`{"type":"seek","at":3.5}`,
		`{"type":"role","at":4,"attendance":"participant"}`,
		`{"type":"speaking","at":5,"on":true,"text":"answer"}`,
		`{"type":"can_speak","on":true}`,
		`{"type":"speak_unavailable","reason":"realtime_refused"}`,
	} {
		c.writeText(frame)
	}
	c.writeText(`{"type":"end","at":6}`)
	_, status := c.collectUntilClose()
	if status != websocket.StatusNormalClosure {
		t.Fatalf("status %v", status)
	}
}

type blockingAudioStore struct {
	*fakeAudio
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingAudioStore) Append(ctx context.Context, id string, from int64, pcm []byte) (audioState, error) {
	b.once.Do(func() {
		close(b.entered)
		<-b.release
	})
	return b.fakeAudio.Append(ctx, id, from, pcm)
}

type blockingLiveSession struct {
	mu        sync.Mutex
	sentAudio int
	closed    bool
	closedCh  chan struct{}
	closeOnce sync.Once
	audioCh   chan struct{}
	audioOnce sync.Once
}

func newBlockingLiveSession() *blockingLiveSession {
	return &blockingLiveSession{
		closedCh: make(chan struct{}),
		audioCh:  make(chan struct{}),
	}
}

func (s *blockingLiveSession) Send(_ context.Context, f wire.TranscriptionFrame) error {
	if f.Type == wire.TFEnd {
		s.closeOnce.Do(func() { close(s.closedCh) })
	}
	return nil
}
func (s *blockingLiveSession) SendAudio(_ context.Context, _ []byte) error {
	s.mu.Lock()
	s.sentAudio++
	s.mu.Unlock()
	s.audioOnce.Do(func() { close(s.audioCh) })
	return nil
}
func (s *blockingLiveSession) Read(ctx context.Context) (wire.TranscriptionFrame, error) {
	select {
	case <-s.closedCh:
		return wire.TranscriptionFrame{}, context.Canceled
	case <-ctx.Done():
		return wire.TranscriptionFrame{}, ctx.Err()
	}
}
func (s *blockingLiveSession) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.closeOnce.Do(func() { close(s.closedCh) })
	return nil
}

type countingTranscriber struct {
	dials    atomic.Int32
	newSess  func() TranscriptionSession
	mu       sync.Mutex
	sessions []*blockingLiveSession
}

func (c *countingTranscriber) Dial(context.Context) (TranscriptionSession, error) {
	c.dials.Add(1)
	s := newBlockingLiveSession()
	c.mu.Lock()
	c.sessions = append(c.sessions, s)
	c.mu.Unlock()
	return s, nil
}

func TestEndFeedsRejectsPostStopAudioAndSerializesInFlightAppend(t *testing.T) {
	t.Run("post-stop binary frames are not appended and do not redial live transcription", func(t *testing.T) {
		s, audio, _ := newTestService(t)
		tr := &countingTranscriber{}
		s.transcriber = tr

		c := dialFeed(t, s, "rec-stop-post")
		_ = readFeedEvent(t, c)

		pcm1 := []byte{1, 0, 2, 0}
		c.writeBinary(pcm1)
		if ack := readFeedEvent(t, c); ack.Type != "ack" {
			t.Fatalf("first ack = %+v", ack)
		}
		if tr.dials.Load() != 1 {
			t.Fatalf("initial dials = %d, want 1", tr.dials.Load())
		}

		// Hub stops the recording: EndFeeds followed by CloseLiveTranscription (exact stopPhoneAudio order).
		s.EndFeeds("rec-stop-post", codeRecordingStopped)
		stillActive := s.hasActiveFeed("rec-stop-post")
		if err := s.CloseLiveTranscription(context.Background(), "rec-stop-post"); err != nil {
			t.Fatalf("CloseLiveTranscription: %v", err)
		}

		// Peer had another frame in flight before processing the server close handshake.
		pcm2 := []byte{3, 0, 4, 0, 5, 0}
		writeCtx, cancelWrite := context.WithTimeout(context.Background(), 2*time.Second)
		_ = c.conn.Write(writeCtx, websocket.MessageBinary, pcm2)
		cancelWrite()

		texts, _ := c.collectUntilClose()
		sawFatal := false
		for _, raw := range texts {
			var ev feedEvent
			_ = json.Unmarshal([]byte(raw), &ev)
			if ev.Type == "error" && ev.Code == codeRecordingStopped && ev.Fatal {
				sawFatal = true
			}
			if ev.Type == "ack" {
				t.Errorf("forged post-stop ack after fatal error: %v", texts)
			}
		}
		if !sawFatal {
			t.Errorf("missing fatal recording_stopped error: %v", texts)
		}
		if stillActive {
			t.Error("hasActiveFeed remained true after EndFeeds returned")
		}
		if got := audio.lenBytes("rec-stop-post"); got != len(pcm1) {
			t.Errorf("post-stop audio persisted: got %d bytes, want %d", got, len(pcm1))
		}
		if dials := tr.dials.Load(); dials != 1 {
			t.Errorf("post-stop audio redialed live transcription: dials = %d, want 1", dials)
		}
	})

	t.Run("in-flight append finishes before EndFeeds returns so CloseLiveTranscription closes its job", func(t *testing.T) {
		s, rawAudio, _ := newTestService(t)
		gated := &blockingAudioStore{
			fakeAudio: rawAudio,
			entered:   make(chan struct{}),
			release:   make(chan struct{}),
		}
		s.audio = gated
		tr := &countingTranscriber{}
		s.transcriber = tr

		c := dialFeed(t, s, "rec-stop-inflight")
		_ = readFeedEvent(t, c)

		c.writeBinary([]byte{1, 0, 2, 0})
		select {
		case <-gated.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for acceptFeedAudio to enter Append")
		}

		stopped := make(chan struct{})
		go func() {
			s.EndFeeds("rec-stop-inflight", codeRecordingStopped)
			_ = s.CloseLiveTranscription(context.Background(), "rec-stop-inflight")
			close(stopped)
		}()

		// Give EndFeeds a brief window to prove it does not return while Append is still blocked.
		probe := time.NewTimer(40 * time.Millisecond)
		select {
		case <-stopped:
			probe.Stop()
			close(gated.release)
			t.Fatal("EndFeeds + CloseLiveTranscription returned while acceptFeedAudio was still in flight")
		case <-probe.C:
		}

		close(gated.release)
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for EndFeeds + CloseLiveTranscription")
		}

		// CloseLiveTranscription must have seen and closed the live run opened by the in-flight frame.
		tr.mu.Lock()
		sessions := append([]*blockingLiveSession(nil), tr.sessions...)
		tr.mu.Unlock()
		if len(sessions) != 1 {
			t.Fatalf("dials = %d, want 1", len(sessions))
		}
		sessions[0].mu.Lock()
		closed := sessions[0].closed
		sessions[0].mu.Unlock()
		if !closed {
			t.Fatal("live transcription session opened by in-flight frame was left open after EndFeeds + CloseLiveTranscription")
		}
	})

	t.Run("concurrent EndFeeds callers both wait for in-flight append before returning", func(t *testing.T) {
		s, rawAudio, _ := newTestService(t)
		gated := &blockingAudioStore{
			fakeAudio: rawAudio,
			entered:   make(chan struct{}),
			release:   make(chan struct{}),
		}
		s.audio = gated
		tr := &countingTranscriber{}
		s.transcriber = tr

		c := dialFeed(t, s, "rec-stop-concurrent")
		_ = readFeedEvent(t, c)

		c.writeBinary([]byte{1, 0, 2, 0})
		select {
		case <-gated.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for acceptFeedAudio to enter Append")
		}

		firstDone := make(chan struct{})
		go func() {
			s.EndFeeds("rec-stop-concurrent", codeRecordingStopped)
			_ = s.CloseLiveTranscription(context.Background(), "rec-stop-concurrent")
			close(firstDone)
		}()

		// Wait until the first EndFeeds has marked the feed stopping (so hasActiveFeed is false).
		waitDeadline := time.NewTimer(5 * time.Second)
		waitTick := time.NewTicker(2 * time.Millisecond)
		for s.hasActiveFeed("rec-stop-concurrent") {
			select {
			case <-waitTick.C:
			case <-waitDeadline.C:
				waitTick.Stop()
				close(gated.release)
				t.Fatal("hasActiveFeed stayed true while first EndFeeds was waiting on in-flight append")
			}
		}
		waitTick.Stop()
		waitDeadline.Stop()

		// A concurrent second EndFeeds (e.g., stopIfGone racing stopPhoneAudio) must ALSO block
		// until acceptFeedAudio completes rather than returning early with an empty map snapshot.
		secondDone := make(chan struct{})
		go func() {
			s.EndFeeds("rec-stop-concurrent", codeRecordingStopped)
			_ = s.CloseLiveTranscription(context.Background(), "rec-stop-concurrent")
			close(secondDone)
		}()

		probe := time.NewTimer(40 * time.Millisecond)
		select {
		case <-firstDone:
			probe.Stop()
			close(gated.release)
			t.Fatal("first EndFeeds returned while acceptFeedAudio was still in flight")
		case <-secondDone:
			probe.Stop()
			close(gated.release)
			t.Fatal("second concurrent EndFeeds returned while acceptFeedAudio was still in flight")
		case <-probe.C:
		}

		close(gated.release)
		for _, ch := range []chan struct{}{firstDone, secondDone} {
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for concurrent EndFeeds + CloseLiveTranscription")
			}
		}

		if s.hasActiveFeed("rec-stop-concurrent") {
			t.Fatal("hasActiveFeed remained true after concurrent EndFeeds completed")
		}
		tr.mu.Lock()
		sessions := append([]*blockingLiveSession(nil), tr.sessions...)
		tr.mu.Unlock()
		if len(sessions) != 1 {
			t.Fatalf("dials = %d, want 1", len(sessions))
		}
		sessions[0].mu.Lock()
		closed := sessions[0].closed
		sessions[0].mu.Unlock()
		if !closed {
			t.Fatal("live transcription session was left open after concurrent EndFeeds + CloseLiveTranscription")
		}
	})
}
