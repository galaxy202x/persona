package todocli

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hubclient"
)

const (
	tasksPath         = "/api/v1/tasks"
	personalItemsPath = "/api/v1/modules/personal-todos/items"
)

// ownerLedger reads the reconciled owner ledger for the terminal list/resolve
// path (#34745, W2-S4): Core Tasks requested with include=owner_rows and the
// personal-todos checklist items, merged by ID. A peer that does not serve the
// Tasks twin, or that answers an owner_rows request without the honoring marker
// (an N-1 peer ignoring the unknown parameter), falls back to the complete
// legacy /todos ledger. The personal-todos module is optional: its route being
// absent degrades to Tasks-only rather than failing the command.
func (o options) ownerLedger(ctx context.Context, c *hubclient.Client) ([]todo, error) {
	bounded := o.command == "ls" && !o.all
	tasks, honored, err := listOwnerTasks(ctx, c, bounded)
	if err != nil {
		if routePreHandlerAbsent(err) {
			return o.legacyTodos(ctx, c)
		}
		return nil, err
	}
	if !honored {
		return o.legacyTodos(ctx, c)
	}
	return o.mergeWithPersonal(ctx, c, tasks)
}

// resolveTarget resolves a single ID against the reconciled owner ledger. For
// non-bind commands that subsequently fetch or patch the canonical task route,
// an exact ID match in Core Tasks already fixes ID, manager and task domain
// (exact IDs always win in resolve and Core Tasks always own overlapping IDs in
// MergeOwnerLedger), avoiding an unnecessary personal-todos list probe that
// returns 404 when the optional personal-todos module is disabled.
func (o options) resolveTarget(ctx context.Context, c *hubclient.Client, id string) (todo, error) {
	tasks, honored, err := listOwnerTasks(ctx, c, false)
	if err != nil {
		if routePreHandlerAbsent(err) {
			listTodos, lerr := o.legacyPages(ctx, c, id)
			if lerr != nil {
				return todo{}, lerr
			}
			return resolve(listTodos, id)
		}
		return todo{}, err
	}
	if !honored {
		listTodos, lerr := o.legacyPages(ctx, c, id)
		if lerr != nil {
			return todo{}, lerr
		}
		return resolve(listTodos, id)
	}
	if o.command != "bind" {
		var matched ext.TaskSummary
		found := false
		for _, task := range tasks {
			if task.ID != id {
				continue
			}
			if !found || !task.UpdatedAt.Before(matched.UpdatedAt) {
				matched = task
				found = true
			}
		}
		if found {
			rows := ext.MergeOwnerLedger([]ext.TaskSummary{matched}, nil)
			if len(rows) == 1 {
				return ledgerTodo(rows[0]), nil
			}
		}
	}
	listTodos, err := o.mergeWithPersonal(ctx, c, tasks)
	if err != nil {
		return todo{}, err
	}
	return resolve(listTodos, id)
}

func (o options) mergeWithPersonal(ctx context.Context, c *hubclient.Client, tasks []ext.TaskSummary) ([]todo, error) {
	personal, err := listPersonalItems(ctx, c)
	if err != nil {
		if routePreHandlerAbsent(err) {
			personal = nil
		} else {
			return nil, err
		}
	}
	rows := ext.MergeOwnerLedger(tasks, personal)
	out := make([]todo, 0, len(rows))
	for _, row := range rows {
		out = append(out, ledgerTodo(row))
	}
	return out, nil
}

// listOwnerTasks pages the Core Tasks list with the owner_rows opt-in. bounded
// asks for open phases only, matching the old default ls payload; callers that
// need the whole ledger (--all and ID resolution) pass false. The marker is
// ANDed across pages: every page must prove the opt-in was honored.
func listOwnerTasks(ctx context.Context, c *hubclient.Client, bounded bool) ([]ext.TaskSummary, bool, error) {
	var tasks []ext.TaskSummary
	cursor := ""
	for {
		q := url.Values{}
		q.Set("include", ext.TaskIncludeOwnerRows)
		q.Set("limit", "200")
		if bounded {
			q.Set("filter", string(ext.TaskListFilterActive))
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var page ext.TaskListResult
		header, _, err := c.JSONHeader(ctx, http.MethodGet, tasksPath, q, maxBytes, &page)
		if err != nil {
			return nil, false, err
		}
		// Marker presence is consistent across pages (the cursor carries the
		// owner_rows discriminator); a missing marker means an N-1 peer that
		// ignored include, so the whole set is discarded for strict fallback.
		if header.Get(ext.TaskOwnerRowsHeader) != "1" {
			return nil, false, nil
		}
		tasks = append(tasks, page.Tasks...)
		if page.NextCursor == "" {
			return tasks, true, nil
		}
		cursor = page.NextCursor
	}
}

func listPersonalItems(ctx context.Context, c *hubclient.Client) ([]ext.PersonalTodo, error) {
	var result ext.PersonalTodoListResult
	if _, err := c.JSON(ctx, http.MethodGet, personalItemsPath, nil, maxBytes, &result); err != nil {
		return nil, err
	}
	return result.Items, nil
}

// Keep the open list bounded and page through history only on demand.
func (o options) legacyTodos(ctx context.Context, c *hubclient.Client) ([]todo, error) {
	return o.legacyPages(ctx, c, "")
}

func (o options) legacyPages(ctx context.Context, c *hubclient.Client, exact string) ([]todo, error) {
	q := url.Values{"limit": {"200"}}
	if o.command == "ls" && !o.all {
		q = url.Values{"closed_limit": {"1"}}
	}
	var rows []todo
	seen := map[string]bool{}
	for {
		var page struct {
			Todos []todo `json:"todos"`
			Next  string `json:"next_cursor"`
			More  bool   `json:"has_more"`
		}
		if _, err := c.JSON(ctx, http.MethodGet, todosPath, q, maxBytes, &page); err != nil {
			var e *hubclient.HTTPError
			if q.Has("limit") && !q.Has("cursor") && errors.As(err, &e) && ((e.Status == 400 && e.Code == "todos_pagination_manager_required") || (e.Status == 501 && e.Code == "todos_pagination_unsupported")) {
				// A cursor belongs to one manager. Keep all managers for ambiguous prefixes.
				q = url.Values{}
				continue
			}
			return nil, err
		}
		if page.Todos == nil {
			return nil, hubclient.ErrResponse
		}
		for i := range page.Todos {
			page.Todos[i].Domain = ext.OwnerLedgerDomainLegacy
			// A paged response is single-manager. Only an exact ID can stop early.
			if exact != "" && page.Todos[i].ID == exact && q.Has("limit") && (page.More || q.Has("cursor")) {
				return page.Todos[i : i+1], nil
			}
		}
		rows = append(rows, page.Todos...)
		if page.Next == "" && !page.More {
			return rows, nil
		}
		if page.Next == "" || seen[page.Next] || !q.Has("limit") || len(page.Todos) == 0 {
			return nil, hubclient.ErrResponse
		}
		seen[page.Next] = true
		q.Set("cursor", page.Next)
	}
}

// ledgerTodo maps one merged ledger row onto the terminal todo shape. Times are
// rendered as RFC3339 strings exactly like the legacy /todos JSON fields.
func ledgerTodo(row ext.OwnerLedgerRow) todo {
	doneAt, cancelledAt := "", ""
	if row.DoneAt != nil {
		doneAt = row.DoneAt.Format(time.RFC3339)
	}
	if row.CancelledAt != nil {
		cancelledAt = row.CancelledAt.Format(time.RFC3339)
	}
	t := todo{
		ID:          row.ID,
		Domain:      row.Domain,
		Manager:     row.Manager,
		Title:       row.Title,
		Notes:       row.Notes,
		Project:     row.Project,
		Direction:   row.DirectionName,
		DirectionID: row.DirectionID,
		DoneAt:      doneAt,
		CancelledAt: cancelledAt,
	}
	t.View.Section = assistantwire.TodoListSection(row.Section)
	return t
}

// routePreHandlerAbsent applies the strict twin-route absence predicate to a
// hubclient error. hubclient keeps the raw body and status on HTTPError so the
// same byte-for-byte protocol rule as the web twin and the ext SDK applies.
func routePreHandlerAbsent(err error) bool {
	var httpErr *hubclient.HTTPError
	if !errors.As(err, &httpErr) {
		return false
	}
	return ext.PreHandlerRouteAbsent(httpErr.Status, httpErr.Code, "", httpErr.Body)
}

// roundsPage reads one pager of conversation rounds from the canonical
// /tasks/{id}/rounds route. An absent twin (N-1 hub or Kernel gate) falls back
// to the legacy /todos/{id}/timeline page; any other error is returned. Both
// endpoints share the {rounds,more} wire shape.
func roundsPage(ctx context.Context, c *hubclient.Client, id string, q url.Values) (assistantwire.TaskRounds, error) {
	page, _, err := roundsPageForDomain(ctx, c, id, q, ext.OwnerLedgerDomainTask)
	return page, err
}

// roundsPageForDomain reads one timeline page and reports whether it used the
// N-1 legacy endpoint. Once a show discovers the absence, later pages and the
// next command's detail go directly to the legacy route.
func roundsPageForDomain(ctx context.Context, c *hubclient.Client, id string, q url.Values, domain ext.OwnerLedgerDomain) (assistantwire.TaskRounds, bool, error) {
	if domain == ext.OwnerLedgerDomainLegacy {
		page, err := legacyRoundsPage(ctx, c, id, q)
		return page, true, err
	}
	var page assistantwire.TaskRounds
	path := tasksPath + "/" + url.PathEscape(id) + "/rounds"
	_, err := c.JSON(ctx, http.MethodGet, path, q, maxBytes, &page)
	if err == nil {
		return page, false, nil
	}
	if !routePreHandlerAbsent(err) {
		return assistantwire.TaskRounds{}, false, err
	}
	page, err = legacyRoundsPage(ctx, c, id, q)
	return page, true, err
}

func legacyRoundsPage(ctx context.Context, c *hubclient.Client, id string, q url.Values) (assistantwire.TaskRounds, error) {
	var legacy assistantwire.TodoTimeline
	legacyPath := todosPath + "/" + url.PathEscape(id) + "/timeline"
	if _, err := c.JSON(ctx, http.MethodGet, legacyPath, q, maxBytes, &legacy); err != nil {
		return assistantwire.TaskRounds{}, err
	}
	return assistantwire.TaskRounds{Rounds: legacy.Rounds, More: legacy.More}, nil
}
