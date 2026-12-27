package extmgr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"pgregory.net/rapid"
)

type c5eRoomBackendFake struct {
	c5eRoomToolBackend
	calls int
}

func (f *c5eRoomBackendFake) EarlierRoomTool(context.Context, meetingbook.RoomToolDataRequest) (meetingbook.RoomToolDataResult, error) {
	f.calls++
	return meetingbook.RoomToolDataResult{Text: `{"earlier_meetings":[]}`}, nil
}

// callRoomEarlier asks for the earlier meetings as extension ext, whose run is bound to bound while the Manager's
// current recording run is current; how often the backend was asked.
func callRoomEarlier(ext, body string, bound, current uint64) (w *httptest.ResponseRecorder, calls int) {
	bridge, backend := &sessionBridge{grants: map[string]*bridgeGrant{}, seqByExt: map[string]uint64{}}, &c5eRoomBackendFake{}
	bridge.setC5c2Backend(backend)
	bridge.setC5c2ProcessGeneration(func() uint64 { return current })
	_, token := bridge.issue(ext)
	bridge.bindRunGeneration(ext, bound)
	req := httptest.NewRequest(http.MethodPost, c5eRoomEarlierPath, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	serveRoom(bridge, validRoomTool, c5eRoomToolBackend.EarlierRoomTool)(w, req)
	return w, backend.calls
}

func TestC5eRoomDataRequiresCurrentRunGeneration(t *testing.T) {
	const body = `{"recording_id":"rec-1","args":{"query":"ship"}}`
	for name, tc := range map[string]struct {
		ext, body      string
		bound, current uint64
		status, calls  int
	}{
		"current":           {recordingExtensionID, body, 7, 7, http.StatusOK, 1},
		"stale":             {recordingExtensionID, body, 7, 8, http.StatusForbidden, 0},
		"zero current":      {recordingExtensionID, body, 7, 0, http.StatusForbidden, 0},
		"zero bound":        {recordingExtensionID, body, 0, 7, http.StatusForbidden, 0},
		"other extension":   {"other-extension", body, 7, 7, http.StatusForbidden, 0},
		"missing recording": {recordingExtensionID, `{"recording_id":"","args":{}}`, 7, 7, http.StatusBadRequest, 0},
	} {
		if w, calls := callRoomEarlier(tc.ext, tc.body, tc.bound, tc.current); w.Code != tc.status || calls != tc.calls {
			t.Errorf("%s: status=%d calls=%d body=%s", name, w.Code, calls, w.Body.String())
		}
	}
}

// TestRapidC5eRoomGenerationGate checks the gate's complete oracle over independent uint64 generations: a room read
// reaches the backend exactly when both generations are nonzero and equal. The fixed zero/stale examples above are
// the retained regressions for the boundary cases.
func TestRapidC5eRoomGenerationGate(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		bound, current := rapid.Uint64().Draw(rt, "bound"), rapid.Uint64().Draw(rt, "current")
		status, calls := http.StatusForbidden, 0
		if bound != 0 && current != 0 && bound == current {
			status, calls = http.StatusOK, 1
		}
		if w, got := callRoomEarlier(recordingExtensionID, `{"recording_id":"rec-1","args":{}}`, bound, current); w.Code != status || got != calls {
			rt.Fatalf("generations (%d,%d): status=%d calls=%d body=%s", bound, current, w.Code, got, w.Body.String())
		}
	})
}

type roomBackendFake struct {
	c5c2FakeBackend
	asked []any
}

func (f *roomBackendFake) EnsureRoom(_ context.Context, ref meetingbook.DomainRef) (meetingbook.EnsureRoomResult, error) {
	f.asked = append(f.asked, ref)
	return meetingbook.EnsureRoomResult{State: meetingbook.RoomReady, Session: &meetingbook.SessionRef{MachineID: "m1", SessionID: "s1"}}, nil
}
func (f *roomBackendFake) RoomStatus(_ context.Context, req meetingbook.RoomRequest) (meetingbook.RoomStatusResult, error) {
	f.asked = append(f.asked, req)
	return meetingbook.RoomStatusResult{State: meetingbook.RoomStateIdle, Running: true}, nil
}
func (f *roomBackendFake) CompactRoom(_ context.Context, req meetingbook.RoomRequest) (meetingbook.CompactRoomResult, error) {
	f.asked = append(f.asked, req)
	return meetingbook.CompactRoomResult{State: meetingbook.RoomCompactStarted}, nil
}

func TestRoomRoutes(t *testing.T) {
	fake := &roomBackendFake{}
	h, _ := newC5c2Harness(t, fake, true)
	h.bridge.setC5c2ProcessGeneration(func() uint64 { return 7 })
	h.bridge.bindRunGeneration(recordingExtensionID, 7)
	ref := meetingbook.DomainRef{RecordingID: "rec-1"}
	room := meetingbook.RoomRequest{DomainRef: ref, Target: meetingbook.SessionRef{MachineID: "m1", SessionID: "s1"}}
	for _, tc := range []struct {
		path, body, out string
		asked           any
	}{
		{roomEnsurePath, c5c2ValidPolicy, `{"state":"ready","session":{"machine_id":"m1","session_id":"s1"}}`, ref},
		{roomStatusPath, c5c2ValidRoom, `{"state":"idle","running":true}`, room},
		{roomCompactPath, c5c2ValidRoom, `{"state":"started"}`, room},
	} {
		fake.asked = nil
		if status, raw, _ := h.bridge.c5c2Call(t, h.token, tc.path, tc.body); status != http.StatusOK || strings.TrimSpace(string(raw)) != tc.out ||
			len(fake.asked) != 1 || fake.asked[0] != tc.asked {
			t.Errorf("%s = %d %s, asked %+v", tc.path, status, raw, fake.asked)
		}
		if status, _, wire := h.bridge.c5c2Call(t, h.token, tc.path, `{}`); status != http.StatusBadRequest || wire.Error != "invalid_request" {
			t.Errorf("%s of nothing = %d %+v", tc.path, status, wire)
		}
	}
}
