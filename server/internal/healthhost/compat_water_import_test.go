package healthhost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

type fakeWaterExtensions struct {
	before    *assistantwire.WaterExtension
	after     *assistantwire.WaterExtension
	err       error
	reads     int
	disables  int
	disableOK bool
}

func (f *fakeWaterExtensions) WaterExtension(context.Context, bool) (*assistantwire.WaterExtension, error) {
	f.reads++
	if f.err != nil {
		return nil, f.err
	}
	if f.reads > 1 && f.after != nil {
		return f.after, nil
	}
	return f.before, nil
}

func (f *fakeWaterExtensions) DisableWaterExtension(http.ResponseWriter, *http.Request, string) bool {
	f.disables++
	return f.disableOK
}

type recordingWaterImportTransport struct {
	calls        int
	validateOnly []bool
	storageKeys  []string
}

func (t *recordingWaterImportTransport) ServeInternalHTTP(w http.ResponseWriter, r *http.Request, _, _ string, header http.Header) error {
	t.calls++
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	var body struct {
		ValidateOnly bool `json:"validate_only"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return err
	}
	t.validateOnly = append(t.validateOnly, body.ValidateOnly)
	t.storageKeys = append(t.storageKeys, header.Get(compatWaterStorageKeyHeader))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"accepted":true}`))
	return nil
}

func TestClaimedWaterImportInvalidStateDoesNotDisable(t *testing.T) {
	water := &fakeWaterExtensions{before: &assistantwire.WaterExtension{
		StorageKey: "water-key", Version: "1.0.0", Enabled: true,
		Config: json.RawMessage(`{}`), State: json.RawMessage(`not-json`),
	}}
	transport := &recordingWaterImportTransport{}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/health/intake/import", nil)
	if err := serveClaimedWaterImport(w, r, transport, water); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid source = %d %s, want 400", w.Code, w.Body.String())
	}
	if water.disables != 0 || transport.calls != 0 {
		t.Fatalf("invalid source disabled Water or reached plugin: disables=%d calls=%d", water.disables, transport.calls)
	}
}

func TestClaimedWaterImportValidatesBeforeDisableAndImportsFinalState(t *testing.T) {
	before := &assistantwire.WaterExtension{
		StorageKey: "water-key", Version: "1.0.0", Enabled: true,
		Config: json.RawMessage(`{"goal_ml":2000}`), State: json.RawMessage(`{"records":[]}`),
	}
	after := *before
	after.Enabled = false
	water := &fakeWaterExtensions{before: before, after: &after, disableOK: true}
	transport := &recordingWaterImportTransport{}

	r := compatRequest("full", http.MethodPost, "/api/v1/assistant/health/intake/import", nil, false, false)
	w := httptest.NewRecorder()
	handled := CompatWithWater(w, r, func() Projection { return Projection{Authority: AuthorityClaimed} }, transport, water)
	if !handled || w.Code != http.StatusOK {
		t.Fatalf("handled=%v code=%d body=%s", handled, w.Code, w.Body.String())
	}
	if water.disables != 1 || water.reads != 2 {
		t.Fatalf("disable=%d reads=%d", water.disables, water.reads)
	}
	if transport.calls != 2 || len(transport.validateOnly) != 2 ||
		transport.validateOnly[0] != true || transport.validateOnly[1] != false {
		t.Fatalf("plugin sequence calls=%d validate=%v", transport.calls, transport.validateOnly)
	}
	for i, key := range transport.storageKeys {
		if key != before.StorageKey {
			t.Fatalf("call %d storage key = %q", i, key)
		}
	}
}

func TestCompatIntakeForwardsTrustedWaterStatus(t *testing.T) {
	for _, tc := range []struct {
		name          string
		installed     *assistantwire.WaterExtension
		wantInstalled string
		wantEnabled   string
	}{
		{name: "enabled", installed: &assistantwire.WaterExtension{Enabled: true}, wantInstalled: "1", wantEnabled: "1"},
		{name: "disabled", installed: &assistantwire.WaterExtension{}, wantInstalled: "1"},
		{name: "absent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			water := &fakeWaterExtensions{before: tc.installed}
			transport := &recordingCompatTransport{}
			r := compatRequest("full", http.MethodGet, "/api/v1/assistant/health/intake", nil, false, false)
			w := httptest.NewRecorder()
			if handled := CompatWithWater(w, r, func() Projection { return Projection{Authority: AuthorityClaimed} }, transport, water); !handled {
				t.Fatal("intake was not handled")
			}
			if w.Code != http.StatusOK || transport.calls != 1 || water.reads != 1 {
				t.Fatalf("code=%d calls=%d reads=%d", w.Code, transport.calls, water.reads)
			}
			if got := transport.header.Get(compatWaterInstalledHeader); got != tc.wantInstalled {
				t.Fatalf("installed header = %q, want %q", got, tc.wantInstalled)
			}
			if got := transport.header.Get(compatWaterEnabledHeader); got != tc.wantEnabled {
				t.Fatalf("enabled header = %q, want %q", got, tc.wantEnabled)
			}
		})
	}
}

func TestCompatIntakeWaterStatusFailureStopsBeforePlugin(t *testing.T) {
	water := &fakeWaterExtensions{err: errors.New("state unavailable")}
	transport := &recordingCompatTransport{}
	r := compatRequest("full", http.MethodGet, "/api/v1/assistant/health/intake", nil, false, false)
	w := httptest.NewRecorder()
	if handled := CompatWithWater(w, r, func() Projection { return Projection{Authority: AuthorityClaimed} }, transport, water); !handled {
		t.Fatal("intake was not handled")
	}
	if w.Code != http.StatusServiceUnavailable || transport.calls != 0 {
		t.Fatalf("code=%d calls=%d, want 503 without a plugin request", w.Code, transport.calls)
	}
}

type explicitWriteRecorder struct {
	*httptest.ResponseRecorder
	wroteHeader bool
}

func (r *explicitWriteRecorder) WriteHeader(code int) {
	r.wroteHeader = true
	r.ResponseRecorder.WriteHeader(code)
}

func (r *explicitWriteRecorder) Write(p []byte) (int, error) {
	r.wroteHeader = true
	return r.ResponseRecorder.Write(p)
}

func TestClaimedWaterImportInvalidAfterStateWrites400(t *testing.T) {
	before := &assistantwire.WaterExtension{
		StorageKey: "water-key", Version: "1.0.0", Enabled: true,
		Config: json.RawMessage(`{"goal_ml":2000}`), State: json.RawMessage(`{"records":[]}`),
	}
	after := *before
	after.Enabled = false
	after.State = json.RawMessage(`{"records":[`)
	water := &fakeWaterExtensions{before: before, after: &after, disableOK: true}
	transport := &recordingWaterImportTransport{}

	r := compatRequest("full", http.MethodPost, "/api/v1/assistant/health/intake/import", nil, false, false)
	rec := &explicitWriteRecorder{ResponseRecorder: httptest.NewRecorder()}
	handled := CompatWithWater(rec, r, func() Projection { return Projection{Authority: AuthorityClaimed} }, transport, water)
	if !handled {
		t.Fatal("import was not handled")
	}
	if !rec.wroteHeader {
		t.Fatal("handler returned without writing any HTTP response (silent 200 OK)")
	}
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "water_import_failed") {
		t.Fatalf("invalid post-disable state = %d %s, want 400 water_import_failed", rec.Code, rec.Body.String())
	}
	if transport.calls != 1 {
		t.Fatalf("plugin calls = %d, want 1 (validate-only before disable)", transport.calls)
	}
}

func TestClaimedWaterImportEmptyOrWhitespaceJSONNormalizes(t *testing.T) {
	cases := []struct {
		name         string
		beforeConfig json.RawMessage
		beforeState  json.RawMessage
		afterState   json.RawMessage
	}{
		{name: "empty slices", beforeConfig: json.RawMessage{}, beforeState: json.RawMessage{}, afterState: json.RawMessage{}},
		{name: "whitespace only", beforeConfig: json.RawMessage(" \t\n"), beforeState: json.RawMessage("   \n"), afterState: json.RawMessage("\r\n ")},
		{name: "valid before empty after", beforeConfig: json.RawMessage(`{}`), beforeState: json.RawMessage(`{"records":[]}`), afterState: json.RawMessage(" ")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := &assistantwire.WaterExtension{
				StorageKey: "water-key", Version: "1.0.0", Enabled: true,
				Config: tc.beforeConfig, State: tc.beforeState,
			}
			after := *before
			after.Enabled = false
			after.State = tc.afterState
			water := &fakeWaterExtensions{before: before, after: &after, disableOK: true}
			transport := &recordingWaterImportTransport{}

			r := compatRequest("full", http.MethodPost, "/api/v1/assistant/health/intake/import", nil, false, false)
			rec := &explicitWriteRecorder{ResponseRecorder: httptest.NewRecorder()}
			handled := CompatWithWater(rec, r, func() Projection { return Projection{Authority: AuthorityClaimed} }, transport, water)
			if !handled || !rec.wroteHeader || rec.Code != http.StatusOK {
				t.Fatalf("handled=%v wroteHeader=%v code=%d body=%s", handled, rec.wroteHeader, rec.Code, rec.Body.String())
			}
			if transport.calls != 2 {
				t.Fatalf("plugin calls = %d, want 2", transport.calls)
			}
		})
	}
}

func TestClaimedWaterImportRawJSONInvariantRapid(t *testing.T) {
	drawRaw := func(rt *rapid.T, label string) (json.RawMessage, bool) {
		kind := rapid.IntRange(0, 5).Draw(rt, label)
		switch kind {
		case 0:
			return nil, true
		case 1:
			return json.RawMessage{}, true
		case 2:
			return json.RawMessage(" \t\n "), true
		case 3:
			return json.RawMessage(`{}`), true
		case 4:
			return json.RawMessage(`{"records":[1,2]}`), true
		default:
			return json.RawMessage(`{"broken":`), false
		}
	}
	rapid.Check(t, func(rt *rapid.T) {
		beforeCfg, beforeCfgOK := drawRaw(rt, "before_config")
		beforeState, beforeStateOK := drawRaw(rt, "before_state")
		afterState, afterStateOK := drawRaw(rt, "after_state")
		enabled := rapid.Bool().Draw(rt, "enabled")

		before := &assistantwire.WaterExtension{
			StorageKey: "water-key", Version: "1.0.0", Enabled: enabled,
			Config: beforeCfg, State: beforeState,
		}
		after := *before
		after.Enabled = false
		after.State = afterState

		water := &fakeWaterExtensions{before: before, after: &after, disableOK: true}
		transport := &recordingWaterImportTransport{}

		r := compatRequest("full", http.MethodPost, "/api/v1/assistant/health/intake/import", nil, false, false)
		rec := &explicitWriteRecorder{ResponseRecorder: httptest.NewRecorder()}
		handled := CompatWithWater(rec, r, func() Projection { return Projection{Authority: AuthorityClaimed} }, transport, water)
		if !handled {
			rt.Fatal("import route not handled")
		}
		if !rec.wroteHeader {
			rt.Fatalf("silent unwritten response (default 200) for beforeCfgOK=%v beforeStateOK=%v afterStateOK=%v",
				beforeCfgOK, beforeStateOK, afterStateOK)
		}
		switch {
		case !beforeCfgOK || !beforeStateOK:
			if rec.Code != http.StatusBadRequest || water.disables != 0 || transport.calls != 0 {
				rt.Fatalf("invalid before: code=%d disables=%d calls=%d", rec.Code, water.disables, transport.calls)
			}
		case !afterStateOK:
			if rec.Code != http.StatusBadRequest || transport.calls != 1 {
				rt.Fatalf("invalid after: code=%d calls=%d", rec.Code, transport.calls)
			}
		default:
			if rec.Code != http.StatusOK || transport.calls != 2 {
				rt.Fatalf("valid payload failed: code=%d body=%s calls=%d", rec.Code, rec.Body.String(), transport.calls)
			}
		}
	})
}
