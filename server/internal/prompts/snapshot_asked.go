package prompts

import (
	"slices"
)

// AskRecheckSlots limits how many source checks an asking turn requests.
const AskRecheckSlots = 4

// SelectSnapshotAsked bounds the ask_user question lines a snapshot shows: the oldest NeedsRecheck
// questions first (up to four) so an old ask cannot fall out of the asker's view merely because newer
// ones hid it, then the newest asks up to max. It returns the chosen lines sorted oldest-first and the
// total number of visible lines before truncation. max <= 0 returns every line.
func SelectSnapshotAsked(all []SnapshotAsked, max int) ([]SnapshotAsked, int) {
	lines := slices.Clone(all)
	slices.SortStableFunc(lines, func(x, y SnapshotAsked) int { return x.At.Compare(y.At) })
	total := len(lines)
	if max <= 0 || total <= max {
		return lines, total
	}
	picked := make([]bool, len(lines))
	oldestSlots := min(AskRecheckSlots, max)
	for i := 0; i < len(lines) && oldestSlots > 0; i++ {
		if lines[i].NeedsRecheck {
			picked[i], oldestSlots = true, oldestSlots-1
		}
	}
	used := 0
	for _, p := range picked {
		if p {
			used++
		}
	}
	for i := len(lines) - 1; i >= 0 && used < max; i-- {
		if !picked[i] {
			picked[i], used = true, used+1
		}
	}
	out := make([]SnapshotAsked, 0, used)
	for i := range lines {
		if picked[i] {
			out = append(out, lines[i])
		}
	}
	return out, total
}

// AskChecks keeps the selected IDs actionable even when the snapshot budget
// folds the questions into a count. Only the original asker may judge closure.
func (s Snapshot) AskChecks() []string {
	return s.checksFor(true)
}

// RoutineChecks are check-only offers from this routine's earlier conversations.
func (s Snapshot) RoutineChecks() []string {
	return s.checksFor(false)
}

// RenderQuestionChecks adds only the selected IDs and their instructions.
func (s Snapshot) RenderQuestionChecks(task string) string {
	return render("assistant/task_question_checks", struct {
		Task string
		Snapshot
	}{task, s})
}

func (s Snapshot) checksFor(mine bool) []string {
	var ids []string
	for _, a := range s.Asked {
		if a.Mine == mine && a.NeedsRecheck {
			ids = append(ids, a.TodoID)
		}
	}
	return ids
}
