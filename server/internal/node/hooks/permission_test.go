package hooks

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// permissionFacts is what a session is at one moment.
type permissionFacts struct{ assistant, inbox, guest, visitor, readOnly, tainted bool }

// permissionAnswers is one call, its session and what each step makes of it.
type permissionAnswers struct {
	tool                  string // "" is Bash
	folded                bool
	inner                 string // of a folded call; "" when its envelope cannot be read
	loading               error
	now, later            permissionFacts // later is what the session is once the card went up
	memory                string
	own, outside, preview bool
	granted               bool
	decided               string // when another hook answers this call: "before" it is asked, "while asking", or never
	otherDecided          bool   // another hook answered another call, so this one waits for the grace
	res                   proto.Resolution
	answered              bool
	err                   error
}

// permissionRun answers DecidePermission as told and notes what it was asked, in order.
type permissionRun struct {
	permissionAnswers
	auth  Authorizer
	facts permissionFacts
	asked []string
}

const (
	permissionCard = "ix_card"
	innerTool      = "todo_list"
	watching       = "watch for another hook"
)

// note keeps step, after a line of its own for the watch for another hook when that is new.
func (r *permissionRun) note(step string) {
	r.auth.mu.Lock()
	waiting := len(r.auth.waiting) > 0
	r.auth.mu.Unlock()
	if waiting && !slices.Contains(r.asked, watching) {
		r.asked = append(r.asked, watching)
	}
	r.asked = append(r.asked, step)
}
func (r *permissionRun) fact(name string, is bool) bool { r.note(name + "?"); return is }

func (r *permissionRun) AwaitLoaded(context.Context) error { r.note("state"); return r.loading }
func (r *permissionRun) IsAssistant(hookwire.Input) bool {
	return r.fact("assistant", r.facts.assistant)
}
func (r *permissionRun) IsInbox(hookwire.Input) bool       { return r.fact("inbox", r.facts.inbox) }
func (r *permissionRun) IsGuest(hookwire.Input) bool       { return r.fact("guest", r.facts.guest) }
func (r *permissionRun) IsVisitor(hookwire.Input) bool     { return r.fact("visitor", r.facts.visitor) }
func (r *permissionRun) IsReadOnly(hookwire.Input) bool    { return r.fact("read-only", r.facts.readOnly) }
func (r *permissionRun) TaintEnforced(hookwire.Input) bool { return r.fact("tainted", r.facts.tainted) }

func (r *permissionRun) Card(_ context.Context, _ hookwire.Input, ix proto.Interaction) (proto.Interaction, string, bool) {
	r.note("card")
	ix.Summary = "filled in"
	return ix, r.inner, r.folded
}
func (r *permissionRun) SharedMemory(hookwire.Input) string { r.note("shared memory"); return r.memory }
func (r *permissionRun) OwnWorkspace(hookwire.Input) bool   { return r.fact("own workspace", r.own) }
func (r *permissionRun) OutsideRead(hookwire.Input) bool    { return r.fact("outside read", r.outside) }
func (r *permissionRun) DocumentPreview(context.Context, hookwire.Input) bool {
	return r.fact("document preview", r.preview)
}
func (r *permissionRun) FoldGranted(_ hookwire.Input, inner string) bool {
	return r.fact("granted "+inner, r.granted)
}
func (r *permissionRun) GrantFold(_ hookwire.Input, inner string) { r.note("grant " + inner) }
func (r *permissionRun) ClearFoldGrants(hookwire.Input)           { r.note("clear grants") }

func (r *permissionRun) Ask(ctx context.Context, card proto.Interaction) (proto.Resolution, bool, error) {
	r.note(fmt.Sprint("ask ", card.ID, " ", card.Summary, " ", card.AlwaysKeys))
	r.facts = r.later
	if r.decided == "while asking" {
		r.auth.Decide(r.input(), time.Now())
	}
	if (ctx.Err() != nil) != (r.decided == "while asking") {
		r.note("the card's wait ended wrongly")
	}
	return r.res, r.answered, r.err
}
func (r *permissionRun) FollowApproval(hookwire.Input) { r.note("follow") }
func (r *permissionRun) LeavePlanMode(hookwire.Input)  { r.note("plan mode") }
func (r *permissionRun) SaveReceipt(_ hookwire.Input, card proto.Interaction, res proto.Resolution) {
	r.note(fmt.Sprint("receipt ", card.ID, " ", card.AlwaysKeys, " ", res.ReceiptMessage))
}

func (a permissionAnswers) input() hookwire.Input {
	return hookwire.Input{SessionID: decidedSession, ToolName: cmp.Or(a.tool, "Bash"), ToolInput: hookwire.Payload(`{"file_path":"/work/a.go"}`)}
}

func (a permissionAnswers) run() (PermissionDecision, error, []string) {
	r := &permissionRun{permissionAnswers: a, facts: a.now}
	if a.otherDecided {
		other := a.input()
		other.ToolName = "Other"
		r.auth.Decide(other, time.Now())
	}
	if a.decided == "before" {
		r.auth.Decide(a.input(), time.Now())
	}
	d, err := DecidePermission(context.Background(), &r.auth, r, r, r, a.input(), proto.Interaction{ID: permissionCard})
	if len(r.auth.waiting) != 0 {
		r.note("still watching")
	}
	return d, err, r.asked
}

// printedPermission is a decision as whoever prints it sees it: "" when nothing is visited.
type printedPermission struct{ text string }

func (p *printedPermission) VisitDeny(message string) { p.text += "deny " + message }
func (p *printedPermission) VisitAllow()              { p.text += "allow" }
func (p *printedPermission) VisitAllowForSession(tool string) {
	p.text += "allow for the session " + tool
}

func printPermission(d PermissionDecision) string {
	var p printedPermission
	d.Accept(&p)
	return p.text
}

// shortGrace makes the wait for another hook's answer as good as none.
func shortGrace(t *testing.T) {
	old := PermissionGrace
	PermissionGrace = time.Microsecond
	t.Cleanup(func() { PermissionGrace = old })
}

const refusedOnPhone = "用户在手机上拒绝了这次调用。"

// The order of the steps, which of them end the call, and what an approval does afterwards.
func TestDecidePermissionOrder(t *testing.T) {
	shortGrace(t)
	words := func(s string) []string {
		out := strings.Split(s, ", ")
		return slices.DeleteFunc(out, func(w string) bool { return w == "" })
	}
	const (
		head      = "card, state, assistant?, "
		terminal  = head + "document preview?, guest?, " + watching + ", "
		mayHold   = "guest?, visitor?, assistant?, tainted?, read-only?, "
		ask       = "ask ix_card filled in [], "
		approved  = "follow, plan mode, receipt ix_card [] "
		assistant = head + "inbox?, own workspace?, outside read?, document preview?, guest?, visitor?, tainted?, inbox?, " + watching + ", "
		askAlways = "ask ix_card filled in [tool:Bash], "
	)
	var (
		failed    = errors.New("ask failed")
		yes       = proto.Resolution{Allow: new(true)}
		always    = proto.Resolution{Allow: new(true), Always: true}
		no        = proto.Resolution{Allow: new(false)}
		ofAny     = permissionFacts{assistant: true}
		ofInbox   = permissionFacts{assistant: true, inbox: true}
		foldedYes = permissionAnswers{folded: true, inner: innerTool, res: always, answered: true}
		with      = func(a permissionAnswers, edit func(*permissionAnswers)) permissionAnswers { edit(&a); return a }
	)
	for _, tc := range []struct {
		name  string
		a     permissionAnswers
		asked string
		want  PermissionDecision
		err   error
	}{
		{"state not loaded", permissionAnswers{loading: failed, now: ofAny, own: true, decided: "before"}, "card, state", DenyPermission("Session state unavailable."), nil},
		{"shared memory before the workspace", permissionAnswers{now: ofInbox, memory: "shared", own: true}, head + "inbox?, shared memory", DenyPermission("shared"), nil},
		{"own workspace", permissionAnswers{now: ofAny, own: true, decided: "before"}, head + "inbox?, own workspace?", AllowPermission(), nil},
		{"outside read", permissionAnswers{now: ofAny, outside: true}, head + "inbox?, own workspace?, outside read?", AllowPermission(), nil},
		{"workspace is an assistant's only", permissionAnswers{own: true, outside: true, memory: "shared", res: no, answered: true}, terminal + ask, DenyPermission(refusedOnPhone), nil},
		{"document preview", permissionAnswers{preview: true}, head + "document preview?", AllowPermission(), nil},

		{"another hook first, before a grant", with(foldedYes, func(a *permissionAnswers) { a.decided, a.granted = "before", true }), head + "document preview?, guest?", PermissionDecision{}, nil},
		{"another hook answered another call", permissionAnswers{otherDecided: true, res: yes, answered: true}, terminal + ask + approved, AllowPermission(), nil},
		{"another hook while the card is up", permissionAnswers{decided: "while asking", res: yes, answered: true}, terminal + ask, PermissionDecision{}, nil},
		{"another hook and a lost hub", permissionAnswers{decided: "while asking", err: ErrDisconnected}, terminal + ask, PermissionDecision{}, nil},
		{"lost hub", permissionAnswers{err: ErrDisconnected}, terminal + ask, PermissionDecision{}, ErrDisconnected},
		{"failed", permissionAnswers{err: failed, res: yes, answered: true}, terminal + ask, PermissionDecision{}, failed},
		{"not answered", permissionAnswers{res: yes}, terminal + ask, PermissionDecision{}, nil},
		{"answered without a decision", permissionAnswers{answered: true}, terminal + ask, PermissionDecision{}, nil},

		{"refused with a receipt", permissionAnswers{res: proto.Resolution{Allow: new(false), ReceiptMessage: "receipt", Message: "message"}, answered: true}, terminal + ask, DenyPermission("receipt"), nil},
		{"refused with a message", permissionAnswers{res: proto.Resolution{Allow: new(false), Message: "message"}, answered: true}, terminal + ask, DenyPermission("message"), nil},
		{"approved once", permissionAnswers{res: yes, answered: true}, terminal + ask + approved, AllowPermission(), nil},
		{"always", permissionAnswers{res: always, answered: true}, terminal + ask + mayHold + approved, AllowPermissionForSession("Bash"), nil},
		{"always, tainted meanwhile", permissionAnswers{res: always, answered: true, later: permissionFacts{tainted: true}}, terminal + ask + "guest?, visitor?, assistant?, tainted?, " + approved, AllowPermission(), nil},
		{"always, visitor", permissionAnswers{res: always, answered: true, now: permissionFacts{visitor: true}, later: permissionFacts{visitor: true}}, terminal + ask + "guest?, visitor?, " + approved, AllowPermission(), nil},
		{"always, read-only", permissionAnswers{res: always, answered: true, now: permissionFacts{readOnly: true}, later: permissionFacts{readOnly: true}}, terminal + ask + mayHold + approved, AllowPermission(), nil},
		{"always, of a guest", permissionAnswers{res: always, answered: true, now: permissionFacts{guest: true}}, terminal + ask + approved, AllowPermission(), nil},
		{"always, of an assistant", permissionAnswers{res: always, answered: true, now: ofAny}, assistant + askAlways + "plan mode, receipt ix_card [tool:Bash] ", AllowPermission(), nil},
		{"an Inbox conversation's Bash has no always", permissionAnswers{res: yes, answered: true, now: ofInbox},
			strings.Replace(assistant, "inbox?, own", "inbox?, shared memory, own", 1) + ask + "plan mode, receipt ix_card [] ", AllowPermission(), nil},

		{"folded, granted", with(foldedYes, func(a *permissionAnswers) { a.granted = true }), terminal + mayHold + "granted todo_list?", AllowPermission(), nil},
		{"folded, always", foldedYes, terminal + mayHold + "granted todo_list?, " + ask + mayHold + "grant todo_list, " + approved, AllowPermission(), nil},
		{"folded, once", with(foldedYes, func(a *permissionAnswers) { a.res = yes }), terminal + mayHold + "granted todo_list?, " + ask + approved, AllowPermission(), nil},
		{"folded, a guest meanwhile", with(foldedYes, func(a *permissionAnswers) { a.later.guest = true }), terminal + mayHold + "granted todo_list?, " + ask + "guest?, clear grants, " + approved, AllowPermission(), nil},
		{"folded, an assistant's meanwhile", with(foldedYes, func(a *permissionAnswers) { a.later.assistant = true }), terminal + mayHold + "granted todo_list?, " + ask + "guest?, visitor?, assistant?, clear grants, " + approved, AllowPermission(), nil},
		{"folded, tainted meanwhile", with(foldedYes, func(a *permissionAnswers) { a.later.tainted = true }), terminal + mayHold + "granted todo_list?, " + ask + "guest?, visitor?, assistant?, tainted?, clear grants, " + approved, AllowPermission(), nil},
		{"folded, read-only: the grant is not used", with(foldedYes, func(a *permissionAnswers) { a.now.readOnly, a.later.readOnly, a.granted = true, true, true }), terminal + mayHold + "clear grants, " + ask + mayHold + "clear grants, " + approved, AllowPermission(), nil},
		{"folded, an envelope that cannot be read", with(foldedYes, func(a *permissionAnswers) { a.inner, a.granted = "", true }), terminal + ask + approved, AllowPermission(), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err, asked := tc.a.run()
			if printPermission(d) != printPermission(tc.want) || err != tc.err || !slices.Equal(asked, words(tc.asked)) {
				t.Errorf("%q, %v after %q\nwant %q, %v after %q", printPermission(d), err, asked, printPermission(tc.want), tc.err, words(tc.asked))
			}
		})
	}
}

func TestAlwaysKey(t *testing.T) {
	for tool, want := range map[string]string{
		"Bash": "tool:Bash", "Read": "tool:Read(//work/**)", "Edit": "tool:Edit(//work/**)", "Write": "tool:Edit(//work/**)", "Grep": "tool:Grep",
	} {
		if got := alwaysKey(permissionAnswers{tool: tool}.input()); got != want {
			t.Errorf("%s: %s, want %s", tool, got, want)
		}
	}
}

func TestPermissionDecision(t *testing.T) {
	for want, d := range map[string]PermissionDecision{
		"": {}, "deny ": DenyPermission(""), "deny no": DenyPermission("no"), "allow": AllowPermission(), "allow for the session Edit": AllowPermissionForSession("Edit"),
	} {
		if got := printPermission(d); got != want {
			t.Errorf("%+v prints %q, want %q", d, got, want)
		}
	}
}

// permissionModel is the order written a second time, as what each step adds to the notes and whether it ends the call.
func permissionModel(a permissionAnswers) (decision string, err error, asked []string) {
	did := func(steps ...string) { asked = append(asked, steps...) }
	// holdsSession asks the same live facts without clearing fold grants.
	holdsSession := func(f permissionFacts) bool {
		for _, fact := range []struct {
			name string
			is   bool
		}{{"guest?", f.guest}, {"visitor?", f.visitor}, {"assistant?", f.assistant}, {"tainted?", f.tainted}, {"read-only?", f.readOnly}} {
			if did(fact.name); fact.is {
				return false
			}
		}
		return true
	}
	// holds asks the facts that take a session's grants away, up to the first that is so.
	holds := func(f permissionFacts) bool {
		if !holdsSession(f) {
			did("clear grants")
			return false
		}
		return true
	}
	did("card", "state")
	if a.loading != nil {
		return "deny Session state unavailable.", nil, asked
	}
	did("assistant?")
	if a.now.assistant {
		if did("inbox?"); a.now.inbox {
			if did("shared memory"); a.memory != "" {
				return "deny " + a.memory, nil, asked
			}
		}
		if did("own workspace?"); a.own {
			return "allow", nil, asked
		}
		if did("outside read?"); a.outside {
			return "allow", nil, asked
		}
	}
	if did("document preview?"); a.preview {
		return "allow", nil, asked
	}
	did("guest?")
	keys, bash := "[]", cmp.Or(a.tool, "Bash") == "Bash"
	if a.now.assistant && !a.now.guest {
		if did("visitor?"); !a.now.visitor {
			if did("tainted?"); !a.now.tainted {
				if bash {
					did("inbox?")
				}
				if !bash {
					keys = "[tool:" + a.tool + "(//work/**)]"
				} else if !a.now.inbox {
					keys = "[tool:Bash]"
				}
			}
		}
	}
	if a.decided == "before" {
		return "", nil, asked
	}
	did(watching)
	readable := a.folded && a.inner != ""
	if readable && holds(a.now) {
		if did("granted " + a.inner + "?"); a.granted {
			return "allow", nil, asked
		}
	}
	did("ask " + permissionCard + " filled in " + keys)
	switch {
	case a.decided == "while asking":
		return "", nil, asked
	case a.err != nil:
		return "", a.err, asked
	case !a.answered || a.res.Allow == nil:
		return "", nil, asked
	case !*a.res.Allow:
		return "deny " + cmp.Or(a.res.ReceiptMessage, a.res.Message, refusedOnPhone), nil, asked
	}
	decision = "allow"
	if a.res.Always && !a.now.assistant && !a.now.guest {
		if readable && holds(a.later) {
			did("grant " + a.inner)
		}
		if !a.folded {
			if holdsSession(a.later) {
				decision = "allow for the session " + cmp.Or(a.tool, "Bash")
			}
		}
	}
	if !a.now.assistant {
		did("follow")
	}
	did("plan mode", "receipt "+permissionCard+" "+keys+" "+a.res.ReceiptMessage)
	return decision, nil, asked
}

func TestRapidDecidePermissionMatchesModel(tt *testing.T) {
	shortGrace(tt)
	rapid.Check(tt, func(t *rapid.T) {
		// Most calls should reach the card and most of those be approved, so what ends one earlier is drawn seldom. rapid
		// favors small numbers, so 0 would not be seldom.
		seldom := func(name string) bool { return rapid.IntRange(0, 15).Draw(t, name) == 11 }
		often := func(name string) bool { return rapid.Bool().Draw(t, name) }
		facts := func(name string) permissionFacts {
			return permissionFacts{seldom(name + " assistant"), often(name + " inbox"), seldom(name + " guest"), seldom(name + " visitor"), seldom(name + " read-only"), seldom(name + " tainted")}
		}
		a := permissionAnswers{
			tool: rapid.SampledFrom([]string{"", "Edit", "Read"}).Draw(t, "tool"), folded: often("folded"),
			now: facts("now"), own: seldom("own workspace"), outside: seldom("outside read"), preview: seldom("document preview"),
			granted: seldom("granted"), otherDecided: often("another call decided"), answered: !seldom("not answered"),
			decided: rapid.SampledFrom([]string{"", "", "", "", "", "", "before", "while asking"}).Draw(t, "decided"),
			res: proto.Resolution{Always: rapid.SampledFrom([]bool{true, true, false}).Draw(t, "always"), Message: rapid.SampledFrom([]string{"", "message"}).Draw(t, "message"),
				ReceiptMessage: rapid.SampledFrom([]string{"", "receipt"}).Draw(t, "receipt")},
		}
		if often("an assistant's") {
			a.now.assistant = true
		}
		if a.folded && !seldom("unreadable envelope") {
			a.inner = innerTool
		}
		if a.later = a.now; often("the session changes") {
			a.later = facts("later")
		}
		if seldom("loading fails") {
			a.loading = errors.New("not loaded")
		}
		if seldom("shared memory") {
			a.memory = "shared"
		}
		if !seldom("no decision") {
			a.res.Allow = new(!seldom("refused"))
		}
		if rapid.IntRange(0, 5).Draw(t, "the ask fails") == 3 || a.decided == "while asking" && often("the ask fails too") {
			a.err = rapid.SampledFrom([]error{ErrDisconnected, context.Canceled, errors.New("invalid answer")}).Draw(t, "error")
		}
		d, err, asked := a.run()
		want, wantErr, wantAsked := permissionModel(a)
		if printPermission(d) != want || err != wantErr || !slices.Equal(asked, wantAsked) {
			shown, _ := json.Marshal(a.res)
			t.Fatalf("%+v %s\n%q, %v after %q\nwant %q, %v after %q", a, shown, printPermission(d), err, asked, want, wantErr, wantAsked)
		}
	})
}
