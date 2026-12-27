package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type staleListHub struct {
	*fakeDeviceRelayHub
	onList func(context.Context) (wire.DeviceRelayDevicesResult, error)
}

func (h *staleListHub) DeviceRelayDevices(ctx context.Context, _ wire.DeviceRelayDevicesParams) (wire.DeviceRelayDevicesResult, error) {
	return h.onList(ctx)
}

func TestBridgeErrorPropagationCallIDAndBounds(t *testing.T) {
	if err := mapRPCError(ext.ErrClosed); !errors.Is(err, ext.ErrClosed) || !errors.Is(err, errUnavailable) {
		t.Fatalf("mapRPCError(ext.ErrClosed) must preserve both ext.ErrClosed and errUnavailable, got %v", err)
	}
	if err := mapRPCError(context.Canceled); !errors.Is(err, context.Canceled) || !errors.Is(err, errCancelled) {
		t.Fatalf("mapRPCError(context.Canceled) must preserve both context.Canceled and errCancelled, got %v", err)
	}
	if err := mapRPCError(context.DeadlineExceeded); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, errTimeout) {
		t.Fatalf("mapRPCError(context.DeadlineExceeded) must preserve both context.DeadlineExceeded and errTimeout, got %v", err)
	}

	hub := newFakeDeviceRelayHub(sampleDevice("dev_1", "Phone 1", "M1", true, true))
	var callCalls atomic.Int32
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, _ phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		callCalls.Add(1)
		return okCallResult(p, map[string]any{}), nil
	}
	bridge := newPhoneControlBridge(hub)

	// Pre-cancelled context must fail fast without dispatching DeviceRelayCall or DeviceRelayCancel.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := bridge.Observe(cancelledCtx, "dev_1", "pc_precancel", screenObserveRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on pre-cancelled Observe, got %v", err)
	}
	if callCalls.Load() != 0 {
		t.Fatalf("pre-cancelled Observe must not call DeviceRelayCall, got %d", callCalls.Load())
	}
	hub.mu.Lock()
	cancelCount := len(hub.cancels)
	hub.mu.Unlock()
	if cancelCount != 0 {
		t.Fatalf("pre-cancelled Observe must not send DeviceRelayCancel, got %d", cancelCount)
	}

	// Mismatched CallID must be rejected.
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, _ phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		return wire.DeviceRelayCallResult{
			CallID:   "pc_wrong_id",
			DeviceID: p.DeviceID,
			Channel:  phoneControlChannel,
			Ok:       true,
			Result:   wire.DeviceRelayResult(`{}`),
		}, nil
	}
	if _, err := bridge.Observe(context.Background(), "dev_1", "pc_expected_id", screenObserveRequest{}); !errors.Is(err, errUnavailable) || !strings.Contains(err.Error(), "call_id_mismatch") {
		t.Fatalf("expected call_id_mismatch error, got %v", err)
	}

	// Oversized relay result must fail closed before JSON decoding.
	oversized := `{"detail":"` + strings.Repeat("a", 9<<20) + `"}`
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, _ phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		return wire.DeviceRelayCallResult{
			CallID:   p.CallID,
			DeviceID: p.DeviceID,
			Channel:  phoneControlChannel,
			Ok:       true,
			Result:   wire.DeviceRelayResult(oversized),
		}, nil
	}
	if _, err := bridge.DeviceState(context.Background(), "dev_1"); !errors.Is(err, errUnavailable) || !strings.Contains(err.Error(), relayErrorResponseTooLarge) {
		t.Fatalf("expected response_too_large rejection, got %v", err)
	}
}

func TestDiscoverDevicesStaleCacheWriteBack(t *testing.T) {
	devOnline := sampleDevice("dev_1", "Phone 1", "M1", true, true)
	devOffline := sampleDevice("dev_1", "Phone 1", "M1", true, true)
	devOffline.Online = false

	inFirstList := make(chan struct{})
	releaseFirstList := make(chan struct{})
	var listCalls atomic.Int32

	hub := &staleListHub{
		fakeDeviceRelayHub: newFakeDeviceRelayHub(devOnline),
		onList: func(_ context.Context) (wire.DeviceRelayDevicesResult, error) {
			n := listCalls.Add(1)
			if n == 1 {
				close(inFirstList)
				<-releaseFirstList
				return wire.DeviceRelayDevicesResult{Devices: []wire.DeviceRelayDevice{devOnline}}, nil
			}
			return wire.DeviceRelayDevicesResult{Devices: []wire.DeviceRelayDevice{devOffline}}, nil
		},
	}

	a := newApp()
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), nil), hub); err != nil {
		t.Fatal(err)
	}

	firstDone := make(chan error, 1)
	go func() {
		_, err := a.discoverDevices(context.Background(), false)
		firstDone <- err
	}()

	<-inFirstList
	// While first ListDevices is in flight, device disconnects and invalidates cache.
	a.recordDevice("dev_1", errDeviceDisconnected)
	close(releaseFirstList)
	if err := <-firstDone; err != nil {
		t.Fatalf("first discoverDevices failed: %v", err)
	}

	// Next cached discoverDevices must NOT serve the stale pre-invalidation snapshot.
	devices, err := a.discoverDevices(context.Background(), false)
	if err != nil {
		t.Fatalf("second discoverDevices failed: %v", err)
	}
	if listCalls.Load() < 2 {
		t.Fatalf("stale in-flight ListDevices resurrected invalidated cache (listCalls=%d)", listCalls.Load())
	}
	if len(devices) != 1 || devices[0].online {
		t.Fatalf("expected fresh offline status after invalidation, got %+v", devices)
	}
}

func TestScreenshotBoundsAndDecompressionBomb(t *testing.T) {
	// A small valid PNG whose declared dimensions exceed visualMaxDecodedEdge (1440px)
	// must be refused by analyzeScreenshotLuma before full pixel decoding.
	bigImg := image.NewPaletted(image.Rect(0, 0, visualMaxDecodedEdge+100, visualMaxDecodedEdge+100), color.Palette{color.Black, color.White})
	var buf bytes.Buffer
	if err := png.Encode(&buf, bigImg); err != nil {
		t.Fatalf("encode oversized png: %v", err)
	}
	if _, _, ok := analyzeScreenshotLuma(buf.Bytes()); ok {
		t.Fatal("analyzeScreenshotLuma decoded image exceeding visualMaxDecodedEdge instead of refusing before decode")
	}

	// formatScreenshotCapture must reject payloads exceeding hubVisionMaxImageBytes (2 MiB).
	oversizedRaw := bytes.Repeat([]byte("A"), hubVisionMaxImageBytes+16)
	obs := screenObserveResponse{
		Screenshot: &screenScreenshot{
			MimeType:   "image/png",
			DataBase64: base64.StdEncoding.EncodeToString(oversizedRaw),
		},
	}
	if _, err := formatScreenshotCapture(deviceEntry{id: "dev_1"}, obs, t.TempDir()); err == nil {
		t.Fatal("formatScreenshotCapture must reject screenshots larger than hubVisionMaxImageBytes")
	}
}

func TestDecodeURISchemesAndPageStateBounds(t *testing.T) {
	t.Run("decode rejects trailing malformed JSON token", func(t *testing.T) {
		var in struct {
			Device string `json:"device"`
		}
		for _, raw := range []string{
			`{"device":"a"}]`,
			`{"device":"a"}}`,
			`{"device":"a"} {"device":"b"}`,
			`{"device":"a"} 123`,
		} {
			if err := decode(json.RawMessage(raw), &in); err == nil {
				t.Fatalf("decode(%s) succeeded, want trailing JSON error", raw)
			}
		}
		if err := decode(json.RawMessage("  null  "), &in); err != nil {
			t.Fatalf("decode(whitespace null) failed: %v", err)
		}
	})

	t.Run("URI scheme checks block underscore bypass and opaque Android intents", func(t *testing.T) {
		for _, bad := range []string{
			"open weixin_http://pay",
			"jump via intent:#Intent;package=com.eg.android.AlipayGphone;end",
			"run javascript:alert(1)",
			"dial tel:10086",
		} {
			if err := rejectAppURIScheme(bad, "goal"); !errors.Is(err, errInvalidArgument) {
				t.Fatalf("rejectAppURIScheme(%q) = %v, want errInvalidArgument", bad, err)
			}
		}
		for _, okGoal := range []string{
			"打开 https://example.com/path 查看信息",
			"备注: 请查看订单 10:30 送达",
			"data: 100 条记录",
		} {
			if err := rejectAppURIScheme(okGoal, "goal"); err != nil {
				t.Fatalf("rejectAppURIScheme falsely rejected %q: %v", okGoal, err)
			}
		}
		for _, badLaunch := range []string{
			"intent:#Intent;package=com.eg.android.AlipayGphone;end",
			"tel:10086",
			"javascript:alert(1)",
			"file:/etc/passwd",
		} {
			if err := rejectAnyURIScheme(badLaunch); err == nil {
				t.Fatalf("rejectAnyURIScheme(%q) succeeded, want error", badLaunch)
			}
		}
		for _, okLaunch := range []string{"com.tencent.mm", "Settings", "App: Demo"} {
			if err := rejectAnyURIScheme(okLaunch); err != nil {
				t.Fatalf("rejectAnyURIScheme falsely rejected %q: %v", okLaunch, err)
			}
		}
	})

	t.Run("page detail validates device id, readState/initWithHub guard nil, discovery drops malformed ids", func(t *testing.T) {
		if _, err := readState(nil); err == nil {
			t.Fatal("readState(nil) must return error instead of panicking")
		}
		a := newApp()
		if _, err := a.initWithHub(context.Background(), nil, nil); err == nil {
			t.Fatal("initWithHub(nil) must return error instead of panicking")
		}

		hub := newFakeDeviceRelayHub(sampleDevice("dev_1", "Phone 1", "M1", true, true))
		if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), nil), hub); err != nil {
			t.Fatal(err)
		}

		// Malformed device ID in detail Values must be rejected instead of poisoning View.State.
		res, err := a.action(context.Background(), &ext.UIRequest{
			UIParams: wire.UIParams{
				Action: "detail",
				Values: map[string]string{"task_id": "hp_1", "device": "bad/device:id"},
			},
		})
		if err == nil {
			_, backErr := a.action(context.Background(), &ext.UIRequest{
				UIParams: wire.UIParams{
					Action: "back",
					State:  res.View.State,
				},
			})
			t.Fatalf("detail accepted malformed device ID and poisoned page state (subsequent back err=%v)", backErr)
		}

		// Malformed remote DeviceIDs must be dropped by buildDiscoveredDevices.
		badRaw := []wire.DeviceRelayDevice{
			{DeviceID: "bad:id/../../etc", Channel: phoneControlChannel, Name: "Evil", Online: true},
			{DeviceID: wire.DeviceRelayDeviceID(strings.Repeat("x", 129)), Channel: phoneControlChannel, Name: "TooLong", Online: true},
			{DeviceID: "dev_valid_1", CredentialID: "bad/cred", Channel: phoneControlChannel, Name: "Good", Online: true},
		}
		discovered := buildDiscoveredDevices(badRaw, "")
		if len(discovered) != 1 || discovered[0].id != "dev_valid_1" || discovered[0].credentialID != "" {
			t.Fatalf("expected only valid device with scrubbed credentialID, got %+v", discovered)
		}

		// Control characters in actions.do request_id must be rejected.
		if _, err := a.connector(context.Background(), "actions.do", mustJSON(map[string]any{
			"contribution": connectorID,
			"request_id":   "req\n1",
			"name":         "personaphone_cancel_task",
			"args":         map[string]any{"task_id": "hp_1"},
		})); err == nil {
			t.Fatal("expected control character request_id to be rejected")
		}
	})
}
