package botcard

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestReadCommand(t *testing.T) {
	for _, c := range []struct {
		in, rest string
		ok       bool
	}{
		{"/read what broke", "what broke", true},
		{"/read", "", true},
		{"  /READ\n近两天的告警", "近两天的告警", true}, // i18n-ignore: an owner's words
		{"／read 看看", "看看", true},            // i18n-ignore: the full-width slash and an owner's words
		{"/读群 完整读取后总结", "完整读取后总结", true},    // i18n-ignore: the alias and an owner's words
		{"/读群", "", true},                   // i18n-ignore: the alias
		{"/reader", "", false},
		{"/读群聊", "", false}, // i18n-ignore: not the alias
		{"read this", "", false},
		{"/ai read", "", false},
		{"/", "", false},
		{"", "", false},
	} {
		rest, ok := ReadCommand(c.in)
		if rest != c.rest || ok != c.ok {
			t.Errorf("ReadCommand(%q) = %q, %v; want %q, %v", c.in, rest, ok, c.rest, c.ok)
		}
	}
}

func TestNewTaskWordsHandlesLeadingWhitespace(t *testing.T) {
	for _, tc := range []struct {
		in       string
		wantText string
		wantOK   bool
	}{
		{"--task fix login", "fix login", true},
		{"  --task fix login", "fix login", true},
		{"\t--task", "", true},
		{"\u3000--task\nline 1\nline 2", "line 1\nline 2", true},
		{"  --task   ", "", true},
		{"  --tasked fix", "  --tasked fix", false},
		{"plain message", "plain message", false},
		{"   ", "   ", false},
	} {
		got, ok := NewTaskWords(tc.in)
		if got != tc.wantText || ok != tc.wantOK {
			t.Errorf("NewTaskWords(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.wantText, tc.wantOK)
		}
	}
}

func TestCommandAgentBeforeRanksUnknownStatesLast(t *testing.T) {
	now := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	older := now.Add(-time.Hour)
	newer := now.Add(time.Hour)

	known := []string{proto.StateNeedsYou, proto.StateWorking, proto.StateUnread, proto.StateIdle}
	for _, st := range known {
		a := proto.Session{State: st, UpdatedAt: older}
		b := proto.Session{State: "interrupted", UpdatedAt: newer}
		if !CommandAgentBefore(a, b) {
			t.Fatalf("known state %q should sort before unknown state %q", st, b.State)
		}
		if CommandAgentBefore(b, a) {
			t.Fatalf("unknown state %q must not sort before known state %q", b.State, st)
		}
	}

	empty := proto.Session{State: "", UpdatedAt: newer}
	working := proto.Session{State: proto.StateWorking, UpdatedAt: older}
	if !CommandAgentBefore(working, empty) || CommandAgentBefore(empty, working) {
		t.Fatal("empty state must sort after StateWorking")
	}
}

func TestCommandAgentListedMatchesCaseInsensitively(t *testing.T) {
	sess := proto.Session{
		Title:     "Fix Auth Flow",
		Cwd:       "/work/Backend",
		SpaceName: "CoreInfra",
		State:     proto.StateWorking,
		UpdatedAt: time.Now(),
	}
	for _, q := range []string{"AUTH", "Backend", "CoreInfra", "DevBox"} {
		if !CommandAgentListed(sess, "DevBox-1", q) {
			t.Fatalf("CommandAgentListed refused matching mixed-case query %q", q)
		}
	}
	if CommandAgentListed(sess, "DevBox-1", "NOMATCH") {
		t.Fatal("CommandAgentListed matched unrelated query")
	}
}

func TestRapidReadCommandParserAndAgentOrder(t *testing.T) {
	spaces := []string{"", " ", "  ", "\t", "\n", "\u3000"}
	payloads := []string{"", "fix login", "line 1\nline 2", "--task nested"}
	states := []string{proto.StateNeedsYou, proto.StateWorking, proto.StateUnread, proto.StateIdle, "", "interrupted", "custom"}
	base := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)

	rapid.Check(t, func(rt *rapid.T) {
		lead := rapid.SampledFrom(spaces).Draw(rt, "lead")
		sep := rapid.SampledFrom([]string{" ", "\t", "\n", "\u3000"}).Draw(rt, "sep")
		trail := rapid.SampledFrom(spaces).Draw(rt, "trail")
		body := rapid.SampledFrom(payloads).Draw(rt, "body")

		in := lead + "--task"
		if body != "" {
			in += sep + body
		}
		in += trail
		got, ok := NewTaskWords(in)
		if !ok || got != strings.TrimSpace(body) {
			rt.Fatalf("NewTaskWords(%q) = (%q, %v), want (%q, true)", in, got, ok, strings.TrimSpace(body))
		}

		// Non-whitespace suffix after --task must not match.
		nonMatch := lead + "--taskx " + body
		if got2, ok2 := NewTaskWords(nonMatch); ok2 || got2 != nonMatch {
			rt.Fatalf("NewTaskWords(%q) = (%q, %v), want unchanged false", nonMatch, got2, ok2)
		}

		// Verify CommandAgentBefore is a strict weak ordering (irreflexive, asymmetric, transitive).
		mk := func(label string) proto.Session {
			return proto.Session{
				State:     rapid.SampledFrom(states).Draw(rt, label+"_state"),
				UpdatedAt: base.Add(time.Duration(rapid.IntRange(-10, 10).Draw(rt, label+"_sec")) * time.Second),
			}
		}
		a, b, c := mk("a"), mk("b"), mk("c")
		if CommandAgentBefore(a, a) {
			rt.Fatalf("CommandAgentBefore not irreflexive for %+v", a)
		}
		if CommandAgentBefore(a, b) && CommandAgentBefore(b, a) {
			rt.Fatalf("CommandAgentBefore not asymmetric for %+v and %+v", a, b)
		}
		if CommandAgentBefore(a, b) && CommandAgentBefore(b, c) && !CommandAgentBefore(a, c) {
			rt.Fatalf("CommandAgentBefore not transitive for %+v, %+v, %+v", a, b, c)
		}
		knownRank := map[string]int{proto.StateNeedsYou: 0, proto.StateWorking: 1, proto.StateUnread: 2, proto.StateIdle: 3}
		ra, oka := knownRank[a.State]
		if !oka {
			ra = 4
		}
		rb, okb := knownRank[b.State]
		if !okb {
			rb = 4
		}
		if ra < rb && !CommandAgentBefore(a, b) {
			rt.Fatalf("state %q (rank %d) must sort before %q (rank %d)", a.State, ra, b.State, rb)
		}
	})
}
