// Package projecttodo serves the project-scoped integration to-do routes and the manager's verdict on a ptc_
// credential. It reaches the assistant only through Host.
//
//persona:layer application
package projecttodo

// Every write goes through the same steps: authorization at entry (no target read) → a prequery for the recorded
// operation → the to-do writer and its memory snapshots → one store transaction (db.CreateProjectTodo /
// db.UpdateProjectTodo) → the projection into memory. What is returned is checked once more (db.ReturnVerify) while the
// writer is still held. No database lock is held while todos.mu is taken.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

const (
	maxProjectTodoBody     = 64 << 10
	maxProjectTodoMembers  = 5000
	maxProjectTodoSnapshot = 4 << 20
)

// Host is what the component needs of the assistant: the store, its own manager id, the to-do writer (todos.writing)
// and the in-memory book. Every method that takes todos.mu takes it only briefly and never while a database lock is
// held.
type Host interface {
	// Store is the assistant's store; the database is taken from it (store()).
	Store() any
	// ManagerID is this manager's id.
	ManagerID() string
	// Writer is the to-do writer (todos.writing): the lock every to-do write holds.
	Writer() sync.Locker
	// Row is the in-memory to-do as a row (presence and done only: a cold history row has its notes left out).
	Row(id string) (db.TodoRow, bool)
	// Rows are the to-dos as rows with their full details, cold history loaded in one batch read (no database lock is
	// held); a to-do whose details cannot be read is absent, and the caller fails closed.
	Rows(ctx context.Context, ids []string) (map[string]db.TodoRow, error)
	// Shown tells, for each id, whether its visibility verdict is shown; untold when some cannot be told now.
	Shown(ctx context.Context, ids []string) (shown map[string]bool, untold bool, err error)
	// CompletionBlocked is nil when an integration open -> done of id is one the mainline would let through with
	// nothing left for its close guards to do: a plain to-do (no concern, supervision, agents, spaces or plan) that
	// no outside decision, investigation finding, active commitment (external wait, open PR, external run, watch) or
	// task-close hold keeps open. Anything else is refused (blocked_by_policy) rather than completed past a guard.
	CompletionBlocked(ctx context.Context, id string) error
	// AddRow puts a newly committed row into memory. SetRow replaces a kept row (false: not kept) and returns the
	// mainline's after-write effects (row set, category refresh, a completion's outcome record, push and cleanup), run
	// once the writer is released; after reports each completion follow-up kind as fulfilled only when it is observed
	// done.
	AddRow(ctx context.Context, row db.TodoRow)
	SetRow(id string, row db.TodoRow) (after func(context.Context) map[string]string, applied bool)
	// TodosChanged schedules the merged refresh (no per-client receipt).
	TodosChanged(ctx context.Context)
	Logf(format string, args ...any)
}

// Verdicts turns the assistant's visibility verdicts into shown, and untold when any is untold.
func Verdicts[V comparable](verdicts map[string]V, shown, untold V) (map[string]bool, bool) {
	out, unknown := make(map[string]bool, len(verdicts)), false
	for id, v := range verdicts {
		out[id], unknown = v == shown, unknown || v == untold
	}
	return out, unknown
}

// store is the manager database behind the assistant's store.
func (c *server) store() (*db.DB, bool) {
	switch st := c.h.Store().(type) {
	case *db.DB:
		return st, st != nil
	case *repositorystore.Store: // the manager's composite store (assistant/main.go) embeds the database
		return st.DB, st != nil && st.DB != nil
	}
	return nil, false
}

// snaps are the memory snapshots of ids taken holding the writer (one verdict read for all); untold when some verdict
// cannot be told now (the caller refuses rather than guess).
func (c *server) snaps(ctx context.Context, ids []string) (map[string]db.ProjectTodoSnap, bool, error) {
	shown, untold, err := c.h.Shown(ctx, ids)
	if err != nil || untold {
		return nil, true, err
	}
	rows, err := c.h.Rows(ctx, ids)
	if err != nil {
		return nil, true, err
	}
	out := make(map[string]db.ProjectTodoSnap, len(ids))
	for _, id := range ids {
		if r, ok := rows[id]; ok {
			out[id] = db.ProjectTodoSnap{Present: true, Shown: shown[id],
				Fields: db.SnapFieldsDigest(r.Title, r.Notes, r.DoneAt, r.StartError, r.Project, r.UpdatedAt)}
		}
	}
	return out, false, nil
}

// snap is the memory snapshot of one to-do, taken holding the writer: its in-memory fields and whether it is shown.
func (c *server) snap(ctx context.Context, id string) db.ProjectTodoSnap {
	snaps, untold, err := c.snaps(ctx, []string{id})
	if err != nil || untold {
		return db.ProjectTodoSnap{Present: true} // fails closed: not shown, bound to no row
	}
	return snaps[id]
}

type server struct{ h Host }

// Routes registers the integration routes through handle.
func Routes(h Host, handle func(pattern string, fn http.HandlerFunc)) {
	c := &server{h: h}
	handle(assistantwire.RouteProjectTodoScope, c.ptScope)
	handle(assistantwire.RouteProjectTodoCreate, c.ptCreate)
	handle(assistantwire.RouteProjectTodoUpdate, c.ptUpdate)
	handle(assistantwire.RouteProjectTodoGet, c.ptGet)
	handle(assistantwire.RouteProjectTodoOp, c.ptOp)
	handle(assistantwire.RouteProjectTodoList, c.ptList)
	handle(assistantwire.RouteProjectTodoPreview, c.ptPreview)
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// --- wire shapes ---

type ptAttempt struct {
	OpKey            string         `json:"op_key"`
	ReceivedIdentity string         `json:"received_identity,omitempty"`
	Code             string         `json:"code,omitempty"`
	Retryable        bool           `json:"retryable"`
	Detail           map[string]any `json:"detail,omitempty"`
}

type ptOpOut struct {
	OpKey      string         `json:"op_key"`
	OpIdentity string         `json:"op_identity"`
	Outcome    string         `json:"outcome"`
	Result     map[string]any `json:"result,omitempty"`
}

type ptWriteReply struct {
	Attempt ptAttempt             `json:"attempt"`
	Op      *ptOpOut              `json:"op,omitempty"`
	Current *db.ProjectTodoFields `json:"current,omitempty"`
}

type ptErrorBody struct {
	Attempt *ptAttempt `json:"attempt,omitempty"` // write routes: the same refusal as the attempt
	Error   struct {
		Code      string         `json:"code"`
		Layer     string         `json:"layer"`
		Retryable bool           `json:"retryable"`
		Detail    map[string]any `json:"detail,omitempty"`
	} `json:"error"`
}

func writePTError(w http.ResponseWriter, e *db.ProjectTodoError) { writePTErrorFor(w, e, "") }

// writePTErrorFor is writePTError; on a write route (opKey set, or a create or update) it also carries the attempt
// section.
func writePTErrorFor(w http.ResponseWriter, e *db.ProjectTodoError, write string) {
	var b ptErrorBody
	if write != "" {
		b.Attempt = &ptAttempt{OpKey: write, Code: e.Code, Retryable: e.Retryable, Detail: e.Detail}
	}
	b.Error.Code, b.Error.Layer, b.Error.Retryable, b.Error.Detail = e.Code, e.Layer, e.Retryable, e.Detail
	if e.Retryable {
		w.Header().Set("Retry-After", "5")
	}
	writeJSONStatus(w, e.Status, b)
}

func ptErr(status int, code, layer string, retryable bool) *db.ProjectTodoError {
	return &db.ProjectTodoError{Status: status, Code: code, Layer: layer, Retryable: retryable}
}

// --- who calls ---

// ptPrincipalOf reads the hub's rebuilt relay headers. Anything but a ptc_ principal is route_forbidden: a missing
// role header (requestrole.Full would take it as full) is refused too.
func ptPrincipalOf(r *http.Request) (db.ProjectTodoPrincipal, *db.ProjectTodoError) {
	var p db.ProjectTodoPrincipal
	if r.Header.Get(assistantwire.RoleHeader) != assistantwire.ProjectTodoRole {
		return p, ptErr(http.StatusForbidden, "route_forbidden", "route", false)
	}
	gen, err := strconv.ParseInt(r.Header.Get(assistantwire.ProjectTodoGenerationHeader), 10, 64)
	p = db.ProjectTodoPrincipal{CredentialID: r.Header.Get(assistantwire.ProjectTodoCredentialHeader), Generation: gen,
		Role: r.Header.Get(assistantwire.ProjectTodoRoleHeader), BindingID: r.Header.Get(assistantwire.ProjectTodoBindingHeader),
		ManagerID: r.Header.Get(assistantwire.ProjectTodoManagerHeader)}
	if err != nil || p.CredentialID == "" || p.BindingID == "" || p.ManagerID == "" {
		return db.ProjectTodoPrincipal{}, ptErr(http.StatusForbidden, "route_forbidden", "route", false)
	}
	return p, nil
}

// ptEntry is every route's entry: principal, store, and the route-layer check against the credential and scope (no
// target).
func (c *server) ptEntry(w http.ResponseWriter, r *http.Request, route string) (*db.DB, db.ProjectTodoPrincipal, *db.ProjectTodoScope, bool) {
	d, ok := c.store()
	if !ok {
		writePTError(w, ptErr(http.StatusServiceUnavailable, "store_unavailable", "route", true))
		return nil, db.ProjectTodoPrincipal{}, nil, false
	}
	p, perr := ptPrincipalOf(r)
	if perr != nil {
		c.ptAuditRefusal(r.Context(), d, route, perr)
		writePTErrorFor(w, perr, writeKey(route))
		return nil, p, nil, false
	}
	scope, err := d.AuthorizeProjectTodo(r.Context(), p, r.PathValue("binding"), c.h.ManagerID(), route)
	if err != nil {
		if pe, ok := db.AsProjectTodoError(err); ok {
			c.ptAuditRefusal(r.Context(), d, route, pe)
			writePTErrorFor(w, pe, writeKey(route))
		} else {
			writePTError(w, ptErr(http.StatusServiceUnavailable, "store_unavailable", "route", true))
		}
		return nil, p, nil, false
	}
	return d, p, scope, true
}

// writeKey marks the write routes, whose refusals also carry the attempt section ("-": the op key is not read yet).
func writeKey(route string) string {
	if route == db.RouteCreate || route == db.RouteUpdate {
		return "-"
	}
	return ""
}

// ptAuditRefusal writes the route-layer refusal in its own transaction; a failure is only logged.
func (c *server) ptAuditRefusal(ctx context.Context, d *db.DB, route string, e *db.ProjectTodoError) {
	if e.Layer != "route" {
		return
	}
	if err := d.AuditProjectTodoRefusal(context.WithoutCancel(ctx), "", "route_refused", map[string]any{"route": route, "code": e.Code}); err != nil {
		c.h.Logf("project todo: refusal audit not written: %v", err)
	}
}

func decodeStrict(r *http.Request, w http.ResponseWriter, v any) *db.ProjectTodoError {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxProjectTodoBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if strings.Contains(err.Error(), "unknown field") {
			return ptErr(http.StatusBadRequest, "unknown_field", "attempt", false)
		}
		return ptErr(http.StatusBadRequest, "invalid_body", "attempt", false)
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return ptErr(http.StatusBadRequest, "invalid_body", "attempt", false)
	}
	return nil
}

// --- snapshots and the check before a reply ---

// ptRV is db.ReturnVerify with the one retry of a moved snapshot; the caller holds the to-do writer.
func (c *server) ptRV(ctx context.Context, d *db.DB, in db.RVInput) (db.RVResult, error) {
	for try := 0; ; try++ {
		in.Snap = c.snap(ctx, in.TodoID)
		res, err := d.ReturnVerify(ctx, in)
		if err != nil || !res.Moved || try == 1 {
			return res, err
		}
	}
}

func opOut(o *db.ProjectTodoOp) *ptOpOut {
	return &ptOpOut{OpKey: db.OpKey(o.BindingID, o.OpID), OpIdentity: o.Identity, Outcome: o.Outcome, Result: o.Result}
}

// ptReplyTerminal answers a recorded result through db.ReturnVerify (holding the writer): no permission → the attempt
// refused only; the to-do gone, moved or hidden → the result without current fields; otherwise the result with them.
func (c *server) ptReplyTerminal(ctx context.Context, w http.ResponseWriter, d *db.DB, p db.ProjectTodoPrincipal, binding string, route string, o *db.ProjectTodoOp) {
	todoID, _ := o.Result["todo_id"].(string)
	instance, _ := o.Result["instance_ref"].(string)
	rv, err := c.ptRV(ctx, d, db.RVInput{Principal: p, PathBinding: binding, Manager: c.h.ManagerID(), Route: route, TodoID: todoID,
		InstanceID: instance, SourceKey: o.SourceKey})
	reply := ptWriteReply{Attempt: ptAttempt{OpKey: db.OpKey(o.BindingID, o.OpID), ReceivedIdentity: o.Identity}}
	switch {
	case err != nil:
		reply.Attempt.Code, reply.Attempt.Retryable = "store_unavailable", true
		writeJSONStatus(w, http.StatusServiceUnavailable, reply)
		return
	case rv.RouteErr != nil:
		reply.Attempt.Code, reply.Attempt.Retryable, reply.Attempt.Detail = rv.RouteErr.Code, rv.RouteErr.Retryable, rv.RouteErr.Detail
		writeJSONStatus(w, rv.RouteErr.Status, reply)
		return
	}
	reply.Op = opOut(o)
	if todoID != "" && rv.TargetErr == nil && !rv.Moved {
		reply.Current = rv.Fields
	}
	status := http.StatusOK
	if !db.SuccessOutcome(o.Outcome) {
		status = http.StatusConflict
	}
	writeJSONStatus(w, status, reply)
}

func ptAttemptRefused(w http.ResponseWriter, key, identity string, e *db.ProjectTodoError) {
	reply := ptWriteReply{Attempt: ptAttempt{OpKey: key, ReceivedIdentity: identity, Code: e.Code, Retryable: e.Retryable, Detail: e.Detail}}
	if e.Retryable {
		w.Header().Set("Retry-After", "5")
	}
	writeJSONStatus(w, e.Status, reply)
}

// --- scope ---

func (c *server) ptScope(w http.ResponseWriter, r *http.Request) {
	_, _, scope, ok := c.ptEntry(w, r, db.RouteScope)
	if !ok {
		return
	}
	apierr.WriteJSON(w, map[string]any{"scope": map[string]any{"status": scope.Status, "phase": scope.Phase,
		"delivery_gate": scope.Gate, "generation": scope.Generation, "scope_digest": scope.Digest, "binding_id": scope.ActiveBinding}})
}

// --- create ---

type ptCreateBody struct {
	OpID       string  `json:"op_id"`
	Generation int64   `json:"generation"`
	SourceType string  `json:"source_type"`
	SourceID   string  `json:"source_id"`
	OriginRef  string  `json:"origin_ref"`
	Title      string  `json:"title"`
	Notes      *string `json:"notes"`
}

func (c *server) ptCreate(w http.ResponseWriter, r *http.Request) {
	d, p, scope, ok := c.ptEntry(w, r, db.RouteCreate)
	if !ok {
		return
	}
	ctx := r.Context()
	var in ptCreateBody
	if e := decodeStrict(r, w, &in); e != nil {
		ptAttemptRefused(w, db.OpKey(p.BindingID, in.OpID), "", e)
		return
	}
	key := in.SourceType + ":" + in.SourceID
	opKey := db.OpKey(p.BindingID, in.OpID)
	switch {
	case !db.ValidOpID(in.OpID):
		ptAttemptRefused(w, opKey, "", ptErr(http.StatusBadRequest, "invalid_op_id", "attempt", false))
		return
	case in.SourceType != "ledger-issue" || !db.ValidSourceKey(key):
		ptAttemptRefused(w, opKey, "", ptErr(http.StatusBadRequest, "invalid_source_key", "attempt", false))
		return
	case strings.TrimSpace(in.Title) == "":
		ptAttemptRefused(w, opKey, "", ptErr(http.StatusBadRequest, "invalid_body", "attempt", false))
		return
	}
	body := db.CreateBodyDigest(in.OriginRef, in.Title, in.Notes)
	identityOf := func(sd string) string {
		return db.OpIdentity(p.BindingID, db.ProjectTodoWriter, "create", sd, key, "", "", 0, body)
	}
	// prequery: is the operation recorded already?
	dec, same, identity, attempt, err := d.ProjectTodoPrequery(ctx, p, r.PathValue("binding"), c.h.ManagerID(), db.RouteCreate, in.OpID, identityOf)
	if err != nil {
		ptAttemptRefused(w, opKey, "", ptErr(http.StatusServiceUnavailable, "store_unavailable", "attempt", true))
		return
	}
	if attempt != nil {
		ptAttemptRefused(w, opKey, identity, attempt)
		return
	}
	// the to-do writer
	c.h.Writer().Lock()
	unlocked := false
	unlock := func() {
		if !unlocked {
			unlocked = true
			c.h.Writer().Unlock()
		}
	}
	defer unlock()
	if dec == "same" {
		c.ptReplyTerminal(ctx, w, d, p, r.PathValue("binding"), db.RouteCreate, same)
		return
	}
	// A replay is decided against the to-do the key maps to, bound to its memory snapshot (visibility included).
	var res db.ProjectTodoCreateResult
	for try := 0; ; try++ {
		snapID, merr := d.MappedTodoID(ctx, p.CredentialID, key)
		if merr != nil {
			err = merr
			break
		}
		var snap db.ProjectTodoSnap
		if snapID != "" {
			snap = c.snap(ctx, snapID)
		}
		now := time.Now().UTC()
		res, err = d.CreateProjectTodo(ctx, db.ProjectTodoCreate{Principal: p, PathBinding: r.PathValue("binding"), Manager: c.h.ManagerID(),
			OpID: in.OpID, Generation: in.Generation, SourceKey: key, OriginRef: in.OriginRef, Title: in.Title, Notes: in.Notes,
			Row: db.TodoRow{ID: "todo_" + randomHex(8), CreatedAt: now, UpdatedAt: now}, SnapTodoID: snapID, Snap: snap})
		if err != nil || !res.Moved || try == 1 {
			break
		}
	}
	switch {
	case err != nil:
		c.h.Logf("project todo: create %s: %v", opKey, err)
		ptAttemptRefused(w, opKey, identity, ptErr(http.StatusServiceUnavailable, "commit_unknown", "attempt", true))
		go c.recoverOp(context.WithoutCancel(ctx), d, opKey) // waits for the writer; projects it if the commit did land
		return
	case res.Moved:
		ptAttemptRefused(w, opKey, res.Identity, ptErr(http.StatusServiceUnavailable, "snapshot_moved", "attempt", true))
		return
	case res.Attempt != nil:
		ptAttemptRefused(w, opKey, res.Identity, res.Attempt)
		return
	case res.Same != nil:
		c.ptReplyTerminal(ctx, w, d, p, r.PathValue("binding"), db.RouteCreate, res.Same)
		return
	}
	if res.Created != nil {
		c.h.AddRow(context.WithoutCancel(ctx), *res.Created)
		c.register(ctx, d, opKey, "projected")
	}
	c.ptReplyTerminal(ctx, w, d, p, r.PathValue("binding"), db.RouteCreate, res.Op)
	unlock()
	if res.Created != nil {
		c.ptScheduleRefresh(ctx, d, opKey)
	}
	_ = scope
}

// What follows a committed write is no longer the request's to cancel: a registration left halfway would close the
// scope's list until the operation is asked for or the manager restarts. It is bounded instead: settleLimit for each
// step on the database by itself, so that a slow one takes nothing from the next (some hold the to-do writer);
// effectsLimit for a completion's after-effects, which do not. The refresh is under neither: it may publish to the hub,
// a call with a limit of its own.
const (
	settleLimit  = 5 * time.Second
	effectsLimit = 30 * time.Second
)

// settle runs one step on ctx without its cancellation and deadline, ended by settleLimit.
func settle(ctx context.Context, step func(context.Context) error) error {
	ctx, done := context.WithTimeout(context.WithoutCancel(ctx), settleLimit)
	defer done()
	return step(ctx)
}

// register moves opKey's projection on from pending; a failure is logged and leaves it to the recovery.
func (c *server) register(ctx context.Context, d *db.DB, opKey, next string) {
	if err := settle(ctx, func(ctx context.Context) error { return d.AdvanceProjection(ctx, opKey, "pending", next) }); err != nil {
		c.h.Logf("project todo: projection %s: %v", opKey, err)
	}
}

// runEffects runs a write's after-effects and returns what each came to: nothing once limit has passed, since what they
// then report was not observed done.
func runEffects(ctx context.Context, limit time.Duration, after func(context.Context) map[string]string) map[string]string {
	ctx, done := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer done()
	marks := after(ctx)
	if ctx.Err() != nil {
		return nil
	}
	return marks
}

// ptScheduleRefresh is the refresh step: with no database lock held, todosChanged, then projected → refresh_scheduled.
func (c *server) ptScheduleRefresh(ctx context.Context, d *db.DB, opKey string) {
	c.h.TodosChanged(context.WithoutCancel(ctx))
	if err := settle(ctx, func(ctx context.Context) error {
		return d.AdvanceProjection(ctx, opKey, "projected", "refresh_scheduled")
	}); err != nil {
		c.h.Logf("project todo: refresh %s: %v", opKey, err)
	}
}

// --- update ---

type ptUpdateBody struct {
	OpID        string                     `json:"op_id"`
	Generation  int64                      `json:"generation"`
	SourceKey   string                     `json:"source_key"`
	InstanceID  string                     `json:"instance_id"`
	BaseVersion int64                      `json:"base_version"`
	Set         map[string]json.RawMessage `json:"set"`
}

// parseSet reads set: title (string), notes (string or null; "" and null clear), status ("done" only by contract;
// other strings reach the decision and become reopen_unsupported).
func parseSet(raw map[string]json.RawMessage) (db.ProjectTodoSet, *db.ProjectTodoError) {
	var set db.ProjectTodoSet
	bad := ptErr(http.StatusBadRequest, "invalid_body", "attempt", false)
	for k, v := range raw {
		switch k {
		case "title":
			var t string
			if json.Unmarshal(v, &t) != nil || strings.TrimSpace(t) == "" {
				return set, bad
			}
			set.Title = &t
		case "notes":
			if string(v) == "null" {
				set.NotesClear = true
				continue
			}
			var n string
			if json.Unmarshal(v, &n) != nil {
				return set, bad
			}
			if n == "" {
				set.NotesClear = true
				continue
			}
			set.Notes = &n
		case "status":
			var st string
			if json.Unmarshal(v, &st) != nil {
				return set, bad
			}
			set.Status = &st
		default:
			return set, ptErr(http.StatusBadRequest, "unknown_field", "attempt", false)
		}
	}
	if len(raw) == 0 {
		return set, bad
	}
	return set, nil
}

func (c *server) ptUpdate(w http.ResponseWriter, r *http.Request) {
	d, p, scope, ok := c.ptEntry(w, r, db.RouteUpdate)
	if !ok {
		return
	}
	ctx := r.Context()
	binding, todoID := r.PathValue("binding"), r.PathValue("todo_id")
	var in ptUpdateBody
	if e := decodeStrict(r, w, &in); e != nil {
		ptAttemptRefused(w, db.OpKey(p.BindingID, in.OpID), "", e)
		return
	}
	opKey := db.OpKey(p.BindingID, in.OpID)
	set, e := parseSet(in.Set)
	switch {
	case e != nil:
		ptAttemptRefused(w, opKey, "", e)
		return
	case !db.ValidOpID(in.OpID):
		ptAttemptRefused(w, opKey, "", ptErr(http.StatusBadRequest, "invalid_op_id", "attempt", false))
		return
	case !db.ValidSourceKey(in.SourceKey) || !db.ValidInstanceRef(in.InstanceID) || in.BaseVersion < 1:
		ptAttemptRefused(w, opKey, "", ptErr(http.StatusBadRequest, "invalid_body", "attempt", false))
		return
	}
	upd := db.ProjectTodoUpdate{Principal: p, PathBinding: binding, Manager: c.h.ManagerID(), OpID: in.OpID, Generation: in.Generation,
		TodoID: todoID, SourceKey: in.SourceKey, InstanceID: in.InstanceID, BaseVersion: in.BaseVersion, Set: set}
	identityOf := func(sd string) string { return db.UpdateIdentity(p.BindingID, sd, upd) }
	dec, same, identity, attempt, err := d.ProjectTodoPrequery(ctx, p, binding, c.h.ManagerID(), db.RouteUpdate, in.OpID, identityOf)
	if err != nil {
		ptAttemptRefused(w, opKey, "", ptErr(http.StatusServiceUnavailable, "store_unavailable", "attempt", true))
		return
	}
	if attempt != nil {
		ptAttemptRefused(w, opKey, identity, attempt)
		return
	}
	c.h.Writer().Lock()
	unlocked := false
	unlock := func() {
		if !unlocked {
			unlocked = true
			c.h.Writer().Unlock()
		}
	}
	defer unlock()
	if dec == "same" {
		c.ptReplyTerminal(ctx, w, d, p, binding, db.RouteUpdate, same)
		return
	}
	reject := func(outcome string) db.ProjectTodoOp {
		return db.ProjectTodoOp{BindingID: p.BindingID, OpID: in.OpID, ScopeID: scope.ID, Identity: identity, Type: "update",
			SourceKey: in.SourceKey, Outcome: outcome, Result: map[string]any{"code": outcome}}
	}
	adjudicate := func(rej db.ProjectTodoOp) {
		c.ptAdjudicate(ctx, w, d, db.AdjudicateInput{Principal: p, PathBinding: binding, Manager: c.h.ManagerID(), Route: db.RouteUpdate,
			TodoID: todoID, InstanceID: in.InstanceID, Generation: in.Generation, Snap: c.snap(ctx, todoID), Reject: rej})
	}
	// Mainline prechecks with the writer held (todo_plan.go editTodoChecked): a completion the mainline's close guards
	// would hold, or one they would have work to do for, is a deterministic refusal. The adjudication rechecks that the
	// key maps to this to-do before writing it, so nothing is decided from another to-do's state.
	cur, present := c.h.Row(todoID)
	done := set.Status != nil && *set.Status == "done"
	var guard error
	if present && done && cur.DoneAt == nil {
		guard = c.h.CompletionBlocked(ctx, todoID)
	}
	if guard != nil {
		adjudicate(reject("blocked_by_policy"))
		return
	}
	upd.Snap = c.snap(ctx, todoID)
	edit := db.TodoEdit{Title: set.Title, Notes: set.Notes}
	if done {
		reason := "project_todo:" + p.BindingID // the integration's completion, never the owner's own
		edit.DoneReason = &reason
		edit.CloseGuard = func() error { return guard } // decided before the transaction, never from live memory in it
	}
	if set.NotesClear {
		empty := ""
		edit.Notes = &empty
	}
	if set.Status != nil {
		edit.Done = &done
	}
	var res db.ProjectTodoUpdateResult
	for try := 0; ; try++ {
		res, err = d.UpdateProjectTodo(ctx, upd, edit, time.Now().UTC())
		if err != nil || !res.Moved || try == 1 {
			break
		}
		upd.Snap = c.snap(ctx, todoID)
	}
	switch {
	case err != nil:
		c.h.Logf("project todo: update %s: %v", opKey, err)
		ptAttemptRefused(w, opKey, identity, ptErr(http.StatusServiceUnavailable, "commit_unknown", "attempt", true))
		go c.recoverOp(context.WithoutCancel(ctx), d, opKey) // waits for the writer; projects it if the commit did land
		return
	case res.Attempt != nil:
		ptAttemptRefused(w, opKey, identity, res.Attempt)
		return
	case res.Same != nil:
		c.ptReplyTerminal(ctx, w, d, p, binding, db.RouteUpdate, res.Same)
		return
	case res.Moved:
		ptAttemptRefused(w, opKey, identity, ptErr(http.StatusServiceUnavailable, "snapshot_moved", "attempt", true))
		return
	case res.Target != nil:
		ptAttemptRefused(w, opKey, identity, res.Target)
		return
	case res.Reject != nil:
		adjudicate(*res.Reject)
		return
	}
	// 9 projection, still holding the writer
	after, applied := c.h.SetRow(todoID, *res.Row)
	if applied {
		c.register(ctx, d, opKey, "projected")
	}
	c.ptReplyTerminal(ctx, w, d, p, binding, db.RouteUpdate, res.Op)
	unlock()
	if applied {
		c.ptScheduleRefresh(ctx, d, opKey)
	}
	if applied {
		marks := runEffects(ctx, effectsLimit, after)
		if res.Completed { // only what was observed done is fulfilled; the async outcome record stays manual
			c.ptMarkFollowups(ctx, d, opKey, marks)
		}
	}
}

// ptAdjudicate writes a deterministic refusal (holding the writer) and answers it.
func (c *server) ptAdjudicate(ctx context.Context, w http.ResponseWriter, d *db.DB, in db.AdjudicateInput) {
	decided, same, attempt, target, err := d.AdjudicateOp(ctx, in)
	key := db.OpKey(in.Principal.BindingID, in.Reject.OpID)
	switch {
	case err != nil:
		ptAttemptRefused(w, key, in.Reject.Identity, ptErr(http.StatusServiceUnavailable, "commit_unknown", "attempt", true))
	case attempt != nil:
		ptAttemptRefused(w, key, in.Reject.Identity, attempt)
	case target != nil: // the key does not (or no longer) support the refusal: no terminal, nothing of the target said
		ptAttemptRefused(w, key, in.Reject.Identity, target)
	case same != nil:
		c.ptReplyTerminal(ctx, w, d, in.Principal, in.PathBinding, db.RouteUpdate, same)
	default:
		c.ptReplyTerminal(ctx, w, d, in.Principal, in.PathBinding, db.RouteUpdate, decided)
	}
}

// ptMarkFollowups records what each completion follow-up came to: fulfilled only once it ran; one only started
// asynchronously, or not reported, is manual (started is not completed).
func (c *server) ptMarkFollowups(ctx context.Context, d *db.DB, opKey string, marks map[string]string) {
	for _, f := range db.CompletionFollowups {
		state := marks[f.Kind]
		if state != "fulfilled" {
			state = "manual"
		}
		if err := settle(ctx, func(ctx context.Context) error { return d.SetFollowup(ctx, opKey, f.Kind, state, "project_todo") }); err != nil {
			c.h.Logf("project todo: followup %s %s: %v", opKey, f.Kind, err)
		}
	}
}

// --- get ---

func (c *server) ptGet(w http.ResponseWriter, r *http.Request) {
	d, p, _, ok := c.ptEntry(w, r, db.RouteGet)
	if !ok {
		return
	}
	ctx := r.Context()
	c.h.Writer().Lock()
	defer c.h.Writer().Unlock()
	rv, err := c.ptRV(ctx, d, db.RVInput{Principal: p, PathBinding: r.PathValue("binding"), Manager: c.h.ManagerID(), Route: db.RouteGet,
		TodoID: r.PathValue("todo_id")})
	switch {
	case err != nil:
		writePTError(w, ptErr(http.StatusServiceUnavailable, "store_unavailable", "route", true))
	case rv.RouteErr != nil:
		writePTError(w, rv.RouteErr)
	case rv.TargetErr != nil:
		writePTError(w, rv.TargetErr)
	case rv.Moved:
		writePTError(w, ptErr(http.StatusServiceUnavailable, "snapshot_moved", "attempt", true))
	default:
		f := rv.Fields
		apierr.WriteJSON(w, map[string]any{"todo_id": rv.Mapping.TodoID, "instance_id": rv.Mapping.InstanceID, "source_key": rv.Mapping.SourceKey,
			"version": f.Revision, "title": f.Title, "notes": f.Notes, "status": f.Status, "failure_cause": nilIfEmpty(f.FailureCause)})
	}
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// --- operation query ---

func (c *server) ptOp(w http.ResponseWriter, r *http.Request) {
	d, p, _, ok := c.ptEntry(w, r, db.RouteOp)
	if !ok {
		return
	}
	opID, identity := r.PathValue("op_id"), r.URL.Query().Get("identity")
	if !db.ValidOpID(opID) || !db.ValidHex64(identity) {
		writePTError(w, ptErr(http.StatusBadRequest, "invalid_query", "attempt", false))
		return
	}
	q, err := d.QueryProjectTodoOp(r.Context(), p, r.PathValue("binding"), c.h.ManagerID(), opID, identity)
	switch {
	case err != nil:
		writePTError(w, ptErr(http.StatusServiceUnavailable, "store_unavailable", "route", true))
		return
	case q.RouteErr != nil:
		writePTError(w, q.RouteErr)
		return
	}
	if q.Op != nil && db.SuccessOutcome(q.Op.Outcome) { // a success the query confirms is projected in this process now
		c.recoverOp(r.Context(), d, db.OpKey(p.BindingID, opID))
	}
	out := map[string]any{"query_key": map[string]any{"binding_id": p.BindingID, "op_id": opID}, "queried_identity": identity, "outcome": q.Outcome}
	if q.Op != nil {
		out["result"] = q.Op.Result
	}
	if q.StopProof != nil {
		out["stop_proof"] = q.StopProof
	}
	apierr.WriteJSON(w, out)
}

// --- list and preview ---

// ptMembers is the read of the list and the preview: holding the writer, the memory snapshots of the scope's to-dos,
// then one locking read bound to them; a member whose snapshot is not its row retries once, then 503 snapshot_moved; a
// verdict that cannot be told fails the whole list (no partial or mixed list).
func (c *server) ptMembers(w http.ResponseWriter, r *http.Request, route string) ([]db.PreviewMember, bool) {
	d, p, _, ok := c.ptEntry(w, r, route)
	if !ok {
		return nil, false
	}
	ctx := r.Context()
	c.h.Writer().Lock()
	defer c.h.Writer().Unlock()
	var res db.MembersResult
	for try := 0; ; try++ {
		ids, err := d.ScopeTodoIDs(ctx, p.CredentialID)
		if err != nil {
			writePTError(w, ptErr(http.StatusServiceUnavailable, "store_unavailable", "route", true))
			return nil, false
		}
		snaps, untold, err := c.snaps(ctx, ids)
		if err != nil || untold {
			writePTError(w, ptErr(http.StatusServiceUnavailable, "visibility_unknown", "route", true))
			return nil, false
		}
		if res, err = d.ScopeMembers(ctx, p, r.PathValue("binding"), c.h.ManagerID(), route, snaps); err != nil {
			writePTError(w, ptErr(http.StatusServiceUnavailable, "store_unavailable", "route", true))
			return nil, false
		}
		if !res.Moved || try == 1 {
			break
		}
	}
	switch {
	case res.Refused != nil:
		writePTError(w, res.Refused)
		return nil, false
	case res.Moved:
		writePTError(w, ptErr(http.StatusServiceUnavailable, "snapshot_moved", "route", true))
		return nil, false
	}
	if open, err := d.ProjectTodoProjectionsOpen(ctx, res.Scope.ID); err != nil || open > 0 {
		writePTError(w, ptErr(http.StatusServiceUnavailable, "projection_pending", "route", true))
		return nil, false
	}
	return res.Members, true
}

func (c *server) ptList(w http.ResponseWriter, r *http.Request) {
	members, ok := c.ptMembers(w, r, db.RouteList)
	if !ok {
		return
	}
	apierr.WriteJSON(w, map[string]any{"members": members, "count": len(members),
		"visible_digest": db.PreviewDigest(members), "as_of": time.Now().UTC(), "complete": true})
}

func (c *server) ptPreview(w http.ResponseWriter, r *http.Request) {
	members, ok := c.ptMembers(w, r, db.RoutePreview)
	if !ok {
		return
	}
	if len(members) > maxProjectTodoMembers {
		writePTError(w, ptErr(http.StatusRequestEntityTooLarge, "too_large", "route", false))
		return
	}
	body := map[string]any{"members": members, "count": len(members),
		"snapshot_digest": db.PreviewDigest(members), "as_of": time.Now().UTC(), "complete": true}
	raw, err := json.Marshal(body)
	if err != nil || len(raw) > maxProjectTodoSnapshot {
		writePTError(w, ptErr(http.StatusRequestEntityTooLarge, "too_large", "route", false))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

// projectTodoAuthorize is the manager's verdict on a ptc_ token hash the hub presents: only a live credential of a
// scope this manager owns opens; the hub then rebuilds the relay headers from exactly these fields. Authorize answers
// the hub's question whose ptc_ token hash is: the manager's verdict.
func Authorize(h Host) func(context.Context, assistantwire.ProjectTodoAuthorize) (assistantwire.ProjectTodoAuthorized, error) {
	return (&server{h: h}).projectTodoAuthorize
}

func (c *server) projectTodoAuthorize(ctx context.Context, q assistantwire.ProjectTodoAuthorize) (assistantwire.ProjectTodoAuthorized, error) {
	d, ok := c.store()
	if !ok || !db.ValidHex64(q.Hash) {
		return assistantwire.ProjectTodoAuthorized{}, nil
	}
	p, ok, err := d.LookupProjectTodoCredential(ctx, q.Hash, c.h.ManagerID())
	if err != nil || !ok {
		return assistantwire.ProjectTodoAuthorized{}, err
	}
	return assistantwire.ProjectTodoAuthorized{OK: true, CredentialID: assistantwire.ProjectTodoCredentialID(p.CredentialID), Generation: p.Generation, Role: assistantwire.ProjectTodoCredentialRole(p.Role), BindingID: assistantwire.ProjectTodoBindingID(p.BindingID)}, nil
}

// --- projection recovery ---

// projectTodoRecover runs once after the to-dos are loaded: every follow-up pending from before this start becomes
// manual (it cannot be told executed or not), then every projection not yet refresh_scheduled is completed.
// Recover runs once after the to-dos are loaded (see projectTodoRecover below).
func Recover(ctx context.Context, h Host) { (&server{h: h}).projectTodoRecover(ctx) }

func (c *server) projectTodoRecover(ctx context.Context) {
	d, ok := c.store()
	if !ok {
		return
	}
	if why := ensureNotesKey(d, c.h.ManagerID()); why != "" {
		c.h.Logf("project todo: no notes HMAC key (%s): verify, enable and exports refuse until %s is a valid 0600 file", why, notesKeyPath(c.h.ManagerID()))
	}
	if n, err := d.ManualPendingFollowups(ctx); err != nil {
		c.h.Logf("project todo: followups at start: %v", err)
	} else if n > 0 {
		c.h.Logf("project todo: %d follow-up(s) from before the start marked manual", n)
	}
	rows, err := d.PendingProjections(ctx)
	if err != nil {
		c.h.Logf("project todo: projections at start: %v", err)
		return
	}
	for _, p := range rows {
		c.applyProjection(ctx, d, p.OpKey)
	}
}

// applyProjection is the projection at start: nothing of the original write's after-effects is redone (its follow-ups
// were made manual first).
func (c *server) applyProjection(ctx context.Context, d *db.DB, opKey string) {
	c.project(ctx, d, opKey, false)
}

// recoverOp is the in-process recovery of one operation key (a commit_unknown that did commit, or a success the
// operation query confirmed): its projection is completed, and the after-write effects are run once if its follow-ups
// are still pending in this process (none was made manual: this process never ran them). Idempotent: a projection
// already scheduled, or an operation with no registry row (never committed), is left alone.
func (c *server) recoverOp(ctx context.Context, d *db.DB, opKey string) {
	c.project(ctx, d, opKey, true)
}

// project: writer → the row and registry → memory takes the committed row → projected (or retired_before_publish) →
// release → (redo after-effects) → todosChanged → refresh_scheduled.
func (c *server) project(ctx context.Context, d *db.DB, opKey string, redo bool) {
	c.h.Writer().Lock()
	var row *db.TodoRow
	var reg db.ProjectionRow
	err := settle(ctx, func(ctx context.Context) (err error) { row, reg, err = d.ReadProjection(ctx, opKey); return err })
	if err != nil || reg.State != "pending" && reg.State != "projected" {
		c.h.Writer().Unlock()
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			c.h.Logf("project todo: projection %s: %v", opKey, err)
		}
		return
	}
	next := "projected"
	var after func(context.Context) map[string]string
	switch {
	case reg.State == "projected":
	case row == nil:
		next = "retired_before_publish"
	default:
		if _, present := c.h.Row(row.ID); present {
			after, _ = c.h.SetRow(row.ID, *row)
		} else {
			c.h.AddRow(context.WithoutCancel(ctx), *row)
		}
	}
	if reg.State == "pending" {
		c.register(ctx, d, opKey, next)
	}
	c.h.Writer().Unlock()
	if redo && after != nil {
		var states []string
		err := settle(ctx, func(ctx context.Context) (err error) { states, err = d.FollowupStates(ctx, opKey); return err })
		if err == nil && !slices.Contains(states, "manual") && !slices.Contains(states, "fulfilled") {
			marks := runEffects(ctx, effectsLimit, after)
			if len(states) > 0 {
				c.ptMarkFollowups(ctx, d, opKey, marks)
			}
		}
	}
	if next == "projected" {
		c.ptScheduleRefresh(ctx, d, opKey)
	}
}

// writeJSONStatus writes v as JSON with status.
func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
