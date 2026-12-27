package docwriter_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// Each upload fills in what it knows of the capture: an empty value keeps the stored one, who joined is replaced whole,
// and whom the meeting is for is kept once. An upload without a capture leaves it alone.
func TestUploadCaptureKeepsWhatLaterUploadsDoNotSay(t *testing.T) {
	ctx := context.Background()
	store, svc := newMemService(t)
	joined := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	put := func(revision int64, c *materialalgo.Capture) map[string]any {
		t.Helper()
		if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Transcription: "hub", Upload: materialalgo.Upload{
			Revision: revision, StartedAt: joined, Device: "lark", Kind: materialalgo.KindMeeting, Capture: c,
		}}); err != nil {
			t.Fatal(err)
		}
		part, err := store.ReadPart(ctx, did(testDomain), kbdoc.DocMeeting)
		if err != nil {
			t.Fatal(err)
		}
		var top struct {
			Capture map[string]any `json:"capture"`
		}
		if err := json.Unmarshal(part.Content, &top); err != nil {
			t.Fatal(err)
		}
		return top.Capture
	}
	put(1, &materialalgo.Capture{Kind: "lark", MeetingID: "m-1", PageToken: "page-1", JoinedAt: joined, Participants: []string{"Ada", "Room 1"}})
	want := map[string]any{
		"kind": "lark", "meeting_id": "m-1", "page_token": "page-2", "joined_at": "2026-12-21T09:00:00Z", "owner": "owner-1",
		"participants": []any{"Ada"},
	}
	if got := put(2, &materialalgo.Capture{Kind: "lark", PageToken: "page-2", Owner: "owner-1", Participants: []string{"Ada"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("capture = %v, want %v", got, want)
	}
	delete(want, "participants")
	if got := put(3, &materialalgo.Capture{Kind: "lark", Owner: "owner-2"}); !reflect.DeepEqual(got, want) {
		t.Errorf("capture = %v, want %v", got, want)
	}
	if got := put(4, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("after an upload without a capture: %v, want %v", got, want)
	}
}
