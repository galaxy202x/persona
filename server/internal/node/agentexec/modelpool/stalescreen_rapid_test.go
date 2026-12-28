package modelpool

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// historyRead is a read of the pane's history: from its beginning to its end, a read of the visible screen gives the
// picture it began with.
type historyRead struct {
	from, to time.Duration
	picture  string
}

// staleClaude is a Claude Code terminal whose history is read now and then, on a clock that only Wait moves.
type staleClaude struct {
	*fakePaneDriver
	now   time.Duration
	cycle []string
	mode  string
	reads []historyRead
	keys  int
	blind int // keys pressed while the screen did not show the effect of the one before
}

func (c *staleClaude) look() string {
	for i := range c.reads {
		if r := &c.reads[i]; c.now >= r.from && c.now < r.to {
			if r.picture == "" {
				r.picture = modeFooter(c.mode)
			}
			return r.picture
		}
	}
	return modeFooter(c.mode)
}

func (c *staleClaude) ReadPane(context.Context, string) (string, error) { return c.look(), nil }

func (c *staleClaude) SendKeys(context.Context, string, ...string) error {
	if c.look() != modeFooter(c.mode) {
		c.blind++
	}
	c.keys++
	c.mode = c.cycle[(slices.Index(c.cycle, c.mode)+1)%len(c.cycle)]
	return nil
}

func (c *staleClaude) Wait(d time.Duration) {
	for end := c.now + d; c.now < end; c.look() { // a history read that begins meanwhile takes its picture
		c.now += min(10*time.Millisecond, end-c.now)
	}
}

// modeList is what the node lists for the session in the terminal.
type modeList struct {
	TerminalPort
	pane   string // where the session runs
	mode   string
	inTurn bool // a change of mode holds the terminal
}

func (l *modeList) NoteModes(_, mode, _ string)         { l.mode = mode }
func (l *modeList) NotifySoon()                         {}
func (l *modeList) TryModesInput(string) (func(), bool) { return func() {}, !l.inTurn }
func (l *modeList) Agent(string) (host.Agent, bool)     { return host.Agent{PaneID: l.pane}, true }

func modeFooter(mode string) string {
	return "────────────\n❯ \n────────────\n" + map[string]string{
		"default": "? for shortcuts", "acceptEdits": "accept edits on", "plan": "plan mode on",
		"auto": "auto mode on", proto.ModeBypass: "bypass permissions on",
	}[mode] + "\n"
}

// TestRapidStaleScreenModeSwitch changes the mode of generated terminals while their history is read at any time and
// for any long: no key goes in blind, the change ends in time, success is the requested mode in the fewest keys, one
// history read of herdr's length never fails it, and after a failure the list follows the terminal.
func TestRapidStaleScreenModeSwitch(t *testing.T) {
	const pane, longest = "w1:p1", 15 * time.Second
	rapid.Check(t, func(rt *rapid.T) {
		cycle := slices.Clone(tuiModeCycle[:rapid.IntRange(2, len(tuiModeCycle)).Draw(rt, "cycle")])
		start := rapid.IntRange(0, len(cycle)-1).Draw(rt, "start")
		target := rapid.SampledFrom(tuiModeCycle).Draw(rt, "target")
		c := &staleClaude{fakePaneDriver: &fakePaneDriver{}, cycle: cycle, mode: cycle[start]}
		var stale, at time.Duration
		for range rapid.IntRange(0, 3).Draw(rt, "history reads") {
			from := at + time.Duration(rapid.IntRange(0, 3000).Draw(rt, "gap ms"))*time.Millisecond
			at = from + time.Duration(rapid.IntRange(1, 30_000).Draw(rt, "lasts ms"))*time.Millisecond
			c.reads, stale = append(c.reads, historyRead{from: from, to: at}), stale+at-from
		}
		list := &modeList{pane: pane, mode: cycle[start]}
		edits := NewTerminalEdits(list, &TerminalPicks{}, 0)
		c.look()

		changed, err := edits.DriveMode(t.Context(), c, "s1", pane, target)
		away := -1
		if i := slices.Index(cycle, target); i >= 0 {
			away = (i - start + len(cycle)) % len(cycle)
		}
		switch {
		case c.blind > 0:
			rt.Fatalf("%d of %d keys went in blind", c.blind, c.keys)
		case c.now >= 20*time.Second: // planThenSet
			rt.Fatalf("took %v", c.now)
		case changed != (c.keys > 0):
			rt.Fatalf("changed = %v after %d keys", changed, c.keys)
		case err == nil && (c.mode != target || c.keys != away):
			rt.Fatalf("done in %s after %d keys, want %s after %d", c.mode, c.keys, target, away)
		case err != nil && away >= 0 && stale <= longest:
			rt.Fatalf("failed after %v of history reads: %v", stale, err)
		case away >= 0 && c.keys > away:
			rt.Fatalf("%d keys, past the target %d away", c.keys, away)
		case err == nil || !changed:
			return
		}
		c.now = max(c.now, at) // the history was read
		edits.SeeMode(pane, c.look())
		if list.mode != c.mode {
			rt.Fatalf("lists %s, the terminal is in %s", list.mode, c.mode)
		}
	})
}

// TestSeeModeFollowsOnlyAFailedChange: a screen says the session's mode only after a change that failed in its pane,
// once, and never while another change is under way or for a session that has left the pane.
func TestSeeModeFollowsOnlyAFailedChange(t *testing.T) {
	const pane = "w1:p1"
	failed := func(t *testing.T) (*modeList, TerminalEdits) {
		t.Helper()
		c := &staleClaude{fakePaneDriver: &fakePaneDriver{}, cycle: tuiModeCycle, mode: "acceptEdits", reads: []historyRead{{to: time.Hour}}}
		l := &modeList{pane: pane, mode: "default"} // the user pressed shift+tab at the computer
		n := NewTerminalEdits(l, &TerminalPicks{}, 0)
		if changed, err := n.DriveMode(t.Context(), c, "s1", pane, "auto"); !changed || err == nil || c.keys != 1 {
			t.Fatalf("changed=%v err=%v keys=%d", changed, err, c.keys)
		}
		if l.mode != "acceptEdits" {
			t.Fatalf("lists %s, the terminal last showed acceptEdits", l.mode)
		}
		return l, n
	}
	see := func(t *testing.T, l *modeList, n TerminalEdits, on, text, want string) {
		t.Helper()
		if n.SeeMode(on, text); l.mode != want {
			t.Fatalf("lists %s after %q on %s, want %s", l.mode, text, on, want)
		}
	}
	l, n := failed(t)
	see(t, l, n, "w1:p2", modeFooter("plan"), "acceptEdits")
	see(t, l, n, pane, modeFooter("acceptEdits"), "acceptEdits") // the old picture settles nothing
	see(t, l, n, pane, "a dialog hides the footer", "acceptEdits")
	l.inTurn = true
	see(t, l, n, pane, modeFooter("plan"), "acceptEdits")
	l.inTurn, l.pane = false, "w1:p2"
	see(t, l, n, pane, modeFooter("plan"), "acceptEdits")
	l.pane = pane
	see(t, l, n, pane, modeFooter("plan"), "plan")
	see(t, l, n, pane, modeFooter("auto"), "plan") // settled: later screens say nothing, as before

	l, n = failed(t)
	c := &staleClaude{fakePaneDriver: &fakePaneDriver{}, cycle: tuiModeCycle, mode: "plan"}
	if _, err := n.DriveMode(t.Context(), c, "s1", pane, "auto"); err != nil {
		t.Fatal(err)
	}
	l.mode = "auto" // as its caller notes it
	see(t, l, n, pane, modeFooter("plan"), "auto")
}
