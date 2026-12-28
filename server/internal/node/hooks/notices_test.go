package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/stoploss"
)

const never = time.Duration(-1)

// onThisSide is a try that fails before it gets to the manager, on a connection that goes on.
const onThisSide = "on this side"

// noticeRun is one notification and what happens around it, in times since the command asked. Its connection is as
// rpc.Peer's: a call waits through a lost transport, reaches the manager once it is resumed, and fails when it ends.
type noticeRun struct {
	lost, resumed, ended time.Duration // of the transport; never: it does not happen
	think                time.Duration // how long the manager takes to answer
	refuse               []string      // the codes the manager answers first, one a try; onThisSide: it is not reached
	leave                time.Duration // when the command goes away
	replaced             bool          // the node's session ends a moment before its peer, as when a new connection takes over
}

// noticeStop is a stop by the user, and when it is lifted again (never: it is not). The notification comes from a session
// started for task "mine" in the workspace of task "leader" (launcher "claude", model "opus"), in a pane that is closed
// when something is stopped.
type noticeStop struct {
	at, lifted time.Duration
	scope      proto.StopLossScope
	target     string
}

var stopNothing = noticeStop{at: never}

// holds says whether the notification is stopped, a time after the command asked.
func (s noticeStop) holds(at time.Duration) bool {
	return s.at != never && s.at <= at && (s.lifted == never || at < s.lifted) && s.target != "todo:other"
}

// noticeEnd is what came of it.
type noticeEnd struct {
	told    nodeclient.NotifyReply
	toldAt  time.Duration
	onDisk  bool // in the spool when the command was told
	taken   int  // how often the manager took it as new
	refused int
	ids     map[string]bool // the ids the manager was given
	kept    []spoolEntry
	tries   int
	late    []time.Duration // the tries after the first that were made although it was stopped
	next    int             // how many the next connection's replay sent of what was kept
}

type runLink struct {
	start time.Time
	run   noticeRun
	done  chan struct{}
}

func (l *runLink) Lost() bool {
	at := time.Since(l.start)
	return l.run.lost != never && at >= l.run.lost && (l.run.resumed == never || at < l.run.resumed) && !l.over()
}

func (l *runLink) Done() <-chan struct{} { return l.done }

func (l *runLink) over() bool {
	select {
	case <-l.done:
		return true
	default:
		return false
	}
}

// up waits until something can go over the connection; false when it ended first, or ctx did.
func (l *runLink) up(ctx context.Context) bool {
	for l.Lost() {
		select {
		case <-time.After(time.Millisecond):
		case <-l.done:
			return false
		case <-ctx.Done():
			return false
		}
	}
	return !l.over() && ctx.Err() == nil
}

func (run noticeRun) play(t *testing.T, stop noticeStop) (end noticeEnd) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		l := &runLink{start: start, run: run, done: make(chan struct{})}
		life, endSession := context.WithCancel(t.Context())
		defer endSession()
		session := WithNodeLife(life, life)
		if run.ended != never {
			over := func() { close(l.done); endSession() } // as Node.Serve: the peer first
			if run.replaced {
				over = func() { endSession(); time.AfterFunc(5*time.Millisecond, func() { close(l.done) }) }
			}
			time.AfterFunc(run.ended, over)
		}
		command, leave := context.WithCancel(session)
		defer leave()
		if run.leave != never {
			time.AfterFunc(run.leave, leave)
		}
		sp := OpenSpool(filepath.Join(t.TempDir(), SpoolFile))
		end.ids = map[string]bool{}
		known := map[string]bool{}
		call := func(ctx context.Context, _ nodeclient.Request, id string) (nodeclient.NotifyReply, error) {
			if n, live := ctx.Value(liveKey{}).(int); !live || n != end.tries { // only the first goes to an older manager without its id
				t.Errorf("try %d says it is %v", end.tries, ctx.Value(liveKey{}))
			}
			if at := time.Since(start); end.tries > 0 && at != stop.at && stop.holds(at) && !l.over() {
				end.late = append(end.late, at)
			}
			end.tries++
			gone := func() error {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return errors.New("rpc: not resumed within 1m0s") // the end's cause, as a call reports it
			}
			if !l.up(ctx) {
				return nodeclient.NotifyReply{}, gone()
			}
			end.ids[id] = true
			if end.refused < len(run.refuse) {
				if end.refused++; run.refuse[end.refused-1] == onThisSide {
					return nodeclient.NotifyReply{Error: onThisSide}, errors.New(onThisSide)
				}
				return nodeclient.NotifyReply{Error: "refused"}, &rpc.Error{Code: run.refuse[end.refused-1], Message: "refused"}
			}
			if !known[id] {
				known[id] = true
				end.taken++
			}
			select {
			case <-time.After(run.think):
			case <-l.done:
			case <-ctx.Done():
			}
			if !l.up(ctx) {
				return nodeclient.NotifyReply{}, gone()
			}
			return nodeclient.NotifyReply{Sent: true}, nil
		}
		var state stoploss.NodeState
		state.Reset()
		state.ObserveManagerSync(true)
		if stop.at != never {
			begin := func() {
				state.ApplySync(proto.StopLossSnapshot{Revision: 1, MachineID: "box", Directives: []proto.StopLossDirective{
					{ID: "sl-1", Scope: stop.scope, Target: stop.target, Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 1},
				}})
			}
			if stop.at == 0 {
				begin()
			} else {
				time.AfterFunc(stop.at, begin)
			}
			if stop.lifted != never {
				time.AfterFunc(stop.lifted, func() { state.ApplySync(proto.StopLossSnapshot{Revision: 2, MachineID: "box"}) })
			}
		}
		replay := (&Replay{logf: t.Logf, ownPane: func(string) string { return "resolved" }, notifyCall: call}).WithStopLoss(&state,
			func(session string) (workflow, direction, launcher, model string) {
				if session != "s-mine" {
					return "", "", "", ""
				}
				return "todo:leader", "", "claude", "opus"
			}, func(p string) string {
				if p != "resolved" {
					t.Errorf("asked for the session of pane %q", p)
				}
				if stop.at != never && time.Since(start) > stop.at {
					return ""
				}
				return "s-mine"
			}, func(session string) string { return map[string]string{"s-mine": "mine"}[session] })
		var o Observer
		input := json.RawMessage(`{"title":"Build done"}`)
		sent := nodeclient.Request{Kind: "notify", Input: input, Pane: "as it came"}
		end.told = o.Notify(WithCall(command, sent), l, sp, nodeclient.Request{Kind: "notify", Input: input, Pane: "resolved"}, replay)
		end.toldAt = time.Since(start)
		end.onDisk = len(sp.Load()) == 1
		<-time.After(time.Hour) // whatever else was to happen has
		o.Wait(time.Second)
		end.kept = sp.Load()
		if !l.over() {
			close(l.done)
		}
		replay.notifyCall = func(context.Context, nodeclient.Request, string) (nodeclient.NotifyReply, error) {
			end.next++
			return nodeclient.NotifyReply{Sent: true}, nil
		}
		if again := replay.RetryNotificationsOnce(t.Context(), sp); again || len(sp.Load()) != 0 {
			t.Errorf("after the next connection's replay: again %t, %d kept", again, len(sp.Load()))
		}
	})
	return end
}

func (e noticeEnd) check(fail func(string, ...any), run noticeRun, stop noticeStop) {
	if e.tries == 0 && run.leave != 0 && run.ended != 0 {
		fail("no try was made")
	}
	if len(e.late) > 0 {
		fail("stopped after %s, and tried after %v", stop.at, e.late)
	}
	if want := len(e.kept); !stop.holds(time.Hour) && e.next != want || stop.holds(time.Hour) && e.next != 0 {
		fail("the next connection sent %d of %d kept", e.next, want)
	}
	if len(e.kept) > 1 || len(e.ids) > 1 {
		fail("kept %d times under %d ids", len(e.kept), len(e.ids))
	}
	kept := len(e.kept) == 1
	if e.told.Queued && !e.onDisk {
		fail("told kept, and it was not on disk")
	}
	if e.taken == 0 && !kept && e.told.Queued && len(run.refuse) == 0 && !stop.holds(max(stop.at, 0)) {
		fail("told kept, and nobody has it")
	}
	if kept && run.ended == never {
		fail("still in the spool although the connection goes on")
	}
	if e.told.Error == context.Canceled.Error() && e.toldAt != run.leave {
		fail("a command that did not leave was told %+v after %s", e.told, e.toldAt)
	}
	if kept && !e.told.Queued {
		fail("kept, and the command was told %+v", e.told)
	}
	if e.told.Sent && (e.taken != 1 || kept) {
		fail("told sent: taken %d times, kept %t", e.taken, kept)
	}
	if kept {
		if got := e.kept[0]; got.Request.Pane != "as it came" || got.Kind != "notify" || len(e.ids) == 1 && !e.ids[got.ID] {
			fail("kept %+v, the manager was given %v", got, e.ids)
		}
	}
	if e.toldAt > NoticeWait {
		fail("the command waited %s", e.toldAt)
	}
	seen := run.lost != never && run.lost < NoticeWait && (run.resumed == never || run.resumed > run.lost+lostCheck)
	if seen && e.told.Queued && e.toldAt > run.lost+lostCheck {
		fail("lost after %s, told after %s", run.lost, e.toldAt)
	}
}

// What becomes of a notification in each situation around a dropped connection.
func TestNoticeOutlivesTheCommandAndTheConnection(t *testing.T) {
	const s = time.Second
	queued := nodeclient.NotifyReply{Queued: true}
	for _, tc := range []struct {
		name  string
		run   noticeRun
		told  nodeclient.NotifyReply
		taken int
		kept  bool
	}{
		{"answered", noticeRun{never, never, never, s, nil, never, false}, nodeclient.NotifyReply{Sent: true}, 1, false},
		{"refused", noticeRun{never, never, never, s, []string{"muted"}, never, false}, nodeclient.NotifyReply{Error: "refused"}, 0, false},
		{"lost before, taken back", noticeRun{0, 40 * s, never, s, nil, never, false}, queued, 1, false},
		{"lost before, not taken back", noticeRun{0, never, 60 * s, s, nil, never, false}, queued, 0, true},
		{"lost with the answer on its way, taken back", noticeRun{2 * s, 40 * s, never, 3 * s, nil, never, false}, queued, 1, false},
		{"lost with the answer on its way, not taken back", noticeRun{2 * s, never, 60 * s, 3 * s, nil, never, false}, queued, 1, true},
		{"ended without a loss", noticeRun{never, never, 2 * s, 3 * s, nil, never, false}, queued, 1, true},
		{"replaced by a new connection", noticeRun{never, never, 2 * s, 3 * s, nil, never, true}, queued, 1, true},
		{"the manager is slow", noticeRun{never, never, never, 5 * time.Minute, nil, never, false}, queued, 1, false},
		{"the command leaves", noticeRun{never, never, 60 * s, 30 * s, nil, 2 * s, false}, nodeclient.NotifyReply{Error: context.Canceled.Error()}, 1, false},
		{"the command leaves after it was told", noticeRun{0, 40 * s, never, s, nil, 2 * s, false}, queued, 1, false},
		{"the hub is away for a moment", noticeRun{never, never, never, s, []string{nodeproto.ErrHubAway, nodeproto.ErrSpoolBusy}, never, false}, queued, 1, false},
		{"the hub is away, then the connection ends", noticeRun{never, never, 20 * s, s, []string{nodeproto.ErrHubAway}, never, false}, queued, 0, true},
		{"refused after it was told, then taken", noticeRun{0, 40 * s, never, s, []string{"unavailable"}, never, false}, queued, 1, false},
		{"failed on this side after it was told, then taken", noticeRun{0, 40 * s, never, s, slices.Repeat([]string{onThisSide}, 3*SpoolTriesMost), never, false}, queued, 1, false},
		{"refused for good after it was told", noticeRun{0, 40 * s, never, s, slices.Repeat([]string{"muted"}, SpoolTriesMost), never, false}, queued, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			end := tc.run.play(t, stopNothing)
			end.check(t.Errorf, tc.run, stopNothing)
			if end.told != tc.told || end.taken != tc.taken || (len(end.kept) == 1) != tc.kept {
				t.Fatalf("told %+v, taken %d times, kept %v; want %+v, %d, %t", end.told, end.taken, end.kept, tc.told, tc.taken, tc.kept)
			}
		})
	}
}

// A notification that waits for its next try is not sent any more once the user stopped what it is about. The first try is
// made whatever was stopped. When the connection ends first, the notification is left to the next one's replay, which
// asks what is stopped by then.
func TestAStoppedNotificationIsNotTriedAgain(t *testing.T) {
	const s = time.Second
	away := noticeRun{lost: never, resumed: never, ended: never, leave: never, refuse: []string{nodeproto.ErrHubAway}}
	cut := away
	cut.ended = 20 * s
	all := noticeStop{10 * s, never, proto.StopLossScopeMachine, "*"}
	for name, tc := range map[string]struct {
		run                noticeRun
		stop               noticeStop
		tries, kept, later int
	}{
		"nothing":                      {away, stopNothing, 2, 0, 0},
		"everything":                   {away, all, 1, 0, 0},
		"everything, before":           {away, noticeStop{0, never, all.scope, all.target}, 1, 0, 0},
		"everything, for a moment":     {away, noticeStop{10 * s, 20 * s, all.scope, all.target}, 2, 0, 0},
		"its task":                     {away, noticeStop{10 * s, never, proto.StopLossScopeWorkflow, "todo:mine"}, 1, 0, 0},
		"its leader's task":            {away, noticeStop{10 * s, never, proto.StopLossScopeWorkflow, "todo:leader"}, 1, 0, 0},
		"its launcher":                 {away, noticeStop{10 * s, never, proto.StopLossScopeLauncher, "claude"}, 1, 0, 0},
		"its model":                    {away, noticeStop{10 * s, never, proto.StopLossScopeModel, "opus"}, 1, 0, 0},
		"another task":                 {away, noticeStop{10 * s, never, proto.StopLossScopeWorkflow, "todo:other"}, 2, 0, 0},
		"its task, then it is cut off": {cut, noticeStop{10 * s, never, proto.StopLossScopeWorkflow, "todo:mine"}, 2, 1, 0},
		"its task, for a moment, then it is cut off": {cut, noticeStop{10 * s, 30 * s, proto.StopLossScopeWorkflow, "todo:mine"}, 2, 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			end := tc.run.play(t, tc.stop)
			end.check(t.Errorf, tc.run, tc.stop)
			if !end.told.Queued || end.tries != tc.tries || len(end.kept) != tc.kept || end.next != tc.later {
				t.Errorf("told %+v, %d tries, %d kept, %d sent later; want %d, %d, %d", end.told, end.tries, len(end.kept), end.next, tc.tries, tc.kept, tc.later)
			}
		})
	}
}

func TestNoticeInAnyOrderOfEvents(t *testing.T) {
	rapid.Check(t, func(r *rapid.T) {
		at := func(name string, from time.Duration) time.Duration {
			if !rapid.Bool().Draw(r, name+" happens") {
				return never
			}
			return from + time.Duration(rapid.IntRange(0, 700).Draw(r, name))*100*time.Millisecond
		}
		run := noticeRun{lost: at("lost", 0), resumed: never, ended: never, leave: at("leave", 0)}
		if run.lost == never {
			run.ended = at("replaced", 0)
		} else if run.resumed = at("resumed", run.lost); run.resumed == never {
			run.ended = run.lost + time.Minute // the window ran out
		}
		run.think = time.Duration(rapid.IntRange(0, 400).Draw(r, "think")) * 100 * time.Millisecond
		run.replaced = run.ended != never && rapid.Bool().Draw(r, "replaced")
		run.refuse = rapid.SliceOfN(rapid.SampledFrom([]string{nodeproto.ErrHubAway, nodeproto.ErrSpoolBusy, "muted", onThisSide}), 0, 3).Draw(r, "refuse")
		stop := noticeStop{at: at("stopped", 0)}
		if stop.lifted = never; stop.at != never {
			stop.lifted = at("lifted", stop.at)
			stop.scope = rapid.SampledFrom([]proto.StopLossScope{proto.StopLossScopeMachine, proto.StopLossScopeWorkflow, proto.StopLossScopeLauncher, proto.StopLossScopeModel}).Draw(r, "scope")
			stop.target = map[proto.StopLossScope]string{proto.StopLossScopeMachine: "*", proto.StopLossScopeLauncher: "claude", proto.StopLossScopeModel: "opus"}[stop.scope]
			if stop.scope == proto.StopLossScopeWorkflow {
				stop.target = rapid.SampledFrom([]string{"todo:mine", "todo:leader", "todo:other"}).Draw(r, "task")
			}
		}
		end := run.play(t, stop)
		end.check(func(format string, args ...any) { r.Errorf(format+" (%+v)", append(args, end)...) }, run, stop)
	})
}

func TestNoticeProblem(t *testing.T) {
	for input, want := range map[string]string{
		`{"title":"x"}`: "", `{"body":"x"}`: "", `{"title":" ","body":""}`: "the notification is empty", `[]`: "bad request",
	} {
		if got := NoticeProblem(json.RawMessage(input)); got != want {
			t.Errorf("%s: %q, want %q", input, got, want)
		}
	}
}

// A notification the spool cannot take is not called kept, and the manager is not asked for it any more.
func TestNoticeThatCannotBeKept(t *testing.T) {
	l := &runLink{start: time.Now(), run: noticeRun{lost: 0, resumed: never, ended: never}, done: make(chan struct{})}
	defer close(l.done)
	stopped := make(chan struct{})
	folder := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(folder, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var o Observer
	rep := o.Notify(t.Context(), l, OpenSpool(filepath.Join(folder, SpoolFile)),
		nodeclient.Request{Kind: "notify", Input: json.RawMessage(`{"title":"x"}`)},
		&Replay{notifyCall: func(ctx context.Context, _ nodeclient.Request, _ string) (nodeclient.NotifyReply, error) {
			<-ctx.Done()
			close(stopped)
			return nodeclient.NotifyReply{}, ctx.Err()
		}})
	if rep.Queued || rep.Error == "" {
		t.Fatalf("told %+v", rep)
	}
	<-stopped
}

// A notification that comes while the last hook events go out is waited for too: the next connection replays right after.
func TestWaitCountsANoticeThatCameLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sending := make(chan struct{})
		o := Observer{sending: sending}
		waited := make(chan struct{})
		go func() { o.Wait(time.Minute); close(waited) }()
		synctest.Wait()
		o.noticeStarted()
		close(sending)
		synctest.Wait()
		select {
		case <-waited:
			t.Fatal("Wait did not count the notification")
		default:
		}
		o.noticeEnded()
		<-waited
	})
}

// A manager that does not know the tries a node makes for its command would ask its database about them, which may be
// what the notification reports on. So the very first one goes without an id.
func TestOnlyTheVeryFirstTryGoesWithoutAnID(t *testing.T) {
	try := func(i int) context.Context { return context.WithValue(t.Context(), liveKey{}, i) }
	for name, tc := range map[string]struct {
		ctx   context.Context
		id    string
		knows bool
		sent  string
		live  bool
	}{
		"the first, a manager that knows": {try(0), "n1", true, "n1", true},
		"the next, a manager that knows":  {try(1), "n1", true, "n1", true},
		"a replay, a manager that knows":  {t.Context(), "n1", true, "n1", false},
		"the first, an older manager":     {try(0), "n1", false, "", false},
		"the next, an older manager":      {try(1), "n1", false, "n1", false},
		"a replay, an older manager":      {t.Context(), "n1", false, "n1", false},
		"a node that keeps nothing":       {t.Context(), "", true, "", false},
	} {
		var o Observer
		o.FirstTry().Store(tc.knows)
		if sent, live := o.Try(tc.ctx, tc.id); sent != tc.sent || live != tc.live {
			t.Errorf("%s: %q %t, want %q %t", name, sent, live, tc.sent, tc.live)
		}
	}
}

// While a kept notification's own call is on its way, a retry round leaves it alone. Once that call delivered it, so
// does a round that read the spool before.
func TestReplayLeavesANotificationToItsOwnCall(t *testing.T) {
	sp := OpenSpool(filepath.Join(t.TempDir(), SpoolFile))
	sent := 0
	r := &Replay{logf: t.Logf, ownPane: func(p string) string { return p }, notifyCall: func(context.Context, nodeclient.Request, string) (nodeclient.NotifyReply, error) {
		sent++
		return nodeclient.NotifyReply{Sent: true}, nil
	}}
	answer := make(chan struct{})
	link := &runLink{start: time.Now(), run: noticeRun{lost: 0, resumed: never, ended: never}, done: make(chan struct{})}
	var o Observer
	rep := o.Notify(t.Context(), link, sp, nodeclient.Request{Input: json.RawMessage(`{"title":"t"}`)},
		&Replay{notifyCall: func(context.Context, nodeclient.Request, string) (nodeclient.NotifyReply, error) {
			<-answer
			return nodeclient.NotifyReply{Sent: true}, nil
		}})
	kept := sp.Load()
	if !rep.Queued || len(kept) != 1 {
		t.Fatalf("%+v, %d kept", rep, len(kept))
	}
	if again := r.RetryNotificationsOnce(t.Context(), sp); !again || sent != 0 {
		t.Fatalf("on its way: again %t, sent %d", again, sent)
	}
	close(answer)
	o.Wait(time.Minute)
	if got := r.ReplayNotify(t.Context(), sp, kept[0]); got != notifyDropped || sent != 0 || len(sp.Load()) != 0 {
		t.Fatalf("delivered: %d, sent %d, %d kept", got, sent, len(sp.Load()))
	}
}

func TestKeptWorkerNoticeAfterRestart(t *testing.T) {
	for stopped, want := range map[string]int{"todo:leader": 0, "todo:other": 1} {
		t.Run(stopped, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), SpoolFile)
			var before, after stoploss.NodeState
			before.Reset()
			after.Reset()
			after.ObserveManagerSync(true)
			pane := func(string) string { return "worker" }
			todo := func(string) string { return "mine" }
			link := &runLink{start: time.Now(), run: noticeRun{lost: 0, resumed: never}, done: make(chan struct{})}
			close(link.done)
			first := (&Replay{notifyCall: func(context.Context, nodeclient.Request, string) (nodeclient.NotifyReply, error) {
				return nodeclient.NotifyReply{}, errors.New("disconnected")
			}}).WithStopLoss(&before, func(string) (string, string, string, string) {
				return "todo:leader", "", "", ""
			}, pane, todo)
			var o Observer
			req := nodeclient.Request{Kind: "notify", Pane: "worker-pane", Input: json.RawMessage(`{"title":"Build done"}`)}
			if reply := o.Notify(t.Context(), link, OpenSpool(path), req, first); !reply.Queued {
				t.Fatalf("notification was not kept: %+v", reply)
			}
			o.Wait(time.Second)

			// State load restores the worker's own task but loses the shared workspace task.
			after.ApplyStateLoad(&proto.StopLossSnapshot{Revision: 1, MachineID: "box", Directives: []proto.StopLossDirective{
				{ID: "sl-1", Scope: proto.StopLossScopeWorkflow, Target: stopped, Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 1},
			}})
			sent := 0
			restarted := (&Replay{logf: t.Logf, ownPane: func(p string) string { return p }, notifyCall: func(context.Context, nodeclient.Request, string) (nodeclient.NotifyReply, error) {
				sent++
				return nodeclient.NotifyReply{Sent: true}, nil
			}}).WithStopLoss(&after, func(string) (string, string, string, string) {
				return "", "", "", ""
			}, func(string) string { return "" }, todo)
			sp := OpenSpool(path)
			if len(sp.Load()) != 1 {
				t.Fatal("expected one entry on disk")
			}
			if again := restarted.RetryNotificationsOnce(t.Context(), sp); again || sent != want || len(sp.Load()) != 0 {
				t.Fatalf("replayed %d times, want %d and an empty spool; retry=%t", sent, want, again)
			}
		})
	}
}
