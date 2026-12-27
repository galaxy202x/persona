package a2ahop

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type pickupDeps struct {
	Deps
	render    func(context.Context)
	queued    atomic.Bool
	failSave  bool
	delivered atomic.Int32
}

func (*pickupDeps) GuestOf(context.Context, string, string) ([]string, bool, error) {
	return nil, false, nil
}
func (*pickupDeps) AssistantCaller(context.Context, string, string) bool     { return true }
func (*pickupDeps) ListedAssistant(string, string) bool                      { return true }
func (*pickupDeps) IsShadowedAssistant(context.Context, string, string) bool { return false }
func (*pickupDeps) PhysicalDevices() any                                     { return nil }
func (*pickupDeps) Publish(context.Context)                                  {}
func (*pickupDeps) QueueFind(string, func(Conv) bool) (Conv, bool)           { return Conv{}, false }
func (*pickupDeps) QueuedFor(string) int                                     { return 1 }
func (d *pickupDeps) QuoteWords(ctx context.Context, _ any) any {
	d.render(ctx)
	return nil
}
func (*pickupDeps) RelayText(m Conv, _ any) string                 { return m.Text }
func (d *pickupDeps) RelayDelivered(context.Context, string, Conv) { d.delivered.Add(1) }
func (d *pickupDeps) TakeQueued(_ string, durable, reserve bool, take func(Conv) bool) []Conv {
	m := Conv{OnceID: "item", Tool: "conversation_send", Text: "queued update"}
	if !d.queued.Load() || !take(m) {
		return nil
	}
	if !reserve && ((durable && d.failSave) || !d.queued.CompareAndSwap(true, false)) {
		return nil
	}
	return []Conv{m}
}

func TestLateInlinePickupCannotConsumeNewHook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var calls atomic.Int32
		d := &pickupDeps{render: func(ctx context.Context) {
			if calls.Add(1) == 1 {
				close(started)
				<-ctx.Done()
				<-release
			}
		}}
		d.queued.Store(true)
		book := new(inturn.Book[inTurnNote])
		s := New(d, nil, book)
		go func() {
			defer close(done)
			if got := s.InTurnBlock(t.Context(), "chat", true, 100); got != "" {
				t.Errorf("late block %q", got)
			}
		}()
		<-started
		q := assistantwire.InTurnQuery{SessionID: "chat"}
		out, err := s.PullInTurn(t.Context(), "machine", q)
		if err != nil || !out.More || out.Block != "" {
			t.Fatal("concurrent hook bypassed inline pickup")
		}
		<-time.After(5 * time.Second)
		synctest.Wait()
		out, err = s.PullInTurn(t.Context(), "machine", q)
		if err != nil || out.Block != "queued update" || out.Receipt == "" {
			t.Fatal(out, err)
		}
		close(release)
		<-done
		if !book.Busy("chat") || !d.queued.Load() || d.delivered.Load() != 0 {
			t.Fatal("old pickup consumed a relay or released the new receipt")
		}
		q.Receipt = out.Receipt
		for range 2 {
			if _, err := s.PullInTurn(t.Context(), "machine", q); err != nil {
				t.Fatal(err)
			}
		}
		if book.Busy("chat") || d.queued.Load() || d.delivered.Load() != 1 {
			t.Fatal("replacement did not deliver exactly once")
		}
	})
}

func TestInlineRequiresDurableRemoval(t *testing.T) {
	d := &pickupDeps{render: func(context.Context) {}, failSave: true}
	d.queued.Store(true)
	book := new(inturn.Book[inTurnNote])
	s := New(d, nil, book)
	if s.InTurnBlock(t.Context(), "chat", true, 100) != "" || !d.queued.Load() || book.Busy("chat") {
		t.Fatal("failed save consumed a relay or kept the slot")
	}
	d.failSave = false
	if got := s.InTurnBlock(t.Context(), "chat", true, 100); got != "queued update" || d.delivered.Load() != 1 {
		t.Fatal("retry did not deliver the relay")
	}
}

type interruptedPickup struct {
	*pickupDeps
	undone int
}

func (*interruptedPickup) CardShownInTurnWithPrev(string, string, time.Time, bool) (time.Time, time.Time, bool) {
	return time.Time{}, time.Time{}, true
}
func (d *interruptedPickup) UndoCardShownInTurn(string, string, time.Time, time.Time, time.Time) bool {
	d.undone++
	return true
}
func (*interruptedPickup) RestoreQueued(string, []Conv) bool { return false }

func TestInterruptedPickupRollsBackOnlyItsReservation(t *testing.T) {
	book := new(inturn.Book[inTurnNote])
	book.Hold("chat", "card:item", time.Now(), inTurnNote{Card: "item", Text: "old"})
	d := &interruptedPickup{pickupDeps: &pickupDeps{render: func(context.Context) {
		book.Hold("chat", "card:item", time.Now(), inTurnNote{Card: "item", Text: "new"})
		panic("interrupted")
	}}}
	s := New(d, nil, book)
	defer func() {
		if recover() != "interrupted" || d.undone != 1 || book.Busy("chat") {
			t.Fatal("interrupted pickup did not clean up")
		}
		if left := book.Take("chat", time.Now()); len(left) != 1 || left[0].Text != "new" {
			t.Fatal("rollback replaced a newer note")
		}
	}()
	s.PullInTurn(t.Context(), "machine", assistantwire.InTurnQuery{SessionID: "chat"})
}

func TestLateReportRollbackCannotUndoNewAttempt(t *testing.T) {
	now := time.Now().UTC()
	st := newAdmissionMemStore()
	body, err := json.Marshal(a2aBody{Events: []a2aEvent{{Seq: 1, Kind: "progress", Delivery: a2aSending, Attempted: now}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.A2ACreate(t.Context(), db.A2ARow{ID: "report", Body: body}); err != nil {
		t.Fatal(err)
	}
	book := new(inturn.Book[inTurnNote])
	s := New(&pickupDeps{}, nil, book)
	rollback := func(at time.Time) {
		claim := wakeInTurnClaim{session: "chat", reports: []inTurnNote{{Task: "report", Seq: 1, At: at}}}
		s.FinishWakeInTurn(t.Context(), st, claim, a2aDelivered, "canceled", true)
	}
	rollback(now.Add(-time.Minute))
	if book.HasMatching("chat", nil) {
		t.Fatal("stale rollback restored a newer attempt")
	}
	rollback(now)
	if !book.HasMatching("chat", nil) {
		t.Fatal("current attempt did not restore its own report")
	}
}
