package delegation

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var errUnread = errors.New("cannot be read")

// world is every collaborator of the boundary: a main conversation and a conversation "lead" in space "plain" on machine
// home, and an Agent "worker" of lead's on box. asked is what the boundary asked, in order.
type world struct {
	main     string
	rows     map[string]proto.Session // machine/id
	guest    string
	guestErr error
	outward  string
	justMe   string
	space    string
	unknown  bool
	noted    map[string]string
	notedErr error
	descends bool
	tasksErr error
	tasks    map[string]string // machine/id: the space its open task belongs to
	asked    []string
}

func newWorld() *world {
	return &world{main: "main", space: "plain", descends: true, rows: map[string]proto.Session{
		"home/main":  {SessionID: "main", Assistant: true},
		"home/lead":  {SessionID: "lead", Assistant: true, Space: "plain"},
		"box/worker": {SessionID: "worker", Cwd: "/code/app"},
	}}
}

func (w *world) ask(what string) { w.asked = append(w.asked, what) }

func (w *world) Manager() string { return "mgr" }
func (w *world) Canonical(machine string) string {
	return map[string]string{"home": "home", "home-alias": "home", "box": "box", "elsewhere": "elsewhere"}[machine]
}
func (w *world) Homes(context.Context) (main, mainMachine, assistant string) {
	w.ask("settings")
	return w.main, "home", "home"
}
func (w *world) HostOf(_ context.Context, id string) string { w.ask("host " + id); return "home" }
func (w *world) Session(_ context.Context, machine, id string) (proto.Session, bool) {
	w.ask("row " + id)
	row, ok := w.rows[machine+"/"+id]
	return row, ok
}
func (w *world) Guest(_ context.Context, _, id string) (bool, error) {
	w.ask("guest " + id)
	return w.guest == id, w.guestErr
}
func (w *world) WritesOutward(_ context.Context, _, id string) bool {
	w.ask("outward " + id)
	return w.outward == id
}
func (w *world) JustMe(_, id string) bool { w.ask("just me " + id); return w.justMe == id }
func (w *world) SelfSpace(_ context.Context, id string) (string, bool) {
	w.ask("space " + id)
	return w.space, !w.unknown
}
func (w *world) Policy(_ context.Context, space string) sceneuse.TrackPolicy {
	w.ask("policy " + space)
	return policy(space)
}
func (w *world) Noted(_ context.Context, ids []string) (map[string]string, error) {
	w.ask("noted")
	return w.noted, w.notedErr
}
func (w *world) Descends(_ context.Context, ancestor, _, id string) bool {
	w.ask("descends " + id)
	return w.descends && ancestor == "lead" && id == "worker"
}
func (w *world) Readable(context.Context) error { w.ask("tasks"); return w.tasksErr }
func (w *world) OpenTaskRestricted(_ context.Context, _, machine, id string, toMain bool) bool {
	w.ask("task " + id)
	return policy(w.tasks[machine+"/"+id]).BlocksTaskTransfer(toMain)
}

// policy is a space's by its name: "confirm", "redact" and "restricted" (kept from the main conversation) turn one switch
// on each; every other space is open.
func policy(space string) sceneuse.TrackPolicy {
	tables := sceneuse.NewTables(
		map[string]sceneuse.Scene{"confirm": sceneuse.SceneHandOff, "redact": sceneuse.SceneLockScreen, "restricted": sceneuse.SceneElsewhere},
		map[string]sceneuse.UsageRule{"confirm": sceneuse.UsageConfirm, "redact": sceneuse.UsageRedact, "restricted": sceneuse.UsageMinimal}, "*")
	return tables.PolicyOf(sceneuse.InfoUse{Known: true, Rules: []assistantwire.TrackUsageRule{{Scene: space, Category: "*", Rule: space}}})
}

func (w *world) boundary() *Boundary { return New(w, w, w, w, w) }

func (w *world) up(ctx context.Context) bool {
	return w.boundary().Inside(ctx, "", "lead", "home", "main", false, reportTool)
}

func (w *world) down(ctx context.Context) bool {
	return w.boundary().Inside(ctx, "home", "lead", "box", "worker", false, "agent_send")
}

// change is one difference from the world where both ways are open, and which of them stays open with it.
type change struct {
	name     string
	do       func(*world)
	up, down bool
}

func TestWhatClosesEachWay(t *testing.T) {
	row := func(key string, edit func(*proto.Session)) func(*world) {
		return func(w *world) { r := w.rows[key]; edit(&r); w.rows[key] = r }
	}
	noted := func(id, space string) func(*world) {
		return func(w *world) { w.noted = map[string]string{id: space} }
	}
	// callerIn is a caller everything agrees is in space, so only what the space allows is left to decide.
	callerIn := func(space string) func(*world) {
		return func(w *world) { w.space = space; row("home/lead", func(r *proto.Session) { r.Space = space })(w) }
	}
	for _, c := range []change{
		{"nothing", func(*world) {}, true, true},

		{"the caller is a guest", func(w *world) { w.guest = "lead" }, false, false},
		{"the caller writes to other people", func(w *world) { w.outward = "lead" }, false, false},
		{"the caller is in a Just me turn", func(w *world) { w.justMe = "lead" }, false, false},
		{"the main conversation is a guest", func(w *world) { w.guest = "main" }, false, true},
		{"the Agent is a guest", func(w *world) { w.guest = "worker" }, true, false},
		{"the main conversation is in a Just me turn", func(w *world) { w.justMe = "main" }, false, true},
		{"the Agent is in a Just me turn", func(w *world) { w.justMe = "worker" }, true, false},
		{"the main conversation writes to other people", func(w *world) { w.outward = "main" }, false, true},

		{"another conversation is the main one", func(w *world) { w.main = "other" }, false, true},
		{"the main conversation is not listed", func(w *world) { delete(w.rows, "home/main") }, false, true},
		{"the main conversation is deleted", row("home/main", func(r *proto.Session) { r.SetDeleted(true) }), false, true},
		{"the main conversation is hidden", row("home/main", func(r *proto.Session) { r.SetHiddenByDirectory(true) }), false, true},
		{"the main conversation is another manager's", row("home/main", func(r *proto.Session) { r.Manager = "other" }), false, true},
		{"the main conversation runs in a space", row("home/main", func(r *proto.Session) { r.Space = "plain" }), false, true},
		{"the caller is not listed", func(w *world) { delete(w.rows, "home/lead") }, false, true},
		{"the caller is an Agent", row("home/lead", func(r *proto.Session) { r.Assistant = false }), false, true},
		{"the caller is seen in another space", row("home/lead", func(r *proto.Session) { r.Space = "other" }), false, true},
		{"the caller's space is not known", func(w *world) { w.unknown = true }, false, true},
		{"the caller is in the main space", callerIn(""), false, true},
		{"the caller is in another open space", callerIn("other"), true, true},
		{"the caller's space confirms", callerIn("confirm"), false, true},
		{"the caller's space redacts", callerIn("redact"), false, true},
		{"the caller's space is kept from the main conversation", callerIn("restricted"), false, true},
		{"the main conversation is noted in a space", noted("main", "plain"), false, true},
		{"the caller is noted in another space", noted("lead", "other"), false, true},
		{"the caller is noted in its own space", noted("lead", "plain"), true, true},

		{"the Agent is not the caller's", func(w *world) { w.descends = false }, true, false},
		{"the Agent is not listed", func(w *world) { delete(w.rows, "box/worker") }, true, true},
		{"the Agent is another manager's", row("box/worker", func(r *proto.Session) { r.Manager = "other" }), true, false},
		{"the Agent's space confirms", row("box/worker", func(r *proto.Session) { r.Space = "confirm" }), true, false},
		{"the Agent's space redacts", row("box/worker", func(r *proto.Session) { r.Space = "redact" }), true, false},
		{"the Agent's space is only kept from the main conversation", row("box/worker", func(r *proto.Session) { r.Space = "restricted" }), true, true},
		{"the Agent is noted in a space that confirms", noted("worker", "confirm"), true, false},

		{"the Agent's task belongs to a space that confirms", func(w *world) { w.tasks = map[string]string{"box/worker": "confirm"} }, true, false},
		{"the Agent's task is only kept from the main conversation", func(w *world) { w.tasks = map[string]string{"box/worker": "restricted"} }, true, true},
		{"the caller's task is kept from the main conversation", func(w *world) { w.tasks = map[string]string{"home/lead": "restricted"} }, false, true},
		{"the main conversation's task is kept from it", func(w *world) { w.tasks = map[string]string{"home/main": "restricted"} }, false, true},

		// What cannot be read closes both ways, but the to-dos do not hold back a hand-off to one's own descendant.
		{"the guest book cannot be read", func(w *world) { w.guestErr = errUnread }, false, false},
		{"the recorded spaces cannot be read", func(w *world) { w.notedErr = errUnread }, false, false},
		{"the to-dos cannot be read", func(w *world) { w.tasksErr = errUnread }, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld()
			c.do(w)
			if got := w.up(t.Context()); got != c.up {
				t.Errorf("a report to the main conversation stays inside = %v, want %v", got, c.up)
			}
			if got := w.down(t.Context()); got != c.down {
				t.Errorf("a hand-off to the Agent stays inside = %v, want %v", got, c.down)
			}
		})
	}
	outward := requestrole.WithOutward(t.Context())
	if w := newWorld(); w.up(outward) || w.down(outward) || len(w.asked) != 0 {
		t.Errorf("an outward reader's call has no custody boundary, and nothing is asked about it: %v", w.asked)
	}
}

// Only conversation_send may go up, and only to the main conversation where it runs.
func TestOnlyAReportGoesUp(t *testing.T) {
	w := newWorld()
	w.descends = false
	b := w.boundary()
	for _, tool := range []string{"agent_send", "a2a_send", "conversation_rename", "conversation_archive", "message_send", "page", ""} {
		if b.Inside(t.Context(), "", "lead", "home", "main", false, tool) {
			t.Errorf("%q went up to the main conversation", tool)
		}
	}
	for _, to := range [][2]string{{"box", "main"}, {"elsewhere", "main"}, {"gone", "main"}, {"", "main"}, {"home", "other"}, {"home", ""}} {
		if b.Inside(t.Context(), "", "lead", to[0], to[1], false, reportTool) {
			t.Errorf("a report went to %v", to)
		}
	}
	if b.Inside(t.Context(), "", "", "home", "main", false, reportTool) {
		t.Error("a call from no conversation reported to the main one")
	}
	if !b.Inside(t.Context(), "elsewhere", "lead", "home-alias", "main", false, reportTool) {
		t.Error("a report is judged by where the caller is hosted and the main conversation is reached, not by the call's own machine")
	}
}

// A descendant being started has no row, record or task to ask about: only the caller counts.
func TestANewDescendantIsJudgedByItsCaller(t *testing.T) {
	w := newWorld()
	if !w.boundary().Inside(t.Context(), "home", "lead", "box", "", true, "a2a_send") {
		t.Fatal("a new descendant left the boundary")
	}
	if want := []string{"settings", "outward lead", "just me lead", "guest lead"}; !slices.Equal(w.asked, want) {
		t.Errorf("asked %v, want %v", w.asked, want)
	}
	if !w.boundary().Inside(t.Context(), "home", "lead", "home", "main", true, reportTool) {
		t.Error("a conversation being started is not a report, whatever it is called")
	}
}

// Some of the facts are read from the store or wait for a computer, so each is asked in this order, and no further once
// one of them settles it.
func TestFactsAreAskedInOrder(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*world, context.Context) bool
		want []string
	}{
		{"up", (*world).up, []string{"settings", "host lead", "outward lead", "just me lead", "guest lead", "guest main", "just me main",
			"row main", "outward main", "space lead", "policy plain", "row lead", "noted", "tasks", "task lead", "task main"}},
		{"down", (*world).down, []string{"settings", "outward lead", "just me lead", "guest lead", "descends worker", "guest worker",
			"just me worker", "row worker", "policy ", "noted", "policy ", "tasks", "task worker"}},
	} {
		w := newWorld()
		if !tc.run(w, t.Context()) || !slices.Equal(w.asked, tc.want) {
			t.Errorf("%s: asked %q, want %q", tc.name, w.asked, tc.want)
		}
	}
	w := newWorld()
	w.outward = "lead"
	if w.down(t.Context()) || !slices.Equal(w.asked, []string{"settings", "outward lead"}) {
		t.Errorf("asked on after a refusal: %v", w.asked)
	}
}
