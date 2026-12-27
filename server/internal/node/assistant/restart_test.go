package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestRestartSpoolMatchesOnlyOriginalStopRevision(t *testing.T) {
	started := time.Now().Add(-time.Minute)
	at := time.Now().UnixNano()
	for _, tc := range []struct {
		name  string
		start time.Time
		cause proto.StopCause
		rev   int64
		want  bool
	}{
		{"offline manager", started.Truncate(time.Microsecond), proto.StopUnknown, 5, true},
		{"user stopped", started, proto.StopUser, 5, false},
		{"user exited", started, proto.StopExit, 5, false},
		{"new input", started, proto.StopUnknown, 6, false},
		{"replacement", started.Add(time.Second), proto.StopUnknown, 5, false},
		{"already saved", started, proto.StopRestart, at, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := QueueRestart(dir, "session", started, 5, at); err != nil {
				t.Fatal(err)
			}
			replay := func(want bool) {
				t.Helper()
				applied := false
				cause, rev := tc.cause, tc.rev
				ReplayRestarts(dir, func(id string, match func(time.Time, *proto.StopCause, *int64) bool) {
					if id != "session" {
						t.Fatal(id)
					}
					applied = match(tc.start, &cause, &rev)
				}, t.Errorf)
				if applied != want || want && (cause != proto.StopRestart || rev != at) || !want && (cause != tc.cause || rev != tc.rev) {
					t.Fatalf("applied=%v cause=%s revision=%d", applied, cause, rev)
				}
			}
			replay(tc.want)
			replay(tc.want) // a lost state.put must be retried on the next connection
			tc.cause, tc.rev = proto.StopRestart, at
			replay(false)
			tc.cause, tc.rev = proto.StopUnknown, 5
			replay(false) // an acknowledged receipt must be gone
		})
	}
}
