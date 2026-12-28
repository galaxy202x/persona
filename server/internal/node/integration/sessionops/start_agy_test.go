package sessionops_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// An enforced-read-only Agy pane start is refused before any tab or command: the pane CLI has no OS-sandboxed
// read-only start. The refusal and its zero terminal calls are fixed from the management entry.
func TestStartAgyEnforcedReadonlyRefusedBeforeTab(t *testing.T) {
	n, h, cwd := agyTerminal(t, proto.StatusIdle)
	params := map[string]any{
		"launcher": "agy", "agent_type": "agy", "cwd": cwd,
		"session_id":       "b1111111-1111-4111-8111-111111111111",
		"enforce_readonly": true,
	}
	before := len(h.got())
	got := n.call(sessionStart, params)
	if got.code != "readonly_unsupported" {
		t.Fatalf("enforce_readonly agy start: %+v, want readonly_unsupported", got)
	}
	if len(h.got()) != before {
		t.Fatalf("the refused start reached the terminal: %v", h.got()[before:])
	}
}

// A pane work agent does not accept session.start resume: the hub must use the runtime/companion or an engine switch.
// The node refuses with work_agent_resume before touching the terminal; the resume id only has to be a valid id.
func TestStartAgyPaneResumeRefused(t *testing.T) {
	n, h, cwd := agyTerminal(t, proto.StatusIdle)
	params := map[string]any{
		"launcher": "agy", "agent_type": "agy", "cwd": cwd,
		"session_id":        "b3333333-3333-4333-8333-333333333333",
		"resume_session_id": "c3333333-3333-4333-8333-333333333333",
	}
	before := len(h.got())
	got := n.call(sessionStart, params)
	if got.code != "work_agent_resume" {
		t.Fatalf("resume agy pane start: %+v, want work_agent_resume", got)
	}
	if len(h.got()) != before {
		t.Fatalf("the refused resume reached the terminal: %v", h.got()[before:])
	}
}
