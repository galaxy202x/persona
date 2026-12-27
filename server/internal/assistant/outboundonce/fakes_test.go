package outboundonce

import (
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/privacy"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

var errUnread = errors.New("cannot be read")

// world is every collaborator of the gate. By default the main conversation "main" and the conversation "lead" of space
// "plain" run on machine home, the Agents "worker" on box and "hub-worker" on another manager's hub; words carry legal_id,
// custody covers nothing, and the owner allows every card. asked is what the gate asked, in order.
type world struct {
	main       string
	supervises map[string]bool
	rows       map[string]proto.Session // machine/id
	guest      string
	guestErr   error
	outward    string
	justMe     string
	spaces     map[string]string // of conversations; one that is missing is not known
	noted      map[string]string
	notedErr   error
	carries    []string
	timedOut   bool
	unread     bool // the words' categories are not known
	inCustody  bool
	tasksErr   error
	tasks      map[string]Task
	open       map[string]string // machine/id: the space its open task belongs to
	follower   map[string]string // machine/id: who follows it up
	asked      []string

	cards  []proto.Interaction
	answer func(proto.Interaction) (proto.Resolution, error)
	logged string
}

func newWorld() *world {
	yes := true
	return &world{main: "main", supervises: map[string]bool{"main": true}, spaces: map[string]string{"main": "", "lead": "plain"},
		carries: []string{"legal_id"},
		rows: map[string]proto.Session{
			"home/main":             {SessionID: "main", Assistant: true, Cwd: "/home/me/.persona/assistant"},
			"home/lead":             {SessionID: "lead", Assistant: true, Space: "plain"},
			"box/worker":            {SessionID: "worker", Title: "app", Cwd: "/code/app", StartedByPersona: true},
			"member-hub/hub-worker": {SessionID: "hub-worker"},
		},
		tasks:  map[string]Task{"mine": NewTask(false, true, "main", nil, nil), "theirs": NewTask(false, false, "lead", nil, nil)},
		answer: func(proto.Interaction) (proto.Resolution, error) { return proto.Resolution{Allow: &yes}, nil },
	}
}

func (w *world) gate() *Gate { return New(w, w, w, w, w, w, tables) }

func (w *world) edit(key string, change func(*proto.Session)) {
	row := w.rows[key]
	change(&row)
	w.rows[key] = row
}

func (w *world) ask(what string, args ...any) { w.asked = append(w.asked, fmt.Sprintf(what, args...)) }

func (w *world) Manager() string { return "mgr" }
func (w *world) Canonical(machine string) string {
	if machine == "box-alias" {
		return "box"
	}
	return machine
}
func (w *world) Homes(context.Context) (main, mainMachine, assistant string) {
	return w.main, "home", "home"
}
func (w *world) HostOf(context.Context, string) string { return "home" }
func (w *world) Session(_ context.Context, machine, id string) (proto.Session, bool) {
	w.ask("row %s", id)
	row, ok := w.rows[machine+"/"+id]
	return row, ok
}
func (w *world) Supervises(_ context.Context, id string) bool { return w.supervises[id] }
func (w *world) Device(_ context.Context, machine string) (assistantwire.Device, bool) {
	for _, d := range w.Computers(context.Background()) {
		if d.ID == machine {
			return d, true
		}
	}
	return assistantwire.Device{}, false
}
func (w *world) DeviceNamed(ctx context.Context, name string) (assistantwire.Device, bool) {
	return w.Device(ctx, name)
}
func (w *world) Computers(context.Context) []assistantwire.Device {
	return []assistantwire.Device{{ID: "home", Name: "Home", Home: "/home/me"}, {ID: "box", Name: "Box", Home: "/home/box"}, {ID: "member-hub", Kind: "hub"}}
}

func (w *world) Guest(_ context.Context, _, id string) (bool, error) {
	w.ask("guest %s", id)
	return w.guest == id, w.guestErr
}
func (w *world) WritesOutward(_ context.Context, _, id string) bool {
	w.ask("outward %s", id)
	return w.outward == id
}
func (w *world) JustMe(_, id string) bool { return w.justMe == id }

func (w *world) SelfSpace(_ context.Context, id string) (string, bool) {
	space, known := w.spaces[id]
	return space, known
}
func (w *world) Policy(_ context.Context, space string) sceneuse.TrackPolicy { return policy(space) }
func (w *world) Noted(_ context.Context, ids []string) (map[string]string, error) {
	w.ask("noted %v", ids)
	return w.noted, w.notedErr
}
func (w *world) SessionRestricted(_ context.Context, _, id string, toMain bool) bool {
	w.ask("session %s", id)
	return policy(w.spaces[id]).BlocksTaskTransfer(toMain)
}
func (w *world) At(_ context.Context, _ assistantwire.Device, dir string) string {
	return map[string]string{"/spaces/plain": "plain", "/spaces/restricted": "restricted", "/home/box/health": "confirm"}[dir]
}
func (w *world) Floor(_ context.Context, space string) ([]string, bool) {
	return map[string][]string{"confirm": {"health"}}[space], space != "unregistered"
}
func (w *world) Rules(context.Context, string) []assistantwire.TrackUsageRule { return nil }
func (w *world) Exit(_ context.Context, words, _, space string) (sceneuse.InfoUse, privacy.Tag) {
	w.ask("model")
	info := sceneuse.InfoUse{Categories: w.carries, Known: !w.unread && space != "unregistered", SourceTrack: space}
	if w.timedOut {
		info.Categories = nil
		return info, privacy.TagTimedOut()
	}
	return info, privacy.TagTagged()
}

func (w *world) Readable(context.Context) error { w.ask("tasks"); return w.tasksErr }
func (w *world) OpenTaskRestricted(_ context.Context, _, machine, id string, toMain bool) bool {
	w.ask("open task %s/%s", machine, id)
	return policy(w.open[machine+"/"+id]).BlocksTaskTransfer(toMain)
}
func (w *world) Follows(conversation, machine, id string) (bool, bool) {
	who, open := w.follower[machine+"/"+id]
	return open && who == conversation, open
}
func (w *world) Task(_ context.Context, _, _, id string) (Task, bool, error) {
	w.ask("task %s", id)
	t, found := w.tasks[id]
	return t, found, w.tasksErr
}
func (w *world) TaskRestricted(_ context.Context, _, id string) (bool, error) {
	return w.tasks[id].restricted, w.tasksErr
}
func (w *world) Inside(_ context.Context, _, _, _, _ string, _ bool, _ string) bool {
	w.ask("custody")
	return w.inCustody
}

func (w *world) Lang(context.Context) i18n.Lang { return i18n.En }
func (w *world) NewCardID() string              { return "ix_test" }
func (w *world) Ask(_ context.Context, card proto.Interaction) (proto.Resolution, error) {
	w.cards = append(w.cards, card)
	return w.answer(card)
}
func (w *world) Logf(format string, args ...any) { w.logged = fmt.Sprintf(format, args...) }

var tables = sceneuse.NewTables(
	map[string]sceneuse.Scene{"confirm": sceneuse.SceneHandOff, "redact": sceneuse.SceneLockScreen, "restricted": sceneuse.SceneElsewhere},
	map[string]sceneuse.UsageRule{"confirm": sceneuse.UsageConfirm, "redact": sceneuse.UsageRedact, "restricted": sceneuse.UsageMinimal}, "*")

// policy is a space's by its name: "confirm", "redact" and "restricted" (kept from the main conversation) turn one switch
// on each; every other space is open.
func policy(space string) sceneuse.TrackPolicy {
	return tables.PolicyOf(sceneuse.InfoUse{Known: true, Rules: []assistantwire.TrackUsageRule{{Scene: space, Category: "*", Rule: space}}})
}
