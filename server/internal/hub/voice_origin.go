package hub

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/federation/voice"
)

// voiceCaller maps the root principal onto the identity facts the voice owner needs.
func voiceCallerOf(p principal) voice.Caller {
	return voice.NewCaller(p.Role, p.ID, p.PairHash, p.Extension, p.Manager, p.registeredDevice)
}

// trackLiveVoiceCall records an active voice WebSocket call for a verified, non-revoked registered full
// paired user device and returns a cleanup function called when the proxied socket ends. The registration
// state and voice rules live in hub/federation/voice; the extension-kind decision uses that manager's report.
func (h *Hub) trackLiveVoiceCall(origCtx context.Context, r *http.Request, managerID string) func() {
	return h.ext.voiceCalls.Track(r, managerID, voiceCallerOf(principalOf(origCtx)), h.extReportOf(managerID), h.isDeviceRevoked)
}

// verifyVoiceOriginDevice validates the X-Persona-Voice-Origin-Device header against active calls and the
// caller; see hub/federation/voice for the security boundary.
func (h *Hub) verifyVoiceOriginDevice(r *http.Request) string {
	return h.ext.voiceCalls.Verify(r, voice.NewVerifyInput(
		forwardedLocal(r),
		originDeviceID(r.Context()),
		voiceCallerOf(principalOf(r.Context())),
		h.isDeviceRevoked,
	))
}

// withVerifiedVoiceOrigin attaches the hub-verified paired device ID of an active voice call to r's
// context so downstream SendParams / keepUndelivered / relayHTTP preserve origin_device_id.
func (h *Hub) withVerifiedVoiceOrigin(r *http.Request) *http.Request {
	if dev := h.verifyVoiceOriginDevice(r); dev != "" {
		return r.WithContext(voice.WithDevice(r.Context(), dev))
	}
	return r
}
