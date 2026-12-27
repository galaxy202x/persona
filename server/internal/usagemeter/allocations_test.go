package usagemeter

import (
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"testing"
	"time"
)

func TestAllocateConservesCounts(t *testing.T) {
	owner := devicewire.UsageOwner{DirectionID: "a", Role: devicewire.UsageWorker}
	lookup := func(machine, id string, minute int64) devicewire.UsageOwner { return owner }
	b := directionBucket(time.Now(), "~/repo", map[string]int64{"worker1": 1, "worker2": 2})
	got := Allocate("box", b.UsageBucket, b.Sessions, lookup)
	if len(got) != 1 || got[0].UsageOwner != owner || got[0].UsageTokens != directionCounts(3) {
		t.Fatalf("same owner or missing identity: %+v", got)
	}
	for _, change := range []func(*proto.UsageCounts){
		func(c *proto.UsageCounts) { c.Input++ },
		func(c *proto.UsageCounts) { c.Output-- },
		func(c *proto.UsageCounts) { c.Requests-- },
		func(c *proto.UsageCounts) { c.CacheRead = -1 },
		func(c *proto.UsageCounts) { c.CacheWrite = 1<<63 - 1 },
	} {
		bad := proto.UsageCounts(directionCounts(1))
		change(&bad)
		b.Sessions["worker1"] = bad
		if parts := Allocate("box", b.UsageBucket, b.Sessions, lookup); parts != nil {
			t.Fatalf("accepted malformed counts: %+v", parts)
		}
	}
	b = directionBucket(time.Now(), "~/repo", map[string]int64{"worker1": 1, "worker2": 2})
	b.Sessions[""] = b.Sessions["worker1"]
	delete(b.Sessions, "worker1")
	if got := Allocate("box", b.UsageBucket, b.Sessions, lookup); got != nil {
		t.Fatalf("accepted nonzero counts without a session: %+v", got)
	}
}

func TestAllocateIgnoresZeroTokenSessionsForMixedAndLocked(t *testing.T) {
	unknown := devicewire.UsageOwner{DirectionID: devicewire.UsageUnassigned, Role: devicewire.UsageUnknown}
	ownerA := devicewire.UsageOwner{DirectionID: "a", Role: devicewire.UsageWorker}
	lookup := func(_, sid string, _ int64) devicewire.UsageOwner {
		if sid == "worker1" {
			return ownerA
		}
		return devicewire.UsageOwner{}
	}

	b := directionBucket(time.Now(), "~/repo", map[string]int64{"missing": 5})
	b.Sessions["idle"] = proto.UsageCounts{}
	b.Sessions[""] = proto.UsageCounts{}
	got := Allocate("box", b.UsageBucket, b.Sessions, lookup)
	if len(got) != 1 || got[0].UsageOwner != unknown || got[0].UsageTokens != directionCounts(5) || got[0].Mixed || got[0].Locked {
		t.Fatalf("single active unknown session with zero-token entries: got %+v, want unmixed unlocked unknown", got)
	}

	b2 := directionBucket(time.Now(), "~/repo", map[string]int64{"worker1": 3})
	b2.Sessions["idle"] = proto.UsageCounts{}
	got2 := Allocate("box", b2.UsageBucket, b2.Sessions, lookup)
	if len(got2) != 1 || got2[0].UsageOwner != ownerA || got2[0].UsageTokens != directionCounts(3) || got2[0].Mixed || got2[0].Locked {
		t.Fatalf("single active known session with zero-token entry: got %+v, want unmixed unlocked ownerA", got2)
	}

	b3 := directionBucket(time.Now(), "~/repo", map[string]int64{"worker1": 3, "missing": 2})
	b3.Sessions["idle"] = proto.UsageCounts{}
	got3 := Allocate("box", b3.UsageBucket, b3.Sessions, lookup)
	if len(got3) != 2 {
		t.Fatalf("two active sessions: got %+v, want 2 parts", got3)
	}
	for _, p := range got3 {
		if !p.Mixed {
			t.Fatalf("two active sessions must remain Mixed: %+v", got3)
		}
		if p.UsageOwner == unknown && !p.Locked {
			t.Fatalf("mixed unknown session must remain Locked: %+v", got3)
		}
		if p.UsageOwner == ownerA && p.Locked {
			t.Fatalf("known session must not be Locked: %+v", got3)
		}
	}
}

func directionCounts(n int64) devicewire.UsageTokens {
	return devicewire.UsageTokens{Input: n, Output: 2 * n, CacheRead: 3 * n, CacheWrite: 4 * n, Requests: int(n)}
}

func directionBucket(at time.Time, dir string, sessions map[string]int64) proto.UsageReportBucket {
	b := proto.UsageReportBucket{UsageBucket: proto.UsageBucket{Minute: at.Unix(), Dir: dir, Model: "gateway/model-20261001", Launcher: "fast", Agent: "claude"}, Sessions: map[string]proto.UsageCounts{}}
	for id, n := range sessions {
		c := directionCounts(n)
		b.Input += c.Input
		b.Output += c.Output
		b.CacheRead += c.CacheRead
		b.CacheWrite += c.CacheWrite
		b.Requests += c.Requests
		b.Sessions[id] = proto.UsageCounts(c)
	}
	return b
}
