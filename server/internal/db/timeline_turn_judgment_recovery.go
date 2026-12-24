package db

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TimelineTurnJudgmentWindow identifies a candidate turn and the inclusive public sequence span that rebuilds it and
// the two turns before it. Turns is the number of genuine, non-empty turns the span must yield for a full comparison.
type TimelineTurnJudgmentWindow struct {
	ItemID     proto.UserInputItemID
	FromSeq    int
	ThroughSeq int
	Turns      int
}

// TimelineTurnJudgmentRecovery finds judgments under earlier tokens and reads only windows with a decision or
// conclusion to recover. Empty judgments come back as summary-presence evidence, but never trigger a body read. The
// caller compares content and context before moving any row. One read-only snapshot keeps the logical generation, the
// physical items and the candidates consistent; no row is changed here.
func (d *DB) TimelineTurnJudgmentRecovery(ctx context.Context, machine wireids.MachineID, session wireids.SessionID, history string, promptVersion int, modelFP string, windows []TimelineTurnJudgmentWindow) (map[proto.UserInputItemID]TimelineTurnJudgment, []proto.Item, error) {
	if d.sets&ManagerSet == 0 || len(windows) == 0 || history == "" || promptVersion <= 0 || modelFP == "" {
		return nil, nil, nil
	}
	var found map[proto.UserInputItemID]TimelineTurnJudgment
	var items []proto.Item
	err := ReadSnapshot(ctx, d, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT DISTINCT ON (j.item_id) `+timelineTurnJudgmentCols+`
			FROM timeline_turn_judgments j
			WHERE j.machine_id = $1 AND j.session_id = $2 AND j.history <> $3
				AND j.prompt_version = $4 AND j.model_fp = $5
			ORDER BY j.item_id, j.judged_at DESC, j.history DESC`,
			string(machine), string(session), history, int16(promptVersion), modelFP)
		if err != nil {
			return err
		}
		if found, err = scanTimelineTurnJudgments(rows); err != nil || len(found) == 0 {
			return err
		}
		var candidates []TimelineTurnJudgmentWindow
		allowed := make(map[proto.UserInputItemID]bool, len(windows))
		for _, w := range windows {
			allowed[w.ItemID] = true
		}
		for id := range found {
			if !allowed[id] {
				delete(found, id)
			}
		}
		for _, w := range windows {
			r, ok := found[w.ItemID]
			marked := slices.Contains(r.Marks, proto.MarkDecision) || slices.Contains(r.Marks, proto.MarkConclusion)
			if ok && marked && w.FromSeq > 0 && w.ThroughSeq >= w.FromSeq && w.Turns > 0 {
				candidates = append(candidates, w)
			}
		}
		if len(candidates) == 0 {
			found = nil
			return nil
		}
		candidates = mergeTimelineRecoveryWindows(candidates)

		conversation, err := readLogicalConversation(ctx, tx, string(machine), string(session))
		if err != nil {
			return err
		}
		segments := []logwire.Segment{{Ordinal: 1, MachineID: string(machine), SessionID: string(session), SourceHistory: history, State: "active"}}
		if conversation != nil {
			if conversation.History != history {
				return ErrConversationHistoryChanged
			}
			segments = segments[:0]
			for _, seg := range conversation.Segments {
				if seg.State == "active" || seg.State == "retired" {
					segments = append(segments, seg)
				}
			}
		}
		for _, seg := range segments {
			var current string
			err := tx.QueryRow(ctx, `SELECT history FROM conversation_histories WHERE machine_id=$1 AND session_id=$2`, seg.MachineID, seg.SessionID).Scan(&current)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if seg.State == "active" && current != seg.SourceHistory {
				return ErrConversationHistoryChanged
			}
			type span struct{ from, through int }
			var spans []span
			for _, w := range candidates {
				from, through := max(1, w.FromSeq-seg.Offset), w.ThroughSeq-seg.Offset
				if seg.FrozenEnd != nil {
					through = min(through, *seg.FrozenEnd)
				}
				if from <= through {
					spans = append(spans, span{from, through})
				}
			}
			if len(spans) == 0 {
				continue
			}
			args := []any{seg.MachineID, seg.SessionID}
			var query strings.Builder
			query.WriteString(`SELECT i.payload,i.complete,i.source_bytes FROM conversation_items i
				WHERE i.machine_id=$1 AND i.session_id=$2 AND (`)
			for i, sp := range spans {
				if i > 0 {
					query.WriteString(` OR `)
				}
				args = append(args, sp.from, sp.through)
				query.WriteString(`(i.seq BETWEEN $` + strconv.Itoa(len(args)-1) + ` AND $` + strconv.Itoa(len(args)) + `)`)
			}
			query.WriteString(`) ORDER BY i.seq,i.position,i.item_id`)
			rows, err := tx.Query(ctx, query.String(), args...)
			if err != nil {
				return err
			}
			stored, err := logread.Collect(rows)
			if err != nil {
				return err
			}
			decoded, err := stored.Decode(ctx)
			if err != nil {
				return err
			}
			for _, row := range decoded {
				projected, ok, err := logread.Project(seg, row.Item, string(machine), string(session), history)
				if err != nil {
					return err
				}
				if ok {
					items = append(items, projected)
				}
			}
		}
		slices.SortStableFunc(items, func(a, b proto.Item) int { return cmp.Compare(a.Seq, b.Seq) })
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return found, items, nil
}

func mergeTimelineRecoveryWindows(windows []TimelineTurnJudgmentWindow) []TimelineTurnJudgmentWindow {
	out := slices.Clone(windows)
	slices.SortStableFunc(out, func(a, b TimelineTurnJudgmentWindow) int {
		return cmp.Or(cmp.Compare(a.FromSeq, b.FromSeq), cmp.Compare(a.ThroughSeq, b.ThroughSeq))
	})
	merged := out[:0]
	for _, w := range out {
		if len(merged) > 0 && w.FromSeq <= merged[len(merged)-1].ThroughSeq+1 {
			last := &merged[len(merged)-1]
			last.ThroughSeq = max(last.ThroughSeq, w.ThroughSeq)
			last.ItemID, last.Turns = "", 0
			continue
		}
		merged = append(merged, w)
	}
	return merged
}
