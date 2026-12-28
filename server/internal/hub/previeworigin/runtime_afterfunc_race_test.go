package previeworigin

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/streams"
)

func TestDialStreamCanceledReqCtxHasNoAfterFuncStopRace(t *testing.T) {
	mux := streams.New(func(string, any) error { return nil })
	var seq int
	m := OriginMachine{
		Name:        func() string { return "test-machine" },
		PortStreams: func() *streams.Mux { return mux },
		DialPortStream: func(context.Context, *streams.Mux, string, int) error {
			return nil
		},
	}
	deps := OriginDeps{
		StreamID: func() string {
			seq++
			return fmt.Sprintf("stream-%d", seq)
		},
		MaxStreams:  128,
		DialTimeout: func() time.Duration { return time.Second },
	}

	var rt OriginRuntime
	var buf [1]byte
	for range 32 {
		reqCtx, cancel := context.WithCancel(context.Background())
		cancel()
		conn, err := rt.DialStream(deps, context.Background(), reqCtx, m, 4000)
		if err != nil {
			t.Fatalf("DialStream: %v", err)
		}
		// Let the AfterFunc callback close the stream (as happens in production before the
		// caller finishes using conn) rather than racing to close from the caller goroutine.
		_, _ = conn.Read(buf[:])
		_ = conn.Close()
	}

	if got := mux.Len(); got != 0 {
		t.Fatalf("mux.Len() = %d after closing all canceled streams, want 0", got)
	}
}
