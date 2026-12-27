package runtimereg

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestBuildAndAppendAwayRules(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	keep := time.Hour

	// Daemon runtimes produce no away rows.
	if _, ok := BuildAway("remote", []proto.Session{{SessionID: "s1"}}, map[string]string{"s1": "t1"}, nil, now); ok {
		t.Fatal("daemon runtime produced away record")
	}

	rows := []proto.Session{
		{
			SessionID: "s1",
			Status:    proto.StatusWorking,
			Starting:  true,
			Queued:    []string{"q1"},
			Hierarchy: &proto.SessionHierarchy{QueuedUnconfirmed: []int{1}},
			Capabilities: &proto.SessionCapabilities{
				Read: true, Send: true, Fork: true, Interrupt: true,
				Close: proto.Bool(true), Rename: proto.Bool(true),
				Modes: proto.CanModes(true), Model: proto.CanModes(true),
				Rewind: proto.CanModes(true), RewindCode: proto.CanModes(true),
				EditInPlace: true, SupervisionPolicy: true,
			},
		},
		{SessionID: "s2", Status: proto.StatusIdle}, // no transcript -> omitted
	}
	rows[0].SetAskingParentSessionID("parent-1")
	a, ok := BuildAway("", rows, map[string]string{"s1": "t1"}, map[string][]string{"s1": {"e1", "e2"}}, now)
	if !ok || len(a.Rows) != 1 {
		t.Fatalf("BuildAway = %+v, %v", a, ok)
	}
	r := a.Rows[0]
	if r.Status != proto.StatusOffline || r.Starting || len(r.Queued) != 0 ||
		(r.Hierarchy != nil && len(r.Hierarchy.QueuedUnconfirmed) != 0) || !r.IsSubagent || r.ParentSessionID != "parent-1" ||
		r.AskingParentSessionID() != "" {
		t.Fatalf("away row not normalized: %+v", r)
	}
	if c := r.Capabilities; c == nil || !c.Read || !c.Send || c.Fork || c.Interrupt ||
		*c.Close || *c.Rename || *c.Modes || *c.Model || *c.Rewind || *c.RewindCode ||
		c.EditInPlace || c.SupervisionPolicy || *c.QueueEdit || *c.QueueSendNow {
		t.Fatalf("away row capabilities not restricted: %+v", c)
	}

	away := map[string]Away{
		"rt-b":   {Rows: []proto.Session{{SessionID: "s1"}, {SessionID: "s-shared"}}, Transcripts: map[string]string{"s1": "t1"}, Earlier: map[string][]string{"s1": {"e1"}}, Gone: now},
		"rt-a":   {Rows: []proto.Session{{SessionID: "s-shared"}, {SessionID: "s-owned"}}, Transcripts: map[string]string{"s-shared": "t-shared"}, Gone: now},
		"rt-old": {Rows: []proto.Session{{SessionID: "s-expired"}}, Transcripts: map[string]string{"s-expired": "t-exp"}, Gone: now.Add(-keep - time.Second)},
	}
	got := AppendAway(nil, away, func(sid string) bool { return sid == "s-owned" }, now, keep)
	var ids []string
	for _, s := range got {
		ids = append(ids, s.SessionID)
	}
	// rt-a is sorted before rt-b; s-owned is skipped; s-shared appears once; rt-old is pruned.
	if !slices.Equal(ids, []string{"s-shared", "s1"}) {
		t.Fatalf("AppendAway ids = %v, want [s-shared s1]", ids)
	}
	if _, still := away["rt-old"]; still {
		t.Fatal("expired runtime not pruned from away map")
	}
	if gotT := AwayTranscript(away, "s1", now, keep); gotT != "t1" {
		t.Fatalf("AwayTranscript = %q, want t1", gotT)
	}
	if gotE := AwayEarlier(away, "s1", now, keep); !slices.Equal(gotE, []string{"e1"}) {
		t.Fatalf("AwayEarlier = %v, want [e1]", gotE)
	}
	if gotT := AwayTranscript(away, "s1", now.Add(keep+time.Second), keep); gotT != "" {
		t.Fatalf("expired AwayTranscript = %q, want empty", gotT)
	}
	if gotE := AwayEarlier(away, "s1", now.Add(keep+time.Second), keep); gotE != nil {
		t.Fatalf("expired AwayEarlier = %v, want nil", gotE)
	}
}

func TestAwayBackwardClockStepExpiresAndPrunes(t *testing.T) {
	gone := time.Unix(1_700_000_000, 0).UTC()
	earlierNow := gone.Add(-time.Second)
	keep := time.Hour

	away := map[string]Away{
		"rt-future": {
			Rows:         []proto.Session{{SessionID: "s1"}},
			Transcripts:  map[string]string{"s1": "t1"},
			Earlier:      map[string][]string{"s1": {"e1"}},
			CodexThreads: map[string]bool{"thread-1": true},
			Gone:         gone,
		},
	}

	if got := AwayTranscript(away, "s1", earlierNow, keep); got != "" {
		t.Fatalf("AwayTranscript on backward clock = %q, want empty", got)
	}
	if got := AwayEarlier(away, "s1", earlierNow, keep); got != nil {
		t.Fatalf("AwayEarlier on backward clock = %v, want nil", got)
	}
	if AwayHoldsThread(away, "s1", "thread-1", earlierNow, keep) {
		t.Fatal("AwayHoldsThread returned true on backward clock step")
	}
	// Read-only lookups must not mutate the map.
	if _, ok := away["rt-future"]; !ok {
		t.Fatal("read-only lookup mutated away map")
	}

	if rows := AppendAway(nil, away, nil, earlierNow, keep); len(rows) != 0 {
		t.Fatalf("AppendAway on backward clock = %+v, want empty", rows)
	}
	if _, still := away["rt-future"]; still {
		t.Fatal("AppendAway did not prune future-Gone entry")
	}
}

func TestAwayLookupsMatchAppendAwayOrder(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	keep := time.Hour

	away := map[string]Away{
		"rt-expired": {
			Rows:        []proto.Session{{SessionID: "s-shared"}},
			Transcripts: map[string]string{"s-shared": "t-expired"},
			Earlier:     map[string][]string{"s-shared": {"e-expired"}},
			Gone:        now.Add(-keep - time.Second),
		},
		"rt-a": {
			Rows:        []proto.Session{{SessionID: "s-shared"}},
			Transcripts: map[string]string{"s-shared": "t-a"},
			Earlier:     map[string][]string{"s-shared": {"e-a"}},
			Gone:        now,
		},
		"rt-b": {
			Rows:        []proto.Session{{SessionID: "s-shared"}},
			Transcripts: map[string]string{"s-shared": "t-b"},
			Earlier:     map[string][]string{"s-shared": {"e-b"}},
			Gone:        now,
		},
		"rt-c": {
			Rows:        []proto.Session{{SessionID: "s-shared"}},
			Transcripts: map[string]string{"s-shared": "t-c"},
			Earlier:     map[string][]string{"s-shared": nil},
			Gone:        now,
		},
		"rt-d": {
			Rows:        []proto.Session{{SessionID: "s-shared"}},
			Transcripts: map[string]string{"s-shared": "t-d"},
			Earlier:     map[string][]string{"s-shared": {"e-d"}},
			Gone:        now,
		},
	}

	for range 50 {
		if got := AwayTranscript(away, "s-shared", now, keep); got != "t-a" {
			t.Fatalf("AwayTranscript = %q, want t-a (sorted runtime order)", got)
		}
		if got := AwayEarlier(away, "s-shared", now, keep); !slices.Equal(got, []string{"e-a"}) {
			t.Fatalf("AwayEarlier = %v, want [e-a] (sorted runtime order)", got)
		}
	}
	if _, ok := away["rt-expired"]; !ok {
		t.Fatal("AwayTranscript/AwayEarlier unexpectedly mutated away map")
	}
}
