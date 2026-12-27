package parkwatch

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestDeploymentCommitRequiresUnambiguousBinding(t *testing.T) {
	commit := strings.Repeat("a", 40)
	valid := "Wait for local_hub deployment of nwverse/persona to contain commit " + commit
	for _, tc := range []struct {
		name, text string
		want       bool
	}{
		{"explicit local commit", valid, true},
		{"short commit", strings.Replace(valid, commit, commit[:8], 1), false},
		{"different repository", strings.Replace(valid, "nwverse/persona", "example/other", 1), false},
		{"different environment", strings.Replace(valid, "local_hub", "remote_hub", 1), false},
		{"ambiguous commits", valid + " or " + strings.Repeat("b", 40), false},
		{"ambiguous repositories", valid + " and example/other", false},
		{"own unfinished work", "Wait while I will deploy local_hub nwverse/persona to contain commit " + commit, false},
		{"owner approval", "Wait for user approval before local_hub deployment of nwverse/persona can contain commit " + commit, false},
		{"not a wait", "The local_hub deployment of nwverse/persona contains commit " + commit, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := DeploymentCommit(tc.text, false, false); ok != tc.want || ok && got != commit {
				t.Fatalf("binding=%q, found=%t, want=%t", got, ok, tc.want)
			}
		})
	}
}

func TestWaitIntentRejectsEmptyAndKeywordSubstrings(t *testing.T) {
	for _, text := range []string{"", "a", "it", "ai", "un", "er", "对话", "主对话", "で"} { // i18n-ignore: multilingual test inputs
		if WaitIntent(text) {
			t.Errorf("WaitIntent(%q) = true, want false", text)
		}
	}
	for _, text := range []string{"Wait for CI", "recheck after 10:00", "until tomorrow", "需主对话处理", "等通知"} { // i18n-ignore: multilingual test inputs
		if !WaitIntent(text) {
			t.Errorf("WaitIntent(%q) = false, want true", text)
		}
	}
}

func TestExistingAnswerProducesValidJSON(t *testing.T) {
	until := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	id := "todo-\x07-\x1b-\"quote\""
	got := ExistingAnswer(id, until, false)
	if !json.Valid([]byte(got)) {
		t.Fatalf("ExistingAnswer returned invalid JSON: %q", got)
	}
	var parsed struct {
		OK          bool   `json:"ok"`
		TodoID      string `json:"todo_id"`
		Until       string `json:"until"`
		State       string `json:"state"`
		Instruction string `json:"instruction"`
	}
	if err := json.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatalf("Unmarshal ExistingAnswer: %v", err)
	}
	if !parsed.OK || parsed.TodoID != id || parsed.Until != until.Format(time.RFC3339) || parsed.State != "already_waiting" {
		t.Fatalf("parsed ExistingAnswer = %+v, want todo_id=%q", parsed, id)
	}
}

func TestRapidWaitIntentAndExistingAnswer(t *testing.T) {
	keywords := []string{"wait", "until", "after", "等", "待", "需主对话", "まで", "以降"} // i18n-ignore: wait keywords
	substrings := []string{"", "w", "ai", "it", "un", "til", "af", "er", "主", "对话", "主对话", "ま", "で", "以", "降", "done", "ok"}
	until := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	rapid.Check(t, func(rt *rapid.T) {
		var sample string
		if rapid.Bool().Draw(rt, "pick_substring") {
			sample = rapid.SampledFrom(substrings).Draw(rt, "sub")
		} else {
			sample = rapid.String().Draw(rt, "arbitrary")
		}
		lower := strings.ToLower(sample)
		want := false
		for _, kw := range keywords {
			if strings.Contains(lower, kw) {
				want = true
				break
			}
		}
		if got := WaitIntent(sample); got != want {
			rt.Fatalf("WaitIntent(%q) = %v, want %v", sample, got, want)
		}

		id := rapid.String().Draw(rt, "todo_id")
		out := ExistingAnswer(id, until, false)
		var decoded struct {
			OK     bool   `json:"ok"`
			TodoID string `json:"todo_id"`
			State  string `json:"state"`
		}
		if err := json.Unmarshal([]byte(out), &decoded); err != nil {
			rt.Fatalf("ExistingAnswer(%q) produced invalid JSON %q: %v", id, out, err)
		}
		if !decoded.OK || decoded.TodoID != id || decoded.State != "already_waiting" {
			rt.Fatalf("ExistingAnswer(%q) decoded %+v", id, decoded)
		}
	})
}
