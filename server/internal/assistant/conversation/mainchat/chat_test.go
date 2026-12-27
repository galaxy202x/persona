package mainchat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type params = assistantwire.StartParams

// onBothStores runs do with a database and without one.
func onBothStores(t *testing.T, do func(*testing.T, *providers)) {
	t.Run("store", func(t *testing.T) { do(t, newProviders(t)) })
	t.Run("no store", func(t *testing.T) {
		p := newProviders(t)
		p.SetStore(nil)
		do(t, p)
	})
}

func read(t *testing.T, c *Chat) handoff {
	t.Helper()
	h, err := c.readHandoff(t.Context())
	must(t, err)
	return h
}

func TestStartTakesWhatTheOldOneLeft(t *testing.T) {
	onBothStores(t, func(t *testing.T, p *providers) {
		c := p.withMain("old").chat()
		old, carried, err := c.Renew(t.Context(), true, "old")
		if err != nil || old != "old" || !carried || p.selection().main != "" || !p.didArchive("old") || p.titles["old"] == "" {
			t.Fatalf("renew: %q %v %v %+v", old, carried, err, p.selection())
		}
		if _, _, err := c.Renew(t.Context(), true, "old"); code(err) != "main_changed" {
			t.Errorf("a stale replacement: %v", err)
		}
		sess, err := c.Start(t.Context(), params{Text: "Continue"})
		must(t, err)
		if p.selection().main != sess.SessionID || read(t, c).From != "" {
			t.Errorf("start: %+v, left %+v", p.selection(), read(t, c))
		}
		if text := p.started[0].Text; !strings.Contains(text, "the plan so far") || !strings.HasSuffix(text, "Continue") {
			t.Errorf("the start did not carry the handoff: %q", text)
		}
		moved := [][2]string{{"old", sess.SessionID}}
		if !slices.Equal(p.followed, moved) || !slices.Equal(p.granted, moved) {
			t.Errorf("tasks %v, grants %v", p.followed, p.granted)
		}
	})
}

func TestAnEmptyStartKeepsTheHandoffForItsFirstMessage(t *testing.T) {
	onBothStores(t, func(t *testing.T, p *providers) {
		c := p.withMain("old").chat()
		_, _, err := c.Renew(t.Context(), true, "")
		must(t, err)
		id, err := c.ReserveMain(t.Context())
		must(t, err)
		if again, err := c.ReserveMain(t.Context()); err != nil || again != id || len(p.started) != 1 {
			t.Fatalf("reserved %q then %q (%v), starts %d", id, again, err, len(p.started))
		}
		if got := c.FirstMessage(t.Context(), "another", "", "hello"); got != "hello" {
			t.Errorf("another conversation got the handoff: %q", got)
		}
		if got := c.FirstMessage(t.Context(), id, "", "hello"); !strings.Contains(got, "the plan so far") {
			t.Errorf("first message: %q", got)
		}
		if got := c.FirstMessage(t.Context(), id, "", "hello"); got != "hello" {
			t.Errorf("the handoff was used twice: %q", got)
		}
	})
}

// A start the user's newer choice overtook leaves the choice, the handoff and the work alone.
func TestASupersededStartChangesNothing(t *testing.T) {
	for _, op := range []proto.StartOpID{"", "op"} {
		onBothStores(t, func(t *testing.T, p *providers) {
			c := p.withMain("old").chat()
			_, _, err := c.Renew(t.Context(), true, "")
			must(t, err)
			before := read(t, c)
			p.onStart = func() { p.choose(t, "chosen") }
			sess, err := c.Start(t.Context(), params{Text: "Continue", StartOpID: op})
			if err != nil || sess.SessionID == "" {
				t.Fatalf("op %q: the conversation it opened is still answered: %+v %v", op, sess, err)
			}
			if p.selection().main != "chosen" {
				t.Errorf("op %q: main = %q", op, p.selection().main)
			}
			if got := read(t, c); got.From != "old" || got.Summary != before.Summary || got.For != "" {
				t.Errorf("op %q: consumed the handoff: %+v", op, got)
			}
			if len(p.followed)+len(p.granted)+p.formers != 0 {
				t.Errorf("op %q: moved work: %v %v %d", op, p.followed, p.granted, p.formers)
			}
			c.CommitReconciled(t.Context(), sess, "op")
			if p.selection().main != "chosen" {
				t.Errorf("op %q: its receipt overwrote the choice", op)
			}
		})
	}
}

func TestAReconciledStartCommitsItsOwnReservation(t *testing.T) {
	p := newProviders(t)
	c := p.chat()
	reserved, err := p.selection().Reserved(p.selection().Version(), "op")
	must(t, err)
	p.profile.selection = reserved
	c.CommitReconciled(t.Context(), proto.Session{MachineID: box, SessionID: "found"}, "op")
	if p.selection().main != "found" {
		t.Errorf("main = %q", p.selection().main)
	}
	if _, err := c.Start(WithVersion(t.Context(), "earlier"), params{Text: "hi"}); err == nil || len(p.started) != 0 {
		t.Errorf("a queued start from before the change ran: %v", err)
	}
}

func TestAChangeWaitsForAStartAndARotationDoesNot(t *testing.T) {
	onBothStores(t, func(t *testing.T, p *providers) {
		c := p.withMain("old").chat()
		asked, answer := make(chan struct{}), make(chan struct{})
		p.onStart = func() { close(asked); <-answer }
		started, cleared := make(chan string, 1), make(chan error, 1)
		go func() {
			sess, err := c.Start(t.Context(), params{Text: "hi"})
			if err != nil {
				t.Error(err)
			}
			started <- sess.SessionID
		}()
		<-asked
		if _, err := c.cutOver(t.Context(), rotation{}); code(err) != "busy" {
			t.Errorf("a rotation during a start: %v", err)
		}
		go func() { _, err := c.Clear(t.Context(), "old"); cleared <- err }()
		close(answer)
		id := <-started
		if err := <-cleared; code(err) != "main_changed" || p.selection().main != id {
			t.Errorf("the clear crossed the start: %v, main %q", err, p.selection().main)
		}
	})
}

// Whatever order they run in, a conversation is the main one or a former one, never both or neither.
func TestConcurrentChangesKeepOneSelection(t *testing.T) {
	onBothStores(t, func(t *testing.T, p *providers) {
		c := p.chat()
		var all sync.WaitGroup
		for range 4 {
			all.Go(func() { _, err := c.Start(t.Context(), params{Text: "hi"}); must(t, err) })
			all.Go(func() { _, err := c.Clear(t.Context(), ""); must(t, err) })
			all.Go(func() { _, _, err := c.Renew(t.Context(), true, ""); must(t, err) })
			all.Go(func() {
				if _, err := c.RotateIfIdle(t.Context(), time.Now().Add(9*24*time.Hour), &RotationHistory{}); err != nil && code(err) == "" {
					t.Error(err)
				}
			})
			all.Go(func() { _, _ = c.CarriedPick(t.Context()) })
		}
		all.Wait()
		s := p.selection()
		seen := map[string]int{s.main: 1}
		for _, f := range s.former {
			seen[f.session]++
			if !p.didArchive(f.session) {
				t.Errorf("%s was put away and not archived", f.session)
			}
		}
		for id, n := range seen {
			if n != 1 {
				t.Errorf("%q is listed %d times: %+v", id, n, s)
			}
		}
	})
}

func TestHoldKeepsTheMainConversationStill(t *testing.T) {
	p := newProviders(t).withMain("old")
	c := p.chat()
	held := c.Hold()
	cleared := make(chan error, 1)
	go func() { _, err := c.Clear(t.Context(), "old"); cleared <- err }()
	if _, err := c.cutOver(t.Context(), rotation{}); code(err) != "busy" {
		t.Errorf("a rotation while held: %v", err)
	}
	sess, err := held.Start(t.Context(), params{Text: "hi"})
	must(t, err)
	held.Release()
	if err := <-cleared; code(err) != "main_changed" || p.selection().main != sess.SessionID {
		t.Errorf("a clear crossed the hold: %v", err)
	}
}

func TestAFailedSaveKeepsTheMainConversation(t *testing.T) {
	acts := map[string]func(context.Context, *Chat) error{
		"renew": func(ctx context.Context, c *Chat) error { _, _, err := c.Renew(ctx, true, "old"); return err },
		"clear": func(ctx context.Context, c *Chat) error { _, err := c.Clear(ctx, "old"); return err },
		"rotate": func(ctx context.Context, c *Chat) error {
			_, err := c.RotateIfIdle(ctx, time.Now(), &RotationHistory{})
			return err
		},
	}
	for name, act := range acts {
		for _, what := range []string{"settings", "handoff"} {
			t.Run(name+"/"+what, func(t *testing.T) {
				p := newProviders(t).withMain("old")
				c := p.chat()
				earlier := handoff{From: "earlier", Summary: "kept", Until: at}
				must(t, c.saveHandoff(t.Context(), earlier))
				if what == "settings" {
					p.failSave = errSave
				} else {
					p.MemStore().FailPuts(errSave)
				}
				if err := act(t.Context(), c); !errors.Is(err, errSave) {
					t.Fatalf("error = %v", err)
				}
				if p.selection().main != "old" || p.didArchive("old") || len(p.withdrawn) != 0 {
					t.Error("a failed save moved the main conversation")
				}
				// A replacement by hand saves its handoff first, as it always has; the rotation saves all three at once.
				if got := read(t, c); (name == "rotate" || what == "handoff") && got.From != "earlier" {
					t.Errorf("the earlier handoff was lost: %+v", got)
				}
			})
		}
	}
}

func TestRotationCommitsOnce(t *testing.T) {
	p := newProviders(t).withMain("old")
	c := p.chat()
	puts := p.MemStore().Puts()
	old, err := c.RotateIfIdle(t.Context(), time.Now(), &RotationHistory{})
	if err != nil || old != "old" || p.MemStore().Puts() != puts+1 || len(p.beside) != 1 {
		t.Fatalf("rotation: %q %v, %d writes, %d commits", old, err, p.MemStore().Puts()-puts, len(p.beside))
	}
	left, ok := p.beside[0][handoffKey].(handoff)
	s := p.selection()
	if !ok || left.From != "old" || !left.Until.Equal(s.former[0].until) || s.main != "" || s.rotatedFrom == nil || s.rotatedFrom.SessionID != "old" {
		t.Errorf("committed %+v with %+v", s, left)
	}
}

func TestRotationChecksAgainBeforeItCommits(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*providers)
		want   string
	}{
		"a write came": {func(p *providers) { p.refuse = true }, "busy"},
		"another main": {func(p *providers) {
			p.onReserve = func() { p.profile.selection = p.profile.selection.Chosen("chosen", box) }
		}, "main_changed"},
		"the policy changed": {func(p *providers) { p.onReserve = func() { p.profile.rotation.minutes++ } }, "busy"},
		"on standby": {func(p *providers) {
			p.onReserve = func() { p.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{Standby: true}}) }
		}, "busy"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProviders(t).withMain("old")
			tc.change(p)
			if _, err := p.chat().RotateIfIdle(t.Context(), time.Now(), &RotationHistory{}); code(err) != tc.want || len(p.beside) != 0 || p.didArchive("old") {
				t.Errorf("rotation = %v, commits %d", err, len(p.beside))
			}
		})
	}
}

func TestClearClosesTheProcessAfterTheLock(t *testing.T) {
	p := newProviders(t).withMain("old")
	c := p.chat()
	closed := false
	p.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if free := c.mu.TryLock(); !free {
			t.Errorf("%s was asked with the lock held", method)
		} else {
			c.mu.Unlock()
		}
		closed = closed || method == "session.close"
		return nil, nil
	})
	if old, err := c.Clear(t.Context(), ""); err != nil || old != "old" || !closed || !slices.Equal(p.withdrawn, []string{"old"}) {
		t.Errorf("clear: %q %v closed=%v cards=%v", old, err, closed, p.withdrawn)
	}
}

func TestAClearWithNoMainSupersedesAStart(t *testing.T) {
	p := newProviders(t)
	c := p.chat()
	reserved, err := p.selection().Reserved(p.selection().Version(), "op")
	must(t, err)
	p.profile.selection = reserved
	_, err = c.Clear(t.Context(), "")
	must(t, err)
	c.CommitReconciled(t.Context(), proto.Session{MachineID: box, SessionID: "late"}, "op")
	if p.selection().main != "" {
		t.Errorf("a start from before the clear became the main one: %+v", p.selection())
	}
}

func TestAnExternalChoiceKeepsItsReservedID(t *testing.T) {
	onBothStores(t, func(t *testing.T, p *providers) {
		pick := models.ModelPick{MachineID: box, Launcher: proto.ExternalLauncherPrefix + strings.Repeat("a", 32), Model: "m"}
		p.withMain("old").picks["old"] = pick
		c := p.chat()
		_, err := c.Clear(t.Context(), "")
		must(t, err)
		if got, ok := c.CarriedPick(t.Context()); !ok || got != pick {
			t.Fatalf("carried %+v %v", got, ok)
		}
		p.failStart = errors.New("node away")
		for range 2 {
			if _, err := c.Start(t.Context(), params{Text: "hi"}); err == nil || p.selection().main != "" {
				t.Fatalf("a failed start: %v %+v", err, p.selection())
			}
			_, err = c.Clear(t.Context(), "")
			must(t, err)
		}
		id := read(t, c).For
		if p.Store() != nil {
			c = p.chat() // a restarted assistant reads the reservation
			p.MemStore().FailKey(handoffKey, errSave)
			if _, err := c.Start(t.Context(), params{Text: "hi"}); !errors.Is(err, errSave) {
				t.Errorf("an unreadable handoff was taken for none: %v", err)
			}
			p.MemStore().FailKey(handoffKey, nil)
		}
		p.failStart = nil
		sess, err := c.Start(t.Context(), params{Text: "hi", NewSessionID: "forged"})
		if err != nil || id == "" || sess.SessionID != id || p.selection().main != id || len(p.started) != 3 {
			t.Fatalf("reserved %q, started %q (%v) in %d tries", id, sess.SessionID, err, len(p.started))
		}
		for _, in := range p.started {
			if in.NewSessionID != id {
				t.Errorf("a retry asked for %q, not %q", in.NewSessionID, id)
			}
		}
		if c.GrantsExternalStart(t.Context(), box, id, pick) {
			t.Error("the grant outlived its start")
		}
	})
}

func TestExecutionKeepsTheLastObservation(t *testing.T) {
	onBothStores(t, func(t *testing.T, p *providers) {
		c := p.withMain("main").chat()
		p.SetDevices(assistantwire.Device{ID: box, Name: "Box", Online: true})
		p.HandleCalls(func(context.Context, string, string, any) (any, error) {
			return proto.AssistantExecution{State: proto.ExecutionRunning, Source: "runtime", Harness: "codex", Location: &proto.ExecutionLocation{Host: "h"}}, nil
		})
		if got := c.observe(t.Context()); got.State != proto.ExecutionRunning || got.Proxy != "Box" {
			t.Fatalf("running: %+v", got)
		}
		p.SetDevices(assistantwire.Device{ID: box, Name: "Box"})
		if got := c.observe(t.Context()); got.State != proto.ExecutionOffline || got.Location == nil || got.Harness != "codex" || got.Proxy != "Box" {
			t.Errorf("offline: %+v", got)
		}
		p.choose(t, "another")
		if got := c.observe(t.Context()); got.Location != nil || got.Harness != "" {
			t.Errorf("another conversation's observation was shown: %+v", got)
		}
		if raw := fmt.Sprint(mustJSON(t, c.Execution(t.Context()))); raw != `{"session_id":"another","machine_id":"box","state":"offline"}` {
			t.Errorf("reply: %s", raw)
		}
	})
}
