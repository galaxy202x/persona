package transcripttext

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ManagerCall performs one assistant HTTP request over the owner's bus connection.
type ManagerCall func(ctx context.Context, req assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error)

// NodeCall reads one session.items page from the node.
type NodeCall func(ctx context.Context, method string, params any, out any) error

// MarkSettled replaces the last synthetic placeholder on a latest-turn page when the conversation's recovery notice
// already exists. It fails open: a missing or unavailable manager leaves the node projection untouched. The owner is
// the nearest user input before that placeholder, so a two-turn page cannot attribute the current turn to the first
// prompt on it. A page without that input is not eligible.
func MarkSettled(ctx context.Context, machineID, sessionID string, items []proto.Item, call ManagerCall) []proto.Item {
	if call == nil || machineID == "" || sessionID == "" || len(items) == 0 {
		return items
	}
	last := candidateIndex(items)
	if last < 0 {
		return items
	}
	owner, ok := ownerBeforeCandidate(items, last)
	if !ok {
		return items
	}
	settled, err := hasRecoveryNotice(ctx, machineID, sessionID, owner, call)
	if err != nil || !settled {
		return items
	}
	out := slices.Clone(items)
	out[last].Kind = proto.KindNotice
	out[last].Text = transcript.InterruptedNotice
	return out
}

// MarkItem handles a single-item response by checking the latest turn page. The full-item route has no page owner and
// must not match a notice from an older exchange.
func MarkItem(ctx context.Context, machineID, sessionID string, item proto.Item, nodeCall NodeCall, call ManagerCall) proto.Item {
	if item.Role != "assistant" || !item.RuntimePlaceholder || !transcript.ReplyPlaceholder(item.Text) || nodeCall == nil {
		return item
	}
	var page struct {
		Items []proto.Item `json:"items"`
	}
	if err := nodeCall(ctx, "session.items", map[string]any{
		"session_id": sessionID, "turns": 1, "lazy_images": true,
	}, &page); err != nil || len(page.Items) == 0 {
		return item
	}
	marked := MarkSettled(ctx, machineID, sessionID, page.Items, call)
	for i := range marked {
		if marked[i].ID == item.ID {
			return marked[i]
		}
	}
	return item
}

// MarkPage is MarkSettled for one HTTP page. A catch-up page can start after the user's message; the placeholder's
// owner is then looked up on the latest turn, so that filling a gap cannot undo an interruption already shown.
func MarkPage(ctx context.Context, machineID, sessionID string, items []proto.Item, nodeCall NodeCall, call ManagerCall) []proto.Item {
	marked := MarkSettled(ctx, machineID, sessionID, items, call)
	last := candidateIndex(marked)
	if last < 0 {
		return marked
	}
	if _, ok := ownerBeforeCandidate(marked, last); ok {
		return marked // judged by its own owner
	}
	found := MarkItem(ctx, machineID, sessionID, marked[last], nodeCall, call)
	if found.Kind == marked[last].Kind {
		return marked
	}
	out := slices.Clone(marked)
	out[last] = found
	return out
}

// RefreshPage emits only the placeholder changed by a recovery notice. Replaying the
// node's entire turn would replace a subscriber's folded work with raw tool rows.
// The update covers that item's line and nothing else: the page's to_seq would tell a client that is still missing
// rows that it has them all, and no span at all has the phone apps take the item's seq as covered.
func RefreshPage(ctx context.Context, machineID, sessionID string, raw []byte, call ManagerCall) ([]byte, bool) {
	var page struct {
		History       string       `json:"history"`
		ClearFloorSeq *int         `json:"clear_floor_seq"`
		Items         []proto.Item `json:"items"`
	}
	if json.Unmarshal(raw, &page) != nil || len(page.Items) == 0 {
		return nil, false
	}
	items := MarkSettled(ctx, machineID, sessionID, page.Items, call)
	changed := -1
	for i := range items {
		if items[i].Kind != page.Items[i].Kind {
			changed = i
			break
		}
	}
	if changed < 0 {
		return nil, false
	}
	seq := items[changed].Seq
	out, err := json.Marshal(struct {
		SessionID     string       `json:"session_id"`
		History       string       `json:"history,omitempty"`
		ClearFloorSeq *int         `json:"clear_floor_seq,omitempty"`
		FromSeq       int          `json:"from_seq"`
		ToSeq         int          `json:"to_seq"`
		Items         []proto.Item `json:"items"`
	}{sessionID, page.History, page.ClearFloorSeq, seq - 1, seq, items[changed : changed+1]})
	if err != nil {
		return nil, false
	}
	return out, true
}

func candidateIndex(items []proto.Item) int {
	last := -1
	for i := range items {
		it := items[i]
		if it.Role == "assistant" && (it.Kind == proto.KindText || it.Kind == proto.KindThinking) &&
			it.RuntimePlaceholder && transcript.ReplyPlaceholder(it.Text) {
			last = i
		}
	}
	return last
}

// ownerBeforeCandidate returns the opening input of the exchange that ends at placeholder index last. The page can
// contain an earlier exchange (clients request two turns), so scanning from the page start would hash the wrong owner.
// The predicate follows the manager's missing-reply exchange: an answer-again row or automatic resume is the recovery
// follow-up, while a queued input makes attribution ambiguous. Channel relayed items can carry the owner item ID even
// without an app ClientMsgID, so their From/Source provenance is not rejected here.
func ownerBeforeCandidate(items []proto.Item, last int) (proto.Item, bool) {
	for i := last - 1; i >= 0; i-- {
		it := items[i]
		if it.Role != "user" || it.ToolUseID != "" || it.Withdrawn ||
			(it.Kind != proto.KindText && it.Kind != proto.KindImage) || it.ID == "" {
			continue
		}
		if it.Wake || it.Queued {
			// A wake starts Persona's own background exchange; the manager does not run missing-reply recovery for it.
			// A queued row makes the opening exchange ambiguous. Do not fall through to an older owner's notice.
			return proto.Item{}, false
		}
		if transcript.IsAutoResumeContinuationID(it.ClientMsgID) {
			continue
		}
		in := it.Injected
		if in == nil {
			in = prompts.ParseInjected(it.Text)
		}
		if in != nil {
			if in.State == "answer_again" {
				continue
			}
			return proto.Item{}, false
		}
		return it, true
	}
	return proto.Item{}, false
}

func hasRecoveryNotice(ctx context.Context, machineID, sessionID string, owner proto.Item, call ManagerCall) (bool, error) {
	req := assistantwire.HTTPRequest{
		Method: http.MethodGet,
		Path:   "/api/v1/assistant/conversations/" + url.PathEscape(sessionID) + "/feed",
		Query:  "tail=500",
		Header: map[string][]string{assistantwire.RoleHeader: {"full"}},
	}
	res, err := call(ctx, req)
	if err != nil || res.Status != http.StatusOK {
		return false, err
	}
	var page struct {
		Items []assistantwire.FeedItem `json:"items"`
	}
	if err := json.Unmarshal(res.Body, &page); err != nil {
		return false, err
	}
	noticeIDs := []string{replyNoticeID(machineID, sessionID, owner.ID)}
	if owner.ClientMsgID != "" {
		noticeIDs = append(noticeIDs, replyNoticeID(machineID, sessionID, "restart:"+owner.ClientMsgID))
	}
	for _, item := range page.Items {
		if item.Conversation != sessionID || item.Kind != assistantwire.FeedNotice ||
			!strings.HasPrefix(item.ID, "assistant-reply-") {
			continue
		}
		if slices.Contains(noticeIDs, item.ID) || item.Ref == owner.ID {
			return true, nil
		}
	}
	return false, nil
}

// Caller adapts a hub bus caller to ManagerCall.
func Caller(caller buswire.Caller) ManagerCall {
	if caller == nil {
		return nil
	}
	return func(ctx context.Context, req assistantwire.HTTPRequest) (assistantwire.HTTPResponse, error) {
		return buswire.Call(ctx, caller, assistantwire.HTTPMethod, req)
	}
}

func replyNoticeID(machineID, sessionID, ownerID string) string {
	sum := sha256.Sum256([]byte(machineID + "\x00" + sessionID + "\x00" + ownerID))
	return "assistant-reply-" + hex.EncodeToString(sum[:])
}
