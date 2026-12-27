package owneraction

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/archguard/domainrules"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// The domain rules for this package and the code that imports it (docs/server/architecture.md "Domain model").
func TestDomainRules(t *testing.T) { domainrules.Check(t) }

// An owner action answers only in the channel it was issued in: a card's press that card alone, a message only a
// kind of card the channel takes a typed answer for; once, within its time (#5011).
func TestOwnerActionIsBoundToItsCardAndChannel(t *testing.T) {
	const plugin = "ext-chat"
	press := func(l *Ledger) string { return l.Press(channel.Feishu, "ix_card") }
	feishuMessage := func(l *Ledger) string { return l.Message(channel.Feishu, proto.IxQuestion) }
	pluginMessage := func(l *Ledger) string { return l.Message(plugin, channel.TypedAnswerKinds...) }
	type take struct{ channel, interaction, kind string }
	cases := []struct {
		name  string
		issue func(*Ledger) string
		take  take
		ok    bool
	}{
		{"the press, its card", press, take{channel.Feishu, "ix_card", proto.IxPlan}, true},
		{"the press, another card", press, take{channel.Feishu, "ix_other", proto.IxPlan}, false},
		{"the press, another channel", press, take{plugin, "ix_card", proto.IxPlan}, false},
		{"the press, no channel", press, take{"", "ix_card", proto.IxPlan}, false},
		{"a Feishu message, a question", feishuMessage, take{channel.Feishu, "ix_q", proto.IxQuestion}, true},
		{"a Feishu message, a plan", feishuMessage, take{channel.Feishu, "ix_plan", proto.IxPlan}, false},
		{"a Feishu message, a permission", feishuMessage, take{channel.Feishu, "ix_perm", proto.IxPermission}, false},
		{"a Feishu message, a terminal", feishuMessage, take{channel.Feishu, "ix_screen", proto.IxScreen}, false},
		{"a Feishu message, no kind", feishuMessage, take{channel.Feishu, "ix_q", ""}, false},
		{"a Feishu message, no card", feishuMessage, take{channel.Feishu, "", proto.IxQuestion}, false},
		{"a Feishu message, another channel", feishuMessage, take{plugin, "ix_q", proto.IxQuestion}, false},
		{"a plugin message, a plan", pluginMessage, take{plugin, "ix_plan", proto.IxPlan}, true},
		{"a plugin message, a form", pluginMessage, take{plugin, "ix_form", proto.IxElicitation}, false},
		{"a plugin message, in Feishu", pluginMessage, take{channel.Feishu, "ix_plan", proto.IxPlan}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := &Ledger{}
			a := c.issue(l)
			err := l.Take(a, c.take.channel, c.take.interaction, c.take.kind, time.Time{})
			if c.ok != (err == nil) || err != nil && !errors.Is(err, ErrNone) {
				t.Fatalf("take %+v: %v", c.take, err)
			}
			if !c.ok {
				return
			}
			if err := l.Take(a, c.take.channel, c.take.interaction, c.take.kind, time.Time{}); !errors.Is(err, ErrNone) {
				t.Fatalf("used twice: %v", err)
			}
		})
	}
	t.Run("expired", func(t *testing.T) {
		l := &Ledger{}
		a := press(l)
		l.mu.Lock()
		x := l.actions[a]
		x.expires = time.Now().Add(-time.Second)
		l.actions[a] = x
		l.mu.Unlock()
		if err := l.Take(a, channel.Feishu, "ix_card", proto.IxPlan, time.Time{}); !errors.Is(err, ErrNone) {
			t.Fatalf("an expired action: %v", err)
		}
	})
	t.Run("unknown", func(t *testing.T) {
		l := &Ledger{}
		if err := l.Take("oa_000000000000000000000000", channel.Feishu, "ix_card", proto.IxPlan, time.Time{}); !errors.Is(err, ErrNone) {
			t.Fatalf("an action never issued: %v", err)
		}
	})
}

// The strict proof exchange returns the authenticated event once, while the
// legacy question capability still cannot resolve a permission card.
func TestOwnerApprovalProofIsExactAndOneUse(t *testing.T) {
	original := assistantwire.OwnerApprovalProof{MessageID: "om_reply", ParentID: "om_card", ChatID: "oc_owner", Text: "发"}
	for _, tc := range []struct {
		name        string
		channel     string
		interaction string
		kind        string
		mutate      func(*assistantwire.OwnerApprovalProof)
	}{
		{name: "valid", channel: channel.Feishu, interaction: "ix_perm", kind: proto.IxPermission},
		{name: "wrong channel", channel: "ext-chat", interaction: "ix_perm", kind: proto.IxPermission},
		{name: "legacy question kind", channel: channel.Feishu, interaction: "ix_perm", kind: proto.IxQuestion},
		{name: "message", channel: channel.Feishu, interaction: "ix_perm", kind: proto.IxPermission, mutate: func(p *assistantwire.OwnerApprovalProof) { p.MessageID = "om_other" }},
		{name: "parent", channel: channel.Feishu, interaction: "ix_perm", kind: proto.IxPermission, mutate: func(p *assistantwire.OwnerApprovalProof) { p.ParentID = "om_other" }},
		{name: "chat", channel: channel.Feishu, interaction: "ix_perm", kind: proto.IxPermission, mutate: func(p *assistantwire.OwnerApprovalProof) { p.ChatID = "oc_other" }},
		{name: "text", channel: channel.Feishu, interaction: "ix_perm", kind: proto.IxPermission, mutate: func(p *assistantwire.OwnerApprovalProof) { p.Text = "同意" }},
		{name: "missing parent", channel: channel.Feishu, interaction: "ix_perm", kind: proto.IxPermission, mutate: func(p *assistantwire.OwnerApprovalProof) { p.ParentID = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &Ledger{}
			action := l.Reply(channel.Feishu, original)
			expected := original
			if tc.mutate != nil {
				tc.mutate(&expected)
			}
			proof, err := l.TakeApproval(action, tc.channel, tc.interaction, tc.kind, expected)
			wantOK := tc.name == "valid"
			if wantOK {
				if err != nil || proof != original {
					t.Fatalf("valid proof = %+v, %v", proof, err)
				}
				if _, err := l.TakeApproval(action, tc.channel, tc.interaction, tc.kind, expected); !errors.Is(err, ErrNone) {
					t.Fatalf("proof used twice: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrNone) {
				t.Fatalf("mismatched proof: %v", err)
			}
			// A failed comparison does not consume the owner's action.
			if proof, err := l.TakeApproval(action, channel.Feishu, "ix_perm", proto.IxPermission, original); err != nil || proof != original {
				t.Fatalf("original proof after rejection = %+v, %v", proof, err)
			}
		})
	}
}

// The action of a press on a card with buttons answers the one asking whose token was pressed: not the question that
// took its number later, another card, another channel or another kind; once, within its time.
func TestCardActionIsBoundToItsAsking(t *testing.T) {
	const chat = "examplechat"
	at := time.Date(2026, 1, 2, 3, 4, 5, 678, time.UTC)
	token := channel.AskToken(chat, "ix_card", at)
	type asked struct {
		channel, interaction, kind string
		at                         time.Time
	}
	own := asked{chat, "ix_card", proto.IxPermission, at}
	take := func(l *Ledger, action string, a asked) error {
		return l.Take(action, a.channel, a.interaction, a.kind, a.at)
	}
	for name, other := range map[string]asked{
		"the same number asked again": {chat, "ix_card", proto.IxPermission, at.Add(time.Nanosecond)},
		"another card":                {chat, "ix_other", proto.IxPermission, at},
		"another channel":             {"otherchat", "ix_card", proto.IxPermission, at},
		"no channel":                  {"", "ix_card", proto.IxPermission, at},
		"a kind without buttons":      {chat, "ix_card", proto.IxElicitation, at},
		"no kind":                     {chat, "ix_card", "", at},
		"no time":                     {chat, "ix_card", proto.IxPermission, time.Time{}},
	} {
		t.Run(name, func(t *testing.T) {
			l := &Ledger{}
			action := l.CardPress(chat, token)
			if err := take(l, action, other); !errors.Is(err, ErrNone) {
				t.Fatalf("taken: %v", err)
			}
			if err := take(l, action, own); err != nil {
				t.Fatalf("its own card after that: %v", err)
			}
			if err := take(l, action, own); !errors.Is(err, ErrNone) {
				t.Fatalf("used twice: %v", err)
			}
		})
	}
	t.Run("expired", func(t *testing.T) {
		l := &Ledger{}
		action := l.CardPress(chat, token)
		l.mu.Lock()
		a := l.actions[action]
		a.expires = time.Now().Add(-time.Second)
		l.actions[action] = a
		l.mu.Unlock()
		if err := take(l, action, own); !errors.Is(err, ErrNone) {
			t.Fatalf("taken: %v", err)
		}
	})
	t.Run("no token", func(t *testing.T) {
		l := &Ledger{}
		if action := l.CardPress(chat, ""); action != "" || take(l, action, own) == nil {
			t.Fatalf("action %q for no card", action)
		}
	})
	t.Run("pressed twice at once", func(t *testing.T) {
		l := &Ledger{}
		action := l.CardPress(chat, token)
		var taken atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				if take(l, action, own) == nil {
					taken.Add(1)
				}
			})
		}
		wg.Wait()
		if taken.Load() != 1 {
			t.Fatalf("taken %d times", taken.Load())
		}
	})
}
