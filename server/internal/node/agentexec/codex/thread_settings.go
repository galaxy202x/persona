package codex

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/proto"
)

// Thinking effort of a Codex thread Persona drives through its app-server (docs/integrations/codex.md "Thinking effort"): a session listed
// from an app-server (source_kind codex_app_server) or a herdr pane joined on one (codex_daemon.go). The phone's
// messages are turn/start / turn/steer there, so the effort is the thread's own setting, not keys typed into a TUI:
//
//   - Shown: what the app-server says the thread is configured with (thread/read's reasoningEffort, every refresh, and
//     thread/settings/updated), else what its rollout last ran with, then its model's default from model/list; the
//     choices are what the thread's model takes (model/list's supportedReasoningEfforts), Codex's whole list when the
//     model is not listed.
//   - Set: thread/settings/update, which applies from the next turn whoever starts it (the TUI's too). Only an
//     app-server that answers it with -32601 (method not found: it is experimental in 0.163) gets the choice kept for
//     later (Pending): it goes with the phone's next turn/start (turn/steer takes none) and is shown as pending
//     until then. Any other failure (the connection gone, no answer in time, Codex refusing it) is
//     the phone's error, and nothing is kept for a later turn to carry.
//
// Only joined threads with a restorable native policy can change permissions (permissions.go). A pane on the
// terminal route takes its model and effort as Codex's own /model typed into its box (codex_terminal_modes.go);
// subagents and a compatible CLI keep refusing both (modes.go), and the Codex App's own chats go through the App.

// ModelChange is an explicit edit, not the configured or last-used settings.
// A model without reasoning levels clears any inherited effort on confirmation.
type ModelChange struct {
	model, effort string
	clearEffort   bool
}

// EffortChange pins the model only when writing its effort.
func EffortChange(model, effort string) ModelChange {
	if effort == "" {
		return ModelChange{}
	}
	return ModelChange{model: model, effort: effort}
}

// PlanChange validates the effective model, including an earlier queued pick.
// An unknown catalog and an explicitly empty list have different meanings.
func PlanChange(model, effort, current, previous string, pending *Pending, lookup func(string) ModelEfforts) (ModelChange, error) {
	if model != "" && !proto.ValidModelID(model) {
		return ModelChange{}, fmt.Errorf("invalid model %q", model)
	}
	next := ModelChange{model: model, effort: effort}
	if model == "" && effort == "" {
		return next, nil
	}
	queuedModel, queuedEffort := pending.Values()
	meta := lookup(cmp.Or(model, queuedModel, current))
	if effort != "" {
		return next, EffortRefusal(meta.Choices(), effort)
	}
	if meta.levels != nil {
		if len(meta.levels) == 0 {
			next.clearEffort = true
		} else if old := cmp.Or(queuedEffort, previous); old != "" && !slices.Contains(meta.levels, old) {
			next.effort = ReconcileEffort(meta)
		}
	}
	return next, nil
}

func (m ModelEfforts) Choices() []string {
	if m.levels == nil {
		return EffortLevels
	}
	return m.levels
}

// settingsUpdate is also the no-op capability probe when only threadId is set.
type settingsUpdate struct {
	ThreadID       string         `json:"threadId"`
	Model          string         `json:"model,omitempty"`
	Effort         string         `json:"effort,omitempty"`
	ApprovalPolicy string         `json:"approvalPolicy,omitempty"`
	SandboxPolicy  *sandboxPolicy `json:"sandboxPolicy,omitempty"`
}

type threadRead struct {
	ThreadID     string `json:"threadId"`
	IncludeTurns bool   `json:"includeTurns"`
}

func (u ModelChange) Params(thread string) settingsUpdate {
	return settingsUpdate{ThreadID: thread, Model: u.model, Effort: u.effort}
}

func (u ModelChange) Matches(model, effort string) bool {
	return (u.model == "" || u.model == model) && (u.effort == "" || u.effort == effort) && (!u.clearEffort || effort == "")
}

// Confirm checks the live thread, not a previous rollout or the local pick.
// The RPC result may precede application by a short interval.
func (u ModelChange) Confirm(ctx context.Context, call ModelCall, thread string) (model, effort string, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for {
		var reply struct {
			Thread struct {
				ID, Model string
				Effort    string `json:"reasoningEffort"`
			}
		}
		err := call(ctx, "thread/read", threadRead{ThreadID: thread}, &reply)
		got := reply.Thread
		if err != nil || got.ID != thread {
			return "", "", false
		}
		if u.Matches(got.Model, got.Effort) {
			return got.Model, got.Effort, true
		}
		select {
		case <-ctx.Done():
			return "", "", false
		case <-time.After(75 * time.Millisecond):
		}
	}
}

// Pending is immutable. A phone's next turn/start may carry this pick only on
// the same connection and thread after a method-not-found reply.
type Pending struct {
	change       ModelChange
	conn, thread string
	at           time.Time
}

func (p *Pending) BelongsTo(conn, thread string) bool {
	return p != nil && p.conn == conn && p.thread == thread
}

func (p *Pending) Values() (model, effort string) {
	if p == nil {
		return "", ""
	}
	return p.change.model, p.change.effort
}

func (p *Pending) Merge(conn, thread string, change ModelChange, at time.Time) *Pending {
	next := Pending{conn: conn, thread: thread, at: at}
	if p.BelongsTo(conn, thread) {
		next.change = p.change
	}
	if change.model != "" {
		next.change.model = change.model
		next.change.clearEffort = false
	}
	if change.clearEffort || change.effort != "" {
		next.change.effort = change.effort
		next.change.clearEffort = change.clearEffort
	}
	if next.change.model == "" && next.change.effort == "" {
		return nil
	}
	return &next
}

// Taken consumes only the parts actually carried by turn/start. An old
// connection completing late cannot consume a new connection's choice.
func (p *Pending) Taken(conn, thread, model, effort string) (remaining *Pending, clear bool) {
	if !p.BelongsTo(conn, thread) {
		return p, false
	}
	next := *p
	if model != "" && next.change.model == model {
		clear = next.change.clearEffort
		next.change.model = ""
		next.change.clearEffort = false
	}
	if effort != "" && next.change.effort == effort {
		next.change.effort = ""
	}
	if next.change.model == "" && next.change.effort == "" {
		return nil, clear
	}
	return &next, clear
}

// ProjectPending runs after common row decoration, which replaces pending_model
// with the terminal queue. A row must not display two competing edits.
func ProjectPending(rows []proto.Session, pick func(string) *Pending) {
	for i := range rows {
		s := &rows[i]
		if s.Agent != "codex" || s.Assistant || s.IsSubagent || s.PendingSwitchValue() != nil || s.PendingModelValue() != nil {
			continue
		}
		p := pick(s.SessionID)
		model, effort := p.Values()
		if model != "" {
			s.SetPendingChanges(nil, &proto.QueuedModel{Model: model, Effort: effort, At: p.at})
		}
		if effort != "" {
			s.PendingEffort = &effort
		}
	}
}

// TerminalEffort keeps the previous effort only if the new model advertises
// it. A bare /model resets the effort on the terminal route, unlike a native
// settings update. A listed terminal model without levels takes no effort.
func (m ModelEfforts) TerminalEffort(listed bool, effort, previous string) (string, error) {
	if effort != "" {
		levels := EffortLevels
		if listed {
			levels = m.levels
		}
		return effort, EffortRefusal(levels, effort)
	}
	if listed && slices.Contains(m.levels, previous) {
		return previous, nil
	}
	return "", nil
}

// Record applies only the fields confirmed by a readback or accepted turn.
// A model-only pick normally preserves effort; explicit absence clears it.
func Record(model, effort *string, nextModel, nextEffort string, setEffort bool) bool {
	changed := false
	if nextModel != "" && *model != nextModel {
		*model = nextModel
		changed = true
	}
	if setEffort && *effort != nextEffort {
		*effort = nextEffort
		changed = true
	}
	return changed
}

// LatestTurn reads the id and the status of a paginated thread's latest turn from its own endpoint; both are empty when
// it has none.
func LatestTurn(ctx context.Context, call ModelCall, thread string) (id, status string, err error) {
	var page struct {
		Data []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"data"`
	}
	if err = call(ctx, "thread/turns/list", codexask.LatestTurns(thread, 1, false), &page); err != nil || len(page.Data) == 0 {
		return "", "", err
	}
	return page.Data[0].ID, page.Data[0].Status, nil
}
