package donealert

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// Settle is the gate of the finished push. Over random turns of one session, with work left running, looks, mutes and
// Persona's own pushes in between, a turn that ended with nothing to say is never pushed, whatever is unseen from before
// it, and it is over all the same: the turn after it is timed from its own start. Said with words, the same turn is
// decided as if there were no such thing.
func TestRapidQuietEndIsNeverPushed(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		quiet, plain := NewTurns(), NewTurns()
		clock := time.Unix(1_800_000_000, 0).UTC()
		later := func(label string) time.Time {
			clock = clock.Add(time.Duration(rapid.IntRange(1, 4000).Draw(t, label)) * time.Second)
			return clock
		}
		for range rapid.IntRange(1, 6).Draw(t, "turns") {
			start := later("starts")
			quiet.Working("k", start)
			plain.Working("k", start)
			if rapid.Bool().Draw(t, "work seen running") {
				quiet.SawBackground("k", clock)
				plain.SawBackground("k", clock)
			}
			left := rapid.Bool().Draw(t, "leaves work running")
			end := later("ends")
			gen, genPlain := quiet.Ended("k", end, left), plain.Ended("k", end, left)
			sess := proto.Session{SessionID: "s", Status: proto.StatusDone, WokeByTask: rapid.Bool().Draw(t, "woken by its work"), Archived: rapid.Bool().Draw(t, "archived")}
			if left && rapid.Bool().Draw(t, "still running") {
				sess.Background = []proto.BackgroundTask{{ID: "b1", Kind: "shell"}}
			}
			seen, muted, pushed := rapid.Bool().Draw(t, "seen"), rapid.Bool().Draw(t, "muted"), rapid.Bool().Draw(t, "pushed itself")
			at := later("looked at")
			said := sess
			want, _ := plain.Settle("k", genPlain, said, seen, muted, pushed, at, time.Hour)
			nothing := rapid.Bool().Draw(t, "nothing to say")
			if nothing {
				sess.SetQuietEnd(true, start.Add(-time.Minute))
			}
			got, _ := quiet.Settle("k", gen, sess, seen, muted, pushed, at, time.Hour)
			if !nothing && got != want {
				t.Fatalf("an ordinary end: %v, want %v", got, want)
			}
			if nothing && got == FinishPush {
				t.Fatalf("pushed a turn with nothing to say: %+v", sess)
			}
			if nothing && want == FinishPush && !quiet.StartOf("k").IsZero() {
				t.Fatalf("the turn is still open after %v", got)
			}
			if want == FinishHold && got != FinishHold {
				t.Fatalf("its work still runs, and it is not held: %v", got)
			}
		}
	})
}

// State and In classify finished turns in lockstep across all combinations of turn error, trimmed error kind, failure
// reason, work phase, cleanExit, and Windows/POSIX cwd fallbacks.
func TestRapidStateAndInLockstep(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		kinds := []string{
			"",
			proto.TurnErrorUsageLimit,
			" " + proto.TurnErrorUsageLimit + " ",
			proto.TurnErrorStopped,
			"\t" + proto.TurnErrorStopped + "\n",
			proto.TurnErrorNoOutput,
			" " + proto.TurnErrorNoOutput + " ",
			"rate_limited",
			" rate_limited ",
		}
		phases := []proto.WorkPhase{"", proto.WorkWorking, proto.WorkDone, proto.WorkBlocked}
		texts := []string{"", "All set.", "Done.", "I will now"}
		cwds := []string{
			"",
			"/work/demo",
			`C:\Users\dev\demo`,
			`C:\Users\dev\demo\`,
			`D:\`,
		}
		titles := []string{"", "Claude Code", "Feature branch"}

		sess := proto.Session{
			Title:         rapid.SampledFrom(titles).Draw(t, "title"),
			Cwd:           rapid.SampledFrom(cwds).Draw(t, "cwd"),
			LastText:      rapid.SampledFrom(texts).Draw(t, "last_text"),
			AwaitsReply:   rapid.Bool().Draw(t, "awaits_reply"),
			TurnError:     rapid.SampledFrom([]string{"", "   ", "hit limit", "stopped by user"}).Draw(t, "turn_err"),
			TurnErrorKind: rapid.SampledFrom(kinds).Draw(t, "turn_err_kind"),
			FailureReason: rapid.SampledFrom([]string{"", "  ", "crash"}).Draw(t, "failure_reason"),
		}
		if phase := rapid.SampledFrom(phases).Draw(t, "work_phase"); phase != "" {
			sess.Work = &proto.WorkState{
				Phase: phase,
				Line:  rapid.SampledFrom(texts).Draw(t, "work_line"),
			}
		}
		ask := rapid.SampledFrom(texts).Draw(t, "ask")
		cleanExit := rapid.Bool().Draw(t, "clean_exit")

		failed, blocked := State(sess, ask, cleanExit)
		if failed && blocked {
			t.Fatalf("State returned both failed and blocked for %+v", sess)
		}
		title := Title(sess)
		if strings.Contains(title, `\`) {
			t.Fatalf("Title(%q, %q) = %q still contains Windows path separator", sess.Title, sess.Cwd, title)
		}
		head, _ := In(i18n.En, sess, false, ask, "interrupted", cleanExit)
		hasWarn := strings.HasPrefix(head, "⚠️ ")
		hasWait := strings.HasPrefix(head, "⏳ ")
		if failed != hasWarn || blocked != hasWait {
			t.Fatalf("State=(%v,%v) out of lockstep with In head=%q (title=%q, cleanExit=%v, sess=%+v)",
				failed, blocked, head, title, cleanExit, sess)
		}
	})
}

func TestRapidSettleTookNonNegative(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		turns := NewTurns()
		base := time.Unix(1_800_000_000, 0).UTC()
		deltaSec := rapid.IntRange(-3600, 3600).Draw(t, "delta_sec")
		turns.Working("k", base)
		gen := turns.Ended("k", base.Add(time.Duration(deltaSec)*time.Second), false)
		sess := proto.Session{SessionID: "s", Status: proto.StatusDone}
		_, took := turns.Settle("k", gen, sess, false, false, false, base.Add(time.Minute), time.Hour)
		if took < 0 {
			t.Fatalf("Settle returned negative took=%v for deltaSec=%d", took, deltaSec)
		}
	})
}
