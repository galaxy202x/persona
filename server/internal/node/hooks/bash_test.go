package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// bashAnswers is what each check says of one call, and the session it is made in.
type bashAnswers struct {
	unreadable              bool // the tool input is no command
	marked                  bool // the conversation started with the write boundary
	computerUse, password   string
	loading                 error
	guest, assistant        bool
	taint, write, chain     Decision
	taintErr, writeErr, err error // err is the assistant chain's
	redirect                string
}

// bashRun answers DecideBash as told and notes what it was asked, in order, with the card each check may raise.
type bashRun struct {
	bashAnswers
	asked []string
}

const (
	bashCommand = "make deploy"
	bashCard    = "ix_first"
)

func (r *bashRun) note(step string, more ...string) {
	r.asked = append(r.asked, strings.Join(append([]string{step}, more...), " "))
}
func (r *bashRun) AwaitLoaded(context.Context) error { r.note("state"); return r.loading }
func (r *bashRun) IsGuest(hookwire.Input) bool       { r.note("guest"); return r.guest }
func (r *bashRun) IsAssistant(hookwire.Input) bool   { r.note("assistant?"); return r.assistant }
func (r *bashRun) ComputerUse(_ context.Context, _ hookwire.Input, command string) string {
	r.note("computer use", command)
	return r.computerUse
}
func (r *bashRun) OnePassword(_ hookwire.Input, command string) string {
	r.note("1password", command)
	return r.password
}
func (r *bashRun) Taint(_ context.Context, _ hookwire.Input, command string, ix proto.Interaction) (Decision, error) {
	r.note("taint", command, ix.ID)
	return r.taint, r.taintErr
}
func (r *bashRun) DocumentRedirect(_ context.Context, _ hookwire.Input, command string) (string, bool) {
	r.note("redirect", command)
	return r.redirect, r.redirect != ""
}
func (r *bashRun) WriteBoundary(_ context.Context, _ hookwire.Input, ix proto.Interaction) (Decision, error) {
	r.note("write", ix.ID)
	return r.write, r.writeErr
}
func (r *bashRun) AssistantBash(_ context.Context, _ hookwire.Input, ix proto.Interaction) (Decision, error) {
	r.note("chain", ix.ID)
	return r.chain, r.err
}

func (a bashAnswers) run() (Decision, error, []string) {
	in := hookwire.Input{SessionID: decidedSession, ToolName: "Bash", ToolInput: hookwire.Payload(`{"command":"` + bashCommand + `"}`)}
	if a.unreadable {
		in.ToolInput = hookwire.Payload(`{"command":7}`)
	}
	r := &bashRun{bashAnswers: a}
	d, err := DecideBash(context.Background(), r, r, in, proto.Interaction{ID: bashCard}, a.marked)
	return d, err, r.asked
}

// printedDecision is a decision as whoever prints it sees it: "" when nothing is visited.
type printedDecision struct{ text string }

func (p *printedDecision) VisitDeny(reason string) { p.text += "deny " + reason }
func (p *printedDecision) VisitAllow(reason string, input json.RawMessage) {
	p.text += "allow " + reason + string(input)
}

func printDecision(d Decision) string {
	var p printedDecision
	d.Accept(&p)
	return p.text
}

func TestDecision(t *testing.T) {
	for _, tc := range []struct {
		d    Decision
		want string
	}{
		{Decision{}, ""},
		{Deny("no"), "deny no"},
		{Deny(""), "deny "},
		{Allow("yes"), "allow yes"},
		{AllowRewritten("yes", json.RawMessage(`{"command":"b"}`)), `allow yes{"command":"b"}`},
		{ParseDecision("deny", "no"), "deny no"},
		{ParseDecision("allow", "yes"), "allow yes"},
		{ParseDecision("", "why"), ""},
		{ParseDecision("ask", "why"), ""},
	} {
		if got := printDecision(tc.d); got != tc.want || tc.d.IsZero() != (tc.want == "") {
			t.Errorf("%+v prints %q, want %q", tc.d, got, tc.want)
		}
	}
}

// The order of the checks and which answer ends them. asked names the last check asked: every one before it, in the
// order of the list below, was asked too, and none after it.
func TestDecideBashOrder(t *testing.T) {
	second := SecondCard(proto.Interaction{ID: bashCard}).ID
	if second == bashCard {
		t.Fatal("the second card has the first's id")
	}
	head := []string{"computer use " + bashCommand, "1password " + bashCommand, "state", "guest", "assistant?"}
	ordinary := slices.Concat(head, []string{"taint " + bashCommand + " " + bashCard, "redirect " + bashCommand, "write " + second})
	assistant := slices.Concat(head, []string{"chain " + bashCard})
	failed := errors.New("ask failed")
	rewritten := AllowRewritten("edited", json.RawMessage(`{"command":"b"}`))
	for _, tc := range []struct {
		name  string
		a     bashAnswers
		asked []string
		want  Decision
		err   error
	}{
		{"computer use", bashAnswers{computerUse: "cua", password: "op", loading: failed, guest: true}, ordinary[:1], Deny("cua"), nil},
		{"1password", bashAnswers{password: "op", loading: failed, guest: true}, ordinary[:2], Deny("op"), nil},
		{"state not loaded", bashAnswers{loading: failed, guest: true}, ordinary[:3], Deny("Session state unavailable."), nil},
		{"guest", bashAnswers{guest: true, assistant: true}, ordinary[:4], Deny("Bash is not available in guest sessions."), nil},
		{"nothing to say, unmarked", bashAnswers{write: Deny("write")}, ordinary[:7], Decision{}, nil},
		{"nothing to say, marked", bashAnswers{marked: true}, ordinary, Decision{}, nil},
		{"taint refused", bashAnswers{taint: Deny("taint"), redirect: "doc", marked: true}, ordinary[:6], Deny("taint"), nil},
		{"taint approved, unmarked: no redirect", bashAnswers{taint: Allow("ok"), redirect: "doc"}, ordinary[:6], Allow("ok"), nil},
		{"taint approved, marked: redirect", bashAnswers{taint: Allow("ok"), redirect: "doc", write: Deny("write"), marked: true}, ordinary[:7], Deny("doc"), nil},
		{"taint approved, marked: write boundary", bashAnswers{taint: Allow("ok"), write: Deny("write"), marked: true}, ordinary, Deny("write"), nil},
		{"taint approved, marked: not printed when the boundary has no say", bashAnswers{taint: Allow("ok"), marked: true}, ordinary, Decision{}, nil},
		{"taint failed: no decision", bashAnswers{taint: Deny("taint"), taintErr: failed, redirect: "doc", marked: true}, ordinary[:6], Decision{}, failed},
		{"redirect", bashAnswers{redirect: "doc", write: Allow("")}, ordinary[:7], Deny("doc"), nil},
		{"write boundary approved", bashAnswers{write: Allow(""), marked: true}, ordinary, Allow(""), nil},
		{"write boundary failed: the refusal and the error", bashAnswers{write: Deny("write"), writeErr: ErrDisconnected, marked: true}, ordinary, Deny("write"), ErrDisconnected},
		{"assistant", bashAnswers{assistant: true, chain: rewritten, taint: Deny("taint"), redirect: "doc", write: Deny("write"), marked: true}, assistant, rewritten, nil},
		{"assistant failed", bashAnswers{assistant: true, err: ErrDisconnected}, assistant, Decision{}, ErrDisconnected},
		{"unreadable input skips the first two only", bashAnswers{unreadable: true, computerUse: "cua", password: "op", write: Deny("write"), marked: true},
			[]string{"state", "guest", "assistant?", "taint  " + bashCard, "redirect ", "write " + second}, Deny("write"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err, asked := tc.a.run()
			if printDecision(d) != printDecision(tc.want) || !errors.Is(err, tc.err) || (err == nil) != (tc.err == nil) || !slices.Equal(asked, tc.asked) {
				t.Errorf("%q, %v after %q\nwant %q, %v after %q", printDecision(d), err, asked, printDecision(tc.want), tc.err, tc.asked)
			}
		})
	}
}

// bashModel is the order written a second time, most of it as a list: whether a step is asked at all, and whether its
// answer ends the call. DecideBash must agree with it on the decision, the error and what was asked.
func bashModel(a bashAnswers) (decision string, err error, asked []string) {
	command, second := bashCommand, SecondCard(proto.Interaction{ID: bashCard}).ID
	if a.unreadable {
		command = ""
	}
	const always, never = true, false
	refusal := func(reason string) string { return printDecision(Deny(reason)) }
	for _, step := range []struct {
		asks bool
		name string
		ends bool
		says string
		err  error
	}{
		{!a.unreadable, "computer use " + command, a.computerUse != "", refusal(a.computerUse), nil},
		{!a.unreadable, "1password " + command, a.password != "", refusal(a.password), nil},
		{always, "state", a.loading != nil, refusal("Session state unavailable."), nil},
		{always, "guest", a.guest, refusal("Bash is not available in guest sessions."), nil},
		{always, "assistant?", never, "", nil},
		{a.assistant, "chain " + bashCard, always, printDecision(a.chain), a.err},
		{always, "taint " + command + " " + bashCard, a.taintErr != nil, "", a.taintErr},
	} {
		if !step.asks {
			continue
		}
		if asked = append(asked, step.name); step.ends {
			return step.says, step.err, asked
		}
	}
	taint := printDecision(a.taint)
	if strings.HasPrefix(taint, "deny") || strings.HasPrefix(taint, "allow") && !a.marked {
		return taint, nil, asked
	}
	if asked = append(asked, "redirect "+command); a.redirect != "" {
		return refusal(a.redirect), nil, asked
	}
	if !a.marked {
		return "", nil, asked
	}
	return printDecision(a.write), a.writeErr, append(asked, "write "+second)
}

func TestRapidDecideBashMatchesModel(tt *testing.T) {
	rapid.Check(tt, func(t *rapid.T) {
		// Drawn freely, few calls would get past the first checks. So one step is drawn that is the first to have a say,
		// the last ones more often; the steps before it say nothing, and those after it anything.
		const (
			computerUse = iota
			password
			state
			guest
			taint // or the assistant's chain
			redirect
			write
			nobody
		)
		first := rapid.SampledFrom([]int{computerUse, password, state, guest, taint, taint, redirect, write, write, write, nobody}).Draw(t, "first")
		says := func(step int, name string) bool {
			return step == first || step > first && rapid.Bool().Draw(t, name+" says")
		}
		why := func(step int, name string) string {
			if says(step, name) {
				return name
			}
			return ""
		}
		fails := func(step int, name string) error {
			if step < first || !rapid.Bool().Draw(t, name+" fails") {
				return nil
			}
			return rapid.SampledFrom([]error{ErrDisconnected, context.Canceled, errors.New("invalid answer")}).Draw(t, name+" error")
		}
		decision := func(step int, name string) Decision {
			if !says(step, name) {
				return Decision{}
			}
			return rapid.SampledFrom([]Decision{Deny(name), Deny(""), Allow(name), Allow(""), AllowRewritten(name, json.RawMessage(`{"command":"b"}`))}).Draw(t, name)
		}
		a := bashAnswers{
			unreadable: rapid.IntRange(0, 5).Draw(t, "unreadable") == 0, marked: first == write || rapid.Bool().Draw(t, "marked"),
			computerUse: why(computerUse, "computer use"), password: why(password, "1password"), loading: fails(state, "state"),
			guest: says(guest, "guest"), assistant: rapid.IntRange(0, 2).Draw(t, "assistant") == 0,
			taint: decision(taint, "taint"), taintErr: fails(taint, "taint"), redirect: why(redirect, "redirect"),
			write: decision(write, "write"), writeErr: fails(write, "write"), chain: decision(taint, "chain"), err: fails(taint, "chain"),
		}
		if a.taint.IsZero() && a.marked && rapid.Bool().Draw(t, "taint approved") {
			a.taint = Allow("taint") // the one answer that lets a marked call go on
		}
		d, err, asked := a.run()
		want, wantErr, wantAsked := bashModel(a)
		if printDecision(d) != want || err != wantErr || !slices.Equal(asked, wantAsked) {
			t.Fatalf("%+v\n%q, %v after %q\nwant %q, %v after %q", a, printDecision(d), err, asked, want, wantErr, wantAsked)
		}
	})
}
