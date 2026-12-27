package larkmeetingwire

import (
	"encoding/json"
	"testing"

	"pgregory.net/rapid"
)

func TestLarkCalendarGrantRequestRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want LarkCalendarGrantRequest
	}{
		{
			name: "with_redirect_uri",
			raw:  `{"redirect_uri":"https://hub.example.com/lark-oauth"}`,
			want: LarkCalendarGrantRequest{RedirectUri: "https://hub.example.com/lark-oauth"},
		},
		{
			name: "empty",
			raw:  `{}`,
			want: LarkCalendarGrantRequest{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got LarkCalendarGrantRequest
			if err := json.Unmarshal([]byte(tc.raw), &got); err != nil {
				t.Fatalf("unmarshal %s: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("decoded = %+v, want %+v", got, tc.want)
			}
			encoded, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if string(encoded) != tc.raw {
				t.Fatalf("reencoded = %s, want %s", encoded, tc.raw)
			}
		})
	}
	if !LarkMeetingJoinErrorCodeInvalidRequest.Valid() {
		t.Fatal("LarkMeetingJoinErrorCodeInvalidRequest should be valid")
	}
}

func TestParseMeetingNo(t *testing.T) {
	ok := map[string]string{
		"123456789":                                  "123456789",
		" 123 456 789 ":                              "123456789",
		"123-456-789":                                "123456789",
		"123\u00a0456\u00a0789":                      "123456789",
		"https://vc.feishu.cn/j/123456789":           "123456789",
		"vc.feishu.cn/j/123456789":                   "123456789",
		"https://vc.feishu.cn/j/123456789?from=cal":  "123456789",
		"https://vc.feishu.cn/j/123456789/":          "123456789",
		"https://vc.larksuite.com/j/987654321#x":     "987654321",
		"https://acme.feishu.cn/j/111222333":         "111222333",
		"http://meetings.larkoffice.com/j/444555666": "444555666",
	}
	for in, want := range ok {
		if got, valid := ParseMeetingNo(in); !valid || got != want {
			t.Errorf("ParseMeetingNo(%q) = %q, %v; want %q", in, got, valid, want)
		}
	}
	for _, in := range []string{
		"", "12345678", "1234567890", "12345678a", "123_456_789", "+123456789",
		"https://example.com/j/123456789", "https://feishu.cn.example.com/j/123456789",
		"https://vc.feishu.cn/j/12345678", "https://vc.feishu.cn/j/1234567890", "https://vc.feishu.cn/s/123456789",
		"ftp://vc.feishu.cn/j/123456789", "https://vc.feishu.cn/j/12345678x",
	} {
		if got, valid := ParseMeetingNo(in); valid {
			t.Errorf("ParseMeetingNo(%q) = %q, want refused", in, got)
		}
	}
}

func TestMeetingNoTail(t *testing.T) {
	for in, want := range map[string]string{"123456789": "…6789", " 123456789 ": "…6789", "12": "…12", "": "…"} {
		if got := MeetingNoTail(in); got != want {
			t.Errorf("MeetingNoTail(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMeetingNoFromURLProtocolRelativeAndQueryScheme(t *testing.T) {
	t.Parallel()

	ok := map[string]string{
		"//vc.feishu.cn/j/123456789":                                    "123456789",
		"//vc.larksuite.com/j/987654321?from=cal":                       "987654321",
		"vc.feishu.cn/j/123456789?next=https://example.com/callback":    "123456789",
		"vc.larkoffice.com/j/444555666#redirect=https://example.com/ok": "444555666",
		"//acme.feishu.cn/j/111222333/?next=https://example.com":        "111222333",
	}
	for in, want := range ok {
		if got, valid := MeetingNoFromURL(in); !valid || got != want {
			t.Errorf("MeetingNoFromURL(%q) = %q, %v; want %q, true", in, got, valid, want)
		}
		if got, valid := ParseMeetingNo(in); !valid || got != want {
			t.Errorf("ParseMeetingNo(%q) = %q, %v; want %q, true", in, got, valid, want)
		}
	}
	for _, bad := range []string{
		"//example.com/j/123456789",
		"///vc.feishu.cn/j/123456789",
		"://vc.feishu.cn/j/123456789",
		"javascript:https://vc.feishu.cn/j/123456789",
		"example.com/j/123456789?next=https://vc.feishu.cn/j/123456789",
		"ftp://vc.feishu.cn/j/123456789?next=https://example.com",
	} {
		if got, valid := MeetingNoFromURL(bad); valid {
			t.Errorf("MeetingNoFromURL(%q) = %q, want refused", bad, got)
		}
	}
}

func TestRapidMeetingNoFromURLNormalization(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		digits := rapid.StringMatching(`[0-9]{9}`).Draw(rt, "digits")
		host := rapid.SampledFrom([]string{"vc.feishu.cn", "acme.feishu.cn", "vc.larksuite.com", "meet.larkoffice.com"}).Draw(rt, "host")
		prefix := rapid.SampledFrom([]string{"https://", "http://", "//", ""}).Draw(rt, "prefix")
		suffix := rapid.SampledFrom([]string{"", "/", "?from=cal", "?next=https://example.com", "#https://example.com"}).Draw(rt, "suffix")

		raw := prefix + host + "/j/" + digits + suffix
		got, ok := MeetingNoFromURL(raw)
		if !ok || got != digits {
			rt.Fatalf("MeetingNoFromURL(%q) = (%q, %v), want (%q, true)", raw, got, ok, digits)
		}

		// Untrusted hosts must always be refused regardless of prefix or query content.
		badRaw := prefix + "evil.example.com/j/" + digits + "?next=https://" + host + "/j/" + digits
		if gotBad, okBad := MeetingNoFromURL(badRaw); okBad {
			rt.Fatalf("MeetingNoFromURL(%q) = %q, want refused", badRaw, gotBad)
		}
	})
}
