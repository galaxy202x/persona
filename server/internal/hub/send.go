package hub

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/hub/hubttft"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Sending a message from the phone (docs/protocol/protocol.md "Sending messages"). The app sends each message with its own
// client_msg_id and resends what got no answer with the same id; the node types it into the agent's terminal. A
// message must arrive once: the hub remembers every id — in memory while a send runs, in Postgres after — so a retry
// is answered from what happened instead of typed again, also after the node reconnected (a new node process knows
// nothing of earlier sends) or the hub restarted. A send whose connection broke while it was being typed is
// "unknown": the retry is not typed, and the app asks the user to look before sending again (with a new id).

const (
	sendDelivered = db.SendStateDelivered
	sendUnknown   = db.SendStateUnknown
	sendSending   = db.SendStateSending
	// sendLater: nothing was typed, and the conversation's manager keeps the message and sends it again by itself
	// (#10194, keepUndelivered): a retry of the id is answered as kept, never sent from here.
	sendLater = db.SendStateLater
)

type sendLog = clientop.SendLog

func writeSendTargetConflict(w http.ResponseWriter) {
	writeErrorBody(w, http.StatusConflict, map[string]any{"code": "client_msg_id_reused", "delivered": "none"})
}

// The early read keeps retries out of manager preparation. A concurrent winner
// of ClaimSend must pass the same target check.
func (h *Hub) replaySend(w http.ResponseWriter, r *http.Request, m *Machine, sid, id string, claim bool) bool {
	state, err := clientop.SendReceipt(db.Send(r.Context()), h.store, id, m.cfg.ID, sid, claim)
	switch {
	case errors.Is(err, clientop.ErrSendTarget):
		writeSendTargetConflict(w)
	case err != nil:
		h.sendReceiptUnavailable(w, r, m, sid, id, err)
	case state == "":
		return false
	case state == sendDelivered && !annotationSend(r):
		writeRaw(w, http.StatusOK, []byte("{}\n"))
	case state == sendLater:
		status, body := clientop.LaterBody(nil)
		writeRaw(w, status, body)
	default:
		// Only withClientOp can confirm an annotation's pairing and payload.
		l := h.requestLang(r)
		status, body := callErrBytes(l, unknownDelivery(l, "hub-send.lost_before"))
		writeRaw(w, status, body)
	}
	return true
}

func (h *Hub) sendReceiptUnavailable(w http.ResponseWriter, r *http.Request, m *Machine, sid, id string, err error) {
	h.logf("send %s: %v", id, err)
	if row, _ := m.session(sid); row.SourceKind != "" && !annotationSend(r) {
		callErr(w, r, &rpc.Error{Code: "codex_send_guard", Message: i18n.T(h.requestLang(r), "hub-send.guard_no_record"), Data: json.RawMessage(`{"delivered":"none"}`)})
		return
	}
	writeErrorBody(w, http.StatusServiceUnavailable, map[string]any{
		"code": "receipt_unavailable", "error": "The delivery receipt store is not available", "delivered": "none",
	})
}

func (h *Hub) sendMessage(w http.ResponseWriter, r *http.Request, m *Machine) {
	started := time.Now()
	p, ok := optionalObject(w, r, proto.MessageBodyLimit)
	if !ok {
		return
	}
	allowMigrate := !annotationSend(r) && !terminalAgentSend(r.Context()) && !answerOnly(r) && personSent(r.Context())
	if st, code, key := clientop.ValidateSendControls(p, allowMigrate); st != 0 {
		writeCode(w, st, code, i18n.T(h.requestLang(r), key), map[string]any{"delivered": "none", "retryable": false})
		return
	}
	if id, _ := p["client_msg_id"].(string); strings.HasPrefix(id, assistantwire.FirstMessageIDPrefix) || strings.HasPrefix(id, proto.A2ADeliveryPrefix) || strings.HasPrefix(id, proto.SegmentOnceIDPrefix) {
		// Reserve first-message and internal relay IDs for server delivery.
		writeErrCode(w, http.StatusBadRequest, "client_msg_id_reserved", i18n.Err("hub-send.reserved_id"))
		return
	}
	sid := r.PathValue("sid")
	strict := annotationSend(r)
	if strict {
		text, _ := p["text"].(string)
		if strings.TrimSpace(text) == "" {
			writeErr(w, http.StatusBadRequest, errors.New("text is required"))
			return
		}
		// This route takes content only, not client-directed send controls.
		for key := range p {
			if key != "text" && key != "images" && key != "client_msg_id" {
				writeErr(w, http.StatusBadRequest, errors.New("unsupported annotation message field"))
				return
			}
		}
	}
	// The pictures this message carries, never those before it in the conversation (#12973).
	if images, _ := p["images"].([]any); len(images) > 0 {
		if row, _ := m.session(sid); apierr.ImagesOverLimit(w, proto.HubImageLimits.For(row.Agent), len(images)) {
			return
		}
	}
	if terminalAgentSend(r.Context()) {
		if _, ok := h.terminalAgentTarget(m, sid); !ok {
			h.refuseTerminalAgent(w, r)
			return
		}
		hold, present := p["hold_when_away"].(bool)
		if !present || hold != requestDeclares(r, featureAgentMessageHold) {
			writeCode(w, http.StatusBadRequest, "invalid_hold",
				i18n.T(h.requestLang(r), "agent-send.invalid_hold"), map[string]any{"delivered": "none"})
			return
		}
		text, _ := p["text"].(string)
		if len(p) != 3 || strings.TrimSpace(text) == "" || len(text) > devicewire.MaxTerminalAgentMessageBytes {
			writeCode(w, http.StatusBadRequest, "invalid_terminal_message",
				i18n.T(h.requestLang(r), "agent-send.invalid_text"), map[string]any{"delivered": "none"})
			return
		}
		delete(p, "hold_when_away")
	}

	if caller := principalOf(r.Context()); caller.Role == roleScoped {
		row, exists := m.session(sid)
		if !exists || spaceSession(&row) {
			writeErr(w, http.StatusNotFound, errors.New("no such session"))
			return
		}
		if !slices.Contains(caller.Scopes, extwire.ScopeAgentsPermissionMode) && scopedSendNeedsPermissionMode(row, p) {
			scopedPermissionDenied(w, extwire.ScopeAgentsPermissionMode)
			return
		}
	} else if caller.Role == roleExtension {
		if rawMode, hasMode := p["permission_mode"]; hasMode {
			if rawMode == nil {
				delete(p, "permission_mode")
			} else if mode, ok := rawMode.(string); !ok || mode != "" {
				if why := h.extensionModeRefused(caller, m.cfg.ID, sid, map[string]any{"permission_mode": rawMode}); why != "" {
					h.refuseExtensionMode(w, r, caller, m.cfg.ID, sid, mode, why)
					return
				}
			} else {
				delete(p, "permission_mode")
			}
		}
	}
	if todoID, _ := p["todo_id"].(string); todoID != "" && principalOf(r.Context()).Role != roleFull {
		writeErr(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
		return
	}
	if answerOnly(r) {
		// Validate this caller's target before joining another request's receipt.
		s, ok := m.session(sid)
		if !ok || len(h.shown(m.cfg.ID, []proto.Session{s})) == 0 {
			writeErr(w, http.StatusNotFound, errors.New("no such session"))
			return
		}
		text, _ := p["text"].(string)
		text = clientop.WithoutControls(text)
		if strings.TrimSpace(text) == "" {
			writeErr(w, http.StatusBadRequest, errors.New("text is required"))
			return
		}
		said := map[string]any{"session_id": sid, "text": text}
		if id, ok := p["client_msg_id"]; ok {
			said["client_msg_id"] = id
		}
		p = said
	}
	id, _ := p["client_msg_id"].(string)
	timing, r := hubttft.Received(r, h.logger, id, started) // a client operation's goes on (clientops.go)
	if id == "" {
		h.sendMessageOnce(w, r, m, p)
		return
	}
	// Join before manager preparation, not just terminal delivery. A duplicate must
	// neither prepare another turn nor reset an already executing turn's state.
	// The annotation entry already single-flights through its target-bound client
	// operation. Never borrow a plain send's result as proof of annotation delivery.
	f, first := h.sends.Join(id, m.cfg.ID, sid, strict)
	if !first {
		status, body, err := f.Wait(r.Context(), m.cfg.ID, sid, strict)
		switch err {
		case clientop.ErrSendTarget:
			writeSendTargetConflict(w)
		case clientop.ErrAnnotationReplay:
			callErr(w, r, unknownDelivery(h.requestLang(r), "hub-send.lost_before"))
		case nil:
			// Never broadcast an older terminal event over a newer retry.
			writeRaw(w, status, body)
		}
		return
	}
	h.toSubscribers(m.cfg.ID, sid, proto.MessageSendState{Type: proto.MessageSendStateEventType, MachineID: wireids.MachineID(m.cfg.ID),
		SessionID: wireids.SessionID(sid), ClientMsgID: wireids.ClientMsgID(id), State: proto.MessageSendProcessing, At: time.Now().UTC()})
	timing.Mark("processing_sent", true) // the feedback latency ends here (telemetry's persona.message.feedback)
	// Receipt is not durable delivery. Keep the original flight alive even when
	// the HTTP caller disconnects during manager preparation.
	row, _ := m.session(sid)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), clientop.SendWait(p, row))
	defer cancel()
	rec := &bufferedResponse{header: http.Header{}, lang: h.requestLang(r)}
	h.sendMessageOnce(rec, r.WithContext(ctx), m, p)
	state, body, forget := clientop.ConvergeSendResult(rec.status, rec.body.Bytes())
	h.toSubscribers(m.cfg.ID, sid, proto.MessageSendState{Type: proto.MessageSendStateEventType, MachineID: wireids.MachineID(m.cfg.ID),
		SessionID: wireids.SessionID(sid), ClientMsgID: wireids.ClientMsgID(id), State: state, At: time.Now().UTC()})
	h.sends.Finish(id, f, rec.status, body, strict || forget)
	for key, values := range rec.header {
		w.Header()[key] = values
	}
	writeRaw(w, rec.status, body)
}

func stripReservedSendFields(p map[string]any) { clientop.StripReservedSendFields(p) }

func (h *Hub) sendMessageOnce(w http.ResponseWriter, r *http.Request, m *Machine, p map[string]any) {
	sid := r.PathValue("sid")
	terminal := terminalAgentSend(r.Context())
	strict := annotationSend(r)
	if strict && !h.annotationTarget(m, sid) {
		refuseAnnotationTarget(w)
		return
	}
	var s proto.Session
	var known bool
	if terminal {
		// The row used to route a terminal send must first pass the Agent
		// check. Do not reclassify it as a Persona chat after owner callbacks.
		s, known = h.terminalAgentTarget(m, sid)
		if !known {
			h.refuseTerminalAgent(w, r)
			return
		}
	}
	p["session_id"] = sid
	todoID, _ := p["todo_id"].(string)
	delete(p, "todo_id")
	if todoID != "" && principalOf(r.Context()).Role != roleFull {
		writeErr(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
		return
	}
	text, isText := p["text"].(string)
	clientMsgID, _ := p["client_msg_id"].(string)
	expectedOwner := h.sessionOwner(m.cfg.ID, sid)
	if clientMsgID != "" && h.store != nil && h.replaySend(w, r, m, sid, clientMsgID, false) {
		return
	}
	if !terminal && !strict && channel.FromClientMsgID(clientMsgID, []string{string(channel.KindVoice)}) == string(channel.KindVoice) {
		r = h.withVerifiedVoiceOrigin(r)
	}
	indirect := viaMarked(p["via"]) // Siri or the share sheet: delivered, but not the owner's own input (project review, user_spoke)
	if !terminal && !indirect && (isText && strings.TrimSpace(text) != "" || p["images"] != nil) {
		r = h.captureHumanSubmission(r.WithContext(db.Send(r.Context())), text)
	}
	stripReservedSendFields(p)
	var start freshStart
	fresh := false
	if isText && strings.TrimSpace(text) != "" && !answerOnly(r) {
		// The first message of an agent started for a todo with none: a new agent's first prompt, with its project's
		// background and the todo's decisions first (#2820; iOS and Android send it without todo_id).
		if f, ok := h.fresh.peek(m.cfg.ID, sid); ok && (todoID == "" || todoID == f.todoID) {
			start, fresh = f, true
		}
	}
	handoffAgent := ""
	if c, ok := m.session(sid); ok {
		handoffAgent = c.Agent
	}
	if todoID != "" {
		// The manager checks the todo (404, 409, 503 assistant_offline while it is away); handed to the agent for it,
		// the calls already made on it go first (#1618).
		hand := assistantwire.TodoHandoff{TodoID: todoID, Text: text, Agent: handoffAgent}
		if fresh {
			hand.New, hand.MachineID, hand.Cwd = true, m.cfg.ID, start.cwd
		}
		decided, images, ok := h.todoHandoff(r.Context(), w, hand)
		if !ok {
			return
		}
		if isText {
			p["text"] = decided
			if strings.TrimSpace(decided) != "" {
				mergeTodoImages(p, images)
			}
		}
	} else if fresh {
		decided, images := h.todoStartText(r.Context(), assistantwire.TodoHandoff{TodoID: start.todoID, Text: text, New: true,
			MachineID: m.cfg.ID, Cwd: start.cwd, Agent: handoffAgent})
		p["text"] = decided
		if strings.TrimSpace(decided) != "" {
			mergeTodoImages(p, images)
		}
	}
	spokeSession, spokeKnown := s, known
	if !terminal {
		spokeSession, spokeKnown = m.session(sid)
	}
	if spokeKnown && (!terminal && m.isAssistant(spokeSession) || isText && strings.TrimSpace(text) != "") {
		// The manager also observes owner messages to Agents before delivery, so a task's decision default can pause.
		person := personSent(r.Context())
		spoke := assistantwire.UserSpokeParams{
			SessionRef: assistantwire.SessionRef{MachineID: m.cfg.ID, SessionID: sid},
			At:         time.Now().UTC(),
			Sender:     assistantwire.UserSpokeSenderOther,
			Indirect:   indirect,
		}
		if person && !terminal {
			spoke.Sender = assistantwire.UserSpokeSenderPerson
		}
		// A person's own app supplies the text for every conversation, a supervisor or direction one too (its needs_user
		// cards are answered there): this event reaches the manager before the message is persisted, so the text cannot
		// be recovered from transcript history yet. It carries the send's client_msg_id, the id its
		// session.assistant_sent names: a choice that must not settle before delivery waits for it (#13041).
		if isText && person {
			spoke.Text = text
			spoke.ClientMsgID = wireids.ClientMsgID(clientMsgID)
			// Provenance (#15641) marks a send to an Agent only, never the assistant's own conversations, and says
			// which route it came through: any full device opens the Agent-message route, so a send through it is not
			// the owner's own input (#22055).
			if terminal {
				spoke.Source = assistantwire.InputAgentMessage
			} else if !m.isAssistant(spokeSession) {
				spoke.Source = assistantwire.OwnerInputApp
			}
		}
		h.asstOf(expectedOwner).userSpoke(r.Context(), spoke)
	}
	if !terminal {
		s, known = m.session(sid)
	}
	picked := "" // a model picked in the chat's chip that the message runs on (#1644)
	assistantConv := false
	var asSent map[string]any // the app's message as it came, kept when it cannot go in (keepUndelivered)
	note := ""                // the main chat runs on another launcher than configured (#4659): told in a delivered send's answer
	shareTurnDelivered := false
	if !terminal && (h.isMainOn(m.cfg.ID, sid) || known && (s.Assistant || m.isAssistant(s))) {
		assistantConv = true
		// One of the assistant's conversations: it says what the message runs on (and, the first one to a new main
		// conversation started empty, what the old one left before it).
		asked, _ := p["model"].(string)
		// An explicit Queue choice overrides the saved preference for this
		// message. The manager still decides whether the owner preempts a background round.
		if p["steer"] == false {
			p["interject_background"] = false
		}
		asSent = clientop.KeepableMessage(r.Context(), p, personSent(r.Context()))
		sendCtx := r.Context()
		if !h.peerComponent().IsMember() && !strict && !answerOnly(r) && !indirect && personSent(sendCtx) && !legacyAppOwner(sendCtx) && clientMsgID != "" {
			if caller := devicewire.CallerOf(sendCtx); caller.Kind == devicewire.CallerKindDevice &&
				caller.OwnerSubject != "" && caller.CredentialID != "" && caller.BindingRevision >= 1 && caller.AdmissionID != "" {
				if shareTurnTok := h.sharing().MintDelegationTurn(db.Send(sendCtx), expectedOwner, m.cfg.ID, sid, clientMsgID, caller); shareTurnTok != "" {
					tokToRevoke := shareTurnTok
					defer func() {
						if !shareTurnDelivered {
							revCtx, revCancel := context.WithTimeout(context.Background(), 5*time.Second)
							defer revCancel()
							h.sharing().RevokeDelegationTurn(db.Send(revCtx), tokToRevoke)
						}
					}()
					sendCtx = withShareTurnToken(sendCtx, shareTurnTok)
				}
			}
		}
		var err error
		note, err = h.assistantSend(sendCtx, expectedOwner, m, sid, p)
		if h.machineOwner(m.cfg.ID) != expectedOwner {
			callErr(w, r, h.sendOwnerChanged(r.Context()))
			return
		}
		if err != nil {
			// Older owner messages to it are kept undelivered: this one is kept behind them, never sent first.
			if id, _ := asSent["client_msg_id"].(string); !strict && id != "" && rpcCodeOf(err) == assistantwire.CodeUndeliveredAhead {
				if status, body, ok := h.keepUndeliveredWithBody(r.Context(), expectedOwner, m, sid, asSent, assistantwire.CodeUndeliveredAhead, "", nil); ok {
					h.recordAcceptedProjectReviewInput(db.Send(r.Context()), r, m.cfg.ID, sid, id, nil, indirect)
					writeRaw(w, status, body)
					return
				}
			}
			writeSendAssistantErr(w, r, err)
			return
		}
		if target, _ := p["owner_approval_handled"].(string); target != "" {
			// The manager verified and resolved this exact owner-action reply. It is
			// not a conversation turn, so no node send or model execution follows.
			delete(p, "owner_approval_handled")
			body, _ := json.Marshal(map[string]any{"ok": true, "approval_reply": true, "interaction_id": target})
			writeRaw(w, http.StatusOK, append(body, '\n'))
			return
		}
		if kept, _ := p["model"].(string); strings.TrimSpace(asked) != "" && kept == strings.TrimSpace(asked) {
			picked = kept
		}
		// Only what a person's own app sent: scripts and Persona's own commands hold the hub's token.
		if !strict && !indirect && todoID == "" && personSent(r.Context()) {
			clientop.RecoverOwnerInput(p, asSent)
		}
	} else if l, _ := p["launcher"].(string); l == "" && known && clientop.ResumesWithoutLauncher(s) {
		h.applyResumeLauncher(r.Context(), expectedOwner, m, sid, p) // the manager's (agents_link.go)
	}
	if strict && (p["session_id"] != sid || p["client_msg_id"] != clientMsgID || !h.annotationTarget(m, sid)) {
		refuseAnnotationTarget(w)
		return
	}
	// The send carries on when the phone stops waiting (backgrounded, network gone): it may be typing already, and
	// its outcome is what the retry gets. Resuming an offline session can take a while (shell + claude startup).
	// One sent while the session still starts waits for claude to be ready (node/starting.go); one to a session that is
	// not running resumes it first. Either can wait minutes on a busy machine (node's claudeStartWait, #1396).
	row := s
	if !terminal {
		row, _ = m.session(sid)
	}
	// The manager may already show a card that has not reached the node.
	// Explicit Queue also overrides Codex Assistant's legacy mid-turn steer.
	if row.BlocksSteer() {
		p["steer"] = false
		delete(p, "interject_background")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), clientop.SendWait(p, row))
	defer cancel()
	ctx = context.WithValue(ctx, sendRouteKey{}, sendRoute{machine: m.cfg.ID, owner: expectedOwner})
	if assistantConv {
		ctx = context.WithValue(ctx, contentTaintAttestedKey{}, true)
	}
	id, _ := p["client_msg_id"].(string)
	if ch := channel.FromClientMsgID(id, []string{string(channel.KindVoice)}); ch != "" {
		h.channelNoted(ch, m.cfg.ID, sid) // a voice conversation's errand (docs/extensions/channels.md "Source markers")
	}
	l := h.requestLang(r)
	external := s.SourceKind != ""
	if !terminal {
		row, found := m.session(sid)
		external = found && row.SourceKind != ""
	}
	if external && id == "" {
		callErr(w, r, &rpc.Error{Code: "codex_send_guard", Message: i18n.T(l, "hub-send.guard_need_id"), Data: json.RawMessage(`{"delivered":"none"}`)})
		return
	}
	if apply, _ := p["apply_switch"].(bool); id != "" && known && !assistantConv && todoID == "" && !fresh && !apply && p["migrate_auth_mode"] == nil &&
		personSent(r.Context()) {
		// The owner's message to an Agent the hub lists (#10661), from a person's own full device: the row draws a held
		// one as the owner's bubble and only a full device can Retry or Delete it. Not a to-do's hand-off, an Agent's
		// first prompt or a launcher switch: those are decided now, not replayed later. It never overtakes messages held
		// for the Agent (NodeCall.Ordered: the manager refuses it, nothing typed, while they wait). From a client that
		// draws a held message it may be held itself while the computer is away, answered held instead of offline
		// (deliverOnce); one that does not would take 202 "later" for sent.
		holds := !strict && h.requestWants(r, featureAgentMessageHold)
		if terminal {
			holds = requestDeclares(r, featureAgentMessageHold)
		}
		if holds {
			ctx = withHold(ctx, l)
		} else {
			ctx = withOrdered(ctx)
		}
	}
	modelSent := func(status int) { // the picked model ran: the manager may remember it
		if status == http.StatusOK && picked != "" {
			launcher, _ := p["launcher"].(string)
			h.modelUsed(expectedOwner, m.cfg.ID, launcher, picked)
		}
	}
	deliver := h.deliverOnce
	// A switch to the other engine, or a waiting Codex's first message (to-do or none), makes a session under an id its node picks: an
	// owner's start (#33523), under way until refused with nothing typed or its answer names the thread, else for ownerStartingFor.
	if apply, _ := p["apply_switch"].(bool); apply || row.AwaitingFirstMessage {
		end, asked, visitor := h.carrying(map[bool]http.ResponseWriter{true: w}[apply], r, m, true, !apply)
		if apply && !asked {
			return
		}
		if !apply && !assistantConv && visitor {
			p["visitor"] = true
		}
		sent := false // none to its node (a retry its receipt answers, or one none could be claimed for): this one made none
		defer func() { _ = sent || end(false, "", nil) }()
		deliver = func(ctx context.Context, m *Machine, p map[string]any) (int, []byte, string) {
			sent = true
			status, body, outcome := h.deliverOnce(ctx, m, p)
			if state, _, _ := clientop.ConvergeSendResult(status, body); state == proto.MessageSendFailed { // nothing typed: none made
				end(false, "", nil)
			} else if made, ok := clientop.SentSession(status, body); ok && !apply { // the thread it began
				end(true, wireids.SessionID(made.SessionID), nil)
			}
			return status, body, outcome
		}
	} else if !assistantConv {
		if _, visitor := h.forks(nil, r, m, "", false); visitor {
			p["visitor"] = true
		}
	}
	if id == "" {
		status, body, outcome := deliver(ctx, m, p)
		body = withLauncherNote(status, body, note)
		if assistantConv {
			h.conversationSent(expectedOwner, m.cfg.ID, sid, "", status, body, outcome)
		}
		modelSent(status)
		if status == http.StatusOK && fresh {
			h.fresh.done(m.cfg.ID, sid)
		}
		if status == http.StatusOK && todoID != "" {
			h.linkSentTodo(ctx, m, todoID, sid, body)
		}
		writeRaw(w, status, body)
		return
	}
	if external && h.store == nil {
		status, body := callErrBytes(l, &rpc.Error{Code: "codex_send_guard", Message: i18n.T(l, "hub-send.guard_no_record"), Data: json.RawMessage(`{"delivered":"none"}`)})
		writeRaw(w, status, body)
		return
	}
	if h.store != nil && h.replaySend(w, r.WithContext(ctx), m, sid, id, true) {
		return
	}
	status, body, outcome := deliver(ctx, m, p)
	if strict && status == http.StatusOK {
		if outcome == sendDelivered && annotationSendConfirmed(body, m.cfg.ID, sid) {
			body, _ = json.Marshal(map[string]string{"delivered": "yes", "machine_id": m.cfg.ID, "session_id": sid})
		} else {
			outcome = sendUnknown // a deferred or ambiguous result cannot clear the browser draft
			status, body = callErrBytes(l, unknownDelivery(l, "hub-send.lost_during"))
		}
	}
	body = withLauncherNote(status, body, note)
	if assistantConv {
		h.conversationSent(expectedOwner, m.cfg.ID, sid, id, status, body, outcome)
	}
	keepCode := errorCodeOf(body)
	// The manager retries busy and compacting refusals once the conversation settles.
	// A sign-in refusal waits for the owner's Retry. An uncertain send is only looked up.
	keepConflict := clientop.KeepableConflictCode(status, keepCode)
	if !strict && assistantConv && (outcome == sendUnknown || status >= http.StatusInternalServerError || keepConflict) && asSent != nil {
		if outcome == sendUnknown {
			keepCode = assistantwire.CodeDeliveryUnknown
		}
		if keptStatus, keptBody, ok := h.keepUndeliveredWithBody(context.WithoutCancel(ctx), expectedOwner, m, sid, asSent, keepCode, apierr.Reason(body), body); ok {
			status, body, outcome = keptStatus, keptBody, sendLater
		}
	} else if status == http.StatusConflict && apierr.IsNodeBusyRefusal(keepCode) {
		// A busy or compacting refusal goes back to the app as an error: say why it was not kept (#25317).
		h.logf("send to %s/%s: %s refusal not kept (strict=%v assistant=%v message=%v)", m.cfg.ID, sid, keepCode, strict, assistantConv, asSent != nil)
	}
	if status == http.StatusOK && outcome == sendDelivered {
		shareTurnDelivered = true
	}
	if h.store != nil {
		commit := db.Send(context.WithoutCancel(ctx))
		recorded, err := h.settleProjectReviewOwner(commit, r, m.cfg.ID, sid, id, outcome, indirect)
		if recorded && err != nil {
			// The receipt outranks the review notice: left in "sending", a retry of this id would be answered
			// "unknown" and a later drain could type the text again. Settle it alone; the notice is lost.
			h.logf("send %s: project review owner input not queued: %v", id, err)
		}
		if !recorded || err != nil {
			err = h.store.SettleSend(commit, id, outcome)
		}
		if err != nil {
			h.logf("send %s: %v", id, err)
		}
	}
	modelSent(status)
	if status == http.StatusOK && fresh {
		h.fresh.done(m.cfg.ID, sid)
	}
	if status == http.StatusOK && todoID != "" {
		h.linkSentTodo(ctx, m, todoID, sid, body)
	}
	writeRaw(w, status, body)
}

// linkSentTodo links a todo to the session its message went to: a Codex that waited for its first message answers
// with the thread that message began (node/codex_waiting.go), and that thread is the todo's from now on.
func (h *Hub) linkSentTodo(ctx context.Context, m *Machine, todoID, sid string, body []byte) {
	var title, cwd, agent string
	if made, ok := clientop.SentSession(http.StatusOK, body); ok {
		sid, title, cwd, agent = made.SessionID, made.Title, made.Cwd, made.Agent
	}
	if s, ok := m.session(sid); ok {
		title, cwd, agent = s.Title, s.Cwd, s.Agent
	}
	if _, err := h.asst().TodoLink(ctx, assistantwire.TodoLinkParams{TodoID: todoID, MachineID: m.cfg.ID, SessionID: sid,
		Title: title, Cwd: cwd, Agent: agent}); err != nil {
		h.logf("sendMessage: link todo %s for %s/%s failed: %v", todoID, m.cfg.ID, sid, err)
	}
}

type sendRouteKey struct{}
type sendRoute struct{ machine, owner string }

func (h *Hub) sendOwnerChanged(ctx context.Context) error {
	return &rpc.Error{Code: "not_delivered", Message: i18n.T(h.contextLang(ctx), "hub-computer_apps.owner_changed"),
		Data: json.RawMessage(`{"delivered":"none","reason":"machine_owner_changed","retryable":false}`)}
}

// deliverOnce asks the node to send and says what became of it: delivered, unknown (it may have been typed), or ""
// (nothing typed: refused, offline, failed before typing).
func (h *Hub) deliverOnce(ctx context.Context, m *Machine, p map[string]any) (int, []byte, string) {
	if route, ok := ctx.Value(sendRouteKey{}).(sendRoute); ok && h.machineOwner(m.cfg.ID) != route.owner {
		status, body := callErrBytes(h.contextLang(ctx), h.sendOwnerChanged(ctx))
		return status, body, ""
	}
	var out json.RawMessage
	sid, _ := p["session_id"].(string)
	turn := h.ttft.Dispatch(ctx, m.cfg.ID, sid) // definitive non-delivery or queued responses disarm below
	tp := cmp.Or(hubttft.TimingOf(ctx).Trace(), causaltrace.TraceparentOf(ctx))
	err := m.call(rpc.WithLineage(rpc.WithTrace(ctx, tp), rpc.LineageID(causaltrace.LineageOf(ctx))), "session.send", p, &out)
	turn.Returned(err == nil)
	switch outcome := sendOutcome(err); {
	case err == nil:
		if sid != "" && clientop.SendReturnedQueued(out) {
			turn.Queued()
			h.asstOf(h.sessionOwner(m.cfg.ID, sid)).notify(assistantwire.EventInputQueued, assistantwire.QueuedInput(m.cfg.ID, p)) // autonomy/taint
		}
		if len(out) == 0 {
			out = json.RawMessage("{}")
		}
		return http.StatusOK, append(out, '\n'), outcome
	case rpcCodeOf(err) == devicewire.CodeHeld && holdOf(ctx) != nil:
		turn.Queued()
		// The manager sends it when the computer returns and answers retries as kept (#10661).
		// Without an explicit hold request, a held answer remains an ordinary refusal.
		status, body := clientop.HeldBody(err)
		return status, body, sendLater
	case outcome == sendUnknown && !hasDelivered(err):
		l := h.contextLang(ctx)
		status, body := callErrBytesOnMachine(l, m.name(), unknownDelivery(l, "hub-send.lost_during"))
		return status, body, outcome
	default:
		if sid != "" && outcome == "" {
			turn.Disarm()
			err = m.withSendDialog(ctx, sid, err)
		}
		if outcome == "" && errors.Is(err, errManagerOffline) {
			rec := &bufferedResponse{header: http.Header{}, lang: h.contextLang(ctx)}
			writeSendAssistantErr(apierr.WithMachine(rec, m.name()), nil, &rpc.Error{Code: assistantwire.CodeAssistantOffline, Message: errAssistantOffline.Error()})
			return rec.status, rec.body.Bytes(), outcome
		}
		status, body := callErrBytesOnMachine(h.contextLang(ctx), m.name(), apierr.OnMachine(err, m.name())) // claude_missing on "<name>'s MacBook"
		return status, body, outcome
	}
}

// withSendDialog adds the terminal addressed by this send without replacing a target reported by the node.
func (m *Machine) withSendDialog(ctx context.Context, sid string, err error) error {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != screen.DialogOpen {
		return err
	}
	var data map[string]any
	if len(re.Data) != 0 && json.Unmarshal(re.Data, &data) != nil {
		return err
	}
	if sidTarget, _ := data["session_id"].(string); sidTarget != "" && sidTarget != sid {
		return err
	}
	if midTarget, _ := data["machine_id"].(string); midTarget != "" && midTarget != m.cfg.ID {
		return err
	}
	if row, ok := m.session(sid); ok && row.Capabilities != nil && !row.Capabilities.Terminal {
		return err
	}
	if data == nil {
		data = map[string]any{}
	}
	data["machine_id"], data["session_id"] = m.cfg.ID, sid
	// Some hosts refuse without a title. Only a full device can request a fresh look at the visible terminal.
	if title, _ := data["dialog"].(string); strings.TrimSpace(title) == "" && principalOf(ctx).Role == roleFull {
		if title = m.sendDialogHead(ctx, sid); title != "" {
			data["dialog"] = title
		}
	}
	raw, marshalErr := json.Marshal(data)
	if marshalErr != nil {
		return err
	}
	return &rpc.Error{Code: re.Code, Message: re.Message, Data: raw}
}

func (m *Machine) sendDialogHead(ctx context.Context, sid string) string {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var out struct {
		Text string `json:"text"`
	}
	if err := m.call(ctx, "session.screen", map[string]any{"session_id": sid, "lines": 60}, &out); err != nil {
		return ""
	}
	var title string
	switch s := screen.ReadCodex(out.Text); s.View {
	case screen.CodexApproval:
		title = s.Approval.Title
	case screen.CodexQuestion:
		title = s.Question.Question
	default:
		title = cmp.Or(screen.CodexDialogHead(out.Text), screen.DialogHead(screen.Plain(out.Text)))
	}
	if runes := []rune(title); len(runes) > 120 {
		return string(runes[:120]) + "…"
	}
	return title
}

// conversationSent tells the conversation's manager how an app's message to it went, delivered or not (the north
// star's availability, docs/assistant/north-star.md): only a send that ran, not a retry answered from its record. It
// names the message by its client_msg_id id ("" none), which its manager settles a direction's notes block by (#11392).
func (h *Hub) conversationSent(owner, mid, sid, id string, status int, body []byte, outcome string) {
	r := assistantwire.ConversationSent{MachineID: mid, SessionID: sid, Outcome: assistantwire.ConversationFailed, ClientMsgID: id}
	switch {
	case status == http.StatusOK:
		r.Outcome = assistantwire.ConversationDelivered
	case outcome == sendUnknown:
		r.Outcome = assistantwire.ConversationUnknown
	default:
		var e struct {
			Code   string `json:"code"`
			Detail string `json:"detail"`
			Error  string `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		r.Code, r.Error = e.Code, cmp.Or(e.Detail, e.Error)
	}
	h.asstOf(owner).notify(assistantwire.EventConversationSent, r)
}

func sendOutcome(err error) string { return clientop.SendOutcome(err) }

func hasDelivered(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && bytes.Contains(re.Data, []byte(`"delivered"`))
}

// unknownDelivery says, in l, why (a hub-send key) the outcome is unknown.
func unknownDelivery(l i18n.Lang, why string) error {
	return &rpc.Error{Message: i18n.T(l, "hub-send.unknown", i18n.Args{"why": i18n.T(l, why)}), Data: json.RawMessage(`{"delivered":"unknown"}`)}
}

// callErrBytes is callErr's response as bytes, so waiting retries can get the same one.
// callErrBytes is what callErr answers for err, in language l (coded refusals are explained in it, apierr.Call).
func callErrBytes(l i18n.Lang, err error) (int, []byte) {
	return callErrBytesOnMachine(l, "", err)
}

func callErrBytesOnMachine(l i18n.Lang, machine string, err error) (int, []byte) {
	rec := &bufferedResponse{header: http.Header{}, lang: l}
	callErrNoRequest(apierr.WithMachine(rec, machine), err)
	return rec.status, rec.body.Bytes()
}

type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
	lang   i18n.Lang
}

func (b *bufferedResponse) Lang() i18n.Lang { return b.lang } // i18n.Carrier

func (b *bufferedResponse) Header() http.Header         { return b.header }
func (b *bufferedResponse) Write(p []byte) (int, error) { return b.body.Write(p) }
func (b *bufferedResponse) WriteHeader(code int)        { b.status = code }

// writeRaw writes a send's answer, which the hub built itself (callErrBytes, clientop.LaterBody) or a node returned (a 200): a
// server error's is the hub's own error, noted for its request line (apierr.NoteError) as WriteBody would.
func writeRaw(w http.ResponseWriter, status int, body []byte) {
	var e map[string]any
	if status >= 500 && json.Unmarshal(body, &e) == nil {
		apierr.NoteError(w, status, e)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// keepUndelivered hands the owner's message to conversation sid that could not go in to the conversation's manager,
// which keeps it and sends it again by itself (assistant.keep_undelivered, #10194), and makes the app's answer: 202
// {"delivered":"later","undelivered":{…}}. False when the manager did not keep it (away, an older one, refused): the
// app then gets the failure as before.
func (h *Hub) keepUndelivered(ctx context.Context, m *Machine, sid string, msg map[string]any, code, why string) (int, []byte, bool) {
	return h.keepUndeliveredWithBody(ctx, h.sessionOwner(m.cfg.ID, sid), m, sid, msg, code, why, nil)
}

func (h *Hub) keepUndeliveredWithBody(ctx context.Context, owner string, m *Machine, sid string, msg map[string]any, code, why string, errBody []byte) (int, []byte, bool) {
	if h.machineOwner(m.cfg.ID) != owner {
		return 0, nil, false
	}
	kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tried := time.Time{}
	if code == assistantwire.CodeDeliveryUnknown {
		tried = hubttft.TimingOf(ctx).Sent() // the send handler's start, not an admission before it
	}
	p := principalOf(ctx)
	originDev := originDeviceID(ctx)
	credential := ""
	if p.Role == roleFull || p.Role == roleAnswer {
		credential = p.ID
	}
	if credential == "" && originDev != "" {
		credential = originDev
	}
	busyReason, blocker, bgTasks, bgCount := clientop.ParseBusyRefusal(code, errBody)
	res, err := callAssistant(kctx, h.asstOf(owner), assistantwire.KeepUndeliveredMethod, assistantwire.KeepUndeliveredParams{
		MachineID: m.cfg.ID, SessionID: sid, Params: msg, Human: personSent(ctx), Lang: string(h.contextLang(ctx)), Code: code, Error: why,
		Reason: busyReason, Launcher: clientop.KeepLauncher(errBody, msg), TriedAt: tried,
		CredentialID: credential, OriginDeviceID: wireids.DeviceID(originDev),
		Blocker: blocker, BackgroundTasks: bgTasks, BackgroundTasksCount: bgCount,
	})
	if err != nil || res.Undelivered == nil {
		h.logf("send to %s/%s: not kept for later: %v", m.cfg.ID, sid, err)
		return 0, nil, false
	}
	status, body := clientop.LaterBody(res.Undelivered)
	return status, body, true
}

// featureAgentMessageHold is what a client declares (client_hello's features, or X-Persona-Features on the request) when
// it draws a message held for an Agent on its row (proto.UndeliveredMessage.Computer); the hub lists the same name in
// proto.Features.
const featureAgentMessageHold = "agent_message_hold"

// holdKey marks the owner's message to an Agent (#10661): a heldSend, which busNode.Call puts on its session.send.
type holdKey struct{}

// heldSend is holdKey's mark: the message goes after any held for its Agent (NodeCall.Ordered), and, when hold, its
// manager may hold it while the computer is away, its answer worded in lang (NodeCall.Hold).
type heldSend struct {
	hold bool
	lang i18n.Lang
}

// withOrdered marks ctx's session.send as one that never overtakes messages held for its Agent.
func withOrdered(ctx context.Context) context.Context {
	return context.WithValue(ctx, holdKey{}, heldSend{})
}

// withHold is withOrdered for a message its manager may hold itself, its answer worded in l.
func withHold(ctx context.Context, l i18n.Lang) context.Context {
	return context.WithValue(ctx, holdKey{}, heldSend{hold: true, lang: l})
}

// orderedOf is the NodeCall.Ordered of ctx's session.send: whether withOrdered or withHold marked it.
func orderedOf(ctx context.Context) bool {
	_, ok := ctx.Value(holdKey{}).(heldSend)
	return ok
}

// holdOf is the NodeCall.Hold of ctx's session.send: nil unless withHold marked it.
func holdOf(ctx context.Context) *devicewire.Hold {
	m, ok := ctx.Value(holdKey{}).(heldSend)
	if !ok || !m.hold {
		return nil
	}
	return &devicewire.Hold{Lang: string(m.lang)}
}

// writeSendAssistantErr answers an assistant error during sendMessageOnce / todoHandoff (before ClaimSend and
// deliverOnce touch a node): 503 assistant_offline explicitly states delivered:"none" and retryable:true so clients
// know nothing was sent and can safely retry once the assistant is back.
func writeSendAssistantErr(w http.ResponseWriter, r *http.Request, err error) {
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == assistantwire.CodeAssistantOffline {
		body := apierr.CodeBody(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
		body["delivered"] = "none"
		body["retryable"] = true
		apierr.AttachMachineUserMessage(w, body, "apierr-apierr.manager_offline_machine", "apierr-apierr.manager_offline")
		writeErrorBody(w, http.StatusServiceUnavailable, body)
		return
	}
	writeAssistantErr(w, r, err)
}

func rpcCodeOf(err error) string { return clientop.RPCCodeOf(err) }

// errorCodeOf is an error answer's code ("" for none).
func errorCodeOf(body []byte) string { return clientop.ErrorCodeOf(body) }
