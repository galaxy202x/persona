package codexresume_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexresume"
	"github.com/nwverse/persona/server/internal/prompts"
)

func turn(id, status string, texts ...string) codexresume.Turn {
	return codexresume.NewTurn(id, status, texts)
}

func TestPlanTargetCountsUserInputsFromTheEnd(t *testing.T) {
	after := 3
	turns := []codexresume.Turn{
		turn("a", "completed", "repeat"),
		turn("b", "completed", "image follows", ""),
		turn("c", "completed", "repeat"),
		turn("d", "completed", "last"),
	}
	idx, prompt, err := codexresume.PlanTarget(turns, codexresume.NewOptions("re peat", 2, &after))
	if err != nil || idx != 0 || prompt != "repeat" {
		t.Fatalf("target %d %q %v", idx, prompt, err)
	}
	after = 4 // with the one that came into turn b
	if _, _, err := codexresume.PlanTarget(turns, codexresume.NewOptions("repeat", 2, &after)); err == nil {
		t.Fatal("a moved message was accepted")
	}
}

func TestPlanTargetRejectsMidTurnAndBusy(t *testing.T) {
	if _, _, err := codexresume.PlanTarget(
		[]codexresume.Turn{turn("a", "completed", "initial", "steer")},
		codexresume.NewOptions("steer", 1, nil),
	); err == nil {
		t.Fatal("rewound across an earlier input in the same turn")
	}
	if _, _, err := codexresume.PlanTarget(
		[]codexresume.Turn{turn("a", "inProgress", "repeat")},
		codexresume.NewOptions("repeat", 1, nil),
	); err == nil {
		t.Fatal("rewound during an unfinished turn")
	}
}

// Whoever counts the messages that came into running turns too may mean another turn: then nothing is gone back to. A message that
// moved is told as such, also when a steered one has its words.
func TestPlanTargetNeverGuessesTheTurn(t *testing.T) {
	turns := []codexresume.Turn{turn("a", "completed", "go on"), turn("b", "completed", "go on", "go on")}
	one, two, seven := 1, 2, 7
	for name, tc := range map[string]struct {
		occurrence int
		after      *int
		turn       int
		code       string
	}{
		"the first of b, as the apps count": {occurrence: 1, after: new(int), turn: 1},
		"the first of a, or of b":           {occurrence: 2, after: &one, code: codexresume.CodeUnsupported},
		"no count, a's or the steered one":  {occurrence: 2, code: codexresume.CodeUnsupported},
		"more than there are":               {occurrence: 3, after: &two, code: codexresume.CodeUnsupported},
		"moved":                             {occurrence: 1, after: &seven, code: codexresume.CodeMismatch},
	} {
		got, _, err := codexresume.PlanTarget(turns, codexresume.NewOptions("go on", tc.occurrence, tc.after))
		if codeOf(err) != tc.code || err == nil && got != tc.turn {
			t.Errorf("%s: turn %d, %v", name, got, err)
		}
	}
}

func TestResumeLauncherStaysInTheHome(t *testing.T) {
	cases := []struct {
		launcher string
		argv     []string
		found    bool
		remote   bool
		want     string
	}{
		{"", nil, false, false, "codex"},
		{"claude", nil, false, false, "codex"},
		{"cx", []string{"codex", "-m", "gpt-6"}, true, false, "cx"},
		{"rem", []string{"codex", "--remote", "ws://x"}, true, true, "codex"},
		{"home", []string{"CODEX_HOME=/else", "codex"}, true, false, "codex"},
		{"nope", nil, false, false, "codex"},
	}
	for _, tc := range cases {
		if got := codexresume.ResumeLauncher(tc.launcher, tc.argv, tc.found, tc.remote); got != tc.want {
			t.Errorf("%q: %q want %q", tc.launcher, got, tc.want)
		}
	}
}

// Persona's word on a refused action is no message of the user's in a turn. The same words with another id are, and so are an older
// version's when they open the turn.
func TestUserTextsLeavePersonasWordsOut(t *testing.T) {
	older := prompts.RenderRefused("Blocked by task boundary_constraints (write_denied): writes are off.")
	raw, _ := json.Marshal([]map[string]any{
		{"type": "userMessage", "content": []map[string]string{{"type": "text", "text": older}}},
		{"type": "userMessage", "clientId": prompts.RefusalID + "t:c", "content": []map[string]string{{"type": "text", "text": "Read only."}}},
		{"type": "userMessage", "clientId": nil, "content": []map[string]string{{"type": "text", "text": older}}},
		{"type": "userMessage", "clientId": "app-1", "content": []map[string]string{{"type": "text", "text": older}}},
	})
	var items codexresume.Items
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	if got := items.UserTexts(); len(got) != 2 || got[0] != older || got[1] != older {
		t.Fatalf("%q", got)
	}
}
