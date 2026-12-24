package transcript

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func checkPreviewTime(t *testing.T, positions []proto.UserInputPosition, want string) {
	t.Helper()
	if len(positions) != 1 {
		t.Fatalf("positions = %+v", positions)
	}
	data, err := json.Marshal(positions[0])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if got := string(fields["ts"]); got != want {
		t.Errorf("ts = %s, want %s in %s", got, want, data)
	}
}

func TestInputPreviewTurnTime(t *testing.T) {
	at := time.Date(2026, 3, 3, 14, 2, 0, 123000000, time.UTC)
	const want = `"2026-03-03T14:02:00.123Z"`
	items := []proto.Item{
		{ID: "u#0", Seq: 1, Role: "user", Kind: proto.KindImage},
		{ID: "u#1", Seq: 2, Role: "user", Kind: proto.KindText, Text: "question", TS: at},
		{ID: "u#2", Seq: 3, Role: "user", Kind: proto.KindText, Text: "more", TS: at.Add(time.Minute)},
	}
	refs := []proto.UserInputRef{{ID: "u#0", Seq: 1}}
	previews := UserInputPreviewsFor(items, refs)
	checkPreviewTime(t, previews, want)
	checkPreviewTime(t, []proto.UserInputPosition{previews[0].WithoutExcerpts()}, "")
	checkPreviewTime(t, UserInputPreviewsFor(items[:1], refs), "")
	rows := navigationTestRows(items)
	// The preview query reads metadata without the separate item timestamp.
	for i := range rows {
		rows[i].TS = time.Time{}
	}
	checkPreviewTime(t, UserInputPositionsWithHighlights(items, false, nil, nil), want)
	checkPreviewTime(t, UserInputPositionsWithHighlights(items, true, nil, nil), "")
	for _, highlights := range []bool{false, true} {
		checkPreviewTime(t, NavigationInputPreviews(rows, refs, highlights), want)
		checkPreviewTime(t, NavigationUserInputs(rows, "", false, highlights, nil, nil).Inputs, want)
		checkPreviewTime(t, NavigationUserInputs(rows, "", true, highlights, nil, nil).Inputs, "")
	}
	rows[0].Meta = json.RawMessage(`{"f":{"p":true,"a":1},"c":{"p":true}}`)
	checkPreviewTime(t, NavigationInputPreviews(rows[:1], refs, false), "")
}
