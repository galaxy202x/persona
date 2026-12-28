// Wave 12-4 assistant send/read decision cores. These are the low-coupling
// pure decisions and small control-flow helpers the node root package used to
// hold: conversation origin resolution, the row's last answer projection, the
// list-push wait, stdout-read failure cleanup, and stored-directory relocation.
// The root keeps the *Node/*assistantProc state and thin adapters; nothing here
// imports the node root, and shared state reaches these functions only through
// narrow function/interface ports.
package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// refusalData is the narrow typed envelope the assistant start refusals carry.
type refusalData struct {
	Delivered string `json:"delivered"`
	Reason    string `json:"reason,omitempty"`
}

// Refusal builds the node's assistant refusal envelope with delivered=none.
func Refusal(code, message, reason string) error {
	data := refusalData{Delivered: sessionexec.DeliveredNone, Reason: reason}
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: message, Data: b}
}

// ServiceTierRefusal reports an assistant service-tier gate failure in the
// caller's language, with no extra payload beyond delivered=none.
func ServiceTierRefusal(ctx context.Context, code string) error {
	return Refusal(code, i18n.T(i18n.From(ctx), "rpc-errors."+code), "")
}

// AgentSwitchNewConversationRefusal tells the client that switching the agent
// requires a new conversation.
func AgentSwitchNewConversationRefusal(ctx context.Context) error {
	return Refusal(
		proto.CodeLauncherIncompatible,
		i18n.T(i18n.From(ctx), "rpc-errors.assistant_agent_switch_new_conversation"),
		"assistant_agent_switch_new_conversation",
	)
}

// InputOrigin resolves an existing conversation's origin for both content
// checks and sends. A resumed send without an attested caller origin takes the
// persisted decision, including a legacy non-empty Inbox origin.
func InputOrigin(requestedOrigin string, requestedKnown, stateKnown, resume bool, stateOrigin string) (origin string, known bool) {
	origin, known = requestedOrigin, requestedKnown || stateKnown || !resume
	if resume && !requestedKnown && (stateKnown || stateOrigin != "" || origin == "") {
		origin = stateOrigin
	}
	return origin, known
}

// AnswerText is what a conversation's row says it last said: its latest turn's
// answer from the first words on, unless the push body marked the turn cut off
// by an error notice or the tail held none of the turn's words, in which case
// the last text is shown.
func AnswerText(answer, lastText string) string {
	if answer == "" || assistantwire.CutOff(lastText) {
		return lastText
	}
	return answer
}

// AwaitList waits for a coalesced session-list build for at most wait.
func AwaitList(done <-chan struct{}, wait time.Duration) {
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	}
}

// UnreadAssistant is the assistantProc surface StopUnreadAssistant needs.
type UnreadAssistant interface {
	RecordUnreadError(error)
	Stop()
}

// StopUnreadAssistant records the first stdout-read error under the process
// lock and stops a process whose output the node can no longer read (a line
// longer than the scanner's buffer: a big image or tool result). Nobody drains
// its stdout any more, so it would block on its next write and never exit,
// leaving its conversation busy for good; stopped, its exit watcher cleans up.
// os.ErrClosed is the pipe closed by cmd.Wait: the process has already exited.
func StopUnreadAssistant(logger *log.Logger, name string, err error, p UnreadAssistant) {
	if err == nil || errors.Is(err, os.ErrClosed) {
		return
	}
	logger.Printf("assistant %s: stdout read: %v", name, err)
	p.RecordUnreadError(err)
	p.Stop()
}

// StoredCwd relocates a stored conversation directory that no longer exists
// under the node's current data directory, and falls back to the assistant
// fallback directory when it is not an allowed assistant location.
func StoredCwd(stored, home string, dirExists func(string) bool, unlisted func(string) bool, fallback func() string) string {
	if unlisted(stored) {
		stored = ""
	}
	if stored != "" {
		if dirExists(stored) {
			return stored
		}
		if name := filepath.Base(stored); name != "." && name != string(filepath.Separator) {
			if moved := filepath.Join(identity.DataDir(home), name); dirExists(moved) && !unlisted(moved) {
				return moved
			}
		}
	}
	return fallback()
}
