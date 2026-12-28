package testkit

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

// modeCycle is what shift+tab walks through in a Claude Code started without bypass permissions.
var modeCycle = []string{"default", "acceptEdits", "plan", "auto"}

// modeScreen is Claude Code at rest in mode.
func modeScreen(mode string) string {
	return "────────────\n❯ \n────────────\n" + map[string]string{
		"default":     "? for shortcuts",
		"acceptEdits": "⏵⏵ accept edits on (shift+tab to cycle)",
		"plan":        "⏸ plan mode on (shift+tab to cycle)",
		"auto":        "⏵⏵ auto mode on (shift+tab to cycle)",
	}[mode] + "\n"
}

// staleTerminal takes every key at once, while a read of its screen gives the picture from before the first key until
// the history read that began before it is done (#45688).
type staleTerminal struct {
	d     ModelQueue
	went  []string // the mode it was in at the start, then after each key
	stale bool
}

// startStale is d's terminal in mode, which the list shows too. The history read ends lasts after the first key; a
// negative one does not end by itself.
func startStale(d ModelQueue, mode string, lasts time.Duration) *staleTerminal {
	s := &staleTerminal{d: d, went: []string{mode}, stale: lasts != 0}
	d.NoteModes(mode, "")
	s.redraw()
	d.OnKeys(func(keys []string) {
		if !slices.Equal(keys, []string{"shift+tab"}) {
			return // counted by Typed
		}
		if len(s.went) == 1 && lasts > 0 {
			time.AfterFunc(lasts, s.historyRead)
		}
		s.went = append(s.went, modeCycle[(slices.Index(modeCycle, s.mode())+1)%len(modeCycle)])
		if !s.stale {
			s.redraw()
		}
	})
	return s
}

func (s *staleTerminal) mode() string { return s.went[len(s.went)-1] }
func (s *staleTerminal) redraw()      { s.d.SetScreens(modeScreen(s.mode()), modeScreen(s.mode())) }

// historyRead ends the history read: the screen reads as it is again.
func (s *staleTerminal) historyRead() {
	s.stale = false
	s.redraw()
}

// virtually runs f on a clock that only waiting moves, from now on: what f times compares with what came before it.
func virtually(t *testing.T, f func()) {
	t.Helper()
	now := time.Now().Round(0)
	synctest.Test(t, func(*testing.T) {
		time.Sleep(now.Sub(time.Now())) // the bubble starts in 2000
		f()
	})
}

// setMode asks for mode through session.modes and says how long it waited.
func (s *staleTerminal) setMode(t *testing.T, mode string) (took time.Duration, err error) {
	t.Helper()
	virtually(t, func() {
		begun := time.Now()
		_, err = s.d.Request(map[string]any{"session_id": s.d.SessionID, "permission_mode": mode})
		took = time.Since(begun)
	})
	return took, err
}

// wantListed waits, with nothing sent or pressed, until the list shows the mode the terminal is in.
func (s *staleTerminal) wantListed(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for s.d.Row().PermissionMode != s.mode() {
		if time.Now().After(deadline) {
			t.Fatalf("the list shows %q, the terminal is in %q", s.d.Row().PermissionMode, s.mode())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// CheckTerminalModeSwitchWaitsOutAHistoryRead: each key goes in once, the next only after its effect was seen, and a
// screen that is not stale costs nothing beyond the look after each key.
func CheckTerminalModeSwitchWaitsOutAHistoryRead(t *testing.T, fixture ModelQueueFixture) {
	const look = 350 * time.Millisecond
	for _, c := range []struct {
		name, from, to string
		keys           int
		lasts          time.Duration
	}{
		{"nobody reads history", "acceptEdits", "plan", 1, 0},
		{"nobody reads history, three keys", "default", "auto", 3, 0},
		{"one key", "acceptEdits", "plan", 1, 4 * time.Second},
		{"three keys", "default", "auto", 3, 4 * time.Second},
		{"herdr's longest read", "acceptEdits", "plan", 1, 15 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := fixture(t, "idle", true)
			s := startStale(d, c.from, c.lasts)
			took, err := s.setMode(t, c.to)
			if err != nil {
				t.Fatalf("%v, after %v", err, s.went)
			}
			if len(s.went)-1 != c.keys || s.mode() != c.to || len(d.Typed()) != c.keys {
				t.Fatalf("went through %v, typed %v; want %d keys to %s", s.went, d.Typed(), c.keys, c.to)
			}
			if usual := time.Duration(c.keys) * look; took < usual || took > usual+c.lasts || c.lasts == 0 && took != usual {
				t.Fatalf("took %v with a history read of %v", took, c.lasts)
			}
			if mode := d.Row().PermissionMode; mode != c.to {
				t.Fatalf("the list shows %q", mode)
			}
		})
	}
}

// CheckTerminalModeSwitchUnseenIsUnknown: a key whose effect stays unseen is the last one. The answer says the outcome
// is unknown within planThenSet (20 s), the shortest wait of any caller, and the list follows the terminal by itself
// once its screen reads as it is, whether the Agent rests or works.
func CheckTerminalModeSwitchUnseenIsUnknown(t *testing.T, fixture ModelQueueFixture) {
	for _, status := range []string{"idle", "working"} {
		t.Run(status, func(t *testing.T) {
			d := fixture(t, status, true)
			s := startStale(d, "acceptEdits", -1)
			took, err := s.setMode(t, "plan")
			if !slices.Equal(s.went, []string{"acceptEdits", "plan"}) || len(d.Typed()) != 1 {
				t.Fatalf("went through %v, typed %v; want one key", s.went, d.Typed())
			}
			var refused *rpc.Error
			var data struct {
				Delivered string `json:"delivered"`
				Retryable *bool  `json:"retryable"`
			}
			if !errors.As(err, &refused) || json.Unmarshal(refused.Data, &data) != nil || refused.Code != d.ModesTUIFailed ||
				data.Delivered != "unknown" || data.Retryable == nil || *data.Retryable {
				t.Fatalf("answered %+v", err)
			}
			if took <= 15*time.Second || took >= 20*time.Second {
				t.Fatalf("gave up after %v", took)
			}
			s.historyRead()
			if status == "working" {
				d.ReadLive()
			}
			s.wantListed(t)
			if len(d.Typed()) != 1 {
				t.Fatalf("typed %v while correcting the list", d.Typed())
			}
		})
	}
}
