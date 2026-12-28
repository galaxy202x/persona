package botcard

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// RenderAnswer normalizes open_url button targets (encoding unencoded nested "https://" schemes and unsafe query
// bytes while preserving parameter order and valid %XX escapes) and keeps the prose Markdown readable.
func TestNormalizeOpenURLAndRenderAnswerLinks(t *testing.T) {
	t.Run("nested https in query and valueless trailing param", func(t *testing.T) {
		raw := "https://auth.example.com/v3/signin/continue?plt=xxx&continue=https://app.example.com/callback&sarp=1&authuser"
		want := "https://auth.example.com/v3/signin/continue?plt=xxx&continue=https%3A%2F%2Fapp.example.com%2Fcallback&sarp=1&authuser"

		got, ok := normalizeOpenURL(raw)
		if !ok || got != want {
			t.Fatalf("normalizeOpenURL(%q) = (%q, %v), want (%q, true)", raw, got, ok, want)
		}
		// Idempotent: must not double-encode valid %XX sequences.
		got2, ok2 := normalizeOpenURL(got)
		if !ok2 || got2 != want {
			t.Fatalf("second normalizeOpenURL(%q) = (%q, %v), want (%q, true)", got, got2, ok2, want)
		}

		// RenderAnswer puts the normalized URL into the open_url button while keeping prose readable.
		in := "Please open " + raw + " to continue."
		_, cards := renderCards(t, in, 6000, 5)
		urls, _ := buttonURLs(cards[0].elements())
		if len(urls) != 1 || urls[0] != want {
			t.Fatalf("button URLs = %v, want [%s]", urls, want)
		}
		if prose := allContent(cards[0].elements()); !strings.Contains(prose, raw) {
			t.Fatalf("prose lost original URL: %q", prose)
		}
	})

	t.Run("deduplicates raw and pre-encoded forms of the same URL", func(t *testing.T) {
		raw := "https://auth.example.com/cb?next=https://app.example.com/home"
		enc := "https://auth.example.com/cb?next=https%3A%2F%2Fapp.example.com%2Fhome"
		_, cards := renderCards(t, raw+"\n"+enc, 6000, 5)
		urls, _ := buttonURLs(cards[0].elements())
		if len(urls) != 1 || urls[0] != enc {
			t.Fatalf("button URLs = %v, want single normalized [%s]", urls, enc)
		}
	})

	t.Run("overly long URL omitted from open_url buttons but preserved in prose", func(t *testing.T) {
		longURL := "https://auth.example.com/verify?token=" + strings.Repeat("a", maxOpenURLLen+100)
		if _, ok := normalizeOpenURL(longURL); ok {
			t.Fatalf("normalizeOpenURL accepted URL longer than %d bytes", maxOpenURLLen)
		}
		_, cards := renderCards(t, "Link: "+longURL, 6000, 5)
		if rows := byTag(cards[0].elements(), "column_set"); len(rows) != 0 {
			t.Fatalf("expected no open_url button row for overly long URL, got %v", rows)
		}
		if prose := allContent(cards[0].elements()); !strings.Contains(prose, longURL) {
			t.Fatalf("prose lost overly long URL")
		}
	})

	t.Run("non-ASCII and stray percent in query are safely encoded", func(t *testing.T) {
		raw := "https://example.invalid/search?q=测试&pct=100%done#节"
		got, ok := normalizeOpenURL(raw)
		if !ok {
			t.Fatalf("normalizeOpenURL(%q) = false, want true", raw)
		}
		if strings.Contains(got, "测试") || strings.Contains(got, "%done") || strings.Contains(got, "节") {
			t.Fatalf("unsafe bytes remained unencoded: %q", got)
		}
		if !strings.Contains(got, "%25done") {
			t.Fatalf("stray percent not encoded: %q", got)
		}
	})

	t.Run("SidebarURL remains unchanged", func(t *testing.T) {
		sb := SidebarURL("https://example.invalid/todos/t1")
		got, ok := normalizeOpenURL(sb)
		if !ok || got != sb {
			t.Fatalf("normalizeOpenURL(SidebarURL) = (%q, %v), want (%q, true)", got, ok, sb)
		}
	})
}

func TestStripLinkButtons(t *testing.T) {
	t.Run("strips pure link row while keeping header, prose, panel, and note", func(t *testing.T) {
		c := NewCard("Summary", Blue, "Summary").
			Collapsible("Tools", "- Read `a.go`").
			Markdown("Visit https://auth.example.com/continue?next=https://app.example.com/cb").
			Link("Open Auth", "https://auth.example.com/continue?next=https://app.example.com/cb").
			Note("Done · 2s")
		stripped, ok := StripLinkButtons(c.JSON())
		if !ok {
			t.Fatal("StripLinkButtons returned ok=false, want true")
		}
		if strings.Contains(stripped, `"open_url"`) || strings.Contains(stripped, `"column_set"`) {
			t.Fatalf("stripped card still contains open_url/column_set: %s", stripped)
		}
		for _, want := range []string{"Summary", "collapsible_panel", "Visit https://auth.example.com/continue", "Done · 2s"} {
			if !strings.Contains(stripped, want) {
				t.Fatalf("stripped card lost %q: %s", want, stripped)
			}
		}
		// Second strip is a no-op.
		if again, ok2 := StripLinkButtons(stripped); ok2 || again != stripped {
			t.Fatalf("second StripLinkButtons = (%v), want false", ok2)
		}
	})

	t.Run("preserves callback buttons in mixed column_set", func(t *testing.T) {
		c := NewCard("Approve", Orange, "Approve").
			Buttons(
				Btn("Approve", Primary, map[string]any{"a": "accept", "id": "t1"}),
				LinkBtn("External", "https://example.invalid/doc"),
			)
		stripped, ok := StripLinkButtons(c.JSON())
		if !ok {
			t.Fatal("StripLinkButtons returned ok=false on mixed row")
		}
		if strings.Contains(stripped, `"open_url"`) {
			t.Fatalf("open_url button remained: %s", stripped)
		}
		if !strings.Contains(stripped, `"type":"callback"`) || !strings.Contains(stripped, "Approve") {
			t.Fatalf("callback button was lost: %s", stripped)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(stripped), &doc); err != nil {
			t.Fatalf("stripped JSON invalid: %v", err)
		}
	})

	t.Run("card without open_url buttons is unchanged", func(t *testing.T) {
		raw := NewCard("Plain", Green, "Plain").Markdown("Hello world").JSON()
		out, ok := StripLinkButtons(raw)
		if ok || out != raw {
			t.Fatalf("StripLinkButtons on plain card = ok:%v", ok)
		}
	})
}

func TestCardRejectedAndPostRejected(t *testing.T) {
	cardRejectedCases := []struct {
		name string
		err  error
		want bool
	}{
		{"230099 card content failed", &APIError{Op: "reply", Code: 230099, Msg: "Failed to create card content"}, true},
		{"230025 too large", &APIError{Op: "send", Code: 230025, Msg: "message exceeds limit"}, true},
		{"200621 bad schema", &APIError{Op: "send", Code: 200621, Msg: "invalid"}, true},
		{"200830 bad element", &APIError{Op: "send", Code: 200830, Msg: "invalid"}, true},
		{"230001 invalid request param", &APIError{Op: "reply", Code: 230001, Msg: "Your request contains an invalid request parameter."}, true},
		{"99992402 field validation failed", &APIError{Op: "reply", Code: 99992402, Msg: "field validation failed"}, true},
		{"msg mentions card", &APIError{Op: "reply", Code: 230999, Msg: "card element unsupported"}, true},

		// Strictly excluded non-content errors (even when msg happens to mention "card"):
		{"230002 bot not in chat", &APIError{Op: "send", Code: 230002, Msg: "Bot/User can NOT be out of the chat for card"}, false},
		{"232009 chat dissolved", &APIError{Op: "send", Code: 232009, Msg: "chat dissolved card"}, false},
		{"230011 message recalled", &APIError{Op: "update card", Code: 230011, Msg: "card message recalled"}, false},
		{"230110 message deleted", &APIError{Op: "update card", Code: 230110, Msg: "card message deleted"}, false},
		{"230020 rate limited", &APIError{Op: "update card", Code: 230020, Msg: "card updated too often"}, false},
		{"230429 op rate limited", &APIError{Op: "update card", Code: 230429, Msg: "card frequency limit"}, false},
		{"99991400 app rate limited", &APIError{Op: "send", Code: 99991400, Msg: "rate limit for card"}, false},
		{"99991663 token expired", &APIError{Op: "send", Code: 99991663, Msg: "token expired card"}, false},
		{"99991672 missing permission", &APIError{Op: "send", Code: 99991672, Msg: "no card permission"}, false},
		{"230001 non-interactive update target", &APIError{Op: "update card", Code: 230001, Msg: "Only interactive messages can be updated"}, false},
		{"230001 invalid receive_id", &APIError{Op: "send", Code: 230001, Msg: "invalid receive_id"}, false},
		{"230001 invalid message_id", &APIError{Op: "update card", Code: 230001, Msg: "invalid message_id"}, false},
		{"non-APIError transport failure", errors.New("connection reset by peer"), false},
	}
	for _, tc := range cardRejectedCases {
		t.Run("CardRejected/"+tc.name, func(t *testing.T) {
			if got := CardRejected(tc.err); got != tc.want {
				t.Fatalf("CardRejected(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}

	postRejectedCases := []struct {
		name string
		err  error
		want bool
	}{
		{"230001 invalid param", &APIError{Op: "reply", Code: 230001, Msg: "Your request contains an invalid request parameter."}, true},
		{"99992402 field validation failed", &APIError{Op: "reply", Code: 99992402, Msg: "field validation failed"}, true},
		{"230025 too large", &APIError{Op: "reply", Code: 230025, Msg: "message exceeds limit"}, true},
		{"230099 card-only code does not trigger plain text", &APIError{Op: "reply", Code: 230099, Msg: "invalid card"}, false},
		{"230002 not in chat", &APIError{Op: "send", Code: 230002, Msg: "not in chat"}, false},
		{"230020 rate limited", &APIError{Op: "send", Code: 230020, Msg: "frequency limit"}, false},
		{"230011 recalled", &APIError{Op: "reply", Code: 230011, Msg: "recalled"}, false},
		{"230001 invalid receive_id", &APIError{Op: "send", Code: 230001, Msg: "invalid receive_id"}, false},
	}
	for _, tc := range postRejectedCases {
		t.Run("PostRejected/"+tc.name, func(t *testing.T) {
			if got := PostRejected(tc.err); got != tc.want {
				t.Fatalf("PostRejected(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestSensitiveContentAuditCodesAndBoundaries(t *testing.T) {
	auditCodes := []int{230028, 230022, 11312, 11248, 18054}
	for _, code := range auditCodes {
		t.Run("structured/"+strconv.Itoa(code), func(t *testing.T) {
			err := &APIError{Op: "send", Code: code, Msg: "content audit refused card post markdown"}
			if !SensitiveContentRejected(err) {
				t.Fatalf("SensitiveContentRejected(%d) = false, want true", code)
			}
			if !Refused(err) {
				t.Fatalf("Refused(%d) = false, want true", code)
			}
			if CardRejected(err) {
				t.Fatalf("CardRejected(%d) = true, want false", code)
			}
			if PostRejected(err) {
				t.Fatalf("PostRejected(%d) = true, want false", code)
			}
			if Transient(err) {
				t.Fatalf("Transient(%d) = true, want false", code)
			}
		})
		t.Run("canonical/"+strconv.Itoa(code), func(t *testing.T) {
			err := fmt.Errorf("feishu reply: %d rejected", code)
			if !SensitiveContentRejected(err) {
				t.Fatalf("SensitiveContentRejected(%v) = false, want true", err)
			}
			if !Refused(err) {
				t.Fatalf("Refused(%v) = false, want true", err)
			}
		})
		t.Run("wrapped/"+strconv.Itoa(code), func(t *testing.T) {
			for _, msg := range []string{
				fmt.Sprintf("upstream rejected code=%d", code),
				fmt.Sprintf("audit failed code: %d for message", code),
				fmt.Sprintf("audit failed code:%d", code),
				fmt.Sprintf("audit failed code %d", code),
				fmt.Sprintf("feishu api errcode %d", code),
				fmt.Sprintf("errcode=%d", code),
				fmt.Sprintf("error_code: %d", code),
				fmt.Sprintf("error_code=%d", code),
				fmt.Sprintf(`{"code":%d,"msg":"rejected"}`, code),
				fmt.Sprintf("upstream (%d)", code),
				fmt.Sprintf("status (%d)", code),
				fmt.Sprintf("code (%d)", code),
				fmt.Sprintf("feishu send (%d): rejected", code),
				fmt.Sprintf("feishu update card (%d): rejected", code),
				fmt.Sprintf("feishu send: %d: rejected", code),
				fmt.Sprintf("lark reply: %d: rejected", code),
				fmt.Sprintf("upstream error: %d rejected", code),
				fmt.Sprintf("audit failed (%d)", code),
				fmt.Sprintf("content audit: %d", code),
				fmt.Sprintf("audit check failed: %d", code),
				fmt.Sprintf("audit check failed (%d)", code),
				fmt.Sprintf("upstream error: (%d) rejected", code),
				fmt.Sprintf("err: %d rejected", code),
				fmt.Sprintf("upstream err %d", code),
				fmt.Sprintf("upstream error=%d", code),
				fmt.Sprintf(`{"error":%d,"msg":"rejected"}`, code),
				fmt.Sprintf(`Post "https://feishu.example:11312/open-apis/im/v1/messages": upstream rejected code=%d`, code),
				fmt.Sprintf(`Post "http://[::1]:%d/callback?code=%d": upstream error: %d rejected`, code, code, code),
			} {
				err := errors.New(msg)
				if !SensitiveContentRejected(err) {
					t.Fatalf("SensitiveContentRejected(%q) = false, want true", msg)
				}
				if !Refused(err) {
					t.Fatalf("Refused(%q) = false, want true", msg)
				}
				if Transient(err) {
					t.Fatalf("Transient(%q) = true, want false", msg)
				}
			}
		})
	}

	t.Run("explicit_wrapper_regressions", func(t *testing.T) {
		for _, msg := range []string{
			"upstream error: 11312 rejected",
			"audit failed (11312)",
			"content audit: 18054",
		} {
			err := errors.New(msg)
			if !SensitiveContentRejected(err) {
				t.Fatalf("SensitiveContentRejected(%q) = false, want true", msg)
			}
			if !Refused(err) {
				t.Fatalf("Refused(%q) = false, want true", msg)
			}
			if Transient(err) {
				t.Fatalf("Transient(%q) = true, want false", msg)
			}
		}
	})

	falsePositives := []struct {
		name string
		err  error
	}{
		{"message id with 11312", errors.New("send failed for message om_11312_abc")},
		{"message id with 11248", errors.New("send failed for message om_11248_xyz")},
		{"message id with 18054", errors.New("send failed for message om_xxx18054xxx")},
		{"message id with 230022", errors.New("send failed for message om_230022_abc")},
		{"hyphenated request id", errors.New("request req-11312 rejected")},
		{"hyphenated trailing id", errors.New("request req-230022-abc rejected")},
		{"longer number", errors.New("trace 113129 failed")},
		{"bare unrelated token", errors.New("item 11312 failed")},
		{"error wrapper with opaque message id", errors.New("upstream error: om_11312_abc rejected")},
		{"audit wrapper with hyphenated request id", errors.New("audit failed (req-11312)")},
		{"error wrapper with unrelated intervening word", errors.New("error: item 11312 failed")},
		{"single-label error host port", errors.New("connect to error:11312 failed")},
		{"single-label audit host port", errors.New("connect to audit:11312 failed")},
		{"structured non-audit code overrides msg digits", &APIError{Op: "send", Code: 503, Msg: "upstream port 11312 failed"}},
		{"structured non-audit code overrides error wrapper", &APIError{Op: "send", Code: 503, Msg: "upstream error: 11312 rejected"}},
		{"structured invalid param with id", &APIError{Op: "send", Code: 230001, Msg: "bad message om_11312_abc"}},
	}
	for _, tc := range falsePositives {
		t.Run("no_false_positive/"+tc.name, func(t *testing.T) {
			if SensitiveContentRejected(tc.err) {
				t.Fatalf("SensitiveContentRejected(%v) = true, want false", tc.err)
			}
		})
	}

	t.Run("url_and_network_ports_stay_transient", func(t *testing.T) {
		var cases []struct {
			name string
			err  error
		}
		for _, port := range auditCodes {
			p := strconv.Itoa(port)
			cases = append(cases,
				struct {
					name string
					err  error
				}{
					name: "post_url_and_dial_ipv4/" + p,
					err:  fmt.Errorf(`Post "https://feishu.example:%s/open-apis/im/v1/messages": dial tcp 192.0.2.1:%s: connection refused`, p, p),
				},
				struct {
					name string
					err  error
				}{
					name: "dial_ipv6/" + p,
					err:  fmt.Errorf("dial tcp [::1]:%s: connect: connection refused", p),
				},
				struct {
					name string
					err  error
				}{
					name: "host_port/" + p,
					err:  fmt.Errorf("connect to feishu.example:%s failed", p),
				},
				struct {
					name string
					err  error
				}{
					name: "explicit_port/" + p,
					err:  fmt.Errorf("dial failed on port %s", p),
				},
				struct {
					name string
					err  error
				}{
					name: "listen_colon_port/" + p,
					err:  fmt.Errorf("listen tcp :%s: bind: address already in use", p),
				},
			)
		}
		cases = append(cases,
			struct {
				name string
				err  error
			}{name: "feishu_host_url_port", err: errors.New(`Post "http://feishu:11312/open-apis/im/v1/messages": dial tcp: connection refused`)},
			struct {
				name string
				err  error
			}{name: "feishu_host_dial_port", err: errors.New("dial tcp feishu:11312: connection refused")},
			struct {
				name string
				err  error
			}{name: "status_host_dial_port", err: errors.New("dial tcp status:11312: connection refused")},
			struct {
				name string
				err  error
			}{name: "code_host_url_port", err: errors.New(`Post "https://code:11312/open-apis/im/v1/messages": dial tcp: connection refused`)},
			struct {
				name string
				err  error
			}{name: "port_equals", err: errors.New("upstream port=11312 timeout")},
			struct {
				name string
				err  error
			}{name: "port_colon", err: errors.New("upstream port: 11248 unreachable")},
			struct {
				name string
				err  error
			}{name: "port_parens", err: errors.New("upstream port (18054) refused")},
			struct {
				name string
				err  error
			}{name: "url_query_code", err: errors.New(`Get "https://feishu.example/open-apis/im/v1/messages?code=11312": context deadline exceeded`)},
			struct {
				name string
				err  error
			}{name: "ipv6_url_port_and_query_code", err: errors.New(`Get "http://[::1]:11312/callback?code=11312": context deadline exceeded`)},
			struct {
				name string
				err  error
			}{name: "ipv6_doc_url_port_and_query_err", err: errors.New(`Get "https://[2001:db8::1]:11248/v1?err=18054": i/o timeout`)},
			struct {
				name string
				err  error
			}{name: "ipv6_uppercase_url_multi_query", err: errors.New(`Get "https://[2001:DB8::1]:11248/v1?code=230028&err=18054": EOF`)},
			struct {
				name string
				err  error
			}{name: "ipv6_zone_url_query_code", err: errors.New(`Get "http://[fe80::1%25en0]:11312/callback?code=11312": context deadline exceeded`)},
			struct {
				name string
				err  error
			}{name: "ipv6_mapped_ipv4_url_query", err: errors.New(`Get "http://[::ffff:192.0.2.1]:18054/v1?code=11248": connection reset by peer`)},
			struct {
				name string
				err  error
			}{name: "ipv6_url_without_port_query_code", err: errors.New(`Get "http://[::1]/callback?code=11312": context deadline exceeded`)},
			struct {
				name string
				err  error
			}{name: "ipv6_url_with_userinfo_query_code", err: errors.New(`Get "http://user:pass@[::1]:11312/callback?code=11312": context deadline exceeded`)},
			struct {
				name string
				err  error
			}{name: "ipv6_url_and_tcp_pair", err: errors.New(`Post "http://[::1]:11312/callback?code=11312": read tcp [::1]:54321->[::1]:11312: i/o timeout`)},
			struct {
				name string
				err  error
			}{name: "schemeless_ipv6_port_path_query", err: errors.New("connect to [::1]:11312/callback?code=11312 failed")},
			struct {
				name string
				err  error
			}{name: "schemeless_ipv4_port_path_query", err: errors.New("connect to 192.0.2.1:11312/callback?code=11312 failed")},
		)

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if SensitiveContentRejected(tc.err) {
					t.Fatalf("SensitiveContentRejected(%v) = true, want false", tc.err)
				}
				if Refused(tc.err) {
					t.Fatalf("Refused(%v) = true, want false", tc.err)
				}
				if !Transient(tc.err) {
					t.Fatalf("Transient(%v) = false, want true", tc.err)
				}
			})
		}
	})
}

func TestPermanentRefusalCodesExcludedFromFallback(t *testing.T) {
	codes := []int{230019, 230022, 230029, 230038, 230054, 230075, 230111, 232009, 11312, 11248, 18054}
	for _, code := range codes {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			apiErr := &APIError{Op: "reply", Code: code, Msg: "card post markdown rejected"}
			if !Refused(apiErr) {
				t.Fatalf("Refused(%d) = false, want true", code)
			}
			if CardRejected(apiErr) {
				t.Fatalf("CardRejected(%d) = true, want false", code)
			}
			if PostRejected(apiErr) {
				t.Fatalf("PostRejected(%d) = true, want false", code)
			}
			if Transient(apiErr) {
				t.Fatalf("Transient(%d) = true, want false", code)
			}
			textErr := fmt.Errorf("feishu send: %d refused", code)
			if !Refused(textErr) {
				t.Fatalf("Refused(%v) = false, want true", textErr)
			}
		})
	}
}

type stubHTTPStatusError struct {
	status int
	msg    string
	err    error
}

func (e stubHTTPStatusError) Error() string   { return e.msg }
func (e stubHTTPStatusError) Unwrap() error   { return e.err }
func (e stubHTTPStatusError) HTTPStatus() int { return e.status }

func TestGatewayEmpty403(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"structured 403 empty", stubHTTPStatusError{status: http.StatusForbidden, msg: "feishu reply: HTTP 403"}, true},
		{"structured 403 json decode err", stubHTTPStatusError{status: http.StatusForbidden, msg: "feishu send: HTTP 403: unexpected end of JSON input", err: errors.New("unexpected end of JSON input")}, true},
		{"wrapped structured 403", fmt.Errorf("deliver: %w", stubHTTPStatusError{status: http.StatusForbidden, msg: "feishu reply: HTTP 403"}), true},
		{"canonical text HTTP 403", errors.New("feishu reply: HTTP 403"), true},
		{"canonical text HTTP 403 with decode err", errors.New("feishu send: HTTP 403: unexpected end of JSON input"), true},
		{"structured 403 with APIError business code", stubHTTPStatusError{status: http.StatusForbidden, msg: "feishu send: HTTP 403", err: &APIError{Op: "send", Code: 99991672, Msg: "no permission"}}, false},
		{"APIError 99991672", &APIError{Op: "send", Code: 99991672, Msg: "HTTP 403 forbidden"}, false},
		{"canonical business code with HTTP 403 text", errors.New("feishu send: 99991672 HTTP 403 forbidden"), false},
		{"structured 500", stubHTTPStatusError{status: http.StatusInternalServerError, msg: "feishu send: HTTP 500"}, false},
		{"structured 429", stubHTTPStatusError{status: http.StatusTooManyRequests, msg: "feishu send: HTTP 429"}, false},
		{"structured 401", stubHTTPStatusError{status: http.StatusUnauthorized, msg: "feishu send: HTTP 401"}, false},
		{"stream id 403", errors.New("stream ID 403 failed"), false},
		{"message id 403", errors.New("message om_403_abc failed"), false},
		{"bare 403 without HTTP prefix", errors.New("forbidden 403"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := GatewayEmpty403(tc.err); got != tc.want {
				t.Fatalf("GatewayEmpty403(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestNeutralizeLarkAtTags(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "at all with label",
			in:   `Hello <at user_id="all">everyone</at>!`,
			want: "Hello \uFF1Cat user_id=\"all\"\uFF1Eeveryone\uFF1C/at\uFF1E!",
		},
		{
			name: "at all with CJK label",
			in:   `<at user_id="all">所有人</at>`,                       // i18n-ignore
			want: "\uFF1Cat user_id=\"all\"\uFF1E所有人\uFF1C/at\uFF1E", // i18n-ignore
		},
		{
			name: "uppercase and mixed case attributes",
			in:   `<AT id=all></AT> and <At user_id="ou_123">Alice</At >`,
			want: "\uFF1CAT id=all\uFF1E\uFF1C/AT\uFF1E and \uFF1CAt user_id=\"ou_123\"\uFF1EAlice\uFF1C/At \uFF1E",
		},
		{
			name: "orphan opening and closing tags",
			in:   `open <at user_id="all"> and close </at> and bare <at> and self <at/>`,
			want: "open \uFF1Cat user_id=\"all\"\uFF1E and close \uFF1C/at\uFF1E and bare \uFF1Cat\uFF1E and self \uFF1Cat/\uFF1E",
		},
		{
			name: "unclosed open tag",
			in:   `prefix <at user_id="all"`,
			want: "prefix \uFF1Cat user_id=\"all\"",
		},
		{
			name: "nested angle brackets cannot re-form tag",
			in:   `<<at user_id="all">x</at> and <at user_id="a<b">y</at>`,
			want: "<\uFF1Cat user_id=\"all\"\uFF1Ex\uFF1C/at\uFF1E and \uFF1Cat user_id=\"a<b\">y\uFF1C/at\uFF1E",
		},
		{
			name: "unrelated tags and comparisons untouched",
			in:   `1 < 2 && 3 > 1, <atom>1</atom>, <attach>, <at_foo>, <b>bold</b>`,
			want: `1 < 2 && 3 > 1, <atom>1</atom>, <attach>, <at_foo>, <b>bold</b>`,
		},
		{
			name: "plain text unchanged",
			in:   "plain message with no tags",
			want: "plain message with no tags",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NeutralizeLarkAtTags(tc.in)
			if got != tc.want {
				t.Fatalf("NeutralizeLarkAtTags(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if tags := collectLarkAtTags(got, false); len(tags) != 0 {
				t.Fatalf("NeutralizeLarkAtTags(%q) still contains active at-tags %v: %q", tc.in, tags, got)
			}
			// Idempotent.
			if again := NeutralizeLarkAtTags(got); again != got {
				t.Fatalf("NeutralizeLarkAtTags not idempotent: %q -> %q", got, again)
			}
		})
	}
}

func TestQuoteInlineCode(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		want   string
		wantOK bool
	}{
		{
			name:   "simple inline shell command",
			in:     "Run `sleep 70` to reproduce.",
			want:   "Run \u201Csleep 70\u201D to reproduce.",
			wantOK: true,
		},
		{
			name:   "multiple inline spans",
			in:     "Compare `foo` and `bar baz`.",
			want:   "Compare \u201Cfoo\u201D and \u201Cbar baz\u201D.",
			wantOK: true,
		},
		{
			name:   "double backtick span with inner backtick",
			in:     "Use `` `sleep 70` `` here.",
			want:   "Use \u201C'sleep 70'\u201D here.",
			wantOK: true,
		},
		{
			name:   "skips fenced backtick block while quoting prose",
			in:     "Run `sleep 70` first:\n\n```sh\necho `uname -a`\nsleep 70\n```\n\nThen `echo done`.",
			want:   "Run \u201Csleep 70\u201D first:\n\n```sh\necho `uname -a`\nsleep 70\n```\n\nThen \u201Cecho done\u201D.",
			wantOK: true,
		},
		{
			name:   "fenced only unchanged",
			in:     "```sh\n`sleep 70`\n```",
			want:   "```sh\n`sleep 70`\n```",
			wantOK: false,
		},
		{
			name:   "tilde fenced only unchanged",
			in:     "~~~\n`sleep 70`\n~~~",
			want:   "~~~\n`sleep 70`\n~~~",
			wantOK: false,
		},
		{
			name:   "indented code block unchanged",
			in:     "Header:\n\n    `sleep 70`",
			want:   "Header:\n\n    `sleep 70`",
			wantOK: false,
		},
		{
			name:   "no backticks unchanged",
			in:     "plain prose without code",
			want:   "plain prose without code",
			wantOK: false,
		},
		{
			name:   "escaped backticks unchanged",
			in:     "escaped \\`sleep 70\\`",
			want:   "escaped \\`sleep 70\\`",
			wantOK: false,
		},
		{
			name:   "unclosed backtick unchanged",
			in:     "unclosed ``code `span`",
			want:   "unclosed ``code \u201Cspan\u201D",
			wantOK: true,
		},
		{
			name:   "preserves existing at mention outside code",
			in:     `<at user_id="ou_1">Alice</at> please run ` + "`sleep 70`",
			want:   `<at user_id="ou_1">Alice</at> please run ` + "\u201Csleep 70\u201D",
			wantOK: true,
		},
		{
			name:   "refuses rewrite that would activate at tag from inline code",
			in:     "Use `<at user_id=\"all\">everyone</at>` and `sleep 70`",
			want:   "Use `<at user_id=\"all\">everyone</at>` and `sleep 70`",
			wantOK: false,
		},
		{
			name:   "refuses rewrite when inline code only holds at tag",
			in:     "`<at id=all></at>`",
			want:   "`<at id=all></at>`",
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := QuoteInlineCode(tc.in)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("QuoteInlineCode(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.wantOK)
			}
			if ok {
				if again, ok2 := QuoteInlineCode(got); ok2 || again != got {
					t.Fatalf("second QuoteInlineCode(%q) = (%q, %v), want unchanged false", got, again, ok2)
				}
			}
		})
	}
}
