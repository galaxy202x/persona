package startops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth/sessionprofile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// OpIDHeader is the client operation id header forwarded by the hub on POST /api/v1/assistant/conversations.
const OpIDHeader = "X-Persona-Op-Id"

const (
	roleExtension    = "extension"
	originUser       = "user"
	originExtension  = "extension"
	originLarkAgent  = "lark_agent"
	purposeLarkAgent = "lark.agent"
)

var uuidPattern = lazyre.New(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// NormalizeOpID trims, validates UUID syntax, and lowercases raw into a canonical StartOpID.
func NormalizeOpID(raw string) (proto.StartOpID, bool) {
	id := strings.TrimSpace(raw)
	if !uuidPattern.MatchString(id) {
		return "", false
	}
	return proto.StartOpID(strings.ToLower(id)), true
}

// CallerOf derives the hub-authenticated caller scope for POST /api/v1/assistant/conversations so distinct extensions
// and paired devices cannot collide on or read each other's op_id receipts.
func CallerOf(r *http.Request) string {
	if r == nil {
		return ""
	}
	if r.Header.Get(assistantwire.RoleHeader) == roleExtension {
		return "ext:" + strings.TrimSpace(r.Header.Get(assistantwire.ExtensionHeader))
	}
	if dev := sanitizeDeviceID(r.Header.Get(assistantwire.DeviceIDHeader)); dev != "" {
		return "dev:" + dev
	}
	return ""
}

// RequestOrigin returns the conversation origin and ref for POST /api/v1/assistant/conversations from hub headers.
func RequestOrigin(r *http.Request, purpose string) (origin, ref string) {
	if r.Header.Get(assistantwire.RoleHeader) != roleExtension {
		return originUser, ""
	}
	ext := r.Header.Get(assistantwire.ExtensionHeader)
	if purpose == purposeLarkAgent {
		return originLarkAgent, ext
	}
	return originExtension, ext
}

// OwnerStart reports whether an app conversation start is the owner's own first turn. The owner's Lark /agent or
// mention has the same fallback policy as the app; guests, guest-tool sessions, extensions and automatic origins do
// not.
func OwnerStart(origin string, guest bool, guestTools []string) bool {
	return !guest && guestTools == nil && (origin == "" || origin == originUser || origin == originLarkAgent)
}

// RequestOpener returns the extension ID whose token opened a conversation, or "" for non-extension callers.
func RequestOpener(r *http.Request) string {
	if r.Header.Get(assistantwire.RoleHeader) != roleExtension {
		return ""
	}
	return r.Header.Get(assistantwire.ExtensionHeader)
}

// OriginDevice returns the sanitized hub-authenticated paired device ID for non-guest starts.
// The hub strips client-supplied DeviceIDHeader and populates it only for verified paired user devices
// (directly or via a hub-verified live voice call on that paired device); never for pairing codes or
// generic extension calls.
func OriginDevice(r *http.Request, guest bool) string {
	if guest {
		return ""
	}
	dev := sanitizeDeviceID(r.Header.Get(assistantwire.DeviceIDHeader))
	if dev == "" || strings.HasPrefix(dev, "extension:") || strings.HasPrefix(dev, "pair_") {
		return ""
	}
	return dev
}

func sanitizeDeviceID(raw string) string { return connector.SanitizeOriginDeviceID(raw) }

// Digest returns a stable SHA-256 hex digest over payload's JSON encoding.
func Digest(payload any) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// NewTurn encodes the queued input and digests the request before admission metadata is added.
func NewTurn(id string, input, digestInput any, handoff *assistantwire.QueuedHandoff, startMain bool) (db.AssistantTurn, error) {
	digest, err := Digest(digestInput)
	if err != nil {
		return db.AssistantTurn{}, err
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return db.AssistantTurn{}, err
	}
	// Keep durable turn admission ordered by destination and replayable.
	var targetKey string
	switch {
	case handoff != nil && handoff.Session != nil:
		targetKey = handoff.Session.MachineID + "/" + handoff.Session.SessionID
	case startMain || handoff != nil && handoff.Main:
		targetKey = "main"
	}
	return db.AssistantTurn{ID: id, Digest: digest, Input: raw, TargetKey: targetKey}, nil
}

// ValidateStart checks the request validation rules on POST /api/v1/assistant/conversations.
func ValidateStart(model, space, machineID string, main, hasGuest bool, orch *proto.OrchestratorConfig,
	checkModel func(string) error, hasDevice func(string) bool) error {
	if checkModel != nil {
		if err := checkModel(model); err != nil {
			return err
		}
	}
	if err := orch.Validate(); err != nil {
		return err
	}
	if space != "" && main {
		return errors.New("a space has no main conversation")
	}
	if machineID != "" && hasDevice != nil && !hasDevice(machineID) {
		return errors.New("no machine " + strconv.Quote(machineID))
	}
	if hasGuest && (main || space != "") {
		return errors.New("a guest conversation is neither the main one nor in a space")
	}
	return nil
}

// ValidateStartProfile authorizes and validates explicit session_profile and system_prompt on
// POST /api/v1/assistant/conversations. Returns (0, nil) when valid, else (HTTP status, error).
func ValidateStartProfile(fullRole bool, profile assistantwire.SessionProfile, rawPrompt string, main, hasGuest, hasTask bool, space string) (int, error) {
	if sessionprofile.RequiresOwnerRole(profile, rawPrompt) && !fullRole {
		return http.StatusForbidden, errors.New("only full owner credentials can configure a router session profile")
	}
	if _, err := sessionprofile.ValidateStart(profile, rawPrompt, main, hasGuest, hasTask, space); err != nil {
		return http.StatusBadRequest, err
	}
	return 0, nil
}

// ValidateConversationStart validates common start inputs and optional router session profile fields
// for POST /api/v1/assistant/conversations. Returns (0, nil) when valid, else (HTTP status, error).
func ValidateConversationStart(fullRole bool, in assistantwire.ConversationInput, hasGuest, hasTask bool,
	checkModel func(string) error, hasDevice func(string) bool) (int, error) {
	if err := ValidateStart(in.Model, in.Space, string(in.MachineID), in.Main, hasGuest, in.Orchestrator, checkModel, hasDevice); err != nil {
		return http.StatusBadRequest, err
	}
	if status, err := ValidateStartProfile(fullRole, in.SessionProfile, in.SystemPrompt, in.Main, hasGuest, hasTask, in.Space); err != nil {
		return status, err
	}
	if in.SessionProfile.IsRouter() {
		if mode := strings.TrimSpace(in.PermissionMode); mode != "" && mode != proto.ModeDefault {
			return http.StatusBadRequest, errors.New("router sessions cannot escalate permission_mode")
		}
	}
	return 0, nil
}

// ProfileFailure builds a 503 Outcome when persisting a router session profile binding fails
// during start reconciliation so the caller never receives an untracked router session.
func ProfileFailure(lang i18n.Lang, err error) Outcome {
	status, body := CaptureResponse(lang, func(w http.ResponseWriter) {
		apierr.Write(w, http.StatusServiceUnavailable, err)
	})
	return Failed(status, body)
}

// DecodeMainNew decodes and validates the body of POST /api/v1/assistant/main/new.
func DecodeMainNew(w http.ResponseWriter, r *http.Request) (carry bool, expect string, err error) {
	var in struct {
		Carry  string `json:"carry"`
		Expect string `json:"expect"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
		return false, "", err
	}
	if in.Carry != "" && in.Carry != "summary" && in.Carry != "none" {
		return false, "", fmt.Errorf("carry %q: summary or none", in.Carry)
	}
	return in.Carry != "none", in.Expect, nil
}

// DecodeMainExpect decodes the body of POST /api/v1/assistant/main/clear.
func DecodeMainExpect(w http.ResponseWriter, r *http.Request) (string, error) {
	var in struct {
		Expect string `json:"expect"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return in.Expect, nil
}

// DecodeCompactMachine decodes the optional machine_id body of POST /api/v1/assistant/conversations/{id}/compact.
func DecodeCompactMachine(w http.ResponseWriter, r *http.Request) (string, error) {
	var in struct {
		MachineID string `json:"machine_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return in.MachineID, nil
}

// ReconcileNodeStart queries start.status(opID) on machine via callStatus and, when the node confirms the conversation
// started, builds the reconciled session, invokes finalize to complete idempotent manager bookkeeping, and encodes the
// 200 OK response via buildResponse.
func ReconcileNodeStart(
	ctx context.Context,
	lang i18n.Lang,
	machine string,
	opID proto.StartOpID,
	space, origin, originRef, openedBy string,
	callStatus func(ctx context.Context, machine string, params proto.StartStatusParams, out *proto.StartStatus) error,
	validSessionID func(string) bool,
	lookup func(ctx context.Context, machine, sid string) (proto.Session, bool),
	finalize func(ctx context.Context, sess proto.Session) proto.Session,
	buildResponse func(sess proto.Session) any,
) (Outcome, bool) {
	if machine == "" || opID == "" {
		return Outcome{}, false
	}
	var st proto.StartStatus
	if err := callStatus(ctx, machine, proto.StartStatusParams{OpID: opID}, &st); err != nil {
		return Outcome{}, false
	}
	if st.State == proto.StartStatusPending {
		return Unknown(0, nil), true
	}
	if st.State != proto.StartStatusStarted || st.RetrySafe || !validSessionID(st.SessionID.String()) {
		return Outcome{}, false
	}
	existing, hasExisting := lookup(ctx, machine, st.SessionID.String())
	if hasExisting && (existing.SessionID != st.SessionID.String() || existing.MachineID != "" && existing.MachineID != machine) {
		return Outcome{}, false
	}
	sess := ReconciledSession(machine, st.SessionID.String(), space, origin, originRef, openedBy, existing, hasExisting)
	if finalize != nil {
		sess = finalize(ctx, sess)
	}
	return success(lang, buildResponse(sess)), true
}

// hubReconnectWait bounds how long a reconcile waits for the manager's own connection to the hub: a reconnecting
// manager is handed requests on its new connection a moment before its own calls can use it (#26662).
const hubReconnectWait = 5 * time.Second

// UntilConnected calls call, and calls it again while it fails only because this manager is not connected to the
// hub yet (bus.ErrOffline), for at most hubReconnectWait or until ctx ends; any other result is returned at once.
func UntilConnected(ctx context.Context, call func() error) error {
	deadline := time.Now().Add(hubReconnectWait)
	for {
		err := call()
		if !errors.Is(err, bus.ErrOffline) || !time.Now().Before(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(DefaultPollInterval / 2):
		}
	}
}

// ReconciledSession builds the proto.Session returned when start.status(op_id) confirms a session already started on
// machine, preserving any richer session metadata already known to the manager.
func ReconciledSession(machine, sid, space, origin, originRef, openedBy string, existing proto.Session, hasExisting bool) proto.Session {
	sess := existing
	if !hasExisting {
		sess = proto.Session{
			Status:           proto.StatusWorking,
			State:            proto.StateWorking,
			StartedByPersona: true,
			UpdatedAt:        time.Now().UTC(),
		}
	}
	sess.MachineID, sess.SessionID, sess.Assistant, sess.Space = machine, sid, true, space
	sess.Origin, sess.OriginRef, sess.OpenedBy = origin, originRef, openedBy
	return sess
}

func success(lang i18n.Lang, value any) Outcome {
	status, body := CaptureResponse(lang, func(w http.ResponseWriter) { apierr.WriteJSON(w, value) })
	return Done(status, body)
}

// LogFailure follows the dispatch decision even when the HTTP status is
// ambiguous. Never copy RPC codes, parameters or error text into this log.
func (a *Attempt) LogFailure(ctx context.Context, logf func(string, ...any), started time.Time, err error) {
	if err == nil {
		return
	}
	stage, delivered := "dispatch", "unknown"
	switch a.result {
	case decision{}:
		stage, delivered = "prepare", "none"
		if a.bindErr != nil {
			stage = "bind_receipt"
		}
		if evidence := callerror.Delivered(err); evidence != "" && evidence != "none" {
			delivered = "unknown"
		}
	case retry, correct, wait, stop:
		delivered = "none"
	case observe:
		delivered = "yes"
	case replay:
		stage = "after_dispatch"
	}
	logStartFailure(ctx, logf, started, stage, startFailureCode(err), delivered)
}

func startFailureCode(err error) string {
	switch {
	case errors.Is(err, rpc.ErrDropped):
		return "disconnected"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, apierr.ErrOffline), errors.Is(err, bus.ErrOffline):
		return "offline"
	}
	if re, ok := errors.AsType[*rpc.Error](err); ok {
		switch re.Code {
		case devicewire.CodeMachineOffline, devicewire.CodeNoDevice, proto.CodeNoMachine:
			return "offline"
		case devicewire.CodeNodeClosed:
			return "disconnected"
		case devicewire.CodeDeadline:
			return "timeout"
		case proto.CodeLauncherMissing, assistantwire.CodeBadRequest:
			return "invalid_request"
		}
	}
	return apierr.NodeCode(err)
}

func logStartFailure(ctx context.Context, logf func(string, ...any), started time.Time, stage, code, delivered string) {
	logf("conversation_start_failure trace_id=%s stage=%s code=%s delivered=%s elapsed_ms=%d",
		causaltrace.TraceIDOf(ctx), stage, code, delivered, time.Since(started).Milliseconds())
}

// EncodeResult projects the decision taken at dispatch onto the existing
// receipt and response. HTTP wording and retry hints cannot prove delivery.
func (a *Attempt) EncodeResult(lang i18n.Lang, value any, explicitStatus int, err error) Outcome {
	if err == nil {
		return success(lang, value)
	}
	if a.bindErr != nil {
		return receiptUnavailableOutcome(lang, a.bindErr)
	}
	result := a.failureDecision(err)
	status, body := CaptureResponse(lang, func(cw http.ResponseWriter) {
		if explicitStatus > 0 {
			apierr.Write(cw, explicitStatus, err)
		} else {
			apierr.Call(cw, err)
		}
	})
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || fields == nil {
		return Unknown(status, body)
	}
	switch result {
	case query, observe:
		delivery := `"unknown"`
		if result == observe {
			delivery = `"yes"`
		}
		fields["delivered"], fields["retryable"] = json.RawMessage(delivery), json.RawMessage("false")
		body, _ = json.Marshal(fields)
		return Unknown(status, body)
	case retry:
		// Only the existing caller can request another attempt. Honor a
		// peer's veto even when the cause is transient.
		if string(fields["retryable"]) != "false" {
			fields["delivered"], fields["retryable"] = json.RawMessage(`"none"`), json.RawMessage("true")
			body, _ = json.Marshal(fields)
			return Retryable(status, body)
		}
	}
	if string(fields["retryable"]) == "true" {
		fields["retryable"] = json.RawMessage("false")
		body, _ = json.Marshal(fields)
	}
	// Each of these was decided before anything was sent (NotSent): say that nothing was started, so a definite
	// refusal is not read as a doubt (#42570). A retained start site, and a cause that already speaks of delivery,
	// keep what they say.
	if _, said := fields["delivered"]; !said && (result == retry || result == correct || result == wait || result == stop) {
		fields["delivered"] = json.RawMessage(`"none"`)
		body, _ = json.Marshal(fields)
	}
	return Failed(status, body)
}

// CaptureResponse runs write against an isolated ResponseWriter carrying lang and returns the captured status and body.
func CaptureResponse(lang i18n.Lang, write func(http.ResponseWriter)) (int, []byte) {
	cw := &captureWriter{header: make(http.Header), lang: lang}
	write(cw)
	cw.WriteHeader(http.StatusOK)
	return cw.status, bytes.Clone(cw.body.Bytes())
}

type captureWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
	lang   i18n.Lang
}

func (w *captureWriter) Header() http.Header { return w.header }
func (w *captureWriter) Lang() i18n.Lang     { return w.lang }
func (w *captureWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *captureWriter) Write(b []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.body.Write(b)
}
