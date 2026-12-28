package telemetry

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestFilterEnvelopeRejectsSmugglingAndAmbiguousHeaders(t *testing.T) {
	smuggled := "{\"type\":\"attachment\",\"filename\":\"secret.txt\"}\nAAAA"
	combined := "12345\n" + smuggled

	rejectCases := []struct {
		name string
		body string
	}{
		{
			name: "case-variant TYPE overrides lowercase attachment",
			body: "{}\n{\"type\":\"attachment\",\"TYPE\":\"event\",\"length\":5}\nhello\n",
		},
		{
			name: "case-variant Type without lowercase type",
			body: "{}\n{\"Type\":\"event\"}\n{}\n",
		},
		{
			name: "case-variant LENGTH hides trailing attachment past lowercase length",
			body: fmt.Sprintf("{}\n{\"type\":\"event\",\"length\":5,\"LENGTH\":%d}\n%s\n", len(combined), combined),
		},
		{
			name: "case-variant LENGTH without lowercase length hides trailing attachment",
			body: fmt.Sprintf("{}\n{\"type\":\"event\",\"LENGTH\":%d}\n%s\n", len(combined), combined),
		},
		{
			name: "case-variant Length null masks lowercase length",
			body: "{}\n{\"type\":\"event\",\"length\":5,\"Length\":null}\nhello\n",
		},
		{
			name: "duplicate type key hides attachment",
			body: "{}\n{\"type\":\"attachment\",\"type\":\"event\"}\n{}\n",
		},
		{
			name: "duplicate length key hides trailing attachment",
			body: fmt.Sprintf("{}\n{\"type\":\"event\",\"length\":5,\"length\":%d}\n%s\n", len(combined), combined),
		},
		{
			name: "unicode-escaped duplicate type key",
			body: "{}\n{\"type\":\"attachment\",\"\\u0074ype\":\"event\"}\n{}\n",
		},
		{
			name: "duplicate non-reserved item header key",
			body: "{}\n{\"type\":\"event\",\"extra\":1,\"extra\":2}\n{}\n",
		},
		{
			name: "envelope header case-variant DSN bypasses strip",
			body: "{\"DSN\":\"https://secret@evil.invalid/1\",\"event_id\":\"e1\"}\n{\"type\":\"event\"}\n{}\n",
		},
		{
			name: "envelope header duplicate dsn key",
			body: "{\"dsn\":\"https://a@evil.invalid/1\",\"dsn\":\"https://b@evil.invalid/1\"}\n{\"type\":\"event\"}\n{}\n",
		},
		{
			name: "envelope header duplicate field",
			body: "{\"event_id\":\"a\",\"event_id\":\"b\"}\n{\"type\":\"event\"}\n{}\n",
		},
		{
			name: "negative zero item length",
			body: "{}\n{\"type\":\"event\",\"length\":-0}\n\n",
		},
		{
			name: "fractional item length",
			body: "{}\n{\"type\":\"event\",\"length\":5.0}\n12345\n",
		},
		{
			name: "exponent item length",
			body: "{}\n{\"type\":\"event\",\"length\":1e1}\n0123456789\n",
		},
		{
			name: "trailing JSON after envelope header",
			body: "{}{}\n{\"type\":\"event\"}\n{}\n",
		},
		{
			name: "trailing JSON after item header",
			body: "{}\n{\"type\":\"event\"}{}\n{}\n",
		},
		{
			name: "invalid UTF-8 in item header",
			body: "{}\n{\"type\":\"event\",\"note\":\"\xff\"}\n{}\n",
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			out, kept, err := filterEnvelope([]byte(tc.body))
			if !errors.Is(err, ErrBadEnvelope) {
				t.Fatalf("filterEnvelope() = (%q, %d, %v), want ErrBadEnvelope", string(out), kept, err)
			}
		})
	}

	// Benign control: explicit null length is valid and treated as newline-delimited.
	out, kept, err := filterEnvelope([]byte("{}\n{\"type\":\"event\",\"length\":null}\n{\"ok\":true}\n"))
	if err != nil || kept != 1 || !strings.Contains(string(out), "{\"ok\":true}") {
		t.Fatalf("null length control = (%q, %d, %v), want kept=1", string(out), kept, err)
	}
}

// parseRelayStrict simulates a strict, exact-case, first-key-wins downstream Sentry Relay
// parser so property tests verify emitted envelopes never smuggle disallowed items or DSNs.
func parseRelayStrict(body []byte) (header map[string]json.RawMessage, types []string, payloads [][]byte, err error) {
	line, rest := cutLine(body)
	if err := json.Unmarshal(line, &header); err != nil || header == nil {
		return nil, nil, nil, fmt.Errorf("bad header: %v", err)
	}
	for len(rest) > 0 {
		var itemLine []byte
		if itemLine, rest = cutLine(rest); len(bytes.TrimSpace(itemLine)) == 0 {
			continue
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(itemLine, &raw); err != nil || raw == nil {
			return nil, nil, nil, fmt.Errorf("bad item header: %v", err)
		}
		var typ string
		if err := json.Unmarshal(raw["type"], &typ); err != nil || typ == "" {
			return nil, nil, nil, fmt.Errorf("missing exact lowercase type in %q", string(itemLine))
		}
		var payload []byte
		if lraw, ok := raw["length"]; ok && !bytes.Equal(bytes.TrimSpace(lraw), []byte("null")) {
			var n int
			if err := json.Unmarshal(lraw, &n); err != nil || n < 0 || n > len(rest) {
				return nil, nil, nil, fmt.Errorf("bad exact lowercase length in %q", string(itemLine))
			}
			payload, rest = rest[:n], rest[n:]
			if len(rest) > 0 {
				if rest[0] != '\n' {
					return nil, nil, nil, fmt.Errorf("missing newline after sized payload")
				}
				rest = rest[1:]
			}
		} else {
			payload, rest = cutLine(rest)
		}
		types = append(types, typ)
		payloads = append(payloads, payload)
	}
	return header, types, payloads, nil
}

func drawCaseVariant(t *rapid.T, label, word string) string {
	mask := rapid.IntRange(1, (1<<len(word))-1).Draw(t, label)
	b := []byte(word)
	for i := range b {
		if mask&(1<<i) != 0 && b[i] >= 'a' && b[i] <= 'z' {
			b[i] -= 'a' - 'A'
		}
	}
	return string(b)
}

func TestFilterEnvelopeStrictParsingRapid(t *testing.T) {
	allowedTypes := []string{
		"event", "transaction", "span", "session", "sessions", "client_report",
		"profile", "profile_chunk", "replay_event", "replay_recording", "replay_video",
		"trace_metric",
	}
	blockedTypes := []string{"attachment", "feedback", "log", "check_in", "user_report"}

	rapid.Check(t, func(rt *rapid.T) {
		switch rapid.IntRange(0, 3).Draw(rt, "mode") {
		case 0:
			// Valid envelopes with mixed allowed/blocked items always preserve exact allowed items and strip dsn.
			var env bytes.Buffer
			if rapid.Bool().Draw(rt, "with_dsn") {
				env.WriteString(`{"event_id":"abc","dsn":"https://pub@example.invalid/1"}` + "\n")
			} else {
				env.WriteString(`{"event_id":"abc"}` + "\n")
			}
			count := rapid.IntRange(1, 8).Draw(rt, "items")
			var wantTypes []string
			var wantPayloads []string
			for i := 0; i < count; i++ {
				allow := rapid.Bool().Draw(rt, fmt.Sprintf("allow_%d", i))
				var typ string
				if allow {
					typ = allowedTypes[rapid.IntRange(0, len(allowedTypes)-1).Draw(rt, fmt.Sprintf("atype_%d", i))]
				} else {
					typ = blockedTypes[rapid.IntRange(0, len(blockedTypes)-1).Draw(rt, fmt.Sprintf("btype_%d", i))]
				}
				sized := rapid.Bool().Draw(rt, fmt.Sprintf("sized_%d", i))
				payload := rapid.StringMatching(`[a-z0-9{}\[\]":,_-]{1,24}`).Draw(rt, fmt.Sprintf("payload_%d", i))
				if sized {
					if rapid.Bool().Draw(rt, fmt.Sprintf("multiline_%d", i)) {
						payload = payload + "\n" + `{"extra":1}`
					}
					fmt.Fprintf(&env, `{"type":%q,"length":%d}`+"\n%s\n", typ, len(payload), payload)
				} else {
					fmt.Fprintf(&env, `{"type":%q}`+"\n%s\n", typ, payload)
				}
				if allow {
					wantTypes = append(wantTypes, typ)
					wantPayloads = append(wantPayloads, payload)
				}
			}
			out, kept, err := filterEnvelope(env.Bytes())
			if err != nil {
				rt.Fatalf("valid envelope rejected: %v\n%s", err, env.String())
			}
			if kept != len(wantTypes) {
				rt.Fatalf("kept = %d, want %d", kept, len(wantTypes))
			}
			hdr, gotTypes, gotPayloads, perr := parseRelayStrict(out)
			if perr != nil {
				rt.Fatalf("strict downstream parse failed: %v\n%s", perr, string(out))
			}
			for k := range hdr {
				if strings.EqualFold(k, "dsn") {
					rt.Fatalf("dsn survived in header: %q", k)
				}
			}
			if len(gotTypes) != len(wantTypes) {
				rt.Fatalf("downstream item count = %d, want %d", len(gotTypes), len(wantTypes))
			}
			for i := range wantTypes {
				if gotTypes[i] != wantTypes[i] || string(gotPayloads[i]) != wantPayloads[i] {
					rt.Fatalf("item %d = (%q, %q), want (%q, %q)", i, gotTypes[i], string(gotPayloads[i]), wantTypes[i], wantPayloads[i])
				}
			}

		case 1:
			// Any case-variant of "type" must be rejected even when paired with an allowed type.
			variant := drawCaseVariant(rt, "type_variant", "type")
			blocked := blockedTypes[rapid.IntRange(0, len(blockedTypes)-1).Draw(rt, "blocked")]
			allowed := allowedTypes[rapid.IntRange(0, len(allowedTypes)-1).Draw(rt, "allowed")]
			body := fmt.Sprintf("{}\n{\"type\":%q,%q:%q}\n{}\n", blocked, variant, allowed)
			if _, _, err := filterEnvelope([]byte(body)); !errors.Is(err, ErrBadEnvelope) {
				rt.Fatalf("case-variant type smuggling accepted: %q (err=%v)", body, err)
			}

		case 2:
			// Any case-variant of "length" must be rejected even when framing a smuggled item.
			variant := drawCaseVariant(rt, "length_variant", "length")
			blocked := blockedTypes[rapid.IntRange(0, len(blockedTypes)-1).Draw(rt, "blocked")]
			hidden := fmt.Sprintf("{\"type\":%q}\nsecret", blocked)
			full := "ok\n" + hidden
			body := fmt.Sprintf("{}\n{\"type\":\"event\",\"length\":2,%q:%d}\n%s\n", variant, len(full), full)
			if _, _, err := filterEnvelope([]byte(body)); !errors.Is(err, ErrBadEnvelope) {
				rt.Fatalf("case-variant length smuggling accepted: %q (err=%v)", body, err)
			}

		default:
			// Any case-variant of "dsn" in the envelope header must be rejected.
			variant := drawCaseVariant(rt, "dsn_variant", "dsn")
			body := fmt.Sprintf("{%q:\"https://k@evil.invalid/1\"}\n{\"type\":\"event\"}\n{}\n", variant)
			if _, _, err := filterEnvelope([]byte(body)); !errors.Is(err, ErrBadEnvelope) {
				rt.Fatalf("case-variant dsn accepted: %q (err=%v)", body, err)
			}
		}
	})
}
