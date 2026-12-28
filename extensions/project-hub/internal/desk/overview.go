package desk

import (
	"errors"
	"slices"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func (o *op) overview(a args) (string, error) {
	if a["project"] == "" {
		cat := o.loadCatalog(a["include_catalog"] == "true", false)
		h, err := o.home(cat)
		if err != nil {
			return "", err
		}
		projects := []dto{}
		for _, x := range h.Projects {
			projects = append(projects, dto{"id": x.ID, "name": x.Name, "status": x.Status, "goal": x.Goal, "leader_bound": x.LeaderBound, "recent_outcomes": x.RecentOutcomes, "needs_decision": x.NeedsDecision, "active_agents": x.ActiveAgents, "routines_enabled": x.RoutinesEnabled, "routines_failing": x.RoutinesFailing, "charter_ready": x.CharterReady, "charter_total": x.CharterTotal, "targets_total": x.TargetsTotal, "targets_achieved": x.TargetsAchieved})
		}
		if a["include_catalog"] == "true" || a["include_usage"] == "true" {
			res := dto{"projects": projects}
			if a["include_catalog"] == "true" {
				res["catalog"] = cat.compact(o.nowAt)
			}
			if a["include_usage"] == "true" {
				res["usage"] = o.Desk.usageStats()
			}
			return toJSON(res), nil
		}
		return toJSON(projects), nil
	}
	p, err := o.profile(a["project"])
	if err != nil {
		return "", err
	}
	if err = o.load(); err != nil {
		return "", err
	}
	history := a["include_history"] == "true"
	cat := o.loadCatalog(false, history)
	if history && slices.Contains(cat.Degraded, "sessions") {
		return "", errors.New("未能获取完整会话历史，请稍后重试")
	}
	team := o.buildTeamView(p, cat)
	digest := o.digest(p, team)
	leader := o.leaderStatus(p, cat)
	if pr := leader.Progress; pr != nil {
		pr.Doing = oneLine(pr.Doing, 200)
		pr.Reached = oneLine(pr.Reached, 200)
		pr.NeedsYou = oneLine(pr.NeedsYou, 200)
		pr.Links = pr.Links[:min(4, len(pr.Links))]
	}
	out := dto{"profile": profileDTO(p), "settings": settingsDTO(p.Settings), "leader_status": leader, "charter": charterView(p.Profile, a["include_charter_body"] == "true"), "targets": nonNil(p.Targets), "routines": routineSummary(p), "team": teamSummaryDTO(visibleTeam(team, history))}
	if a["include_usage"] == "true" {
		out["usage"] = o.Desk.usageStats()
	}
	// Preserve raw counts, session locations, and decision details first; explicitly expanded history, docs, or usage stats are exempt from the default summary budget.
	var text string
	for _, limit := range []int{160, 80, 40, 20, 10} {
		out["records"] = recordSummary(p.Records, limit)
		out["digest"] = digest
		text = toJSON(out)
		if history || a["include_charter_body"] == "true" || a["include_usage"] == "true" || len(text) < 16<<10 || limit == 10 {
			break
		}
		if limit <= 40 {
			out["team"] = teamSummaryDTO(limitTeam(team, false, limit/3))
		}
		for i := range digest.Outcomes {
			row := &digest.Outcomes[i]
			row.Summary = clip(row.Summary, limit/2)
		}
		digest.Outcomes = digest.Outcomes[:min(len(digest.Outcomes), limit/10)]
		digest.ActiveThreads = digest.ActiveThreads[:min(len(digest.ActiveThreads), limit/10)]
		for _, rows := range []*[]Decision{&digest.Decisions.Proposals, &digest.Decisions.Ready, &digest.Decisions.Blockers, &digest.Decisions.Permissions} {
			*rows = (*rows)[:min(len(*rows), limit/10)]
		}
		out["truncated"] = true
	}
	return text, nil
}

func recordSummary(records []*store.Record, limit int) []dto {
	out := []dto{}
	for _, r := range records {
		if r.Status != "active" {
			continue
		}
		body := clip(r.Content, limit)
		row := dto{"id": r.ID, "column": r.Column, "title": clip(r.Title, min(60, limit)), "content": body}
		if body != r.Content || row["title"] != r.Title {
			row["truncated"] = true
		}
		if r.Node != "" {
			row["node"] = r.Node
		}
		out = append(out, row)
	}
	return out
}

func routineSummary(p project) []dto {
	latest := lastRuns(p)
	out := []dto{}
	for _, j := range p.Jobs {
		row := dto{"id": j.ID, "title": clip(j.Title, 60), "rule": j.Rule, "kind": j.Kind, "preset": j.Preset, "enabled": j.Enabled, "next": j.Next, "last_run": nil}
		if r := latest[j.ID]; r != nil {
			row["last_run"] = dto{"state": r.State, "started": r.Started, "millis": r.Millis, "summary": oneLine(r.Text, 100)}
		}
		out = append(out, row)
	}
	return out
}

func teamSummaryDTO(t TeamView) dto {
	nodes, edges := []dto{}, []dto{}
	for _, n := range t.Agents {
		row := dto{"key": n.Key, "state": n.State, "title": oneLine(n.Title, 48), "role": n.Role, "updated_at": n.UpdatedAt}
		if n.Accepted {
			row["accepted"] = true
		}
		if n.Wait != nil {
			row["wait"] = n.Wait
		}
		nodes = append(nodes, row)
	}
	for _, e := range t.Edges {
		row := dto{"from": e.From, "to": e.To, "kind": e.Kind}
		if e.Status != "" {
			row["status"] = e.Status
		}
		edges = append(edges, row)
	}
	return dto{"coordinator_key": t.CoordinatorKey, "agents": nodes, "edges": edges, "archived_count": t.ArchivedCount, "has_more": t.HasMore}
}
