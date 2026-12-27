package summarywriter_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// A bot's meeting with captions and no audio gets its minutes from the captions once the final pass ended, told once.
// Minutes written before that, the pass being late, are of the same words: they are not made, and paid for, again.
func TestCaptionsThatAreTheWholeTranscriptAreReadOnce(t *testing.T) {
	for name, late := range map[string]bool{"the pass ends first": false, "the pass is late": true} {
		st, model, note, now := newFakeStore(), newFakeModel(), &fakeNotifier{}, fixedNow
		model.defaultForPurpose[sw.PurposeMeetingMinutes] = validMinutesAnswer
		docs, svc := sw.NewWithDocs(st, model, []docwriter.Option{docwriter.WithClock(func() time.Time { return now })},
			sw.WithClock(func() time.Time { return now }), sw.WithNotifier(sw.Notifier{OnMinutesWritten: note.onMinutesWritten}))
		seedMeeting(t, st, testRecID, func(m map[string]any) { m["device"] = "lark" })
		seedMeetingDoc(t, st, map[string]any{"transcription": map[string]any{"mode": "hub", "state": "finishing", "complete_at": now}})
		round := func() {
			t.Helper()
			if _, err := svc.WriteMinutes(t.Context(), 2); err != nil {
				t.Fatal(err)
			}
		}
		round()
		if len(model.Calls()) != 0 {
			t.Fatalf("%s: the minutes did not wait for the pass", name)
		}
		if late {
			now = now.Add(46 * time.Minute)
			round()
		}
		if err := docs.FinishTranscription(t.Context(), testRecID, func(tr *docwriter.TranscriptionInfo) { tr.State = "final" }); err != nil {
			t.Fatal(err)
		}
		round()
		round()
		if len(model.Calls()) != 1 || len(note.minutesWritten) != 1 || len(st.partBytes(testRecID, kbdoc.DocMinutes)) == 0 {
			t.Errorf("%s: %d calls, told %d times; want one each", name, len(model.Calls()), len(note.minutesWritten))
		}
	}
}
