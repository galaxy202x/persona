package taskapp

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

var ownerSince = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

func ownerAt(sec int) time.Time { return ownerSince.Add(time.Duration(sec) * time.Second) }

func ownerAsk(id string, sec int) proto.Item {
	return proto.Item{ID: id, Role: "user", Kind: proto.KindText, Text: "Please change it", TS: ownerAt(sec)}
}

func ownerReply(id string, sec int) proto.Item {
	return proto.Item{ID: id, Role: "assistant", Kind: proto.KindText, Text: "Changed it.", TS: ownerAt(sec)}
}

func ownerCall(id string, sec int) proto.Item {
	return proto.Item{ID: id, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: id, Text: "run", TS: ownerAt(sec)}
}

// ownerEnd is a native end, naming the input that opened its turn as Codex and Antigravity do; "" for one that names
// none, as Claude Code's.
func ownerEnd(id, input string, sec int) proto.Item {
	return proto.Item{ID: id, Role: "system", Kind: "turn_duration", TS: ownerAt(sec), TurnDuration: &proto.TurnDuration{TurnID: id, UserItemID: input}}
}

// roundStopOf is the gate's answer for a round one worker ran, with its latest turn and the hub's row of it.
func roundStopOf(t *testing.T, items []proto.Item, row *proto.Session, rowErr error, released ...time.Time) RoundStop {
	t.Helper()
	return ResumedRoundStop(t.Context(), false, []string{"w"}, func(id string) (string, string, *time.Time) {
		if len(released) > 0 {
			return "box", id, &released[0]
		}
		return "box", id, nil
	},
		func(context.Context, string, string) ([]proto.Item, bool) { return items, true },
		func(string, string) (proto.Session, bool, error) {
			if row == nil {
				return proto.Session{}, false, rowErr
			}
			return *row, true, rowErr
		}, ownerSince)
}

// An end counts for the round only when it closes the turn it is written in.
func TestTurnSinceEndNamesItsTurn(t *testing.T) {
	stopped := proto.Item{ID: "n", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: ownerAt(5)}
	steer := ownerAsk("u2-more", 3)
	steer.Queued = true
	image := proto.Item{ID: "u2#media0", Role: "user", Kind: proto.KindImage, TS: ownerAt(1)}
	wake := proto.Item{ID: "w2", Role: "system", Kind: proto.KindNotice, Wake: true, TS: ownerAt(1)}
	type got struct{ written, ended, interrupted bool }
	for _, tc := range []struct {
		name  string
		items []proto.Item
		want  got
	}{
		{"its own end", []proto.Item{ownerAsk("u2", 1), ownerReply("a2", 2), ownerEnd("d2", "u2", 3)}, got{true, true, false}},
		{"the previous turn's late end, after the new prompt and the agent's writing", []proto.Item{ownerAsk("u2", 1), ownerReply("a2", 2), ownerEnd("d1", "u1", 3)}, got{true, false, false}},
		{"the previous turn on the page too", []proto.Item{ownerAsk("u1", -60), ownerReply("a1", -50), ownerAsk("u2", 1), ownerCall("c2", 2), ownerEnd("d1", "u1", 3)}, got{true, false, false}},
		{"the late end between the prompt and the agent's writing", []proto.Item{ownerAsk("u2", 1), ownerEnd("d1", "u1", 2), ownerReply("a2", 3)}, got{true, false, false}},
		{"its own end, then the late one", []proto.Item{ownerAsk("u2", 1), ownerReply("a2", 2), ownerEnd("d2", "u2", 3), ownerEnd("d1", "u1", 4)}, got{true, true, false}},
		{"a stop after the late end is this turn's", []proto.Item{ownerAsk("u2", 1), ownerReply("a2", 2), ownerEnd("d1", "u1", 3), stopped}, got{true, true, true}},
		{"a stop after its own end is late", []proto.Item{ownerAsk("u2", 1), ownerReply("a2", 2), ownerEnd("d2", "u2", 3), stopped}, got{true, true, false}},
		{"steered: the end names the opening prompt", []proto.Item{ownerAsk("u2", 1), ownerReply("a2", 2), steer, ownerReply("b2", 4), ownerEnd("d2", "u2", 5)}, got{true, true, false}},
		{"opened by a background notice: the end names the message taken in", []proto.Item{wake, ownerReply("a2", 2), steer, ownerReply("b2", 4), ownerEnd("d2", "u2-more", 5)}, got{true, true, false}},
		{"a prompt of two items", []proto.Item{ownerAsk("u2#0", 1), image, ownerReply("a2", 2), ownerEnd("d2", "u2#0", 3)}, got{true, true, false}},
		{"an end that names no input", []proto.Item{ownerAsk("u2", 1), ownerReply("a2", 2), ownerEnd("d2", "", 3)}, got{true, true, false}},
		{"a long turn, its prompt not on the page", []proto.Item{ownerCall("c2", 2), ownerReply("a2", 3), ownerEnd("d2", "u2", 4)}, got{true, true, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var g got
			g.written, g.ended, g.interrupted = TurnSince(tc.items, ownerSince)
			if g != tc.want {
				t.Fatalf("TurnSince = %+v, want %+v", g, tc.want)
			}
		})
	}
}

// A round whose turn has only the previous turn's late end is refused; so is one whose only end a compaction wrote.
func TestResumedRoundStopEndOfAnotherTurn(t *testing.T) {
	row := func(c *proto.Compaction) *proto.Session {
		return &proto.Session{SessionID: "w", Agent: "codex", Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: ownerAt(9), Compaction: c}
	}
	finished := ownerAt(6)
	during := &proto.Compaction{State: proto.CompactionDone, StartedAt: ownerAt(3), FinishedAt: &finished}
	running := &proto.Compaction{State: proto.CompactionRunning, StartedAt: ownerAt(3)}
	open := []proto.Item{ownerAsk("u2", 1), ownerReply("a2", 2)}
	with := func(more ...proto.Item) []proto.Item { return append(append([]proto.Item(nil), open...), more...) }
	for _, tc := range []struct {
		name    string
		items   []proto.Item
		row     *proto.Session
		refuses bool
	}{
		{"its own end", with(ownerEnd("d2", "u2", 3)), row(nil), false},
		{"its own end, no row", with(ownerEnd("d2", "u2", 3)), nil, false},
		{"the previous turn's late end", with(ownerEnd("d1", "u1", 3)), row(nil), true},
		{"the end a finished compaction wrote", with(ownerEnd("dc", "", 5)), row(during), true},
		{"an end while a compaction runs", with(ownerEnd("dc", "", 5)), row(running), true},
		{"compacted on the way, then ended", with(ownerReply("b2", 7), ownerEnd("d2", "u2", 8)), row(during), false},
		{"ended, now compacting on its own", with(ownerEnd("d2", "u2", 2)), row(running), false},
		{"ended, then compacted on its own", []proto.Item{ownerAsk("u2", 0), ownerReply("a2", 1), ownerEnd("d2", "u2", 2), ownerEnd("dc", "", 5)}, row(during), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := roundStopOf(t, tc.items, tc.row, nil)
			if got.Refuses() != tc.refuses {
				t.Fatalf("refuses %v (%q), want %v", got.Refuses(), got.reason(), tc.refuses)
			}
			if tc.refuses && !strings.Contains(got.reason(), "box / w stopped in the middle of its turn") {
				t.Fatalf("the refusal does not name the unfinished worker: %q", got.reason())
			}
		})
	}
}

// Runtimes that write no turn end finish by their row, as settling reads them: at rest (idle or done). One that still
// works, waits, or was last heard of before the round does not, nor one that shows its turn was cut off. One that has
// exited with words at the end may have finished or been cut off: the refusal says just that.
func TestResumedRoundStopRuntimesWithoutNativeEnds(t *testing.T) {
	replied := []proto.Item{ownerAsk("u2", 1), ownerCall("c2", 2), ownerReply("a2", 3)}
	inACall := []proto.Item{ownerAsk("u2", 1), ownerReply("a2", 2), ownerCall("c2", 3)}
	stoppedBy := func(it proto.Item) []proto.Item {
		it.Role, it.TS = "system", ownerAt(3)
		return []proto.Item{ownerAsk("u2", 1), ownerReply("a2", 2), it}
	}
	const open, unsure, interrupted = "stopped in the middle of its turn", "cannot tell whether box / w finished the latest round before it stopped, or was cut off in the middle of it", "was interrupted"
	idle, exited := proto.Session{Status: proto.StatusIdle}, proto.Session{Status: proto.StatusOffline}
	with := func(row proto.Session, change func(*proto.Session)) proto.Session {
		change(&row)
		return row
	}
	for _, name := range []string{"antigravity-desktop", "pi", "omp", "opencode", "cursor", "cursor-cli", "kiro", "grok", "hermes", "traex", "paseo", "gemini", "aider", "dsh", "managed-agents"} {
		if !KnownNoNativeTurnEnd(proto.Session{Agent: name}) {
			t.Fatalf("%s is not a runtime without native ends: this table is out of date", name)
		}
		for _, tc := range []struct {
			name  string
			items []proto.Item
			row   proto.Session
			want  string // the refusal says so; "": the round finished
		}{
			{"idle", replied, idle, ""},
			{"done", replied, proto.Session{Status: proto.StatusDone}, ""},
			{"idle, by its row alone", inACall, idle, ""},
			{"working", replied, proto.Session{Status: proto.StatusWorking}, open},
			{"waiting for the owner", replied, proto.Session{Status: proto.StatusBlocked}, open},
			{"unknown", replied, proto.Session{Status: proto.StatusUnknown}, open},
			{"idle with a sub-agent running", replied, with(idle, func(r *proto.Session) { r.Subagents = []proto.Subagent{{Running: true}} }), open},
			{"idle with a message waiting", replied, with(idle, func(r *proto.Session) { r.QueuedRelayed = 1 }), open},
			{"compacting", replied, with(idle, func(r *proto.Session) {
				r.Compaction = &proto.Compaction{State: proto.CompactionRunning, StartedAt: ownerAt(4)}
			}), open},
			{"idle, last heard of before the round", replied, with(idle, func(r *proto.Session) { r.UpdatedAt = ownerAt(-60) }), open},
			{"idle, never said when", replied, with(idle, func(r *proto.Session) { r.UpdatedAt = time.Time{} }), open},
			{"stopped by the user", stoppedBy(proto.Item{ID: "n", Kind: proto.KindNotice, Text: transcript.InterruptedNotice}), idle, interrupted},
			{"stopped, in TRAE's bridge's own kind", stoppedBy(proto.Item{ID: "n", Kind: "turn_aborted"}), idle, interrupted},
			{"at rest after its process failed", replied, with(idle, func(r *proto.Session) { r.TurnError = "OpenCode execution process exited unexpectedly" }), interrupted},
			{"at rest after a stop only its kind tells", replied, with(idle, func(r *proto.Session) { r.TurnErrorKind = proto.TurnErrorStopped }), interrupted},
			{"at rest after its host gave the turn up", replied, with(idle, func(r *proto.Session) { r.FailureReason = "Task failed (exit 1)" }), interrupted},
			{"at rest, its last words the service's error", replied, with(idle, func(r *proto.Session) { r.LastText = "API Error: 529 overloaded" }), interrupted},
			{"at rest, the error only in the transcript", []proto.Item{ownerAsk("u2", 1), {ID: "e", Role: "assistant", Kind: proto.KindText, Text: "API Error: 529 overloaded", TS: ownerAt(3)}}, idle, interrupted},
			{"at rest, a reply about an error", []proto.Item{ownerAsk("u2", 1), {ID: "a2", Role: "assistant", Kind: proto.KindText, Text: "Fixed the crash on API Error: 529.", TS: ownerAt(3)}}, idle, ""},
			{"waiting for the owner, as the hub has it", replied, with(idle, func(r *proto.Session) {
				r.State, r.Work = proto.StateNeedsYou, &proto.WorkState{Phase: proto.WorkBlocked}
			}), open},
			{"at rest, its row's last words a bridge's failure", replied, with(idle, func(r *proto.Session) { r.LastText = transcript.RuntimeErrorLead + "x" }), interrupted},
			{"at rest, stopped at the output limit", stoppedBy(proto.Item{ID: "n", Kind: proto.KindNotice, Text: "输出达到上限，这一轮停了"}), idle, interrupted}, // i18n-ignore: the bridges' own words
			{"at rest, stopped by a filter", stoppedBy(proto.Item{ID: "n", Kind: proto.KindNotice, Text: "这一轮被拦下了"}), idle, interrupted},              // i18n-ignore: the bridges' own words
			{"at rest, the service's error as a notice", stoppedBy(proto.Item{ID: "n", Kind: proto.KindNotice, Text: transcript.APIErrorPrefix + "x"}), idle, interrupted},
			{"at rest, a failure, then what it cost", append(stoppedBy(proto.Item{ID: "n", Kind: proto.KindNotice, Text: transcript.RuntimeError}),
				proto.Item{ID: "c", Role: "system", Kind: proto.KindNotice, Text: "Used 3 credits", TS: ownerAt(3)}), idle, interrupted},
			{"at rest, its last words marked an error", []proto.Item{ownerAsk("u2", 1), {ID: "e", Role: "assistant", Kind: proto.KindText, Text: "no capacity", IsError: true, TS: ownerAt(3)}}, idle, interrupted},
			{"at rest, refused by the model", []proto.Item{ownerAsk("u2", 1), {ID: "e", Role: "assistant", Kind: proto.KindText, Text: "No.", ModelRefusal: &proto.ModelRefusal{}, TS: ownerAt(3)}}, idle, interrupted},
			{"at rest after a call that failed", []proto.Item{ownerAsk("u2", 1), ownerCall("c2", 2), {ID: "r2", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c2", Text: "exit 1", IsError: true, TS: ownerAt(3)}}, idle, ""},
			{"at rest after a failure's notice", stoppedBy(proto.Item{ID: "n", Kind: proto.KindNotice, Text: transcript.RuntimeError}), idle, interrupted},
			{"at rest after a failure's notice with its cause", stoppedBy(proto.Item{ID: "n", Kind: proto.KindNotice, Text: transcript.RuntimeErrorLead + "x"}), idle, interrupted},
			{"at rest after another notice", stoppedBy(proto.Item{ID: "n", Kind: proto.KindNotice, Text: "Used 3 credits"}), idle, ""},
			{"its transcript does write native ends", []proto.Item{ownerAsk("u2", 1), ownerEnd("d1", "u1", 2), ownerReply("a2", 3)}, idle, open},
			{"exited after a reply", replied, exited, unsure},
			{"exited in a call", inACall, exited, interrupted},
			{"exited on a failure", stoppedBy(proto.Item{ID: "n", Kind: proto.KindNotice, Text: transcript.RuntimeError}), exited, interrupted},
			{"exited and archived", replied, with(exited, func(r *proto.Session) { r.Archived = true }), unsure},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				tc.row.SessionID, tc.row.Agent = "w", name
				if tc.row.UpdatedAt.IsZero() && !strings.HasSuffix(tc.name, "never said when") {
					tc.row.UpdatedAt = ownerAt(4)
				}
				got := roundStopOf(t, tc.items, &tc.row, nil)
				if got.Refuses() != (tc.want != "") || !strings.Contains(got.reason(), tc.want) {
					t.Fatalf("refuses %v: %q, want %q", got.Refuses(), got.reason(), tc.want)
				}
			})
		}
	}
	// Released from the task, then given other work: its row at rest speaks of that turn, not of this round's.
	row := proto.Session{SessionID: "w", Agent: "opencode", Status: proto.StatusIdle, UpdatedAt: ownerAt(4)}
	const elsewhere = "cannot tell how box / w ended its part of the latest round (it has gone on to other work since it was released"
	if got := roundStopOf(t, replied, &row, nil, ownerAt(0)); !strings.Contains(got.reason(), elsewhere) {
		t.Errorf("a turn begun after the worker was released finished the round: %q", got.reason())
	}
	failed := row
	failed.TurnError = "The other work failed"
	if got := roundStopOf(t, replied, &failed, nil, ownerAt(0)); !strings.Contains(got.reason(), elsewhere) {
		t.Errorf("other work's failure was told as this round's: %q", got.reason())
	}
	if got := roundStopOf(t, replied, &row, nil, ownerAt(5)); got.Refuses() {
		t.Errorf("a turn finished before the worker was released: %q", got.reason())
	}
	// The same row and transcript of a runtime that writes its ends, or of one nobody named, finish nothing.
	for _, name := range []string{"claude", "codex", "agy", ""} {
		row := proto.Session{SessionID: "w", Agent: name, Status: proto.StatusIdle, UpdatedAt: ownerAt(4)}
		if got := roundStopOf(t, replied, &row, nil); !strings.Contains(got.reason(), open) {
			t.Errorf("%q: an idle row finished a turn without its native end: %q", name, got.reason())
		}
	}
	if got := roundStopOf(t, replied, nil, nil); !strings.Contains(got.reason(), open) {
		t.Errorf("a turn with no end and no row: %q", got.reason())
	}
	if got := roundStopOf(t, replied, nil, context.DeadlineExceeded); !strings.Contains(got.reason(), "could not read the state of box / w") {
		t.Errorf("a row that could not be read: %q", got.reason())
	}
}

// Once a worker is released, a turn it begins is other work's, on every runtime: however it stands or ended, it says
// nothing of this round. A turn begun before the release is still this round's.
func TestResumedRoundStopOtherWorkSinceTheRelease(t *testing.T) {
	stopped := proto.Item{ID: "n", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: ownerAt(3)}
	for _, agent := range []string{"claude", "codex", "agy", "opencode"} {
		row := proto.Session{SessionID: "w", Agent: agent, Status: proto.StatusIdle, UpdatedAt: ownerAt(4)}
		for name, items := range map[string][]proto.Item{
			"ended":              {ownerAsk("u3", 1), ownerReply("a3", 2), ownerEnd("d3", "u3", 3)},
			"running":            {ownerAsk("u3", 1), ownerReply("a3", 2)},
			"stopped":            {ownerAsk("u3", 1), ownerReply("a3", 2), stopped},
			"asked now":          {ownerAsk("u3", 1)},
			"longer than a page": {ownerCall("c3", 1), ownerReply("a3", 2), ownerEnd("d3", "u3", 3)},
		} {
			if got := roundStopOf(t, items, &row, nil, ownerAt(0)); !strings.Contains(got.reason(), "it has gone on to other work since it was released") {
				t.Errorf("%s, other work %s: %q", agent, name, got.reason())
			}
		}
		if got := roundStopOf(t, []proto.Item{ownerAsk("u2", 1), ownerReply("a2", 2), ownerEnd("d2", "u2", 3)}, &row, nil, ownerAt(5)); got.Refuses() {
			t.Errorf("%s: a turn that ended before the release: %q", agent, got.reason())
		}
		// The page can still begin with this round's prompt, when no message of the user's began the other work.
		wake := proto.Item{ID: "w3", Role: "system", Kind: proto.KindNotice, Wake: true, TS: ownerAt(4)}
		image := proto.Item{ID: "u3#media0", Role: "user", Kind: proto.KindImage, TS: ownerAt(4)}
		typed := ownerAsk("q3", 4)
		typed.Queued = true
		stop := stopped
		stop.TS = ownerAt(2)
		row.UpdatedAt = ownerAt(9)
		for name, begins := range map[string]proto.Item{"a notice woke it": wake, "an image": image, "a message typed ahead": typed, "by itself": ownerReply("b3", 4)} {
			after := []proto.Item{begins, ownerReply("a3", 5), ownerEnd("d3", begins.ID, 6)}
			halfway, whole := []proto.Item{ownerAsk("u2", 1), ownerReply("a2", 2)}, []proto.Item{ownerAsk("u2", 1), ownerReply("a2", 1), ownerEnd("d2", "u2", 2)}
			if got := roundStopOf(t, append(slices.Clone(whole), after...), &row, nil, ownerAt(3)); got.Refuses() {
				t.Errorf("%s, %s, after this round's own end: %q", agent, name, got.reason())
			}
			if got := roundStopOf(t, append(append(slices.Clone(halfway), stop), after...), &row, nil, ownerAt(3)); !strings.Contains(got.reason(), "was interrupted") {
				t.Errorf("%s, %s, after this round was stopped: %q", agent, name, got.reason())
			}
			if name == "a message typed ahead" || name == "by itself" {
				continue // without an end before it, such an item is still this turn's
			}
			if got := roundStopOf(t, append(slices.Clone(halfway), after...), &row, nil, ownerAt(3)); !strings.Contains(got.reason(), "it has gone on to other work since it was released") {
				t.Errorf("%s, %s, this round halfway: %q", agent, name, got.reason())
			}
		}
		row.UpdatedAt = ownerAt(4)
		// Released while it worked: what the turn still wrote, and its end, are this round's.
		if got := roundStopOf(t, []proto.Item{ownerAsk("u2", 1), ownerReply("a2", 2), {ID: "k2", Role: "system", Kind: proto.KindNotice, Compact: &proto.Compact{}, TS: ownerAt(4)}, ownerReply("b2", 5), ownerEnd("d2", "u2", 6)}, &row, nil, ownerAt(3)); got.Refuses() {
			t.Errorf("%s: a turn that ended after the release it was in: %q", agent, got.reason())
		}
		// A compaction of its own, in the middle of the turn, ends nothing.
		compacted, over := row, ownerAt(5)
		compacted.Compaction = &proto.Compaction{State: proto.CompactionDone, StartedAt: ownerAt(3), FinishedAt: &over}
		if got := roundStopOf(t, []proto.Item{ownerAsk("u2", 1), ownerReply("a2", 2), ownerEnd("dc", "", 4), ownerReply("b2", 6), ownerEnd("d2", "u2", 7)}, &compacted, nil, ownerAt(3)); agent != "opencode" && got.Refuses() {
			t.Errorf("%s: a turn compacted on the way and ended after the release: %q", agent, got.reason())
		}
		if got := roundStopOf(t, nil, &row, nil, ownerAt(0)); got.Refuses() {
			t.Errorf("%s: an empty transcript: %q", agent, got.reason())
		}
	}
}

// TestRoundStopReadsOnlyTheRoundsOwnTurn draws a worker's whole session: turns that begin with the user's message, a
// notice that woke it, an image, an injected or typed-ahead message, or by itself, with or without an end, some from
// before the round and some from after its release, and reads it as the node pages it. Whatever the mix:
//   - a round whose own last turn wrote and shows no end, or was stopped, is refused, whatever came after;
//   - one whose own native end is on the page is accepted, whatever came after;
//   - once a later message of the user's begins the page, nothing of the round is on it, and it is refused.
func TestRoundStopReadsOnlyTheRoundsOwnTurn(t *testing.T) {
	const native, stopped, none = "native end", "stopped", "no end"
	rapid.Check(t, func(t *rapid.T) {
		agent := rapid.SampledFrom([]string{"claude", "codex", "opencode"}).Draw(t, "agent")
		type turn struct {
			from, to int // its items
			begin    time.Time
			by, end  string
			wrote    bool
		}
		var items []proto.Item
		var turns []turn
		add := func(it proto.Item) proto.Item {
			it.ID, it.Seq, it.TS = fmt.Sprintf("i%d", len(items)), len(items)+1, ownerSince.Add(time.Duration(len(items)*2)*time.Second)
			items = append(items, it)
			return it
		}
		reply := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Working on it."}
		opened := "" // the item that began the turn before, as Codex names it
		for n := range rapid.IntRange(1, 5).Draw(t, "turns") {
			starts := []string{"prompt", "wake", "image", "injected"}
			if n == 0 {
				starts = starts[:1]
			} else if turns[n-1].end != none { // else such an item would still be the turn before's
				starts = append(starts, "by itself")
				if agent != "codex" { // whose reader marks only messages taken in on the way
					starts = append(starts, "typed ahead")
				}
			}
			cur, id, before := turn{from: len(items)}, "", opened
			cur.by = rapid.SampledFrom(starts).Draw(t, "begins with")
			switch cur.by {
			case "prompt":
				id = add(proto.Item{Role: "user", Kind: proto.KindText, Text: "Please change it"}).ID
			case "wake":
				id = add(proto.Item{Role: "system", Kind: proto.KindNotice, Wake: true, Text: transcript.BackgroundTaskUpdate}).ID
			case "image":
				id = add(proto.Item{Role: "user", Kind: proto.KindImage}).ID
			case "injected":
				id = add(proto.Item{Role: "user", Kind: proto.KindText, Text: "From elsewhere", Injected: &proto.Injected{}}).ID
			case "typed ahead":
				id = add(proto.Item{Role: "user", Kind: proto.KindText, Text: "And this", Queued: true}).ID
			case "by itself":
				add(reply)
				cur.wrote = true
			}
			for range rapid.IntRange(0, 3).Draw(t, "writes") {
				switch rapid.SampledFrom([]string{"reply", "call", "message taken in", "compacted"}).Draw(t, "item") {
				case "reply":
					add(reply)
					cur.wrote = true
				case "call":
					add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c", Text: "run"})
					add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "c", Text: "ok"})
					cur.wrote = true
				case "message taken in":
					add(proto.Item{Role: "user", Kind: proto.KindText, Text: "One more thing", Queued: true})
				case "compacted":
					add(proto.Item{Role: "system", Kind: proto.KindNotice, Text: transcript.CompactNotice, Compact: &proto.Compact{Trigger: "auto"}})
				}
			}
			named := ""
			if agent == "codex" {
				named = id
				if before != "" && turns[n-1].end == none && rapid.Bool().Draw(t, "the turn before's end arrives late") {
					add(proto.Item{Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: before}})
				}
			}
			ends := []string{native, stopped, none}
			if agent == "opencode" {
				ends = ends[1:]
			}
			cur.end = rapid.SampledFrom(ends).Draw(t, "ends with")
			switch cur.end {
			case native:
				add(proto.Item{Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{UserItemID: named}})
			case stopped:
				add(proto.Item{Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice})
			}
			cur.to, cur.begin, opened = len(items), items[cur.from].TS, id
			turns = append(turns, cur)
		}

		// The round begins with one of the turns; the worker may be released at any moment from then on.
		first := rapid.IntRange(0, len(turns)-1).Draw(t, "the round begins with turn")
		since, last := turns[first].begin, len(turns)-1
		var released []time.Time
		if rapid.Bool().Draw(t, "released") {
			at := items[rapid.IntRange(turns[first].from, len(items)-1).Draw(t, "released after item")].TS.Add(time.Second)
			released = append(released, at)
			for turns[last].begin.After(at) {
				last--
			}
		}
		own, later := turns[last], last < len(turns)-1

		// The page: from the user's last message, as the node counts them, then from the last message of any kind.
		from := 0
		for i, it := range items {
			if transcript.IsPagePrompt(it) {
				from = i
			}
		}
		_, page := turnread.SplitLastTurn(items[from:])
		from = len(items) - len(page)

		row := proto.Session{SessionID: "w", Agent: agent, Status: proto.StatusIdle, UpdatedAt: items[len(items)-1].TS}
		got := ResumedRoundStop(context.Background(), false, []string{"w"}, func(id string) (string, string, *time.Time) {
			if len(released) > 0 {
				return "box", id, &released[0]
			}
			return "box", id, nil
		}, func(context.Context, string, string) ([]proto.Item, bool) { return page, true },
			func(string, string) (proto.Session, bool, error) { return row, true, nil }, since)

		wroteBefore, openBefore := false, false // by earlier turns of the round that are on the page too
		for _, tn := range turns[first:last] {
			wroteBefore = wroteBefore || tn.wrote && tn.to > from
			openBefore = openBefore || tn.wrote && tn.to > from && tn.end != native
		}
		want, why := false, ""
		switch {
		case from > own.from:
			want, why = true, "none of the round's last turn is on the page"
		case own.end == stopped && own.by == "wake" && !own.wrote:
			return // settling reads a stop right after an end as the ended turn's, a notice between them or not (IsLateNativeAbortAfterTurnEnd)
		case own.end == stopped:
			want, why = true, "the round's last turn was stopped"
		case own.end == native:
			why = "the round's own end is on the page"
		case !own.wrote && openBefore && agent != "opencode":
			want, why = true, "the round wrote, and what it wrote shows no end"
		case !own.wrote && wroteBefore:
			return // the round wrote and ended that, and has begun again without writing yet: either answer is right
		case !own.wrote:
			why = "the round wrote nothing"
		case agent == "opencode" && !later:
			why = "its runtime writes no end, and its row is at rest"
		default:
			want, why = true, "the round's last turn wrote and shows no end"
		}
		if got.Refuses() != want {
			t.Fatalf("refuses %v (%q), want %v: %s\nround since item %d, released %v, page from item %d, items:\n%s", got.Refuses(), got.reason(), want, why, turns[first].from, released, from, describe(items))
		}
	})
}

func describe(items []proto.Item) string {
	var b strings.Builder
	for i, it := range items {
		end := ""
		if it.TurnDuration != nil {
			end = " of " + it.TurnDuration.UserItemID
		}
		fmt.Fprintf(&b, "%d %s %s %s%s queued=%v wake=%v %q\n", i, it.TS.Format("05"), it.Role, it.Kind, end, it.Queued, it.Wake, it.Text)
	}
	return b.String()
}

// A round nobody can tell finished is refused with all three things to know, also while its worker holds the settle:
// why it cannot be told, that nothing was accepted, and the ways on. A co-worker whose computer is away may still finish
// the round, so that comes first.
func TestUnsureRoundRefusalSaysWhatToDo(t *testing.T) {
	const ways = "run this round again, or ask the owner to check the result and mark the task done in the app"
	for _, tc := range []struct {
		name          string
		settled, away bool
		want          []string
		not           string
	}{
		{"its worker holds the settle", false, false, []string{"settle held by box / Worker (", "; " + ways}, "reconnect"},
		{"nothing holds it", true, false, []string{"accepted; " + ways}, "settle held by"},
		{"a co-worker is away", false, true, []string{"far / Away (machine unreachable)", "wait for the unreachable machine to reconnect: its worker may still finish the round. Otherwise " + ways}, "in the middle of its turn"},
	} {
		count := 1
		if tc.away {
			count = 2
		}
		got := FormatResumedAcceptWaitForRound(count, func(i int) (string, string, string, bool, bool, bool, bool, string, proto.Session) {
			if i == 1 {
				return "far", "a", "Away", false, true, false, false, "", proto.Session{}
			}
			return "box", "w", "Worker", true, false, tc.settled, false, "", proto.Session{MachineID: "box", SessionID: "w", Title: "Worker", Status: proto.StatusOffline}
		}, func() RoundStop { return RoundStop{unsure: "cannot tell whether box / w finished"} })
		for _, want := range append(tc.want, "cannot tell whether box / w finished, so the task was not accepted") {
			if !strings.Contains(got, want) {
				t.Errorf("%s: %q does not say %q", tc.name, got, want)
			}
		}
		if strings.Contains(got, tc.not) {
			t.Errorf("%s: %q says %q", tc.name, got, tc.not)
		}
	}
}

// Antigravity leaves no native end on a turn a model error ended: the gate answers as AgyErrorTurnClosed does.
func TestResumedRoundStopAgyErrorEnd(t *testing.T) {
	const boom = "API Error: 503 no capacity"
	failed := []proto.Item{ownerAsk("u2", 1), {ID: "e", Role: "assistant", Kind: proto.KindText, Text: boom, IsError: true, TS: ownerAt(2)}}
	for _, tc := range []struct {
		name    string
		items   []proto.Item
		row     proto.Session
		refuses bool
	}{
		{"ended on the error", failed, proto.Session{Agent: "agy", Status: proto.StatusDone, State: proto.StateIdle, TurnError: boom}, false},
		{"exited on the error", failed, proto.Session{Agent: "antigravity", Status: proto.StatusOffline, TurnError: boom}, false},
		{"still working", failed, proto.Session{Agent: "agy", Status: proto.StatusWorking, State: proto.StateWorking, TurnError: boom}, true},
		{"another error", failed, proto.Session{Agent: "agy", Status: proto.StatusDone, State: proto.StateIdle, TurnError: "API Error: something else"}, true},
		{"no error on the row", failed, proto.Session{Agent: "agy", Status: proto.StatusDone, State: proto.StateIdle}, true},
		{"it went on after the error", append(append([]proto.Item(nil), failed...), ownerCall("c", 3)), proto.Session{Agent: "agy", Status: proto.StatusDone, State: proto.StateIdle, TurnError: boom}, true},
		{"Claude Code on the same error", failed, proto.Session{Agent: "claude", Status: proto.StatusDone, State: proto.StateIdle, TurnError: boom}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.row.SessionID, tc.row.UpdatedAt = "w", ownerAt(4)
			if got := roundStopOf(t, tc.items, &tc.row, nil); got.Refuses() != tc.refuses {
				t.Fatalf("refuses %v (%q), want %v", got.Refuses(), got.reason(), tc.refuses)
			}
			if closed := AgyErrorTurnClosed(tc.row, tc.items, tc.row.TurnError, ownerAt(5)); closed == tc.refuses {
				t.Fatalf("the gate and AgyErrorTurnClosed (%v) disagree", closed)
			}
		})
	}
	// Released, then given other work, which failed: that end is not this round's.
	other := proto.Session{SessionID: "w", Agent: "agy", Status: proto.StatusDone, TurnError: boom, UpdatedAt: ownerAt(4)}
	if got := roundStopOf(t, failed, &other, nil, ownerAt(0)); !strings.Contains(got.reason(), "it has gone on to other work since it was released") {
		t.Errorf("other work's failed turn ended this round: %q", got.reason())
	}
	if got := roundStopOf(t, failed, &other, nil, ownerAt(5)); got.Refuses() {
		t.Errorf("a turn that failed before the worker was released: %q", got.reason())
	}
	older := proto.Session{SessionID: "w", Agent: "agy", Status: proto.StatusDone, TurnError: boom, UpdatedAt: ownerAt(-60)}
	if got := roundStopOf(t, failed, &older, nil); !got.Refuses() {
		t.Error("a row last heard of before the round ended this round's turn")
	}
}
