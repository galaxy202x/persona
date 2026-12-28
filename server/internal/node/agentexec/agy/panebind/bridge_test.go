package panebind

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A session whose turn ended keeps the companion working while finite background work it started still runs (#17200):
// a command, workflow or subagent, as a Background entry or a running Subagents / Workflows entry. A standing schedule
// (kind monitor) never ends and does not.
func TestAgyWorkingCountsFiniteBackgroundWork(t *testing.T) {
	idle := func(edit func(*proto.Session)) proto.Session {
		s := proto.Session{SessionID: "s1", Status: proto.StatusIdle}
		if edit != nil {
			edit(&s)
		}
		return s
	}
	task := func(kind proto.BackgroundTaskKind) proto.BackgroundTask {
		t := proto.BackgroundTask{ID: "s1/task-1", Kind: kind, StartedAt: time.Now()}
		if kind == proto.BackgroundTaskKindShell {
			t.Command = "make test" // a matched run_command carries its command line
		}
		return t
	}
	for _, tc := range []struct {
		name     string
		sessions []proto.Session
		want     bool
	}{
		{"no sessions", nil, false},
		{"idle", []proto.Session{idle(nil)}, false},
		{"working", []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}}, true},
		{"background command", []proto.Session{idle(func(s *proto.Session) { s.Background = []proto.BackgroundTask{task("shell")} })}, true},
		{"background workflow", []proto.Session{idle(func(s *proto.Session) { s.Background = []proto.BackgroundTask{task("workflow")} })}, true},
		{"background subagent", []proto.Session{idle(func(s *proto.Session) { s.Background = []proto.BackgroundTask{task("agent")} })}, true},
		{"only monitor schedules", []proto.Session{idle(func(s *proto.Session) {
			s.Background = []proto.BackgroundTask{task("monitor"), {ID: "s1/task-2", Kind: "monitor"}}
		})}, false},
		{"cron schedule reported as a shell", []proto.Session{idle(func(s *proto.Session) {
			s.Background = []proto.BackgroundTask{{ID: "s1/task-1", Kind: "shell", Description: "Cron: */5 * * * * Poll"}}
		})}, false},
		{"command described as cron", []proto.Session{idle(func(s *proto.Session) {
			s.Background = []proto.BackgroundTask{{ID: "s1/task-1", Kind: "shell", Description: "Cron: rotate logs", Command: "./rotate.sh"}}
		})}, true},
		{"unmatched timer reported as a shell", []proto.Session{idle(func(s *proto.Session) {
			s.Background = []proto.BackgroundTask{{ID: "s1/task-1", Kind: "shell", Description: "Timer: 60s"}}
		})}, false},
		{"unmatched task reported as a shell", []proto.Session{idle(func(s *proto.Session) {
			s.Background = []proto.BackgroundTask{{ID: "s1/task-1", Kind: "shell", Description: "Check status"}}
		})}, false},
		{"one-shot timer (monitor)", []proto.Session{idle(func(s *proto.Session) {
			s.Background = []proto.BackgroundTask{{ID: "s1/task-1", Kind: "monitor", Description: "Timer: 60s"}}
		})}, false},
		{"monitor beside a command", []proto.Session{idle(func(s *proto.Session) {
			s.Background = []proto.BackgroundTask{task("monitor"), {ID: "s1/task-2", Kind: "shell", Command: "./serve"}}
		})}, true},
		{"running subagent", []proto.Session{idle(func(s *proto.Session) { s.Subagents = []proto.Subagent{{ID: "a1", Running: true}} })}, true},
		{"finished subagent", []proto.Session{idle(func(s *proto.Session) { s.Subagents = []proto.Subagent{{ID: "a1"}} })}, false},
		{"running workflow", []proto.Session{idle(func(s *proto.Session) {
			s.Workflows = []proto.Workflow{{TaskID: "w1", Status: proto.WorkflowRunning, Running: true}}
		})}, true},
		{"finished workflow", []proto.Session{idle(func(s *proto.Session) {
			s.Workflows = []proto.Workflow{{TaskID: "w1", Status: proto.WorkflowCompleted}}
		})}, false},
		{"another session's command", []proto.Session{idle(nil), {SessionID: "s2", Status: proto.StatusDone,
			Background: []proto.BackgroundTask{{ID: "s2/task-1", Kind: "shell", Command: "make test"}}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompanionWorking(tc.sessions); got != tc.want {
				t.Fatalf("agyWorking() = %v, want %v", got, tc.want)
			}
		})
	}
}
