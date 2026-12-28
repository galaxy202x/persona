//go:build !assistant_shard || assistant_fleet

package agentdelivery_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const recoveryFirstError = "API Error: 529 Overloaded"

// retiredRetry mirrors the root's evidence inputs: the latest turn error and whether it was rate limited.
func retiredRetry(c proto.Session, e db.SessionWork) (db.SessionWork, bool) {
	failure, _ := models.LatestTurnError(c)
	return agentdelivery.RetiredRetry(c, e, failure, models.TransientRateLimited(c))
}

func TestRetiredRetryEvidence(t *testing.T) {
	at := time.Now().UTC()
	wake := at.Add(time.Minute)
	for _, c := range []struct {
		name    string
		on      string
		retries int
		status  string
		last    string
		later   time.Duration
		want    bool
	}{
		{name: "a pending automatic retry recovers", on: proto.WaitTransient, status: proto.StatusDone, later: time.Second, want: true},
		{name: "an exhausted retry recovers", on: proto.WaitUser, retries: 1, status: proto.StatusDone, later: time.Second, want: true},
		{name: "the same failure stays", on: proto.WaitTransient, status: proto.StatusDone, last: recoveryFirstError, later: time.Second},
		{name: "process exit is not recovery", on: proto.WaitTransient, status: proto.StatusOffline, later: time.Second},
		{name: "a running turn is not recovery", on: proto.WaitTransient, status: proto.StatusWorking, later: time.Second},
		{name: "the same row is not newer", on: proto.WaitTransient, status: proto.StatusDone},
		{name: "another user decision is untouched", on: proto.WaitUser, status: proto.StatusDone, later: time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := db.SessionWork{TurnAt: at, WakeAt: &wake, Retries: c.retries, InteractionID: "work_old",
				Work: proto.WorkState{Phase: proto.WorkBlocked, On: c.on, WakeAt: wake, InteractionID: "work_old"}}
			row := proto.Session{Status: c.status, UpdatedAt: at.Add(c.later), LastText: c.last, State: proto.StateUnread}
			got, ok := retiredRetry(row, e)
			if ok != c.want {
				t.Fatalf("recovered = %v, want %v; work %+v", ok, c.want, got)
			}
			if ok && (got.Work.Phase == proto.WorkBlocked || got.WakeAt != nil || got.InteractionID != "" || !got.Work.WakeAt.IsZero() || got.Work.InteractionID != "") {
				t.Fatalf("retry attention survived retirement: %+v", got)
			}
		})
	}
}

func TestRetrySessionReadsOnlyRetryCandidates(t *testing.T) {
	reads := 0
	lookup := func(machine, sid string) (proto.Session, bool) {
		reads++
		if machine != "device" || sid != "session" {
			t.Fatalf("wrong session %q/%q", machine, sid)
		}
		return proto.Session{Status: proto.StatusDone}, true
	}
	e := db.SessionWork{MachineID: "device", SessionID: "session"}
	for i := 0; i < 100; i++ {
		e.Work.On = ""
		agentdelivery.RetrySession(e, lookup)
		e.Work.On = proto.WaitUser
		agentdelivery.RetrySession(e, lookup)
	}
	if reads != 0 {
		t.Fatalf("unrelated session reads = %d, want 0", reads)
	}
	for _, on := range []string{proto.WaitTransient, proto.WaitUser} {
		e.Work.On = on
		if on == proto.WaitUser {
			e.Retries = 1
		}
		if c, ok := agentdelivery.RetrySession(e, lookup); !ok || c.Status != proto.StatusDone {
			t.Fatalf("missing evidence for %q", on)
		}
	}
	if reads != 2 {
		t.Fatalf("candidate session reads = %d, want 2", reads)
	}
	if _, ok := agentdelivery.RetrySession(e, func(string, string) (proto.Session, bool) { return proto.Session{}, false }); ok {
		t.Fatal("absent session supplied evidence")
	}
}
