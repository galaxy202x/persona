package docwriter_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
)

// The progress of a final pass lives beside the live transcript, unseen by its readers, until the final one replaces both.
func TestHubReplayProgressLivesUntilTheFinalTranscript(t *testing.T) {
	ctx := context.Background()
	st, svc := newMemService(t)
	seedLiveMeeting(t, st, ctx, svc, testDomain, map[string]any{
		"transcription": map[string]any{"mode": "hub", "state": "finishing"},
	})
	replay := docwriter.HubReplay{Done: 524288, Windows: []docwriter.HubReplayWindow{{
		To: 32.768, Exact: true, Segments: []docwriter.HubSegment{{Start: 1, End: 2, Text: "paid", Source: "hub"}},
	}}}
	if err := svc.SaveHubReplay(ctx, testDomain, replay); err != nil {
		t.Fatalf("first save, no transcript yet: %v", err)
	}
	live := `{"rev":4,"pass":"live","timing":"exact","segments":[{"start":1,"end":2,"text":"live"}]}`
	if _, _, err := st.AuxWrite(ctx, testDomain, "hub_segments.json", []byte(live), "", false); err != nil {
		t.Fatal(err)
	}
	if err := svc.SaveHubReplay(ctx, testDomain, replay); err != nil {
		t.Fatal(err)
	}
	doc, err := svc.ReadHubTranscript(ctx, testDomain)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Rev != 4 || doc.Pass != docwriter.HubPassLive || doc.Timing != "exact" || len(doc.Segments) != 1 || doc.Segments[0].Text != "live" {
		t.Fatalf("live transcript changed by the progress: %+v", doc)
	}
	if doc.Replay == nil || !reflect.DeepEqual(*doc.Replay, replay) {
		t.Fatalf("progress = %+v, want %+v", doc.Replay, replay)
	}
	if _, err := svc.WriteHubTranscriptFinal(ctx, testDomain, "exact", replay.Windows[0].Segments); err != nil {
		t.Fatal(err)
	}
	if doc, err = svc.ReadHubTranscript(ctx, testDomain); err != nil || doc.Replay != nil || doc.Rev != 5 || doc.Pass != docwriter.HubPassFinal {
		t.Fatalf("final transcript = %+v (%v), want revision 5 without progress", doc, err)
	}
}
