package truth

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentLiveDoesNotConfuseWorkingPollingWithAnUnattendedTask(t *testing.T) {
	now := time.Now()
	stale := now.Add(-2 * time.Hour)
	working := proto.Session{State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: stale,
		ActivityAt: &stale, Starting: false}
	if !AgentLive(working, now, 30*time.Minute) {
		t.Fatal("a currently working session is a carrier even when its progress clock is old")
	}
	starting := proto.Session{State: proto.StateIdle, Status: proto.StatusIdle, Starting: true}
	if !AgentLive(starting, now, 30*time.Minute) {
		t.Fatal("a starting agent is a carrier")
	}
	justStopped := proto.Session{State: proto.StateIdle, Status: proto.StatusIdle, UpdatedAt: now.Add(-time.Minute)}
	if !AgentLive(justStopped, now, 30*time.Minute) {
		t.Fatal("a just-stopped session gets handoff settling grace")
	}
	oldStopped := proto.Session{State: proto.StateIdle, Status: proto.StatusIdle, UpdatedAt: now.Add(-time.Hour)}
	if AgentLive(oldStopped, now, 30*time.Minute) {
		t.Fatal("an old clean stop is not a carrier")
	}
}

func TestProgressLiveUsesTaskReportsSeparatelyFromNodeTimestamps(t *testing.T) {
	now := time.Now()
	if !ProgressLive(now.Add(-5*time.Minute), now, 30*time.Minute) {
		t.Fatal("recent progress report must count")
	}
	if ProgressLive(now.Add(-2*time.Hour), now, 30*time.Minute) {
		t.Fatal("old progress report must not count")
	}
	if ProgressLive(time.Time{}, now, 30*time.Minute) {
		t.Fatal("missing progress report must not count")
	}
}

func TestAgentLiveWhileParkRefused(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]proto.Session{
		"unverified working":                     {Agent: "agy", PaneID: "pane", State: proto.StateWorking},
		"unverified unread with background work": {Agent: "agy", PaneID: "pane", State: proto.StateUnread, BackgroundWorking: true},
		"working status":                         {State: proto.StateUnread, Status: proto.StatusWorking},
		"queued":                                 {Queued: []string{"continue"}},
		"relayed":                                {QueuedRelayed: 1},
		"compacting":                             {Compaction: &proto.Compaction{State: proto.CompactionRunning}},
	} {
		c.SessionID = "worker"
		if _, busy := taskapp.ParkPresence([]proto.Session{c}, c.SessionID, nil); !busy {
			t.Fatalf("%s: expected execution to block parking", name)
		}
		for _, minute := range []int{0, 3, 5} {
			at := now.Add(time.Duration(minute) * time.Minute)
			c.ActivityAt = &at
			if !AgentLive(c, at, 30*time.Minute) {
				t.Errorf("%s: unattended at minute %d", name, minute)
			}
		}
	}
}

func TestAgentLiveRejectsStoppedRows(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]proto.Session{
		"silent":            {TurnError: "no output", TurnErrorKind: proto.TurnErrorNoOutput, BackgroundWorking: true},
		"upstream":          {TurnError: "unavailable", TurnErrorCode: proto.TurnErrorUpstreamUnavailable, QueuedRelayed: 1},
		"unverified unread": {Agent: "agy", PaneID: "pane"},
	} {
		c.State, c.Status, c.UpdatedAt = proto.StateUnread, proto.StatusDone, now
		if AgentLive(c, now, 30*time.Minute) {
			t.Errorf("%s: stopped row counted as live", name)
		}
	}
}

func TestStartupGraceActive(t *testing.T) {
	base := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name           string
		createdAt, now time.Time
		grace          time.Duration
		hasAgents      bool
		startErr       bool
		hasReview      bool
		want           bool
	}{
		{name: "fresh task within grace", createdAt: base, now: base.Add(15 * time.Second), grace: StartupGrace, want: true},
		{name: "just before grace boundary", createdAt: base, now: base.Add(StartupGrace - time.Nanosecond), grace: StartupGrace, want: true},
		{name: "at exact grace boundary", createdAt: base, now: base.Add(StartupGrace), grace: StartupGrace, want: false},
		{name: "past grace", createdAt: base, now: base.Add(StartupGrace + time.Minute), grace: StartupGrace, want: false},
		{name: "tiny clock skew", createdAt: base.Add(50 * time.Millisecond), now: base, grace: StartupGrace, want: true},
		{name: "far future createdAt rejected", createdAt: base.Add(5 * time.Minute), now: base, grace: StartupGrace, want: false},
		{name: "zero createdAt", createdAt: time.Time{}, now: base, grace: StartupGrace, want: false},
		{name: "non-positive grace", createdAt: base, now: base.Add(time.Second), grace: 0, want: false},
		{name: "linked agent gets no grace", createdAt: base, now: base.Add(10 * time.Second), grace: StartupGrace, hasAgents: true, want: false},
		{name: "start error gets no grace", createdAt: base, now: base.Add(10 * time.Second), grace: StartupGrace, startErr: true, want: false},
		{name: "post-launch supervision state gets no grace", createdAt: base, now: base.Add(10 * time.Second), grace: StartupGrace, hasReview: true, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := StartupGraceActive(tc.createdAt, tc.now, tc.grace, tc.hasAgents, tc.startErr, tc.hasReview)
			if got != tc.want {
				t.Fatalf("StartupGraceActive = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReviewActive(t *testing.T) {
	now := time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)
	settle, rework := 10*time.Minute, 30*time.Minute
	if !ReviewActive(true, false, false, false, "", time.Time{}, time.Time{}, now, settle, rework) {
		t.Fatal("autoReview must stay active")
	}
	if !ReviewActive(false, true, false, false, "", time.Time{}, time.Time{}, now, settle, rework) {
		t.Fatal("waitActive must stay active")
	}
	if !ReviewActive(false, false, true, false, "", time.Time{}, time.Time{}, now, settle, rework) {
		t.Fatal("decidedParkUntold must stay active")
	}
	if !ReviewActive(false, false, false, true, "", time.Time{}, time.Time{}, now, settle, rework) {
		t.Fatal("legacyPriorityOpen must stay active")
	}
	if !ReviewActive(false, false, false, false, "pending_review", now.Add(-5*time.Minute), time.Time{}, now, settle, rework) {
		t.Fatal("pending_review inside settle must stay active")
	}
	if ReviewActive(false, false, false, false, "pending_review", now.Add(-10*time.Minute), time.Time{}, now, settle, rework) {
		t.Fatal("pending_review at settle boundary must not stay active")
	}
	if !ReviewActive(false, false, false, false, "rework", time.Time{}, now.Add(-15*time.Minute), now, settle, rework) {
		t.Fatal("rework inside grace must stay active")
	}
	if ReviewActive(false, false, false, false, "rework", time.Time{}, now.Add(-30*time.Minute), now, settle, rework) {
		t.Fatal("rework at grace boundary must not stay active")
	}
	if ReviewActive(false, false, false, false, "", time.Time{}, now, now, settle, rework) {
		t.Fatal("empty state with no flags must not stay active")
	}
}

func TestQueuedLaunchActive(t *testing.T) {
	for _, tc := range []struct {
		name    string
		key     string
		skipped bool
		taskErr string
		want    bool
	}{
		{name: "pending placement", key: "pending_placement", want: true},
		{name: "workspace queue", key: "workspace_busy", want: true},
		{name: "admission retry", key: "admission_load", want: true},
		{name: "reconnect wait", key: "reconnect", want: true},
		{name: "empty key", key: "", want: true},
		{name: "todo blockers deferred to dependency logic", key: "todo_blockers", want: false},
		{name: "request prerequisites deferred to dependency logic", key: "request_prerequisites", want: false},
		{name: "workflow budget pause", key: "workflow_budget_paused", want: false},
		{name: "skipped task", key: "pending_placement", skipped: true, want: false},
		{name: "errored task", key: "pending_placement", taskErr: "failed", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := QueuedLaunchActive(tc.key, tc.skipped, tc.taskErr); got != tc.want {
				t.Fatalf("QueuedLaunchActive(%q, %v, %q) = %v, want %v", tc.key, tc.skipped, tc.taskErr, got, tc.want)
			}
		})
	}
}
