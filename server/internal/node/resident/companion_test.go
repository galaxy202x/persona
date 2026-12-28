package resident

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// A slow exit must not turn the last fast retry into a permanent refusal.
// The transfer lease expiring alone is insufficient to authorize launch.
func TestCompanionRecoveryAfterDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		var attempts, logs int
		transfer := CompanionTransfer{Logf: func(string, ...any) { logs++ }}
		blocked := &pendingExit{errors.New("process identity unresolved"), func() bool { return time.Since(began) >= 66*time.Second }}
		ok := transfer.AwaitRecovery(t.Context(), blocked, func(context.Context) error {
			attempts++
			if time.Since(began) < 66*time.Second {
				return blocked
			}
			return nil
		})
		if !ok || logs != 4 || attempts != 4 || time.Since(began) != 67*time.Second {
			t.Fatalf("recovered=%v attempts=%d logs=%d elapsed=%v", ok, attempts, logs, time.Since(began))
		}
	})
}
