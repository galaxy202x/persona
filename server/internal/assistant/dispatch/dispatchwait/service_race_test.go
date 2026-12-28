package dispatchwait

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestResumeSatisfiedSucceedsAcrossConcurrentNonTerminalUpdate(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name      string
		intervene func(ctx context.Context, mem *MemoryStore, key string, at time.Time)
	}{
		{
			name: "concurrent read fault",
			intervene: func(ctx context.Context, mem *MemoryStore, key string, at time.Time) {
				_, _, _ = mem.UpdateCAS(ctx, key, time.Time{}, func(cur *Record) (bool, error) {
					cur.LastFault = "transient API timeout"
					cur.UpdatedAt = at.Add(time.Millisecond)
					return true, nil
				})
			},
		},
		{
			name: "concurrent unsatisfied cursor update",
			intervene: func(ctx context.Context, mem *MemoryStore, key string, at time.Time) {
				_, _, _ = mem.UpdateCAS(ctx, key, time.Time{}, func(cur *Record) (bool, error) {
					cur.Cursor = "c-intermediate"
					cur.UpdatedAt = at.Add(time.Millisecond)
					return true, nil
				})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cl := &clock{t: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)}
			mem := NewMemoryStore()
			hs := &hookStore{Store: mem}
			s, err := New(hs, WithReader(&fakeReader{obs: Observation{Cursor: "c-1", Value: "open"}}), WithClock(cl.now))
			if err != nil {
				t.Fatal(err)
			}
			req := baseRequest()
			reg, err := s.Register(ctx, req)
			if err != nil {
				t.Fatal(err)
			}

			hs.mu.Lock()
			hs.onUpdateCAS = func(key string) {
				tc.intervene(ctx, mem, key, cl.t)
			}
			hs.mu.Unlock()

			res, err := s.Resume(ctx, Event{
				Key: reg.Key, Generation: 1, SourceEventID: "cb-merged",
				Observation: Observation{Cursor: "c-hit", Value: "merged"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if !res.Woke || res.Outcome != OutcomeHit || res.EventID != "cb-merged" {
				t.Fatalf("resume across %s = %+v, want Woke=true Outcome=%q EventID=cb-merged", tc.name, res, OutcomeHit)
			}
			rec, err := mem.Load(ctx, reg.Key)
			if err != nil {
				t.Fatal(err)
			}
			if rec.Outcome != OutcomeHit || rec.WakeEventID != "cb-merged" {
				t.Fatalf("stored record = %+v, want Outcome=%q WakeEventID=cb-merged", rec, OutcomeHit)
			}
		})
	}
}

func TestCancelSucceedsAcrossConcurrentNonTerminalUpdate(t *testing.T) {
	ctx := context.Background()
	cl := &clock{t: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)}
	mem := NewMemoryStore()
	hs := &hookStore{Store: mem}
	s, err := New(hs, WithReader(&fakeReader{obs: Observation{Cursor: "c-1", Value: "open"}}), WithClock(cl.now))
	if err != nil {
		t.Fatal(err)
	}
	req := baseRequest()
	reg, err := s.Register(ctx, req)
	if err != nil {
		t.Fatal(err)
	}

	hs.mu.Lock()
	hs.onUpdateCAS = func(key string) {
		_, _, _ = mem.UpdateCAS(ctx, key, time.Time{}, func(cur *Record) (bool, error) {
			cur.LastFault = "transient reader error"
			cur.UpdatedAt = cl.t.Add(time.Millisecond)
			return true, nil
		})
	}
	hs.mu.Unlock()

	changed, err := s.Cancel(ctx, reg.Key)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("Cancel across non-terminal update returned changed=false, want true")
	}
	rec, err := mem.Load(ctx, reg.Key)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Outcome != OutcomeCancelled {
		t.Fatalf("stored outcome = %q, want %q", rec.Outcome, OutcomeCancelled)
	}
	// A subsequent satisfied callback must not wake a cancelled wait.
	late, err := s.Resume(ctx, Event{
		Key: reg.Key, Generation: 1, SourceEventID: "cb-after-cancel",
		Observation: Observation{Cursor: "c-2", Value: "merged"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if late.Woke || late.Outcome != OutcomeCancelled {
		t.Fatalf("resume after cancel = %+v, want Woke=false Outcome=%q", late, OutcomeCancelled)
	}
}

func TestTriggerChangedResumeEvaluatesLiveBaselineAcrossConcurrentUpdate(t *testing.T) {
	ctx := context.Background()
	cl := &clock{t: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)}
	mem := NewMemoryStore()
	hs := &hookStore{Store: mem}
	s, err := New(hs, WithClock(cl.now))
	if err != nil {
		t.Fatal(err)
	}
	req := RegisterRequest{
		TodoID: "todo-chg", Revision: "rev-1", ActionKey: "act-1", Generation: 1,
		Condition: Condition{Kind: KindDeploy, Reference: "slot-a", Trigger: TriggerChanged},
		Deadline:  cl.t.Add(time.Hour),
	}
	reg, err := s.Register(ctx, req)
	if err != nil {
		t.Fatal(err)
	}

	// Between Resume's Load (seeing empty BaselineValue) and UpdateCAS, a concurrent catch-up read
	// establishes BaselineValue = "v1". Evaluating inside UpdateCAS must observe "v1" and wake on "v2".
	hs.mu.Lock()
	hs.onUpdateCAS = func(key string) {
		_, _, _ = mem.UpdateCAS(ctx, key, time.Time{}, func(cur *Record) (bool, error) {
			cur.BaselineValue = "v1"
			cur.Cursor = "c-base"
			cur.UpdatedAt = cl.t.Add(time.Millisecond)
			return true, nil
		})
	}
	hs.mu.Unlock()

	res, err := s.Resume(ctx, Event{
		Key: reg.Key, Generation: 1, SourceEventID: "cb-v2",
		Observation: Observation{Cursor: "c-2", Value: "v2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Woke || res.Outcome != OutcomeHit {
		t.Fatalf("changed resume after concurrent baseline set = %+v, want Woke=true Outcome=%q", res, OutcomeHit)
	}
}

func TestRecordReadFaultPreservedAcrossConcurrentCursorUpdate(t *testing.T) {
	ctx := context.Background()
	cl := &clock{t: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)}
	mem := NewMemoryStore()
	hs := &hookStore{Store: mem}
	s, err := New(hs, WithReader(&fakeReader{obs: Observation{Cursor: "c-1", Value: "open"}}), WithClock(cl.now))
	if err != nil {
		t.Fatal(err)
	}
	reg, err := s.Register(ctx, baseRequest())
	if err != nil {
		t.Fatal(err)
	}

	hs.mu.Lock()
	hs.onUpdateCAS = func(key string) {
		_, _, _ = mem.UpdateCAS(ctx, key, time.Time{}, func(cur *Record) (bool, error) {
			cur.Cursor = "c-2"
			cur.UpdatedAt = cl.t.Add(time.Millisecond)
			return true, nil
		})
	}
	hs.mu.Unlock()

	if err := s.recordReadFault(ctx, reg.Key, cl.t.Add(2*time.Millisecond), errors.New("upstream 503")); err != nil {
		t.Fatal(err)
	}
	rec, err := mem.Load(ctx, reg.Key)
	if err != nil {
		t.Fatal(err)
	}
	if rec.LastFault != "upstream 503" || rec.Cursor != "c-2" || rec.Outcome != OutcomeOpen {
		t.Fatalf("record after racing read fault = %+v, want LastFault=upstream 503 Cursor=c-2 Outcome=open", rec)
	}
}

func TestServiceConcurrentTransitionsInvariantsRapid(t *testing.T) {
	ctx := context.Background()
	rapid.Check(t, func(rt *rapid.T) {
		baseTime := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
		mem := NewMemoryStore()
		hs := &hookStore{Store: mem}
		s, err := New(hs, WithReader(&fakeReader{obs: Observation{Cursor: "c-0", Value: "open"}}),
			WithClock(func() time.Time { return baseTime }))
		if err != nil {
			rt.Fatal(err)
		}
		req := baseRequest()
		reg, err := s.Register(ctx, req)
		if err != nil {
			rt.Fatal(err)
		}

		// Part 1: Deterministic non-terminal intervention immediately before a chosen terminal action
		// must never cause a lost transition while the wait is still open.
		terminalKind := rapid.IntRange(0, 2).Draw(rt, "terminal_kind")
		nBumps := rapid.IntRange(1, 3).Draw(rt, "non_terminal_bumps")
		hs.mu.Lock()
		hs.onUpdateCAS = func(key string) {
			for i := 0; i < nBumps; i++ {
				_, _, _ = mem.UpdateCAS(ctx, key, time.Time{}, func(cur *Record) (bool, error) {
					cur.LastFault = fmt.Sprintf("fault-%d", i)
					cur.Cursor = fmt.Sprintf("c-bump-%d", i)
					cur.UpdatedAt = cur.UpdatedAt.Add(time.Millisecond)
					return true, nil
				})
			}
		}
		hs.mu.Unlock()

		var wantOutcome string
		switch terminalKind {
		case 0:
			wantOutcome = OutcomeHit
			res, err := s.Resume(ctx, Event{
				Key: reg.Key, Generation: 1, SourceEventID: "cb-win",
				Observation: Observation{Cursor: "c-win", Value: "merged"},
			})
			if err != nil || !res.Woke || res.Outcome != OutcomeHit {
				rt.Fatalf("satisfied resume across %d non-terminal bumps = %+v err=%v", nBumps, res, err)
			}
		case 1:
			wantOutcome = OutcomeCancelled
			changed, err := s.Cancel(ctx, reg.Key)
			if err != nil || !changed {
				rt.Fatalf("cancel across %d non-terminal bumps = changed=%v err=%v", nBumps, changed, err)
			}
		default:
			wantOutcome = OutcomeTimeout
			res, err := s.Expire(ctx, reg.Key)
			if err != nil || res.Woke || res.Duplicate || res.Outcome != OutcomeTimeout {
				rt.Fatalf("expire across %d non-terminal bumps = %+v err=%v", nBumps, res, err)
			}
		}

		rec, err := mem.Load(ctx, reg.Key)
		if err != nil {
			rt.Fatal(err)
		}
		if rec.Outcome != wantOutcome {
			rt.Fatalf("stored outcome = %q, want %q", rec.Outcome, wantOutcome)
		}

		// Part 2: Subsequent concurrent operations on a terminal record must never wake or alter Outcome.
		var wg sync.WaitGroup
		var mu sync.Mutex
		lateWakes := 0
		for i := 0; i < 6; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				switch i % 3 {
				case 0:
					res, err := s.Resume(ctx, Event{
						Key: reg.Key, Generation: 1, SourceEventID: EventID(fmt.Sprintf("late-%d", i)),
						Observation: Observation{Cursor: "c-late", Value: "merged"},
					})
					if err == nil && res.Woke {
						mu.Lock()
						lateWakes++
						mu.Unlock()
					}
				case 1:
					_, _ = s.Cancel(ctx, reg.Key)
				default:
					_, _ = s.Expire(ctx, reg.Key)
				}
			}(i)
		}
		wg.Wait()
		if lateWakes != 0 {
			rt.Fatalf("terminal wait woke %d times after reaching %q", lateWakes, wantOutcome)
		}
		after, err := mem.Load(ctx, reg.Key)
		if err != nil {
			rt.Fatal(err)
		}
		if after.Outcome != wantOutcome || after.WakeEventID != rec.WakeEventID {
			rt.Fatalf("terminal record mutated: before=(%q,%q) after=(%q,%q)",
				rec.Outcome, rec.WakeEventID, after.Outcome, after.WakeEventID)
		}
	})
}
