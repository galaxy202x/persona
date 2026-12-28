package desk

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

type Outcome struct {
	Agent     string     `json:"agent,omitempty"`
	Title     string     `json:"title"`
	Summary   string     `json:"summary"`
	TodoBadge *TodoBadge `json:"todo_badge"`
	Accepted  bool       `json:"accepted"`
	At        string     `json:"at"`
}

type Decision struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Title      string `json:"title"`
	Summary    string `json:"summary,omitempty"`
	Agent      string `json:"agent,omitempty"`
	Machine    string `json:"machine,omitempty"`
	Session    string `json:"session,omitempty"`
	NativeOnly bool   `json:"native_only,omitempty"`
	Node       string `json:"node,omitempty"`
}

type Decisions struct {
	Permissions []Decision `json:"high_risk_permissions"`
	Blockers    []Decision `json:"urgent_blockers"`
	Ready       []Decision `json:"ready_to_accept"`
	Proposals   []Decision `json:"proposals"`
}

type DigestView struct {
	Outcomes      []Outcome      `json:"outcomes"`
	Decisions     Decisions      `json:"decisions"`
	ActiveThreads []dto          `json:"active_threads"`
	Metrics       map[string]int `json:"metrics"`
}

func oneLine(s string, limit int) string { return clip(singleLine(s), limit) }

// isActionableProposal filters out pre-0.7.0 synthetic approvals (check, next dashed suggestions, and stale classify items for closed, assigned, or Q&A todos).
func isActionableProposal(q *store.Proposal, todoByID map[string]ext.Todo, nodeProject map[string]string) bool {
	if q == nil || q.Status != "pending" {
		return false
	}
	switch q.Kind {
	case "check", "next":
		return false
	case "classify":
		if q.Node == "" || strings.HasPrefix(q.Node, "todo_ask_") || nodeProject[q.Node] != "" {
			return false
		}
		if len(todoByID) > 0 {
			td, ok := todoByID[q.Node]
			if !ok || td.DoneAt != nil || td.CancelledAt != nil || graph.State(td) == "已完成" || strings.EqualFold(td.Kind, "question") {
				return false
			}
		}
	}
	return true
}

func (o *op) digest(p project, t TeamView) DigestView {
	v := DigestView{Outcomes: []Outcome{}, ActiveThreads: []dto{}, Decisions: Decisions{[]Decision{}, []Decision{}, []Decision{}, []Decision{}}}
	d := &v.Decisions
	seen := map[string]bool{}
	todoByID := map[string]ext.Todo{}
	for _, todo := range o.ts {
		todoByID[todo.ID] = todo
	}
	// Direction leaders never enter Outcomes or ready_to_accept; they appear in Permissions / Blockers only when they have unresolved Interactions of their own.
	if t.Coordinator != nil && len(t.Coordinator.Interactions) > 0 {
		cn := *t.Coordinator
		dec := Decision{ID: cn.Key, Agent: cn.Key, Title: oneLine(cn.Title, 70), Kind: cn.State}
		for _, it := range cn.Interactions {
			card := dec
			card.ID, card.Kind = it.ID, it.Kind
			if it.HighRisk || highRiskKind(it.Kind) {
				card.Machine, card.Session, card.NativeOnly = cn.Machine, cn.Session, true
				d.Permissions = append(d.Permissions, card)
			} else {
				card.Summary = oneLine(first(it.Summary, strings.Join(it.Questions, " ")), 120)
				d.Blockers = append(d.Blockers, card)
			}
		}
	}
	for i := len(t.Agents) - 1; i >= 0; i-- {
		n := t.Agents[i]
		if n.ReadOnly || n.Role == "coordinator" {
			continue
		}
		if n.State == "working" {
			v.ActiveThreads = append(v.ActiveThreads, dto{"agent": n.Key, "title": oneLine(n.Title, 64), "updated_at": n.UpdatedAt})
		}
		dec := Decision{ID: n.Key, Agent: n.Key, Title: oneLine(n.Title, 70), Kind: n.State}
		for _, it := range n.Interactions {
			card := dec
			card.ID, card.Kind = it.ID, it.Kind
			if it.HighRisk || highRiskKind(it.Kind) {
				card.Machine, card.Session, card.NativeOnly = n.Machine, n.Session, true
				d.Permissions = append(d.Permissions, card)
			} else {
				card.Summary = oneLine(first(it.Summary, strings.Join(it.Questions, " ")), 120)
				d.Blockers = append(d.Blockers, card)
			}
		}
		blocked := n.ReviewVerdict == "conflict" || len(n.Anomalies) > 0 || n.State == "error" || n.State == "needs_you"
		if n.ReviewVerdict == "conflict" || len(n.Anomalies) > 0 || blocked && len(n.Interactions) == 0 {
			if n.ReviewVerdict == "conflict" {
				dec.Kind = "conflict"
				dec.Summary = oneLine(n.ReviewSummary, 120)
			} else if len(n.Anomalies) > 0 {
				dec.Kind = n.Anomalies[0].Code
				dec.Summary = oneLine(n.Anomalies[0].Message, 120)
			}
			d.Blockers = append(d.Blockers, dec)
		}
		// If a linked native todo is already completed, canceled, or accepted, treat it as closed out and never place it in ready_to_accept.
		nativeClosed := false
		if n.TodoBadge != nil {
			if n.TodoBadge.State == "已完成" {
				nativeClosed = true
			} else if td, ok := todoByID[n.TodoBadge.ID]; ok && (td.DoneAt != nil || td.CancelledAt != nil || graph.State(td) == "已完成" || accepted(td, false)) {
				nativeClosed = true
			}
		}
		isAccepted := n.Accepted || n.State == "accepted" || nativeClosed
		todoDoneAt := ""
		if n.TodoBadge != nil {
			if td, ok := todoByID[n.TodoBadge.ID]; ok && td.DoneAt != nil && !td.DoneAt.IsZero() {
				todoDoneAt = td.DoneAt.Format(time.RFC3339)
			}
		}
		at := first(n.AcceptedAt, n.UpdatedAt, todoDoneAt, n.StartedAt)
		finished := (n.State == "idle" || n.State == "offline" || n.State == "finished") && n.LastReply != "" && !parseTimeFlex(at).Before(o.nowAt.Add(-72*time.Hour))
		if !isAccepted && n.State != "unread" && !finished {
			continue
		}
		if n.TodoBadge != nil {
			seen[n.TodoBadge.ID] = true
		}
		v.Outcomes = append(v.Outcomes, Outcome{n.Key, dec.Title, oneLine(first(n.AcceptNote, n.LastReply, n.ReviewSummary, n.Title), 220), n.TodoBadge, isAccepted, at})
		if !isAccepted && !blocked && len(n.Interactions) == 0 {
			d.Ready = append(d.Ready, dec)
		}
	}
	for _, todo := range o.ts {
		if !o.relatedTodo(p, todo) {
			continue
		}
		state := graph.State(todo)
		if accepted(todo, false) && !seen[todo.ID] {
			badge := &TodoBadge{todo.ID, oneLine(todo.Title, 70), state, todo.PRURL}
			v.Outcomes = append(v.Outcomes, Outcome{"", badge.Title, oneLine(first(todo.DoneReason, todo.Title), 220), badge, true, todo.DoneAt.Format(time.RFC3339)})
		} else if state == "等你拍板" || state == "已阻塞" {
			d.Blockers = append(d.Blockers, Decision{ID: todo.ID, Node: todo.ID, Kind: "todo", Title: oneLine(todo.Title, 70), NativeOnly: true})
		}
	}
	for i := len(p.Pending) - 1; i >= 0; i-- {
		q := p.Pending[i]
		if !isActionableProposal(q, todoByID, o.state.NodeProject) {
			continue
		}
		dec := Decision{ID: q.ID, Kind: q.Kind, Title: oneLine(q.Title, 70), Summary: oneLine(q.Text, 120), Node: q.Node}
		if q.Kind == "alarm" || q.Kind == "red" {
			dec.NativeOnly = q.Kind == "red"
			d.Blockers = append(d.Blockers, dec)
		} else {
			d.Proposals = append(d.Proposals, dec)
		}
	}
	slices.SortStableFunc(v.Outcomes, func(a, b Outcome) int { return parseTimeFlex(b.At).Compare(parseTimeFlex(a.At)) })
	v.Outcomes = v.Outcomes[:min(len(v.Outcomes), 12)]
	v.Metrics = map[string]int{"recent_outcomes": len(v.Outcomes), "needs_decision": len(d.Permissions) + len(d.Blockers) + len(d.Ready) + len(d.Proposals), "active_agents": len(v.ActiveThreads), "total_agents": len(t.Agents), "high_risk_permissions": len(d.Permissions), "urgent_blockers": len(d.Blockers), "ready_to_accept": len(d.Ready), "proposals": len(d.Proposals)}
	return v
}

// Keep active and pending sessions first, then recent batches; pre-trim counts are used for the home view and summaries.
func visibleTeam(t TeamView, history bool) TeamView {
	return limitTeam(t, history, 20)
}

func limitTeam(t TeamView, history bool, limit int) TeamView {
	if !history && len(t.Agents) > limit {
		rank := func(n TeamAgentNode) int {
			switch {
			case len(n.Interactions) > 0 || n.State == "needs_you":
				return 4
			case n.State == "working":
				return 3
			case n.State == "unread" || n.State == "error" || n.State == "waiting_dep":
				return 2
			case n.RecencyTier == "latest":
				return 1
			}
			return 0
		}
		t.Agents = slices.Clone(t.Agents)
		slices.SortStableFunc(t.Agents, func(a, b TeamAgentNode) int {
			return cmp.Or(cmp.Compare(rank(b), rank(a)), cmp.Compare(b.SortTS, a.SortTS))
		})
		t.ArchivedCount = len(t.Agents) - limit
		t.HasMore = true
		t.Agents = t.Agents[:limit]
		keep := map[string]bool{}
		for _, n := range t.Agents {
			keep[n.Key] = true
		}
		t.Edges = slices.DeleteFunc(slices.Clone(t.Edges), func(e TeamEdge) bool { return !keep[e.From] || !keep[e.To] })
	}
	return t
}

func lastRuns(p project) map[string]*store.Run {
	latest := map[string]*store.Run{}
	for _, r := range p.Runs {
		if old := latest[r.Job]; old == nil || !r.Started.Before(old.Started) {
			latest[r.Job] = r
		}
	}
	return latest
}

func routineCounts(p project) (enabled, failing int) {
	latest := lastRuns(p)
	for _, j := range p.Jobs {
		if j.Enabled {
			enabled++
		}
		if r := latest[j.ID]; r != nil && slices.Contains([]string{"异常", "失败", "已拦截", "超时待核实"}, r.State) {
			failing++
		}
	}
	return
}
