package voice

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

// TestLiveCallOriginVerification preserves the Hub security boundary (#32282) after the rules and
// registry moved into this package: forged/multiple headers, no active call, pairing codes, non-voice
// extensions, forwarded local calls, ended calls and revoked devices all fail closed.
func TestLiveCallOriginVerification(t *testing.T) {
	calls := Calls{}
	reports := map[string]*extwire.Report{
		assistantwire.AssistantID: {
			VoiceExtensionsDeclared: true,
			VoiceExtensions:         []string{"voice", "talk"},
		},
		"m-relayed": {
			VoiceExtensionsDeclared: true,
			VoiceExtensions:         []string{"voice-pkg"},
		},
	}
	revoked := map[string]time.Time{}
	isRevoked := func(id string) bool { _, ok := revoked[id]; return ok }

	wsReq := func(path string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Upgrade", "websocket")
		return r
	}
	pairedCaller := func(id string) Caller {
		return Caller{registeredDevice: true, role: RoleFull, id: id}
	}
	sendReq := func(hdrs ...string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m1/s1/messages", strings.NewReader(`{}`))
		for _, v := range hdrs {
			r.Header.Add(extwire.HeaderVoiceOriginDevice, v)
		}
		return r
	}
	verify := func(r *http.Request, c Caller, authenticatedDevice string, forwardedLocal bool) string {
		return calls.Verify(r, VerifyInput{
			forwardedLocal:      forwardedLocal,
			authenticatedDevice: authenticatedDevice,
			caller:              c,
			revoked:             isRevoked,
		})
	}

	master := Caller{role: RoleFull}
	voicePkg := Caller{id: "extension:voice-pkg", role: RoleExtension, extension: "voice-pkg", manager: "m-relayed"}
	otherExt := Caller{id: "extension:lark", role: RoleExtension, extension: "lark", manager: "m-relayed"}
	assistantOtherExt := Caller{id: "extension:lark", role: RoleExtension, extension: "lark", manager: assistantwire.AssistantID}

	// 1. Without an active voice WebSocket, both master token and voice extension fail closed.
	if got := verify(sendReq("dev_phone_a"), master, "", false); got != "" {
		t.Fatalf("master without live call = %q, want empty", got)
	}
	if got := verify(sendReq("dev_phone_a"), voicePkg, "", false); got != "" {
		t.Fatalf("voice extension without live call = %q, want empty", got)
	}

	// 2. Non-voice extension /ws is NEVER tracked even for a registered full device.
	doneNonVoice := calls.Track(wsReq("/api/v1/extensions/not-voice/ws"), assistantwire.AssistantID, pairedCaller("dev_phone_a"), reports[assistantwire.AssistantID], isRevoked)
	defer doneNonVoice()
	if got := verify(sendReq("dev_phone_a"), master, "", false); got != "" {
		t.Fatalf("non-voice /ws tracked unexpectedly: %q", got)
	}

	// 3. Pairing code opening voice /ws is NEVER tracked.
	pairCaller := Caller{id: "pair_deadbeef", role: RoleFull, pairHash: "hash"}
	donePair := calls.Track(wsReq("/api/v1/extensions/voice/ws"), assistantwire.AssistantID, pairCaller, reports[assistantwire.AssistantID], isRevoked)
	defer donePair()
	if got := verify(sendReq("pair_deadbeef"), master, "", false); got != "" {
		t.Fatalf("pairing code voice /ws accepted: %q", got)
	}

	// 4. Built-in voice call on assistant manager -> master token succeeds ONLY for that paired device.
	doneBuiltin := calls.Track(wsReq("/api/v1/extensions/talk/ws"), assistantwire.AssistantID, pairedCaller("dev_phone_a"), reports[assistantwire.AssistantID], isRevoked)
	if got := verify(sendReq("dev_phone_a"), master, "", false); got != "dev_phone_a" {
		t.Fatalf("builtin voice with live call = %q, want dev_phone_a", got)
	}
	if got := verify(sendReq("dev_phone_other"), master, "", false); got != "" {
		t.Fatalf("builtin voice wrong device = %q, want empty", got)
	}
	// Non-voice extension on the SAME manager cannot piggyback on the active voice call.
	if got := verify(sendReq("dev_phone_a"), assistantOtherExt, "", false); got != "" {
		t.Fatalf("non-voice extension piggybacked on builtin voice call: %q", got)
	}
	// Forwarded local master call from a standby mesh member is rejected.
	if got := verify(sendReq("dev_phone_a"), master, "", true); got != "" {
		t.Fatalf("forwardedLocal accepted voice origin: %q", got)
	}
	// Header smuggling (multiple values / comma-joined) is rejected.
	if got := verify(sendReq("dev_phone_a", "dev_phone_b"), master, "", false); got != "" {
		t.Fatalf("multi-value header accepted: %q", got)
	}
	if got := verify(sendReq("dev_phone_a,dev_phone_b"), master, "", false); got != "" {
		t.Fatalf("comma-joined header accepted: %q", got)
	}
	// Another paired device keeps its own identity: the authenticated device blocks the header override.
	if got := verify(sendReq("dev_phone_a"), pairedCaller("dev_phone_b"), "dev_phone_b", false); got != "" {
		t.Fatalf("paired device identity overridden: got %q, want empty", got)
	}
	// Once the voice WebSocket closes, attribution immediately stops.
	doneBuiltin()
	if got := verify(sendReq("dev_phone_a"), master, "", false); got != "" {
		t.Fatalf("ended voice call still accepted: %q", got)
	}

	// 5. Marketplace / relayed voice package on extension token -> ONLY exact (manager, extID, device) matches.
	donePkg := calls.Track(wsReq("/api/v1/extensions/voice-pkg/ws"), "m-relayed", pairedCaller("dev_phone_pkg"), reports["m-relayed"], isRevoked)
	defer donePkg()
	if got := verify(sendReq("dev_phone_pkg"), voicePkg, "", false); got != "dev_phone_pkg" {
		t.Fatalf("voice package with live call = %q, want dev_phone_pkg", got)
	}
	if got := verify(sendReq("dev_phone_pkg"), otherExt, "", false); got != "" {
		t.Fatalf("other extension on same manager piggybacked: %q", got)
	}
	if got := verify(sendReq("dev_phone_pkg"), master, "", false); got != "" {
		t.Fatalf("master token piggybacked on relayed manager voice call: %q", got)
	}

	// 6. Revoking the device immediately rejects attribution even while tracked.
	revoked["dev_phone_pkg"] = time.Now()
	if got := verify(sendReq("dev_phone_pkg"), voicePkg, "", false); got != "" {
		t.Fatalf("revoked device still accepted: %q", got)
	}
}

func TestDeviceContextRoundTrip(t *testing.T) {
	ctx := WithDevice(context.Background(), "dev_phone_a")
	if got := DeviceFromContext(ctx); got != "dev_phone_a" {
		t.Fatalf("DeviceFromContext = %q, want dev_phone_a", got)
	}
	if got := DeviceFromContext(context.Background()); got != "" {
		t.Fatalf("DeviceFromContext without value = %q, want empty", got)
	}
}

func TestSanitizeDevice(t *testing.T) {
	valid := map[string]string{
		"dev_phone_a":                  "dev_phone_a",
		"  dev_phone_a  ":              "dev_phone_a",
		"jd_abc123":                    "jd_abc123",
		"a" + strings.Repeat("b", 127): "a" + strings.Repeat("b", 127),
	}
	for raw, want := range valid {
		if got := SanitizeDevice(raw); got != want {
			t.Errorf("SanitizeDevice(%q) = %q, want %q", raw, got, want)
		}
	}
	for _, raw := range []string{
		"",
		"   ",
		strings.Repeat("a", 129),
		"dev_phone_a,dev_phone_b",
		"pair_deadbeef",
		"extension:voice-pkg",
		"dev\nphone",
		"dev\x7fphone",
		"dévice",
	} {
		if got := SanitizeDevice(raw); got != "" {
			t.Errorf("SanitizeDevice(%q) = %q, want empty", raw, got)
		}
	}
}

func TestIsExtensionLegacyFallback(t *testing.T) {
	// Older managers that do not declare the voice extension list match only the built-in "voice" id.
	if !IsExtension(nil, "voice") {
		t.Fatal("legacy manager should recognize the built-in voice id")
	}
	if IsExtension(nil, "talk") {
		t.Fatal("legacy manager must not recognize other ids as voice")
	}
	// A declaring manager is authoritative even for the literal id.
	declared := &extwire.Report{VoiceExtensionsDeclared: true, VoiceExtensions: []string{"talk"}}
	if IsExtension(declared, "voice") {
		t.Fatal("declaring manager list must win over the literal fallback")
	}
	if !IsExtension(declared, "talk") {
		t.Fatal("declared voice extension should match")
	}
	if IsExtension(declared, "other") {
		t.Fatal("undeclared extension should not match")
	}
}
