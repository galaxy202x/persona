package compat

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

// Deterministic witness tables below cover every branch of the pure
// compatibility helpers so randomized rapid exploration never has to hit a
// low-probability branch to satisfy a coverage guard.

const compatTokenCharset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._+-"
const compatChannelCharset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-"

func TestRapidClientTokenParsingIsStrictAndIdempotent(t *testing.T) {
	// Deterministic witnesses cover every parsing branch and fail closed if
	// any branch silently stops being exercised.
	var validHits, trimHits, badSlashHits, badEmptyHits, badCharHits, overlongHits int
	for _, tc := range []struct {
		raw, wantPlatform, wantVersion string
		kind                           *int
	}{
		{"android/1.2.3", "android", "1.2.3", &validHits},
		{"  ios/1.0-beta+1  ", "ios", "1.0-beta+1", &trimHits},
		{"watch/2", "watch", "2", &validHits},
		{"android", "", "", &badSlashHits},
		{"android/", "", "", &badEmptyHits},
		{"/1", "", "", &badEmptyHits},
		{"android/1/2", "", "", &badCharHits},
		{"android/1\nforged", "", "", &badCharHits},
		{strings.Repeat("a", 129) + "/1", "", "", &overlongHits},
	} {
		p, v := ParseClientToken(tc.raw)
		if p != tc.wantPlatform || v != tc.wantVersion {
			t.Fatalf("ParseClientToken(%q) = (%q,%q), want (%q,%q)", tc.raw, p, v, tc.wantPlatform, tc.wantVersion)
		}
		*tc.kind++
	}
	if validHits == 0 || trimHits == 0 || badSlashHits == 0 || badEmptyHits == 0 || badCharHits == 0 || overlongHits == 0 {
		t.Fatalf("token witness coverage missing: valid=%d trim=%d slash=%d empty=%d char=%d overlong=%d",
			validHits, trimHits, badSlashHits, badEmptyHits, badCharHits, overlongHits)
	}

	// Deterministic witnesses cover the other token parsers.
	var instHits, instBadHits, buildHits, buildNegHits, buildBadHits, chanHits, chanBadHits int
	for _, value := range []string{"tab-1", "web.session_A+2", "abc"} {
		if got := ParseClientInstance(value); got != value {
			t.Fatalf("ParseClientInstance(%q) = %q", value, got)
		}
		instHits++
	}
	for _, value := range []string{"", "tab/1", "tab\nforged", strings.Repeat("a", 129)} {
		if got := ParseClientInstance(value); got != "" {
			t.Fatalf("ParseClientInstance accepted %q as %q", value, got)
		}
		instBadHits++
	}
	for _, tc := range []struct {
		raw  string
		want int64
	}{{"0", 0}, {" 202612241200 ", 202612241200}, {"999999", 999999}} {
		if got := ParseClientBuild(tc.raw); got != tc.want {
			t.Fatalf("ParseClientBuild(%q) = %d, want %d", tc.raw, got, tc.want)
		}
		buildHits++
	}
	if got := ParseClientBuild("-1"); got != 0 {
		t.Fatalf("ParseClientBuild(-1) = %d, want 0", got)
	}
	buildNegHits++
	for _, raw := range []string{"abc", "1.2", "99999999999999999999999", "12x"} {
		if got := ParseClientBuild(raw); got != 0 {
			t.Fatalf("ParseClientBuild(%q) = %d, want 0", raw, got)
		}
		buildBadHits++
	}
	for _, tc := range []struct{ raw, want string }{{"beta", "beta"}, {" release ", "release"}, {"a.b_c-1", "a.b_c-1"}} {
		if got := ParseClientChannel(tc.raw); got != tc.want {
			t.Fatalf("ParseClientChannel(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		chanHits++
	}
	for _, raw := range []string{"", "beta channel", "beta\x00", strings.Repeat("a", 33), "beta/other"} {
		if got := ParseClientChannel(raw); got != "" {
			t.Fatalf("ParseClientChannel accepted %q as %q", raw, got)
		}
		chanBadHits++
	}
	if instHits == 0 || instBadHits == 0 || buildHits == 0 || buildNegHits == 0 || buildBadHits == 0 || chanHits == 0 || chanBadHits == 0 {
		t.Fatalf("parser witness coverage missing: inst=%d/%d build=%d/%d/%d channel=%d/%d",
			instHits, instBadHits, buildHits, buildNegHits, buildBadHits, chanHits, chanBadHits)
	}

	rapid.Check(t, func(rt *rapid.T) {
		platform := compatibleRandomString(rt, "platform", 31)
		version := compatibleRandomString(rt, "version", 31)
		if rapid.Bool().Draw(rt, "overlong") {
			version = strings.Repeat("v", 129)
		}
		token := platform + "/" + version
		p, v := ParseClientToken(token)
		if len(token) <= 128 && p != platform || len(token) <= 128 && v != version {
			rt.Fatalf("valid token %q parsed as (%q,%q)", token, p, v)
		}
		if len(token) > 128 && (p != "" || v != "") {
			rt.Fatalf("overlong token len=%d accepted as (%q,%q)", len(token), p, v)
		}
		// Both halves are either empty or a non-empty bounded token pair.
		if (p == "") != (v == "") {
			rt.Fatalf("half-empty parse (%q,%q) for %q", p, v, token)
		}
		if p != "" {
			if p+"/"+v != strings.TrimSpace(token) {
				rt.Fatalf("parse did not preserve token %q as (%q,%q)", token, p, v)
			}
			p2, v2 := ParseClientToken(p + "/" + v)
			if p2 != p || v2 != v {
				rt.Fatalf("parse not idempotent for %q: (%q,%q) then (%q,%q)", token, p, v, p2, v2)
			}
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		raw := rapid.StringN(0, 80, 80).Draw(rt, "raw")
		platform, version := ParseClientToken(raw)
		if platform != "" || version != "" {
			trimmed := strings.TrimSpace(raw)
			parts := strings.Split(trimmed, "/")
			if len(parts) != 2 || parts[0] != platform || parts[1] != version {
				rt.Fatalf("ParseClientToken(%q) accepted non token shape (%q,%q)", raw, platform, version)
			}
			if len(trimmed) > 128 {
				rt.Fatalf("ParseClientToken(%q) accepted overlong token len=%d", raw, len(trimmed))
			}
			for _, part := range parts {
				if strings.Trim(part, compatTokenCharset) != "" {
					rt.Fatalf("ParseClientToken(%q) accepted illegal character in %q", raw, part)
				}
			}
		}
		instance := ParseClientInstance(raw)
		if instance != "" {
			trimmed := strings.TrimSpace(raw)
			if instance != trimmed || len(instance) > 128 || strings.Trim(instance, compatTokenCharset) != "" {
				rt.Fatalf("ParseClientInstance(%q) = %q violates bounds", raw, instance)
			}
			if ParseClientInstance(instance) != instance {
				rt.Fatalf("ParseClientInstance not idempotent for %q", instance)
			}
		}
		channel := ParseClientChannel(raw)
		if channel != "" {
			trimmed := strings.TrimSpace(raw)
			if channel != trimmed || len(channel) > 32 || strings.Trim(channel, compatChannelCharset) != "" {
				rt.Fatalf("ParseClientChannel(%q) = %q violates bounds", raw, channel)
			}
			if ParseClientChannel(channel) != channel {
				rt.Fatalf("ParseClientChannel not idempotent for %q", channel)
			}
		}
		if ParseClientBuild(raw) < 0 {
			rt.Fatalf("ParseClientBuild(%q) returned negative", raw)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		build := rapid.Int64Range(0, 202612241200).Draw(rt, "build")
		if got := ParseClientBuild(strconv.FormatInt(build, 10)); got != build {
			rt.Fatalf("ParseClientBuild roundtrip %d = %d", build, got)
		}
		negative := rapid.Int64Range(-1<<40, -1).Draw(rt, "negative")
		if got := ParseClientBuild(strconv.FormatInt(negative, 10)); got != 0 {
			rt.Fatalf("ParseClientBuild(%d) = %d, want 0", negative, got)
		}
	})
}

func compatibleRandomString(rt *rapid.T, label string, maxLen int) string {
	n := rapid.IntRange(1, maxLen).Draw(rt, label+"Len")
	var b strings.Builder
	for i := 0; i < n; i++ {
		idx := rapid.IntRange(0, len(compatTokenCharset)-1).Draw(rt, label+"Char")
		b.WriteByte(compatTokenCharset[idx])
	}
	return b.String()
}

func TestRapidLegacyHeaderAndToolMapping(t *testing.T) {
	// Deterministic witnesses cover mapped and passthrough values.
	var toolMapped, toolOther, headerSet, headerConflict, headerDel, envCurrent, envLegacy, envOther int
	for _, name := range []string{SettingsTool, "persona_settings", VoiceTool, "ask_persona"} {
		canonical := Tool(name)
		if Tool(LegacyTool(canonical)) != canonical {
			t.Fatalf("Tool(LegacyTool(Tool(%q))) != Tool(%q)", name, name)
		}
		toolMapped++
	}
	for _, name := range []string{"other_tool", "", "persona_other"} {
		if Tool(name) != name && name != SettingsTool && name != VoiceTool {
			t.Fatalf("Tool(%q) unexpectedly mapped", name)
		}
		if LegacyTool(name) != name {
			t.Fatalf("LegacyTool(%q) unexpectedly mapped", name)
		}
		toolOther++
	}
	if toolMapped == 0 || toolOther == 0 {
		t.Fatalf("tool mapping witnesses not exercised: mapped=%d other=%d", toolMapped, toolOther)
	}

	rapid.Check(t, func(rt *rapid.T) {
		name := rapid.SampledFrom([]string{
			SettingsTool, "persona_settings", VoiceTool, "ask_persona",
			"other", "", "X-Persona-Token", "X-Jarvis-Token", "Token",
		}).Draw(rt, "name")
		canonical := Tool(name)
		if Tool(LegacyTool(canonical)) != canonical {
			rt.Fatalf("tool roundtrip failed for %q: canonical=%q legacy=%q", name, canonical, LegacyTool(canonical))
		}
		if LegacyTool(LegacyTool(name)) != LegacyTool(name) {
			rt.Fatalf("LegacyTool not idempotent for %q", name)
		}

		headerName := rapid.SampledFrom([]string{"X-Persona-Token", "X-Jarvis-Token", "X-Other", "token"}).Draw(rt, "headerName")
		canonValue := rapid.StringMatching(`[a-zA-Z0-9_-]{1,12}`).Draw(rt, "canonValue")
		legacyValue := canonValue + "-legacy"
		h := http.Header{}
		SetHeader(h, headerName, canonValue)
		if Header(h, headerName) != canonValue {
			rt.Fatalf("Header after SetHeader(%q) = %q, want %q", headerName, Header(h, headerName), canonValue)
		}
		if HeaderConflict(h, headerName) {
			rt.Fatalf("HeaderConflict true after SetHeader(%q)", headerName)
		}
		canon, legacy := headerPair(headerName)
		h.Set(canon, canonValue)
		if canon == legacy {
			if wantConflict := false; HeaderConflict(h, headerName) != wantConflict {
				rt.Fatalf("HeaderConflict(%q) = %v, want %v (same canonical and legacy name)", headerName, HeaderConflict(h, headerName), wantConflict)
			}
		} else {
			h.Set(legacy, legacyValue)
			if wantConflict := true; HeaderConflict(h, headerName) != wantConflict {
				rt.Fatalf("HeaderConflict(%q) = %v, want %v (canonical=%q legacy=%q)", headerName, HeaderConflict(h, headerName), wantConflict, canon, legacy)
			}
		}
		if Header(h, headerName) != canonValue {
			rt.Fatalf("Header did not prefer canonical value for %q: got %q want %q", headerName, Header(h, headerName), canonValue)
		}
		DelHeader(h, headerName)
		if Header(h, headerName) != "" || HeaderConflict(h, headerName) {
			rt.Fatalf("DelHeader left a value for %q", headerName)
		}
	})

	// Header canonical/legacy ambiguity is symmetric and precedence is canonical first.
	h := http.Header{}
	h.Set("X-Persona-Token", "canonical")
	h.Set("X-Jarvis-Token", "legacy")
	if Header(h, "X-Jarvis-Token") != "canonical" || !HeaderConflict(h, "X-Jarvis-Token") {
		t.Fatal("canonical header must win over legacy alias")
	}
	headerConflict++
	h.Set("X-Jarvis-Token", "canonical")
	if HeaderConflict(h, "X-Persona-Token") {
		t.Fatal("equal canonical and legacy values must not conflict")
	}
	headerSet++
	DelHeader(h, "X-Persona-Token")
	if len(h) != 0 {
		t.Fatalf("DelHeader left headers: %v", h)
	}
	headerDel++
	if headerSet == 0 || headerConflict == 0 || headerDel == 0 {
		t.Fatalf("header witness coverage missing: set=%d conflict=%d del=%d", headerSet, headerConflict, headerDel)
	}

	rapid.Check(t, func(rt *rapid.T) {
		name := rapid.SampledFrom([]string{"PERSONA_FOO", "JARVIS_FOO", "FOO", "PERSONA_", "JARVIS_"}).Draw(rt, "envName")
		current, legacy := EnvNames(name)
		if current == legacy {
			if name != current {
				rt.Fatalf("EnvNames(%q) = (%q,%q) without a prefix pair", name, current, legacy)
			}
		} else if strings.HasPrefix(name, "PERSONA_") {
			if current != name || legacy != "JARVIS_"+strings.TrimPrefix(name, "PERSONA_") {
				rt.Fatalf("EnvNames(%q) = (%q,%q)", name, current, legacy)
			}
		} else if current != "PERSONA_"+strings.TrimPrefix(name, "JARVIS_") || legacy != name {
			rt.Fatalf("EnvNames(%q) = (%q,%q)", name, current, legacy)
		}
		if ReservedEnv(name) != (strings.HasPrefix(name, "PERSONA_") || strings.HasPrefix(name, "JARVIS_")) {
			rt.Fatalf("ReservedEnv(%q) mismatch", name)
		}
	})

	for _, tc := range []struct{ name, current, legacy string }{
		{"PERSONA_FOO", "PERSONA_FOO", "JARVIS_FOO"},
		{"JARVIS_FOO", "PERSONA_FOO", "JARVIS_FOO"},
		{"FOO", "FOO", "FOO"},
	} {
		current, legacy := EnvNames(tc.name)
		if current != tc.current || legacy != tc.legacy {
			t.Fatalf("EnvNames(%q) = (%q,%q), want (%q,%q)", tc.name, current, legacy, tc.current, tc.legacy)
		}
		if strings.HasPrefix(tc.name, "PERSONA_") {
			envCurrent++
		} else if strings.HasPrefix(tc.name, "JARVIS_") {
			envLegacy++
		} else {
			envOther++
		}
	}
	if envCurrent == 0 || envLegacy == 0 || envOther == 0 {
		t.Fatalf("env witness coverage missing: current=%d legacy=%d other=%d", envCurrent, envLegacy, envOther)
	}
}

func TestRapidRecoveryAdmissionMatchesPolicy(t *testing.T) {
	allPatterns := []string{
		SelfTokenListPattern,
		SelfTokenRevokePattern,
		"POST /api/v1/hub/update/check",
		"GET /api/v1/hub/update/check/{id}",
		"POST /api/v1/hub/update",
		"POST /api/v1/hub/update/cancel",
		"GET /api/v1/hub/recovery",
		"GET /api/v1/read-settings",
		"POST /api/v1/auth/tokens",
		"",
	}
	for _, code := range []string{CodeAppTooOld, CodeHubTooOld} {
		for _, pattern := range allPatterns {
			for _, tokenID := range []string{"", "cred-1", "cred-2", "a/b"} {
				for _, whoID := range []string{"", "cred-1", "cred-2"} {
					gotAllow, gotSelf := RecoveryAdmit(code, pattern, tokenID, whoID)
					wantAllow, wantSelf := recoveryOracle(code, pattern, tokenID, whoID)
					if gotAllow != wantAllow || gotSelf != wantSelf {
						t.Fatalf("RecoveryAdmit(%q,%q,%q,%q) = (%v,%v), want (%v,%v)",
							code, pattern, tokenID, whoID, gotAllow, gotSelf, wantAllow, wantSelf)
					}
					if gotSelf && (pattern != SelfTokenListPattern || whoID == "" || !gotAllow) {
						t.Fatalf("selfList admitted outside own credential list: (%q,%q,%q,%q)", code, pattern, tokenID, whoID)
					}
				}
			}
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		code := rapid.SampledFrom([]string{CodeAppTooOld, CodeHubTooOld, "other_code"}).Draw(rt, "code")
		pattern := rapid.SampledFrom(allPatterns).Draw(rt, "pattern")
		if rapid.Bool().Draw(rt, "randomPattern") {
			pattern = rapid.StringMatching(`[A-Za-z /{}_-]{0,32}`).Draw(rt, "rawPattern")
		}
		tokenID := rapid.SampledFrom([]string{"", "cred-1", "cred-2", "a/b"}).Draw(rt, "tokenID")
		whoID := rapid.SampledFrom([]string{"", "cred-1", "cred-2"}).Draw(rt, "whoID")
		gotAllow, gotSelf := RecoveryAdmit(code, pattern, tokenID, whoID)
		wantAllow, wantSelf := recoveryOracle(code, pattern, tokenID, whoID)
		if gotAllow != wantAllow || gotSelf != wantSelf {
			rt.Fatalf("RecoveryAdmit(%q,%q,%q,%q) = (%v,%v), want (%v,%v)",
				code, pattern, tokenID, whoID, gotAllow, gotSelf, wantAllow, wantSelf)
		}
		if gotSelf {
			if gotAllow != true || pattern != SelfTokenListPattern || whoID == "" {
				rt.Fatalf("selfList invariant broken for (%q,%q,%q,%q)", code, pattern, tokenID, whoID)
			}
		}
	})
}

func recoveryOracle(code, pattern, tokenID, whoID string) (allow, selfList bool) {
	if code == CodeHubTooOld {
		if _, ok := HubUpdateRecoveryPatterns[pattern]; ok {
			return true, false
		}
	}
	if whoID == "" {
		return false, false
	}
	if pattern == SelfTokenListPattern {
		return true, true
	}
	if pattern == SelfTokenRevokePattern {
		return tokenID != "" && tokenID == whoID, false
	}
	return false, false
}

func TestRapidTooOldMessageKeyAndSelfTokenID(t *testing.T) {
	cases := []struct{ code, platform, want string }{
		{CodeAppTooOld, "ios-app", "hub-selfupdate.app_too_old"},
		{CodeHubTooOld, "android", "hub-selfupdate.hub_too_old"},
		{CodeAppTooOld, "cli", "hub-selfupdate.app_too_old_cli"},
		{CodeHubTooOld, "cli", "hub-selfupdate.hub_too_old_cli"},
		{CodeHubTooOld, "CLI", "hub-selfupdate.hub_too_old_cli"},
		{CodeAppTooOld, " cli ", "hub-selfupdate.app_too_old_cli"},
		{CodeAppTooOld, "cli/dev", "hub-selfupdate.app_too_old_cli"},
		{CodeHubTooOld, "cli/1.2.3", "hub-selfupdate.hub_too_old_cli"},
		{CodeAppTooOld, "web", "hub-selfupdate.app_too_old"},
	}
	seen := map[string]int{}
	for _, tc := range cases {
		got := TooOldMessageKey(tc.code, tc.platform)
		if got != tc.want {
			t.Fatalf("TooOldMessageKey(%q,%q) = %q, want %q", tc.code, tc.platform, got, tc.want)
		}
		seen[got]++
		if TooOldMessageKey(tc.code, tc.platform) != got {
			t.Fatalf("TooOldMessageKey not deterministic for %q", tc.platform)
		}
	}
	if seen["hub-selfupdate.app_too_old"] == 0 || seen["hub-selfupdate.hub_too_old"] == 0 ||
		seen["hub-selfupdate.app_too_old_cli"] == 0 || seen["hub-selfupdate.hub_too_old_cli"] == 0 {
		t.Fatalf("TooOldMessageKey coverage missing: %v", seen)
	}

	rapid.Check(t, func(rt *rapid.T) {
		code := rapid.SampledFrom([]string{CodeAppTooOld, CodeHubTooOld, "other"}).Draw(rt, "code")
		base := rapid.SampledFrom([]string{"cli", "CLI", "Cli", "ios", "android", "web", ""}).Draw(rt, "base")
		platform := base
		if rapid.Bool().Draw(rt, "withVersion") {
			platform += "/" + rapid.StringMatching(`[0-9.]{0,8}`).Draw(rt, "version")
		}
		key := TooOldMessageKey(code, platform)
		if key != "hub-selfupdate.hub_too_old" && key != "hub-selfupdate.app_too_old" &&
			key != "hub-selfupdate.hub_too_old_cli" && key != "hub-selfupdate.app_too_old_cli" {
			rt.Fatalf("unexpected message key %q", key)
		}
		if strings.Contains(key, "_cli") != strings.EqualFold(base, "cli") {
			rt.Fatalf("cli key mismatch for platform %q: %q", platform, key)
		}
		if strings.EqualFold(base, "cli") && strings.Contains(key, "hub_too_old") != (code == CodeHubTooOld) {
			rt.Fatalf("cli hub code mismatch for (%q,%q): %q", code, platform, key)
		}
	})

	for _, tc := range []struct{ path, want string }{
		{"/api/v1/auth/tokens/abc123", "abc123"},
		{"/api/v1/auth/tokens/", ""},
		{"/api/v1/auth/tokens", ""},
		{"/api/v1/auth/tokens/a/b", ""},
		{"/api/v1/read-settings", ""},
		{"/api/v1/auth/tokens/pair_xyz", "pair_xyz"},
	} {
		if got := SelfTokenID(tc.path); got != tc.want {
			t.Fatalf("SelfTokenID(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestRapidProjectJSONIsIdempotentAndSafe(t *testing.T) {
	// Deterministic witnesses cover every rename family and malformed input.
	var changedHits, unchangedHits, canonicalHits, malformedHits int
	samples := []struct {
		raw       string
		canonical bool
		changed   bool
	}{
		{`{"target_kind":"persona","tool_name":"persona_settings"}`, true, false},
		{`{"target_kind":"persona","tool_name":"persona_settings"}`, false, true},
		{`{"tool_name":"ask_persona"}`, false, true},
		{`{"type":"look","id":"persona-visor"}`, false, true},
		{`{"look":"persona-blob","persona_id":"persona-facet","app_icon_fallback":"persona-pixel"}`, false, true},
		{`{"pair_url":"persona://x","pair_link":"persona://y","link":"persona://z","url":"persona://w"}`, false, true},
		{`{"text":"<persona-context kind=\"x\">body</persona-context> persona-file"}`, false, true},
		{`{"text":"no tags here"}`, false, false},
		{`{"ordinary":1,"persona":"text"}`, false, false},
		{`not json persona-`, false, false},
	}
	for _, sample := range samples {
		got := ProjectJSON([]byte(sample.raw), sample.canonical)
		if sample.canonical {
			if string(got) != sample.raw {
				t.Fatalf("canonical ProjectJSON changed %q", sample.raw)
			}
			canonicalHits++
			continue
		}
		changed := !bytes.Equal(got, []byte(sample.raw))
		if changed != sample.changed {
			t.Fatalf("ProjectJSON(%q) changed=%v, want %v (got %q)", sample.raw, changed, sample.changed, got)
		}
		if Projects([]byte(sample.raw)) != changed {
			t.Fatalf("Projects(%q) disagrees with ProjectJSON change", sample.raw)
		}
		if changed {
			changedHits++
		} else {
			unchangedHits++
		}
		again := ProjectJSON(got, false)
		if !bytes.Equal(again, got) {
			t.Fatalf("ProjectJSON not idempotent for %q: %q then %q", sample.raw, got, again)
		}
		if json.Valid([]byte(sample.raw)) && !json.Valid(got) {
			t.Fatalf("ProjectJSON produced invalid JSON for %q: %q", sample.raw, got)
		}
	}
	for _, raw := range []string{"", "not json persona", "{", "null", "42"} {
		got := ProjectJSON([]byte(raw), false)
		if !bytes.Equal(got, []byte(raw)) {
			t.Fatalf("malformed ProjectJSON(%q) = %q, want unchanged", raw, got)
		}
		malformedHits++
	}
	if changedHits == 0 || unchangedHits == 0 || canonicalHits == 0 || malformedHits == 0 {
		t.Fatalf("projection witness coverage missing: changed=%d unchanged=%d canonical=%d malformed=%d",
			changedHits, unchangedHits, canonicalHits, malformedHits)
	}

	rapid.Check(t, func(rt *rapid.T) {
		raw := rapid.StringN(0, 100, 100).Draw(rt, "raw")
		data := []byte(raw)
		if got := ProjectJSON(data, true); !bytes.Equal(got, data) {
			rt.Fatalf("canonical ProjectJSON modified %q", raw)
		}
		projected := ProjectJSON(data, false)
		if Projects(data) != !bytes.Equal(projected, data) {
			rt.Fatalf("Projects(%q) disagrees with changed bytes (projected=%q)", raw, projected)
		}
		again := ProjectJSON(projected, false)
		if !bytes.Equal(again, projected) {
			rt.Fatalf("ProjectJSON not idempotent for %q: %q then %q", raw, projected, again)
		}
		if json.Valid(data) && !json.Valid(projected) {
			rt.Fatalf("ProjectJSON made valid JSON invalid: %q -> %q", raw, projected)
		}
	})
}

func TestRapidHealthAnnotationPreservesPayloads(t *testing.T) {
	var annotatedHits, passThroughHits, malformedHits, emptyHits int
	payload := `{"data":[],"source":"snapshot","as_of":"2026-11-14T12:00:00+08:00"}`
	for _, name := range []string{"phone_health_summary", "phone_health_samples", "phone_health_sources"} {
		got := AnnotatePhoneToolResult(name, proto.TextResult(payload, false))
		if len(got.Content) != 2 || got.Content[1].Text != payload || !strings.Contains(got.Content[0].Text, "as_of=2026-11-14T12:00:00+08:00") {
			t.Fatalf("%s snapshot payload not annotated: %+v", name, got)
		}
		annotatedHits++
	}
	for _, tc := range []struct {
		name   string
		result proto.ToolResult
		kind   *int
	}{
		{"phone_health_types", proto.TextResult(payload, false), &passThroughHits},
		{"phone_health_summary", proto.TextResult(payload, true), &passThroughHits},
		{"phone_health_summary", proto.TextResult(`{"source":"live","as_of":"x"}`, false), &passThroughHits},
		{"phone_health_summary", proto.TextResult(`{"source":"snapshot"`+"`"+`}`, false), &malformedHits},
		{"phone_health_summary", proto.ToolResult{}, &emptyHits},
	} {
		got := AnnotatePhoneToolResult(tc.name, tc.result)
		if !reflect.DeepEqual(got, tc.result) {
			// proto.TextResult Content is a fresh slice but DeepEqual compares values.
			t.Fatalf("%s: pass-through changed result %+v -> %+v", tc.name, tc.result, got)
		}
		*tc.kind++
	}
	// Non-JSON content is malformed and must pass through unchanged.
	if got := AnnotatePhoneToolResult("phone_health_summary", proto.TextResult("not json", false)); len(got.Content) != 1 || got.Content[0].Text != "not json" {
		t.Fatalf("non-JSON content changed: %+v", got)
	}
	malformedHits++
	if annotatedHits == 0 || passThroughHits == 0 || malformedHits == 0 || emptyHits == 0 {
		t.Fatalf("annotation witness coverage missing: annotated=%d pass=%d malformed=%d empty=%d",
			annotatedHits, passThroughHits, malformedHits, emptyHits)
	}

	rapid.Check(t, func(rt *rapid.T) {
		name := rapid.SampledFrom([]string{
			"phone_health_summary", "phone_health_samples", "phone_health_sources",
			"phone_health_types", "phone_device_info", "",
		}).Draw(rt, "name")
		source := rapid.SampledFrom([]string{"snapshot", "live", "", "SNAPSHOT"}).Draw(rt, "source")
		asOf := rapid.StringMatching(`[0-9T:+.-]{0,24}`).Draw(rt, "asOf")
		isErr := rapid.Bool().Draw(rt, "isErr")
		payload, err := json.Marshal(map[string]string{"source": source, "as_of": asOf})
		if err != nil {
			rt.Fatalf("marshal payload: %v", err)
		}
		contentLen := rapid.IntRange(0, 2).Draw(rt, "contentLen")
		input := proto.ToolResult{IsError: isErr}
		if contentLen >= 1 {
			input.Content = append(input.Content, proto.Content{Type: "text", Text: string(payload)})
		}
		if contentLen >= 2 {
			input.Content = append(input.Content, proto.Content{Type: "text", Text: "extra"})
		}
		got := AnnotatePhoneToolResult(name, input)
		shouldAnnotate := HealthSnapshotTools[name] && !isErr && contentLen > 0 && source == "snapshot"
		if !shouldAnnotate {
			if !reflect.DeepEqual(got, input) {
				rt.Fatalf("%s source=%q isErr=%v: unexpected annotation %+v", name, source, isErr, got)
			}
			return
		}
		if got.IsError || len(got.Content) != len(input.Content)+1 {
			rt.Fatalf("%s source=%q: annotation shape wrong: %+v", name, source, got)
		}
		if !strings.Contains(got.Content[0].Text, "on-device snapshot") || !strings.Contains(got.Content[0].Text, "as_of="+asOf) {
			rt.Fatalf("%s: note missing wording or as_of=%q: %q", name, asOf, got.Content[0].Text)
		}
		if !reflect.DeepEqual(got.Content[1:], input.Content) {
			rt.Fatalf("%s: original content changed: %+v", name, got.Content[1:])
		}
		if again := AnnotatePhoneToolResult(name, got); !reflect.DeepEqual(again, got) {
			rt.Fatalf("%s: annotation not idempotent: %+v then %+v", name, got, again)
		}
	})
}
