package herdr

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestInstallerEnsureCanceledContextDoesNotLaunchJob(t *testing.T) {
	var inst Installer
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	launched := make(chan struct{}, 1)
	err := inst.Ensure(ctx, time.Second, func(context.Context) error {
		launched <- struct{}{}
		return nil
	}, nil)
	inst.WaitBackground()

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Ensure(canceled ctx) = %v, want context.Canceled", err)
	}
	select {
	case <-launched:
		t.Fatal("Ensure launched background install job for already-canceled context")
	default:
	}
}

func TestInstallerEnsurePanicDoesNotDeadlockAndAllowsRetry(t *testing.T) {
	var inst Installer
	err := inst.Ensure(context.Background(), time.Second, func(context.Context) error {
		panic("boom")
	}, nil)
	inst.WaitBackground()
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Ensure(panic job) = %v, want error mentioning boom", err)
	}
	if running, lastErr := inst.Status(); running || lastErr == nil {
		t.Fatalf("Status after panic = (running=%v, err=%v), want (false, non-nil)", running, lastErr)
	}

	// A subsequent attempt must proceed cleanly rather than blocking forever.
	afterCalled := make(chan struct{}, 1)
	err = inst.Ensure(context.Background(), time.Second, func(context.Context) error {
		return nil
	}, func(context.Context) {
		afterCalled <- struct{}{}
	})
	inst.WaitBackground()
	if err != nil {
		t.Fatalf("retry Ensure after panic = %v, want nil", err)
	}
	select {
	case <-afterCalled:
	default:
		t.Fatal("afterInstall not called after retry succeeded")
	}
}

func TestInstallerEnsureReturnsOwnAttemptErrorAcrossRapidRetry(t *testing.T) {
	errFirst := errors.New("first attempt failed")
	for iter := range 200 {
		var inst Installer
		started1 := make(chan struct{})
		release1 := make(chan struct{})
		done1 := make(chan error, 1)

		go func() {
			done1 <- inst.Ensure(context.Background(), time.Second, func(context.Context) error {
				close(started1)
				<-release1
				return errFirst
			}, nil)
		}()
		<-started1

		// Start a second goroutine that repeatedly polls Ensure as soon as attempt 1 finishes,
		// starting attempt 2 (which resets Installer's shared state while attempt 1's waiter wakes).
		stop2 := make(chan struct{})
		done2 := make(chan struct{})
		go func() {
			defer close(done2)
			for {
				select {
				case <-stop2:
					return
				default:
				}
				_ = inst.Ensure(context.Background(), time.Millisecond, func(context.Context) error {
					return nil
				}, nil)
			}
		}()

		close(release1)
		got := <-done1
		close(stop2)
		<-done2
		inst.WaitBackground()

		if !errors.Is(got, errFirst) {
			t.Fatalf("iter %d: first caller got %v, want %v (clobbered by concurrent retry)", iter, got, errFirst)
		}
	}
}
