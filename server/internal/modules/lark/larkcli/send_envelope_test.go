package larkcli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestSendAndReplyRejectExitZeroErrorAndInvalidEnvelopes(t *testing.T) {
	cases := []struct {
		name      string
		stdout    string
		wantKind  ErrorKind
		noLeakStr string
	}{
		{
			name:     "bot_not_in_chat_code",
			stdout:   `{"code":230002,"msg":"Bot not in the chat"}`,
			wantKind: KindBotNotInChat,
		},
		{
			name:     "ok_false_token_expired",
			stdout:   `{"ok":false,"error":{"type":"authentication","subtype":"token_expired","message":"user access token expired"}}`,
			wantKind: KindExpired,
		},
		{
			name:     "ok_false_rate_limited",
			stdout:   `{"ok":false,"error":{"type":"rate_limit","subtype":"rate_limited","message":"too many requests"}}`,
			wantKind: KindRateLimited,
		},
		{
			name:      "ok_false_unclassified_error_no_body_leak",
			stdout:    `{"ok":false,"code":99991663,"msg":"private-body-secret-token"}`,
			wantKind:  KindOther,
			noLeakStr: "private-body-secret-token",
		},
		{
			name:     "error_object_with_zero_exit",
			stdout:   `{"error":{"type":"api","message":"upstream rejected"}}`,
			wantKind: KindOther,
		},
		{
			name:     "empty_stdout",
			stdout:   ``,
			wantKind: KindOther,
		},
		{
			name:     "non_json_stdout",
			stdout:   `message sent`,
			wantKind: KindOther,
		},
		{
			name:     "truncated_json_stdout",
			stdout:   `{"ok":true,"data":{"message_id":"om_123"`,
			wantKind: KindOther,
		},
	}

	for _, tc := range cases {
		for _, identity := range []string{"bot", "user"} {
			for _, isReply := range []bool{false, true} {
				op := "send"
				if isReply {
					op = "reply"
				}
				t.Run(tc.name+"/"+identity+"/"+op, func(t *testing.T) {
					dir := t.TempDir()
					bin := filepath.Join(dir, "lark-cli")
					outPath := filepath.Join(dir, "stdout.txt")
					if err := os.WriteFile(outPath, []byte(tc.stdout), 0o600); err != nil {
						t.Fatal(err)
					}
					t.Setenv("TEST_SEND_OUT", outPath)
					script := `#!/bin/sh
cat "$TEST_SEND_OUT"
exit 0
`
					if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
						t.Fatal(err)
					}

					r := New(Config{Bin: bin, Timeout: 2 * time.Second})
					var (
						raw []byte
						err error
					)
					if isReply {
						raw, err = r.ReplyTextAs(context.Background(), identity, "om_example_parent", "hello", "idem-1", true)
					} else {
						raw, err = r.SendTextAs(context.Background(), identity, "oc_example_chat", "hello", "idem-1")
					}
					if err == nil {
						t.Fatalf("expected error for exit-0 %s stdout %q, got raw=%q", op, tc.stdout, string(raw))
					}
					if gotKind := KindOf(err); gotKind != tc.wantKind {
						t.Fatalf("KindOf(err) = %q, want %q (err=%v)", gotKind, tc.wantKind, err)
					}
					if tc.noLeakStr != "" && strings.Contains(err.Error(), tc.noLeakStr) {
						t.Fatalf("error leaked response body: %v", err)
					}
				})
			}
		}
	}
}

func TestSendAndReplyAcceptValidSuccessEnvelopes(t *testing.T) {
	for _, stdout := range []string{
		`{"ok":true,"data":{"message_id":"om_example_sent_1"}}`,
		`{"code":0,"data":{"message_id":"om_example_sent_2"}}`,
	} {
		dir := t.TempDir()
		bin := filepath.Join(dir, "lark-cli")
		outPath := filepath.Join(dir, "stdout.txt")
		if err := os.WriteFile(outPath, []byte(stdout), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TEST_SEND_OUT", outPath)
		script := `#!/bin/sh
cat "$TEST_SEND_OUT"
exit 0
`
		if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		r := New(Config{Bin: bin, Timeout: 2 * time.Second})
		raw, err := r.SendTextAs(context.Background(), "bot", "oc_example_chat", "hello", "idem-ok")
		if err != nil {
			t.Fatalf("SendTextAs(%s) unexpected error: %v", stdout, err)
		}
		if got := SentMessageID(raw); !strings.HasPrefix(got, "om_example_sent_") {
			t.Fatalf("SentMessageID(%s) = %q", string(raw), got)
		}
	}
}

func TestSendAndReplyInvalidateUserAuthCacheOnlyOnUserSignedOutEnvelope(t *testing.T) {
	for _, identity := range []string{"user", "bot"} {
		for _, isReply := range []bool{false, true} {
			op := "send"
			if isReply {
				op = "reply"
			}
			t.Run(identity+"/"+op, func(t *testing.T) {
				dir := t.TempDir()
				bin := filepath.Join(dir, "lark-cli")
				authCountPath := filepath.Join(dir, "auth-count")
				t.Setenv("TEST_AUTH_COUNT", authCountPath)
				script := `#!/bin/sh
if [ "$1" = "auth" ] && [ "$2" = "status" ]; then
  printf 'x' >> "$TEST_AUTH_COUNT"
  printf '%s\n' '{"appId":"cli_example","brand":"lark","credentialSource":"local","defaultAs":"user","identities":{"user":{"status":"ready","available":true,"openId":"ou_example_user","userName":"Example User","tokenStatus":"valid","scope":"im:message:send_as_bot","expiresAt":"2030-01-08T12:00:00Z","refreshExpiresAt":"2030-01-15T12:00:00Z"}},"identity":"user","tokenType":"Bearer"}'
  exit 0
fi
printf '%s\n' '{"ok":false,"error":{"type":"authentication","subtype":"token_expired","message":"token expired"}}'
exit 0
`
				if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}

				r := New(Config{Bin: bin, Timeout: 2 * time.Second})
				ctx := context.Background()
				auth, err := r.AuthStatus(ctx)
				if err != nil || !auth.LoggedIn {
					t.Fatalf("initial AuthStatus = %+v, err = %v", auth, err)
				}
				if _, err := r.AuthStatus(ctx); err != nil {
					t.Fatalf("cached AuthStatus err = %v", err)
				}
				before, err := os.ReadFile(authCountPath)
				if err != nil || len(before) != 1 {
					t.Fatalf("expected 1 auth probe before send, got %d (err=%v)", len(before), err)
				}

				if isReply {
					_, err = r.ReplyTextAs(ctx, identity, "om_example_parent", "hello", "idem-1", false)
				} else {
					_, err = r.SendTextAs(ctx, identity, "oc_example_chat", "hello", "idem-1")
				}
				if KindOf(err) != KindExpired {
					t.Fatalf("KindOf(err) = %q, want %q (err=%v)", KindOf(err), KindExpired, err)
				}

				if _, err := r.AuthStatus(ctx); err != nil {
					t.Fatalf("post-send AuthStatus err = %v", err)
				}
				after, err := os.ReadFile(authCountPath)
				if err != nil {
					t.Fatal(err)
				}
				wantCount := 1
				if identity == "user" {
					wantCount = 2
				}
				if len(after) != wantCount {
					t.Fatalf("auth probe count after %s %s = %d, want %d", identity, op, len(after), wantCount)
				}
			})
		}
	}
}

func TestRapidCheckSendEnvelopeInvariants(t *testing.T) {
	r := New(Config{})
	rapid.Check(t, func(rt *rapid.T) {
		identity := rapid.SampledFrom([]string{"bot", "user"}).Draw(rt, "identity")
		mode := rapid.IntRange(0, 4).Draw(rt, "mode")
		switch mode {
		case 0:
			// ok=false must always fail.
			msg := rapid.StringN(0, 48, 48).Draw(rt, "msg")
			payload, err := json.Marshal(map[string]any{"ok": false, "msg": msg})
			if err != nil {
				rt.Fatal(err)
			}
			if gotErr := r.checkSendEnvelope(identity, payload); gotErr == nil {
				rt.Fatalf("checkSendEnvelope(%q, %s) = nil, want error", identity, payload)
			}
		case 1:
			// Any non-zero numeric error code must always fail.
			code := rapid.IntRange(1, 999999).Draw(rt, "code")
			if rapid.Bool().Draw(rt, "neg") {
				code = -code
			}
			payload, err := json.Marshal(map[string]any{"code": code, "msg": "failed"})
			if err != nil {
				rt.Fatal(err)
			}
			if gotErr := r.checkSendEnvelope(identity, payload); gotErr == nil {
				rt.Fatalf("checkSendEnvelope(%q, %s) = nil, want error", identity, payload)
			}
		case 2:
			// Non-empty error payload must always fail.
			errText := rapid.StringMatching(`[a-z0-9 _-]{1,24}`).Draw(rt, "errText")
			payload, err := json.Marshal(map[string]any{"ok": true, "error": map[string]any{"message": errText}})
			if err != nil {
				rt.Fatal(err)
			}
			if gotErr := r.checkSendEnvelope(identity, payload); gotErr == nil {
				rt.Fatalf("checkSendEnvelope(%q, %s) = nil, want error", identity, payload)
			}
		case 3:
			// Non-object or malformed JSON must always fail.
			bad := rapid.SampledFrom([]string{"", "   ", "null", "[]", `"ok"`, "123", "{bad", `{"ok":true`}).Draw(rt, "bad")
			if gotErr := r.checkSendEnvelope(identity, []byte(bad)); gotErr == nil {
				rt.Fatalf("checkSendEnvelope(%q, %q) = nil, want error", identity, bad)
			}
		case 4:
			// Valid ok=true / code=0 envelope with no error must succeed.
			msgID := "om_" + rapid.StringMatching(`[a-zA-Z0-9_-]{1,24}`).Draw(rt, "msgID")
			payload, err := json.Marshal(map[string]any{
				"ok":   true,
				"code": 0,
				"data": map[string]any{"message_id": msgID},
			})
			if err != nil {
				rt.Fatal(err)
			}
			if gotErr := r.checkSendEnvelope(identity, payload); gotErr != nil {
				rt.Fatalf("checkSendEnvelope(%q, %s) = %v, want nil", identity, payload, gotErr)
			}
		}
	})
}
