package supervisequeue

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Whoever adds a kind says what shows that one was dealt with. The ones here are looked at again too, but that does not say whether their
// supervisor did anything about them; for every other kind the signal is the state itself, or an Agent at work again answers it.
func TestEverySupervisionKindSaysWhatSettlesIt(t *testing.T) {
	followedUp := []string{"check", "failed", "inbox", "leader_stuck", "mergetrain_turn", "owner_cannot_answer", "owner_words", "park_decided", "pr_merged", "recovered",
		"report", "started"}
	files, err := filepath.Glob("../*.go")
	if err != nil {
		t.Fatal(err)
	}
	constant, kinds := regexp.MustCompile(`\bsig[A-Z]\w*\s*=\s*"([a-z_]+)"`), []string{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range constant.FindAllSubmatch(src, -1) {
			kinds = append(kinds, string(m[1]))
		}
	}
	if len(kinds) < 50 {
		t.Fatalf("found %d kinds in the assistant's source", len(kinds))
	}
	for _, kind := range kinds {
		if listed := slices.Contains(followedUp, kind); listed != (SettledBy(kind, false, false) == ByFollowUp()) {
			t.Errorf("%s: SettledBy says %+v, listed here as settled by a follow-up: %v", kind, SettledBy(kind, false, false), listed)
		}
	}
}

func TestASettlementLooksAtWhatCameAfterTheTelling(t *testing.T) {
	told := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	before, after := told.Add(-time.Minute), told.Add(time.Minute)
	for name, c := range map[string]struct {
		by    Settlement
		wrote bool
		agent proto.Session
		want  bool
	}{
		"nothing since":                   {ByWork(), false, proto.Session{State: proto.StateIdle, UpdatedAt: after, Work: &proto.WorkState{TurnAt: before}}, false},
		"at work, and nothing moved":      {ByWork(), false, proto.Session{State: proto.StateWorking, UpdatedAt: before}, false},
		"at work again":                   {ByWork(), false, proto.Session{State: proto.StateWorking, UpdatedAt: after}, true},
		"a turn ended":                    {ByWork(), false, proto.Session{State: proto.StateIdle, Work: &proto.WorkState{TurnAt: after}}, true},
		"an error cut that turn off":      {ByWork(), false, proto.Session{State: proto.StateIdle, Work: &proto.WorkState{TurnAt: after}, TurnError: "overloaded"}, false},
		"an Assistant's turn ended":       {ByWork(), false, proto.Session{Assistant: true, State: proto.StateIdle, UpdatedAt: after}, true},
		"an Assistant's turn was cut off": {ByWork(), false, proto.Session{Assistant: true, State: proto.StateIdle, UpdatedAt: after, TurnError: "overloaded"}, false},
		"an Assistant did nothing":        {ByWork(), false, proto.Session{Assistant: true, State: proto.StateIdle, UpdatedAt: before}, false},
		"its supervisor wrote to it":      {ByWork(), true, proto.Session{}, true},
		"work does not answer a question": {ByFollowUp(), false, proto.Session{State: proto.StateWorking, UpdatedAt: after}, false},
		"an answer does":                  {ByFollowUp(), true, proto.Session{}, true},
		"a state that lasts":              {ByState(), true, proto.Session{State: proto.StateWorking, UpdatedAt: after}, false},
	} {
		if got := c.by.Settled(false, c.wrote, []proto.Session{c.agent}, "", "", told); got != c.want {
			t.Errorf("%s: settled %v, want %v", name, got, c.want)
		}
	}
}

// Of a task's Agents, the one a signal names settles it. What another one does counts once that one is not among them any more, or when
// the signal names none.
func TestASettlementLooksAtTheAgentTheSignalNames(t *testing.T) {
	told := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	agent := func(id string, state string, at time.Time) proto.Session {
		return proto.Session{MachineID: "box", SessionID: id, State: state, UpdatedAt: at}
	}
	stopped, moved, other := agent("a", proto.StateIdle, told.Add(-time.Minute)), agent("a", proto.StateIdle, told.Add(time.Minute)), agent("b", proto.StateWorking, told.Add(time.Minute))
	moved.TurnError = "overloaded"
	for name, c := range map[string]struct {
		by              Settlement
		reviewed, wrote bool
		agents          []proto.Session
		session         string
		want            bool
	}{
		"another one works":                          {ByWork(), false, false, []proto.Session{stopped, other}, "a", false},
		"its supervisor wrote to another one":        {ByWork(), false, true, []proto.Session{stopped, other}, "a", false},
		"or answered another one":                    {ByFollowUp(), false, true, []proto.Session{stopped, other}, "a", false},
		"it was written to, and moved":               {ByFollowUp(), false, true, []proto.Session{moved, other}, "a", true},
		"the task was reviewed":                      {ByFollowUp(), true, true, []proto.Session{stopped, other}, "a", true},
		"it is not one of them now, another one is":  {ByWork(), false, false, []proto.Session{other}, "a", true},
		"it was about all of them, and one is at it": {ByWork(), false, false, []proto.Session{stopped, other}, "", true},
	} {
		if got := c.by.Settled(c.reviewed, c.wrote, c.agents, "box", c.session, told); got != c.want {
			t.Errorf("%s: settled %v, want %v", name, got, c.want)
		}
	}
}
