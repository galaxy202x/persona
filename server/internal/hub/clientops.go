package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/hub/hubttft"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Body is encoded as bytes so JSONB cannot change whitespace or the original response bytes.
type clientOpResult struct {
	Status         int    `json:"status"`
	Body           []byte `json:"body"`
	ContentType    string `json:"content_type,omitempty"`
	ReconcileStart bool   `json:"reconcile_start,omitempty"` // only a lost reply from a deduplicating manager
	// Settle: a to-do write the manager answered as recorded but not yet with its Agent (delivered "pending", #25289),
	// kept unknown until the manager settles it (todo_receipts.go). Never replayed to the apps.
	Settle *todoSettle `json:"settle,omitempty"`
}

func (h *Hub) withClientOp(kind string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		// Without an operation ID, sendMessage still deduplicates messages by client_msg_id.
		id := r.Header.Get("X-Persona-Op-Id")
		if id == "" {
			next(w, r)
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<20))
		_ = r.Body.Close()
		if err != nil {
			writeBodyErr(w, err, err)
			return
		}
		if !clientop.IsUUID(id) {
			writeErr(w, http.StatusBadRequest, errors.New("operation id must be a UUID"))
			return
		}
		id = strings.ToLower(id)
		raw, params := clientop.Prepare(kind, id, raw)
		r.Body = io.NopCloser(bytes.NewReader(raw))
		r.ContentLength = int64(len(raw))
		if h.store == nil {
			writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
			return
		}
		query := r.URL.Query()
		managerBound := clientop.IsGroup(kind) || kind == "assistant_start" || kind == meetingJustMeOp || kind == meetingFollowupOp
		if managerBound {
			// Query credentials do not reach the manager (relayQuery); do not persist them in its receipt target.
			query.Del("token")
			query.Del(urlSignParam)
		}
		if clientop.TaskWriteWithReceipt(r.Pattern) || managerBound {
			// Header, query and default selection all bind to the same effective manager.
			query.Set(ManagerQuery, managerOfContext(r))
		}
		targetFor := func(q string) json.RawMessage {
			if occurrence := r.Header.Get(assistantwire.InteractionCreatedAtHeader); occurrence != "" {
				return devicewire.ClientOpTargetWithOccurrence(r.URL.Path, q, occurrence)
			}
			return devicewire.ClientOpTarget(r.URL.Path, q)
		}
		target := targetFor(query.Encode())
		valid := len(bytes.TrimSpace(raw)) == 0 || json.Valid(raw)
		digest := devicewire.ClientOpDigest(kind, target, valid, params)
		var timing *hubttft.Timing
		timing, r = hubttft.Admitted(r, h.logger, kind == "message", id, started)
		caller := principalOf(r.Context()).ID
		keyedStart := kind == "assistant_start" && r.Context().Value(assistantStartOpIDKey{}) == true
		op, claimed, err := h.store.BeginClientOp(clientop.DBContext(r.Context(), kind), db.ClientOp{
			ID: id, DeviceID: caller, Kind: kind, Digest: digest,
			Target: clientop.ClaimTarget(kind, target, keyedStart),
		})
		timing.Mark("admission_done", err == nil && op != nil)
		if err != nil || op == nil {
			writeErr(w, http.StatusServiceUnavailable, errors.New("operation receipt unavailable"))
			return
		}
		// Before manager binding, only the client's query entered the digest. Replay these receipts locally.
		if !claimed && kind == "assistant_start" && op.DeviceID == caller && op.Digest != digest {
			legacy := r.URL.Query()
			var saved struct{ Query *string }
			if !legacy.Has(ManagerQuery) && json.Unmarshal(op.Target, &saved) == nil && saved.Query != nil && *saved.Query == legacy.Encode() &&
				op.Digest == devicewire.ClientOpDigest(kind, targetFor(*saved.Query), valid, params) {
				h.waitClientOp(w, r, op)
				return
			}
		}
		if op.Digest != digest || (kind == "assistant_start" || caller != "") && op.DeviceID != caller {
			writeErrorBody(w, http.StatusConflict, map[string]any{"code": "op_id_reused"})
			return
		}
		var original *db.ClientOp
		var release func()
		var fence time.Time
		if claimed {
			fence = op.UpdatedAt
		} else if !clientop.Reclaim(h.store, op, meetingMayRerun(op.Kind)) {
			if nextFence, ok := h.reopenMessageOp(op); ok {
				fence = nextFence
			} else if nextFence, rel := h.clientOps.active.RecoverOrphan(h.store, op); rel != nil {
				fence, release = nextFence, rel
			} else if orig, nextFence := h.reopenAssistantStart(r, op); orig != nil {
				original, fence = orig, nextFence
			} else {
				h.waitClientOp(w, r, op)
				return
			}
		}
		if claimed && keyedStart {
			clientop.ServeStart(w, r, h.requestLang(r), recoverPanics(h, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.executeClientOp(w, r, kind, id, next, nil, nil, fence)
			})))
			return
		}
		h.executeClientOp(w, r, kind, id, next, original, release, fence)
	}
}

// withBodyIDReceipt receipts a call by the UUID its body names (clientop.BodyIDReceipt); without a store it runs as is.
func (h *Hub) withBodyIDReceipt(kind string, next http.HandlerFunc) http.HandlerFunc {
	receipted := clientop.BodyIDReceipt(kind, h.withClientOp, func(w http.ResponseWriter, err error) { writeBodyErr(w, err, err) }, next)
	return func(w http.ResponseWriter, r *http.Request) {
		if h.store == nil {
			next(w, r)
			return
		}
		receipted(w, r)
	}
}

// Check access and bind the receipt to the resolved manager before accepting a group write.
func (h *Hub) conversationGroupWrite(kind string, by ownerOf) http.HandlerFunc {
	receipt := h.withClientOp(kind, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Persona-Op-Id") != "" {
			// The app disconnecting does not cancel the write. Losing the manager's reply after dispatch is a
			// different failure: keep the unknown outcome, since the manager may already have committed.
			r = r.WithContext(context.WithoutCancel(r.Context()))
			h.forwardSend(w, r, managerOfContext(r))
			return
		}
		h.forwardHTTP(w, r, managerOfContext(r))
	})
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := h.owner(w, r, by)
		if !ok {
			return
		}
		receipt(w, withManager(r, id))
	}
}

type clientOpWriter struct {
	header               http.Header
	status               int
	body                 bytes.Buffer
	lang                 i18n.Lang
	managerNotDispatched bool // set by the Hub's relay, never by a manager's response body
	managerAnswered      bool // set by the Hub's relay when the body is the manager's own answer
}

func (w *clientOpWriter) Header() http.Header { return w.header }
func (w *clientOpWriter) Lang() i18n.Lang     { return w.lang }
func (w *clientOpWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *clientOpWriter) Write(b []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.body.Write(b)
}

// Forget only safe retries. Keep uncertain starts bound and message refusals available until the next POST.
func clientOpRetry(kind string, body []byte) bool { return clientop.Retry(kind, body) }

type assistantStartOpIDKey struct{}

// A legacy start cannot be reconciled even after its manager upgrades (clientop.StartInDoubt). The receipt returned is
// the one taken back, as it was: the repeated request may ask the manager, and only its answer replaces it.
func (h *Hub) reopenAssistantStart(r *http.Request, op *db.ClientOp) (*db.ClientOp, time.Time) {
	if r.Context().Value(assistantStartOpIDKey{}) != true || !clientop.StartInDoubt(op, time.Now()) {
		return nil, time.Time{}
	}
	if fence, ok := h.reopenClientOp(op); ok {
		return op, fence
	}
	return nil, time.Time{}
}

func (h *Hub) reopenMessageOp(op *db.ClientOp) (time.Time, bool) {
	if op.Kind != "message" || (op.State != "failed" && op.State != "unknown") || len(op.Result) == 0 {
		return time.Time{}, false
	}
	var res clientOpResult
	if json.Unmarshal(op.Result, &res) != nil || res.Status == 0 || !clientop.MessageTypedNothing(res.Status, res.Body) {
		return time.Time{}, false
	}
	return h.reopenClientOp(op)
}

// Only the retry that atomically took the receipt back can contact the manager.
func (h *Hub) reopenClientOp(op *db.ClientOp) (time.Time, bool) {
	ctx, cancel := context.WithTimeout(clientop.DBContext(context.Background(), op.Kind), 5*time.Second)
	defer cancel()
	return clientop.Reopen(ctx, h.store, op.ID, op.State)
}

func clientOpRetryFor(kind string, capture *clientOpWriter) bool {
	if clientop.IsGroup(kind) {
		return capture.managerNotDispatched
	}
	return kind == "assistant_start" && capture.managerNotDispatched || clientOpRetry(kind, capture.body.Bytes())
}

// clientOpStoredKey carries a *bool that executeClientOp sets once it has stored the operation's receipt (or let it
// go, for the same op id to run again): a wrapper outside withClientOp says a final state only then (todo_receipts.go).
type clientOpStoredKey struct{}

func (h *Hub) executeClientOp(w http.ResponseWriter, r *http.Request, kind, id string, next http.HandlerFunc, original *db.ClientOp, release func(), fence time.Time) {
	if release == nil {
		release = h.clientOps.active.Acquire(id)
	}
	defer release()
	state := "unknown"
	var result json.RawMessage
	if original != nil {
		result = original.Result // a repeated start that panics leaves the first answer where it was
	}
	finished := false
	persist := func() error {
		// A disconnected caller must not prevent the operation's outcome from being recorded.
		ctx, cancel := context.WithTimeout(clientop.DBContext(context.Background(), kind), 5*time.Second)
		defer cancel()
		return clientop.Finish(ctx, h.store, id, state, result, fence)
	}
	defer func() {
		if !finished {
			_ = persist() // A panic may have happened after the side effect.
		}
	}()
	capture := &clientOpWriter{header: make(http.Header), lang: i18n.OfWriter(w)}
	next(capture, r)
	capture.WriteHeader(http.StatusOK)
	state = clientop.State(kind, capture.status, capture.body.Bytes())
	saved := clientOpResult{Status: capture.status, Body: capture.body.Bytes(), ContentType: capture.header.Get("Content-Type")}
	if kind == todoAnswerOp || kind == todoRouteOp { // read as its final todo_send_state is (todo_receipts.go)
		state = todoReceiptState(capture.status, capture.body.Bytes())
		saved.Settle = todoSettleOf(r, capture.status, capture.body.Bytes())
	}
	forget := clientOpRetryFor(kind, capture)
	if kind == "assistant_start" && state == "unknown" && errorCodeOf(saved.Body) == assistantwire.CodeAssistantInDoubt {
		saved.ReconcileStart, _ = r.Context().Value(assistantStartOpIDKey{}).(bool) // read by a hub older than the claim's mark
	}
	result, _ = json.Marshal(saved)
	kept := original != nil && !clientop.StartSettled(capture.managerAnswered, capture.status, capture.body.Bytes())
	if kept { // a refusal of the repeated request says nothing about the original start: its receipt stays as it was
		forget, state, result = false, "unknown", original.Result
	}
	var err error
	if forget {
		ctx, cancel := context.WithTimeout(clientop.DBContext(context.Background(), kind), 5*time.Second)
		attempted, fallback, ferr := clientop.Forget(ctx, h.store, id, fence)
		cancel()
		if !attempted || fallback { // kept, then: the stored answer comes back
			err = persist()
		} else {
			err = ferr
		}
	} else {
		err = persist()
	}
	finished = true
	if stored, ok := r.Context().Value(clientOpStoredKey{}).(*bool); ok {
		*stored = err == nil
	}
	if err != nil {
		writeErrorBody(w, http.StatusServiceUnavailable, map[string]any{"code": "receipt_persist_failed", "state": "unknown", "delivered": "unknown"})
		return
	}
	if kept {
		h.waitClientOp(w, r, original)
		return
	}
	for key, values := range capture.header {
		w.Header()[key] = values
	}
	writeClientOpResultForKind(w, kind, saved)
}

func writeClientOpResult(w http.ResponseWriter, result clientOpResult) {
	writeClientOpResultForKind(w, "", result)
}

func writeClientOpResultForKind(w http.ResponseWriter, kind string, result clientOpResult) {
	if result.ContentType != "" {
		w.Header().Set("Content-Type", result.ContentType)
	}
	localized := result.Body
	if !clientop.IsGroup(kind) {
		localized = i18n.InboxJSON(i18n.OfWriter(w), result.Body)
	}
	if (kind == "modes" || kind == "message") && result.Status >= 400 {
		localized = apierr.LocalizeErrorJSON(i18n.OfWriter(w), localized)
	}
	if !bytes.Equal(localized, result.Body) {
		w.Header().Del("Content-Length")
	}
	w.WriteHeader(result.Status)
	_, _ = w.Write(localized)
}

func (h *Hub) waitClientOp(w http.ResponseWriter, r *http.Request, op *db.ClientOp) {
	ctx, cancel := context.WithTimeout(clientop.DBContext(r.Context(), op.Kind), 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		op = clientop.Converge(ctx, h.store, op, time.Now())
		switch op.State {
		case "done", "failed":
			var result clientOpResult
			if json.Unmarshal(op.Result, &result) != nil || result.Status < 200 || result.Status > 599 {
				writeErrorBody(w, http.StatusServiceUnavailable, map[string]any{"state": "unknown"})
				return
			}
			writeClientOpResultForKind(w, op.Kind, result)
			return
		case "unknown":
			if clientop.MayStillFinish(op, time.Now()) {
				break // the slot switched away from may still write its outcome: wait for it like a pending one
			}
			// Replay recorded outcomes, including refusals. A recovered pending operation has no result.
			if op.Kind == "start" || op.Kind == "assistant_start" || op.Kind == "worktree_create" || op.Kind == "lark_send" || op.Kind == "inbox_reply" || op.Kind == "inbox_handoff" || op.Kind == "lark_thread_reply" ||
				op.Kind == meetingJustMeOp || op.Kind == meetingFollowupOp || op.Kind == todoAnswerOp || op.Kind == todoRouteOp || op.Kind == todoCreateOp || clientop.IsGroup(op.Kind) {
				var result clientOpResult
				if json.Unmarshal(op.Result, &result) == nil && result.Status >= 200 && result.Status <= 599 {
					writeClientOpResultForKind(w, op.Kind, result)
					return
				}
			}
			writeErrorBody(w, http.StatusAccepted, map[string]any{"state": "unknown"})
			return
		}
		select {
		case <-ctx.Done():
			writeErrorBody(w, http.StatusAccepted, map[string]any{"state": "pending"})
			return
		case <-ticker.C:
			fresh, err := h.store.ClientOp(ctx, op.ID)
			if ctx.Err() != nil {
				writeErrorBody(w, http.StatusAccepted, map[string]any{"state": "pending"})
				return
			}
			if err != nil || fresh == nil {
				writeErr(w, http.StatusServiceUnavailable, errors.New("operation receipt unavailable"))
				return
			}
			if (op.Kind == "assistant_start" || fresh.Kind == "assistant_start") && (fresh.Digest != op.Digest || fresh.DeviceID != op.DeviceID) {
				writeErrorBody(w, http.StatusConflict, map[string]any{"code": "op_id_reused"})
				return
			}
			op = fresh
		}
	}
}

func (h *Hub) getClientOp(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !clientop.IsUUID(id) {
		writeErr(w, http.StatusBadRequest, errors.New("operation id must be a UUID"))
		return
	}
	if h.store == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	op, err := h.store.ClientOp(db.Send(r.Context()), strings.ToLower(id))
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	if op == nil || (principalOf(r.Context()).ID != "" && op.DeviceID != principalOf(r.Context()).ID) {
		writeErr(w, http.StatusNotFound, errors.New("no such operation"))
		return
	}
	// The reconciliation marker belongs only to the stored receipt.
	writeJSON(w, clientop.ReadView(db.Send(r.Context()), h.store, op, h.requestLang(r), time.Now()))
}

// clientOpsCleanupEvery bounds the periodic client_ops cleanup (var for tests).
var clientOpsCleanupEvery = 24 * time.Hour

type clientOpsWake struct {
	mu       sync.Mutex
	wake     chan struct{}
	deferred bool
	active   clientop.ActiveOps
}

func (c *clientOpsWake) channel() chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.wake == nil {
		c.wake = make(chan struct{}, 1)
	}
	return c.wake
}

func (h *Hub) cleanupClientOps(ctx context.Context) {
	if h.store == nil {
		return
	}
	if !h.quiesce.beginOrDefer(func() {
		h.clientOps.mu.Lock()
		h.clientOps.deferred = true
		h.clientOps.mu.Unlock()
	}) {
		return
	}
	defer h.quiesce.end()
	cleanCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := h.store.CleanupClientOps(cleanCtx, time.Now().UTC().AddDate(0, 0, -30))
	cancel()
	if err != nil && ctx.Err() == nil {
		h.logf("clean client operations: %v", err)
	}
}

func (h *Hub) wakeClientOps() {
	h.clientOps.mu.Lock()
	deferred := h.clientOps.deferred
	h.clientOps.deferred = false
	ch := h.clientOps.wake
	h.clientOps.mu.Unlock()
	if !deferred || ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (h *Hub) startClientOps(ctx context.Context) error {
	if err := h.store.RecoverClientOps(ctx); err != nil {
		return err
	}
	wake := h.clientOps.channel()
	go func() {
		ticker := time.NewTicker(clientOpsCleanupEvery)
		defer ticker.Stop()
		for {
			h.cleanupClientOps(ctx)
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-ticker.C:
			}
		}
	}()
	return nil
}
