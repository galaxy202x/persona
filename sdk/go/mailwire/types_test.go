package mailwire

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestIDTypesAndEnumValidation(t *testing.T) {
	if MailAccountID("acc-1").String() != "acc-1" {
		t.Fatal("MailAccountID.String mismatch")
	}
	if MailMessageID("<id@example.com>").String() != "<id@example.com>" {
		t.Fatal("MailMessageID.String mismatch")
	}
	if MailAttachmentID("att-2").String() != "att-2" {
		t.Fatal("MailAttachmentID.String mismatch")
	}
	if OAuthClientID("client-3").String() != "client-3" {
		t.Fatal("OAuthClientID.String mismatch")
	}

	for _, tc := range []struct {
		s    MailAccountStatus
		want bool
	}{
		{MailAccountStatusOK, true},
		{MailAccountStatusError, true},
		{"", false},
		{"OK", false},
		{"degraded", false},
	} {
		if got := tc.s.Valid(); got != tc.want {
			t.Errorf("MailAccountStatus(%q).Valid() = %v, want %v", tc.s, got, tc.want)
		}
	}

	for _, tc := range []struct {
		r    MailboxRole
		want bool
	}{
		{RoleInbox, true},
		{RoleSent, true},
		{RoleDrafts, true},
		{RoleTrash, true},
		{RoleArchive, true},
		{RoleJunk, true},
		{"", false},
		{"INBOX", false},
		{"spam", false},
	} {
		if got := tc.r.Valid(); got != tc.want {
			t.Errorf("MailboxRole(%q).Valid() = %v, want %v", tc.r, got, tc.want)
		}
	}

	for _, tc := range []struct {
		s    BatchMoveStatus
		want bool
	}{
		{BatchMoveMoved, true},
		{BatchMoveMissing, true},
		{BatchMoveFailed, true},
		{BatchMovePartial, true},
		{BatchMoveUnknown, true},
		{BatchMoveSkipped, true},
		{"", false},
		{"MOVED", false},
		{"pending", false},
	} {
		if got := tc.s.Valid(); got != tc.want {
			t.Errorf("BatchMoveStatus(%q).Valid() = %v, want %v", tc.s, got, tc.want)
		}
	}

	// Unknown enum values decode and re-encode unchanged for forward compatibility.
	var acc MailAccount
	if err := json.Unmarshal([]byte(`{"id":"a1","status":"future_status"}`), &acc); err != nil {
		t.Fatal(err)
	}
	if acc.Status != MailAccountStatus("future_status") || acc.Status.Valid() {
		t.Fatalf("unexpected status %q", acc.Status)
	}
	raw, err := json.Marshal(acc)
	if err != nil || !strings.Contains(string(raw), `"status":"future_status"`) {
		t.Fatalf("unknown account status did not round-trip: %s (%v)", raw, err)
	}

	var box Mailbox
	if err := json.Unmarshal([]byte(`{"name":"Custom","role":"future_role"}`), &box); err != nil {
		t.Fatal(err)
	}
	if box.Role != MailboxRole("future_role") || box.Role.Valid() {
		t.Fatalf("unexpected role %q", box.Role)
	}

	var item BatchMoveItem
	if err := json.Unmarshal([]byte(`{"uid":1,"status":"future_outcome"}`), &item); err != nil {
		t.Fatal(err)
	}
	if item.Status != BatchMoveStatus("future_outcome") || item.Status.Valid() {
		t.Fatalf("unexpected batch move status %q", item.Status)
	}
}

func TestMailAccountSecretsNotMarshaled(t *testing.T) {
	acc := MailAccount{
		ID:       "acc-1",
		Name:     "Work",
		Email:    "user@example.com",
		Provider: ProviderGmail,
		Auth:     AuthPassword,
		Status:   MailAccountStatusOK,
		Password: "super-secret-password",
		OAuth: &OAuthCreds{
			Provider:     "microsoft",
			ClientID:     "oauth-client-id",
			RefreshToken: "super-secret-refresh-token",
		},
	}
	raw, err := json.Marshal(acc)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, secret := range []string{"super-secret-password", "super-secret-refresh-token", "oauth-client-id"} {
		if strings.Contains(s, secret) {
			t.Fatalf("MailAccount JSON leaked secret value %q: %s", secret, s)
		}
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"password", "Password", "oauth", "OAuth"} {
		if _, exists := fields[key]; exists {
			t.Fatalf("MailAccount JSON unexpectedly exported secret key %q: %s", key, s)
		}
	}

	// Inbound JSON cannot inject Password or OAuth into MailAccount.
	var decoded MailAccount
	if err := json.Unmarshal([]byte(`{"id":"acc-1","password":"injected","oauth":{"refresh_token":"injected"}}`), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Password != "" || decoded.OAuth != nil {
		t.Fatalf("MailAccount accepted secret fields from JSON: password=%q oauth=%+v", decoded.Password, decoded.OAuth)
	}
}

func TestMessageIDsUnmarshalJSON(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		initial MessageIDs
		want    MessageIDs
		wantErr bool
	}{
		{name: "single string", raw: `"<a@example.com> <b@example.com>"`, want: "<a@example.com> <b@example.com>"},
		{name: "empty string", raw: `""`, initial: "old", want: ""},
		{name: "array of ids", raw: `["<a@example.com>","<b@example.com>"]`, want: "<a@example.com> <b@example.com>"},
		{name: "single element array", raw: `["<only@example.com>"]`, want: "<only@example.com>"},
		{name: "empty array", raw: `[]`, initial: "old", want: ""},
		{name: "json null clears value", raw: `null`, initial: "old", want: ""},
		{name: "number rejected", raw: `123`, wantErr: true},
		{name: "boolean rejected", raw: `true`, wantErr: true},
		{name: "object rejected", raw: `{"id":"a"}`, wantErr: true},
		{name: "mixed array rejected", raw: `["<a@example.com>", 42]`, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.initial
			err := json.Unmarshal([]byte(tc.raw), &m)
			if (err != nil) != tc.wantErr {
				t.Fatalf("Unmarshal(%s) err = %v, wantErr = %v", tc.raw, err, tc.wantErr)
			}
			if !tc.wantErr && m != tc.want {
				t.Fatalf("Unmarshal(%s) = %q, want %q", tc.raw, m, tc.want)
			}
		})
	}

	// SendRequest round-trips array-form references as a space-joined string.
	var req SendRequest
	if err := json.Unmarshal([]byte(`{"account_id":"a1","to":[{"name":"Bob","email":"bob@example.com"}],"subject":"Hi","text":"Body","references":["<1@x>","<2@x>"]}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.References != "<1@x> <2@x>" {
		t.Fatalf("SendRequest.References = %q, want %q", req.References, "<1@x> <2@x>")
	}
	out, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"references":"\u003c1@x\u003e \u003c2@x\u003e"`) {
		t.Fatalf("unexpected marshaled SendRequest: %s", out)
	}
}

func TestWireTypesJSONRoundTrip(t *testing.T) {
	t.Run("MailMessage omits BodyDegraded", func(t *testing.T) {
		msg := MailMessage{
			MailSummary: MailSummary{
				AccountID: "a1",
				Mailbox:   "INBOX",
				UID:       7,
				MessageID: "<m7@example.com>",
				Subject:   "Hello",
				From:      Address{Name: "Alice", Email: "alice@example.com"},
				To:        []Address{{Email: "bob@example.com"}},
				Date:      "2026-12-01T00:00:00Z",
				Seen:      true,
				HasAttach: true,
			},
			Cc:           []Address{{Email: "cc@example.com"}},
			Text:         "plain",
			HTML:         "<p>plain</p>",
			Attachments:  []Attachment{{ID: "1", Filename: "doc.pdf", Mime: "application/pdf", Size: 1024}},
			InReplyTo:    "<m6@example.com>",
			References:   []string{"<m5@example.com>", "<m6@example.com>"},
			OpenURL:      "https://mail.example.com/7",
			BodyDegraded: true,
		}
		raw, err := json.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "BodyDegraded") || strings.Contains(string(raw), "body_degraded") {
			t.Fatalf("BodyDegraded must not marshal: %s", raw)
		}
		var back MailMessage
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		msg.BodyDegraded = false
		if !reflect.DeepEqual(back, msg) {
			t.Fatalf("MailMessage round-trip mismatch:\n got %+v\nwant %+v", back, msg)
		}
	})

	t.Run("ListResult omits UIDNext and optional zeros", func(t *testing.T) {
		lr := ListResult{
			Messages: []MailSummary{{AccountID: "a1", Mailbox: "INBOX", UID: 1}},
			HasMore:  false,
			UIDNext:  999,
		}
		raw, err := json.Marshal(lr)
		if err != nil {
			t.Fatal(err)
		}
		for _, omitted := range []string{"UIDNext", "uid_next", "next_before_uid", "uid_validity", "headers_only"} {
			if strings.Contains(string(raw), omitted) {
				t.Fatalf("ListResult JSON unexpectedly contained %q: %s", omitted, raw)
			}
		}
	})

	t.Run("SetFlagsRequest tri-state bool pointers", func(t *testing.T) {
		f := false
		req := SetFlagsRequest{Mailbox: "INBOX", Seen: &f}
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		want := `{"mailbox":"INBOX","seen":false}`
		if string(raw) != want {
			t.Fatalf("SetFlagsRequest = %s, want %s", raw, want)
		}
		var back SetFlagsRequest
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		if back.Seen == nil || *back.Seen != false || back.Flagged != nil {
			t.Fatalf("unexpected decoded SetFlagsRequest: %+v", back)
		}
	})

	t.Run("runtime and archive wire structs round-trip", func(t *testing.T) {
		snap := AccountSnapshot{
			Config: RuntimeConfig{
				Key:               []byte{1, 2, 3, 4},
				GoogleClientID:    "g-client",
				MicrosoftClientID: "m-client",
				GoogleProxy:       "https://proxy.example.com",
				MicrosoftRedirect: "https://redirect.example.com",
			},
			Rows: []AccountRow{{
				ID:          "acc-1",
				Email:       "user@example.com",
				Data:        json.RawMessage(`{"provider":"imap"}`),
				PasswordEnc: "cipher-pw",
				OAuthEnc:    "cipher-oauth",
			}},
		}
		roundTripJSON(t, snap)

		setting := ClientSetting{Enc: "sealed"}
		raw, err := json.Marshal(setting)
		if err != nil || string(raw) != `{"enc":"sealed"}` {
			t.Fatalf("ClientSetting = %s (%v)", raw, err)
		}
		roundTripJSON(t, ClientSetting{Enc: "sealed", Found: true})

		roundTripJSON(t, HTTPRequest{
			Method:   http.MethodGet,
			URI:      "/api/v1/mail/accounts",
			Language: "en",
			Header:   http.Header{"Accept": []string{"application/json"}},
			Body:     []byte("hello"),
		})
		roundTripJSON(t, HTTPResponse{
			Code:   http.StatusOK,
			Header: http.Header{"Content-Type": []string{"application/json"}},
			Body:   []byte(`{"ok":true}`),
		})
		roundTripJSON(t, MessageRef{
			Account:    "acc-1",
			Mailbox:    "INBOX",
			UID:        12,
			UIDs:       []uint32{12, 13},
			Attachment: "part-1",
			Max:        1024,
		})
		roundTripJSON(t, File{
			Metadata: Attachment{ID: "p1", Filename: "a.txt", Mime: "text/plain", Size: 5},
			Data:     []byte("hello"),
		})
		roundTripJSON(t, Body{
			Message:  &MailMessage{MailSummary: MailSummary{AccountID: "acc-1", UID: 5}},
			Degraded: true,
		})
		roundTripJSON(t, Call{
			ConnectorCallParams: wire.ConnectorCallParams{Name: ToolSearch},
			Language:            "en",
		})
		roundTripJSON(t, Approval{
			Action:  wire.ConnectorAction{Name: ToolSend},
			Summary: "Send mail",
		})
		roundTripJSON(t, Apply{
			ConnectorDoParams: wire.ConnectorDoParams{Name: ToolMove},
			Token:             "tok-1",
			FilesApproved:     true,
			Language:          "en",
		})
		roundTripJSON(t, Result{
			ConnectorCallResult: wire.ConnectorCallResult{Text: "done"},
			Failed:              true,
		})
		roundTripJSON(t, JSONResult{Data: []byte(`{"a":1}`), Available: true})
		roundTripJSON(t, Changes{
			Accounts: []MailAccountID{"acc-1"},
			Notes:    []SyncNote{{Stage: "archive_account", Account: "acc-1", Code: "ok"}},
			Failure:  "",
		})
		roundTripJSON(t, ArchiveMessage{
			Summary: MailSummary{AccountID: "acc-1", Mailbox: "INBOX", UID: 9},
			Receipt: "id:<m9@example.com>",
		})
		page := ArchivePage{
			Messages: []ArchiveMessage{{Summary: MailSummary{UID: 1}, Receipt: "id:1"}},
			More:     true,
			FirstErr: ErrTimedOut,
			GapErr:   ErrLoginRefused,
		}
		if len(page.Messages) != 1 || !page.More || page.FirstErr != ErrTimedOut || page.GapErr != ErrLoginRefused {
			t.Fatalf("unexpected ArchivePage: %+v", page)
		}
	})
}

func roundTripJSON[T any](t *testing.T, v T) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("Marshal(%T): %v", v, err)
	}
	var back T
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("Unmarshal(%T): %v", v, err)
	}
	if !reflect.DeepEqual(back, v) {
		t.Fatalf("round-trip %T mismatch:\n got %+v\nwant %+v", v, back, v)
	}
}
