package integration_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// An Antigravity session cut while its background command ran says on its row what became of the command
// (integrations/antigravity/src/dead-conversations.ts). The supervisor hears of it once, in these words, and not again
// when the row says later that the command is gone, or says the same after another switch of the companion.
func TestCutBackgroundCommandIsToldOnce(t *testing.T) {
	s, hub, todoID, workerID := setupSoftFailService(t, "")
	ref := assistant.SessionRef{MachineID: "box", SessionID: workerID}
	row := proto.Session{SessionID: workerID, MachineID: "box", Agent: "agy", Title: "Worker", Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}}
	list := func(status, state, turnError string, rev int64) {
		if row.Rev != rev {
			row.UpdatedAt = time.Now().UTC()
		}
		row.Status, row.State, row.Rev = status, state, rev
		row.TurnError, row.TurnErrorKind, row.TurnErrorCode = turnError, "", ""
		if turnError != "" {
			row.TurnErrorKind, row.TurnErrorCode = proto.TurnErrorUser, proto.TurnErrorForegroundUnconfirmed
		}
		hub.setSessions("box", row)
		rr5NodeSessions(s, "box", row)
		if status == proto.StatusIdle {
			s.TurnEnded(t.Context(), ref)
		}
	}
	told := func() (out []string) {
		hub.resumeFakeHub.mu.Lock()
		defer hub.resumeFakeHub.mu.Unlock()
		for _, m := range hub.resumeFakeHub.sends {
			if text := fmt.Sprint(m["text"]); m["session_id"] == "main0001" && strings.Contains(text, todoID) {
				out = append(out, text)
			}
		}
		return out
	}
	list(proto.StatusWorking, proto.StateWorking, "", 11)
	s.TurnStarted(t.Context(), ref)
	const running = "The session stopped, but its background command is still running. Do not start it again."
	list(proto.StatusIdle, proto.StateIdle, running, 12)
	if !pollUntil(10*time.Second, func() bool { return len(told()) > 0 }) {
		t.Fatal("the supervisor was not told")
	}
	if first := told()[0]; !strings.Contains(first, running) || !strings.Contains(first, "signal=interrupted") {
		t.Fatalf("the supervisor was told %q", first)
	}
	for range 2 {
		list(proto.StatusIdle, proto.StateIdle, "The session stopped, and its background command is gone from this computer. It may have work elsewhere (Docker, another computer): check first.", 12)
		list(proto.StatusIdle, proto.StateIdle, running, 12)
	}
	if pollUntil(time.Second, func() bool { return len(told()) > 1 }) {
		t.Fatalf("the supervisor was told again: %q", told()[1])
	}
}
