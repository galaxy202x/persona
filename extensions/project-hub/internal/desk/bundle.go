package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Send only display fields to the page; never pass raw Hub responses, idempotency receipts, or previous values from writeback history to scripts.
type projectCard struct {
	RecentOutcomes   int    `json:"recent_outcomes"`
	NeedsDecision    int    `json:"needs_decision"`
	CharterReady     int    `json:"charter_ready"`
	CharterTotal     int    `json:"charter_total"`
	TargetsTotal     int    `json:"targets_total"`
	TargetsAchieved  int    `json:"targets_achieved"`
	RoutinesEnabled  int    `json:"routines_enabled"`
	RoutinesFailing  int    `json:"routines_failing"`
	LeaderBound      bool   `json:"leader_bound"`
	LeaderTitle      string `json:"leader_title"`
	LeaderMachine    string `json:"leader_machine"`
	LeaderSession    string `json:"leader_session"`
	LeaderDirectPath string `json:"leader_direct_path,omitempty"`
	LeaderReached    string `json:"leader_reached"`
	ActiveAgents     int    `json:"active_agents"`

	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Goal             string   `json:"goal"`
	Status           string   `json:"status"`
	Category         string   `json:"category,omitempty"`
	Pinned           bool     `json:"pinned,omitempty"`
	LinkedKBProjects []string `json:"linked_kb_projects"`
	Autonomous       bool     `json:"autonomous"`
	Policy           string   `json:"policy"`
	Machine          string   `json:"machine,omitempty"`
	Leader           string   `json:"leader,omitempty"`
	Total            int      `json:"total"`
	Done             int      `json:"done"`
	Waiting          int      `json:"waiting"`
	Waits            int      `json:"waits"`
	Running          int      `json:"running"`
	Pending          int      `json:"pending"`
	AgentsTotal      int      `json:"agents_total"`
	AgentsActive     int      `json:"agents_active"`
	Delivered        int      `json:"delivered"`
	BlockedMinutes   int      `json:"blocked_minutes"`
	Anomalies        int      `json:"anomalies"`
	QueueOpen        int      `json:"queue_open"`
	ATCQueued        int      `json:"atc_queued"`
}
type homeData struct {
	RecentOutcomesTotal  int `json:"recent_outcomes_total"`
	NeedsDecisionTotal   int `json:"needs_decision_total"`
	RoutinesEnabledTotal int `json:"routines_enabled_total"`
	RoutinesFailingTotal int `json:"routines_failing_total"`

	Projects           []projectCard `json:"projects"`
	UrgentReviews      []dto         `json:"urgent_reviews"`
	Active             int           `json:"active"`
	Doing              int           `json:"doing"`
	Waiting            int           `json:"waiting"`
	Running            int           `json:"running"`
	Unassigned         int           `json:"unassigned"`
	Pending            int           `json:"pending"`
	DeliveredTotal     int           `json:"delivered_total"`
	ActiveTeamTotal    int           `json:"active_team_total"`
	BlockedWaitMinutes int           `json:"blocked_wait_minutes"`
	AnomalyTotal       int           `json:"anomaly_total"`
	QueueOpenTotal     int           `json:"queue_open_total"`
	Warning            string        `json:"warning"`
	Limited            bool          `json:"limited"`
	UIPrefs            store.UIPrefs `json:"ui_prefs"`
	MinutesSync        dto           `json:"minutes_sync"`
}

func activeAgent(a ext.TodoAgent) bool {
	return a.ReleasedAt == nil && a.DismissedAt == nil && a.StartError == "" && a.SessionID != ""
}
func (o *op) home(cat Catalog) (homeData, error) {
	h := homeData{Projects: []projectCard{}, UrgentReviews: []dto{}, UIPrefs: o.Desk.uiPrefs(), MinutesSync: o.minutesSyncDTO()}
	if e := o.all(); e != nil {
		return h, e
	}
	if e := o.load(); e != nil {
		return h, e
	}
	h.Limited = o.closedLimited
	if o.recentWarning() {
		h.Warning = o.state.LastWarning
	}
	index := map[string]int{}
	for _, entry := range o.entries {
		p := o.state.Projects[entry.ID]
		if p.Status == "active" {
			h.Active++
		}
		card := projectCard{
			ID: p.ID, Name: p.Name, Status: p.Status,
			Category:         p.Category,
			Pinned:           p.Pinned,
			Goal:             clip(first(p.Goal, p.Summary, p.Note), 200),
			LinkedKBProjects: nonNil(p.LinkedKBProjects),
			Autonomous:       p.Settings.Autonomous,
			Policy:           p.Settings.Policy,
			Machine:          p.Settings.Machine,
			Leader:           p.Settings.Leader,
			Waits:            len(p.Waits),
		}
		tv := o.buildTeamView(project{p}, cat)
		digest := o.digest(project{p}, tv)
		leader := o.leaderStatus(project{p}, cat)
		card.LeaderBound, card.LeaderTitle, card.LeaderMachine, card.LeaderSession, card.LeaderDirectPath = leader.Bound, leader.Title, leader.Machine, leader.Session, leader.DirectPath
		if leader.Progress != nil {
			card.LeaderReached = oneLine(leader.Progress.Reached, 180)
		}
		charter := charterView(p.Profile, false)
		card.CharterReady, card.CharterTotal = charter.ReadyCount, charter.TotalCount
		card.TargetsTotal = len(p.Targets)
		for _, target := range p.Targets {
			if target.Status == "achieved" {
				card.TargetsAchieved++
			}
		}
		card.RecentOutcomes, card.NeedsDecision, card.ActiveAgents = len(digest.Outcomes), digest.Metrics["needs_decision"], len(digest.ActiveThreads)
		card.RoutinesEnabled, card.RoutinesFailing = routineCounts(project{p})
		h.RecentOutcomesTotal += card.RecentOutcomes
		h.NeedsDecisionTotal += card.NeedsDecision
		h.RoutinesEnabledTotal += card.RoutinesEnabled
		h.RoutinesFailingTotal += card.RoutinesFailing
		card.AgentsTotal = tv.Metrics.TotalAgents
		card.AgentsActive = tv.Metrics.ActiveTeamSize
		card.Delivered = tv.Metrics.DeliveredCount
		card.BlockedMinutes = tv.Metrics.BlockedWaitMinutes
		card.Anomalies = tv.Metrics.AnomalyCount
		card.QueueOpen = tv.Metrics.QueueOpenCount
		card.ATCQueued = tv.Metrics.ATCQueuedCount
		h.DeliveredTotal += tv.Metrics.DeliveredCount
		h.ActiveTeamTotal += tv.Metrics.ActiveTeamSize
		h.BlockedWaitMinutes += tv.Metrics.BlockedWaitMinutes
		h.AnomalyTotal += tv.Metrics.AnomalyCount
		h.QueueOpenTotal += tv.Metrics.QueueOpenCount
		for _, group := range [][]Decision{digest.Decisions.Permissions, digest.Decisions.Blockers} {
			for _, dec := range group {
				if len(h.UrgentReviews) >= 12 {
					break
				}
				h.UrgentReviews = append(h.UrgentReviews, dto{"project": p.ID, "project_name": p.Name, "id": dec.ID, "kind": dec.Kind, "agent": dec.Agent, "node": dec.Node, "title": dec.Title, "text": dec.Summary, "native_only": dec.NativeOnly})
			}
		}
		for _, run := range p.Runs {
			if run.State == "运行中" {
				card.Running++
				h.Running++
			}
		}
		index[p.ID] = len(h.Projects)
		h.Projects = append(h.Projects, card)
	}
	todoByID := map[string]ext.Todo{}
	for _, t := range o.ts {
		todoByID[t.ID] = t
	}
	for id, p := range o.state.Projects {
		for _, q := range p.Pending {
			if isActionableProposal(q, todoByID, o.state.NodeProject) {
				h.Pending++
				if id != "" {
					h.Projects[index[id]].Pending++
				}
			}
		}
	}
	for _, t := range o.ts {
		state := graph.State(t)
		idx, ok := index[o.state.NodeProject[t.ID]]
		if !ok {
			if state != "已完成" {
				h.Unassigned++
			}
			continue
		}
		c := &h.Projects[idx]
		c.Total++
		switch state {
		case "已完成":
			c.Done++
			continue
		case "等你拍板":
			c.Waiting++
			h.Waiting++
		case "进行中":
			h.Doing++
		}
		for _, a := range t.Agents {
			if activeAgent(a) {
				c.Running++
				h.Running++
			}
		}
	}
	return h, nil
}

type dto = map[string]any

func (o *op) pendingFor(p *store.Project) []dto {
	todoByID := map[string]ext.Todo{}
	for _, t := range o.ts {
		todoByID[t.ID] = t
	}
	list := []dto{}
	for _, q := range p.Pending {
		if isActionableProposal(q, todoByID, o.state.NodeProject) || q.Kind == "draft" && q.Status == "confirmed" {
			list = append(list, dto{"project": p.ID, "id": q.ID, "kind": q.Kind, "title": q.Title, "text": q.Text, "ref": q.Ref, "node": q.Node, "parent": q.Parent, "source": q.Source, "status": q.Status, "at": q.At})
		}
	}
	slices.Reverse(list)
	return list
}
func profileDTO(projectData project) dto {
	p := responseProfile(projectData.Profile)
	refs := []args{}
	for _, r := range p.ExternalRefs {
		refs = append(refs, args{"id": r.ID, "kind": r.Kind, "url": r.URL, "label": r.Label})
	}
	return dto{"charter": charterConfig(p), "id": p.ID, "name": p.Name, "goal": p.Goal, "note": p.Note, "status": p.Status, "category": p.Category, "pinned": p.Pinned, "aliases": p.Aliases, "keywords": p.Keywords, "people": p.People, "chats": p.Chats, "dirs": p.Dirs, "linked_kb_projects": p.LinkedKBProjects, "external_refs": refs, "created_at": p.CreatedAt, "updated_at": p.UpdatedAt}
}
func settingsDTO(s store.Settings) dto {
	s = responseSettings(s)
	return dto{
		"machine": s.Machine, "launcher": s.Launcher, "leader": s.Leader,
		"leader_machine": s.LeaderMachine, "leader_session": s.LeaderSession,
		"leader_auto_supervise": s.LeaderAutoSupervise,
		"policy":                s.Policy, "redlines": s.Redlines, "repos": s.Repos, "contacts": s.Contacts,
		"locked": s.Locked, "autonomous": s.Autonomous, "since": s.Since,
	}
}
func syncHistory(p project) []dto {
	history := []map[string]any{}
	for i := len(p.KBSyncHistory) - 1; i >= 0; i-- {
		h := p.KBSyncHistory[i]
		history = append(history, map[string]any{"id": h.ID, "target": h.Target, "fields": nonNil(h.Fields), "at": h.At, "ignored": nonNil(h.Ignored), "undone": h.Undone, "mode": h.UndoMode})
	}
	return history
}

func (o *op) workspace(p project, history bool, viewScope string) (any, error) {
	fullScope := history || strings.EqualFold(strings.TrimSpace(viewScope), "all")
	if err := o.load(); err != nil {
		return nil, err
	}
	_ = o.all()
	o.includeParents(p.ID)
	cat := o.loadCatalog(true, fullScope)
	if history && slices.Contains(cat.Degraded, "sessions") {
		return nil, errors.New("未能获取完整会话历史，请稍后重试")
	}
	sessByKey := map[string]SessionOption{}
	for _, s := range cat.Sessions {
		sessByKey[s.Machine+"/"+s.Session] = s
	}
	machName := map[string]string{}
	for _, m := range cat.Machines {
		machName[m.ID] = m.Name
	}
	materials := map[string]int{}
	for _, r := range p.Records {
		if r.Status == "active" {
			materials[r.Node]++
		}
	}
	done := map[string]bool{}
	for _, t := range o.ts {
		done[t.ID] = graph.State(t) == "已完成"
	}
	nodes := []map[string]any{}
	for _, t := range o.ts {
		if o.state.NodeProject[t.ID] != p.ID {
			continue
		}
		agents := []dto{}
		for _, a := range t.Agents {
			if activeAgent(a) {
				info := dto{
					"machine":      a.MachineID,
					"machine_name": first(machName[a.MachineID], a.MachineID),
					"session":      a.SessionID,
					"title":        a.Title,
				}
				if s, ok := sessByKey[a.MachineID+"/"+a.SessionID]; ok {
					info["state"] = s.State
					info["launcher"] = s.Launcher
					info["model"] = s.Model
					info["starting"] = s.Starting
					info["start_error"] = s.StartError
					info["turn_error"] = s.TurnError
					info["pending_interactions"] = s.PendingInteractions
					info["updated_at"] = s.Updated
					if s.Title != "" {
						info["title"] = s.Title
					}
				}
				agents = append(agents, info)
			}
		}
		progress := 0
		wait, hasWait := p.Waits[t.ID]
		ready := !hasWait && len(t.PrerequisiteBlockers) == 0 && !done[t.ID] && len(agents) == 0 && graph.State(t) == "进行中"
		if done[t.ID] {
			progress = 100
		} else if len(t.After) > 0 {
			doneParents := 0
			for _, id := range t.After {
				if o.state.NodeProject[id] == p.ID && done[id] {
					doneParents++
				} else {
					ready = false
				}
			}
			progress = 100 * doneParents / len(t.After)
		}
		due := t.DueDate
		if t.DueAt != nil {
			due = t.DueAt.Format(time.RFC3339)
		}
		nodeItem := map[string]any{
			"id": t.ID, "title": t.Title, "notes": t.Notes, "after": nonNil(t.After), "part_of": t.PartOf,
			"state": graph.State(t), "due": due, "track": p.Membership[t.ID],
			"revision": store.Hash(t, p.Membership[t.ID]), "agents": agents,
			"materials": materials[t.ID], "progress": progress, "ready": ready,
			"pr_url": t.PRURL, "done_reason": t.DoneReason, "done_by": t.DoneBy,
		}
		if hasWait {
			nodeItem["wait"] = waitDTO(wait, o.nowAt)
		}
		nodes = append(nodes, nodeItem)
	}
	var updated string
	if !p.SummaryAt.IsZero() {
		updated = p.SummaryAt.Format(time.RFC3339)
	}
	tracks := []args{}
	for _, tr := range p.Tracks {
		tracks = append(tracks, args{"id": tr.ID, "name": tr.Name, "policy": tr.Policy, "promoted_from": tr.PromotedFrom})
	}
	jobs := []dto{}
	for _, j := range p.Jobs {
		jobs = append(jobs, dto{"id": j.ID, "preset": j.Preset, "title": j.Title, "rule": j.Rule, "kind": j.Kind, "task": j.Task, "alert": j.Alert, "machine": j.Machine, "launcher": j.Launcher, "enabled": j.Enabled, "next": j.Next})
	}
	runs := []dto{}
	for _, r := range p.Runs[max(0, len(p.Runs)-40):] {
		runs = append(runs, dto{"id": r.ID, "job": r.Job, "title": r.Title, "state": r.State, "text": r.Text, "machine": r.Machine, "session": r.Session, "alert": r.Alert, "started": r.Started, "millis": r.Millis})
	}
	projects := []args{}
	for _, entry := range o.entries {
		projects = append(projects, args{"id": entry.ID, "name": entry.Name, "status": entry.Status})
	}
	layout := p.Layout
	if layout == nil {
		layout = map[string]store.Point{}
	}
	leaderStat := o.leaderStatus(p, cat)
	team := o.buildTeamView(p, cat)
	shownTeam := team
	if !fullScope {
		// 0.9.0 raises the default global evolution view limit to 120 nodes instead of truncating at 20; view_scope=all / include_history=true returns the full set.
		shownTeam = limitTeam(team, false, 120)
	}
	return dto{"profile": profileDTO(p), "settings": settingsDTO(p.Settings), "leader_status": leaderStat,
		"team": shownTeam, "digest": o.digest(p, team), "charter": charterView(p.Profile, true), "targets": nonNil(p.Targets), "routine_presets": RoutinePresets(),
		"revision": store.Hash(p.Profile, p.Settings),
		"summary":  p.Summary, "summary_at": updated, "tracks": tracks, "nodes": nodes, "layout": layout, "records": nonNil(p.Records),
		"jobs": jobs, "runs": runs, "pending": o.pendingFor(p.Project), "history": syncHistory(p),
		"catalog": cat.web(o.nowAt), "projects": projects, "limited": o.closedLimited, "ui_prefs": o.Desk.uiPrefs(),
		"minutes_sync": o.minutesSyncDTO()}, nil
}
func (o *op) query(name string, a args) (any, error) {
	switch name {
	case "home":
		return o.home(o.summaryCatalog())
	case "usage_stats":
		return o.Desk.usageStats(), nil
	case "catalog":
		return o.catalog().web(o.nowAt), nil
	case "preview":
		return o.previewData()
	case "queue":
		if e := o.all(); e != nil {
			return nil, e
		}
		_ = o.load()
		list := []dto{}
		if p := o.state.Projects[""]; p != nil {
			list = append(list, o.pendingFor(p)...)
		}
		projects := []args{}
		for _, entry := range o.entries {
			projects = append(projects, args{"id": entry.ID, "name": entry.Name, "status": entry.Status})
			list = append(list, o.pendingFor(o.state.Projects[entry.ID])...)
		}
		return map[string]any{"pending": list, "projects": projects}, nil
	case "unassigned":
		if err := o.load(); err != nil {
			return nil, err
		}
		nodes := []args{}
		for _, t := range o.ts {
			if o.state.NodeProject[t.ID] == "" && graph.State(t) != "已完成" {
				nodes = append(nodes, args{"id": t.ID, "title": t.Title})
			}
		}
		return map[string]any{"nodes": nodes}, nil
	case "kb_projects":
		// Triggered only by the relation picker; do not fetch details for every project.
		entries, e := o.c.List(o, "projects", "")
		if e != nil {
			return nil, fmt.Errorf("%w: %w", errKBRead, e)
		}
		projects := []args{}
		for _, x := range entries {
			if strings.Contains(strings.ToLower(x.Name+" "+x.ID), strings.ToLower(a["search"])) {
				projects = append(projects, args{"id": x.ID, "name": x.Name})
			}
		}
		return map[string]any{"projects": projects}, nil
	case "workspace", "context", "node_evidence", "agent_evidence", "leader_conversation", "kb_writeback_preview":
		p, e := o.profile(a["project"])
		if e != nil {
			return nil, e
		}
		if name == "workspace" {
			return o.workspace(p, a["include_history"] == "true", a["view_scope"])
		}
		if name == "leader_conversation" {
			return o.leaderConversation(p, a)
		}
		if name == "node_evidence" {
			return o.nodeEvidence(p, a["node"])
		}
		if name == "agent_evidence" {
			return o.agentEvidence(p, a["agent"])
		}
		if name == "kb_writeback_preview" {
			diff, err := o.writebackPreview(p, a["target"])
			diff.Before = responseKBValues(diff.Before)
			diff.After = responseKBValues(diff.After)
			diff.Fields, diff.Protected = nonNil(diff.Fields), nonNil(diff.Protected)
			return diff, err
		}
		var t ext.Todo
		if id := a["node"]; id != "" {
			n, err := o.node(p, id)
			if err != nil {
				return nil, err
			}
			t = *n
			if a["next"] == "true" {
				t = ext.Todo{After: []string{id}, Title: a["title"], Notes: a["notes"]}
			}
		}
		text, e := o.bundle(p, t)
		return args{"text": text}, e
	default:
		return nil, ext.Unsupported("未声明的页面查询")
	}
}

func bundleArgs(raw json.RawMessage, limit int) (args, error) {
	a := args{}
	if len(raw) == 0 {
		return a, nil
	}
	var fields map[string]any
	if len(raw) >= limit || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, ext.Unsupported("参数过大或格式错误")
	}
	for k, v := range fields {
		s, ok := v.(string)
		if !ok {
			return nil, ext.Unsupported("参数需为字符串字典")
		}
		a[k] = s
	}
	return a, nil
}

// Chunk large responses on UTF-8 boundaries, recomputing and checking the version each time to avoid stitching an inconsistent cross-refresh DAG.
func queryPage(data any, a args) (*wire.UIQueryResult, error) {
	b, e := json.Marshal(data)
	if e != nil {
		return nil, ext.Unsupported("无法编码查询结果")
	}
	if len(b) < 510<<10 && a["cursor"] == "" {
		return &wire.UIQueryResult{Data: b}, nil
	}
	version := store.Hash(string(b))
	start := 0
	if v := a["cursor"]; v != "" {
		start, e = strconv.Atoi(v)
		if e != nil || start < 0 || start >= len(b) || !utf8.RuneStart(b[start]) || version != a["version"] {
			return nil, ext.Unsupported("数据已变更，请重新加载")
		}
	}
	end := min(start+(220<<10), len(b))
	next := ""
	if end < len(b) {
		for !utf8.RuneStart(b[end]) {
			end--
		}
		next = strconv.Itoa(end)
	}
	chunk, _ := json.Marshal(args{"chunk": string(b[start:end]), "version": version, "next": next})
	return &wire.UIQueryResult{Data: chunk}, nil
}
func (d *Desk) Query(ctx context.Context, r *ext.QueryRequest) (*wire.UIQueryResult, error) {
	a, e := bundleArgs(r.Params, 64<<10)
	if e != nil {
		return nil, e
	}
	if r.Query == "usage_stats" {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return queryPage(d.usageStats(), a)
	}
	var data any
	e = d.with(ctx, false, func(o *op) error { var err error; data, err = o.query(r.Query, a); return err })
	if e != nil {
		return nil, ext.Unsupported(publicError(e))
	}
	return queryPage(data, a)
}

var bundleCommands = map[string]string{
	"refresh_summary": "summary", "add_record": "record", "promote_record": "promote", "approve": "approve", "dismiss": "dismiss",
	"save_job": "job", "toggle_job": "toggle", "run_job": "run", "delete_job": "delete",
}

func (o *op) invoke(action string, a args) (string, error) {
	switch action {
	case "create_project":
		delete(a, "revision")
		a["action"] = "create"
		return o.projectAction(a)
	case "save_target", "delete_target":
		a["action"] = action
		return o.projectAction(a)
	case "save_charter":
		for k := range a {
			if k != "project" && k != "revision" && !slices.Contains(strings.Fields(charterFields), k) {
				return "", errors.New("未知项目原则字段")
			}
		}
		p, err := o.profile(a["project"])
		if err != nil {
			return "", err
		}
		if len(a) == 1 || len(a) == 2 && a["revision"] != "" {
			return "", errors.New("请填写至少一个项目原则路径")
		}
		return p.ID, o.settings(p, a)
	case "scan_minutes":
		res, err := o.scanWithSummary()
		if err != nil {
			return "", err
		}
		return toJSON(res), nil
	case "approve", "dismiss":
		if a["project"] == "" {
			return o.resolve(project{o.state.For("")}, action, a)
		}
	}
	p, e := o.profile(a["project"])
	if e != nil {
		return "", e
	}
	switch action {
	case "archive_project":
		return p.ID, o.settings(p, args{"status": "archived"})
	case "update_project":
		if strings.TrimSpace(a["status"]) == "archived" && p.Status != "archived" {
			return "", errors.New("请使用归档操作")
		}
		rev := a["revision"]
		delete(a, "revision")
		a["action"] = "update"
		if err := checkProjectArgs(a); err != nil {
			return "", err
		}
		a["revision"] = rev
		return p.ID, o.settings(p, a)
	case "kb_writeback_apply", "kb_writeback_undo", "kb_put_doc":
		return o.writeback(p, action, a)
	case "run_verify":
		return o.runVerify(p, a)
	case "spawn_leader":
		return o.spawnLeader(p, a)
	case "nudge_leader":
		return o.nudgeLeader(p, a["prompt"], first(a["reason"], "手动跟进"), false)
	case "sync_leader_progress":
		return o.syncLeaderProgress(p)
	case "infer_relations":
		n, err := o.inferProjectRelations(p, 6, 4*time.Second)
		if err != nil {
			return "", err
		}
		return toJSON(dto{"project": p.ID, "inferred": n}), nil
	case "add_agent_node":
		if a["after_agent"] != "" || strings.TrimSpace(a["session"]) == "" || strings.TrimSpace(a["machine"]) == "" {
			return "", errors.New("只可收录已有会话")
		}
		return o.addAgentNode(p, a)
	case "remove_agent_node":
		return o.removeAgentNode(p, a)
	case "launch_team_agent":
		delete(a, "after_agent")
		delete(a, "resource")
		return o.launchTeamAgent(p, a)
	case "accept_agent":
		return o.acceptAgent(p, a)
	case "reject_agent":
		return o.rejectAgent(p, a)
	case "resolve_interaction":
		return o.resolveInteraction(p, a)
	case "halt_agent":
		return o.haltAgent(p, a)
	case "send_team_agent":
		return o.sendTeamAgent(p, a)
	case "save_agent_wait":
		return o.saveAgentWait(p, a)
	case "pin_project":
		if v, ok := a["pinned"]; ok {
			p.Pinned = v == "true"
		} else {
			p.Pinned = !p.Pinned
		}
		if cat, ok := a["category"]; ok && (cat == "" || cat == "warroom" || cat == "patrol") {
			p.Category = cat
		}
		p.Profile.UpdatedAt = o.nowAt
		return p.ID, nil
	case "toggle_inject":
		r := findRecord(p, a["record"])
		if r == nil || r.Status != "active" || r.Node != "" {
			return "", errors.New("只能切换有效的项目级材料")
		}
		r.Inject = !r.Inject
		return r.ID, nil
	case "add_record":
		a["source_type"] = "manual"

	}
	cmd, ok := bundleCommands[action]
	if !ok {
		return "", errors.New("未声明的页面操作")
	}
	return o.command(p, cmd, a)
}
func (d *Desk) BundleAction(ctx context.Context, r *ext.UIRequest) (*wire.UIBundleActionResult, error) {
	a, e := bundleArgs(r.Params, 16<<10)
	if e != nil {
		return nil, e
	}
	// Write local-only telemetry and view preferences to a separate usage.json: never touch state.json or trigger a full invalidate.
	switch r.Action {
	case "track_usage", "save_ui_prefs", "clear_usage_stats":
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var id string
		var err error
		toast := ""
		switch r.Action {
		case "track_usage":
			id, err = d.trackUsage(a)
		case "save_ui_prefs":
			id, err = d.saveUIPrefs(a)
		case "clear_usage_stats":
			id, err = d.clearUsageStats(a)
			toast = "已清空本地使用统计"
		}
		if err != nil {
			return nil, ext.Unsupported(publicError(err))
		}
		b, _ := json.Marshal(args{"id": id})
		return &wire.UIBundleActionResult{Toast: toast, Data: b}, nil
	}
	var id string
	e = d.with(ctx, true, func(o *op) error { var err error; id, err = o.invoke(r.Action, a); return err })
	if e != nil {
		return nil, ext.Unsupported(publicError(e))
	}
	toast := "已处理"
	out := dto{"id": id}
	switch r.Action {
	case "scan_minutes":
		var sr ScanResult
		if json.Unmarshal([]byte(id), &sr) == nil {
			if sr.Summary != "" {
				toast = sr.Summary
			}
			out["scan"] = sr
		}
	case "spawn_leader":
		var sp map[string]any
		if json.Unmarshal([]byte(id), &sp) == nil {
			out["result"] = sp
			if pinned, _ := sp["pinned"].(bool); pinned {
				toast = "方向主管已创建并在 Persona 侧边栏置顶"
			} else if note, _ := sp["pin_note"].(string); note != "" {
				toast = note
			}
		}
	case "infer_relations":
		toast = ""
		var ir map[string]any
		if json.Unmarshal([]byte(id), &ir) == nil {
			out["result"] = ir
		}
	}
	b, _ := json.Marshal(out)
	return &wire.UIBundleActionResult{Toast: toast, Data: b}, nil
}
