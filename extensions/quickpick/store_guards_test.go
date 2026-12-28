package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestAddProposalRollsBackWhenSaveFails(t *testing.T) {
	t.Run("insert", func(t *testing.T) {
		dir := t.TempDir()
		clock := newFakeClock(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
		st, err := OpenStore(dir, DefaultConfig(), clock.Now)
		if err != nil {
			t.Fatal(err)
		}
		first, err := st.AddProposal(sampleInput(CategoryFocus, "First", 90, nil))
		if err != nil {
			t.Fatal(err)
		}
		st.mu.Lock()
		st.dir = filepath.Join(dir, "missing")
		st.mu.Unlock()
		if _, err := st.AddProposal(sampleInput(CategoryFocus, "Second", 90, nil)); err == nil {
			t.Fatal("expected save failure")
		}
		st.mu.Lock()
		st.dir = dir
		st.mu.Unlock()

		pending, _, _, err := st.Deck()
		if err != nil || len(pending) != 1 || pending[0].ID != first.ID {
			t.Fatalf("failed insert changed the deck: %+v err=%v", pending, err)
		}
		if _, err := st.Get("qp_000002"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("failed insert left a phantom proposal: %v", err)
		}
		retry, err := st.AddProposal(sampleInput(CategoryFocus, "Second", 90, nil))
		if err != nil || retry.ID != "qp_000002" {
			t.Fatalf("retry after rollback = %+v err=%v", retry, err)
		}
		reopened, err := OpenStore(dir, DefaultConfig(), clock.Now)
		if err != nil {
			t.Fatal(err)
		}
		pending, _, _, err = reopened.Deck()
		if err != nil || len(pending) != 2 {
			t.Fatalf("reopened deck = %d err=%v", len(pending), err)
		}
	})

	t.Run("eviction", func(t *testing.T) {
		dir := t.TempDir()
		clock := newFakeClock(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
		cfg := DefaultConfig()
		cfg.MaxPending = 3
		st, err := OpenStore(dir, cfg, clock.Now)
		if err != nil {
			t.Fatal(err)
		}
		var original []Proposal
		for i, conf := range []int{99, 95, 90} {
			p, err := st.AddProposal(sampleInput(CategoryFocus, fmt.Sprintf("Existing %d", i), conf, nil))
			if err != nil {
				t.Fatal(err)
			}
			original = append(original, p)
		}
		st.mu.Lock()
		st.dir = filepath.Join(dir, "missing")
		st.mu.Unlock()
		if _, err := st.AddProposal(sampleInput(CategoryFocus, "Intruder", 99, nil)); err == nil {
			t.Fatal("expected save failure")
		}
		st.mu.Lock()
		st.dir = dir
		st.mu.Unlock()

		pending, _, _, err := st.Deck()
		if err != nil || len(pending) != 3 {
			t.Fatalf("pending after rollback = %d err=%v", len(pending), err)
		}
		byID := map[ProposalID]Proposal{}
		for _, p := range pending {
			byID[p.ID] = p
		}
		for _, p := range original {
			if got, ok := byID[p.ID]; !ok || got.Status != StatusPending {
				t.Fatalf("failed eviction was not rolled back for %s: %+v", p.ID, got)
			}
		}
		if _, err := st.Get("qp_000004"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("failed eviction left a phantom proposal: %v", err)
		}

		added, err := st.AddProposal(sampleInput(CategoryFocus, "Intruder", 99, nil))
		if err != nil || added.ID != "qp_000004" {
			t.Fatalf("retry after rollback = %+v err=%v", added, err)
		}
		lowest, err := st.Get(original[2].ID)
		if err != nil || lowest.Status != StatusExpired {
			t.Fatalf("expected lowest card evicted after retry, got %+v err=%v", lowest, err)
		}
	})
}

func TestDeferredProposalPastExpiryCannotBeApproved(t *testing.T) {
	dir := t.TempDir()
	clock := newFakeClock(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	cfg := DefaultConfig()
	cfg.UndoWindowSeconds = 5
	st, err := OpenStore(dir, cfg, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	expiry := clock.Now().Add(30 * time.Minute)
	p, err := st.AddProposal(sampleInput(CategoryCalendar, "Move sync", 90, &expiry))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ApplyDecision(p.ID, DecisionDefer, "defer-1", "later"); err != nil {
		t.Fatal(err)
	}
	clock.Advance(31 * time.Minute)
	if _, err := st.ApplyDecision(p.ID, DecisionApprove, "approve-1", ""); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired deferred approval = %v, want ErrExpired", err)
	}
	if _, err := st.Undo(p.ID); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired deferred undo = %v, want ErrExpired", err)
	}
	got, err := st.Get(p.ID)
	if err != nil || got.Status != StatusDeferred || got.Decision != DecisionDefer {
		t.Fatalf("expired deferred card changed: %+v err=%v", got, err)
	}
	if _, err := st.Requeue(p.ID); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired deferred requeue = %v, want ErrExpired", err)
	}
	for _, rec := range st.Taste() {
		if rec.Category == CategoryCalendar && (rec.Approved != 0 || rec.Deferred != 1) {
			t.Fatalf("expired approval changed taste: %+v", rec)
		}
	}

	var calls int
	exec := NewExecutor(st, func(context.Context, Proposal) (string, error) {
		calls++
		return "unexpected", nil
	}, nil)
	defer exec.Close()
	if _, err := exec.Decide(p.ID, DecisionApprove, "approve-2", ""); !errors.Is(err, ErrExpired) {
		t.Fatalf("executor expired approval = %v, want ErrExpired", err)
	}
	if calls != 0 {
		t.Fatalf("expired approval dispatched %d time(s)", calls)
	}

	reopened, err := OpenStore(dir, cfg, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.ApplyDecision(p.ID, DecisionApprove, "approve-3", ""); !errors.Is(err, ErrExpired) {
		t.Fatalf("reopened expired approval = %v, want ErrExpired", err)
	}

	t.Run("undo window expiry", func(t *testing.T) {
		dir := t.TempDir()
		clock := newFakeClock(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
		cfg := DefaultConfig()
		cfg.UndoWindowSeconds = 5
		st, err := OpenStore(dir, cfg, clock.Now)
		if err != nil {
			t.Fatal(err)
		}
		short := clock.Now().Add(2 * time.Second)
		p, err := st.AddProposal(sampleInput(CategoryCalendar, "Short lived", 90, &short))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.ApplyDecision(p.ID, DecisionApprove, "approve-short", ""); err != nil {
			t.Fatal(err)
		}
		clock.Advance(3 * time.Second)
		if _, err := st.Undo(p.ID); !errors.Is(err, ErrExpired) {
			t.Fatalf("expired undo_wait undo = %v, want ErrExpired", err)
		}
		got, err := st.Get(p.ID)
		if err != nil || got.Status != StatusUndoWait || got.Decision != DecisionApprove {
			t.Fatalf("expired undo changed approval: %+v err=%v", got, err)
		}
		if _, _, _, err := st.Deck(); err != nil {
			t.Fatal(err)
		}
		got, err = st.Get(p.ID)
		if err != nil || got.Status != StatusExpired {
			t.Fatalf("expired approval was not swept: %+v err=%v", got, err)
		}
	})
}

func TestUndoApprovalWithFullDeckCancelsExecution(t *testing.T) {
	dir := t.TempDir()
	clock := newFakeClock(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	cfg := DefaultConfig()
	cfg.MaxPending = 3
	cfg.UndoWindowSeconds = 5
	st, err := OpenStore(dir, cfg, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	exec := NewExecutor(st, func(context.Context, Proposal) (string, error) {
		calls.Add(1)
		return "unexpected", nil
	}, nil)
	defer exec.Close()

	approved, err := st.AddProposal(sampleInput(CategoryCalendar, "Approved", 95, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.Decide(approved.ID, DecisionApprove, "approve-full", ""); err != nil {
		t.Fatal(err)
	}
	var others []Proposal
	for i, conf := range []int{90, 80, 70} {
		p, err := st.AddProposal(sampleInput(CategoryFocus, fmt.Sprintf("Other %d", i), conf, nil))
		if err != nil {
			t.Fatal(err)
		}
		others = append(others, p)
	}
	if pending, _, _, err := st.Deck(); err != nil || len(pending) != cfg.MaxPending {
		t.Fatalf("pending before undo = %d err=%v", len(pending), err)
	}
	restored, err := exec.Undo(approved.ID)
	if err != nil || restored.Status != StatusPending {
		t.Fatalf("undo with full deck = %+v err=%v", restored, err)
	}
	exec.mu.Lock()
	_, armed := exec.timers[approved.ID]
	exec.mu.Unlock()
	if armed {
		t.Fatal("undo left the approval timer armed")
	}
	pending, _, _, err := st.Deck()
	if err != nil || len(pending) != cfg.MaxPending {
		t.Fatalf("pending after undo = %d err=%v", len(pending), err)
	}
	found := false
	for _, p := range pending {
		if p.ID == approved.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("approved card was not restored: %+v", pending)
	}
	victim, err := st.Get(others[2].ID)
	if err != nil || victim.Status != StatusExpired {
		t.Fatalf("lowest-priority pending card was not evicted: %+v err=%v", victim, err)
	}
	exec.Close()
	if calls.Load() != 0 {
		t.Fatalf("cancelled approval executed %d time(s)", calls.Load())
	}
}

func TestConcurrentDecisionsOnSameProposalHaveSingleWinner(t *testing.T) {
	cfg := DefaultConfig()
	cfg.UndoWindowSeconds = 0
	st, err := OpenStore(t.TempDir(), cfg, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.AddProposal(sampleInput(CategoryFocus, "Concurrent", 90, nil))
	if err != nil {
		t.Fatal(err)
	}
	const workers = 16
	type result struct {
		decision Decision
		id       DecisionID
		res      DecideResult
		err      error
	}
	results := make([]result, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			decision := DecisionApprove
			if i%2 == 1 {
				decision = DecisionReject
			}
			id := DecisionID(fmt.Sprintf("dec-%02d", i))
			res, err := st.ApplyDecision(p.ID, decision, id, "")
			results[i] = result{decision: decision, id: id, res: res, err: err}
		}(i)
	}
	close(start)
	wg.Wait()

	var winner *result
	for i := range results {
		r := &results[i]
		if r.err == nil {
			if winner != nil {
				t.Fatalf("more than one decision succeeded: %+v and %+v", *winner, *r)
			}
			winner = r
			continue
		}
		if !errors.Is(r.err, ErrInvalidTransition) {
			t.Fatalf("worker %d unexpected error: %v", i, r.err)
		}
	}
	if winner == nil {
		t.Fatal("no decision succeeded")
	}
	got, err := st.Get(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	switch winner.decision {
	case DecisionApprove:
		if got.Status != StatusQueued || got.Decision != DecisionApprove {
			t.Fatalf("approve winner state = %+v", got)
		}
	case DecisionReject:
		if got.Status != StatusRejected || got.Decision != DecisionReject {
			t.Fatalf("reject winner state = %+v", got)
		}
	}
	for _, rec := range st.Taste() {
		if rec.Category == CategoryFocus && rec.Approved+rec.Rejected+rec.Deferred != 1 {
			t.Fatalf("taste counts = %+v", rec)
		}
	}
	replay, err := st.ApplyDecision(p.ID, winner.decision, winner.id, "")
	if err != nil || !replay.Idempotent || replay.Proposal.Status != got.Status {
		t.Fatalf("idempotent replay = %+v err=%v", replay, err)
	}
}

func TestConcurrentDuplicateProposalsHaveSingleWinner(t *testing.T) {
	st, err := OpenStore(t.TempDir(), DefaultConfig(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	const workers = 8
	errs := make([]error, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			in := sampleInput(CategoryFocus, fmt.Sprintf("Card %d", i), 90, nil)
			in.DedupeKey = "same-key"
			_, errs[i] = st.AddProposal(in)
		}(i)
	}
	close(start)
	wg.Wait()
	succeeded := 0
	for _, err := range errs {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrDuplicateProposal):
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if succeeded != 1 {
		t.Fatalf("succeeded = %d, want 1", succeeded)
	}
	if pending, _, _, err := st.Deck(); err != nil || len(pending) != 1 {
		t.Fatalf("pending = %d err=%v", len(pending), err)
	}
}

func TestUndoAndRequeueRespectDeckCapacity(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxPending = 3
	st, err := OpenStore(t.TempDir(), cfg, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	deferred, err := st.AddProposal(sampleInput(CategoryCalendar, "Deferred", 90, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ApplyDecision(deferred.ID, DecisionDefer, "defer-d", "later"); err != nil {
		t.Fatal(err)
	}
	rejected, err := st.AddProposal(sampleInput(CategoryCleanup, "Rejected", 90, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ApplyDecision(rejected.ID, DecisionReject, "reject-r", ""); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < cfg.MaxPending; i++ {
		if _, err := st.AddProposal(sampleInput(CategoryFocus, fmt.Sprintf("Pending %d", i), 90, nil)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Requeue(deferred.ID); !errors.Is(err, ErrDeckFull) {
		t.Fatalf("requeue over capacity = %v, want ErrDeckFull", err)
	}
	if _, err := st.Undo(rejected.ID); !errors.Is(err, ErrDeckFull) {
		t.Fatalf("undo over capacity = %v, want ErrDeckFull", err)
	}
	gotD, err := st.Get(deferred.ID)
	if err != nil || gotD.Status != StatusDeferred || gotD.Decision != DecisionDefer {
		t.Fatalf("failed requeue changed deferred card: %+v err=%v", gotD, err)
	}
	gotR, err := st.Get(rejected.ID)
	if err != nil || gotR.Status != StatusRejected || gotR.Decision != DecisionReject {
		t.Fatalf("failed undo changed rejected card: %+v err=%v", gotR, err)
	}

	pending, _, _, err := st.Deck()
	if err != nil || len(pending) != cfg.MaxPending {
		t.Fatalf("pending = %d err=%v", len(pending), err)
	}
	if _, err := st.ApplyDecision(pending[0].ID, DecisionReject, "reject-p0", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Requeue(deferred.ID); err != nil {
		t.Fatalf("requeue with free slot: %v", err)
	}
	pending, _, _, err = st.Deck()
	if err != nil || len(pending) != cfg.MaxPending {
		t.Fatalf("pending after requeue = %d err=%v", len(pending), err)
	}
	if _, err := st.Undo(rejected.ID); !errors.Is(err, ErrDeckFull) {
		t.Fatalf("undo over capacity again = %v, want ErrDeckFull", err)
	}
	var victim ProposalID
	for _, p := range pending {
		if p.ID != deferred.ID {
			victim = p.ID
			break
		}
	}
	if victim == "" {
		t.Fatal("no victim card to reject")
	}
	if _, err := st.ApplyDecision(victim, DecisionReject, "reject-p1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Undo(rejected.ID); err != nil {
		t.Fatalf("undo with free slot: %v", err)
	}
	pending, _, _, err = st.Deck()
	if err != nil || len(pending) != cfg.MaxPending {
		t.Fatalf("pending after undo = %d err=%v", len(pending), err)
	}
}

func TestStorageErrorsHidePaths(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenStore(dir, DefaultConfig(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.AddProposal(sampleInput(CategoryFocus, "Focus", 90, nil))
	if err != nil {
		t.Fatal(err)
	}
	a := &app{
		store:    st,
		executor: NewExecutor(st, nil, nil),
		proposer: NewProposer(st, nil, nil, time.Now, nil),
		now:      time.Now,
	}
	defer a.close()
	st.mu.Lock()
	st.dir = filepath.Join(dir, "missing")
	st.mu.Unlock()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/quickpick/proposals/"+p.ID.String()+"/decide", strings.NewReader(`{"decision":"approve","decision_id":"err-1"}`))
	a.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var apiErr apiError
	if err := json.Unmarshal(rec.Body.Bytes(), &apiErr); err != nil {
		t.Fatal(err)
	}
	if apiErr.Code != "internal" || apiErr.Error != "internal error" {
		t.Fatalf("api error = %+v", apiErr)
	}
	if body := rec.Body.String(); strings.Contains(body, dir) || strings.Contains(body, "proposals.json") || strings.Contains(body, "no such file") {
		t.Fatalf("api error leaked storage details: %s", body)
	}

	callParams, err := json.Marshal(wire.ConnectorCallParams{
		Contribution: "quickpick",
		Name:         toolPropose,
		Args:         json.RawMessage(`{"category":"focus","trigger_reason":"test","title":"Test","actions":["step"],"risk_level":"low","confidence":90,"saved_mins":5,"exec_spec":{"tool":"focus.set"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, callErr := a.connectorHandler()(context.Background(), "tools.call", callParams)
	var extErr *ext.Error
	if !errors.As(callErr, &extErr) || extErr.Code != "internal" || extErr.Message != "internal error" {
		t.Fatalf("connector error = %#v", callErr)
	}
	if strings.Contains(callErr.Error(), dir) || strings.Contains(callErr.Error(), "proposals.json") {
		t.Fatalf("connector error leaked storage details: %v", callErr)
	}

	_, pageErr := a.actPage(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Action: actApprove + p.ID.String(),
		Locale: "en",
	}})
	extErr = nil
	if !errors.As(pageErr, &extErr) || extErr.Code != "internal" || extErr.Message != "internal error" {
		t.Fatalf("page error = %#v", pageErr)
	}
	if strings.Contains(pageErr.Error(), dir) || strings.Contains(pageErr.Error(), "proposals.json") {
		t.Fatalf("page error leaked storage details: %v", pageErr)
	}

	st.mu.Lock()
	st.dir = dir
	st.mu.Unlock()
	if got, err := st.Get(p.ID); err != nil || got.Status != StatusPending {
		t.Fatalf("failed decisions changed the proposal: %+v err=%v", got, err)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/quickpick/proposals/"+p.ID.String()+"/decide", strings.NewReader(`{"decision":"approve","decision_id":""}`))
	a.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "decision_id is required") {
		t.Fatalf("validation error was hidden: %d %s", rec.Code, rec.Body.String())
	}
}
