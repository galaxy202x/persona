package sceneuse

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The policy of every kind of space: ordinary (no sensitive default category), restricted (a sensitive one, with the
// kb_write rule TrackRules gives it), one the registry does not know, and one whose own rules tighten one scene.
func TestPolicyOf(t *testing.T) {
	with := func(info InfoUse, rules ...assistantwire.TrackUsageRule) InfoUse {
		info.Rules = rules
		return info
	}
	finance := InfoUse{Categories: []string{"finance"}, Known: true, SourceTrack: "qa"}
	sensitive := TrackPolicy{redact: true, hideFromExtensions: true, confirmOutbound: true, denyMainRead: true}
	for _, c := range []struct {
		name string
		info InfoUse
		want TrackPolicy
	}{
		{"an ordinary space", general, TrackPolicy{}},
		{"text tagged with a sensitive category", finance, sensitive},
		{"a restricted space", with(finance, TrackRules([]string{"finance"}, nil)...), StrictPolicy()},
		{"a space the registry does not know", InfoUse{SourceTrack: "qa-unknown"}, StrictPolicy()},
		{"redacts the lock screen", with(general, rule("lock_screen", "*", "redact")), TrackPolicy{redact: true}},
		{"a rule past redact keeps the switch on", with(general, rule("lock_screen", "*", "deny")), TrackPolicy{redact: true}},
		{"hidden from extensions", with(general, rule("extension", "*", "deny")), TrackPolicy{hideFromExtensions: true}},
		{"no knowledge-base writes", with(general, rule("kb_write", "*", "deny")), TrackPolicy{noKBWrite: true}},
		{"confirms hand-offs", with(general, rule("hand_off", "*", "confirm")), TrackPolicy{confirmOutbound: true}},
		{"kept from the main chat", with(general, rule("elsewhere", "*", "minimal")), TrackPolicy{denyMainRead: true}},
		{"a rule for others turns no switch on", with(general, rule("others", "*", "deny")), TrackPolicy{}},
	} {
		if got := wire.PolicyOf(c.info); got != c.want {
			t.Errorf("%s = %+v, want %+v", c.name, got, c.want)
		}
	}
}

// Each switch alone: what its predicate says, that no other one follows it, and what it blocks.
func TestTrackPolicySwitches(t *testing.T) {
	for _, c := range []struct {
		name                                  string
		p                                     TrackPolicy
		redacts, hides, kb, confirms, main    bool
		strictness                            int
		transfer, transferToMain, blockThread bool
	}{
		{name: "none"},
		{name: "redact", p: TrackPolicy{redact: true}, redacts: true, strictness: 1, transfer: true, transferToMain: true, blockThread: true},
		{name: "hide from extensions", p: TrackPolicy{hideFromExtensions: true}, hides: true, strictness: 1},
		{name: "no knowledge-base write", p: TrackPolicy{noKBWrite: true}, kb: true, strictness: 1},
		{name: "confirm outbound", p: TrackPolicy{confirmOutbound: true}, confirms: true, strictness: 1, transfer: true, transferToMain: true, blockThread: true},
		{name: "deny main read", p: TrackPolicy{denyMainRead: true}, main: true, strictness: 1, transferToMain: true},
		{name: "strict", p: StrictPolicy(), redacts: true, hides: true, kb: true, confirms: true, main: true, strictness: 5,
			transfer: true, transferToMain: true, blockThread: true},
	} {
		if c.p.Redacts() != c.redacts || c.p.HidesFromExtensions() != c.hides || c.p.DeniesKBWrite() != c.kb ||
			c.p.ConfirmsOutbound() != c.confirms || c.p.DeniesMainRead() != c.main {
			t.Errorf("%s: a switch reads wrong: %+v", c.name, c.p)
		}
		if got := c.p.Strictness(); got != c.strictness {
			t.Errorf("%s: strictness %d, want %d", c.name, got, c.strictness)
		}
		if c.p.BlocksTaskTransfer() != c.transfer || c.p.BlocksTaskTransfer(false) != c.transfer || c.p.BlocksTaskTransfer(true) != c.transferToMain {
			t.Errorf("%s: task transfer blocked wrong", c.name)
		}
		if got := c.p.BlocksThread(); got != c.blockThread {
			t.Errorf("%s: thread blocked %v, want %v", c.name, got, c.blockThread)
		}
	}
}
