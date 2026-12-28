package knowledge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type residentRecordingHub struct {
	*fakeHub
	implicitConnCalls      atomic.Int64
	implicitBroadcastCalls atomic.Int64
}

func (h *residentRecordingHub) RecordingModuleOn() bool { return true }
func (h *residentRecordingHub) RecordingOn() bool       { return true }

// RecordingNowConnectionIDs and BroadcastEvent are deliberately defined on the test host to prove that omitting the
// explicit Options callbacks never falls back to implicit host type assertions.
func (h *residentRecordingHub) RecordingNowConnectionIDs(context.Context) (map[string]bool, error) {
	h.implicitConnCalls.Add(1)
	return map[string]bool{"rec-implicit": true}, nil
}

func (h *residentRecordingHub) BroadcastEvent(context.Context, any) {
	h.implicitBroadcastCalls.Add(1)
}

func TestResidentRecordingExplicitOptions(t *testing.T) {
	hub := &residentRecordingHub{fakeHub: newFakeHub()}
	var connCalls atomic.Int64
	var broadcastMu sync.Mutex
	var events []any

	c := newComponent(t, hub, nil, Options{
		Dir: t.TempDir(),
		RecordingNowConnections: func(context.Context) (map[string]bool, error) {
			connCalls.Add(1)
			return map[string]bool{}, nil
		},
		BroadcastEvent: func(_ context.Context, ev any) {
			broadcastMu.Lock()
			events = append(events, ev)
			broadcastMu.Unlock()
		},
	})

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			w := httptest.NewRecorder()
			serveHTTP(c, w, httptest.NewRequest(http.MethodGet, "/api/v1/recordings?now=1", nil))
			if w.Code != http.StatusOK {
				t.Errorf("GET /api/v1/recordings?now=1 = %d %s", w.Code, w.Body.String())
				return
			}
			var out residentNowResponse
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Errorf("unmarshal now response: %v", err)
			}
		})
		wg.Go(func() {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPut, "/api/v1/recordings/day-audio-upload", strings.NewReader(`{"enabled":true}`))
			serveHTTP(c, w, r)
			if w.Code != http.StatusOK {
				t.Errorf("PUT /api/v1/recordings/day-audio-upload = %d %s", w.Code, w.Body.String())
			}
		})
	}
	wg.Wait()

	if connCalls.Load() != 4 {
		t.Fatalf("RecordingNowConnections calls = %d, want 4", connCalls.Load())
	}
	broadcastMu.Lock()
	defer broadcastMu.Unlock()
	if len(events) != 4 {
		t.Fatalf("broadcast events = %d, want 4", len(events))
	}
	for _, ev := range events {
		got, ok := ev.(assistantwire.SettingsChangedEvent)
		if !ok || got.Type != assistantwire.RecordingDayAudioChangedEventType {
			t.Fatalf("unexpected broadcast event %#v", ev)
		}
	}
	if hub.implicitConnCalls.Load() != 0 || hub.implicitBroadcastCalls.Load() != 0 {
		t.Fatalf("implicit host methods called: conn=%d broadcast=%d",
			hub.implicitConnCalls.Load(), hub.implicitBroadcastCalls.Load())
	}
}

func TestResidentRecordingOptionsNotAssertedImplicitlyFromHost(t *testing.T) {
	hub := &residentRecordingHub{fakeHub: newFakeHub()}
	c := newComponent(t, hub, nil, Options{Dir: t.TempDir()})

	// Without Options.RecordingNowConnections, ?now=1 fails closed with 503 recording_active_unavailable.
	w := httptest.NewRecorder()
	serveHTTP(c, w, httptest.NewRequest(http.MethodGet, "/api/v1/recordings?now=1", nil))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "recording_active_unavailable") {
		t.Fatalf("GET ?now=1 without option = %d %s, want 503 recording_active_unavailable", w.Code, w.Body.String())
	}

	// Without Options.BroadcastEvent, day-audio-upload persists the setting and skips broadcasting without asserting host.
	w = httptest.NewRecorder()
	serveHTTP(c, w, httptest.NewRequest(http.MethodPut, "/api/v1/recordings/day-audio-upload", strings.NewReader(`{"enabled":true}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("PUT day-audio-upload without option = %d %s, want 200", w.Code, w.Body.String())
	}

	if hub.implicitConnCalls.Load() != 0 || hub.implicitBroadcastCalls.Load() != 0 {
		t.Fatalf("implicit host methods called without Options: conn=%d broadcast=%d",
			hub.implicitConnCalls.Load(), hub.implicitBroadcastCalls.Load())
	}
}
