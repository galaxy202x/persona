package taskapp

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTakeoverAndRetryClaimOneStart(t *testing.T) {
	b := NewStartClaims()
	const id = "work"
	ready := make(chan struct{})
	took := make(chan bool)
	var hold StartClaim
	go func() {
		<-ready
		var err error
		hold, err = b.ClaimTakeover(id)
		took <- err == nil
	}()
	close(ready)
	first, retry := b.Claim(id)
	if <-took == retry {
		t.Fatalf("want one starter, retry won = %t", retry)
	}
	waiter, claimed := b.Claim(id)
	if claimed || !b.InFlight(id) {
		t.Fatal("a second caller missed the pending start")
	}
	want := ""
	if retry {
		want = "replacement"
		b.Finish(first, proto.Session{SessionID: want}, false)
	} else {
		b.Finish(hold, proto.Session{}, false)
	}
	if got, err := waiter.Wait(time.Second, true); err != nil || got.SessionID != want {
		t.Fatalf("waiter received %q, %v, want %q", got.SessionID, err, want)
	}
	if held, busy := b.TakeoverStatus(id); held || busy {
		t.Fatal("the completed task still owns a start")
	}
}

func TestInboxReservationAndLateStartRelease(t *testing.T) {
	b := NewStartClaims()
	const id = "inbox"
	hold := b.ReserveInbox(id)
	if _, err := b.ClaimTakeover(id); err == nil || b.InFlight(id) {
		t.Fatal("an Inbox reservation blocks takeover without starting an agent")
	}
	first, claimed := b.Claim(id)
	if !claimed {
		t.Fatal("a reservation without a start would strand a routed message")
	}
	b.Finish(hold, proto.Session{}, false)
	if !b.TaskStartOnWay(id) {
		t.Fatal("releasing the Inbox reservation ended a different start")
	}
	b.Finish(first, proto.Session{}, false)
	second, claimed := b.Claim(id)
	b.Finish(first, proto.Session{}, false)
	if !claimed || !b.TaskStartOnWay(id) {
		t.Fatal("a late release lost the next start")
	}
	b.Finish(second, proto.Session{}, false)
}

func TestStartClaimWaiterAfterDuplicateDrop(t *testing.T) {
	b := NewStartClaims()
	const id = "work"
	retry, _ := b.Claim(id)
	retry = b.TrackPlan(id, retry, true, false)
	waiter, claimed := b.Claim(id)
	if claimed || !b.DropDuplicate(retry, true) || b.InFlight(id) {
		t.Fatal("the duplicate did not relinquish both marks before settlement")
	}
	next, claimed := b.Claim(id)
	if !claimed {
		t.Fatal("the next start could not claim the task")
	}
	b.Finish(retry, proto.Session{SessionID: "first"}, false)
	if got, err := waiter.Wait(time.Second, true); err != nil || got.SessionID != "first" {
		t.Fatalf("old waiter received %q, %v", got.SessionID, err)
	}
	if !b.TaskStartOnWay(id) {
		t.Fatal("the old completion released the new claim")
	}
	b.Finish(next, proto.Session{}, false)
}

func TestStartClaimDuplicateLeavesOriginal(t *testing.T) {
	b := NewStartClaims()
	const id = "queued"
	first := b.TrackPlan(id, b.TrackAdmission(id), false, false)
	duplicate := b.TrackPlan(id, b.TrackAdmission(id), false, false)
	if !b.DropDuplicate(duplicate, false) {
		t.Fatal("two queued starts collided without a duplicate")
	}
	b.Finish(duplicate, proto.Session{}, false)
	if !b.AdmissionBusy(id) || b.DropDuplicate(first, false) {
		t.Fatal("the duplicate lost or retained an admission mark")
	}
	// The remaining plan must still block a reconnect even after its twin finishes.
	replay, _ := b.Claim(id)
	if !b.DropDuplicate(replay, false) {
		t.Fatal("reconnect missed the original start")
	}
	b.Finish(replay, proto.Session{}, false)
	b.Finish(first, proto.Session{}, false)
	if b.InFlight(id) {
		t.Fatal("the last completion left marks behind")
	}
}

func TestStartClaimSimultaneousRefusals(t *testing.T) {
	b := NewStartClaims()
	const id = "parallel"
	a := b.TrackPlan(id, StartClaim{}, false, false)
	c := b.TrackPlan(id, StartClaim{}, false, false)
	ready, dropped := make(chan struct{}), make(chan bool)
	go func() {
		<-ready
		dropped <- b.DropDuplicate(a, false)
	}()
	close(ready)
	if second := b.DropDuplicate(c, false); second == <-dropped {
		t.Fatalf("both refusals got duplicate = %t, want exactly one", second)
	}
	b.Finish(a, proto.Session{}, false)
	b.Finish(c, proto.Session{}, false)
}

func TestStartClaimWorkspaceRefusals(t *testing.T) {
	b := NewStartClaims()
	const id = "work"
	ordinary := b.TrackPlan(id, StartClaim{}, false, false)
	if b.DropDuplicate(ordinary, false) {
		t.Fatal("a single ordinary or workspace start counted itself")
	}
	if _, err := b.ClaimTakeover(id); err == nil {
		t.Fatal("takeover missed a plan start")
	}
	admission := b.TrackAdmission(id)
	if !b.DropDuplicate(ordinary, false) {
		t.Fatal("ordinary start missed the admission write")
	}
	b.Finish(ordinary, proto.Session{}, false)
	if _, err := b.ClaimTakeover(id); err == nil {
		t.Fatal("takeover missed an admission dispatch")
	}
	queued := b.TrackPlan(id, admission, true, false)
	if b.DropDuplicate(queued, false) {
		t.Fatal("a queued retry counted itself")
	}
	b.Finish(queued, proto.Session{}, false)
	replay, _ := b.Claim(id)
	if b.DropDuplicate(replay, false) {
		t.Fatal("a reconnect counted itself")
	}
	ordinary = b.TrackPlan(id, StartClaim{}, false, false)
	if !b.DropDuplicate(ordinary, false) {
		t.Fatal("ordinary start missed the unrelated retry")
	}
	b.Finish(ordinary, proto.Session{}, false)
	b.Finish(replay, proto.Session{}, false)
}

func TestStartClaimGateAndReuseDoNotOwnOtherMarks(t *testing.T) {
	b := NewStartClaims()
	const id = "gated"
	admission := b.TrackAdmission(id)
	retry, _ := b.Claim(id)
	gate := b.TrackPlan(id, StartClaim{}, true, true)
	if b.DropDuplicate(gate, false) || !b.DropDuplicate(gate, true) {
		t.Fatal("a gated retry needs independent evidence of a duplicate")
	}
	b.Finish(gate, proto.Session{}, false)
	if !b.TaskStartOnWay(id) {
		t.Fatal("finishing the gated retry released another retry")
	}
	b.Finish(retry, proto.Session{}, false)
	if !b.AdmissionBusy(id) {
		t.Fatal("finishing a gated start took an admission it did not own")
	}
	b.Finish(admission, proto.Session{}, false)
	hold, err := b.ClaimTakeover(id)
	if err != nil {
		t.Fatal(err)
	}
	plan := b.TrackPlan(id, hold, true, false)
	if b.DropDuplicate(plan, false) || !b.DropDuplicate(plan, true) || !b.TaskStartOnWay(id) {
		t.Fatal("a takeover must keep its routed messages until settlement")
	}
	b.Finish(plan, proto.Session{}, false)
	if held, busy := b.TakeoverStatus(id); held || busy {
		t.Fatal("the takeover remained after settlement")
	}
}

func TestStartActivitySurvivesOverlappingReleases(t *testing.T) {
	b := NewStartClaims()
	const id = "queued"
	a, c := b.TrackAdmission(id), b.TrackAdmission(id)
	first := b.TrackPlan(id, StartClaim{}, false, false)
	last := b.TrackPlan(id, StartClaim{}, false, false)
	b.Finish(a, proto.Session{}, false)
	b.Finish(first, proto.Session{}, false)
	if !b.AdmissionBusy(id) || b.TaskStartOnWay(id) {
		t.Fatal("one admission retry should remain, without a successor")
	}
	b.Finish(c, proto.Session{}, false)
	if b.AdmissionBusy(id) || !b.InFlight(id) {
		t.Fatal("the plan goroutine should remain after the queue write settles")
	}
	replay, _ := b.Claim(id)
	if !b.DropDuplicate(replay, false) {
		t.Fatal("the reconnect missed a plan start")
	}
	b.Finish(replay, proto.Session{}, false)
	b.Finish(last, proto.Session{}, false)
	if b.InFlight(id) {
		t.Fatal("the last plan release left an in-flight start")
	}
}
