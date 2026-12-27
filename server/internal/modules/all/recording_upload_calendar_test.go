//go:build !persona_without_recording && !persona_core_only

package all_test

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
	"github.com/nwverse/persona/server/extensions/recording/summarywriter"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// A recording nobody named is called by when it started, in the owner's language; matched to the calendar it takes the
// entry's title, and once new text moves it off that entry it is called by its start again. It is too short for minutes,
// whose title would come before that.
func TestARecordingIsNamedByTheCalendarElseInTheOwnersLanguage(t *testing.T) {
	n := newCalendarNote(t)
	n.docs, n.summaries = recordingProgram(t, n.e, n.model, func() time.Time { return n.now })(
		summarywriter.WithOwnerFrom(func() summarywriter.Owner { return summarywriter.Owner{Language: "ja"} }))
	n.item(kb.KindEvent, "e1", "Weekly sync", noteStart, noteStart.Add(30*time.Minute))
	named := func(when, want string) {
		t.Helper()
		if r, _ := n.e.Store.Recording(cutoverReplayID); r.Name != want {
			t.Fatalf("%s: %q, want %q", when, r.Name, want)
		}
	}
	n.sends(1, materialalgo.KindNote, 4*time.Minute)
	named("uploaded", "録音 2026-12-01 10:00")
	n.round()
	named("matched", "Weekly sync")
	n.sends(2, materialalgo.KindNote, 4*time.Minute)
	named("uploaded again", "Weekly sync")
	if _, err := n.docs.PutRecording(t.Context(), docwriter.PutRecordingRequest{ID: cutoverReplayID, Duration: 240, Complete: true,
		Upload: materialalgo.Upload{Revision: 3, StartedAt: noteStart.Add(2 * time.Hour), Device: "phone", Kind: materialalgo.KindNote,
			Segments: []materialalgo.Segment{{End: 9, Text: "It was later"}}}}); err != nil {
		t.Fatal(err)
	}
	if r, _ := n.round(); r.Meeting != nil {
		t.Fatalf("still matched to %q", refID(r.Meeting))
	}
	named("on nothing any more", "録音 2026-12-01 12:00")
}

// A meeting whose phone was lost after a minute is as long as the audio the hub holds, which is what it is matched to
// the calendar by, whoever ends it. Without words it gets a name and no minutes; the final transcript brings them.
func TestAMeetingOfOnlyAudioIsMatchedByItsAudio(t *testing.T) {
	for ends, stop := range map[string]bool{"the phone ends it": false, "the hub does": true} {
		t.Run(ends, func(t *testing.T) {
			n := newCalendarNote(t)
			clock := func() time.Time { return n.now }
			n.docs, n.summaries = summarywriter.NewWithDocs(recordingBridge(t, n.e), n.model, []docwriter.Option{
				docwriter.WithClock(clock), docwriter.WithAudioEnd(func(context.Context, string) float64 { return 600 }),
			}, summarywriter.WithClock(clock))
			n.item(kb.KindEvent, "e1", "Weekly sync", noteStart.Add(5*time.Minute), noteStart.Add(30*time.Minute))
			put := func(revision int64, complete bool) {
				t.Helper()
				req := docwriter.PutRecordingRequest{ID: cutoverReplayID, Duration: 60, Complete: complete, Transcription: "hub",
					Upload: materialalgo.Upload{Revision: revision, StartedAt: noteStart, Device: "phone", Kind: materialalgo.KindMeeting}}
				if complete {
					req.EndedAt = noteStart.Add(time.Minute)
				}
				if _, err := n.docs.PutRecording(t.Context(), req); err != nil {
					t.Fatal(err)
				}
			}
			put(1, false)
			if stop {
				if _, err := n.docs.Stop(t.Context(), docwriter.StopRequest{ID: cutoverReplayID, At: n.now}); err != nil {
					t.Fatal(err)
				}
			} else {
				put(2, true)
			}
			r, calls := n.round()
			if refID(r.Meeting) != "events/e1" || r.Name != "Weekly sync" || !recordingwire.RecordingEnd(r).Equal(noteStart.Add(10*time.Minute)) {
				t.Fatalf("matched %q, named %q, ended %v", refID(r.Meeting), r.Name, recordingwire.RecordingEnd(r))
			}
			if calls != 0 || r.MinutesState != "" {
				t.Fatalf("without a word: %d calls, minutes %q", calls, r.MinutesState)
			}
			if _, err := n.docs.WriteHubTranscriptFinal(t.Context(), cutoverReplayID, "exact", []docwriter.HubSegment{{End: 9, Text: "The cap stays"}}); err != nil {
				t.Fatal(err)
			}
			if err := n.docs.FinishTranscription(t.Context(), cutoverReplayID, func(tr *docwriter.TranscriptionInfo) {
				tr.State, tr.FinalAt, tr.ReleaseAudio = "final", n.now, true
			}); err != nil {
				t.Fatal(err)
			}
			if r, calls := n.round(); calls != 1 || r.MinutesState != recordingwire.MinutesReady || r.Name != "Weekly sync" {
				t.Fatalf("after the final transcript: %d calls, minutes %q, named %q", calls, r.MinutesState, r.Name)
			}
		})
	}
}
