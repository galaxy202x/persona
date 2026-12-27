package codexapptest

import (
	"encoding/json"
	"fmt"
	"slices"
)

// TaskOwner models which background task lists count (#33387). It is written from the rule, not from the node's code: the
// record of the connection that owns a conversation holds the list of the conversation's one current process, and what any
// other process or connection still has to say changes no record. The zero value is a conversation with its first process.
type TaskOwner struct {
	Codex      bool
	Standalone bool // no keeper: the process ends with its connection

	lists     []taskLists // of each process the conversation has had
	records   [][]string  // of each connection
	none, gap bool        // no process now; between two connections
	taken     int
}

type taskLists struct{ shells, agents []string }

// TaskStep is a change of the owner (Do), a list a process reports (List), or, with both, a list still on its way when
// the owner changes. Old says whose list: 0 the newest process's, 1 the one's before it.
type TaskStep struct {
	Do, List string
	Old      int
}

// Steps are the steps a conversation can take. Every change of the owner comes early: rapid draws the first ones most.
func (w TaskOwner) Steps() []TaskStep {
	var steps []TaskStep
	for _, list := range []string{"", "listed", "empty", "started"} {
		for old := range 3 {
			for _, do := range []string{"", "let go", "replace", "leave", "adopt", "reconnect"} {
				if do+list != "" && (list != "" || old == 0) {
					steps = append(steps, TaskStep{do, list, old})
				}
			}
		}
	}
	return steps
}

// Examples are the takeovers of #33387 by name, and the shortest sequences a property run found when the check of the
// process, or of its owner, was taken out of the node's code.
func (w TaskOwner) Examples() map[string][]TaskStep {
	examples := map[string][]TaskStep{"no process check": {{Do: "replace"}, {List: "listed", Old: 1}}}
	if !w.Standalone {
		examples["no owner check"] = []TaskStep{{Do: "reconnect", List: "listed"}}
	}
	for _, list := range []string{"started", "listed", "empty"} {
		if w.Standalone {
			examples[list+" after leaving a standalone node"] = []TaskStep{{List: "listed"}, {Do: "let go"}, {List: list}}
		} else {
			examples[list+" during handover gap"] = []TaskStep{{List: "listed"}, {Do: "leave"}, {List: list}, {Do: "adopt"}}
			examples[list+" in flight across adoption"] = []TaskStep{{List: "listed"}, {Do: "leave"}, {Do: "adopt", List: list}}
			examples[list+" after same ID replacement"] = []TaskStep{{List: "listed"}, {Do: "reconnect"}, {Do: "replace"}, {List: "listed"}, {List: list, Old: 1}}
		}
	}
	return examples
}

// step takes s and returns what the node is to go through: the change, none when it is not possible now, and the process
// that reports with what it writes ("" for no report).
func (w *TaskOwner) step(s TaskStep) (do string, process int, report string) {
	if w.lists == nil {
		w.lists, w.records = make([]taskLists, 1), make([][]string, 1)
	}
	w.taken++
	if (s.Do == "adopt") == w.gap && !(w.Standalone && (s.Do == "leave" || s.Do == "reconnect")) {
		do = s.Do
	}
	process = max(0, len(w.lists)-1-s.Old)
	next := w.lists[process]
	if s.List != "" {
		next, report = w.report(next, s.List, fmt.Sprint("task ", w.taken))
	}
	switch do {
	case "let go":
		w.none = true
	case "replace":
		w.none, w.lists = false, append(w.lists, taskLists{})
	case "leave":
		w.gap = true
	case "adopt", "reconnect":
		w.gap, w.records = false, append(w.records, w.records[len(w.records)-1])
	}
	current := len(w.lists) - 1
	if !w.Codex || process == current && !w.none { // a Codex process that lost its conversation keeps the list it had
		w.lists[process] = next
	}
	if !w.none && !w.gap {
		w.records[len(w.records)-1] = w.Tasks(current)
	}
	return do, process, report
}

// report is what a process writes to say name is all it runs (listed), runs too (started), or nothing runs (empty).
// Codex always lists everything; Claude Code's list leaves out the agents it announced one by one.
func (w *TaskOwner) report(now taskLists, list, name string) (taskLists, string) {
	if list == "started" {
		now.agents = append(slices.Clone(now.agents), name)
		if !w.Codex {
			return now, fmt.Sprintf(`{"type":"system","subtype":"task_started","task_id":%q,"task_type":"local_agent","description":%[1]q}`, name)
		}
	} else {
		if now.shells = nil; list == "listed" {
			now.shells = []string{name}
		}
		if w.Codex {
			now.agents = nil
		}
	}
	rows, all := []map[string]string{}, now.shells
	if w.Codex {
		all = slices.Concat(now.shells, now.agents)
	}
	for _, task := range all {
		rows = append(rows, map[string]string{"command": task, "description": task})
	}
	data, _ := json.Marshal(rows)
	if w.Codex {
		return now, fmt.Sprintf(`{"data":%s}`, data)
	}
	return now, fmt.Sprintf(`{"type":"system","subtype":"background_tasks_changed","tasks":%s}`, data)
}

// Tasks are what process has running, as the node words it.
func (w TaskOwner) Tasks(process int) []string {
	tasks := slices.Concat(w.lists[process].shells, w.lists[process].agents)
	if w.Codex {
		for i := range tasks {
			tasks[i] = "后台命令：" + tasks[i]
		}
	}
	return tasks
}

// TaskNodes are the real node entry points a conversation's steps go through.
type TaskNodes struct {
	Connect func()                                                // a new connection, which takes over what the last one left
	Leave   func()                                                // the connection ends
	Start   func()                                                // a new process
	LetGo   func()                                                // the process is no longer the conversation's
	Clear   func()                                                // the process was stopped on purpose
	Report  func(process int, line string) (done <-chan struct{}) // a process writes a list
	Hold    func() (release func())                               // keeps a list from being written once its owner is found
	Held    func()                                                // waits for a list to get that far
	Await   func(done <-chan struct{})
	Tasks   func(process int) []string
	Record  func(connection int) (here, hub []string)
}

// Check has a new conversation take steps and compares every process's list and every connection's record after each.
func (w TaskOwner) Check(t interface{ Fatalf(string, ...any) }, n TaskNodes, steps []TaskStep) {
	n.Connect()
	n.Start()
	for i, step := range steps {
		do, process, line := w.step(step)
		finish := func() {}
		if line != "" && do == "" {
			n.Await(n.Report(process, line))
		} else if line != "" {
			release := n.Hold()
			done := n.Report(process, line)
			n.Held()
			finish = func() { release(); n.Await(done) }
		}
		switch do {
		case "let go", "replace":
			n.LetGo()
		case "leave", "reconnect":
			n.Leave()
		}
		switch do {
		case "replace":
			n.Start()
		case "adopt", "reconnect":
			n.Connect()
		}
		finish()
		if do == "replace" {
			n.Clear()
		}
		for p := range w.lists {
			if got, want := n.Tasks(p), w.Tasks(p); !slices.Equal(got, want) {
				t.Fatalf("after %+v: process %d has %q, want %q", steps[:i+1], p, got, want)
			}
		}
		for c, want := range w.records {
			if here, hub := n.Record(c); !slices.Equal(here, want) || !slices.Equal(hub, want) {
				t.Fatalf("after %+v: connection %d has %q on record and %q on the hub, want %q", steps[:i+1], c, here, hub, want)
			}
		}
	}
}
