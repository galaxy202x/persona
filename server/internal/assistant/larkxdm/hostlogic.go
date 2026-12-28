package larkxdm

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// newGuestSessionID generates a UUID-shaped random session identifier locally so the component does not need
// a Host method for pure ID allocation.
func newGuestSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	id := hex.EncodeToString(b[:])
	return id[:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:]
}

// GuestSessionEntry is the minimal guest-book projection needed to verify narrow DM session ownership and
// runtime session-ID adoption without coupling larkxdm to the meetingsession package.
type GuestSessionEntry struct {
	machineID      string
	kind           string
	larkxDM        string
	runtimeSession string
	tools          []string
}

// NewGuestSessionEntry is the guest book's record of a session of kind on machine: the DM it answers (key), the id its
// runtime took on ("" for none) and the tools it was given.
func NewGuestSessionEntry(machine, kind, key, runtimeSession string, tools []string) GuestSessionEntry {
	return GuestSessionEntry{machineID: machine, kind: kind, larkxDM: key, runtimeSession: runtimeSession, tools: tools}
}

// GuestSessionLookup reads one guest-book entry by session ID.
type GuestSessionLookup func(id string) (GuestSessionEntry, bool)

// SessionMatches reports whether a guest session belongs to the same DM key,
// allowing either the pre-adoption placeholder id or the runtime session id.
func SessionMatches(key, requestSession, session, kind, larkxKey, runtimeSession string) bool {
	if session == "" || requestSession == "" {
		return false
	}
	if session == requestSession {
		return true
	}
	return kind == GuestKind && larkxKey == key && runtimeSession == session
}

// KnowsGuestSession reports whether session belongs to the same DM guest conversation as requestSession.
// It checks both placeholder->runtime (during turn-1 before the DM record stores the runtime ID) and
// runtime<-placeholder (on MCP callbacks where the node reports the prebound placeholder ID after adoption).
func KnowsGuestSession(key, requestSession, session string, lookup GuestSessionLookup) bool {
	if session == "" || requestSession == "" {
		return false
	}
	if session == requestSession {
		return true
	}
	if lookup == nil {
		return false
	}
	if rec, ok := lookup(requestSession); ok && SessionMatches(key, requestSession, session, rec.kind, rec.larkxDM, rec.runtimeSession) {
		return true
	}
	if rec, ok := lookup(session); ok && SessionMatches(key, session, requestSession, rec.kind, rec.larkxDM, rec.runtimeSession) {
		return true
	}
	return false
}

// GuestRuntimeAdopted reports whether runtimeID is durably adopted onto placeholderID for this narrow DM guest,
// verifying both the placeholder->runtime link and the mirrored runtime entry with the exact GuestTools allowlist.
func GuestRuntimeAdopted(machine, key, placeholderID, runtimeID string, tools []string, lookup GuestSessionLookup) bool {
	if machine == "" || key == "" || placeholderID == "" || runtimeID == "" || lookup == nil {
		return false
	}
	placeholder, pOK := lookup(placeholderID)
	runtimeRec, rOK := lookup(runtimeID)
	return pOK && rOK &&
		placeholder.machineID == machine && placeholder.kind == GuestKind && placeholder.larkxDM == key &&
		placeholder.runtimeSession == runtimeID && slices.Equal(placeholder.tools, tools) &&
		runtimeRec.machineID == machine && runtimeRec.kind == GuestKind && runtimeRec.larkxDM == key &&
		runtimeRec.runtimeSession == "" && slices.Equal(runtimeRec.tools, tools)
}

// AuditPayload builds the metadata-only audit params for the manager.
func AuditPayload(action, reason string, turn assistantwire.LarkxDMGuestTurn, session string) assistantwire.LarkxDMGuestAudit {
	return assistantwire.LarkxDMGuestAudit{Action: action, Reason: reason, ChatID: turn.ChatID,
		SenderID: turn.SenderID, Request: turn.RequestID, Session: session}
}

// Send classes separate the reviewed draft from the one-time hold placeholder so the extension's per-ref send
// ledger never collapses the two into one delivery.
const (
	SendClassAnswer     = "answer"
	SendClassHoldNotice = "hold_notice"
)

// SendPayload builds the channel send params for a reviewed DM answer or the one-time hold notice. The class picks a
// distinct ref so the extension's per-ref send ledger never collapses the placeholder into the approved draft. The
// channel is intentionally omitted: the manager resolves it from the receive-time source (or the sole policy after a
// restart) and refuses an ambiguous source.
func SendPayload(chatID, requestID, text, class string) map[string]any {
	ref := "larkxdm:" + requestID
	if class == SendClassHoldNotice {
		ref = "larkxdm-hold:" + requestID
	}
	return map[string]any{"ref": ref, "text": text,
		"kind": "answer", "reply_to": requestID}
}

// DecisionCaller is the owner-decision caller identity for larkx DM drafts.
func DecisionCaller() (string, assistantwire.OutsideDecisionSourceKind) {
	return DecisionCallerKey, assistantwire.OutsideDecisionSourceKindApp
}

// StopOutcome classifies a session.stop RPC result. A missing/retired pane is success;
// any other transport failure is retryable (the durable pending flag is kept).
func StopOutcome(err error, retired bool) bool {
	return err == nil || retired
}

// StopRevokedGuest runs the bounded session.stop call for a revoked research guest, logging retryable transport failures.
func StopRevokedGuest(ctx context.Context, machine, session string, stop func(context.Context) error, retired func(error) bool, logf func(string, ...any)) bool {
	if machine == "" || session == "" {
		return true
	}
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err := stop(stopCtx)
	if StopOutcome(err, retired(err)) {
		return true
	}
	logf("larkx dm: stop revoked guest %s on %s failed (revision checks still fail closed): %v", session, machine, err)
	return false
}

// DecodeMemoryList invokes the assistant memory list RPC and returns a name -> content map.
func DecodeMemoryList(call func(out any) error) (map[string]string, error) {
	var res struct {
		Files []struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		} `json:"files"`
	}
	if err := call(&res); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(res.Files))
	for _, f := range res.Files {
		out[f.Name] = f.Content
	}
	return out, nil
}

// RunReviewModel encodes question and draft, invokes the review model call, and returns action and reason.
func RunReviewModel(question, answer string, call func(user string, out any) error) (string, string, error) {
	var out struct {
		Action string `json:"action"`
		Reason string `json:"reason"`
	}
	raw, _ := json.Marshal(map[string]string{"question": question, "answer": answer})
	if err := call(string(raw), &out); err != nil {
		return "", "", err
	}
	return out.Action, out.Reason, nil
}

// SessionLiveReusable interprets a live session presence lookup after durable archive/deletion
// checks already passed. Lookup errors or unknown presence keep the binding reusable so transient
// connectivity issues do not fork sessions; confirmed absence or a live archived/deleted flag unbinds.
func SessionLiveReusable(lookupErr, missing, present, archived, deleted bool) bool {
	if lookupErr {
		return true
	}
	if missing {
		return false
	}
	return !present || (!archived && !deleted)
}
