package views

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// timelineJudgmentRecoverer reads earlier marked judgments and the exact current windows needed to validate them.
type timelineJudgmentRecoverer interface {
	TimelineTurnJudgmentRecovery(ctx context.Context, machine wireids.MachineID, session wireids.SessionID, history string, promptVersion int, modelFP string, windows []db.TimelineTurnJudgmentWindow) (map[proto.UserInputItemID]db.TimelineTurnJudgment, []proto.Item, error)
	MoveTimelineTurnJudgments(ctx context.Context, history string, rows []db.TimelineTurnJudgment) error
}

var _ timelineJudgmentRecoverer = (*db.DB)(nil)

func timelineRecoveryJobWindows(inputs []proto.UserInputPosition, judged map[proto.UserInputItemID]db.TimelineTurnJudgment, skipped func(proto.UserInputItemID) bool) []db.TimelineTurnJudgmentWindow {
	var genuine []proto.UserInputPosition
	for _, p := range inputs {
		if p.Origin == "" && p.ID != "" {
			genuine = append(genuine, p)
		}
	}
	cut := max(0, len(genuine)-timelineImportanceBackfillMax)
	var out []db.TimelineTurnJudgmentWindow
	for i, p := range genuine[:cut] {
		id := proto.UserInputItemID(p.ID)
		if row, ok := judged[id]; (ok && row.PromptVersion == TimelineImportancePromptVer) || skipped(id) {
			continue
		}
		from := max(0, i-2)
		out = append(out, db.TimelineTurnJudgmentWindow{
			ItemID: id, FromSeq: genuine[from].Seq, ThroughSeq: genuine[i+1].Seq - 1, Turns: i - from + 1,
		})
	}
	return out
}

// recoverTimelineJudgments validates marked rows outside the ordinary 40-turn read against the current turns and their
// two predecessors. It moves only exact matches. Ordinary empty judgments stay where they are: they have no highlight
// to restore and are not worth reading old bodies for.
func (c *Component) recoverTimelineJudgments(ctx context.Context, jst timelineTurnJudgmentStore, job timelineImportanceJob, history, modelFP string, cached map[proto.UserInputItemID]db.TimelineTurnJudgment) (changed, failed bool) {
	store, ok := jst.(timelineJudgmentRecoverer)
	if !ok || len(job.recover) == 0 || modelFP == "" || c.timelineImportanceWorkers.timelineRecoveryDone(job.machine, job.session, history) {
		return false, false
	}
	if cached == nil {
		cached = map[proto.UserInputItemID]db.TimelineTurnJudgment{}
	}
	candidates, items, err := store.TimelineTurnJudgmentRecovery(ctx, job.machine, job.session, history, TimelineImportancePromptVer, modelFP, job.recover)
	if err != nil {
		c.host.Logf("timeline importance: recover judgments of %s: %v", textfmt.Short(string(job.session)), err)
		c.timelineImportanceWorkers.noteFailure(job.machine, job.session, time.Now())
		return false, true
	}
	windows := slices.Clone(job.recover)
	sort.Slice(windows, func(i, j int) bool { return windows[i].FromSeq < windows[j].FromSeq })
	seen := map[proto.UserInputItemID]bool{}
	windows = slices.DeleteFunc(windows, func(w db.TimelineTurnJudgmentWindow) bool {
		if seen[w.ItemID] {
			return true
		}
		seen[w.ItemID] = true
		return false
	})
	valid := map[proto.UserInputItemID]db.TimelineTurnJudgment{}
	var taken []db.TimelineTurnJudgment
	for _, w := range windows {
		row, current := cached[w.ItemID]
		if current && (row.PromptVersion != TimelineImportancePromptVer || row.ModelFP != modelFP) {
			continue
		}
		if !current {
			row, ok = candidates[w.ItemID]
		}
		if !ok || len(filterModelImportanceMarks(row.Marks)) == 0 {
			continue
		}
		from := sort.Search(len(items), func(i int) bool { return items[i].Seq >= w.FromSeq })
		through := sort.Search(len(items), func(i int) bool { return items[i].Seq > w.ThroughSeq })
		if from >= through {
			continue
		}
		turns := extractTimelineImportanceTurns(items[from:through])
		if len(turns) != w.Turns || len(turns) == 0 || turns[len(turns)-1].item != w.ItemID {
			continue
		}
		idx := len(turns) - 1
		var borrowed []proto.UserInputItemID
		for _, turn := range turns[:idx] {
			if _, ok := valid[turn.item]; ok {
				continue
			}
			previous, ok := cached[turn.item]
			if !ok {
				previous, ok = candidates[turn.item]
			}
			// An empty judgment changes the presence bits but not the words sent to the model. The candidate's own source
			// hash checks this turn's current words, so the empty row is safe to use as that evidence.
			if ok && previous.PromptVersion == TimelineImportancePromptVer && previous.ModelFP == modelFP && len(previous.Marks) == 0 {
				valid[turn.item] = previous
				borrowed = append(borrowed, turn.item)
			}
		}
		matches := timelineRecoveryMatch(turns, idx, row, valid)
		for _, id := range borrowed {
			delete(valid, id)
		}
		if !matches {
			continue
		}
		valid[w.ItemID] = row
		if current {
			continue
		}
		row.Seq = turns[idx].seq
		taken = append(taken, row)
	}
	if len(taken) > 0 {
		if err := store.MoveTimelineTurnJudgments(ctx, history, taken); err != nil {
			c.host.Logf("timeline importance: recover judgments of %s: %v", textfmt.Short(string(job.session)), err)
			c.timelineImportanceWorkers.noteFailure(job.machine, job.session, time.Now())
			return false, true
		}
		for _, row := range taken {
			row.History = history
			cached[row.ItemID] = row
		}
	}
	done := c.timelineImportanceWorkers.noteTimelineRecovery(job.machine, job.session, history)
	return len(taken) > 0 || done, false
}

func timelineRecoveryMatch(turns []timelineTurnMaterial, idx int, row db.TimelineTurnJudgment, valid map[proto.UserInputItemID]db.TimelineTurnJudgment) bool {
	return strings.HasPrefix(row.ContentHash, turns[idx].hash+":") && timelineContextMatches(turns, idx, valid, row.ContentHash)
}
