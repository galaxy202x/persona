package lifecycleapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/closeguard"
	"github.com/nwverse/persona/server/internal/assistant/todo/closeguard/closeguardadapt"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const maxCancelBodyBytes = 16 << 10

// WithOwnerOutsideWithdraw marks ctx so an owner HTTP close atomically coordinates pending outside-decision withdrawal
// inside the guarded edit boundary rather than withdrawing before CAS/close-guard validation.
type ownerOutsideWithdrawKey struct{}

func WithOwnerOutsideWithdraw(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerOutsideWithdrawKey{}, true)
}

// HasOwnerOutsideWithdraw reports whether ctx carries WithOwnerOutsideWithdraw.
func HasOwnerOutsideWithdraw(ctx context.Context) bool {
	v, _ := ctx.Value(ownerOutsideWithdrawKey{}).(bool)
	return v
}

// OwnerReadCloseCtx attaches WithOwnerOutsideWithdraw for owner HTTP reads so close_guard
// matches PATCH {done: true}'s role-scoped outside-decision withdrawal semantics.
func OwnerReadCloseCtx(ctx context.Context, r *http.Request) context.Context {
	if requestrole.Full(r) {
		return WithOwnerOutsideWithdraw(ctx)
	}
	return ctx
}

// DecisionMatchesFinding reports whether any active decision in rows answers a NeedsUser finding ask.
func DecisionMatchesFinding(rows []db.TodoDecisionRow, next, headline, reason string, askedAt time.Time, byDefault bool) bool {
	return slices.ContainsFunc(rows, func(d db.TodoDecisionRow) bool {
		return (d.Question == next || headline == next && d.Question == reason) &&
			!d.CreatedAt.Before(askedAt.Truncate(time.Microsecond)) &&
			(d.Source == db.DecisionManual || byDefault && d.Source == db.DecisionAgent)
	})
}

// DropDecisionRecorded reports whether any active decision in rows authorizes dropping findingID.
func DropDecisionRecorded(rows []db.TodoDecisionRow, dropID, findingID string, reportedAt time.Time) bool {
	return slices.ContainsFunc(rows, func(d db.TodoDecisionRow) bool {
		return taskapp.OwnerFindingDrop(d, dropID, findingID, reportedAt)
	})
}

// DecodeInvestigationFindings validates the finding count and decodes each reported finding in order.
func DecodeInvestigationFindings(in []json.RawMessage, max int, add func(id, summary, next, source string)) error {
	if len(in) > max {
		return fmt.Errorf("report at most %d investigation findings", max)
	}
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		id, summary, next, source, err := taskapp.DecodeReportedFinding(raw, seen)
		if err != nil {
			return err
		}
		add(id, summary, next, source)
	}
	return nil
}

// ValidateFindingDropScope verifies that every dropped finding ID is valid, distinct, and present in the current report.
func ValidateFindingDropScope(scope []string, hasCurrent func(string) bool) error {
	if !taskapp.ValidFindingDropIDs(scope) {
		return errors.New("drops_findings requires at most 30 distinct valid finding IDs across the options")
	}
	for _, id := range scope {
		if !hasCurrent(id) {
			return fmt.Errorf("drops_findings: %q is missing or changed in the current investigation report", id)
		}
	}
	return nil
}

// ValidateReviewedFindings enforces single wait_target and stale-report explicit-disposition rules.
func ValidateReviewedFindings(wasStale bool, waitIDs, missing []string) error {
	if len(waitIDs) > 1 {
		return fmt.Errorf("at most one investigation finding may use wait_target at a time (got %s); give follow_up_todo_id, done_evidence, owner_drop_decision_id, or needs_user_todo_id for the others",
			strings.Join(waitIDs, ", "))
	}
	if wasStale && len(missing) > 0 {
		return fmt.Errorf("stale investigation findings require fresh verification via rework or an explicit disposition "+
			"(follow_up_todo_id, done_evidence, owner_drop_decision_id, needs_user_todo_id, or wait_target) for every finding: missing %s",
			strings.Join(missing, ", "))
	}
	return nil
}

// AgentReconnectWaitOpen reports whether a recently reconnected machine is still within its orphan grace window.
func AgentReconnectWaitOpen(connected, orphanObserved, now time.Time, wait time.Duration, hasOrphan bool) bool {
	if connected.IsZero() {
		return false
	}
	return now.Sub(connected) < wait || hasOrphan && (orphanObserved.IsZero() || connected.After(orphanObserved))
}

// InvestigationTransitionError formats the localized investigation review or open-findings guard error.
func InvestigationTransitionError(supervisor any, reviewRequired bool, missing []string) error {
	if reviewRequired {
		if supervisor != nil {
			return i18n.ErrEnglish("assistant-tasks.investigation_review_required_by_supervisor", i18n.Args{"supervisor": supervisor})
		}
		return i18n.ErrEnglish("assistant-tasks.investigation_review_required")
	}
	findings := strings.Join(missing, ", ")
	if supervisor != nil {
		return i18n.ErrEnglish("assistant-tasks.investigation_findings_open_by_supervisor", i18n.Args{"supervisor": supervisor, "findings": findings})
	}
	return i18n.ErrEnglish("assistant-tasks.investigation_findings_open", i18n.Args{"findings": findings})
}

// InvestigationReviewWake formats the dedupe key and detail for a supervisor review-blocked handoff wake.
func InvestigationReviewWake(round int, version, confirmed uint64, stale bool, verdict string) (stateKey, detail string) {
	stateKey = fmt.Sprintf("r%d|v%d|c%d|stale=%t", round, version, confirmed, stale)
	state := "unconfirmed"
	if stale {
		state = "stale"
	}
	detail = fmt.Sprintf(
		"Owner tried to accept or close this task, but closure was blocked because investigation findings (version %d, confirmed %d, %s) require supervisor review. Inspect the task and call task_review(verdict=%q, findings_review=...) to confirm or dispose of every finding so the owner can proceed.",
		version, confirmed, state, verdict,
	)
	return stateKey, detail
}

// CheckInvestigationWakeCooldown returns the next wake sequence and whether the wake should be suppressed by cooldown.
func CheckInvestigationWakeCooldown(prevKey string, prevAt time.Time, prevSeq uint64, hasPrev bool, stateKey string, now time.Time, cooldown time.Duration) (uint64, bool) {
	if !hasPrev || prevKey != stateKey {
		return 1, false
	}
	if now.Sub(prevAt) < cooldown {
		return 0, true
	}
	return prevSeq + 1, false
}

type silentGuardKey struct{}

// WithSilentGuard marks ctx so guard checks skip cosmetic supervisor-name lookups
// when only the machine-readable guard code is needed.
func WithSilentGuard(ctx context.Context) context.Context {
	return context.WithValue(ctx, silentGuardKey{}, true)
}

// IsSilentGuard reports whether ctx carries WithSilentGuard.
func IsSilentGuard(ctx context.Context) bool {
	v, _ := ctx.Value(silentGuardKey{}).(bool)
	return v
}

type decisionSnapshotKey struct{}

type decisionSnapshot struct {
	rows map[string][]db.TodoDecisionRow
	err  error
}

// WithDecisionSnapshot attaches a pre-fetched map (or error) of live decisions per todo ID.
func WithDecisionSnapshot(ctx context.Context, rows map[string][]db.TodoDecisionRow, err error) context.Context {
	return context.WithValue(ctx, decisionSnapshotKey{}, decisionSnapshot{rows: rows, err: err})
}

// DecisionSnapshot returns the pre-fetched live decisions (or batch error) for todoID if present on ctx.
func DecisionSnapshot(ctx context.Context, todoID string) ([]db.TodoDecisionRow, error, bool) {
	snap, ok := ctx.Value(decisionSnapshotKey{}).(decisionSnapshot)
	if !ok {
		return nil, nil, false
	}
	if snap.err != nil {
		return nil, snap.err, true
	}
	rows, found := snap.rows[todoID]
	return rows, nil, found
}

type todoDecisionBatchLister interface {
	ListTodoDecisionsByTodos(ctx context.Context, todoIDs []string) (map[string][]db.TodoDecisionRow, error)
}

// BatchListDecisions loads non-superseded decisions for every id in ids in one DB query when supported,
// falling back to per-todo ListTodoDecisions for stores without batch support.
func BatchListDecisions(ctx context.Context, store interface {
	ListTodoDecisions(ctx context.Context, todoID string, all bool) ([]db.TodoDecisionRow, error)
}, ids []string) (map[string][]db.TodoDecisionRow, error) {
	if len(ids) == 0 || store == nil {
		return nil, nil
	}
	if batch, ok := store.(todoDecisionBatchLister); ok {
		return batch.ListTodoDecisionsByTodos(ctx, ids)
	}
	out := make(map[string][]db.TodoDecisionRow, len(ids))
	for _, id := range ids {
		rows, err := store.ListTodoDecisions(ctx, id, false)
		if err != nil {
			return nil, err
		}
		out[id] = rows
	}
	return out, nil
}

// PrefetchDecisions loads non-superseded decisions for ids, observes them on ctx when observe != nil,
// rejects cache on error when reject != nil, and attaches the snapshot to ctx.
func PrefetchDecisions(
	ctx context.Context,
	store interface {
		ListTodoDecisions(ctx context.Context, todoID string, all bool) ([]db.TodoDecisionRow, error)
	},
	ids []string,
	observe func(context.Context, map[string][]db.TodoDecisionRow, func(context.Context) map[string][]db.TodoDecisionRow),
	reject func(context.Context),
) context.Context {
	ctx = WithSilentGuard(ctx)
	if len(ids) == 0 || store == nil {
		return ctx
	}
	rows, err := BatchListDecisions(ctx, store, ids)
	if err != nil {
		if reject != nil {
			reject(ctx)
		}
		return WithDecisionSnapshot(ctx, nil, err)
	}
	if observe != nil {
		observe(ctx, rows, func(ctx context.Context) map[string][]db.TodoDecisionRow {
			cur, err := BatchListDecisions(ctx, store, ids)
			if err != nil {
				return nil
			}
			return cur
		})
	}
	return WithDecisionSnapshot(ctx, rows, nil)
}

// UniqueNonEmpty appends non-empty deduplicated strings from add into dst using seen.
func UniqueNonEmpty(seen map[string]bool, dst []string, values ...string) []string {
	for _, id := range values {
		if id != "" && !seen[id] {
			seen[id] = true
			dst = append(dst, id)
		}
	}
	return dst
}

// LiveDecisions resolves live decisions from ctx's pre-fetched snapshot or falls back to store.
func LiveDecisions(ctx context.Context, store interface {
	ListTodoDecisions(ctx context.Context, todoID string, all bool) ([]db.TodoDecisionRow, error)
}, todoID string, noStoreErr error) ([]db.TodoDecisionRow, error) {
	if rows, err, ok := DecisionSnapshot(ctx, todoID); ok {
		return rows, err
	}
	if store == nil {
		return nil, noStoreErr
	}
	return store.ListTodoDecisions(ctx, todoID, false)
}

// CheckPreWithdrawCAS rejects known-stale expected_version values before committing an outside-decision withdrawal.
// In DB mode, because state_revision is strictly monotonic, expected < current is guaranteed stale while expected > current
// defers to the authoritative Postgres FOR UPDATE check (with rollback protection on conflict).
func CheckPreWithdrawCAS(hasDB bool, expectedVersion *int64, currentRevision int64) error {
	if !hasDB {
		return db.CheckExpectedVersion(expectedVersion, currentRevision)
	}
	if expectedVersion != nil && *expectedVersion < currentRevision {
		return db.NewTodoVersionConflict(*expectedVersion, currentRevision)
	}
	return nil
}

// SubtractBoardCounts returns the per-section delta a - b for a to-do write reply.
func SubtractBoardCounts(a, b assistantwire.TodoBoardCounts) assistantwire.TodoBoardCounts {
	return assistantwire.TodoBoardCounts{
		NeedsYou: a.NeedsYou - b.NeedsYou, CanWait: a.CanWait - b.CanWait,
		InProgress: a.InProgress - b.InProgress, PendingReview: a.PendingReview - b.PendingReview,
		Waiting: a.Waiting - b.Waiting, Todo: a.Todo - b.Todo, Someday: a.Someday - b.Someday,
		Done: a.Done - b.Done, Cancelled: a.Cancelled - b.Cancelled, OpenTotal: a.OpenTotal - b.OpenTotal,
	}
}

// AnswerMark writes a standard mark response ({"todo": t}) or maps common mark errors (404/409/500).
func AnswerMark(w http.ResponseWriter, t any, err error) {
	switch {
	case errors.Is(err, db.ErrTodoNotFound):
		apierr.WriteCode(w, http.StatusNotFound, "todo_not_found", errors.New("todo not found"))
	case errors.Is(err, db.ErrTodoCompleted):
		apierr.WriteCode(w, http.StatusConflict, "todo_closed", i18n.Err("assistant-todos.someday_closed"))
	case err != nil:
		apierr.Write(w, http.StatusInternalServerError, err)
	default:
		apierr.WriteJSON(w, map[string]any{"todo": t})
	}
}

// ParseSomedayUntil decodes and validates the optional RFC 3339 "until" field for PUT /api/v1/todos/{id}/someday.
func ParseSomedayUntil(w http.ResponseWriter, r *http.Request) (time.Time, bool) {
	var in struct {
		Until *time.Time `json:"until"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
		apierr.Write(w, http.StatusBadRequest, err)
		return time.Time{}, false
	}
	until := db.SomedayNoDate
	if in.Until != nil {
		until = in.Until.UTC()
		if !until.After(time.Now()) || until.After(db.SomedayNoDate) {
			apierr.WriteCode(w, http.StatusBadRequest, "someday_until", i18n.Err("assistant-todos.someday_until"))
			return time.Time{}, false
		}
	}
	return until, true
}

// ServeDelete handles DELETE /api/v1/todos/{id} and DELETE /api/v1/tasks/{id}.
func ServeDelete(
	readable func(context.Context, http.ResponseWriter) bool,
	deleteAndReply func(context.Context, http.ResponseWriter, *http.Request, string) error,
	isStoreErr func(error) bool,
	isOutsidePending func(error) bool,
	notifyBlocked func(context.Context, string, error),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		if !readable(r.Context(), w) {
			return
		}
		id := r.PathValue("id")
		err := deleteAndReply(r.Context(), w, r, id)
		if err == nil {
			return
		}
		switch {
		case errors.Is(err, db.ErrTodoNotFound):
			routes.WriteTaskItemNotFound(w, r)
		case isStoreErr(err):
			apierr.WriteCode(w, http.StatusServiceUnavailable, "store_unavailable", err)
		case isOutsidePending(err):
			notifyBlocked(r.Context(), id, err)
			apierr.WriteCode(w, http.StatusConflict, "outside_decision_pending", err)
		case errors.Is(err, db.ErrCatchupInProgress):
			apierr.WriteCode(w, http.StatusConflict, "catchup_in_progress", i18n.Err("assistant-todos.catchup_in_progress"))
		default:
			apierr.Write(w, http.StatusInternalServerError, err)
		}
	}
}

// WritePatchError maps PATCH /api/v1/{todos,tasks}/{id} errors to HTTP responses.
func WritePatchError(
	w http.ResponseWriter,
	r *http.Request,
	err error,
	isStoreErr, isOutsidePending, isCloseHold, isPieceErr func(error) bool,
	notifyBlocked func(),
	sanitizePiece func() (error, bool),
) {
	if WriteEditCommonError(w, r, err) {
		return
	}
	switch {
	case isStoreErr(err):
		apierr.WriteCode(w, http.StatusServiceUnavailable, "store_unavailable", err)
	case isOutsidePending(err):
		if notifyBlocked != nil {
			notifyBlocked()
		}
		apierr.WriteCode(w, http.StatusConflict, "outside_decision_pending", err)
	case isCloseHold(err):
		apierr.WriteCode(w, http.StatusConflict, "todo_close_active", i18n.Err("assistant-todos.close_not_confirmed"))
	case isPieceErr(err):
		if sanitizePiece != nil {
			sanitized, handled := sanitizePiece()
			if handled {
				return
			}
			if sanitized != nil {
				err = sanitized
			}
		}
		apierr.Write(w, http.StatusBadRequest, err)
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}

// WorkerSessionFinishedForAutoSeen reports whether a linked worker session is quiet enough for auto-seen.
func WorkerSessionFinishedForAutoSeen(c proto.Session) bool {
	if c.Assistant {
		return false
	}
	if c.Status == proto.StatusWorking || c.Status == proto.StatusBlocked || c.Status == proto.StatusOffline {
		return false
	}
	if c.State == proto.StateWorking || c.State == proto.StateNeedsYou {
		return false
	}
	return !c.BackgroundWorking
}

// ServeSeen handles PUT/DELETE /api/v1/todos/{id}/seen and /api/v1/tasks/{id}/seen.
func ServeSeen(
	readable func(context.Context, http.ResponseWriter) bool,
	seeAndReply func(context.Context, http.ResponseWriter, *http.Request, string) error,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		if !readable(r.Context(), w) {
			return
		}
		err := seeAndReply(r.Context(), w, r, r.PathValue("id"))
		if errors.Is(err, db.ErrTodoNotFound) {
			routes.WriteTaskItemNotFound(w, r)
			return
		}
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
		}
	}
}

// ServeLinkSpace handles PUT /api/v1/todos/{id}/spaces/{mid}/{space...} and its /tasks alias.
func ServeLinkSpace(
	writer func(*http.Request) bool,
	readable func(context.Context, http.ResponseWriter) bool,
	lookup func(string) (done bool, ok bool),
	spaceRefused func(context.Context, string, string, string) bool,
	link func(context.Context, string, string, string) (int, error),
	writeErr func(http.ResponseWriter, error),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !writer(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		if !readable(r.Context(), w) {
			return
		}
		todoID, mid, space := r.PathValue("id"), r.PathValue("mid"), r.PathValue("space")
		if space == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("space is required"))
			return
		}
		done, ok := lookup(todoID)
		if !ok {
			apierr.Write(w, http.StatusNotFound, errors.New("todo not found"))
			return
		}
		if done {
			apierr.Write(w, http.StatusConflict, errors.New("todo is already completed"))
			return
		}
		if r.Header.Get(assistantwire.RoleHeader) == "extension" && spaceRefused(r.Context(), todoID, mid, space) {
			apierr.Write(w, http.StatusNotFound, errors.New("space not found"))
			return
		}
		linkedCount, err := link(r.Context(), todoID, mid, space)
		if err != nil {
			writeErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "linked": linkedCount})
	}
}

// ServeUnlinkSpace handles DELETE /api/v1/todos/{id}/spaces/{mid}/{space...} and its /tasks alias.
func ServeUnlinkSpace(
	writer func(*http.Request) bool,
	readable func(context.Context, http.ResponseWriter) bool,
	exists func(string) bool,
	unlink func(context.Context, string, string, string) error,
	writeErr func(http.ResponseWriter, error),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !writer(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		if !readable(r.Context(), w) {
			return
		}
		todoID := r.PathValue("id")
		if !exists(todoID) {
			apierr.Write(w, http.StatusNotFound, errors.New("todo not found"))
			return
		}
		if err := unlink(r.Context(), todoID, r.PathValue("mid"), r.PathValue("space")); err != nil {
			writeErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true})
	}
}

// ActionDecisionRequest builds the owner-facing OutsideDecisionRequest for a typed priority action.
func ActionDecisionRequest(lang i18n.Lang, target, priority string, expectedVersion int64) assistantwire.OutsideDecisionRequest {
	approve := i18n.T(lang, "assistant-todos.action_approve")
	decline := i18n.T(lang, "assistant-todos.action_decline")
	noDefault, reversible := false, true
	return assistantwire.OutsideDecisionRequest{
		Title:      i18n.T(lang, "assistant-todos.action_priority", i18n.Args{"id": target, "priority": priority}),
		Background: i18n.T(lang, "assistant-todos.action_version", i18n.Args{"version": expectedVersion}),
		WhyOwner:   "priority", Recommend: decline, AllowDefault: &noDefault, Reversible: &reversible,
		CostOfWaiting: i18n.T(lang, "assistant-todos.action_unchanged"),
		Options: []assistantwire.OutsideDecisionOption{
			{ID: "approve", Label: approve, LeadsTo: i18n.T(lang, "assistant-todos.action_apply")},
			{ID: "decline", Label: decline, LeadsTo: i18n.T(lang, "assistant-todos.action_unchanged")},
		},
	}
}

// ParseOutsideActionPayload validates the typed_action JSON envelope fields and returns target, priority, key, version.
func ParseOutsideActionPayload(raw []byte, targetValid func(string) bool) (target, priority, key string, version int64, ok bool) {
	var payload map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	if !utf8.Valid(raw) || decoder.Decode(&payload) != nil {
		return "", "", "", 0, false
	}
	for k := range payload {
		switch k {
		case "target_kind", "target_id", "expected_version", "idempotency_key", "action", "priority", "metadata":
		default:
			return "", "", "", 0, false
		}
	}
	target, _ = payload["target_id"].(string)
	key, _ = payload["idempotency_key"].(string)
	priority, _ = payload["priority"].(string)
	number, _ := payload["expected_version"].(json.Number)
	version, err := number.Int64()
	if payload["target_kind"] != "todo" || !targetValid(target) || payload["action"] != "set_priority" ||
		(priority != db.PriorityHigh && priority != db.PriorityLow && priority != "normal") ||
		key == "" || len(key) > 200 || strings.TrimSpace(key) != key || err != nil || version < 1 {
		return "", "", "", 0, false
	}
	return target, priority, key, version, true
}

// ServeOutsideDecisionCreate decodes an OutsideDecisionRequest and delegates creation + reply/error writing.
func ServeOutsideDecisionCreate(
	run func(*http.Request, assistantwire.OutsideDecisionRequest) (any, error),
	writeInvalid func(http.ResponseWriter),
	writeErr func(http.ResponseWriter, error),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in assistantwire.OutsideDecisionRequest
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		if err != nil || json.Unmarshal(raw, &in) != nil {
			writeInvalid(w)
			return
		}
		reply, err := run(r, in)
		if err != nil {
			writeErr(w, err)
			return
		}
		apierr.WriteJSON(w, reply)
	}
}

// ServeOutsideDecisionByID delegates GET/POST /api/v1/decisions/{id}[/withdraw] requests and writes JSON or error.
func ServeOutsideDecisionByID(
	run func(*http.Request, string) (any, error),
	writeErr func(http.ResponseWriter, error),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		reply, err := run(r, r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		apierr.WriteJSON(w, reply)
	}
}

// MarkAllowed verifies full credentials and readable to-dos before serving a mark endpoint.
func MarkAllowed(w http.ResponseWriter, r *http.Request, ensureLoaded func(context.Context) error, unavailableErr error) bool {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
		return false
	}
	if err := ensureLoaded(r.Context()); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, unavailableErr)
		return false
	}
	return true
}

// ServeMarkRestored handles PUT /api/v1/todos/{id}/restored.
func ServeMarkRestored(allowed func(http.ResponseWriter, *http.Request) bool, restore func(context.Context, string) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !allowed(w, r) {
			return
		}
		t, err := restore(r.Context(), r.PathValue("id"))
		AnswerMark(w, t, err)
	}
}

// ServeMarkSomeday handles PUT and DELETE /api/v1/todos/{id}/someday.
func ServeMarkSomeday(allowed func(http.ResponseWriter, *http.Request) bool, clear bool, set func(context.Context, string, *time.Time) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !allowed(w, r) {
			return
		}
		var until *time.Time
		if !clear {
			u, ok := ParseSomedayUntil(w, r)
			if !ok {
				return
			}
			until = &u
		}
		t, err := set(r.Context(), r.PathValue("id"), until)
		AnswerMark(w, t, err)
	}
}

// Host supplies the narrow to-do lifecycle seam needed by ServeCancel.
type Host interface {
	TodosReadable(ctx context.Context, w http.ResponseWriter) bool
	CancelAndReply(ctx context.Context, w http.ResponseWriter, r *http.Request, id, reason string, expectedVersion *int64) error
}

// CancelStore is the narrow persistence seam satisfied by *db.DB for direct FSM cancellations.
type CancelStore interface {
	CancelTodo(ctx context.Context, id, reason string, expectedVersion *int64, updatedAt time.Time) (*db.TodoRow, error)
}

// CancelGuardedStore is the transactional cancel seam that re-runs guard under the DB row lock with live supervision and decisions.
type CancelGuardedStore interface {
	CancelTodoGuarded(ctx context.Context, id, reason string, expectedVersion *int64, updatedAt time.Time, guard func(ctx context.Context, cur db.TodoRow, sup *db.TodoSupervisionRow, decisions []db.TodoDecisionRow) error) (*db.TodoRow, error)
}

type todoVersionGetter interface {
	GetTodo(ctx context.Context, id string) (*db.TodoRow, error)
}

// CheckCancelCAS validates expectedVersion against the persisted revision whenever expectedVersion is supplied,
// before running cancel close guards or outside-decision withdrawal, so version_conflict is never shadowed
// even when in-memory state lags the database.
func CheckCancelCAS(ctx context.Context, store any, id string, expectedVersion *int64, currentRevision int64) error {
	if expectedVersion == nil {
		return nil
	}
	if getter, ok := store.(todoVersionGetter); ok {
		row, err := getter.GetTodo(ctx, id)
		if err != nil {
			return err
		}
		if row == nil {
			return db.ErrTodoNotFound
		}
		return db.CheckExpectedVersion(expectedVersion, row.StateRevision)
	}
	return db.CheckExpectedVersion(expectedVersion, currentRevision)
}

// ChainReviewTxCheck composes two optional TodoReviewGuard.CheckTx callbacks in order.
func ChainReviewTxCheck(prev, next func(context.Context, db.TodoReviewReads) error) func(context.Context, db.TodoReviewReads) error {
	if prev == nil {
		return next
	}
	if next == nil {
		return prev
	}
	return func(ctx context.Context, reads db.TodoReviewReads) error {
		if err := prev(ctx, reads); err != nil {
			return err
		}
		return next(ctx, reads)
	}
}

// WrapReviewCancelTxCheck reads the locked todo row, live decisions, and supervision inside a ReviewTodo
// transaction and runs check with the in-transaction decision snapshot, locked row, and supervision row.
func WrapReviewCancelTxCheck(id string, check func(context.Context, db.TodoRow, *db.TodoSupervisionRow) error) func(context.Context, db.TodoReviewReads) error {
	return func(ctx context.Context, reads db.TodoReviewReads) error {
		cur, ok, err := reads.TodoRowForReview(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			return db.ErrTodoNotFound
		}
		decisions, err := reads.TodoDecisionsForReview(ctx, id)
		if err != nil {
			return err
		}
		supRow, hasSup, err := reads.TodoSupervisionForReview(ctx, id)
		if err != nil {
			return err
		}
		var sup *db.TodoSupervisionRow
		if hasSup {
			sup = &supRow
		}
		return check(WithDecisionSnapshot(ctx, map[string][]db.TodoDecisionRow{id: decisions}, nil), cur, sup)
	}
}

// ExecuteCancel runs the guarded DB or store-less cancellation transition and returns the committed row.
func ExecuteCancel(ctx context.Context, store any, id, reason string, expectedVersion *int64, now time.Time, readBase func() (db.TodoRow, bool, bool)) (*db.TodoRow, error) {
	return ExecuteCancelGuarded(ctx, store, id, reason, expectedVersion, now, readBase, nil)
}

// WrapCancelDecisionGuard builds the transactional cancel guard callback that skips already-terminal rows
// and binds the locked in-transaction decision list to ctx before running check with the locked row and supervision.
func WrapCancelDecisionGuard(id string, check func(context.Context, db.TodoRow, *db.TodoSupervisionRow) error) func(context.Context, db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow) error {
	return func(ctx context.Context, cur db.TodoRow, sup *db.TodoSupervisionRow, decisions []db.TodoDecisionRow) error {
		if cur.DoneAt != nil && (cur.StartError == "" || cur.DoneBy == db.DoneByCancelled) {
			return nil
		}
		return check(WithDecisionSnapshot(ctx, map[string][]db.TodoDecisionRow{id: decisions}, nil), cur, sup)
	}
}

// ExecuteCancelGuarded runs the guarded DB or store-less cancellation transition, invoking guard under the DB row lock when supported.
func ExecuteCancelGuarded(ctx context.Context, store any, id, reason string, expectedVersion *int64, now time.Time, readBase func() (db.TodoRow, bool, bool), guard func(ctx context.Context, cur db.TodoRow, sup *db.TodoSupervisionRow, decisions []db.TodoDecisionRow) error) (*db.TodoRow, error) {
	if st, ok := store.(CancelGuardedStore); ok {
		return st.CancelTodoGuarded(ctx, id, reason, expectedVersion, now, guard)
	}
	if st, ok := store.(CancelStore); ok {
		return st.CancelTodo(ctx, id, reason, expectedVersion, now)
	}
	row, isConcern, ok := readBase()
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	if err := db.CheckExpectedVersion(expectedVersion, row.StateRevision); err != nil {
		return nil, err
	}
	if isConcern && row.DoneAt == nil {
		return nil, db.ErrConcernUnreported
	}
	row.ProjectCancelled(reason, now)
	return &row, nil
}

// ServeCancel handles POST /api/v1/todos/{id}/cancel and POST /api/v1/tasks/{id}/cancel.
// Full credentials are required; read-only and extension tokens are refused with 403 Forbidden.
func ServeCancel(h Host) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		if !h.TodosReadable(r.Context(), w) {
			return
		}
		var in assistantwire.TodoCancelRequest
		if r.Body != nil {
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCancelBodyBytes)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
		}
		reason := strings.TrimSpace(in.Reason)
		if utf8.RuneCountInString(reason) > db.MaxTodoWaitingOnLen {
			apierr.Write(w, http.StatusBadRequest, assistantwire.ErrTodoCancelReasonTooLong)
			return
		}
		if in.ExpectedVersion != nil && *in.ExpectedVersion < 0 {
			apierr.Write(w, http.StatusBadRequest, db.ErrInvalidExpectedVersion)
			return
		}
		id := r.PathValue("id")
		err := h.CancelAndReply(r.Context(), w, r, id, reason, in.ExpectedVersion)
		if err != nil {
			WriteCancelError(w, r, err)
		}
	}
}

// WriteVersionConflict writes a 409 Conflict JSON body with code "version_conflict" and current_version when err
// unwraps to *db.TodoVersionConflictError.
func WriteVersionConflict(w http.ResponseWriter, err error) bool {
	var vc *db.TodoVersionConflictError
	if !errors.As(err, &vc) {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(assistantwire.TodoVersionConflictReply{
		Message:        vc.Error(),
		Code:           "version_conflict",
		CurrentVersion: vc.CurrentVersion(),
	})
	return true
}

// CloseBlockedError reports that manual task closure was blocked by active commitments under the write lock.
type CloseBlockedError struct {
	code     string
	message  string
	blockers []assistantwire.TodoCloseBlocker
}

func (e *CloseBlockedError) Error() string { return e.message }

// WriteCloseBlockedError writes a 409 Conflict JSON body with structured blockers when err unwraps to *CloseBlockedError.
func WriteCloseBlockedError(w http.ResponseWriter, err error) bool {
	var blocked *CloseBlockedError
	if !errors.As(err, &blocked) {
		return false
	}
	WriteCloseBlocked(w, blocked.code, blocked.message, blocked.blockers)
	return true
}

// WriteCloseBlocked writes a 409 Conflict JSON body carrying the structured blockers that prevented closure.
func WriteCloseBlocked(w http.ResponseWriter, code, message string, blockers []assistantwire.TodoCloseBlocker) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(assistantwire.TodoCloseBlockedReply{
		Message:  message,
		Code:     code,
		Blockers: blockers,
	})
}

// InvestigationGuardKey returns the i18n message key when err is an investigation closeout or handoff guard error.
func InvestigationGuardKey(err error) string {
	var message *i18n.Message
	if errors.As(err, &message) && strings.HasPrefix(message.Key, "assistant-tasks.investigation_") {
		return message.Key
	}
	return ""
}

// IsInvestigationGuardError reports whether err is an investigation closeout or handoff guard error.
func IsInvestigationGuardError(err error) bool {
	return InvestigationGuardKey(err) != ""
}

// IsInvestigationReviewRequiredError reports whether err requires supervisor review of investigation findings.
func IsInvestigationReviewRequiredError(err error) bool {
	k := InvestigationGuardKey(err)
	return k == "assistant-tasks.investigation_review_required_by_supervisor" || k == "assistant-tasks.investigation_review_required"
}

// EvictCapped prunes expired entries and oldest entries until len(m) < limit.
func EvictCapped[K comparable, V any](m map[K]V, limit int, expired func(V) bool, older func(a, b V) bool) {
	if len(m) < limit {
		return
	}
	for k, v := range m {
		if expired(v) {
			delete(m, k)
		}
	}
	for len(m) >= limit {
		var oldestK K
		var oldestV V
		first := true
		for k, v := range m {
			if first || older(v, oldestV) {
				oldestK, oldestV, first = k, v, false
			}
		}
		delete(m, oldestK)
	}
}

// WriteCancelError maps cancellation errors to HTTP responses consistently across /todos and /tasks routes.
func WriteCancelError(w http.ResponseWriter, r *http.Request, err error) {
	if WriteVersionConflict(w, err) {
		return
	}
	switch {
	case errors.Is(err, db.ErrTodoNotFound):
		routes.WriteTaskItemNotFound(w, r)
	case errors.Is(err, db.ErrInvalidExpectedVersion), errors.Is(err, assistantwire.ErrTodoCancelReasonTooLong):
		apierr.Write(w, http.StatusBadRequest, err)
	case errors.Is(err, db.ErrConcernUnreported):
		apierr.Write(w, http.StatusConflict, err)
	case IsInvestigationGuardError(err):
		apierr.WriteCode(w, http.StatusConflict, "outside_decision_pending", err)
	case errors.Is(err, db.ErrCatchupInProgress):
		apierr.WriteCode(w, http.StatusConflict, "catchup_in_progress", i18n.Err("assistant-todos.catchup_in_progress"))
	case errors.Is(err, db.ErrTodoWorkspaceReclaiming):
		apierr.WriteCode(w, http.StatusConflict, "todo_workspace_reclaiming", i18n.Err("http-status.conflict"))
	case errors.Is(err, db.ErrTodoStateConflict):
		apierr.WriteCode(w, http.StatusConflict, "state_conflict", err)
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}

// ValidateNonCloseForce rejects force or force_reason when a PATCH request is not closing the task (done != true).
func ValidateNonCloseForce(force bool, forceReason string) error {
	if force || strings.TrimSpace(forceReason) != "" {
		return errors.New("force and force_reason are only valid when done is true")
	}
	return nil
}

// WriteEditCommonError handles the shared error mapping for PATCH /api/v1/todos/{id} and PATCH /api/v1/tasks/{id}.
// It returns true when the error was written to w.
func WriteEditCommonError(w http.ResponseWriter, r *http.Request, err error) bool {
	if WriteVersionConflict(w, err) || WriteCloseBlockedError(w, err) {
		return true
	}
	switch {
	case errors.Is(err, db.ErrTodoNotFound):
		routes.WriteTaskItemNotFound(w, r)
	case errors.Is(err, db.ErrConcernUnreported):
		apierr.Write(w, http.StatusConflict, err)
	case errors.Is(err, db.ErrCatchupInProgress):
		apierr.WriteCode(w, http.StatusConflict, "catchup_in_progress", i18n.Err("assistant-todos.catchup_in_progress"))
	case errors.Is(err, db.ErrTodoWorkspaceReclaiming):
		apierr.WriteCode(w, http.StatusConflict, "todo_workspace_reclaiming", i18n.Err("http-status.conflict"))
	case errors.Is(err, db.ErrInvalidExpectedVersion), errors.Is(err, db.ErrInvalidTodoWaitingKind),
		errors.Is(err, db.ErrTodoWaitingOnTooLong), errors.Is(err, db.ErrTodoWaitingOnRequiresKind):
		apierr.Write(w, http.StatusBadRequest, err)
	default:
		return false
	}
	return true
}

// ParsePatchRequest decodes and validates the body of PATCH /api/v1/todos/{id} and PATCH /api/v1/tasks/{id}.
// When validation fails it writes the HTTP error to w and returns ok=false.
func ParsePatchRequest(
	w http.ResponseWriter,
	r *http.Request,
	full, curOwnerRequested bool,
	curWaitingKind, curWaitingOn string,
) (edit db.TodoEdit, project *string, partOf, after json.RawMessage, force bool, forceReason string, requireGuard, ok bool) {
	var in struct {
		Title                 *string         `json:"title"`
		Notes                 *string         `json:"notes"`
		Done                  *bool           `json:"done"`
		ExpectedVersion       *int64          `json:"expected_version"`
		Force                 bool            `json:"force"`
		ForceReason           string          `json:"force_reason"`
		RequireCloseGuard     bool            `json:"require_close_guard"`
		Project               *string         `json:"project"`
		PartOf                json.RawMessage `json:"part_of"`
		After                 json.RawMessage `json:"after"`
		RequireAcceptedAfter  *bool           `json:"require_accepted_after"`
		OwnerRequested        *bool           `json:"owner_requested"`
		OwnerPriorityOverride *bool           `json:"owner_priority_override"`
		Responsible           json.RawMessage `json:"responsible"`
		assistantwire.TodoPlanInput
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if in.ExpectedVersion != nil && *in.ExpectedVersion < 0 {
		apierr.Write(w, http.StatusBadRequest, db.ErrInvalidExpectedVersion)
		return
	}
	if r.Pattern == assistantwire.RouteTaskEdit {
		if err := tododir.RejectPersonalFields(in.TodoPlanInput, false); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	e := db.TodoEdit{Title: in.Title, Notes: in.Notes, Done: in.Done, ExpectedVersion: in.ExpectedVersion}
	if in.RequireAcceptedAfter != nil && !full {
		apierr.Write(w, http.StatusForbidden, errors.New("only the owner can change request prerequisite enforcement"))
		return
	}
	e.RequireAcceptedAfter = in.RequireAcceptedAfter
	if in.Title != nil {
		t := strings.TrimSpace(*in.Title)
		if t == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("title cannot be empty"))
			return
		}
		e.Title = &t
	}
	if setResp, respVal, err := todolist.ParseResponsiblePatch(in.Responsible); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	} else if setResp {
		e.SetResponsible, e.Responsible = true, respVal
	}
	if err := tododir.EditPlanInput(in.TodoPlanInput, &e); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if override, err := tododir.EditOwnerOverride(full, curOwnerRequested, in.OwnerRequested, in.OwnerPriorityOverride, e.Priority); err != nil {
		apierr.Write(w, http.StatusForbidden, err)
		return
	} else {
		e.OwnerPriorityOverride = override
	}
	waitingKind, waitingOn := curWaitingKind, curWaitingOn
	if e.WaitingKind != nil {
		waitingKind = strings.TrimSpace(*e.WaitingKind)
		if waitingKind == "" && e.WaitingOn == nil {
			waitingOn = ""
		}
	}
	if e.WaitingOn != nil {
		waitingOn = strings.TrimSpace(*e.WaitingOn)
	}
	if err := db.ValidateTodoWaiting(waitingKind, waitingOn); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if in.ItemType != nil {
		it := strings.TrimSpace(*in.ItemType)
		if err := db.ValidateTodoItemType(it); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		e.ItemType = &it
	}
	return e, in.Project, in.PartOf, in.After, in.Force, in.ForceReason, in.RequireCloseGuard, true
}

// ParseCreatePlan validates the shared POST /api/v1/todos and POST /api/v1/tasks metadata fields.
// On error it writes the HTTP response to w and returns ok=false.
func ParseCreatePlan(
	w http.ResponseWriter,
	core, full bool,
	rawTitle, rawKind string,
	responsible json.RawMessage,
	requireAcceptedAfter, ownerRequested, ownerPriorityOverride *bool,
	planIn assistantwire.TodoPlanInput,
	errRequestGateRoot error,
) (title, kind string, plan db.TodoEdit, ownerReq, ok bool) {
	if core {
		if err := tododir.RejectPersonalFields(planIn, true); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	title = strings.TrimSpace(rawTitle)
	if title == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("title cannot be empty"))
		return
	}
	var err error
	kind, err = tododir.Kind(rawKind)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if setResp, respVal, err := todolist.ParseResponsiblePatch(responsible); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	} else if setResp {
		plan.SetResponsible, plan.Responsible = true, respVal
	}
	if requireAcceptedAfter != nil {
		if !full {
			apierr.Write(w, http.StatusForbidden, errors.New("only the owner can change request prerequisite enforcement"))
			return
		}
		if kind == db.KindConcern && *requireAcceptedAfter {
			apierr.Write(w, http.StatusBadRequest, errRequestGateRoot)
			return
		}
		plan.RequireAcceptedAfter = requireAcceptedAfter
	}
	if err := tododir.EditPlanInput(planIn, &plan); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	prio := ""
	if plan.Priority != nil {
		prio = *plan.Priority
	}
	var ownerOverride bool
	ownerReq, ownerOverride, err = tododir.CreateOwnerProvenance(full, ownerRequested, ownerPriorityOverride, prio)
	if err != nil {
		apierr.Write(w, http.StatusForbidden, err)
		return
	}
	if ownerOverride {
		plan.OwnerPriorityOverride = &ownerOverride
	}
	waitingKind, waitingOn := "", ""
	if plan.WaitingKind != nil {
		waitingKind = strings.TrimSpace(*plan.WaitingKind)
	}
	if plan.WaitingOn != nil {
		waitingOn = strings.TrimSpace(*plan.WaitingOn)
	}
	if err := db.ValidateTodoWaiting(waitingKind, waitingOn); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if core {
		itemType := db.ItemTypeTask
		plan.ItemType = &itemType
	}
	if planIn.ItemType != nil {
		it := strings.TrimSpace(*planIn.ItemType)
		if err := db.ValidateTodoItemType(it); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if core && it == "" {
			it = db.ItemTypeTask
		}
		plan.ItemType = &it
	}
	return title, kind, plan, ownerReq, true
}

// EvaluateAutoClose runs the domain closeguard in automatic mode over the collected commitment blockers.
// It returns true plus a formatted reason when auto-completion must be blocked.
func EvaluateAutoClose(blockers []assistantwire.TodoCloseBlocker) (blocked bool, reason string) {
	if len(blockers) == 0 {
		return false, ""
	}
	var fx autoCloseEffects
	if err := closeguardadapt.Act(closeguard.ModeAuto(), blockers, closeguard.ForceNone(), &fx); err != nil {
		return true, err.Error()
	}
	if !fx.blocked {
		return false, ""
	}
	return true, FormatBlockersSummary(fx.blockers)
}

type autoCloseEffects struct {
	blocked  bool
	blockers []assistantwire.TodoCloseBlocker
}

func (e *autoCloseEffects) Allow() {}
func (e *autoCloseEffects) Warn(bs []assistantwire.TodoCloseBlocker) {
	e.blocked, e.blockers = true, bs
}
func (e *autoCloseEffects) ForceAllowed(ack assistantwire.TodoCloseForceAck) {
	e.blocked, e.blockers = true, ack.Blockers
}
func (e *autoCloseEffects) Block(bs []assistantwire.TodoCloseBlocker) {
	e.blocked, e.blockers = true, bs
}

// FormatBlockersSummary renders a concise single-line summary of active commitment blockers for errors and logs.
func FormatBlockersSummary(blockers []assistantwire.TodoCloseBlocker) string {
	if len(blockers) == 0 {
		return ""
	}
	parts := make([]string, 0, len(blockers))
	for _, b := range blockers {
		if b.Ref != "" {
			parts = append(parts, fmt.Sprintf("%s (%s)", b.Summary, b.Ref))
		} else {
			parts = append(parts, b.Summary)
		}
	}
	return strings.Join(parts, "; ")
}

type manualCloseKey struct{}

type manualClosePolicy struct {
	owner         bool
	requireStrict bool
	force         closeguard.Force
	onWarnings    func([]assistantwire.TodoCloseBlocker)
}

// WithManualClose validates manual-close force parameters and attaches the close-guard policy to ctx so the
// write-locked CloseGuard re-evaluates the full blocker set against live task state.
func WithManualClose(ctx context.Context, owner, requireStrict, force bool, forceReason string, onWarnings func([]assistantwire.TodoCloseBlocker)) (context.Context, error) {
	parsedForce, err := closeguardadapt.ParseForce(force, forceReason)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, manualCloseKey{}, manualClosePolicy{
		owner:         owner,
		requireStrict: requireStrict,
		force:         parsedForce,
		onWarnings:    onWarnings,
	}), nil
}

// CheckManualCloseContext evaluates the manual-close policy carried by ctx against live blockers.
// It returns active=false when ctx does not carry an HTTP manual-close policy.
func CheckManualCloseContext(ctx context.Context, todoID string, blockers []assistantwire.TodoCloseBlocker) (active, forced bool, forcedReason string, err error) {
	policy, ok := ctx.Value(manualCloseKey{}).(manualClosePolicy)
	if !ok {
		return false, false, "", nil
	}
	forced, forcedReason, warnings, err := evaluateManualClosePolicy(todoID, policy.owner, policy.requireStrict, blockers, policy.force)
	if err != nil {
		return true, false, "", err
	}
	if policy.onWarnings != nil {
		policy.onWarnings(warnings)
	}
	return true, forced, forcedReason, nil
}

func evaluateManualClosePolicy(
	todoID string,
	owner, requireStrict bool,
	blockers []assistantwire.TodoCloseBlocker,
	parsedForce closeguard.Force,
) (forced bool, forcedReason string, warnings []assistantwire.TodoCloseBlocker, err error) {
	mode := closeguard.ModeManualOwner()
	if !owner || requireStrict {
		mode = closeguard.ModeManualStrict()
	}
	var fx manualCloseEffects
	if err := closeguardadapt.Act(mode, blockers, parsedForce, &fx); err != nil {
		return false, "", nil, err
	}
	if fx.blocked {
		code := "todo_close_blocked"
		if !requireStrict && onlyActiveAgent(fx.blockers) {
			code = "todo_close_active"
		}
		msg := fmt.Sprintf("task %s cannot be closed while active commitments remain: %s", todoID, FormatBlockersSummary(fx.blockers))
		return false, "", nil, &CloseBlockedError{code: code, message: msg, blockers: fx.blockers}
	}
	return fx.forced, fx.reason, fx.warnings, nil
}

// EvaluateManualClose runs the domain closeguard for a manual PATCH {done: true} request.
// When blocked, it writes the 409 response directly to w and returns handled=true.
// When force-allowed, forcedReason is the validated trimmed reason and forced=true.
// Warnings contains any active commitments present at close time (for close_warnings in the reply).
func EvaluateManualClose(
	w http.ResponseWriter,
	todoID string,
	owner, requireStrict bool,
	blockers []assistantwire.TodoCloseBlocker,
	force bool,
	forceReason string,
) (forced bool, forcedReason string, warnings []assistantwire.TodoCloseBlocker, handled bool) {
	parsedForce, err := closeguardadapt.ParseForce(force, forceReason)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return false, "", nil, true
	}
	forced, forcedReason, warnings, err = evaluateManualClosePolicy(todoID, owner, requireStrict, blockers, parsedForce)
	if err != nil {
		if WriteCloseBlockedError(w, err) {
			return false, "", nil, true
		}
		apierr.Write(w, http.StatusBadRequest, err)
		return false, "", nil, true
	}
	return forced, forcedReason, warnings, false
}

func onlyActiveAgent(blockers []assistantwire.TodoCloseBlocker) bool {
	if len(blockers) == 0 {
		return false
	}
	for _, b := range blockers {
		if b.Kind != assistantwire.TodoCloseBlockerActiveAgent {
			return false
		}
	}
	return true
}

type manualCloseEffects struct {
	blocked  bool
	forced   bool
	reason   string
	blockers []assistantwire.TodoCloseBlocker
	warnings []assistantwire.TodoCloseBlocker
}

func (e *manualCloseEffects) Allow() {}
func (e *manualCloseEffects) Warn(bs []assistantwire.TodoCloseBlocker) {
	e.warnings = bs
}
func (e *manualCloseEffects) ForceAllowed(ack assistantwire.TodoCloseForceAck) {
	e.forced, e.reason, e.warnings = true, ack.Reason, ack.Blockers
}
func (e *manualCloseEffects) Block(bs []assistantwire.TodoCloseBlocker) {
	e.blocked, e.blockers = true, bs
}

// CollectCommitmentBlockers gathers active commitment blockers from a to-do's live and persisted state.
// Inputs are already extracted scalar/wire facts so lifecycleapi stays decoupled from the assistant root's internal types.
func CollectCommitmentBlockers(
	activeAgentSummary, activeAgentRef string,
	parkedReason, parkedRef string,
	waitingKind, waitingOn string,
	runtimePhase assistantwire.TaskPhase,
	runtimeWaitReason, runtimeWaitRef string,
	openPRURLs []string,
	externalRun *assistantwire.TodoExternalRun,
	activeWatchCommand string,
) []assistantwire.TodoCloseBlocker {
	var out []assistantwire.TodoCloseBlocker
	if s := strings.TrimSpace(activeAgentSummary); s != "" {
		out = append(out, assistantwire.TodoCloseBlocker{
			Kind:    assistantwire.TodoCloseBlockerActiveAgent,
			Summary: s,
			Ref:     strings.TrimSpace(activeAgentRef),
		})
	}
	switch {
	case strings.TrimSpace(parkedReason) != "":
		out = append(out, assistantwire.TodoCloseBlocker{
			Kind:    assistantwire.TodoCloseBlockerExternalWait,
			Summary: "Waiting: " + strings.TrimSpace(parkedReason),
			Ref:     strings.TrimSpace(parkedRef),
		})
	case strings.TrimSpace(waitingKind) == db.WaitingKindExternal:
		summary := "Waiting on external dependency"
		if on := strings.TrimSpace(waitingOn); on != "" {
			summary = "Waiting on: " + on
		}
		out = append(out, assistantwire.TodoCloseBlocker{
			Kind:    assistantwire.TodoCloseBlockerExternalWait,
			Summary: summary,
		})
	case runtimePhase == assistantwire.TaskPhaseWaiting && strings.TrimSpace(runtimeWaitReason) != "":
		out = append(out, assistantwire.TodoCloseBlocker{
			Kind:    assistantwire.TodoCloseBlockerExternalWait,
			Summary: "Waiting: " + strings.TrimSpace(runtimeWaitReason),
			Ref:     strings.TrimSpace(runtimeWaitRef),
		})
	}
	for _, u := range openPRURLs {
		if trimmed := strings.TrimSpace(u); trimmed != "" {
			out = append(out, assistantwire.TodoCloseBlocker{
				Kind:    assistantwire.TodoCloseBlockerOpenPR,
				Summary: "Open pull request waiting to merge",
				Ref:     trimmed,
			})
		}
	}
	if externalRun != nil && (externalRun.Status == assistantwire.TodoExternalRunStatusRunning || externalRun.Status == assistantwire.TodoExternalRunStatusWaiting) {
		summary := fmt.Sprintf("External run %s (%s) is %s", externalRun.Source, externalRun.RunID, externalRun.Status)
		if s := strings.TrimSpace(externalRun.Summary); s != "" {
			summary = s
		}
		ref := strings.TrimSpace(externalRun.URL)
		if ref == "" {
			ref = string(externalRun.Source) + ":" + string(externalRun.RunID)
		}
		out = append(out, assistantwire.TodoCloseBlocker{
			Kind:    assistantwire.TodoCloseBlockerExternalRun,
			Summary: summary,
			Ref:     ref,
		})
	}
	if cmd := strings.TrimSpace(activeWatchCommand); cmd != "" {
		out = append(out, assistantwire.TodoCloseBlocker{
			Kind:    assistantwire.TodoCloseBlockerActiveWatch,
			Summary: "Active watch wake-up",
			Ref:     cmd,
		})
	}
	return out
}
