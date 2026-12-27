package outboundonce

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/proto"
)

// goes confirms words from self by tool and says whether they went without a card.
func (w *world) goes(ctx context.Context, machine, self, targetMachine, targetSession, tool, args string) bool {
	allowed, _, err := w.gate().ConfirmTo(ctx, machine, self, targetMachine, targetSession, false, tool, "Passport TEST-0001", "summary", json.RawMessage(args))
	return allowed && err == nil && len(w.cards) == 0
}

func (w *world) writes(ctx context.Context) bool {
	return w.goes(ctx, "home", "main", "", "", "task_update", `{"id":"mine","notes":"ok"}`)
}
func (w *world) starts(ctx context.Context) bool {
	return w.goes(ctx, "home", "main", "box", "", "agent_start", "")
}
func (w *world) sends(ctx context.Context) bool {
	return w.gate().WorkspaceSend(ctx, "home", "main", "box", "worker")
}
func (w *world) plans(ctx context.Context) bool {
	confirm, _, _, _ := w.gate().Plan(ctx, "home", "main", "words", []PlanTarget{NewPlanTarget("box", "", false, "/code/app", "", "")})
	return !confirm
}

// What closes the owner's own workspace: a write to a to-do of one's own, an Agent started on one's own computer, an
// agent_send to one's own Agent and a task plan, each going without a card until one thing is different.
func TestWhatKeepsTheOwnersWorkspaceOpen(t *testing.T) {
	type open struct{ write, start, send, plan bool }
	all, none := open{true, true, true, true}, open{}
	row := func(key string, change func(*proto.Session)) func(*world) {
		return func(w *world) { w.edit(key, change) }
	}
	callerIn := func(space string) func(*world) {
		return func(w *world) {
			w.spaces["main"] = space
			w.edit("home/main", func(r *proto.Session) { r.Space = space })
		}
	}
	for _, c := range []struct {
		name string
		do   func(*world)
		want open
	}{
		{"nothing", func(*world) {}, all},
		{"the caller is in an open space", callerIn("plain"), open{write: true, start: true, plan: true}},
		{"the caller's space confirms", callerIn("confirm"), none},
		{"the caller's space redacts", callerIn("redact"), none},
		{"the caller's space is kept from the main conversation", callerIn("restricted"), none},

		{"the caller is a guest", func(w *world) { w.guest = "main" }, none},
		{"the caller writes to other people", func(w *world) { w.outward = "main" }, none},
		{"the caller is in a Just me turn", func(w *world) { w.justMe = "main" }, none},
		{"the caller is not listed", func(w *world) { delete(w.rows, "home/main") }, none},
		{"the caller is deleted", row("home/main", func(r *proto.Session) { r.SetDeleted(true) }), none},
		{"the caller is hidden", row("home/main", func(r *proto.Session) { r.SetHiddenByDirectory(true) }), none},
		{"the caller is an Agent", row("home/main", func(r *proto.Session) { r.Assistant = false }), none},
		{"the caller is another manager's", row("home/main", func(r *proto.Session) { r.Manager = "other" }), none},
		{"the caller is seen in another space", row("home/main", func(r *proto.Session) { r.Space = "plain" }), none},
		{"the caller is noted in a space that confirms", func(w *world) { w.noted = map[string]string{"main": "confirm"} }, none},
		{"the caller is noted in a space kept from the main conversation", func(w *world) { w.noted = map[string]string{"main": "restricted"} }, open{send: true}},
		{"the caller does not supervise", func(w *world) { w.supervises = nil }, open{write: true, start: true, plan: true}},

		{"the Agent is a guest", func(w *world) { w.guest = "worker" }, open{write: true, start: true, plan: true}},
		{"the Agent is in a Just me turn", func(w *world) { w.justMe = "worker" }, open{write: true, start: true, plan: true}},
		{"the Agent is not listed", func(w *world) { delete(w.rows, "box/worker") }, open{write: true, start: true, plan: true}},
		{"the Agent is a conversation", row("box/worker", func(r *proto.Session) { r.Assistant = true }), open{write: true, start: true, plan: true}},
		{"the Agent is another manager's", row("box/worker", func(r *proto.Session) { r.Manager = "other" }), open{write: true, start: true, plan: true}},
		{"the Agent is a runtime's the owner started", row("box/worker", func(r *proto.Session) { r.SourceKind, r.StartedByPersona = proto.SourceRuntime, false }), open{write: true, start: true, plan: true}},
		{"the Agent is a runtime's Persona started", row("box/worker", func(r *proto.Session) { r.SourceKind = proto.SourceRuntime }), all},
		{"the Agent is a desktop chat of the owner's", row("box/worker", func(r *proto.Session) { r.SourceKind, r.StartedByPersona = proto.SourceClaudeDesktop, false }), open{write: true, start: true, plan: true}},
		{"the Agent works in a space", row("box/worker", func(r *proto.Session) { r.Space = "plain" }), open{write: true, start: true, plan: true}},
		{"the Agent is noted in a space that redacts", func(w *world) { w.noted = map[string]string{"worker": "redact"} }, open{write: true, start: true, plan: true}},
		{"the Agent's task belongs to a space that confirms", func(w *world) { w.open = map[string]string{"box/worker": "confirm"} }, open{write: true, start: true, plan: true}},

		{"the guest book cannot be read", func(w *world) { w.guestErr = errUnread }, none},
		{"the recorded spaces cannot be read", func(w *world) { w.notedErr = errUnread }, none},
		{"the to-dos cannot be read", func(w *world) { w.tasksErr = errUnread }, open{start: true, plan: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := [4]bool{}
			for i, run := range []func(*world, context.Context) bool{(*world).writes, (*world).starts, (*world).sends, (*world).plans} {
				w := newWorld()
				c.do(w)
				got[i] = run(w, t.Context())
			}
			if got := (open{got[0], got[1], got[2], got[3]}); got != c.want {
				t.Errorf("open for %+v, want %+v", got, c.want)
			}
		})
	}
	outward := requestrole.WithOutward(t.Context())
	if newWorld().writes(outward) || newWorld().starts(outward) || newWorld().sends(outward) || newWorld().plans(outward) {
		t.Error("an outward reader's call used the owner's workspace")
	}
	for _, machine := range []string{"rogue-box", "box"} {
		w := newWorld()
		if w.gate().WorkspaceSend(t.Context(), machine, "main", "box", "worker") || w.goes(t.Context(), machine, "main", "", "", "task_update", `{"id":"mine"}`) {
			t.Errorf("a call said to come from %s passed for the main conversation's", machine)
		}
	}
	if w := newWorld(); !w.gate().WorkspaceSend(t.Context(), "", "main", "box-alias", "worker") {
		t.Error("a call that names no machine, to an Agent by another name of its computer, was refused")
	}
	w := newWorld()
	w.open = map[string]string{"box-alias/worker": "confirm"}
	if w.gate().WorkspaceSend(t.Context(), "home", "main", "box-alias", "worker") {
		t.Error("a task kept under the computer's other name was not looked at")
	}
	for _, to := range [][2]string{{"", "worker"}, {"box", ""}, {"member-hub", "hub-worker"}, {"gone", "worker"}} {
		if newWorld().gate().WorkspaceSend(t.Context(), "home", "main", to[0], to[1]) {
			t.Errorf("a send to %v stayed in the workspace", to)
		}
	}
}

func TestWhereEachToolMayGo(t *testing.T) {
	for _, tc := range []struct {
		name, self, machine, session, tool, args string
		inside                                   bool
	}{
		{"its own to-do", "main", "", "", "task_update", `{"id":"mine","notes":"ok"}`, true},
		{"its own to-do, on its own machine", "main", "home", "", "task_update", `{"id":"mine"}`, true},
		{"another's to-do", "main", "", "", "task_update", `{"id":"theirs","notes":"ok"}`, false},
		{"a to-do that is not there", "main", "", "", "task_update", `{"id":"gone"}`, false},
		{"no to-do", "main", "", "", "task_update", `{}`, false},
		{"its own to-do on another machine", "main", "box", "", "task_update", `{"id":"mine"}`, false},
		{"its own to-do, handed to another", "main", "", "", "todo_update", `{"id":"mine","direction_id":"lead"}`, false},
		{"a new to-do", "main", "", "", "task_create", `{"title":"x"}`, true},
		{"a new to-do from a space", "lead", "", "", "task_create", `{"title":"x"}`, true},
		{"a new to-do from a Lark topic", "main", "", "", "todo_create", `{"title":"x","topic_message_id":"om_1"}`, false},
		{"an Agent here", "main", "home", "", "agent_start", "", true},
		{"an Agent on another computer", "main", "box", "", "agent_start", "", true},
		{"an Agent from a space", "lead", "box", "", "agent_start", "", true},
		{"an Agent on another manager's hub", "main", "member-hub", "", "agent_start", "", false},
		{"an Agent on a computer that is not there", "main", "gone", "", "agent_start", "", false},
		{"an Agent nowhere yet", "main", "", "", "agent_start", "", false},
		{"its own Agent by A2A", "main", "box", "worker", "a2a_send", "", true},
		{"an Agent of the workspace, by a conversation that supervises none", "lead", "box", "worker", "a2a_send", "", false},
		{"its own Agent by agent_send", "main", "box", "worker", "agent_send", "", false}, // WorkspaceSend is asked first
		{"a page", "main", "", "", "web_publish", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld()
			if got := w.goes(t.Context(), "home", tc.self, tc.machine, tc.session, tc.tool, tc.args); got != tc.inside || slices.Contains(w.asked, "model") == tc.inside {
				t.Errorf("goes without a card = %v, want %v (asked %v)", got, tc.inside, w.asked)
			}
			w = newWorld()
			w.inCustody = true
			if !w.goes(t.Context(), "home", tc.self, tc.machine, tc.session, tc.tool, tc.args) {
				t.Error("what custody covers raised a card")
			}
		})
	}
}

// A to-do is written without asking only when nothing on it is kept, foreign or out of the owner's reach.
func TestWhoseTaskMayBeWritten(t *testing.T) {
	for name, tc := range map[string]struct {
		task Task
		want bool
	}{
		"its own":                                   {NewTask(false, true, "main", []string{"", "main"}, nil), true},
		"its own, with a worker":                    {NewTask(false, true, "main", nil, [][2]string{{"box", "worker"}, {"box", ""}}), true},
		"its own, with an unlisted worker":          {NewTask(false, true, "main", nil, [][2]string{{"box", "gone"}}), true},
		"another's":                                 {NewTask(false, false, "main", nil, nil), false},
		"kept in its space":                         {NewTask(true, true, "main", nil, nil), false},
		"of a direction in a restricted space":      {NewTask(false, true, "main", []string{"kept", ""}, nil), false},
		"of a noted conversation":                   {NewTask(false, true, "main", []string{"", "noted"}, nil), false},
		"with a worker in a restricted space":       {NewTask(false, true, "main", nil, [][2]string{{"box", "kept"}}), false},
		"with a worker noted in a restricted space": {NewTask(false, true, "main", nil, [][2]string{{"box", "noted"}}), false},
		"with a worker seen in a restricted space":  {NewTask(false, true, "main", nil, [][2]string{{"box", "seen"}}), false},
		"with another manager's worker":             {NewTask(false, true, "main", nil, [][2]string{{"box", "foreign"}}), false},
		"with a worker on another manager's hub":    {NewTask(false, true, "main", nil, [][2]string{{"member-hub", "hub-worker"}}), false},
		"with a worker on a computer not there":     {NewTask(false, true, "main", nil, [][2]string{{"gone", "worker"}}), false},
		"with a worker on no computer":              {NewTask(false, true, "main", nil, [][2]string{{"", "worker"}}), false},
		"from another manager's conversation":       {NewTask(false, true, "foreign", nil, nil), false},
		"from a conversation no longer listed":      {NewTask(false, true, "old", nil, nil), true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld()
			w.tasks["mine"] = tc.task
			w.spaces["kept"], w.noted = "restricted", map[string]string{"noted": "restricted"}
			w.rows["box/seen"] = proto.Session{SessionID: "seen", Space: "restricted"}
			w.rows["box/foreign"] = proto.Session{SessionID: "foreign", Manager: "other"}
			w.rows["home/foreign"] = proto.Session{SessionID: "foreign", Assistant: true, Manager: "other"}
			if got := w.writes(t.Context()); got != tc.want {
				t.Errorf("written without asking = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOwnFollowUp(t *testing.T) {
	for name, tc := range map[string]struct {
		follower map[string]string
		target   string
		want     bool
	}{
		"no open task":                          {nil, "box", false},
		"its own":                               {map[string]string{"box/worker": "main"}, "box", true},
		"another's":                             {map[string]string{"box/worker": "lead"}, "box", false},
		"nobody's":                              {map[string]string{"box/worker": ""}, "box", false},
		"its own, by another name":              {map[string]string{"box/worker": "main"}, "box-alias", true},
		"its own, kept under the other name":    {map[string]string{"box-alias/worker": "main"}, "box-alias", true},
		"another's, whatever the other name is": {map[string]string{"box/worker": "lead", "box-alias/worker": "main"}, "box-alias", false},
	} {
		w := newWorld()
		w.follower = tc.follower
		if got := w.gate().OwnFollowUp(t.Context(), "home", "main", tc.target, "worker"); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	w := newWorld()
	w.follower = map[string]string{"box/worker": "main"}
	w.edit("box/worker", func(r *proto.Session) { r.SourceKind, r.StartedByPersona = proto.SourceClaudeDesktop, false })
	if !w.gate().OwnFollowUp(t.Context(), "home", "main", "box", "worker") {
		t.Error("a desktop chat already on the caller's task is followed up like any Agent")
	}
	w.guest = "main"
	if w.gate().OwnFollowUp(t.Context(), "home", "main", "box", "worker") {
		t.Error("a guest followed up an Agent")
	}
}

func TestSpacesWorkMayBeHandedTo(t *testing.T) {
	for _, tc := range []struct {
		from, to string
		want     bool
	}{
		{"", "", true}, {"plain", "", true}, {"plain", "plain", true},
		{"restricted", "", false}, {"restricted", "restricted", false}, {"plain", "other", false}, {"", "plain", false},
		{"", "confirm", false}, {"confirm", "confirm", false}, {"redact", "redact", false}, {"confirm", "", true},
	} {
		if got := newWorld().gate().SpaceAllowed(t.Context(), tc.from, tc.to); got != tc.want {
			t.Errorf("from %q to %q = %v, want %v", tc.from, tc.to, got, tc.want)
		}
	}
}

func TestWherePlannedTasksMayRun(t *testing.T) {
	ordinary := NewPlanTarget("box", "", false, "/code/app", "", "")
	for name, tc := range map[string]struct {
		targets  []PlanTarget
		tasksErr error
		want     bool
	}{
		"on an own computer":                  {[]PlanTarget{ordinary}, nil, true},
		"on none yet":                         {[]PlanTarget{NewPlanTarget("", "", false, "/code/app", "", "")}, nil, true},
		"nothing":                             {nil, nil, true},
		"on another manager's hub":            {[]PlanTarget{ordinary, NewPlanTarget("member-hub", "", false, "/code/app", "", "")}, nil, false},
		"on a computer not there":             {[]PlanTarget{NewPlanTarget("gone", "", false, "/code/app", "", "")}, nil, false},
		"in another space's directory":        {[]PlanTarget{NewPlanTarget("box", "", false, "/spaces/plain", "", "")}, nil, false},
		"in a kept directory under home":      {[]PlanTarget{NewPlanTarget("box", "", false, "~/health", "", "")}, nil, false},
		"maybe in a kept directory":           {[]PlanTarget{NewPlanTarget("", "", false, "~/health", "", "")}, nil, false},
		"in a kept existing workspace":        {[]PlanTarget{NewPlanTarget("box", "", false, "/code/app", "/spaces/restricted", "")}, nil, false},
		"in another space's workspace":        {[]PlanTarget{NewPlanTarget("box", "plain", true, "", "", "")}, nil, false},
		"in the main space's workspace":       {[]PlanTarget{NewPlanTarget("box", "", true, "/spaces/plain", "", "")}, nil, true},
		"on a to-do of its own":               {[]PlanTarget{NewPlanTarget("box", "", false, "/code/app", "", "mine")}, nil, true},
		"on a to-do that is not there":        {[]PlanTarget{NewPlanTarget("box", "", false, "/code/app", "", "gone")}, nil, true},
		"on a kept to-do":                     {[]PlanTarget{NewPlanTarget("box", "", false, "/code/app", "", "kept")}, nil, false},
		"on a to-do that cannot be read":      {[]PlanTarget{NewPlanTarget("box", "", false, "/code/app", "", "mine")}, errUnread, false},
		"on no to-do, while none can be read": {[]PlanTarget{ordinary}, errUnread, true},
	} {
		w := newWorld()
		w.tasks["kept"], w.tasksErr = NewTask(true, true, "main", nil, nil), tc.tasksErr
		confirm, redact, space, info := w.gate().Plan(t.Context(), "home", "main", "words", tc.targets)
		if confirm == tc.want || redact == tc.want || space != "" || !info.Known {
			t.Errorf("%s: confirm=%v redact=%v space=%q info=%+v, want inside=%v", name, confirm, redact, space, info, tc.want)
		}
	}
	w := newWorld()
	w.edit("home/main", func(r *proto.Session) { r.Space = "confirm" })
	w.spaces["main"] = "confirm"
	if confirm, _, space, _ := w.gate().Plan(t.Context(), "home", "main", "words", []PlanTarget{ordinary}); !confirm || space != "confirm" {
		t.Error("a plan of a space that confirms did not wait")
	}
}

// What the words carry matters only outside the boundary; a space that confirms always asks, and one that is not known
// too. A tagging model that does not answer in time leaves only the space's default.
func TestWhenTheOwnerIsAsked(t *testing.T) {
	type outcome struct{ inside, outside bool } // goes without a card
	for name, tc := range map[string]struct {
		do   func(*world)
		want outcome
	}{
		"sensitive words":           {func(*world) {}, outcome{true, false}},
		"general words":             {func(w *world) { w.carries = nil }, outcome{true, true}},
		"the model timed out":       {func(w *world) { w.timedOut = true }, outcome{true, true}},
		"words that cannot be told": {func(w *world) { w.unread = true }, outcome{true, false}},
		"general words of a space that confirms": {func(w *world) {
			w.carries, w.spaces["main"] = nil, "confirm"
		}, outcome{}},
		"a space that is not registered": {func(w *world) { w.carries, w.spaces["main"] = nil, "unregistered" }, outcome{}},
	} {
		for _, inside := range []bool{true, false} {
			w := newWorld()
			tc.do(w)
			w.inCustody = inside
			want := map[bool]bool{true: tc.want.inside, false: tc.want.outside}[inside]
			if got := w.goes(t.Context(), "home", "main", "box", "worker", "agent_send", ""); got != want || !got && len(w.cards) != 1 {
				t.Errorf("%s, inside=%v: goes=%v with %d cards, want %v", name, inside, got, len(w.cards), want)
			}
		}
	}
	// A report to the main conversation from a caller nobody can place is asked about, whatever it says.
	w := newWorld()
	w.carries = nil
	if w.goes(t.Context(), "home", "stranger", "home", "main", "conversation_send", "") || len(w.cards) != 1 {
		t.Error("a report from an unknown space reached the main conversation unseen")
	}
	w = newWorld()
	w.carries = nil
	if !w.goes(t.Context(), "home", "stranger", "home", "lead", "conversation_send", "") {
		t.Error("the rule for reports to the main conversation held another one back")
	}
}

func TestWordsTheOwnerConfirmedAreNotAskedAgain(t *testing.T) {
	ctx := WithOwnerConfirmed(t.Context())
	send := func(w *world, self string, desktop *proto.Session) (asked bool) {
		if ok, _, err := w.gate().ConfirmDesktop(ctx, "home", self, "box", "worker", false, desktop, "agent_send", "Passport", "summary", nil); !ok || err != nil {
			t.Fatalf("confirmed words were refused: %v %v", ok, err)
		}
		return len(w.cards) > 0
	}
	if w := newWorld(); send(w, "main", nil) || len(w.asked) != 0 {
		t.Errorf("asked again: %v", w.asked)
	}
	if !send(newWorld(), "stranger", nil) {
		t.Error("a caller in no known space was not asked")
	}
	w := newWorld()
	w.spaces["main"] = "confirm"
	w.edit("home/main", func(r *proto.Session) { r.Space = "confirm" })
	if !send(w, "main", nil) {
		t.Error("a space that confirms every time was not asked")
	}
	if !send(newWorld(), "main", &proto.Session{SessionID: "worker", SourceKind: proto.SourceClaudeDesktop}) {
		t.Error("a new assignment to a desktop chat was not asked")
	}
}

func TestTheCardAndWhatFollowsIt(t *testing.T) {
	send := func(w *world) (bool, string, error) {
		return w.gate().ConfirmTo(t.Context(), "home", "main", "box", "worker", false, "agent_send", "Passport number TEST-0001", "app · Box\n\nPassport number TEST-0001", nil)
	}
	w := newWorld()
	if ok, _, err := send(w); !ok || err != nil || len(w.cards) != 1 {
		t.Fatalf("an allowed card: %v %v, %d cards", ok, err, len(w.cards))
	}
	card := w.cards[0]
	if card.ID != "ix_test" || card.MachineID != "home" || card.SessionID != "main" || card.Cwd != "/home/me/.persona/assistant" || !card.OwnerProposal ||
		!strings.Contains(card.Reason, "(categories:legal_id)") || strings.Contains(card.Reason, "TEST-0001") || strings.Contains(w.logged, "TEST-0001") ||
		w.logged != "confirm outbound: tool=agent_send reason=categories:legal_id desktop=false" {
		t.Errorf("card %+v, logged %q", card, w.logged)
	}
	for _, want := range []string{"Destination: Agent: app · Box", "Content: Passport number TEST-0001", "Why privacy check triggered: Matched privacy categories: legal/ID"} {
		if !strings.Contains(card.Summary, want) {
			t.Errorf("card summary misses %q:\n%s", want, card.Summary)
		}
	}
	allow, deny := true, false
	for name, tc := range map[string]struct {
		answer  proto.Resolution
		during  func(*world)
		err     error
		ok      bool
		outcome string
	}{
		"allowed":           {answer: proto.Resolution{Allow: &allow}, ok: true, outcome: (proto.Resolution{Allow: &allow}).Outcome()},
		"declined":          {answer: proto.Resolution{Allow: &deny}, outcome: proto.OutcomeDeclined},
		"expired":           {answer: proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}, outcome: (proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}).Outcome()},
		"the asking failed": {err: errUnread},
		"the caller moved to another space": {answer: proto.Resolution{Allow: &allow}, outcome: proto.OutcomeUnanswered,
			during: func(w *world) { w.edit("home/main", func(r *proto.Session) { r.Space = "confirm" }) }},
		"the caller went": {answer: proto.Resolution{Allow: &allow}, outcome: proto.OutcomeUnanswered,
			during: func(w *world) { delete(w.rows, "home/main") }},
	} {
		w := newWorld()
		w.answer = func(proto.Interaction) (proto.Resolution, error) {
			if tc.during != nil {
				tc.during(w)
			}
			return tc.answer, tc.err
		}
		if ok, outcome, err := send(w); ok != tc.ok || outcome != tc.outcome || err != tc.err {
			t.Errorf("%s: (%v, %q, %v), want (%v, %q, %v)", name, ok, outcome, err, tc.ok, tc.outcome, tc.err)
		}
	}
	// One gate asks about the same hand-off once.
	w = newWorld()
	g := w.gate()
	for range 2 {
		if ok, _, err := g.Confirm(t.Context(), "home", "main", "page", "Passport", "summary", nil); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	if len(w.cards) != 1 {
		t.Errorf("asked %d times about one hand-off", len(w.cards))
	}
	if got := w.gate().targetLabel(t.Context(), "gone", "s1"); got != "s1 · gone" {
		t.Errorf("a destination nobody lists is called %q", got)
	}
}

// Some of the facts are read from the store or wait for a computer, so they are asked in this order, and the tagging
// model only when the hand-off leaves the boundary.
func TestFactsAreAskedInOrder(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*world, context.Context) bool
		want []string
	}{
		{"a to-do", (*world).writes, []string{"outward main", "row main", "guest main", "session main", "noted [main]", "task mine"}},
		{"an Agent", (*world).sends, []string{"outward main", "row main", "guest main", "row worker", "guest worker", "noted [main worker]", "tasks", "open task box/worker"}},
	} {
		w := newWorld()
		if !tc.run(w, t.Context()) || !slices.Equal(w.asked, tc.want) {
			t.Errorf("%s: asked %q, want %q", tc.name, w.asked, tc.want)
		}
	}
	w := newWorld()
	w.goes(t.Context(), "home", "main", "box", "worker", "agent_send", "")
	if want := []string{"custody", "model", "row main", "row worker", "row main", "row main"}; !slices.Equal(w.asked, want) {
		t.Errorf("a hand-off that is asked about: %q, want %q", w.asked, want)
	}
}

func TestNotDoneNeverBlamesTheOwner(t *testing.T) {
	if got := NotDone(proto.OutcomeDeclined, "declined words", "nothing was sent"); got != "declined words" {
		t.Errorf("declined: %q", got)
	}
	if got := NotDone(proto.OutcomeUnanswered, "declined words", "nothing was sent"); got == "declined words" || !strings.Contains(got, "nothing was sent") {
		t.Errorf("unanswered: %q", got)
	}
}
