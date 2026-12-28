package channel

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// A permission reply may carry the reason after a colon. Only a deny word, a colon (half- or full-width, spaces
// before it allowed) and a non-empty reason are taken; the reason is text for the agent, never parsed.
func TestDenyReasonAfterColon(t *testing.T) {
	cases := map[string]string{
		"deny: use the other file":             "use the other file",
		"Deny：use the other file":              "use the other file",
		"deny :use the other file":             "use the other file",
		"  deny: use the other file  ":         "use the other file",
		"拒绝: 换一个方案":                            "换一个方案",
		"拒绝：换一个方案":                             "换一个方案",
		"拒绝 : 换一个方案":                           "换一个方案",
		"不要：先别动这个文件":                           "先别动这个文件",
		"取消：先别删":                               "先别删",
		"拒否：別のファイルを使う":                         "別のファイルを使う",
		"deny: rm -rf /tmp/x; $(do-something)": "rm -rf /tmp/x; $(do-something)",
	}
	for text, want := range cases {
		got, ok := denyWithReason(text)
		if !ok {
			t.Errorf("denyWithReason(%q) = false, want %q", text, want)
			continue
		}
		if got != want {
			t.Errorf("denyWithReason(%q) = %q, want %q", text, got, want)
		}
	}
}

// Anything but a colon separator is ordinary text: a comma, a space, a newline or no separator at all must not turn
// a sentence that begins with a deny word into an answer (the words "no"/"不要" are common inside such sentences).
func TestDenyReasonNeedsColon(t *testing.T) {
	for _, text := range []string{
		"deny?", "拒绝了吗", "拒绝？", "no?",
		"no, use the other file", "no，use the other file",
		"不要，换一个方案", "不要,换一个方案",
		"deny reason", "拒绝 换方案",
		"deny\nuse the other file", "不要\n换方案",
		"拒绝：", "deny:", "deny:   ", "拒绝: ",
	} {
		if _, ok := denyWithReason(text); ok {
			t.Errorf("denyWithReason(%q) = true, want false", text)
		}
		if ReadsAsAnswer(&Ask{Kind: proto.IxPermission}, text) {
			t.Errorf("ReadsAsAnswer(permission, %q) = true, want false", text)
		}
		if r, done, _ := ReadAnswer(i18n.En, &Ask{Kind: proto.IxPermission}, text); done {
			t.Errorf("ReadAnswer(permission, %q) resolved %+v; want another prompt", text, r)
		}
	}
}

// A colon after an allow word never carries an answer: every allow spelling, in any language, followed by anything
// is still not an answer to the card.
func TestAllowWordWithTextNeverAnswers(t *testing.T) {
	for _, word := range yes {
		for _, tail := range []string{": go ahead", "：同意", ", whatever", " continue", "\nnext step"} {
			text := word + tail
			if _, done, _ := ReadAnswer(i18n.En, &Ask{Kind: proto.IxPermission}, text); done {
				t.Errorf("allow %q followed by %q was taken as an answer", word, tail)
			}
			if ReadsAsAnswer(&Ask{Kind: proto.IxPermission}, text) {
				t.Errorf("ReadsAsAnswer(permission, %q) = true", text)
			}
		}
	}
}

// Rapid property test over every allow spelling and a broad set of tails: an allow word plus text is never an answer,
// and only a deny word plus an optional space, a colon (half- or full-width), optional spaces and a non-empty reason
// is one. Commas, spaces and newlines do not count as the separator.
func TestRapidOnlyDenyWithColonReasonAnswers(t *testing.T) {
	colons := []string{":", "："}
	before := []string{"", " "}
	after := []string{"", " ", "  "}
	tails := []string{"x", " use the other file", "换方案"}
	nonColonSeps := []string{",", "，", " ", "\n", "\t"}
	rapid.Check(t, func(rt *rapid.T) {
		word := rapid.SampledFrom(append(append([]string{}, yes...), no...)).Draw(rt, "word")
		isAllow := slices.Contains(yes, word)

		// A colon separator: answer only for a deny word with a non-empty reason.
		if rapid.Bool().Draw(rt, "colon") {
			text := word + rapid.SampledFrom(before).Draw(rt, "before") +
				rapid.SampledFrom(colons).Draw(rt, "colon") +
				rapid.SampledFrom(after).Draw(rt, "after") +
				rapid.SampledFrom(tails).Draw(rt, "tail")
			_, got := denyWithReason(text)
			want := !isAllow
			if got != want {
				rt.Fatalf("denyWithReason(%q) = %v, want %v", text, got, want)
			}
			if _, done, _ := ReadAnswer(i18n.En, &Ask{Kind: proto.IxPermission}, text); done != want {
				rt.Fatalf("ReadAnswer(permission, %q) done=%v, want %v", text, done, want)
			}
			if ReadsAsAnswer(&Ask{Kind: proto.IxPermission}, text) != want {
				rt.Fatalf("ReadsAsAnswer(permission, %q) mismatch", text)
			}
			return
		}

		// No colon: whatever follows (comma, space, newline, nothing) is ordinary text.
		sep := rapid.SampledFrom(nonColonSeps).Draw(rt, "separator")
		text := word + sep + rapid.SampledFrom(tails).Draw(rt, "tail")
		if _, got := denyWithReason(text); got {
			rt.Fatalf("denyWithReason(%q) = true without a colon", text)
		}
		if _, done, _ := ReadAnswer(i18n.En, &Ask{Kind: proto.IxPermission}, text); done {
			rt.Fatalf("ReadAnswer(permission, %q) resolved without a colon", text)
		}
		if ReadsAsAnswer(&Ask{Kind: proto.IxPermission}, text) {
			rt.Fatalf("ReadsAsAnswer(permission, %q) = true without a colon", text)
		}
	})
}

// A plain deny keeps its exact behavior: no reason field.
func TestBareDenyHasNoReason(t *testing.T) {
	for _, text := range []string{"deny", "拒绝", "拒否", "no"} {
		r, done, again := ReadAnswer(i18n.En, &Ask{Kind: proto.IxPermission}, text)
		if !done || r.Allow == nil || *r.Allow || r.Message != "" {
			t.Fatalf("%q: done=%v %+v again=%q", text, done, r, again)
		}
	}
}

// RefusedTyped (a button channel) lets only a typed deny-with-reason through; a bare allow/deny, an empty reason and
// comma sentences keep pointing at the buttons. The app and terminal refusals stay blocked regardless of a reason.
func TestReadAnswerRefusedTypedOnlyDenyReason(t *testing.T) {
	const reason = "use the other file"
	cases := []struct {
		refused string
		text    string
		want    bool // resolved
		msg     string
	}{
		{RefusedTyped, "deny: " + reason, true, reason},
		{RefusedTyped, "拒绝：换方案", true, "换方案"},
		{RefusedTyped, "deny", false, ""},
		{RefusedTyped, "allow", false, ""},
		{RefusedTyped, "deny:", false, ""},
		{RefusedTyped, "no, use the other file", false, ""},
		{refusedInApp, "deny: " + reason, false, ""},
		{refusedInTerminal, "deny: " + reason, false, ""},
	}
	for _, tc := range cases {
		a := &Ask{Kind: proto.IxPermission, Refused: tc.refused}
		r, done, again := ReadAnswer(i18n.En, a, tc.text)
		if done != tc.want {
			t.Errorf("%s %q: done=%v, want %v (again=%q, r=%+v)", tc.refused, tc.text, done, tc.want, again, r)
			continue
		}
		if tc.want && (r.Allow == nil || *r.Allow || r.Message != tc.msg) {
			t.Errorf("%s %q: %+v, want deny with message %q", tc.refused, tc.text, r, tc.msg)
		}
		if !tc.want && again == "" {
			t.Errorf("%s %q: expected where-to-answer text", tc.refused, tc.text)
		}
	}
}

// IsApprovalWord stays whole-word only: a deny reason is not a bare approval/deny word, so voice routing is unchanged.
func TestDenyReasonIsNotApprovalWord(t *testing.T) {
	for _, text := range []string{"deny: reason", "拒绝：理由", "no, use the other file"} {
		if IsApprovalWord(text) {
			t.Errorf("IsApprovalWord(%q) = true, want false", text)
		}
	}
}
