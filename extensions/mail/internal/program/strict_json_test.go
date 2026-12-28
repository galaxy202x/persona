package program

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/mailwire"
)

func TestStrictJSONHTTPAndToolAndImportBoundaries(t *testing.T) {
	srv := newTestIMAPCaps(t, imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapMove: {}})
	s := newServiceWithAccount(t, srv)
	s.sendMail = func(context.Context, *MailAccount, string, []string, []byte) error { return nil }
	ctx := t.Context()

	uid := uint32(srv.appendMessage(t, "INBOX", rawMessage("Strict", "a@example.com", "body")))
	status, err := srv.user.Status("INBOX", &imap.StatusOptions{UIDValidity: true})
	if err != nil {
		t.Fatal(err)
	}
	validity := status.UIDValidity

	var httpChecked, toolChecked, callJSONChecked, sendChecked, moveChecked, importChecked, rpcChecked int

	httpCases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"flags trailing token", http.MethodPost, "/api/v1/mail/messages/acc_test/" + itoa(uid) + "/flags", `{"mailbox":"INBOX","seen":true}{}`},
		{"flags top-level null", http.MethodPost, "/api/v1/mail/messages/acc_test/" + itoa(uid) + "/flags", `null`},
		{"flags duplicate key", http.MethodPost, "/api/v1/mail/messages/acc_test/" + itoa(uid) + "/flags", `{"mailbox":"INBOX","seen":true,"seen":false}`},
		{"flags escaped duplicate key", http.MethodPost, "/api/v1/mail/messages/acc_test/" + itoa(uid) + "/flags", `{"mailbox":"INBOX","seen":true,"\u0073een":false}`},
		{"flags ASCII case-colliding duplicate key", http.MethodPost, "/api/v1/mail/messages/acc_test/" + itoa(uid) + "/flags", `{"mailbox":"INBOX","seen":true,"Seen":false}`},
		{"flags Unicode SimpleFold duplicate key", http.MethodPost, "/api/v1/mail/messages/acc_test/" + itoa(uid) + "/flags", `{"mailbox":"INBOX","seen":true,"\u017feen":false}`},
		{"flags unknown field", http.MethodPost, "/api/v1/mail/messages/acc_test/" + itoa(uid) + "/flags", `{"mailbox":"INBOX","seen":true,"extra":1}`},
		{"send trailing token", http.MethodPost, "/api/v1/mail/send", `{"account_id":"acc_test","to":[{"email":"b@example.com"}],"subject":"s","text":"t"} 123`},
		{"send top-level null", http.MethodPost, "/api/v1/mail/send", `null`},
		{"send nested duplicate key", http.MethodPost, "/api/v1/mail/send", `{"account_id":"acc_test","to":[{"email":"a@example.com","email":"b@example.com"}],"subject":"s","text":"t"}`},
		{"send unknown field", http.MethodPost, "/api/v1/mail/send", `{"account_id":"acc_test","to":[{"email":"b@example.com"}],"subject":"s","text":"t","bogus":true}`},
		{"add account unknown field", http.MethodPost, "/api/v1/mail/accounts", `{"email":"x@example.com","password":"p","unexpected":"x"}`},
		{"google start trailing token", http.MethodPost, "/api/v1/mail/oauth/google/start", `{}{}`},
		{"google start top-level null", http.MethodPost, "/api/v1/mail/oauth/google/start", `null`},
		{"google finish duplicate key", http.MethodPost, "/api/v1/mail/oauth/google/finish", `{"state":"a","state":"b","code":"c"}`},
		{"microsoft config unknown field", http.MethodPut, "/api/v1/mail/oauth/microsoft/config", `{"client_id":"","extra":"x"}`},
		{"microsoft start unknown field", http.MethodPost, "/api/v1/mail/oauth/microsoft/start", `{"extra":"x"}`},
		{"microsoft finish trailing token", http.MethodPost, "/api/v1/mail/oauth/microsoft/finish", `{"state":"a","code":"c"} 1`},
		{"move duplicate key", http.MethodPost, "/api/v1/mail/messages/acc_test/" + itoa(uid) + "/move", fmt.Sprintf(`{"mailbox":"INBOX","uid_validity":%d,"to":"archive","to":"trash"}`, validity)},
		{"batch move unknown field", http.MethodPost, "/api/v1/mail/messages/acc_test/move", fmt.Sprintf(`{"mailbox":"INBOX","uid_validity":%d,"uids":[%d],"to":"archive","extra":1}`, validity, uid)},
	}

	for _, tc := range httpCases {
		t.Run("http/"+tc.name, func(t *testing.T) {
			code, body := doJSON(t, s, tc.method, tc.path, tc.body)
			if code != http.StatusBadRequest {
				t.Fatalf("%s %s body=%s => status %d (%v), want 400", tc.method, tc.path, tc.body, code, body)
			}
			var errText string
			if err := json.Unmarshal(body["error"], &errText); err != nil || !strings.Contains(errText, "invalid JSON body") {
				t.Fatalf("%s %s error = %s, want invalid JSON body (anti-vacuity)", tc.method, tc.path, body["error"])
			}
			httpChecked++
		})
	}

	// Verify positive backward compatibility on empty-body OAuth start endpoints (Apple sends no body).
	if code, body := doJSON(t, s, http.MethodPost, "/api/v1/mail/oauth/google/start", ""); code != http.StatusBadRequest || string(body["code"]) != `"google_not_configured"` {
		t.Fatalf("empty body google/start = %d %v, want google_not_configured (not JSON parse error)", code, body)
	}
	if code, body := doJSON(t, s, http.MethodPost, "/api/v1/mail/oauth/microsoft/start", ""); code != http.StatusBadRequest || strings.Contains(string(body["error"]), "invalid JSON body") {
		t.Fatalf("empty body microsoft/start = %d %v, want non-JSON config error", code, body)
	}

	// Verify our test message is still in INBOX (none of the rejected requests mutated mailbox state).
	if _, err := s.GetMessage(ctx, "acc_test", uid, "INBOX"); err != nil {
		t.Fatalf("rejected HTTP requests mutated mailbox state: %v", err)
	}

	toolCases := []struct {
		name        string
		tool        string
		args        string
		errContains string
	}{
		{"mail_accounts null", ToolAccounts, `null`, "invalid arguments"},
		{"mail_accounts trailing", ToolAccounts, `{}{}`, "invalid arguments"},
		{"mail_accounts unknown", ToolAccounts, `{"extra":1}`, "invalid arguments"},
		{"mail_mailboxes trailing with valid account", ToolMailboxes, `{"account_id":"acc_test"}{}`, "account_id is required"},
		{"mail_mailboxes dup with valid account", ToolMailboxes, `{"account_id":"acc_test","account_id":"acc_test"}`, "account_id is required"},
		{"mail_mailboxes unknown with valid account", ToolMailboxes, `{"account_id":"acc_test","extra":1}`, "account_id is required"},
		{"mail_search null", ToolSearch, `null`, "invalid arguments"},
		{"mail_search trailing", ToolSearch, `{"account_id":"acc_test"} 1`, "invalid arguments"},
		{"mail_search dup", ToolSearch, `{"account_id":"acc_test","limit":1,"limit":2}`, "invalid arguments"},
		{"mail_search unknown", ToolSearch, `{"account_id":"acc_test","extra":1}`, "invalid arguments"},
		{"mail_read null", ToolRead, `null`, "invalid arguments"},
		{"mail_read trailing", ToolRead, fmt.Sprintf(`{"account_id":"acc_test","uid":%d} extra`, uid), "invalid arguments"},
		{"mail_read dup", ToolRead, fmt.Sprintf(`{"account_id":"acc_test","uid":%d,"uid":%d}`, uid, uid), "invalid arguments"},
		{"mail_read unknown", ToolRead, fmt.Sprintf(`{"account_id":"acc_test","uid":%d,"extra":true}`, uid), "invalid arguments"},
	}

	for _, tc := range toolCases {
		t.Run("tool/"+tc.name, func(t *testing.T) {
			res := s.Call(ctx, tc.tool, json.RawMessage(tc.args), nil)
			text := resultText(t, res)
			if !res.IsError || !strings.Contains(text, tc.errContains) {
				t.Fatalf("%s(%s) = isErr:%v text:%q, want error containing %q", tc.tool, tc.args, res.IsError, text, tc.errContains)
			}
			toolChecked++
		})
	}

	// Positive backward compatibility for ToolAccounts with nil and {} on both Call and CallJSON,
	// plus strict JSON negative checks on CallJSON for ToolAccounts and ToolSearch.
	if res := s.Call(ctx, ToolAccounts, nil, nil); res.IsError {
		t.Fatalf("mail_accounts(nil) failed: %+v", res)
	}
	if _, ok, err := s.CallJSON(ctx, ToolAccounts, nil); !ok || err != nil {
		t.Fatalf("CallJSON mail_accounts(nil) = ok:%v err:%v", ok, err)
	}
	for _, tc := range []struct{ tool, args, want string }{
		{ToolAccounts, `null`, "invalid arguments"},
		{ToolAccounts, `{}{}`, "invalid arguments"},
		{ToolAccounts, `{"extra":1}`, "invalid arguments"},
		{ToolSearch, `null`, "invalid arguments"},
		{ToolSearch, `{"account_id":"acc_test","limit":1,"limit":2}`, "invalid arguments"},
		{ToolSearch, `{"account_id":"acc_test","extra":1}`, "invalid arguments"},
	} {
		if _, ok, err := s.CallJSON(ctx, tc.tool, json.RawMessage(tc.args)); !ok || err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("CallJSON %s(%s) = ok:%v err:%v, want %q", tc.tool, tc.args, ok, err, tc.want)
		}
		callJSONChecked++
	}

	for _, tc := range []struct{ name, args, want string }{
		{"null", `null`, "null"},
		{"trailing", `{"account_id":"acc_test","to":[{"email":"a@example.com"}],"subject":"s","text":"t"}{}`, "trailing"},
		{"dup key", `{"account_id":"acc_test","to":[{"email":"a@example.com"}],"subject":"s","subject":"evil","text":"t"}`, "duplicate"},
		{"unknown field", `{"account_id":"acc_test","to":[{"email":"a@example.com"}],"subject":"s","text":"t","extra":1}`, "unknown field"},
	} {
		t.Run("send_summary/"+tc.name, func(t *testing.T) {
			_, err := SendSummary(json.RawMessage(tc.args))
			if err == nil || !strings.Contains(err.Error(), "invalid arguments") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("SendSummary(%s) = %v, want invalid arguments containing %q", tc.args, err, tc.want)
			}
			sendChecked++
		})
	}

	// Positive baseline: valid PrepareMove succeeds on this CapMove-enabled test server.
	validSingleMove := fmt.Sprintf(`{"account_id":"acc_test","mailbox":"INBOX","uid":%d,"uid_validity":%d,"to":"archive"}`, uid, validity)
	if summary, _, err := s.PrepareMove(ctx, json.RawMessage(validSingleMove)); err != nil || summary == "" {
		t.Fatalf("baseline PrepareMove failed: summary=%q err=%v", summary, err)
	}
	for _, tc := range []struct{ name, args string }{
		{"trailing", validSingleMove + ` 0`},
		{"dup key", fmt.Sprintf(`{"account_id":"acc_test","mailbox":"INBOX","uid":%d,"uid":%d,"uid_validity":%d,"to":"archive"}`, uid, uid, validity)},
		{"case-colliding dup", fmt.Sprintf(`{"account_id":"acc_test","mailbox":"INBOX","uid":%d,"UID":%d,"uid_validity":%d,"to":"archive"}`, uid, uid, validity)},
		{"unknown field", fmt.Sprintf(`{"account_id":"acc_test","mailbox":"INBOX","uid":%d,"uid_validity":%d,"to":"archive","extra":1}`, uid, validity)},
		{"batch dup key", fmt.Sprintf(`{"account_id":"acc_test","mailbox":"INBOX","uids":[%d],"uids":[%d],"uid_validity":%d,"to":"archive"}`, uid, uid, validity)},
		{"batch unknown field", fmt.Sprintf(`{"account_id":"acc_test","mailbox":"INBOX","uids":[%d],"uid_validity":%d,"to":"archive","extra":1}`, uid, validity)},
	} {
		t.Run("prepare_move/"+tc.name, func(t *testing.T) {
			_, _, err := s.PrepareMove(ctx, json.RawMessage(tc.args))
			if err == nil || moveResponseError(err).Code() != "invalid_params" {
				t.Fatalf("PrepareMove(%s) = %v, want invalid_params", tc.args, err)
			}
			moveChecked++
		})
	}

	// ImportAccount strict JSON checks with unique IDs so ErrAccountExists cannot mask decode checks.
	imp, _, _ := newMovingService(t)
	for i, tc := range []struct{ name, raw string }{
		{"null", `null`},
		{"trailing", `{"id":"acc_imp_1","email":"u1@example.com","auth":"password","password":"top-secret-val"}{}`},
		{"dup key", `{"id":"acc_imp_2","id":"acc_imp_2b","email":"u2@example.com","auth":"password","password":"top-secret-val"}`},
		{"unknown field", `{"id":"acc_imp_3","email":"u3@example.com","auth":"password","password":"top-secret-val","bogus":"x"}`},
	} {
		t.Run("import/"+tc.name, func(t *testing.T) {
			_, err := imp.ImportAccount([]byte(tc.raw))
			if err == nil || errors.Is(err, ErrAccountExists) || !strings.Contains(err.Error(), "not valid JSON") {
				t.Fatalf("case %d ImportAccount(%s) = %v, want not valid JSON", i, tc.name, err)
			}
			if strings.Contains(err.Error(), "top-secret-val") {
				t.Fatalf("ImportAccount error leaked secret: %v", err)
			}
			importChecked++
		})
	}

	// RPC envelopes: reject trailing tokens, top-level null, exact and SimpleFold duplicate keys,
	// while preserving compatibility with empty params and hub-injected envelope fields.
	run := s.Methods(testManifest(t))
	if _, err := run(ctx, "status", nil); err != nil {
		t.Fatalf("RPC status(nil) failed: %v", err)
	}
	hubCallWithExtras := json.RawMessage(fmt.Sprintf(
		`{"contribution":"mail","name":"mail_read","args":{"account_id":"acc_test","uid":%d},"call_from":{"kind":"assistant"},"approval_protocol":"v2"}`, uid))
	if _, err := run(ctx, "tools.call", hubCallWithExtras); err != nil {
		t.Fatalf("RPC tools.call with hub envelope fields failed: %v", err)
	}
	for _, tc := range []struct {
		name   string
		method string
		raw    string
		want   string
	}{
		{"rpc null", "mail.message", `null`, "null"},
		{"rpc trailing", "mail.message", fmt.Sprintf(`{"Account":"acc_test","Mailbox":"INBOX","UID":%d}{}`, uid), "trailing"},
		{"rpc dup key", "mail.message", fmt.Sprintf(`{"Account":"acc_test","Mailbox":"INBOX","UID":%d,"UID":%d}`, uid, uid), "duplicate"},
		{"rpc case-colliding key", "mail.message", fmt.Sprintf(`{"Account":"acc_test","Mailbox":"INBOX","UID":%d,"uid":%d}`, uid, uid), "duplicate"},
		{"rpc nested dup in args", "tools.call", fmt.Sprintf(`{"contribution":"mail","name":"mail_read","args":{"account_id":"acc_test","uid":%d,"uid":%d}}`, uid, uid), "duplicate"},
	} {
		t.Run("rpc/"+tc.name, func(t *testing.T) {
			_, err := run(ctx, tc.method, json.RawMessage(tc.raw))
			var extErr *ext.Error
			if !errors.As(err, &extErr) || extErr.Code != "invalid_params" || !strings.Contains(extErr.Message, "params:") || !strings.Contains(extErr.Message, tc.want) {
				t.Fatalf("RPC %s(%s) = %#v, want ext.Error invalid_params containing %q", tc.method, tc.raw, err, tc.want)
			}
			rpcChecked++
		})
	}

	okRef, _ := json.Marshal(mailwire.MessageRef{Account: "acc_test", Mailbox: "INBOX", UID: uid})
	if _, err := run(ctx, "mail.message", okRef); err != nil {
		t.Fatalf("RPC mail.message normal ref failed: %v", err)
	}

	if httpChecked != len(httpCases) || toolChecked != len(toolCases) || callJSONChecked != 6 || sendChecked != 4 || moveChecked != 6 || importChecked != 4 || rpcChecked != 5 {
		t.Fatalf("anti-vacuity counts mismatch: http=%d tool=%d callJSON=%d send=%d move=%d import=%d rpc=%d",
			httpChecked, toolChecked, callJSONChecked, sendChecked, moveChecked, importChecked, rpcChecked)
	}
}
