package placement

import (
	"context"
	"errors"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestProbeContextIsIndependentOfEarlierEntry(t *testing.T) {
	parent := context.Background()

	first, cancelFirst := ProbeContext(parent)
	cancelFirst()
	if err := first.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("first probe err = %v, want Canceled", err)
	}

	second, cancelSecond := ProbeContext(parent)
	defer cancelSecond()
	if err := second.Err(); err != nil {
		t.Fatalf("later entry probe canceled by earlier entry: %v", err)
	}
	deadline, ok := second.Deadline()
	if !ok {
		t.Fatal("entry probe must carry a deadline")
	}
	if remain := time.Until(deadline); remain <= 0 || remain > ProbeTimeout {
		t.Fatalf("entry probe budget = %v, want within %v", remain, ProbeTimeout)
	}
}

func TestProbeContextHonorsParentCancel(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	probe, cancelProbe := ProbeContext(parent)
	defer cancelProbe()
	cancelParent()
	if err := probe.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("probe err = %v, want parent cancellation", err)
	}
}

func TestWriteContextSurvivesExpiredProbe(t *testing.T) {
	probe, cancelProbe := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancelProbe()
	<-probe.Done()
	if err := probe.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("probe err = %v, want DeadlineExceeded", err)
	}

	write, cancelWrite := WriteContext(probe)
	defer cancelWrite()
	if err := write.Err(); err != nil {
		t.Fatalf("write context must survive expired probe, got %v", err)
	}
	if _, ok := write.Deadline(); !ok {
		t.Fatal("write context must be bounded")
	}
}

func TestWriteContextSurvivesParentCancel(t *testing.T) {
	probe, cancelProbe := context.WithCancel(context.Background())
	cancelProbe()
	write, cancelWrite := WriteContext(probe)
	defer cancelWrite()
	if err := write.Err(); err != nil {
		t.Fatalf("write context must detach from cancellation, got %v", err)
	}
}

func TestWriteContextHasItsOwnBound(t *testing.T) {
	write, cancelWrite := writeContext(context.Background(), 15*time.Millisecond)
	defer cancelWrite()
	<-write.Done()
	if err := write.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("write err = %v, want DeadlineExceeded", err)
	}
}

func TestWithWriteContextRunsAfterProbeEnds(t *testing.T) {
	probe, cancelProbe := context.WithCancel(context.Background())
	cancelProbe()
	called := false
	WithWriteContext(probe, func(ctx context.Context) {
		called = true
		if err := ctx.Err(); err != nil {
			t.Fatalf("write context must be live after probe cancel: %v", err)
		}
	})
	if !called {
		t.Fatal("diagnostic write closure was not invoked after probe ended")
	}
}

func TestWithFailWriteContextRunsAfterProbeEnds(t *testing.T) {
	probe, cancelProbe := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancelProbe()
	<-probe.Done()
	called := false
	WithFailWriteContext(probe, func(ctx context.Context) {
		called = true
		if err := ctx.Err(); err != nil {
			t.Fatalf("failure write context must be live after probe deadline: %v", err)
		}
	})
	if !called {
		t.Fatal("terminal failure closure was not invoked after probe deadline")
	}
}

func TestClampWake(t *testing.T) {
	for _, tc := range []struct {
		name               string
		current, candidate time.Duration
		want               time.Duration
	}{
		{"keeps earlier", 60 * time.Second, 10 * time.Second, 10 * time.Second},
		{"keeps current when candidate later", 10 * time.Second, 60 * time.Second, 10 * time.Second},
		{"negative candidate clamps to zero", 60 * time.Second, -5 * time.Second, 0},
		{"zero candidate wins", 60 * time.Second, 0, 0},
		{"equal stays", 30 * time.Second, 30 * time.Second, 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClampWake(tc.current, tc.candidate); got != tc.want {
				t.Fatalf("ClampWake(%v,%v) = %v, want %v", tc.current, tc.candidate, got, tc.want)
			}
		})
	}
}

// TestClampWakeProperty verifies the wake delay never goes negative and always
// equals the minimum of the two (clamped) values over arbitrary draws.
func TestClampWakeProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		current := time.Duration(rapid.IntRange(-1000, 100000).Draw(rt, "current")) * time.Millisecond
		candidate := time.Duration(rapid.IntRange(-1000, 100000).Draw(rt, "candidate")) * time.Millisecond
		want := min(max(candidate, 0), max(current, 0))
		if got := ClampWake(current, candidate); got != want {
			rt.Fatalf("ClampWake(%v,%v) = %v, want %v", current, candidate, got, want)
		}
	})
}

// TestProbeContextsIsolateEntriesAndWritesDetach models a batch sweep: every
// entry gets an independent probe budget, and state writes stay alive after
// the probe or the sweep parent is canceled.
func TestProbeContextsIsolateEntriesAndWritesDetach(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		entries := rapid.IntRange(1, 8).Draw(rt, "entries")
		parent, cancelParent := context.WithCancel(context.Background())
		defer cancelParent()

		var prevCancel context.CancelFunc
		for i := 0; i < entries; i++ {
			if prevCancel != nil && rapid.Bool().Draw(rt, "cancel_previous") {
				prevCancel()
			}
			probe, cancelProbe := ProbeContext(parent)
			if err := probe.Err(); err != nil {
				rt.Fatalf("entry %d probe already ended: %v", i, err)
			}
			write, cancelWrite := WriteContext(probe)
			if err := write.Err(); err != nil {
				rt.Fatalf("entry %d write context ended with live probe: %v", i, err)
			}
			cancelWrite()
			prevCancel = cancelProbe
		}

		cancelParent()
		probe, cancelProbe := ProbeContext(parent)
		defer cancelProbe()
		if err := probe.Err(); !errors.Is(err, context.Canceled) {
			rt.Fatalf("probe after parent cancel err = %v, want Canceled", err)
		}
		write, cancelWrite := WriteContext(probe)
		defer cancelWrite()
		if err := write.Err(); err != nil {
			rt.Fatalf("diagnostic write must still run after sweep cancel: %v", err)
		}
	})
}
