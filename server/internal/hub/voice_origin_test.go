package hub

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
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The origin-attribution rules and their unit cases live in hub/federation/voice; this end-to-end test keeps the
// root wiring (send, startMain relay and header stripping) covered through the real Hub routes.
func TestVoiceDelegationSendAndStartMainEndToEnd(t *testing.T) {
	h := newTestHub(t)
	h.keepExtReport(assistantwire.AssistantID, &extwire.Report{
		VoiceExtensionsDeclared: true,
		VoiceExtensions:         []string{"voice"},
	})

	hubIn, assistantOut := io.Pipe()
	assistantIn, hubOut := io.Pipe()
	hp, ap := rpc.New("h", hubOut), rpc.New("a", assistantOut)
	gotSend := make(chan assistantwire.SendParams, 8)
	gotHTTP := make(chan assistantwire.HTTPRequest, 8)
	gotKept := make(chan assistantwire.KeepUndeliveredParams, 4)
	busyAhead := false
	ap.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case assistantwire.MethodSendParams:
			var p assistantwire.SendParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			gotSend <- p
			if busyAhead {
				return nil, &rpc.Error{Code: assistantwire.CodeUndeliveredAhead, Message: "busy"}
			}
			return map[string]any{"params": p.Params}, nil
		case assistantwire.MethodKeepUndelivered:
			var p assistantwire.KeepUndeliveredParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			gotKept <- p
			return assistantwire.KeepUndeliveredResult{
				Undelivered: &proto.UndeliveredMessage{ID: "voice-kept", State: proto.UndeliveredWaiting},
			}, nil
		case assistantwire.MethodHTTP:
			var req assistantwire.HTTPRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			gotHTTP <- req
			return assistantwire.HTTPResponse{Status: http.StatusOK, Body: []byte(`{"session":{"machine_id":"m1","session_id":"main1"}}`)}, nil
		default:
			return nil, errors.New("unexpected " + method)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	go hp.Serve(ctx, hubIn)
	go ap.Serve(ctx, assistantIn)
	t.Cleanup(func() {
		cancel()
		hp.Close(io.EOF)
		ap.Close(io.EOF)
		_ = hubIn.Close()
		_ = assistantIn.Close()
		_ = hubOut.Close()
		_ = assistantOut.Close()
	})
	h.bus.current = map[string]*busConn{busAssistant: {peer: hp}}
	h.assistant.mu.Lock()
	h.assistant.profile = &assistantwire.Profile{MachineID: "m1", Main: "main1", MainMachineID: "m1"}
	h.assistant.mu.Unlock()
	m := &Machine{cfg: MachineConfig{ID: "m1", Name: "m1"}}

	// Helper to invoke sendMessageOnce with hub master token.
	runSend := func(clientMsgID, voiceHeader string) {
		body := map[string]any{"text": "帮我给 Claude Duet 发消息", "client_msg_id": clientMsgID}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m1/main1/messages", nil)
		r.SetPathValue("sid", "main1")
		if voiceHeader != "" {
			r.Header.Set(extwire.HeaderVoiceOriginDevice, voiceHeader)
		}
		r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: roleFull}))
		w := httptest.NewRecorder()
		h.sendMessageOnce(w, r, m, body)
	}

	// Open an active live voice /ws for dev_phone_live.
	wsReq := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/voice/ws", nil)
	wsReq.Header.Set("Upgrade", "websocket")
	pairedCtx := context.WithValue(context.Background(), principalKey{}, principal{
		ID:               "dev_phone_live",
		Role:             roleFull,
		registeredDevice: true,
	})
	doneVoice := h.trackLiveVoiceCall(pairedCtx, wsReq, assistantwire.AssistantID)

	// A. Voice delegation (client_msg_id: voice-...) gets OriginDeviceID=dev_phone_live while keeping Human=false.
	runSend("voice-0011223344556677", "dev_phone_live")
	sp := <-gotSend
	if sp.OriginDeviceID != "dev_phone_live" {
		t.Fatalf("voice send OriginDeviceID = %q, want dev_phone_live", sp.OriginDeviceID)
	}
	if sp.Human {
		t.Fatalf("voice send must not elevate Human=true")
	}

	// B. Non-voice client_msg_id does NOT get voice OriginDeviceID even while voice /ws is active.
	runSend("bg-0011223344556677", "dev_phone_live")
	sp = <-gotSend
	if sp.OriginDeviceID != "" {
		t.Fatalf("non-voice client_msg_id OriginDeviceID = %q, want empty", sp.OriginDeviceID)
	}

	// C. Queued voice delegation (keepUndelivered) preserves OriginDeviceID and CredentialID for revocation checks.
	busyAhead = true
	runSend("voice-kept11223344", "dev_phone_live")
	<-gotSend
	kp := <-gotKept
	if kp.OriginDeviceID != "dev_phone_live" || kp.CredentialID != "dev_phone_live" {
		t.Fatalf("keepUndelivered = (cred=%q, origin=%q), want (dev_phone_live, dev_phone_live)", kp.CredentialID, kp.OriginDeviceID)
	}
	if kp.Human {
		t.Fatalf("keepUndelivered for voice must not elevate Human=true")
	}
	busyAhead = false

	// D. startMain (POST /api/v1/assistant/conversations) gets X-Persona-Device-Id=dev_phone_live and strips the voice header.
	routes := h.routes()
	startReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations", strings.NewReader(`{"prompt":"voice start","main":true}`))
	startReq.RemoteAddr = "127.0.0.1:12345"
	startReq.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	startReq.Header.Set(extwire.HeaderVoiceOriginDevice, "dev_phone_live")
	sw := httptest.NewRecorder()
	routes.ServeHTTP(sw, startReq)
	if sw.Code != http.StatusOK {
		t.Fatalf("startMain status = %d body = %s", sw.Code, sw.Body.String())
	}
	fwd := <-gotHTTP
	hdr := http.Header(fwd.Header)
	if got := hdr.Get(assistantwire.DeviceIDHeader); got != "dev_phone_live" {
		t.Fatalf("startMain DeviceIDHeader = %q, want dev_phone_live", got)
	}
	if got := hdr.Get(extwire.HeaderVoiceOriginDevice); got != "" {
		t.Fatalf("startMain leaked %s = %q", extwire.HeaderVoiceOriginDevice, got)
	}
	if fwd.Human {
		t.Fatalf("startMain for voice must not elevate Human=true")
	}

	// E. After the voice /ws ends, both sendMessageOnce and startMain drop back to empty OriginDeviceID.
	doneVoice()
	runSend("voice-afterend1122", "dev_phone_live")
	sp = <-gotSend
	if sp.OriginDeviceID != "" {
		t.Fatalf("post-call voice send OriginDeviceID = %q, want empty", sp.OriginDeviceID)
	}

	afterStart := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations", strings.NewReader(`{"prompt":"after call","main":true}`))
	afterStart.RemoteAddr = "127.0.0.1:12345"
	afterStart.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	afterStart.Header.Set(extwire.HeaderVoiceOriginDevice, "dev_phone_live")
	aw := httptest.NewRecorder()
	routes.ServeHTTP(aw, afterStart)
	if aw.Code != http.StatusOK {
		t.Fatalf("post-call startMain status = %d body = %s", aw.Code, aw.Body.String())
	}
	fwdAfter := <-gotHTTP
	if got := http.Header(fwdAfter.Header).Get(assistantwire.DeviceIDHeader); got != "" {
		t.Fatalf("post-call startMain DeviceIDHeader = %q, want empty", got)
	}
}

// TestVoiceOriginKeptWhenDefaultManagerOffline proves a briefly disconnected default manager must not
// drop the verified device: queued/offline messages still carry origin_device_id, so origin verification
// depends on the live call registry, not on the manager handshake being online.
func TestVoiceOriginKeptWhenDefaultManagerOffline(t *testing.T) {
	h := newTestHub(t)
	h.keepExtReport(assistantwire.AssistantID, &extwire.Report{
		VoiceExtensionsDeclared: true,
		VoiceExtensions:         []string{"voice"},
	})
	h.bus.mu.Lock()
	h.bus.current = map[string]*busConn{busAssistant: {}}
	h.bus.mu.Unlock()

	p := principal{Role: roleFull, ID: "dev_phone_a", registeredDevice: true}
	wsReq := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/voice/ws", nil)
	wsReq.Header.Set("Upgrade", "websocket")
	done := h.trackLiveVoiceCall(context.WithValue(context.Background(), principalKey{}, p), wsReq, assistantwire.AssistantID)
	defer done()

	// Default manager goes briefly offline (connection removed), as during a restart.
	h.bus.mu.Lock()
	delete(h.bus.current, assistantwire.AssistantID)
	h.bus.mu.Unlock()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m1/s1/messages", strings.NewReader(`{}`))
	req.Header.Set(extwire.HeaderVoiceOriginDevice, "dev_phone_a")
	req = req.WithContext(context.WithValue(req.Context(), principalKey{}, principal{Role: roleFull}))
	if got := h.verifyVoiceOriginDevice(req); got != "dev_phone_a" {
		t.Fatalf("origin lost while default manager offline: %q, want dev_phone_a", got)
	}
}

// TestVoiceCallOnOtherManagerRegisters proves a voice extension on a non-default manager is tracked and
// attributed using that manager's own report, even when the default manager reports no voice.
func TestVoiceCallOnOtherManagerRegisters(t *testing.T) {
	h := newTestHub(t)
	h.keepExtReport(assistantwire.AssistantID, &extwire.Report{
		VoiceExtensionsDeclared: true,
		VoiceExtensions:         nil, // default manager has voice switched off
	})
	h.keepExtReport("m-other", &extwire.Report{
		VoiceExtensionsDeclared: true,
		VoiceExtensions:         []string{"voice-pkg"},
	})

	p := principal{Role: roleFull, ID: "dev_other", registeredDevice: true}
	wsReq := httptest.NewRequest(http.MethodGet, "/api/v1/extensions/voice-pkg/ws", nil)
	wsReq.Header.Set("Upgrade", "websocket")
	done := h.trackLiveVoiceCall(context.WithValue(context.Background(), principalKey{}, p), wsReq, "m-other")
	defer done()

	extPrincipal := principal{ID: "extension:voice-pkg", Role: roleExtension, Extension: "voice-pkg", Manager: "m-other"}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m1/s1/messages", strings.NewReader(`{}`))
	req.Header.Set(extwire.HeaderVoiceOriginDevice, "dev_other")
	req = req.WithContext(context.WithValue(req.Context(), principalKey{}, extPrincipal))
	if got := h.verifyVoiceOriginDevice(req); got != "dev_other" {
		t.Fatalf("other-manager voice origin = %q, want dev_other", got)
	}
}
