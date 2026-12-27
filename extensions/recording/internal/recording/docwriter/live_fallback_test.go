package docwriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo"
)

// hubMeeting stores a meeting in mode whose latest upload has the phone's segs.
func hubMeeting(t *testing.T, svc *docwriter.Service, mode string, complete bool, segs ...materialalgo.Segment) {
	t.Helper()
	u := meetingUpload()
	u.Segments = segs
	if _, err := svc.PutRecording(context.Background(), docwriter.PutRecordingRequest{ID: testDomain, Upload: u, Transcription: mode,
		Complete: complete, Duration: 60, Room: &docwriter.RoomUpload{Attendance: "listener"}}); err != nil {
		t.Fatal(err)
	}
}

func liveTexts(t *testing.T, svc *docwriter.Service) []string {
	t.Helper()
	l, err := svc.ReadLiveDoc(context.Background(), testDomain)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, sg := range l.Segments {
		out = append(out, sg.Source+": "+sg.Text)
	}
	return out
}

func sayHub(t *testing.T, svc *docwriter.Service, start, end float64, text string, exact bool) (at int, back bool) {
	t.Helper()
	_, at, back, err := svc.AppendHubLive(context.Background(), testDomain, docwriter.LiveSegment{Start: start, End: end, Text: text}, exact)
	if err != nil {
		t.Fatal(err)
	}
	return at, back
}

func TestTheFallbackTakesOnlyWhatTheHubLacks(t *testing.T) {
	ctx := context.Background()
	_, svc := newMemService(t)
	hubMeeting(t, svc, "hub", false,
		materialalgo.Segment{Start: 0, End: 9, Text: "before the hub's last sentence"},
		materialalgo.Segment{Start: 14, End: 22, Text: "mostly the hub's"},
		materialalgo.Segment{Start: 30, End: 32, Text: "said second"},
		materialalgo.Segment{Start: 24, End: 28, Text: "said first"},
		materialalgo.Segment{Start: 40, End: 44, Text: "I will send the notes after the meeting"},
		materialalgo.Segment{Start: 50, End: 52, Text: "while the role was off"},
		materialalgo.Segment{Start: 60, End: 62, Text: "said last"},
	)
	if err := svc.MergeTranscriptionTimeline(ctx, testDomain, &docwriter.MeetingTimeline{
		Roles:    []docwriter.TimelineRole{{At: 49, Attendance: "off"}, {At: 55, Attendance: "listener"}},
		Speaking: []docwriter.SpokenSpan{{Start: 40, End: 44, Text: "I will send the notes after the meeting"}},
	}); err != nil {
		t.Fatal(err)
	}
	sayHub(t, svc, 10, 20, "the hub's", true)
	if _, added, err := svc.FillLiveFromDevice(ctx, testDomain); err != nil || added != 0 {
		t.Fatalf("added = %d, %v before the fallback, want none", added, err)
	}
	if on, err := svc.StartLiveFallback(ctx, testDomain); err != nil || !on {
		t.Fatalf("fallback = %v, %v", on, err)
	}
	want := []string{"hub: the hub's", "device: said first", "device: said second", "device: said last"}
	for range 2 { // the same upload again adds nothing
		if _, _, err := svc.FillLiveFromDevice(ctx, testDomain); err != nil {
			t.Fatal(err)
		}
		if got := liveTexts(t, svc); !slices.Equal(got, want) {
			t.Fatalf("live log = %q, want %q", got, want)
		}
	}

	if at, back := sayHub(t, svc, 60, 62.5, "said last, as the hub heard it", true); at != -1 || !back {
		t.Errorf("at = %d, back = %v; want no second line and the fallback ended", at, back)
	}
	if at, back := sayHub(t, svc, 62.5, 65, "the hub's next", true); at != 4 || back {
		t.Errorf("at = %d, back = %v; want 4 and nothing more to end", at, back)
	}
	if _, added, err := svc.FillLiveFromDevice(ctx, testDomain); err != nil || added != 0 {
		t.Errorf("added = %d, %v after the fallback, want none", added, err)
	}
	doc, err := svc.ReadHubTranscript(ctx, testDomain)
	if err != nil || doc.Pass != "live" || doc.Timing != "exact" || len(doc.Segments) != 3 {
		t.Errorf("the hub's own text = %+v, %v; want its three sentences", doc, err)
	}
}

func TestWhatHasNoLiveTranscriptionDoesNotFallBack(t *testing.T) {
	ctx := context.Background()
	for name, begin := range map[string]func(*docwriter.Service){
		"deleted or never uploaded": func(*docwriter.Service) {},
		"transcribed on the phone":  func(svc *docwriter.Service) { hubMeeting(t, svc, "device", false) },
		"complete":                  func(svc *docwriter.Service) { hubMeeting(t, svc, "hub", true) },
		"ended by the phone": func(svc *docwriter.Service) {
			hubMeeting(t, svc, "hub", false)
			if err := svc.SetTranscriptionEnd(ctx, testDomain, 60); err != nil {
				t.Fatal(err)
			}
		},
		"stopped": func(svc *docwriter.Service) {
			hubMeeting(t, svc, "hub", false)
			if _, err := svc.Stop(ctx, docwriter.StopRequest{ID: testDomain}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, svc := newMemService(t)
			begin(svc)
			if on, err := svc.StartLiveFallback(ctx, testDomain); err != nil || on {
				t.Fatalf("fallback = %v, %v; want none", on, err)
			}
			st, err := svc.ReadRecordingState(ctx, testDomain)
			if errors.Is(err, docwriter.ErrNotFound) {
				return
			}
			if err != nil || st.Transcription != nil && st.Transcription.Fallback {
				t.Fatalf("transcription = %+v, %v", st.Transcription, err)
			}
		})
	}
}

// A meeting an earlier version began has its hub lines in the live log only: the
// hub's own text starts with them.
func TestTheHubsTextStartsWithTheLiveLogItHas(t *testing.T) {
	ctx := context.Background()
	store, svc := newMemService(t)
	hubMeeting(t, svc, "hub", false)
	raw, _ := json.Marshal(map[string]any{"bytes": 5, "segments": []any{map[string]any{"start": 0, "end": 1, "text": "early", "n": 1}}})
	if _, _, err := store.AuxWrite(ctx, testDomain, "live.json", raw, "", true); err != nil {
		t.Fatal(err)
	}
	sayHub(t, svc, 1, 2, "later", true)
	doc, err := svc.ReadHubTranscript(ctx, testDomain)
	if err != nil || len(doc.Segments) != 2 || doc.Segments[0].Text != "early" || doc.Timing != "spread" {
		t.Fatalf("the hub's own text = %+v, %v; want both sentences, times unproven", doc, err)
	}
}

// A sentence that comes after the final pass never replaces its text.
func TestALateSentenceLeavesTheFinalTextAlone(t *testing.T) {
	ctx := context.Background()
	_, svc := newMemService(t)
	hubMeeting(t, svc, "hub", false)
	if _, err := svc.WriteHubTranscriptFinal(ctx, testDomain, "exact", []docwriter.HubSegment{{End: 1, Text: "final"}}); err != nil {
		t.Fatal(err)
	}
	sayHub(t, svc, 1, 2, "late", false)
	doc, err := svc.ReadHubTranscript(ctx, testDomain)
	if err != nil || doc.Pass != "final" || len(doc.Segments) != 1 || doc.Timing != "exact" {
		t.Fatalf("the final text = %+v, %v", doc, err)
	}
}
