package httpauth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

const testDevicePrefTarget = devicewire.DevicePrefTargetID("0123456789abcdef01234567")

type stubDevicePrefsHost struct {
	allowFull *bool
	targets   func() assistantwire.DevicePrefTargets
	relay     func(context.Context, json.RawMessage) (assistantwire.DevicePrefReply, error)
}

func (s stubDevicePrefsHost) IsFull(*http.Request) bool                { return *s.allowFull }
func (s stubDevicePrefsHost) Targets() assistantwire.DevicePrefTargets { return s.targets() }
func (s stubDevicePrefsHost) Relay(ctx context.Context, raw json.RawMessage) (assistantwire.DevicePrefReply, error) {
	return s.relay(ctx, raw)
}
func (s stubDevicePrefsHost) Logf(string, ...any) {}

func TestDevicePrefsHTTPRoutes(t *testing.T) {
	var allowFull bool
	var relayedCalls []assistantwire.DevicePrefCall
	mux := http.NewServeMux()
	httpauth.RegisterDevicePrefRoutes(mux, stubDevicePrefsHost{
		allowFull: &allowFull,
		targets: func() assistantwire.DevicePrefTargets {
			return assistantwire.DevicePrefTargets{
				Targets: []assistantwire.DevicePrefTarget{{ID: testDevicePrefTarget, Kind: devicewire.DevicePrefClientKindBrowser}},
			}
		},
		relay: func(_ context.Context, raw json.RawMessage) (assistantwire.DevicePrefReply, error) {
			var call assistantwire.DevicePrefCall
			if err := json.Unmarshal(raw, &call); err != nil {
				return assistantwire.DevicePrefReply{}, err
			}
			relayedCalls = append(relayedCalls, call)
			if call.Query.Change == nil {
				return assistantwire.DevicePrefReply{
					DevicePrefResult: devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOk, Value: devicewire.DevicePrefValueOff, Default: devicewire.DevicePrefValueOff},
					Target:           assistantwire.DevicePrefTarget{ID: testDevicePrefTarget, Kind: devicewire.DevicePrefClientKindBrowser},
				}, nil
			}
			return assistantwire.DevicePrefReply{
				DevicePrefResult: devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOk, Value: call.Query.Change.After},
				Target:           assistantwire.DevicePrefTarget{ID: testDevicePrefTarget, Kind: devicewire.DevicePrefClientKindBrowser},
			}, nil
		},
	})

	allowFull = false
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/v1/settings/device-prefs", ""},
		{http.MethodPost, "/api/v1/settings/device-prefs", `{"action":"get","target":"0123456789abcdef01234567","key":"device.theme"}`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s non-full = %d, want 403", tc.method, tc.path, rec.Code)
		}
	}

	allowFull = true
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/settings/device-prefs?query=terminal_local_output", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET list = %d %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Settings []devicewire.DevicePrefOption    `json:"settings"`
		Targets  []assistantwire.DevicePrefTarget `json:"targets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Settings) != 1 || list.Settings[0].Key != devicewire.DevicePrefKeyDeviceLabsTerminalLocalOutput || len(list.Targets) != 1 {
		t.Fatalf("unexpected list response: %+v", list)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/settings/device-prefs",
		bytes.NewBufferString(`{"action":"set","target":"0123456789abcdef01234567","key":"device.confirm_outward_actions","before":"on","value":"off"}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("protected key write = %d %s, want 403", rec.Code, rec.Body.String())
	}
	if len(relayedCalls) != 0 {
		t.Fatalf("protected write must not relay: %+v", relayedCalls)
	}

	// Retired graduated lab key is omitted from GET listings, while mixed-version GET requests relay cleanly (A6).
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/settings/device-prefs?query=staged_new_agent", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET retired query = %d %s", rec.Code, rec.Body.String())
	}
	var retiredList struct {
		Settings []devicewire.DevicePrefOption `json:"settings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &retiredList); err != nil || len(retiredList.Settings) != 0 {
		t.Fatalf("retired key must be omitted from list: %+v (%v)", retiredList, err)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/settings/device-prefs",
		bytes.NewBufferString(`{"action":"get","target":"0123456789abcdef01234567","key":"device.labs.staged_new_agent"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("retired lab key get = %d %s, want 200", rec.Code, rec.Body.String())
	}
	var retiredGetReply assistantwire.DevicePrefReply
	if err := json.Unmarshal(rec.Body.Bytes(), &retiredGetReply); err != nil || retiredGetReply.Status != devicewire.DevicePrefStatusOk {
		t.Fatalf("retired lab key get reply = %+v (%v)", retiredGetReply, err)
	}

	// Truly unknown keys still fail closed with 400 without relaying.
	beforeUnknown := len(relayedCalls)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/settings/device-prefs",
		bytes.NewBufferString(`{"action":"get","target":"0123456789abcdef01234567","key":"device.labs.unknown_key"}`)))
	if rec.Code != http.StatusBadRequest || len(relayedCalls) != beforeUnknown {
		t.Fatalf("unknown key = %d relayed=%d, want 400 without relay", rec.Code, len(relayedCalls)-beforeUnknown)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/settings/device-prefs",
		bytes.NewBufferString(`{"action":"set","target":"0123456789abcdef01234567","key":"device.pwa_install","before":"off","value":"on"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("gesture key = %d %s", rec.Code, rec.Body.String())
	}
	var gestureReply assistantwire.DevicePrefReply
	if err := json.Unmarshal(rec.Body.Bytes(), &gestureReply); err != nil || gestureReply.Status != devicewire.DevicePrefStatusUserGestureRequired {
		t.Fatalf("gesture reply = %+v (%v)", gestureReply, err)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/settings/device-prefs",
		bytes.NewBufferString(`{"action":"set","target":"0123456789abcdef01234567","key":"device.labs.terminal_local_output","before":"off","value":"on"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("set terminal_local_output = %d %s", rec.Code, rec.Body.String())
	}
	var setReply assistantwire.DevicePrefReply
	if err := json.Unmarshal(rec.Body.Bytes(), &setReply); err != nil || setReply.Status != devicewire.DevicePrefStatusOk || setReply.Value != devicewire.DevicePrefValueOn {
		t.Fatalf("set reply = %+v (%v)", setReply, err)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/settings/device-prefs",
		bytes.NewBufferString(`{"action":"set","target":"0123456789abcdef01234567","key":"device.labs.terminal_local_output","value":"on"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing before = %d, want 400", rec.Code)
	}
}
