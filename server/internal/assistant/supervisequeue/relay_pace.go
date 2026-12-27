package supervisequeue

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// RelayWaitCodes are refusals that pass by themselves, given before the message was taken: a computer or its agent has no
// room, is starting, or answers somebody else right now.
var RelayWaitCodes = []string{
	"agy_pool_full", "agy_cold_start_timeout", "agy_in_terminal", "cursor_acp_unavailable", "cursor_acp_handshake_failed",
	"persona_tools_startup_timeout", "persona_tools_startup_failed", "persona_tools_missing_tools",
	"missing_generation", "modes_codex_unconfirmed", "not_delivered", "turn_running", "steer_interrupt_failed",
	"rewind_busy", "fork_turn_running", "rpc_limit_exceeded",
}

// briefCodes usually pass within minutes, often because the conversation is at work: the sender, who knows that its message
// is queued, hears of one only when it lasts.
var briefCodes = []string{
	assistantwire.CodeConversationBusy, assistantwire.CodeConversationCompacting, "adapter_busy", "handover", CodeSteerTimeout,
	"turn_running", "steer_interrupt_failed", "rewind_busy", "fork_turn_running", "node_restarting", "rpc_limit_exceeded",
	devicewire.CodeNodeReconnecting, assistantwire.CodeNodeClosed, devicewire.CodeDeadline, codeNotSent,
	"session_invalid", "conversation_archived", "rollout_missing", "permanent_rpc_error", // PermanentRPCError: a few tries end them
}

const (
	// codeNotSent is the code of a message that never left the hub.
	codeNotSent = "not_sent"
	// codeSwitchRequired is the reason of the one bad_request that its owner puts right, by a switch.
	codeSwitchRequired = "explicit_switch_required"
)

// CodeExpired is what a message ends with that its conversation did not take for waitEnd (HeldQueues.Ended).
const CodeExpired = "undelivered_24h"

const (
	never = time.Duration(math.MaxInt64)
	// waitBackoffMax caps the gap between two tries of what passes by itself.
	waitBackoffMax = 10 * time.Minute
	// briefAfter is how long one of briefCodes, or a computer being offline, lasts before the sender hears of it, and anything
	// that passes before a restart no longer starts its hour and its day again.
	briefAfter = 5 * time.Minute
	// waitOwnerAfter is how long something that should pass lasts before the owner hears of it, waitEnd before the message
	// ends as undelivered.
	waitOwnerAfter = time.Hour
	waitEnd        = 24 * time.Hour
	// unbroken is the longest pause between two refusals of one stretch. Nothing is refused while the conversation is at work,
	// or waits for its owner or for a limit's reset, however long that lasts.
	unbroken = 3 * time.Hour
	// sinceKept is how old the last refusal may be in what is saved of a stretch: a write an hour, not one at each refusal.
	sinceKept = time.Hour
	// expiredFold is how long the owner hears nothing of another conversation on the same computer whose messages end.
	expiredFold = time.Hour
)

// What a conversation's messages wait for; otherwise it is the code of what somebody has to put right.
const (
	waitsPassing = "passing"
	waitsOffline = "offline"
)

// Pace is how a message that a conversation did not take is tried again, and who hears of it when.
type Pace struct {
	waitsFor string
	// together: the refusal is the whole conversation's, so that its messages wait out one gap. Otherwise each has its own,
	// since the next one may well be taken (#10194).
	together      bool
	gap           time.Duration // the longest between two tries
	sender, owner time.Duration // how long it fails before the conversation that sent it, and the owner, are told
	end           time.Duration // how long before it ends as undelivered
}

// PaceOf is the pace after a refusal with code (HeldCode). What somebody has to put right waits for that, and both hear of it
// at once; what passes by itself ends some time. A message for a computer that is offline waits for the computer.
func PaceOf(code string) Pace {
	switch {
	case code == assistantwire.CodeMachineOffline:
		return Pace{waitsFor: waitsOffline, together: true, gap: OfflineBackoffMax, sender: briefAfter, owner: never, end: never}
	case code == proto.TurnErrorUsageLimit: // its owner hears of the limit itself
		return Pace{waitsFor: code, together: true, gap: SetupBackoffMax, owner: never, end: never}
	case slices.Contains(RelaySetupCodes, code), isAuthSetupCode(code), code == assistantwire.CodeSupervisionModelIncompatible, code == codeSwitchRequired:
		return Pace{waitsFor: code, together: true, gap: SetupBackoffMax, end: never}
	case ToolSetupCode(code):
		return Pace{waitsFor: waitsPassing, together: true, gap: ToolSetupBackoffMax, owner: waitOwnerAfter, end: waitEnd}
	case code == assistantwire.CodeCodexWriterBusy:
		return Pace{waitsFor: waitsPassing, together: true, gap: writerBackoffMax, owner: waitOwnerAfter, end: waitEnd}
	case slices.Contains(briefCodes, code):
		return Pace{waitsFor: waitsPassing, sender: briefAfter, owner: waitOwnerAfter, end: waitEnd}
	}
	return Pace{waitsFor: waitsPassing, gap: waitBackoffMax, owner: waitOwnerAfter, end: waitEnd}
}

// Passes reports whether what a message is held for passes by itself, so that the message ends when it does not.
func Passes(code string) bool { return PaceOf(code).end != never }

// Paced reports whether failure is one that a conversation's messages wait out together.
func Paced(failure int) bool {
	return failure == FailureSetup || failure == FailureNotNow || failure == FailureBusy
}

// HeldCode is the code that err's refusal goes by, in what people are told and in PaceOf.
func HeldCode(err error) string {
	raw, _ := ErrorCode(err)
	if IsOfflineRelayError(err, raw, assistantwire.CodeMachineOffline) {
		return assistantwire.CodeMachineOffline
	}
	if code, permanent := PermanentRPCError(err); permanent {
		return code
	}
	if raw == "" && (errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten)) {
		return codeNotSent // the connection or the hub, not the computer's answer
	}
	if raw == assistantwire.CodeBadRequest && refusalReason(err) == codeSwitchRequired {
		return codeSwitchRequired
	}
	return cmp.Or(SetupErrorCode(err), "internal")
}

// Sender is who sent the queued message id, and when it was queued.
type Sender struct {
	id         string
	from, tool string
	mayBeThere bool
	queued     time.Time
}

// SentBy is the Sender of message id, which conversation from sent with tool. mayBeThere: an earlier try may have arrived.
func SentBy(id, from, tool string, mayBeThere bool, queued time.Time) Sender {
	return Sender{id: id, from: from, tool: tool, mayBeThere: mayBeThere, queued: queued}
}

// SenderOf is the Sender of queued message m. An earlier try of it may have arrived when any mark of a try is left on it: a
// refusal that says that nothing was taken leaves none. doubted has those that are not on the message.
func SenderOf[Q, R any](id string, m *db.RelayMessage[Q, R], doubted map[string]time.Time) Sender {
	mayBeThere := m.DeliveryQueued || !m.TriedAt.IsZero() || !m.DoubtedAt.IsZero() || !doubted[id].IsZero()
	return SentBy(id, m.From, m.Tool, mayBeThere, QueuedSince(m.QueuedAt, m.At))
}

// hears reports whether there is somebody to tell of the message's fate at conversation conv: Persona's notices, which these
// tellings are too, have nobody, so that two conversations that take nothing never go on telling each other.
func (s Sender) hears(conv string) bool {
	return s.from != "" && s.from != conv && (s.tool == "conversation_send" || s.tool == "conversation_new")
}

// HeldQueues are the queues of conversations that did not take the last message, and what everybody was told of it: for each
// conversation the codes, and marks that begin with one of these. Callers hold the relay queue mutex.
type HeldQueues struct {
	setup    *SetupTracker
	offline  *OfflineTracker
	notified *map[string][]string // relayBook's SetupNotified; a new map after each change
}

const (
	onMark    = "on:"    // the computer and the problem there that the owner was told of, for whichever conversation
	toldMark  = "told:"  // a sender that was told, and what of
	sinceMark = "since:" // the holdClock of what was told, which a restart is not to forget
)

// HeldState is the state of a notice that tells a sender that its messages wait.
const HeldState = "held"

// NoticeState is the state of the notice that is told as about says.
func NoticeState(about prompts.RelayRefused) string {
	if about.Held {
		return HeldState
	}
	return ""
}

// Holding reports whether what conversation from was told still stands: that its messages wait at conversation at, where queue
// is what waits. A notice of it that waits itself is not news once they went in there, ended or were taken back.
func Holding[M any](notified map[string][]string, at, from string, queue []M, sentBy func(M) Sender) bool {
	return slices.ContainsFunc(notified[at], func(mark string) bool { sender, isTold := toldSender(mark); return isTold && sender == from }) &&
		slices.ContainsFunc(queue, func(msg M) bool { by := sentBy(msg); return by.from == from && by.hears(at) })
}

func NewHeldQueues(setup *SetupTracker, offline *OfflineTracker, notified *map[string][]string) *HeldQueues {
	return &HeldQueues{setup: setup, offline: offline, notified: notified}
}

// Failed is what a failed try comes to: the wait before the next one, and who is told now.
type Failed[M any] struct {
	code    string
	on      string // the computer the conversation runs on
	wait    time.Duration
	base    time.Duration
	others  bool   // other messages wait there that may be taken meanwhile
	offline bool   // the computer is offline
	log     string // and the line for that, when one is due
	changed bool
	owner   bool
	senders []Sender
	sent    []M
}

// Retry is when to look at the queue again: after the message's own wait or the conversation's, or sooner when others wait
// there that may be taken. For a computer that is offline, log is the line to write, if one is due.
func (f Failed[M]) Retry(own time.Duration) (wait time.Duration, log string, offline bool) {
	if wait = max(own, f.wait); f.others {
		wait = min(wait, f.base)
	}
	return wait, f.log, f.offline
}

// Changed reports whether what everybody was told is to be saved.
func (f Failed[M]) Changed() bool { return f.changed }

// Tell tells the owner and the conversations whose turn it is, each about one message of its own, except the answered ones,
// which know already.
func (f Failed[M]) Tell(answered []string, owner func(code, on string), sender func(msg M, about prompts.RelayRefused)) {
	if f.owner {
		owner(f.code, f.on)
	}
	for i, by := range f.senders {
		if !slices.Contains(answered, by.from) {
			sender(f.sent[i], prompts.RelayRefused{Code: f.code, Held: true, Passing: Passes(f.code)})
		}
	}
}

// Next is what follows for message id, queued at queued for conv, after a refusal with err that did not end it: delay is its
// own wait (previous is the last one, gap the first), or end the code it ends with now. permanent counts the refusals in a
// row that a few tries end (PermanentRPCError), which are at most tries. What can't leave the queue goes on with delay.
func (h *HeldQueues) Next(permanent *map[string]int, conv, id string, err error, failure, tries int, queued time.Time, gap, previous time.Duration, now time.Time) (end string, delay time.Duration) {
	code, permanently := PermanentRPCError(err)
	delay, fails := RelayRetryDelay(permanent, id, failure, permanently, gap, previous)
	if pace := PaceOf(HeldCode(err)); !permanently && Paced(failure) && !pace.together && pace.gap > gap && gap > 0 {
		delay = min(max(gap, 2*previous), pace.gap)
	}
	if h.ended(conv, err, failure, queued, now) {
		return CodeExpired, delay
	}
	if permanently && fails >= tries {
		return code, delay
	}
	return "", delay
}

// Left notes that queue is what waits for conversation conv, after a message left it for whatever reason and before another one is
// queued. A sender with nothing there has nothing left to hear of what it was told: its next message that is not taken is news, and
// one that is taken at once is not. The owner still knows of the problem, which may be there yet, unless the last message ended
// of waiting (ended).
func Left[M any](h *HeldQueues, conv string, queue []M, sentBy func(M) Sender, ended bool) {
	waiting, over := map[string]bool{}, ended && len(queue) == 0
	for _, msg := range queue {
		if by := sentBy(msg); by.hears(conv) {
			waiting[by.from] = true
		}
	}
	h.keep(conv, func(mark string) bool {
		from, isTold := toldSender(mark)
		return !over && (!isTold || waiting[from])
	})
	if over {
		h.setup.forget(conv)
	}
}

// RecordFailed notes that conversation conv of machine, which runs on computer on, did not take the message of tried (none:
// any that waits there) because of err (Paced). tried is as the try left it; the queue may still have the mark that it began.
// queues is what waits, by conversation, and sentBy who sent a message there. The owner
// hears once of the same problem on the same computer, however many conversations it holds up, and a sender once until its
// messages go in: when one of them was refused, or when what holds them is the conversation's.
func RecordFailed[M any](h *HeldQueues, label, conv, machine, on string, tried Sender, err error, queues map[string][]M, sentBy func(M) Sender, base time.Duration, now time.Time) Failed[M] {
	raw, _ := ErrorCode(err)
	code := HeldCode(err)
	pace := PaceOf(code)
	out := Failed[M]{code: code, on: on, base: base, others: !pace.together && len(queues[conv]) > 1}
	if out.wait, out.log, out.offline = h.offline.RecordIfOffline(label, conv, err, raw, assistantwire.CodeMachineOffline, base, now); !out.offline && pace.together {
		out.wait = h.setup.Record(conv, machine, code, base, max(base, pace.gap), now)
	}
	if code == assistantwire.CodeSupervisionModelIncompatible { // only supervision waits for it: the rest there counts by itself
		out.owner = h.mark(conv, code)
		out.changed = out.owner
		return out
	}
	clock, held := h.clock(conv)
	if held && now.Sub(clock.last) > waitEnd { // nobody still counts on what was told then
		out.changed = h.keep(conv, func(mark string) bool { return mark == assistantwire.CodeSupervisionModelIncompatible })
	}
	since, _ := h.began(conv, pace.waitsFor, now)
	next := holdClock{waitsFor: pace.waitsFor, code: code, on: on, since: since, last: now, refused: map[string]bool{}}
	var oldest time.Time
	for _, msg := range queues[conv] {
		by := sentBy(msg)
		if tried.id != "" && by.id == tried.id {
			by = tried
		}
		if oldest.IsZero() || by.queued.Before(oldest) {
			oldest = by.queued
		}
		if tried.id == "" || by.id == tried.id || clock.refused[by.id] {
			next.refused[by.id] = true
		}
		if !pace.together && !next.refused[by.id] || !by.hears(conv) || by.mayBeThere || lasted(since, by.queued, now) < pace.sender {
			continue
		}
		if h.mark(conv, toldMark+by.from+":"+pace.told()) {
			out.changed, out.senders, out.sent = true, append(out.senders, by), append(out.sent, msg)
		}
	}
	if h.setup.clocks == nil {
		h.setup.clocks = map[string]holdClock{}
	}
	h.setup.clocks[conv] = next
	if lasted(since, oldest, now) >= pace.owner {
		var newly bool
		newly, out.owner = tellOwner(h, conv, on, code, ExtractMissingLauncher(err, code), queues)
		out.changed = out.changed || newly
	}
	if saved, ok := savedClock((*h.notified)[conv]); ok && (saved.waitsFor != next.waitsFor || !saved.since.Equal(since.Truncate(time.Second)) || now.Sub(saved.last) >= sinceKept) {
		out.changed = h.keep(conv, func(mark string) bool { return !strings.HasPrefix(mark, sinceMark) })
	}
	if _, ok := savedClock((*h.notified)[conv]); !ok && (out.changed || pace.end != never && now.Sub(since) >= briefAfter) {
		out.changed = h.mark(conv, next.mark())
	}
	return out
}

// told is what a sender is told of p, once: what passes and a computer that is offline both only ask for patience.
func (p Pace) told() string {
	if p.waitsFor == waitsOffline {
		return waitsPassing
	}
	return p.waitsFor
}

// toldSender is the sender that mark says was told, and whether it is such a mark.
func toldSender(mark string) (from string, isTold bool) {
	sent, isTold := strings.CutPrefix(mark, toldMark)
	return sent[:max(0, strings.LastIndex(sent, ":"))], isTold
}

// tellOwner marks the problem code with launcher on computer on as one that the owner knows of, for conversation conv. due: they
// do not yet, from any conversation that still waits.
func tellOwner[M any](h *HeldQueues, conv, on, code, launcher string, queues map[string][]M) (newly, due bool) {
	marks := (*h.notified)[conv]
	problem := onMark + strings.Join([]string{code, on, launcher}, " ")
	if !h.mark(conv, problem) {
		return false, false
	}
	h.mark(conv, code)
	told, passing := slices.Contains(marks, code), false
	for _, mark := range marks {
		if at, ok := strings.CutPrefix(mark, onMark); ok {
			told = false // code is there for another launcher or computer, not from a version that kept no onMark
			other, _, _ := strings.Cut(at, " ")
			passing = passing || Passes(other)
		}
	}
	if told || passing && Passes(code) { // one that passes turning into another is no news
		return true, false
	}
	for other, its := range *h.notified {
		if other != conv && len(queues[other]) > 0 && slices.Contains(its, problem) {
			return true, false
		}
	}
	return true, true
}

// mark adds mark to conv's, and reports whether it is new.
func (h *HeldQueues) mark(conv, mark string) (newly bool) {
	*h.notified, newly = MarkSetupNotice(*h.notified, conv, mark)
	return newly
}

// keep drops conv's marks that keep does not name, and reports whether there were any.
func (h *HeldQueues) keep(conv string, keep func(mark string) bool) bool {
	marks := (*h.notified)[conv]
	kept := slices.DeleteFunc(slices.Clone(marks), func(mark string) bool { return !keep(mark) })
	if len(kept) == len(marks) {
		return false
	}
	next := maps.Clone(*h.notified)
	if next[conv] = kept; len(kept) == 0 {
		delete(next, conv)
	}
	*h.notified = next
	return true
}

// holdClock is what a conversation's messages wait for, on which computer, since when, when it last refused one, and which of
// them it refused.
type holdClock struct {
	waitsFor, code string
	on             string
	since, last    time.Time
	refused        map[string]bool
}

// mark is what is saved of c.
func (c holdClock) mark() string {
	return sinceMark + strings.Join([]string{c.waitsFor, strconv.FormatInt(c.since.Unix(), 10), strconv.FormatInt(c.last.Unix(), 10)}, ":")
}

// savedClock is what marks have saved of a holdClock. Its last is up to sinceKept too old.
func savedClock(marks []string) (holdClock, bool) {
	for _, mark := range marks {
		if rest, ok := strings.CutPrefix(mark, sinceMark); ok {
			if part := strings.Split(rest, ":"); len(part) == 3 {
				since, err := strconv.ParseInt(part[1], 10, 64)
				last, err2 := strconv.ParseInt(part[2], 10, 64)
				return holdClock{waitsFor: part[0], since: time.Unix(since, 0), last: time.Unix(last, 0)}, err == nil && err2 == nil
			}
		}
	}
	return holdClock{}, false
}

// clock is conv's holdClock: before the first refusal after a restart, what is saved of it.
func (h *HeldQueues) clock(conv string) (holdClock, bool) {
	if clock, ok := h.setup.clocks[conv]; ok {
		return clock, true
	}
	clock, ok := savedClock((*h.notified)[conv])
	clock.last = clock.last.Add(sinceKept)
	return clock, ok
}

// began is when conv's messages began to wait for what they wait for now, and whether that began before now.
func (h *HeldQueues) began(conv, waitsFor string, now time.Time) (since time.Time, before bool) {
	if clock, ok := h.clock(conv); ok && clock.waitsFor == waitsFor && now.Sub(clock.last) <= unbroken && !clock.since.After(now) {
		return clock.since, true
	}
	return now, false
}

// lasted is how long a message queued at queued has been refused, when its conversation has refused messages since since.
func lasted(since, queued, now time.Time) time.Duration {
	if queued.After(since) {
		since = queued
	}
	return max(0, now.Sub(since))
}

// ended reports whether a message queued at queuedAt for conv has waited as long as it may for what it failed with (err).
func (h *HeldQueues) ended(conv string, err error, failure int, queuedAt, now time.Time) bool {
	pace := PaceOf(HeldCode(err))
	since, before := h.began(conv, pace.waitsFor, now)
	return before && Paced(failure) && pace.end != never && lasted(since, queuedAt, now) >= pace.end
}

// Took notes that conv took message id of queue: what held it is over. told are the conversations to tell so: they were told
// that their messages wait, and none of those that were refused still does. When each message waits out its own refusal, what
// is known of the others stays. Who has nothing in queue is not told: its message may be the next to go in with the same result
// of a tool, or gone (Left).
func Took[M any](h *HeldQueues, conv, id string, queue []M, sentBy func(M) Sender, supervision bool) (told []string, changed bool) {
	before, clock := (*h.notified)[conv], h.setup.clocks[conv]
	waiting, still, others := map[string]bool{}, map[string]bool{}, false // senders of any message there, of a refused one
	for _, msg := range queue {
		by := sentBy(msg)
		refused := by.id != id && clock.refused[by.id]
		others = others || refused
		if by.hears(conv) {
			waiting[by.from], still[by.from] = true, still[by.from] || refused
		}
	}
	others = others && !PaceOf(clock.code).together
	h.offline.Clear(conv)
	*h.notified, _ = h.setup.Delivered(*h.notified, conv, supervision)
	if delete(clock.refused, id); others {
		h.setup.clocks[conv] = clock
	} else {
		delete(h.setup.clocks, conv) // Delivered leaves it while the supervision model holds the conversation's supervision
	}
	for _, mark := range before {
		from, isTold := toldSender(mark)
		switch {
		case isTold && waiting[from] && !still[from]:
			if !slices.Contains(told, from) {
				told = append(told, from)
			}
		case isTold || others && mark != assistantwire.CodeSupervisionModelIncompatible:
			h.mark(conv, mark)
		}
	}
	return told, !slices.Equal(before, (*h.notified)[conv])
}

// Behind notes that conversation from has a message queued at conv behind others, and is what it is told when conv does not
// take messages now, "" when nothing is known of that. save is called when there is a new mark.
func (h *HeldQueues) Behind(conv, from string, now time.Time, save func()) string {
	clock, held := h.setup.clocks[conv]
	pace := PaceOf(clock.code)
	if !held || !pace.together || now.Sub(clock.last) > unbroken {
		return ""
	}
	if h.mark(conv, toldMark+from+":"+pace.told()) {
		save()
	}
	return fmt.Sprintf(" It takes no messages now (%s). Yours goes in by itself once it does.", clock.code)
}

// Resume ends the wait of the conversations on machine, or on any computer (""), and returns them with the computers they are
// on: they are to be tried now (SetupTracker.ClearMatching). named is the one conversation whose launcher or model changed, if
// that is what happened: what waits there is tried whatever it waited for, the owner hears of a problem with what it runs on
// now, and the senders that were told that their messages wait are still to hear that they go in.
func (h *HeldQueues) Resume(named, machine string, same func(a, b string) bool) (convs, machines []string, changed bool) {
	convs, machines = h.setup.ClearMatching(named, func(conv, on string) bool {
		if named != "" {
			return conv == named
		}
		return machine == "" || on == "" || same(on, machine) || same(h.setup.clocks[conv].on, machine)
	})
	if named == "" {
		return convs, machines, false
	}
	h.offline.Clear(named)
	if delete(h.setup.clocks, named); !slices.Contains(convs, named) {
		convs, machines = append(convs, named), append(machines, "")
	}
	return convs, machines, h.keep(named, func(mark string) bool { return strings.HasPrefix(mark, toldMark) })
}

// RetryNow ends the wait of conv, to which its owner is writing: what they put right shows at the end of that turn. A
// message's own wait is the caller's.
func (h *HeldQueues) RetryNow(conv string) {
	if e, ok := h.setup.entries[conv]; ok {
		e.until, e.fails = time.Time{}, 0
		h.setup.entries[conv] = e
	}
	if e, ok := h.offline.entries[conv]; ok {
		e.until = time.Time{}
		h.offline.entries[conv] = e
	}
}

// OnlyChangeHelps reports whether conv's queue can't go in as the conversation is now, for a reason that does not pass by
// itself, and none of it may have arrived: the queue then does not keep the conversation from being switched, which may be
// the one thing that lets it in.
func OnlyChangeHelps[M any](h *HeldQueues, conv string, queue []M, sentBy func(M) Sender, now time.Time) bool {
	clock, held := h.setup.clocks[conv]
	return held && clock.waitsFor != waitsPassing && now.Sub(clock.last) <= unbroken &&
		!slices.ContainsFunc(queue, func(msg M) bool { return sentBy(msg).mayBeThere })
}
