package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

// todoRow is one row of the hub's to-do reads: the SDK's fields and the provenance marks the hub
// sends that the SDK does not type yet.
type todoRow struct {
	ext.Todo
	// OwnerRequested is set by the hub alone, for a to-do the owner made in an app or asked for
	// in a message of theirs. An extension cannot set it.
	OwnerRequested bool `json:"owner_requested"`
	// StateRevision makes an edit conditional on nothing having changed.
	StateRevision int64 `json:"state_revision"`
	// Phase is the Core task list's authoritative lifecycle phase; empty on the legacy ledger
	// and on personal checklist rows.
	Phase string `json:"phase,omitempty"`
	// FailedStartSuperseded is present on a Core task whose start failed; its presence carries the
	// old list row's start_error even though the summary omits that string.
	FailedStartSuperseded json.RawMessage `json:"failed_start_superseded,omitempty"`
	// ScheduleOnly marks a personal-list entry that is really represented by a Core task.
	ScheduleOnly bool `json:"schedule_only,omitempty"`

	// source is the strict domain the row was read from; it decides its category.
	source todoSource `json:"-"`
}

// todoSource names the read domain a row came from.
type todoSource string

const (
	sourceLegacy   todoSource = "legacy"
	sourceTask     todoSource = "task"
	sourcePersonal todoSource = "personal"
)

// hubMode is the read/write generation the hub proved it speaks. The extension never mixes the
// new task and personal domains with the legacy /todos ledger.
type hubMode int

const (
	modeUnknown hubMode = iota
	modeLegacy
	modeTasks
)

// todoHub is what the sync needs of the hub. Its token holds todos.read and todos.write only.
type todoHub interface {
	List(ctx context.Context) (rows []todoRow, partial bool, err error)
	Get(ctx context.Context, id string) (todoRow, error)
	CreateFromIssue(ctx context.Context, issueID, title, notes string) (string, error)
	UpdatePersonal(ctx context.Context, row todoRow, title *string, done *bool) error
	// OpenWork reports whether a personal to-do has work handed to an Agent that is not over.
	OpenWork(ctx context.Context, id string) (bool, error)
	NoteLink(ctx context.Context, todoID, issueID, text string) error
	Directions(ctx context.Context) (map[string]syncDirection, error)
	CreateDirection(ctx context.Context, name, project string) (syncDirection, error)
	File(ctx context.Context, row todoRow, directionID string) error
}

// syncDirection is a Persona direction as extensions are shown it: none of a hidden space.
type syncDirection struct {
	ID, Name, Project string
	Ended, External   bool
}

var (
	errTodoGone    = errors.New("the to-do is gone")
	errTodoRefused = errors.New("Persona did not accept the change")
	errTodoChanged = errors.New("the to-do changed meanwhile")
	errTodoLater   = errors.New("Persona cannot answer about its to-dos now")
)

// personal reports a to-do of the owner's own checklist that no Agent works on. Anything else is
// a task: its title and state belong to Persona's own review, and Linear never changes them.
//
// On the split domains the category comes from the endpoint the row was read from: the personal
// collection is the checklist, the task collection is Core Tasks. A schedule-only personal entry
// is the same logical entry as a Core task, so it counts as a task. The legacy /todos ledger keeps
// its explicit item_type.
func (r todoRow) personal() bool {
	if r.source == sourceTask {
		return false
	}
	pure := r.Kind == "" && r.PlanID == "" && r.Origin == "" && r.PartOf == "" &&
		len(r.After) == 0 && len(r.Agents) == 0 && r.ExternalRun == nil
	if r.source == sourcePersonal {
		return pure && !r.ScheduleOnly
	}
	return r.ItemType == "personal" && pure
}

// ownersIdea reports an open, top-level to-do the hub verified the owner asked for: not a piece
// of another request, a routine's or an Agent's own to-do, or one another extension made.
// One made from an Inbox item carries someone else's words, and a concern is the main
// conversation's note of a request that has its own to-do: neither goes by itself.
// With checklist, a personal checklist item without that mark counts too.
func (r todoRow) ownersIdea(since time.Time, checklist bool) bool {
	return (r.OwnerRequested || checklist && r.personal()) && r.InboxItem == "" && r.Kind != "concern" && r.side().Status == statusOpen && !r.CreatedAt.Before(since) &&
		r.PartOf == "" && r.SplitFrom == "" && r.MergedInto == ""
}

func (r todoRow) side() syncSide {
	s := syncSide{Title: syncTitle(r.Title), Status: statusOpen, Version: r.UpdatedAt.UTC().Format(time.RFC3339Nano)}
	switch {
	case r.Phase == phaseCancelled || r.CancelledAt != nil || r.DoneBy == "cancelled":
		s.Status = statusCancelled
	case r.Phase == phaseDone:
		s.Status = statusDone
	case r.DoneAt != nil && r.StartError == "" && !r.startFailedMarked(): // a task that failed to start is filed with done_at, too
		s.Status = statusDone
	}
	return s
}

// startFailedMarked reports a Core list row whose projection says its start failed. The marker is
// present exactly when start_error was, so it stands in for that field on the list contract.
func (r todoRow) startFailedMarked() bool {
	if len(r.FailedStartSuperseded) == 0 {
		return false
	}
	trimmed := bytes.TrimSpace(r.FailedStartSuperseded)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

const (
	phaseDone      = "done"
	phaseCancelled = "cancelled"
)

var todoIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type hubTodos struct {
	base, token string
	http        *http.Client
	sdk         *ext.HubHTTPClient

	mu   sync.Mutex
	mode hubMode
}

func newHubTodos(base, token string) (*hubTodos, error) {
	sdk, err := ext.NewHubHTTPClient(base, token)
	if err != nil {
		return nil, err
	}
	return &hubTodos{base: strings.TrimRight(base, "/"), token: token, sdk: sdk,
		http: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (h *hubTodos) currentMode() hubMode {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.mode
}

func (h *hubTodos) setMode(mode hubMode) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.mode = mode
}

func directionOf(l ext.Leader) syncDirection {
	return syncDirection{ID: l.ID, Name: cmpOr(l.Name, l.Title), Project: l.Project, Ended: l.Ended, External: l.External}
}

func hubLater(ctx context.Context) error {
	if ce := ctx.Err(); ce != nil {
		return fmt.Errorf("%w: %w", errTodoLater, ce)
	}
	return errTodoLater
}

func (h *hubTodos) Directions(ctx context.Context) (map[string]syncDirection, error) {
	list, err := h.sdk.ListLeaders(ctx)
	if err != nil {
		return nil, hubLater(ctx)
	}
	out := map[string]syncDirection{}
	for _, l := range list {
		out[l.ID] = directionOf(l)
	}
	return out, nil
}

// CreateDirection makes a direction without a conversation. The hub has no key to make it only
// once: a lost answer must be looked up.
func (h *hubTodos) CreateDirection(ctx context.Context, name, project string) (syncDirection, error) {
	l, err := h.sdk.CreateDirection(ctx, ext.CreateDirectionRequest{Name: name, Project: project})
	if err != nil {
		return syncDirection{}, hubWriteErrorCtx(ctx, err)
	}
	if l.ID == "" {
		return syncDirection{}, errTodoLater
	}
	return directionOf(l), nil
}

// File puts a checklist item under a direction, or under none, unless it changed since it was
// read. It is marked personal in the same edit: an item without a type would be the direction's
// lead to pull and hand to an Agent, and nobody asked for that.
func (h *hubTodos) File(ctx context.Context, row todoRow, directionID string) error {
	return h.edit(ctx, row, map[string]any{"direction_id": directionID, "item_type": "personal"})
}

// edit changes a to-do through the Core Task route, which shares the legacy handler, unless it
// changed since it was read. A hub that proves it lacks the twin route is used through the legacy
// route for the rest of the process; a business, permission or transport error never switches.
func (h *hubTodos) edit(ctx context.Context, row todoRow, change map[string]any) error {
	change["expected_version"] = row.StateRevision
	body, err := json.Marshal(change)
	if err != nil || !todoIDPattern.MatchString(row.ID) {
		return errTodoRefused
	}
	path := h.writePath(row.ID)
	err = h.patch(ctx, path, body)
	if err == nil {
		return nil
	}
	var he *ext.HubHTTPError
	if errors.As(err, &he) && h.currentMode() != modeLegacy && ext.IsExtensionRouteAbsent(err) {
		h.setMode(modeLegacy)
		return h.patch(ctx, "/api/v1/todos/"+row.ID, body)
	}
	return err
}

func (h *hubTodos) writePath(id string) string {
	if h.currentMode() == modeLegacy {
		return "/api/v1/todos/" + id
	}
	return "/api/v1/tasks/" + id
}

// patch sends one conditional edit and maps the answer to the sync's errors.
func (h *hubTodos) patch(ctx context.Context, path string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, h.base+path, bytes.NewReader(body))
	if err != nil {
		return errTodoRefused
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := h.http.Do(req)
	if err != nil {
		return hubLater(ctx)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode == http.StatusOK {
		return nil
	}
	if res.StatusCode == http.StatusConflict {
		return errTodoChanged
	}
	var e struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(raw, &e)
	return hubWriteErrorCtx(ctx, &ext.HubHTTPError{
		StatusCode: res.StatusCode, Method: http.MethodPatch, Path: path,
		Code: e.Code, Message: cmp.Or(e.Message, e.Error), Body: raw,
	})
}

// closedRows is how many closed to-dos a list brings; a linked one past them is read by itself.
const closedRows = "200"

// taskPageLimit is the hub's maximum page size; taskPagesMax bounds how many pages an active
// listing may walk so a very large ledger never turns into an unbounded run.
const (
	taskPageLimit = 200
	taskPagesMax  = 20
)

func (h *hubTodos) read(ctx context.Context, path string, out any) error {
	_, err := h.get(ctx, path, out)
	if err == nil {
		return nil
	}
	var he *ext.HubHTTPError
	if errors.As(err, &he) && he.StatusCode == http.StatusNotFound && he.Code == "todo_not_found" {
		return errTodoGone
	}
	return hubLater(ctx)
}

// get performs one GET and decodes the JSON body. A non-200 answer is returned as an
// *ext.HubHTTPError so the SDK's strict route-absence predicates can classify it.
func (h *hubTodos) get(ctx context.Context, path string, out any) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.base+path, nil)
	if err != nil {
		return nil, hubLater(ctx)
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("Accept", "application/json")
	res, err := h.http.Do(req)
	if err != nil {
		return nil, hubLater(ctx) // the transport's words could name the hub's address
	}
	defer res.Body.Close()
	const most = 32 << 20
	body, err := io.ReadAll(io.LimitReader(res.Body, most+1))
	if err != nil || len(body) > most {
		return nil, hubLater(ctx)
	}
	if res.StatusCode != http.StatusOK {
		var e struct{ Code, Message, Error string }
		_ = json.Unmarshal(body, &e)
		return body, &ext.HubHTTPError{
			StatusCode: res.StatusCode, Method: http.MethodGet, Path: path,
			Code: e.Code, Message: cmp.Or(e.Message, e.Error), Body: body,
		}
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || json.Unmarshal(trimmed, out) != nil {
		return body, errTodoLater
	}
	return body, nil
}

// isUntold reports a hub that cannot tell yet which rows this extension may see.
func isUntold(err error) bool {
	var he *ext.HubHTTPError
	return errors.As(err, &he) && he.StatusCode == http.StatusServiceUnavailable && he.Code == "todo_not_told_yet"
}

// List decides the generation anew on every run. A list whose rows all have revision zero looks
// like one of a hub that sends none, so that verdict must not outlive the run.
func (h *hubTodos) List(ctx context.Context) ([]todoRow, bool, error) {
	return h.listSplit(ctx)
}

// listLegacy reads the mixed ledger, the only source an old hub or a hub without the personal
// domain offers. split is what the new routes answered, nil when there are none: it stands when
// the hub no longer has the ledger.
func (h *hubTodos) listLegacy(ctx context.Context, split []todoRow, partial bool) ([]todoRow, bool, error) {
	var out struct {
		Todos   []todoRow `json:"todos"`
		Partial bool      `json:"partial"`
	}
	if _, err := h.get(ctx, "/api/v1/todos?closed_limit="+closedRows, &out); err != nil {
		if split != nil && ext.IsExtensionRouteAbsent(err) {
			h.setMode(modeTasks)
			return split, partial, nil
		}
		return nil, false, hubLater(ctx)
	}
	h.setMode(modeLegacy)
	for i := range out.Todos {
		out.Todos[i].source = sourceLegacy
	}
	return out.Todos, out.Partial, nil
}

// listSplit merges the Core Task pages and the personal-checklist collection. A missing task
// twin or a server whose rows carry no state revision speaks the legacy ledger: the two
// generations are never mixed. A missing personal collection (the optional module is off) means
// the Core task list also carries those rows, but without a category marker, so the legacy ledger
// is the only source that keeps the category exactly; its route absence is strict SDK absence.
func (h *hubTodos) listSplit(ctx context.Context) ([]todoRow, bool, error) {
	first, next, revisionSeen, err := h.taskPage(ctx, "active", "")
	if err != nil {
		if ext.IsExtensionRouteAbsent(err) {
			return h.listLegacy(ctx, nil, false)
		}
		if isUntold(err) {
			// The hub cannot tell of some rows yet: read the other side if possible and report
			// the list incomplete, so nothing missing is taken for deleted.
			return h.listChecklistOnly(ctx)
		}
		return nil, false, hubLater(ctx) // business, permission or transport error: no fallback
	}
	rows := first
	partial := false
	cursor := next
	for page := 0; cursor != ""; page++ {
		if page >= taskPagesMax {
			partial = true
			break
		}
		pageRows, nextCursor, seen, err := h.taskPage(ctx, "active", cursor)
		if err != nil {
			if ext.IsExtensionRouteAbsent(err) {
				// The route worked once; a later absence is an odd hub, not an old one.
				partial = true
				break
			}
			if isUntold(err) {
				partial = true
				break
			}
			return nil, false, hubLater(ctx)
		}
		revisionSeen = revisionSeen || seen
		rows = append(rows, pageRows...)
		cursor = nextCursor
	}
	closed, _, _, closedErr := h.taskPage(ctx, "closed", "")
	if closedErr != nil {
		partial = true // closed rows beyond the first page are fetched individually by id
	} else {
		rows = append(rows, closed...)
	}

	personal, personalRevision, perr := h.personalRows(ctx)
	if perr != nil {
		if ext.IsExtensionRouteAbsent(perr) {
			return h.listLegacy(ctx, mergeDomains(rows, nil), partial)
		}
		partial = true // the checklist side could not be read: never conclude its entries are gone
		personal = nil
	}

	// A server that answers the new routes but projects no state revision cannot support
	// conditional edits on them; use the legacy ledger wholesale, never a mixture. A task row
	// omits revision zero, so a hub without personal items may look like that for a while.
	all := mergeDomains(rows, personal)
	if !revisionSeen && !personalRevision && len(all) > 0 {
		return h.listLegacy(ctx, all, partial)
	}
	h.setMode(modeTasks)
	return all, partial, nil
}

// listChecklistOnly is the incomplete list of a hub that cannot tell its tasks yet. The checklist
// always sends its revision, so rows without one come from a hub that also omits the marks saying
// whose words an entry holds: its ledger is read instead.
func (h *hubTodos) listChecklistOnly(ctx context.Context) ([]todoRow, bool, error) {
	personal, versioned, err := h.personalRows(ctx)
	if ext.IsExtensionRouteAbsent(err) || err == nil && !versioned && len(personal) > 0 {
		return h.listLegacy(ctx, []todoRow{}, true)
	}
	h.setMode(modeTasks)
	return mergeDomains(nil, personal), true, nil
}

// taskPage reads one filtered keyset page of GET /api/v1/tasks. revisionSeen reports whether any
// row projects the state revision key (including zero for a server that always sends it).
func (h *hubTodos) taskPage(ctx context.Context, filter, cursor string) ([]todoRow, string, bool, error) {
	q := url.Values{}
	q.Set("filter", filter)
	q.Set("limit", strconv.Itoa(taskPageLimit))
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	var page struct {
		Tasks      []json.RawMessage `json:"tasks"`
		NextCursor string            `json:"next_cursor"`
	}
	if _, err := h.get(ctx, "/api/v1/tasks?"+q.Encode(), &page); err != nil {
		return nil, "", false, err
	}
	rows := make([]todoRow, 0, len(page.Tasks))
	revisionSeen := false
	for _, raw := range page.Tasks {
		var r todoRow
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, "", false, errTodoLater
		}
		r.source = sourceTask
		if _, ok := rawField(raw, "state_revision"); ok {
			revisionSeen = true
		}
		rows = append(rows, r)
	}
	return rows, page.NextCursor, revisionSeen, nil
}

// personalRows reads the personal checklist collection. The error's strict route-absence
// predicate says whether the optional module route is off; the bool reports a revision key.
func (h *hubTodos) personalRows(ctx context.Context) ([]todoRow, bool, error) {
	var out struct {
		Items []json.RawMessage `json:"items"`
	}
	if _, err := h.get(ctx, "/api/v1/modules/personal-todos/items", &out); err != nil {
		return nil, false, err
	}
	rows := make([]todoRow, 0, len(out.Items))
	revisionSeen := false
	for _, raw := range out.Items {
		var r todoRow
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, false, errTodoLater
		}
		r.source = sourcePersonal
		if r.ScheduleOnly {
			r.source = sourceTask // represented by its Core task; never counted as a checklist item
		}
		if _, ok := rawField(raw, "state_revision"); ok {
			revisionSeen = true
		}
		rows = append(rows, r)
	}
	return rows, revisionSeen, nil
}

// mergeDomains unions task and personal rows by id, task rows first (they own lifecycle and
// direction fields). Schedule-only and duplicate personal rows collapse into the task row.
func mergeDomains(tasks, personal []todoRow) []todoRow {
	rows := make([]todoRow, 0, len(tasks)+len(personal))
	seen := make(map[string]struct{}, len(tasks)+len(personal))
	for _, r := range tasks {
		if r.ID == "" {
			continue
		}
		seen[r.ID] = struct{}{}
		rows = append(rows, r)
	}
	for _, r := range personal {
		if r.ID == "" {
			continue
		}
		if _, ok := seen[r.ID]; ok {
			continue
		}
		seen[r.ID] = struct{}{}
		rows = append(rows, r)
	}
	return rows
}

func rawField(raw json.RawMessage, key string) (json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, false
	}
	v, ok := fields[key]
	return v, ok
}

func (h *hubTodos) Get(ctx context.Context, id string) (todoRow, error) {
	if !todoIDPattern.MatchString(id) {
		return todoRow{}, errTodoGone
	}
	if h.currentMode() == modeLegacy {
		return h.getLegacy(ctx, id)
	}
	return h.getSplit(ctx, id)
}

func (h *hubTodos) getLegacy(ctx context.Context, id string) (todoRow, error) {
	var out struct {
		Todo todoRow `json:"todo"`
	}
	if err := h.read(ctx, "/api/v1/todos/"+id, &out); err != nil {
		return todoRow{}, err
	}
	if out.Todo.ID != id {
		return todoRow{}, errTodoLater
	}
	out.Todo.source = sourceLegacy
	return out.Todo, nil
}

// getSplit reads a Core task detail first. A business 404 there is only "not a task"; the
// personal collection is then read, and only an answer without the id on both sides is gone.
func (h *hubTodos) getSplit(ctx context.Context, id string) (todoRow, error) {
	var out struct {
		Task todoRow `json:"task"`
	}
	_, err := h.get(ctx, "/api/v1/tasks/"+id, &out)
	if err == nil {
		if out.Task.ID != id {
			return todoRow{}, errTodoLater
		}
		out.Task.source = sourceTask
		return out.Task, nil
	}
	var he *ext.HubHTTPError
	if errors.As(err, &he) {
		if ext.ExtensionRouteAbsent(he.StatusCode, he.Code, he.Message, he.Body) {
			h.setMode(modeLegacy)
			return h.getLegacy(ctx, id)
		}
		if he.StatusCode != http.StatusNotFound {
			return todoRow{}, hubWriteErrorCtx(ctx, err)
		}
	} else {
		return todoRow{}, errTodoLater
	}
	rows, _, perr := h.personalRows(ctx)
	if perr != nil {
		if ext.IsExtensionRouteAbsent(perr) {
			h.setMode(modeLegacy)
			return h.getLegacy(ctx, id)
		}
		return todoRow{}, hubWriteErrorCtx(ctx, perr) // cannot confirm absence: not gone
	}
	for _, r := range rows {
		if r.ID == id {
			if r.ScheduleOnly {
				r.source = sourceTask
			}
			return r, nil
		}
	}
	return todoRow{}, errTodoGone
}

// CreateFromIssue makes the to-do of a Linear issue. The hub keeps one to-do per source key,
// so repeating it after a lost answer returns the first one.
func (h *hubTodos) CreateFromIssue(ctx context.Context, issueID, title, notes string) (string, error) {
	res, err := h.sdk.CreateSourceTodo(ctx, ext.SourceTodoRequest{Source: "linear", SourceKey: issueID, Title: title, Notes: notes})
	if err != nil {
		return "", hubWriteErrorCtx(ctx, err)
	}
	if res.TodoID == "" {
		return "", errTodoLater
	}
	return res.TodoID, nil
}

// UpdatePersonal goes through the personal checklist's own route, which refuses a plain task. That
// route belongs to an optional module; on a hub without it the to-do itself is edited, which the
// caller has just read to be a personal one, and only if it is still as it was read.
func (h *hubTodos) UpdatePersonal(ctx context.Context, row todoRow, title *string, done *bool) error {
	_, err := h.sdk.UpdatePersonalTodoItem(ctx, row.ID, ext.UpdatePersonalTodoItemRequest{Title: title, Done: done})
	if !ext.IsExtensionRouteAbsent(err) {
		return hubWriteErrorCtx(ctx, err)
	}
	change := map[string]any{}
	if title != nil {
		change["title"] = *title
	}
	if done != nil {
		change["done"] = *done
	}
	return h.edit(ctx, row, change)
}

func (h *hubTodos) OpenWork(ctx context.Context, id string) (bool, error) {
	list, err := h.sdk.ListPersonalTodoItems(ctx)
	if ext.IsExtensionRouteAbsent(err) {
		return false, nil // the module that hands over from the checklist is off
	}
	if err != nil {
		return false, hubLater(ctx)
	}
	for _, item := range list.Items {
		if item.ID != id {
			continue
		}
		// What was handed to a conversation or an Agent has no end on record.
		var handed []json.RawMessage
		if len(item.Handoffs) > 0 && json.Unmarshal(item.Handoffs, &handed) != nil {
			return false, errTodoLater
		}
		if len(handed) > 0 {
			return true, nil
		}
		var linked []struct{ Phase string }
		if len(item.LinkedTasks) > 0 && json.Unmarshal(item.LinkedTasks, &linked) != nil {
			return false, errTodoLater
		}
		for _, task := range linked {
			if task.Phase != "done" && task.Phase != "cancelled" {
				return true, nil
			}
		}
		return false, nil
	}
	return true, nil // not on the checklist: leave it to Persona
}

// NoteLink records the issue on the to-do as an outcome, once per ref however often it runs.
// New hubs take the Core task decisions route; a hub speaking the legacy ledger keeps the old
// method, and a strict route-absence answer switches the rest of the process to it.
func (h *hubTodos) NoteLink(ctx context.Context, todoID, issueID, text string) error {
	req := ext.TaskOutcomeRequest{Question: "Linear", Choice: text, Ref: "linear-sync:" + issueID}
	if h.currentMode() == modeLegacy {
		_, err := h.sdk.RecordTodoOutcome(ctx, todoID, ext.TodoOutcomeRequest{
			Question: req.Question, Choice: req.Choice, Ref: req.Ref,
		})
		return hubWriteErrorCtx(ctx, err)
	}
	_, err := h.sdk.RecordTaskOutcome(ctx, todoID, req)
	if ext.IsExtensionRouteAbsent(err) {
		h.setMode(modeLegacy)
		_, err = h.sdk.RecordTodoOutcome(ctx, todoID, ext.TodoOutcomeRequest{
			Question: req.Question, Choice: req.Choice, Ref: req.Ref,
		})
	}
	return hubWriteErrorCtx(ctx, err)
}

func hubWriteErrorCtx(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	mapped := hubWriteError(err)
	if errors.Is(mapped, errTodoLater) {
		if ce := ctx.Err(); ce != nil {
			return fmt.Errorf("%w: %w", errTodoLater, ce)
		}
	}
	return mapped
}

// hubWriteError keeps apart what the hub refused (nothing changed) from what may have happened,
// and drops the transport's own words, which could name the hub's address.
func hubWriteError(err error) error {
	if err == nil {
		return nil
	}
	var he *ext.HubHTTPError
	if errors.As(err, &he) {
		switch {
		case he.StatusCode == http.StatusGone: // a source key whose to-do the owner deleted
			return errTodoGone
		case he.StatusCode == http.StatusUnauthorized || he.StatusCode == http.StatusForbidden || he.StatusCode == http.StatusRequestTimeout || he.StatusCode == http.StatusTooManyRequests:
			return errTodoLater // about the caller or a timeout, not a definite refusal
		case he.StatusCode >= 400 && he.StatusCode < 500:
			return fmt.Errorf("%w (HTTP %d)", errTodoRefused, he.StatusCode)
		}
	}
	return errTodoLater
}
