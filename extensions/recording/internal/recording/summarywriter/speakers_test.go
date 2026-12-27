package summarywriter_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// seedSpeakers gives testRecID's meeting, transcribed by the hub, a speaker timeline: s1 says lines 1 to 3, s2 lines
// 4 and 5.
func seedSpeakers(t *testing.T, st *fakeStore, change func(speakers map[string]any)) {
	t.Helper()
	speakers := map[string]any{"state": "ready", "quality": "ok", "next": 3, "people": []map[string]any{{"id": "s1"}, {"id": "s2"}}}
	if change != nil {
		change(speakers)
	}
	raw, _ := json.Marshal(map[string]any{
		"transcription": map[string]any{"mode": "hub", "state": "final"}, "speakers": speakers,
	})
	st.mu.Lock()
	defer st.mu.Unlock()
	st.domains[testRecID].parts[kbdoc.DocMeeting] = raw
	if st.aux == nil {
		st.aux = map[string][]byte{}
	}
	st.aux[testRecID+"/speaker_turns.json"] = []byte(`{"run": "final", "source": "hub", "engine": "e", "covered": [[0, 50]],
		"turns": [[0, 30, "s1"], [30, 50, "s2"]]}`)
}

// disputeAnswer is a disagreement whose positions cite lines 2 and 4, held by the speakers the model read.
func disputeAnswer(first, second string) string {
	return strings.Replace(validMinutesAnswer, `"debates": []`, `"debates": [{"question": "要不要保留上限", "status": "open", "positions": [
		{"stance": "保留", "line": 2, "holder": "`+first+`", "also": [{"line": 3, "holder": "`+first+`"}]},
		{"stance": "去掉", "line": 4, "holder": "`+second+`"}]}]`, 1)
}

type storedPosition struct {
	Speaker string `json:"speaker"`
	Unsure  bool   `json:"speaker_unsure"`
}

func writtenPositions(t *testing.T, st *fakeStore) (positions []storedPosition, markdown string) {
	t.Helper()
	var doc struct {
		Markdown string `json:"markdown"`
		Debates  []struct {
			Positions []storedPosition `json:"positions"`
		} `json:"debates"`
	}
	if err := json.Unmarshal(st.partBytes(testRecID, kbdoc.DocMinutes), &doc); err != nil || len(doc.Debates) != 1 {
		t.Fatalf("minutes with %d disagreements: %v", len(doc.Debates), err)
	}
	_, disagreements, _ := strings.Cut(doc.Markdown, "要不要保留上限")
	return doc.Debates[0].Positions, strings.Split(disagreements, "\n## ")[0]
}

// named is answer with who as the first position's holder in the words.
func named(answer, who string) string {
	return strings.Replace(answer, `"holder"`, `"who": "`+who+`", "holder"`, 1)
}

// The model reads who said each line, and the minutes say who holds each position: by the line cited, unsure where the
// model read another holder, under the owner's name or a number.
func TestMinutesSayWhoSaidWhat(t *testing.T) {
	ada := func(sp map[string]any) { sp["people"].([]map[string]any)[0]["name"] = "Ada" }
	for name, tc := range map[string]struct {
		lang, answer string
		change       func(map[string]any)
		lines, none  string // what the model must and must not read
		want         []storedPosition
		markdown     []string
	}{
		"named and not": {lang: "zh-CN", answer: disputeAnswer("S1", "S2"), change: ada, lines: "[2] 14:00:10 〔S1〕 Ada", none: "〔S1?〕",
			want: []storedPosition{{"s1", false}, {"s2", false}}, markdown: []string{"（Ada）", "（发言人 2）"}},
		"a timeline from before the quality was kept": {lang: "zh-CN", answer: disputeAnswer("S1", "S2"), lines: "〔S2〕",
			change: func(sp map[string]any) { delete(sp, "quality") },
			want:   []storedPosition{{"s1", false}, {"s2", false}}, markdown: []string{"（发言人 1）", "（发言人 2）"}},
		"in English": {lang: "en", answer: disputeAnswer("S1", "S2"), change: ada, lines: "〔S2〕",
			want: []storedPosition{{"s1", false}, {"s2", false}}, markdown: []string{" (Ada)", " (Speaker 2)"}},
		"the model read another holder": {lang: "zh-CN", answer: disputeAnswer("S1", "S1"), lines: "〔S2〕",
			want: []storedPosition{{"s1", false}, {"s2", true}}, markdown: []string{"（发言人 1）"}},
		"the words name another": {lang: "zh-CN", answer: named(disputeAnswer("S1", "S2"), "Bo"), change: ada, lines: "〔S2〕",
			want: []storedPosition{{"s1", true}, {"s2", false}}, markdown: []string{"（Bo、Ada）", "（发言人 2）"}},
		"one speaker for both": {lang: "zh-CN", answer: disputeAnswer("S1", "S1"), lines: "〔S1〕", none: "〔S2〕",
			change: func(sp map[string]any) { sp["people"].([]map[string]any)[1]["merged_into"] = "s1" },
			want:   []storedPosition{{"s1", true}, {"s1", true}}},
		"not to be relied on": {lang: "zh-CN", answer: disputeAnswer("S1", "S2"), none: "〔S",
			change: func(sp map[string]any) { sp["quality"] = "low" }, want: []storedPosition{{}, {}}},
		"deleted": {lang: "zh-CN", answer: disputeAnswer("S1", "S2"), none: "〔S",
			change: func(sp map[string]any) { sp["state"] = "cleared" }, want: []storedPosition{{}, {}}},
	} {
		t.Run(name, func(t *testing.T) {
			st, model := newFakeStore(), newFakeModel()
			model.setResponse(sw.PurposeMeetingMinutes, tc.answer)
			svc := newTestService(t, st, model, nil)
			seedMeeting(t, st, testRecID, func(m map[string]any) { m["language"] = tc.lang })
			seedSpeakers(t, st, tc.change)
			if n, err := svc.WriteMinutes(t.Context(), 1); n != 1 || err != nil {
				t.Fatalf("wrote %d minutes: %v", n, err)
			}
			call := model.Calls()[0]
			if !strings.Contains(call.User, tc.lines) || tc.none != "" && strings.Contains(call.User, tc.none) {
				t.Fatalf("the model read, want %q and not %q:\n%s", tc.lines, tc.none, call.User)
			}
			if told := strings.Contains(call.System, "〔S"); told != (tc.lines != "") {
				t.Fatalf("the model was told of speaker numbers: %v", told)
			}
			got, markdown := writtenPositions(t, st)
			for i, want := range tc.want {
				if got[i] != want {
					t.Errorf("position %d is %+v, want %+v", i+1, got[i], want)
				}
			}
			for _, want := range tc.markdown {
				if !strings.Contains(markdown, want) {
					t.Errorf("the text lacks %q:\n%s", want, markdown)
				}
			}
			if strings.Contains(markdown, "s1") || len(tc.markdown) == 0 && strings.Contains(markdown, "发言人") {
				t.Errorf("the text shows a speaker it should not:\n%s", markdown)
			}
		})
	}
}

// Finished minutes are not made again for speakers: whatever a round finds stored, no model is asked and nothing is
// written.
func TestFinishedMinutesAreNotMadeAgainForSpeakers(t *testing.T) {
	st, model := newFakeStore(), newFakeModel()
	model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)
	seedMeeting(t, st, testRecID, nil)
	if _, err := newTestService(t, st, model, nil).WriteMinutes(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	before := st.partBytes(testRecID, kbdoc.DocMinutes)
	for name, change := range map[string]func(map[string]any){
		"a timeline": nil,
		"a name":     func(sp map[string]any) { sp["people"].([]map[string]any)[0]["name"] = "Ada" },
		"a merge":    func(sp map[string]any) { sp["people"].([]map[string]any)[1]["merged_into"] = "s1" },
	} {
		seedSpeakers(t, st, change)
		svc := newTestService(t, st, model, nil) // the upgraded extension starts
		for range 3 {
			if n, err := svc.WriteMinutes(t.Context(), 2); n != 0 || err != nil {
				t.Fatalf("%s: %d minutes written: %v", name, n, err)
			}
		}
		if len(model.Calls()) != 1 || !bytes.Equal(before, st.partBytes(testRecID, kbdoc.DocMinutes)) {
			t.Fatalf("%s: %d model calls, want the first alone and the minutes unchanged", name, len(model.Calls()))
		}
	}
}

// Minutes that only wait to be saved are saved after a speaker was merged, with the speakers as they are by then: the
// words are the same, so the model is not paid for again.
func TestKeptMinutesOutliveAChangeOfSpeakers(t *testing.T) {
	st, model := newFakeStore(), newFakeModel()
	model.setResponse(sw.PurposeMeetingMinutes, disputeAnswer("S1", "S2"))
	now := fixedNow
	svc := newTestService(t, st, model, nil, sw.WithClock(func() time.Time { return now }))
	seedMeeting(t, st, testRecID, nil)
	seedSpeakers(t, st, nil)
	st.refuse = func(kbdoc.Commit) error {
		return &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "no space left on device"}
	}
	_, _ = svc.WriteMinutes(t.Context(), 1)
	if len(model.Calls()) != 1 || st.meta(testRecID)["minutes_state"] == "ready" {
		t.Fatalf("%d model calls on a full disk", len(model.Calls()))
	}
	st.refuse = nil
	seedSpeakers(t, st, func(sp map[string]any) { sp["people"].([]map[string]any)[1]["merged_into"] = "s1" })
	meta := st.meta(testRecID)
	meta["revision"] = 2 // the phone sent the same words again
	raw, _ := json.Marshal(meta)
	if _, err := st.Commit(t.Context(), kbdoc.Commit{DomainID: testRecID, BaseRevision: st.revision(testRecID),
		Docs: []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: raw}}}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if n, err := svc.WriteMinutes(t.Context(), 1); n != 1 || err != nil || len(model.Calls()) != 1 {
		t.Fatalf("%d minutes saved with %d model calls: %v", n, len(model.Calls()), err)
	}
	if got, _ := writtenPositions(t, st); got[1] != (storedPosition{"s1", true}) {
		t.Errorf("the second position is %+v, want s1, who holds the first one too", got[1])
	}
}
