package hooks

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestDecidePermissionBlocksSessionGrantForVisitorReadOnlyAndLiveTransitions(t *testing.T) {
	shortGrace(t)
	always := proto.Resolution{Allow: new(true), Always: true}

	cases := []struct {
		name  string
		now   permissionFacts
		later permissionFacts
	}{
		{"visitor_now_and_later", permissionFacts{visitor: true}, permissionFacts{visitor: true}},
		{"readonly_now_and_later", permissionFacts{readOnly: true}, permissionFacts{readOnly: true}},
		{"became_guest_while_asking", permissionFacts{}, permissionFacts{guest: true}},
		{"became_visitor_while_asking", permissionFacts{}, permissionFacts{visitor: true}},
		{"became_assistant_while_asking", permissionFacts{}, permissionFacts{assistant: true}},
		{"became_readonly_while_asking", permissionFacts{}, permissionFacts{readOnly: true}},
		{"became_tainted_while_asking", permissionFacts{}, permissionFacts{tainted: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := permissionAnswers{
				tool:     "Bash",
				now:      tc.now,
				later:    tc.later,
				res:      always,
				answered: true,
			}
			d, err, _ := a.run()
			if err != nil {
				t.Fatalf("DecidePermission returned error: %v", err)
			}
			if got := printPermission(d); got != "allow" {
				t.Fatalf("DecidePermission(%s) = %q, want one-shot \"allow\" (no session-wide addRules grant)", tc.name, got)
			}
		})
	}
}

func TestRapidSessionGrantForbiddenForRestrictedSessions(t *testing.T) {
	shortGrace(t)
	rapid.Check(t, func(t *rapid.T) {
		drawFacts := func(prefix string) permissionFacts {
			return permissionFacts{
				assistant: rapid.Bool().Draw(t, prefix+"_assistant"),
				inbox:     rapid.Bool().Draw(t, prefix+"_inbox"),
				guest:     rapid.Bool().Draw(t, prefix+"_guest"),
				visitor:   rapid.Bool().Draw(t, prefix+"_visitor"),
				readOnly:  rapid.Bool().Draw(t, prefix+"_readOnly"),
				tainted:   rapid.Bool().Draw(t, prefix+"_tainted"),
			}
		}
		now := drawFacts("now")
		later := drawFacts("later")
		tool := rapid.SampledFrom([]string{"Bash", "Edit", "Read"}).Draw(t, "tool")
		a := permissionAnswers{
			tool:     tool,
			now:      now,
			later:    later,
			res:      proto.Resolution{Allow: new(true), Always: true},
			answered: true,
		}
		d, err, _ := a.run()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		got := printPermission(d)
		restricted := now.assistant || now.guest || later.guest || later.visitor || later.assistant || later.tainted || later.readOnly
		if restricted && got == "allow for the session "+tool {
			t.Fatalf("restricted session (now=%+v later=%+v) received session-wide grant %q", now, later, got)
		}
		if !restricted && got != "allow for the session "+tool {
			t.Fatalf("unrestricted session (now=%+v later=%+v) got %q, want session grant", now, later, got)
		}
	})
}
