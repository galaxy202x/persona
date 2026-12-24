package taskapp

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// MaxRoundReads bounds how many workers' latest turns one decision reads, and RoundReadBudget how long all of its
// reads may take together: past either, the round counts as unread.
const (
	MaxRoundReads   = 8
	RoundReadBudget = 20 * time.Second
)

// RoundStop is what a resumed round shows of how it ended, read before an explicit acceptance may stand on an earlier
// round's end. Four cases refuse, because nothing shows that the round finished:
//   - interrupted: the task ledger, or a worker's latest turn, ended with the interrupted notice since resumed_at, or
//     the turn shows it was cut off (cutOff);
//   - open: a worker wrote in its latest turn since resumed_at, and that turn has no end of its own, nor does the
//     worker's row show it over (withoutEnd);
//   - unsure: as open, but on a runtime that writes no turn end, and the worker has exited: with words at its end, one
//     that finished and one lost with its computer's node in the middle of a turn leave the same row and transcript.
//     Or, on any runtime, the worker has gone on to other work since it was released;
//   - unread: a worker's latest turn, or the row that says how it stands, could not be read, or there were more workers
//     or reads than the bounds allow.
//
// A round whose runtime was lost before it wrote anything refuses none of these ways: each worker's transcript reads,
// and nothing in its latest turn is from after resumed_at. That round stays reviewable on the stop proof (#38776),
// as does one whose workers' latest turns ended.
type RoundStop struct {
	interrupted bool
	open        string // whose turn since resumed_at has no end
	unsure      string // why nobody can tell whether a worker's turn since resumed_at ended
	unread      string // what of whose could not be read
}

// Refuses reports whether the round may not stand on an earlier round's end.
func (r RoundStop) Refuses() bool {
	return r.interrupted || r.open != "" || r.unsure != "" || r.unread != ""
}

// reason says why, for the supervisor's refusal; "" when the round does not refuse.
func (r RoundStop) reason() string {
	switch {
	case r.interrupted:
		return "the latest round was interrupted before it ended, so an earlier round's end cannot stand for it"
	case r.open != "":
		return "the latest round has no end of its own (" + r.open + " stopped in the middle of its turn), so an earlier round's end cannot stand for it"
	case r.unsure != "":
		return r.unsure + ", so the task was not accepted"
	case r.unread != "":
		return "could not read " + r.unread + " to tell whether the latest round finished, so an earlier round's end cannot stand for it"
	}
	return ""
}

// InterruptedRound is the RoundStop of a round the ledger alone shows interrupted.
func InterruptedRound() RoundStop { return RoundStop{interrupted: true} }

// ResumedRoundStop reads how the round resumed at since ended. ledgerInterrupted is the task ledger's own
// interruption. Otherwise each linked worker that may have worked in the round (worker gives its machine, session
// and release; one released before the round is skipped, and the caller leaves out automatic reviewers, which are
// linked as released and do none of the round's work) has its latest turn read (read; ok false when the node
// could not be asked), at most MaxRoundReads of them, all within RoundReadBudget. A turn begun after the worker's
// release is other work's, and says nothing of this round, ended or not: only what is before it is read
// (transcript.TurnsBegunBy). A worker that cannot be read is
// named in the refusal, unless its row (row: the hub's last copy, kept while its computer is offline) was last
// updated before the round began: it did nothing the hub heard of in this round, like an earlier round's worker whose
// computer went offline before other workers ran this one. The row also says which ends its own compaction wrote, and
// whether a turn without a native end is over (withoutEnd).
func ResumedRoundStop[A any](ctx context.Context, ledgerInterrupted bool, agents []A,
	worker func(A) (machine, sid string, released *time.Time),
	read func(ctx context.Context, machine, sid string) ([]proto.Item, bool),
	row func(machine, sid string) (proto.Session, bool, error), since time.Time) RoundStop {
	if ledgerInterrupted {
		return InterruptedRound()
	}
	ctx, cancel := context.WithTimeout(ctx, RoundReadBudget) // one deadline for every read of this decision
	defer cancel()
	reads, from := 0, since.Add(-time.Second)
	for _, a := range agents {
		machine, sid, released := worker(a)
		if released != nil && released.Before(from) {
			continue
		}
		if reads++; reads > MaxRoundReads {
			return RoundStop{unread: fmt.Sprintf("the transcripts of more than %d workers", MaxRoundReads)}
		}
		if ctx.Err() != nil {
			return RoundStop{unread: fmt.Sprintf("every worker's transcript within %s", RoundReadBudget)}
		}
		items, ok := read(ctx, machine, sid)
		r, found, err := row(machine, sid)
		if !ok {
			if err == nil && found && !r.UpdatedAt.IsZero() && r.UpdatedAt.Before(from) {
				continue
			}
			return RoundStop{unread: "the transcript of " + machine + " / " + sid}
		}
		elsewhere, later := RoundStop{unsure: "cannot tell how " + machine + " / " + sid + " ended its part of the latest round (it has gone on to other work since it was released, and only its latest turn is read)"}, false
		items = transcript.WithoutCompactionEnds(r, items)
		if released != nil && len(items) > 0 {
			first := items[0].TS
			if items, later = transcript.TurnsBegunBy(items, *released); len(items) == 0 || first.After(*released) {
				return elsewhere
			}
		}
		switch written, ended, interrupted := TurnSince(items, since); {
		case interrupted:
			return InterruptedRound()
		case !written: // nothing of the agent's own in this round (#38776)
		case err != nil:
			return RoundStop{unread: "the state of " + machine + " / " + sid}
		case !ended && later: // the row speaks of the later turn
			return elsewhere
		case !ended:
			if stop := withoutEnd(machine+" / "+sid, r, items, from); stop.Refuses() {
				return stop
			}
		}
	}
	return RoundStop{}
}

// withoutEnd is what row says of items, the latest turn of worker who, which it wrote in the round (from) and which has
// no native end: by rules settling goes by, the zero RoundStop when the turn is over. Antigravity leaves its end out
// when a model error ended the turn (AgyErrorTurnClosed). A runtime that never writes one (KnownNoNativeTurnEnd) is
// over once its row is at rest (AgentSettled), unless the turn shows it was cut off. A row older than the round, or
// none, never ends it.
func withoutEnd(who string, row proto.Session, items []proto.Item, from time.Time) RoundStop {
	heard := !row.UpdatedAt.Before(from)
	switch {
	case !KnownNoNativeTurnEnd(row):
		if heard && AgyErrorTurnClosed(row, items, row.TurnError, time.Now()) {
			return RoundStop{}
		}
	case cutOff(row, items):
		return InterruptedRound()
	case row.Status == proto.StatusOffline:
		return RoundStop{unsure: "cannot tell whether " + who + " finished the latest round before it stopped, or was cut off in the middle of it (nothing it recorded tells the two apart)"}
	case heard && AgentSettled(row, false, time.Time{}, false) && !HasTurnDurationItem(items):
		return RoundStop{}
	}
	return RoundStop{open: who}
}

// cutOff reports whether items, the latest turn on a runtime that writes no turn end, shows that it stopped short:
//   - the row does not tell of a normal finish (assistantwire.NormalFinish: no error or kind of one, no failure of its
//     host, no answer cut off), or its last words are a bridge's notice of one (stoppedShort);
//   - the turn's last words in the transcript are an error, a refusal or such a notice, or TRAE's bridge marked it
//     stopped (an item kind of its own);
//   - its process is gone with a call, its result or a message as the last thing in the turn.
//
// #40071 lists every field of the row that was gone through for this, and what each says.
func cutOff(row proto.Session, items []proto.Item) bool {
	row.Work = nil // what it waits for is no failure
	if !assistantwire.NormalFinish(row) || stoppedShort(row.LastText) || row.Status == proto.StatusOffline && TaskTurnAwaitingAnswer(items) {
		return true
	}
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Kind == "turn_aborted", it.Kind == proto.KindNotice && stoppedShort(it.Text):
			return true
		case it.Kind == proto.KindNotice: // one of another kind, such as what the turn cost
		default:
			return it.Role == "assistant" && it.Kind == proto.KindText && (it.IsError || it.ModelRefusal != nil || assistantwire.CutOff(it.Text))
		}
	}
	return false
}

// stoppedShort reports whether text is what a runtime bridge writes, word for word, when a turn did not finish: a
// failure, or the model stopped at its output limit or by a filter (docs/integrations/opencode.md and pi.md).
func stoppedShort(text string) bool {
	text = strings.TrimSpace(text)
	switch text {
	case transcript.RuntimeError, "输出达到上限，这一轮停了", "这一轮被拦下了": // i18n-ignore: the bridges' own words
		return true
	}
	return strings.HasPrefix(text, transcript.RuntimeErrorLead) || strings.HasPrefix(text, transcript.APIErrorPrefix)
}

// TurnSince reads a worker's latest turn, as its node pages it, against since (less a second for the computer's
// clock): written, the agent itself wrote in the turn from then on (a reply, a tool call or its result, thinking;
// the prompt that started the round is not the agent's); ended, the turn's last boundary is an end from then on,
// a native end of this turn (transcript.WithoutEarlierTurnEnds) or the interrupted notice, with nothing of a turn after
// it; interrupted, that end is the notice.
func TurnSince(items []proto.Item, since time.Time) (written, ended, interrupted bool) {
	from := since.Add(-time.Second)
	items = transcript.WithoutEarlierTurnEnds(items)
	for _, it := range items {
		if !it.TS.Before(from) && (it.Role == "assistant" || it.Kind == proto.KindToolUse || it.Kind == proto.KindToolResult || it.Kind == proto.KindThinking) {
			written = true
			break
		}
	}
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Kind == "turn_duration", it.Kind == proto.KindNotice && it.Text == transcript.InterruptedNotice:
			ended = !it.TS.Before(from)
			// An abort right after a turn's native end belongs to that closed turn (IsLateNativeAbortAfterTurnEnd), as settling reads it.
			return written, ended, ended && it.Kind == proto.KindNotice && !IsLateNativeAbortAfterTurnEnd(items)
		case it.Kind == proto.KindText, it.Kind == proto.KindToolUse, it.Kind == proto.KindToolResult, it.Kind == proto.KindThinking,
			it.Kind == proto.KindImage, it.Role == "user", it.Wake, it.Task != nil, it.Injected != nil:
			return written, false, false // the turn is still open
		}
	}
	return written, false, false
}
