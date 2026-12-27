package taskapp

import (
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestReportedWaitClockIsConservative(t *testing.T) {
	loc := time.FixedZone("local", 8*3600)
	now := time.Date(2026, 12, 1, 21, 0, 0, 0, loc)
	for _, tc := range []struct {
		text string
		ok   bool
	}{
		{"需主对话在 21:50 后读回完整 1 小时窗口", true}, // i18n-ignore: reproduces Agent input.
		{"Wait until 21:50 for the supervisor to verify", true}, {"Waiting for a reply", false},
		{"Wait until 20:50", false}, {"Wait between 21:10 and 21:50", false}, {"Wait 21:10,21:50", false}, {"Build finished at 21:50", false}, {"Wait 1 hour", false},
		{"Wait until 21:50:30", false}, {"Wait until 2026-12-02 21:50", false},
	} {
		at, ok := ReportedWaitDeadline(tc.text, now, loc)
		if ok != tc.ok || ok && at.In(loc).Format("15:04") != "21:50" {
			t.Errorf("%q: %v %v", tc.text, at, ok)
		}
	}
}

func TestReportedWaitIntentRejectsEmptyAndKeywordSubstrings(t *testing.T) {
	for _, text := range []string{"", "a", "it", "ai", "un", "er", "对话", "主对话", "で"} { // i18n-ignore: multilingual test inputs
		if ReportedWaitIntent(text) {
			t.Errorf("ReportedWaitIntent(%q) = true, want false", text)
		}
	}
	for _, text := range []string{"Wait for CI", "recheck after 10:00", "until tomorrow", "需主对话处理", "等通知"} { // i18n-ignore: multilingual test inputs
		if !ReportedWaitIntent(text) {
			t.Errorf("ReportedWaitIntent(%q) = false, want true", text)
		}
	}
}

func TestRapidReportedWaitIntentMatchesOnlyFullKeywords(t *testing.T) {
	keywords := []string{"wait", "until", "after", "等", "待", "需主对话", "まで", "以降"} // i18n-ignore: wait keywords
	substrings := []string{"", "w", "ai", "it", "un", "til", "af", "er", "主", "对话", "主对话", "ま", "で", "以", "降", "done"}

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
		if got := ReportedWaitIntent(sample); got != want {
			rt.Fatalf("ReportedWaitIntent(%q) = %v, want %v", sample, got, want)
		}
	})
}
