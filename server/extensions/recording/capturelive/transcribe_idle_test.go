package capturelive

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type blockingTestSession struct {
	closed atomic.Bool
}

func (s *blockingTestSession) Send(context.Context, wire.TranscriptionFrame) error { return nil }
func (s *blockingTestSession) SendAudio(context.Context, []byte) error             { return nil }
func (s *blockingTestSession) Read(ctx context.Context) (wire.TranscriptionFrame, error) {
	<-ctx.Done()
	return wire.TranscriptionFrame{}, ctx.Err()
}
func (s *blockingTestSession) Close() error {
	s.closed.Store(true)
	return nil
}

func TestSweepIdleLiveTranscriptionsClosesDetachedAndIdleRuns(t *testing.T) {
	sess := &blockingTestSession{}
	svc, err := New(WithToken("tok"), WithTranscriber(&fakeTranscriber{session: sess}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	svc.liveEndWait = 10 * time.Millisecond // this service never answers end
	const recID = "11111111-1111-4111-8111-111111111111"
	lt, err := svc.startLiveRun(context.Background(), recID, 0)
	if err != nil {
		t.Fatalf("startLiveRun: %v", err)
	}
	base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	lt.mu.Lock()
	lt.lastAudioAt = base
	lt.mu.Unlock()

	// Attached phone stays alive before idleLimit (60s).
	if closed := svc.SweepIdleLiveTranscriptions(context.Background(), base.Add(30*time.Second), func(string) bool { return true }, time.Minute, 10*time.Second); closed != 0 {
		t.Fatalf("closed %d attached runs after 30s, want 0", closed)
	}
	// Detached phone closes once awayIdleLimit (10s) passes.
	if closed := svc.SweepIdleLiveTranscriptions(context.Background(), base.Add(15*time.Second), func(string) bool { return false }, time.Minute, 10*time.Second); closed != 1 {
		t.Fatalf("closed %d detached runs after 15s, want 1", closed)
	}
	if !sess.closed.Load() {
		t.Fatal("upstream live transcription session was not closed by idle sweep")
	}
}
