package main

import (
	"cmp"
	"slices"
)

type dependencyTask struct {
	ID              int64   `json:"id"`
	State           string  `json:"state"`
	Depth           int     `json:"depth"`
	Title           string  `json:"title,omitempty"`
	OpenBlockers    []int64 `json:"open_blockers,omitempty"`
	DoneBlockers    []int64 `json:"completed_blockers,omitempty"`
	UnknownBlockers []int64 `json:"unknown_blockers,omitempty"`
	Issue           string  `json:"coverage_issue,omitempty"`
	Omitted         int     `json:"omitted_links,omitempty"`
}

type dependencyStep struct {
	ID        int64   `json:"id"`
	NeededBy  []int64 `json:"needed_by_selected"`
	WouldFree []int64 `json:"would_directly_release"`
}

type dependencyScenario struct {
	Assumed      []int64 `json:"assumed_done"`
	WouldFree    []int64 `json:"would_directly_release"`
	StillWaiting []int64 `json:"still_blocked_or_uncertain"`
}

type dependencyReport struct {
	Scope     string              `json:"scope"`
	Partial   bool                `json:"partial"`
	Requests  int                 `json:"task_requests"`
	Depth     int                 `json:"max_depth"`
	Roots     []dependencyRoot    `json:"selected"`
	NextSteps []dependencyStep    `json:"next_steps"`
	Cycles    []blockerCycle      `json:"cycles"`
	Tasks     []dependencyTask    `json:"tasks"`
	Scenario  *dependencyScenario `json:"simulation,omitempty"`
}

func (g dependencyGraph) taskStatus(id int64, cyclic bool) dependencyTask {
	n := g.nodes[id]
	out := dependencyTask{ID: id, Depth: n.depth, Title: n.title, Issue: n.issue, Omitted: n.omissions}
	for _, link := range n.incoming {
		other := g.nodes[link]
		switch {
		case !other.verified:
			out.UnknownBlockers = append(out.UnknownBlockers, link)
		case other.done:
			out.DoneBlockers = append(out.DoneBlockers, link)
		default:
			out.OpenBlockers = append(out.OpenBlockers, link)
		}
	}
	switch {
	case !n.verified:
		out.State = "unknown"
	case n.done:
		out.State = "completed"
	case cyclic:
		out.State = "cycle"
	case len(out.OpenBlockers) > 0:
		out.State = "blocked"
	case n.issue != "" || len(out.UnknownBlockers) > 0:
		out.State = "unknown"
	default:
		out.State = "ready"
	}
	return out
}

// A release depends on the whole direct set. Newly available tasks are
// still open, so they cannot automatically release the next layer.
func simulateDependencies(tasks []dependencyTask, assumptions []int64) dependencyScenario {
	scenario := dependencyScenario{
		Assumed: slices.Clone(assumptions), WouldFree: []int64{}, StillWaiting: []int64{},
	}
	for _, task := range tasks {
		if slices.Contains(assumptions, task.ID) {
			continue
		}
		matched := 0
		for _, link := range task.OpenBlockers {
			if slices.Contains(assumptions, link) {
				matched++
			}
		}
		if matched == 0 {
			continue
		}
		if matched == len(task.OpenBlockers) && task.Issue == "" && len(task.UnknownBlockers) == 0 {
			scenario.WouldFree = append(scenario.WouldFree, task.ID)
		} else {
			scenario.StillWaiting = append(scenario.StillWaiting, task.ID)
		}
	}
	return scenario
}

func recommendSteps(tasks []dependencyTask, roots []dependencyRoot) []dependencyStep {
	steps := []dependencyStep{}
	for _, task := range tasks {
		if task.State != "ready" {
			continue
		}
		scenario := simulateDependencies(tasks, []int64{task.ID})
		step := dependencyStep{ID: task.ID, WouldFree: scenario.WouldFree}
		for _, root := range roots {
			if slices.Contains(root.Steps, task.ID) {
				step.NeededBy = append(step.NeededBy, root.ID)
			}
		}
		steps = append(steps, step)
	}
	slices.SortFunc(steps, func(a, b dependencyStep) int {
		return cmp.Or(cmp.Compare(len(b.NeededBy), len(a.NeededBy)),
			cmp.Compare(len(b.WouldFree), len(a.WouldFree)), cmp.Compare(a.ID, b.ID))
	})
	return steps
}

func (g dependencyGraph) summarize(in dependencyInput) (dependencyReport, error) {
	for _, id := range in.AssumeDone {
		n := g.nodes[id]
		if n == nil || !n.verified || n.done {
			return dependencyReport{}, errBlockerScenario
		}
	}
	walks := make(map[int64]blockerWalk, len(g.order))
	for _, id := range g.order {
		walks[id] = g.walk(id)
	}
	cycles, cyclic := g.cycles(walks)
	out := dependencyReport{
		Scope: "visible_incoming_blockers_only", Requests: g.requests, Depth: in.Depth, Cycles: cycles,
	}
	byID := make(map[int64]dependencyTask, len(g.order))
	for _, id := range g.order {
		task := g.taskStatus(id, cyclic[id])
		byID[id] = task
		out.Tasks = append(out.Tasks, task)
		if task.Issue != "" {
			out.Partial = true
		}
	}
	for _, id := range in.IDs {
		out.Roots = append(out.Roots, describeSelection(id, walks[id], byID))
	}
	out.NextSteps = recommendSteps(out.Tasks, out.Roots)
	if len(in.AssumeDone) > 0 {
		scenario := simulateDependencies(out.Tasks, in.AssumeDone)
		out.Scenario = &scenario
	}
	return out, nil
}
