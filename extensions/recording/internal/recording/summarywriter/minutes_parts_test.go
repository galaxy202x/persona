package summarywriter_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// lengthModel cuts an answer off when it was given more than most transcript lines, or, for a merge, more than
// mostNotes notes (negative: always). took runs at every call. Answers cite the first line they were given.
type lengthModel struct {
	most, mostNotes int
	took            func(context.Context)
	asked           map[string]int
	parts, merges   int
	cut             int
}

func (m *lengthModel) CompleteJSON(ctx context.Context, _, _, user string, maxTokens int) ([]byte, error) {
	if m.took != nil {
		m.took(ctx)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: %w", sw.ErrModelFailed, err) // as a call to the host that was cut short
	}
	if m.asked == nil {
		m.asked = map[string]int{}
	}
	m.asked[user]++
	cited, most := citedLine.FindAllStringSubmatch(user, -1), m.most
	if maxTokens == 8000 {
		m.merges++
		most = m.mostNotes
	} else {
		m.parts++
	}
	if len(cited) > most {
		m.cut++
		return nil, sw.ErrModelTruncated
	}
	return []byte(fmt.Sprintf(`{"title":"Plan","points":[{"text":"Said at line %[1]s","line":%[1]s}]}`, cited[0][1])), nil
}

func (m *lengthModel) paidTwice() (n int) {
	for _, times := range m.asked {
		n += times - 1
	}
	return n
}

// seedLines is a meeting of n lines, each of size runes.
func seedLines(t *testing.T, st *fakeStore, n, size int) {
	t.Helper()
	seedMeeting(t, st, testRecID, nil)
	var lines []map[string]any
	for i := range n {
		text := fmt.Sprintf("Item %d ", i)
		lines = append(lines, map[string]any{"start": i * 10, "end": i*10 + 9, "text": text + strings.Repeat("x", size-len(text))})
	}
	if _, err := st.Commit(t.Context(), kbdoc.Commit{DomainID: testRecID, BaseRevision: st.revision(testRecID),
		Docs: []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: mustJSON(t, st.meta(testRecID))}, {Kind: kbdoc.DocSegments, Content: mustJSON(t, lines)}}}); err != nil {
		t.Fatal(err)
	}
}

func storedPoints(t *testing.T, st *fakeStore) int {
	t.Helper()
	var doc struct {
		Points []json.RawMessage `json:"points"`
	}
	if err := json.Unmarshal(st.partBytes(testRecID, kbdoc.DocMinutes), &doc); err != nil {
		t.Fatalf("no minutes: %v", err)
	}
	return len(doc.Points)
}

// An answer that was cut off is not saved: the halves are asked for and merged.
func TestMinutesCutOffOnceAreMadeOfTwoHalves(t *testing.T) {
	st, model := newFakeStore(), &lengthModel{most: 4, mostNotes: 99}
	svc := newTestService(t, st, model, nil)
	seedLines(t, st, 8, 40)
	if n, err := svc.WriteMinutes(t.Context(), 1); err != nil || n != 1 {
		t.Fatalf("WriteMinutes = %d, %v", n, err)
	}
	if model.parts != 3 || model.merges != 1 || model.cut != 1 {
		t.Fatalf("%d part calls and %d merges, %d cut off; want 3, 1 and 1", model.parts, model.merges, model.cut)
	}
	if st.meta(testRecID)["minutes_state"] != "ready" {
		t.Fatalf("state = %v", st.meta(testRecID)["minutes_state"])
	}
}

// Halving stops at the third time over, and a try after that pays for none of the answers again that led there.
func TestMinutesCutOffEveryTimeStopAtTheSplitLimit(t *testing.T) {
	st, model := newFakeStore(), &lengthModel{most: 0, mostNotes: 99}
	svc := newTestService(t, st, model, nil)
	seedLines(t, st, 64, 40)
	_, _ = svc.WriteMinutes(t.Context(), 1)
	if model.parts != 4 { // 64, 32, 16 and 8 lines
		t.Fatalf("%d calls at the first try, want 4", model.parts)
	}
	for range 5 {
		_, _ = svc.WriteMinutes(t.Context(), 1)
	}
	if model.parts != 6 { // only the smallest part, twice more
		t.Fatalf("%d calls in all, want 6", model.parts)
	}
	if meta := st.meta(testRecID); meta["minutes_state"] != "failed" || meta["minutes_fail_reason"] != "truncated" || len(st.partBytes(testRecID, kbdoc.DocMinutes)) != 0 {
		t.Fatalf("after three tries: %v, %v; want failed as truncated, nothing saved", meta["minutes_state"], meta["minutes_fail_reason"])
	}
}

// A merge that is cut off is asked for once more with fewer notes; then the parts' own answers are the minutes.
func TestAMergeCutOffTwiceLeavesThePartsAnswers(t *testing.T) {
	st, model := newFakeStore(), &lengthModel{most: 4, mostNotes: -1}
	svc := newTestService(t, st, model, nil)
	seedLines(t, st, 8, 40)
	if n, err := svc.WriteMinutes(t.Context(), 1); err != nil || n != 1 {
		t.Fatalf("WriteMinutes = %d, %v", n, err)
	}
	if got := storedPoints(t, st); model.merges != 2 || got != 2 {
		t.Fatalf("%d merges, %d points; want 2 and one of each half", model.merges, got)
	}
}

// All the calls of one recording share one limit. A try that runs out counts as out of time, and the next one goes on
// from the part it stopped at.
func TestMinutesStopAtTheOverallLimitAndGoOnLater(t *testing.T) {
	const limit = 150 * time.Millisecond
	st, now, slow := newFakeStore(), fixedNow, true
	model := &lengthModel{most: 9999, mostNotes: 9999}
	model.took = func(ctx context.Context) {
		if slow && model.parts == 2 {
			<-ctx.Done()
		}
	}
	svc := newTestService(t, st, model, nil, sw.WithClock(func() time.Time { return now }), sw.WithMinutesLimit(limit))
	seedLines(t, st, 60, 1000) // five parts
	if n, err := svc.WriteMinutes(t.Context(), 1); err != nil || n != 0 {
		t.Fatalf("WriteMinutes = %d, %v; want none written", n, err)
	}
	if meta := st.meta(testRecID); model.parts != 2 || meta["minutes_timeouts"] != 1.0 || meta["minutes_state"] != "pending" {
		t.Fatalf("after the limit: %d parts, %v timeouts, %v", model.parts, meta["minutes_timeouts"], meta["minutes_state"])
	}
	slow, now = false, now.Add(3*time.Minute)
	if n, err := svc.WriteMinutes(t.Context(), 1); err != nil || n != 1 {
		t.Fatalf("the next try: %d, %v", n, err)
	}
	if model.paidTwice() != 0 || model.parts < 5 {
		t.Fatalf("%d parts, %d paid for twice", model.parts, model.paidTwice())
	}
}
