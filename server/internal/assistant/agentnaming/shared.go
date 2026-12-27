package agentnaming

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// TabNameStart binds a start's naming input to the session and exact placeholder the node answered with. The requested
// name is only a fallback for an incomplete answer: the node's expected-name recheck remains the authority. A session
// in Claude's desktop app or an engine runtime (such as T3 Code) has no terminal tab: it gets none to name; Claude
// Desktop names its session via desktop_start_naming.go (#13728), and runtimes own their own session titles.
func TabNameStart(machine string, c proto.Session, requested, nameFrom string) assistantwire.AgentTabNameStart {
	if c.SourceKind == proto.SourceClaudeDesktop || c.SourceKind == proto.SourceRuntime {
		return assistantwire.AgentTabNameStart{}
	}
	return assistantwire.AgentTabNameStart{
		MachineID: assistantwire.AgentMachineID(machine), SessionID: assistantwire.AgentSessionID(c.SessionID),
		TabID:           assistantwire.AgentTabID(cmp.Or(c.SlotID, c.TabID)),
		ExpectedTabName: cmp.Or(c.RenamableTabName(), requested), NameFrom: nameFrom,
	}
}

// SetExplicitStartTitle writes title into params["title"] and marks params["title_placeholder"] = false when non-empty
// after trimming, so nodes distinguish an explicit title (even one shaped like a short ASCII slug) from an N-1
// manager's unmarked localTabName placeholder.
func SetExplicitStartTitle(params map[string]any, title string) {
	if explicit := strings.TrimSpace(title); explicit != "" {
		params["title"] = explicit
		params["title_placeholder"] = false
	}
}

// SetStartTitleOrPlaceholder writes explicit title (with title_placeholder = false) when present, otherwise marks
// params["title_placeholder"] = true so runtimes (such as T3 Code) drop the local placeholder tab label and generate
// their own thread title.
func SetStartTitleOrPlaceholder(params map[string]any, explicit string) {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		params["title"] = trimmed
		params["title_placeholder"] = false
		return
	}
	params["title_placeholder"] = true
}

// What the naming used of the root package's small helpers, here so it does not reach back for them. Each is a copy
// of the root's (named after it), which keeps its own.

// cutRunes is s cut to at most n characters (the root's titles.go).
func cutRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n]))
	}
	return s
}

// randomHex is n random bytes in hex (the root's service.go).
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// outboundNotDone is what a tool tells the model when its card did not let it go (outcome: how the card ended):
// declined only when the user themselves declined it on a device, otherwise nobody answered it; nothing says what
// did not happen (outboundonce.NotDone).
func outboundNotDone(outcome, declined, nothing string) string {
	if outcome == proto.OutcomeDeclined {
		return declined
	}
	return prompts.RenderOutboundUnanswered(prompts.OutboundUnanswered{Outcome: outcome, Nothing: nothing})
}

// UniqueName is name, or name-2, name-3… when taken.
func UniqueName(name string, taken map[string]bool) string {
	if !taken[name] {
		return name
	}
	for i := 2; ; i++ {
		if n := fmt.Sprintf("%s-%d", name, i); !taken[n] {
			return n
		}
	}
}
