package main

import "slices"

type chainExample struct {
	Kind string  `json:"kind"`
	Path []int64 `json:"path"`
}

type blockerCycle struct {
	Members []int64 `json:"members"`
	Example []int64 `json:"example_loop"`
}

type dependencyRoot struct {
	ID       int64          `json:"id"`
	State    string         `json:"state"`
	Steps    []int64        `json:"ready_steps"`
	Cycles   []int64        `json:"cycle_members,omitempty"`
	Gaps     []int64        `json:"coverage_gaps,omitempty"`
	Examples []chainExample `json:"examples"`
}

type blockerWalk struct {
	order    []int64
	previous map[int64]int64
}

// Breadth-first predecessors give one shortest explanation per reachable
// task without enumerating exponentially many paths through a diamond.
func (g dependencyGraph) walk(id int64) blockerWalk {
	w := blockerWalk{order: []int64{id}, previous: map[int64]int64{id: 0}}
	for pos := 0; pos < len(w.order); pos++ {
		current := w.order[pos]
		for _, next := range g.nodes[current].incoming {
			if _, seen := w.previous[next]; seen || g.nodes[next].done {
				continue
			}
			w.previous[next] = current
			w.order = append(w.order, next)
		}
	}
	return w
}

func (w blockerWalk) path(end int64) []int64 {
	var path []int64
	for end != 0 {
		path = append(path, end)
		end = w.previous[end]
	}
	slices.Reverse(path)
	return path
}

// The graph is deliberately small. Group mutually reachable open tasks
// and include an actual closed walk rather than presenting sorted IDs
// as though that were the order of the edges.
func (g dependencyGraph) cycles(walks map[int64]blockerWalk) ([]blockerCycle, map[int64]bool) {
	cycles := []blockerCycle{}
	cyclic := map[int64]bool{}
	ids := slices.Clone(g.order)
	slices.Sort(ids)
	for _, id := range ids {
		node := g.nodes[id]
		if cyclic[id] || !node.verified || node.done {
			continue
		}
		members := []int64{id}
		for _, other := range walks[id].order {
			if other == id {
				continue
			}
			if _, back := walks[other].previous[id]; back {
				members = append(members, other)
			}
		}
		if len(members) == 1 && !slices.Contains(node.incoming, id) {
			continue
		}
		slices.Sort(members)
		for _, member := range members {
			cyclic[member] = true
		}
		var example []int64
		for _, next := range node.incoming {
			if !slices.Contains(members, next) {
				continue
			}
			path := append([]int64{id}, walks[next].path(id)...)
			if len(example) == 0 || len(path) < len(example) {
				example = path
			}
		}
		cycles = append(cycles, blockerCycle{Members: members, Example: example})
	}
	return cycles, cyclic
}

func describeSelection(id int64, w blockerWalk, tasks map[int64]dependencyTask) dependencyRoot {
	root := dependencyRoot{ID: id, State: tasks[id].State, Steps: []int64{}, Examples: []chainExample{}}
	examples := map[string]bool{}
	addExample := func(kind string, end int64) {
		if examples[kind] {
			return
		}
		examples[kind] = true
		root.Examples = append(root.Examples, chainExample{kind, w.path(end)})
	}
	for _, current := range w.order {
		task := tasks[current]
		switch task.State {
		case "ready":
			root.Steps = append(root.Steps, current)
			addExample("ready", current)
		case "cycle":
			root.Cycles = append(root.Cycles, current)
			addExample("cycle", current)
		}
		if task.Issue != "" {
			root.Gaps = append(root.Gaps, current)
			addExample("incomplete", current)
		}
	}
	return root
}
