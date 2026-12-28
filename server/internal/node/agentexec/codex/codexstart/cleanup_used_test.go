package codexstart_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestCloseUnusedLeavesUsedSessionUntouched(t *testing.T) {
	created := &host.Created{Pane: host.ParsePane("w1:p2"), SpaceID: "w1", SlotID: "w1:t2"}

	t.Run("used right after closing pane", func(t *testing.T) {
		org := &stubOrganizer{}
		var deleted, stopped, archived, unclaimed, notified, forgotten int
		var logs []string
		looks := []bool{false, true}
		used := func() bool {
			v := looks[0]
			if len(looks) > 1 {
				looks = looks[1:]
			}
			return v
		}
		p := codexstart.CleanupPorts{
			Logf:                 func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
			DeleteAgent:          func(string, string) { deleted++ },
			StopState:            func(string) { stopped++ },
			NativeArchive:        func(context.Context, string) error { archived++; return nil },
			ArchiveBusyCode:      "busy",
			AgentPane:            func(string) (string, bool) { return "", false },
			Interrupt:            func(context.Context, string) error { return nil },
			Unclaim:              func(string) { unclaimed++ },
			Notify:               func() { notified++ },
			CleanupFailedMessage: func(_, reason string) string { return reason },
			CleanupTimeoutMessage: func(reason string) string {
				return reason
			},
		}

		err := codexstart.CloseUnused(
			t.Context(),
			codexstart.NewAbandonedStart(org, created, "w1", "thread-used-1"),
			p,
			used,
			func() { forgotten++ },
		)
		if !errors.Is(err, codexstart.ErrUsed) {
			t.Fatalf("CloseUnused = %v, want ErrUsed", err)
		}
		if deleted != 0 || stopped != 0 || archived != 0 || unclaimed != 0 || notified != 0 || forgotten != 0 {
			t.Fatalf("used session mutated: deleted=%d stopped=%d archived=%d unclaimed=%d notified=%d forgotten=%d",
				deleted, stopped, archived, unclaimed, notified, forgotten)
		}
		for _, line := range logs {
			if strings.Contains(line, "native archive done") {
				t.Fatalf("unexpected archive-done log on used session: %q", line)
			}
		}
	})

	t.Run("used on archive retry", func(t *testing.T) {
		org := &stubOrganizer{}
		var deleted, stopped, archived, unclaimed, notified, forgotten int
		var logs []string
		looks := []bool{false, false, true}
		used := func() bool {
			v := looks[0]
			if len(looks) > 1 {
				looks = looks[1:]
			}
			return v
		}
		p := codexstart.CleanupPorts{
			Logf:        func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
			DeleteAgent: func(string, string) { deleted++ },
			StopState:   func(string) { stopped++ },
			NativeArchive: func(context.Context, string) error {
				archived++
				return &rpc.Error{Code: "busy", Message: "turn running"}
			},
			ArchiveBusyCode:       "busy",
			AgentPane:             func(string) (string, bool) { return "", false },
			Interrupt:             func(context.Context, string) error { return nil },
			Unclaim:               func(string) { unclaimed++ },
			Notify:                func() { notified++ },
			CleanupFailedMessage:  func(_, reason string) string { return reason },
			CleanupTimeoutMessage: func(reason string) string { return reason },
		}

		err := codexstart.CloseUnused(
			t.Context(),
			codexstart.NewAbandonedStart(org, created, "w1", "thread-used-2"),
			p,
			used,
			func() { forgotten++ },
		)
		if !errors.Is(err, codexstart.ErrUsed) {
			t.Fatalf("CloseUnused = %v, want ErrUsed", err)
		}
		if archived != 1 {
			t.Fatalf("archived attempts = %d, want 1", archived)
		}
		if stopped != 0 || unclaimed != 0 || notified != 0 || forgotten != 0 {
			t.Fatalf("used session finalized after busy retry: stopped=%d unclaimed=%d notified=%d forgotten=%d",
				stopped, unclaimed, notified, forgotten)
		}
		for _, line := range logs {
			if strings.Contains(line, "native archive done") {
				t.Fatalf("unexpected archive-done log on used session: %q", line)
			}
		}
	})

	t.Run("unused session archives and cleans up", func(t *testing.T) {
		org := &stubOrganizer{}
		var order []string
		p := codexstart.CleanupPorts{
			Logf:        func(string, ...any) {},
			DeleteAgent: func(string, string) { order = append(order, "delete") },
			StopState:   func(string) { order = append(order, "stop") },
			NativeArchive: func(context.Context, string) error {
				order = append(order, "archive")
				return nil
			},
			ArchiveBusyCode:       "busy",
			AgentPane:             func(string) (string, bool) { return "", false },
			Interrupt:             func(context.Context, string) error { return nil },
			Unclaim:               func(string) { order = append(order, "unclaim") },
			Notify:                func() { order = append(order, "notify") },
			CleanupFailedMessage:  func(_, reason string) string { return reason },
			CleanupTimeoutMessage: func(reason string) string { return reason },
		}

		err := codexstart.CloseUnused(
			t.Context(),
			codexstart.NewAbandonedStart(org, created, "w1", "thread-unused"),
			p,
			func() bool { return false },
			func() { order = append(order, "forget") },
		)
		if err != nil {
			t.Fatalf("CloseUnused = %v, want nil", err)
		}
		want := "delete,archive,stop,unclaim,notify,forget"
		if got := strings.Join(order, ","); got != want {
			t.Fatalf("cleanup order = %q, want %q", got, want)
		}
	})
}
