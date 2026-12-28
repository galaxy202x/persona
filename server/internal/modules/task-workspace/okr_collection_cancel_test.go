package taskworkspace

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"pgregory.net/rapid"
)

// ctxAwareRecordsPort mirrors a real Postgres RecordsPort that rejects storage
// calls made with an already-canceled or expired context.
type ctxAwareRecordsPort struct {
	modapi.RecordsPort
}

func (p *ctxAwareRecordsPort) Get(ctx context.Context, query modapi.RecordGetQuery) (modapi.RecordGetResult, error) {
	if err := ctx.Err(); err != nil {
		return modapi.RecordGetResult{}, err
	}
	return p.RecordsPort.Get(ctx, query)
}

func (p *ctxAwareRecordsPort) Scan(ctx context.Context, query modapi.RecordScanQuery) (modapi.RecordScanResult, error) {
	if err := ctx.Err(); err != nil {
		return modapi.RecordScanResult{}, err
	}
	return p.RecordsPort.Scan(ctx, query)
}

func (p *ctxAwareRecordsPort) Commit(ctx context.Context, req modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	if err := ctx.Err(); err != nil {
		return modapi.RecordCommitResult{}, err
	}
	return p.RecordsPort.Commit(ctx, req)
}

type cancelManualSchedulePort struct {
	modapi.SchedulePort
	onManual func(ctx context.Context, ownerKey, requestID string) (modapi.OwnedManualRun, error)
	onEvent  func(ctx context.Context, ownerKey, eventKey, eventName string, mergedAt time.Time) (modapi.OwnedEventRun, error)
}

func (p *cancelManualSchedulePort) RunOwnedManual(ctx context.Context, ownerKey, requestID string) (modapi.OwnedManualRun, error) {
	if p.onManual != nil {
		return p.onManual(ctx, ownerKey, requestID)
	}
	return p.SchedulePort.RunOwnedManual(ctx, ownerKey, requestID)
}

func (p *cancelManualSchedulePort) RunOwnedEvent(ctx context.Context, ownerKey, eventKey, eventName string, mergedAt time.Time) (modapi.OwnedEventRun, error) {
	if p.onEvent != nil {
		return p.onEvent(ctx, ownerKey, eventKey, eventName, mergedAt)
	}
	return p.SchedulePort.RunOwnedEvent(ctx, ownerKey, eventKey, eventName, mergedAt)
}

func TestManualRunCancelTerminalizesAndUnblocksSubsequentClicks(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"canceled", context.Canceled},
		{"deadline_exceeded", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, port, b := manualFixture(t)
			s.records = &ctxAwareRecordsPort{RecordsPort: s.records}
			port.runPayload = manualPayload(t, s)

			reqCtx, cancel := context.WithCancel(context.Background())
			firstRun := true
			s.owned = &cancelManualSchedulePort{
				SchedulePort: port,
				onManual: func(ctx context.Context, ownerKey, requestID string) (modapi.OwnedManualRun, error) {
					if firstRun {
						firstRun = false
						cancel()
						return modapi.OwnedManualRun{RunID: "run-canceled"}, tc.err
					}
					return port.RunOwnedManual(ctx, ownerKey, requestID)
				},
			}

			res1, err := s.runCollection(reqCtx, b.Direction, testScopeTenure, "req-canceled")
			if err != nil {
				t.Fatalf("first canceled runCollection err = %v", err)
			}
			if res1.State != modapi.ManualStateUnknown {
				t.Fatalf("first canceled result state = %q, want %q", res1.State, modapi.ManualStateUnknown)
			}

			stored, err := s.loadManualRequest(context.Background(), b.Direction, testScopeTenure, "req-canceled")
			if err != nil || stored == nil {
				t.Fatalf("load canceled request: (%+v, %v)", stored, err)
			}
			if stored.State != modapi.ManualStateUnknown {
				t.Fatalf("persisted canceled request stayed %q instead of terminal %q", stored.State, modapi.ManualStateUnknown)
			}

			// A subsequent manual click with a new request_id must NOT stay wedged on req-canceled.
			res2, err := s.runCollection(context.Background(), b.Direction, testScopeTenure, "req-next")
			if err != nil {
				t.Fatalf("subsequent runCollection err = %v", err)
			}
			if res2.RequestID != "req-next" || res2.State != modapi.ManualStateCommitted {
				t.Fatalf("subsequent runCollection = %+v, want RequestID=req-next State=committed", res2)
			}
		})
	}
}

func TestManualRunCancelAfterCommitReportsCommitted(t *testing.T) {
	s, port, b := manualFixture(t)
	s.records = &ctxAwareRecordsPort{RecordsPort: s.records}
	port.runPayload = manualPayload(t, s)

	reqCtx, cancel := context.WithCancel(context.Background())
	s.owned = &cancelManualSchedulePort{
		SchedulePort: port,
		onManual: func(ctx context.Context, ownerKey, requestID string) (modapi.OwnedManualRun, error) {
			run, err := port.RunOwnedManual(ctx, ownerKey, requestID)
			if err != nil {
				return run, err
			}
			// Simulate caller disconnect right after artifact commit completed.
			cancel()
			return run, context.Canceled
		},
	}

	res, err := s.runCollection(reqCtx, b.Direction, testScopeTenure, "req-committed-then-cancel")
	if err != nil {
		t.Fatalf("runCollection err = %v", err)
	}
	if res.State != modapi.ManualStateCommitted || res.LastMeasuredAt.IsZero() {
		t.Fatalf("result = %+v, want committed with LastMeasuredAt", res)
	}
}

func TestRapidCollectionCancelNeverWedgesAdmission(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s, port, b := manualFixture(t)
		s.records = &ctxAwareRecordsPort{RecordsPort: s.records}
		port.runPayload = manualPayload(t, s)

		steps := rapid.IntRange(2, 5).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			mode := rapid.SampledFrom([]string{"ok", "cancel", "deadline", "commit_then_cancel", "exec_fail"}).Draw(rt, fmt.Sprintf("mode_%d", i))
			reqID := fmt.Sprintf("prop-req-%d", i)
			reqCtx, cancel := context.WithCancel(context.Background())

			s.owned = &cancelManualSchedulePort{
				SchedulePort: port,
				onManual: func(ctx context.Context, ownerKey, requestID string) (modapi.OwnedManualRun, error) {
					switch mode {
					case "cancel":
						cancel()
						return modapi.OwnedManualRun{}, context.Canceled
					case "deadline":
						cancel()
						return modapi.OwnedManualRun{}, context.DeadlineExceeded
					case "commit_then_cancel":
						run, err := port.RunOwnedManual(ctx, ownerKey, requestID)
						cancel()
						if err != nil {
							return run, err
						}
						return run, context.Canceled
					case "exec_fail":
						return modapi.OwnedManualRun{}, errors.New("script exit 1")
					default:
						return port.RunOwnedManual(ctx, ownerKey, requestID)
					}
				},
			}

			res, err := s.runCollection(reqCtx, b.Direction, testScopeTenure, reqID)
			cancel()
			if err != nil {
				rt.Fatalf("step %d (%s): unexpected err=%v", i, mode, err)
			}
			switch mode {
			case "ok", "commit_then_cancel":
				if res.State != modapi.ManualStateCommitted {
					rt.Fatalf("step %d (%s): state=%q, want committed", i, mode, res.State)
				}
			case "cancel", "deadline":
				if res.State != modapi.ManualStateUnknown {
					rt.Fatalf("step %d (%s): state=%q, want unknown", i, mode, res.State)
				}
			case "exec_fail":
				if res.State != modapi.ManualStateFailed {
					rt.Fatalf("step %d (%s): state=%q, want failed", i, mode, res.State)
				}
			}

			active, loadErr := s.latestActiveManualRequest(context.Background(), b.Direction, testScopeTenure)
			if loadErr != nil || active != nil {
				rt.Fatalf("step %d (%s): left wedged active request=%+v err=%v", i, mode, active, loadErr)
			}
		}
	})
}
