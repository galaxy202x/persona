package docwriter_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
)

func TestUpdateRoomKeepsWhatItDoesNotKnowAndCountsOnlyWhatIsShown(t *testing.T) {
	ctx := t.Context()
	st, svc := newMemService(t)
	if _, _, err := svc.UpdateRoom(ctx, testDomain, func(*docwriter.RoomInfo) {}); !errors.Is(err, docwriter.ErrNotFound) {
		t.Fatalf("no recording: %v", err)
	}
	if _, err := svc.PutRecording(ctx, docwriter.PutRecordingRequest{ID: testDomain, Upload: meetingUpload(),
		Room: &docwriter.RoomUpload{Attendance: "listener"}}); err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	doc := st.domains[testDomain].parts["meeting"]
	var top map[string]json.RawMessage
	if err := json.Unmarshal(doc, &top); err != nil {
		t.Fatal(err)
	}
	top["room"] = json.RawMessage(`{"attendance":"listener","state":"none","from_later":7}`)
	st.domains[testDomain].parts["meeting"], _ = json.Marshal(top)
	st.mu.Unlock()

	_, shown, err := svc.UpdateRoom(ctx, testDomain, func(r *docwriter.RoomInfo) { r.State = "starting"; r.Pending = true })
	if err != nil || shown == 0 {
		t.Fatalf("a new state is shown: rev %d, %v", shown, err)
	}
	if _, again, err := svc.UpdateRoom(ctx, testDomain, func(r *docwriter.RoomInfo) {
		r.Pending, r.Told, r.Lean.ListsAt = false, "listener", time.Now()
	}); err != nil || again != 0 {
		t.Fatalf("the room's bookkeeping raised revision %d (%v)", again, err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	var got struct {
		Room map[string]any `json:"room"`
	}
	_ = json.Unmarshal(st.domains[testDomain].parts["meeting"], &got)
	if _, kept := got.Room["pending"]; kept || got.Room["from_later"] != 7.0 || got.Room["told"] != "listener" {
		t.Fatalf("stored room = %v", got.Room)
	}
}
