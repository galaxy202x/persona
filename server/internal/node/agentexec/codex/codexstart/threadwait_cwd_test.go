package codexstart_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

func TestWaitThreadUsesInjectedDirectoryIdentity(t *testing.T) {
	const (
		requestedCwd = "/Users/example/workspace"
		recordedCwd  = "/Users/example/Workspace"
		otherCwd     = "/Users/example/other"
	)

	for _, tc := range []struct {
		name       string
		rolloutCwd string
		wantID     string
	}{
		{name: "case variant of same directory", rolloutCwd: recordedCwd, wantID: "thread-1"},
		{name: "different directory", rolloutCwd: otherCwd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			began := time.Now()
			current := began
			claims := 0
			ports := codexstart.ThreadWaitPorts{
				Poll:        time.Millisecond,
				MaxWait:     10 * time.Millisecond,
				DialogPause: time.Millisecond,
				HomeBudget:  func() time.Duration { return time.Second },
				Homes:       func(string) []string { return []string{"home"} },
				Rollouts: func(string, time.Time) []codexstart.Rollout {
					return []codexstart.Rollout{{Path: "rollout", ID: "raw-1", Cwd: tc.rolloutCwd, Mtime: began}}
				},
				ThreadStart: func(string) (time.Time, string) { return began, "prompt" },
				PublicID:    func(string, string) string { return "thread-1" },
				Claim: func(string, string) bool {
					claims++
					return true
				},
				ReadPane:       func(context.Context, string) (string, error) { return "", nil },
				StartupFailure: func(context.Context, string, string) error { return nil },
				SendKeys:       func(context.Context, string, ...string) error { return nil },
				SkipUpdateKeys: func(string) []string { return nil },
				Sleep: func(_ context.Context, d time.Duration) bool {
					current = current.Add(d)
					return true
				},
				Now:          func() time.Time { return current },
				EvalSymlinks: func(path string) (string, error) { return path, nil },
				SameDir: func(left, right string) bool {
					return (left == recordedCwd && right == requestedCwd) || (left == requestedCwd && right == recordedCwd)
				},
				PaneIsCodex: func(context.Context, string) bool { return false },
			}

			got, err := codexstart.WaitThread(context.Background(), "pane", requestedCwd, "prompt", began, ports)
			if tc.wantID == "" {
				if err == nil || got != "" || claims != 0 {
					t.Fatalf("WaitThread = (%q, %v), claims=%d, want timeout without a claim", got, err, claims)
				}
				return
			}
			if err != nil || got != tc.wantID || claims != 1 {
				t.Fatalf("WaitThread = (%q, %v), claims=%d, want (%q, nil), one claim", got, err, claims, tc.wantID)
			}
		})
	}
}
