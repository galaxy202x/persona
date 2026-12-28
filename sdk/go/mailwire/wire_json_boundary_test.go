package mailwire

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func assertUnknownFieldsIgnored[T any](t *testing.T) {
	t.Helper()
	for _, raw := range []string{
		`{}`,
		`null`,
		`{"future_field":{"nested":[1,2,3]},"another_field":null,"Path":"/etc/passwd"}`,
	} {
		var v T
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatalf("Unmarshal(%s) into %T: %v", raw, v, err)
		}
		var zero T
		if !reflect.DeepEqual(v, zero) {
			t.Fatalf("Unmarshal(%s) into %T produced non-zero %+v", raw, v, v)
		}
		out, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("Marshal(%T): %v", v, err)
		}
		for _, unknown := range []string{"future_field", "another_field", "Path"} {
			if strings.Contains(string(out), unknown) {
				t.Fatalf("Marshal(%T) retained unknown field %q: %s", v, unknown, out)
			}
		}
	}
}

// TestWireJSONUnknownAndMissingFields proves every wire DTO tolerates missing
// and unknown JSON fields without inventing values or leaking unknown keys.
func TestWireJSONUnknownAndMissingFields(t *testing.T) {
	cases := []struct {
		name  string
		check func(*testing.T)
	}{
		{"Address", func(t *testing.T) { assertUnknownFieldsIgnored[Address](t) }},
		{"MailAccount", func(t *testing.T) { assertUnknownFieldsIgnored[MailAccount](t) }},
		{"OAuthCreds", func(t *testing.T) { assertUnknownFieldsIgnored[OAuthCreds](t) }},
		{"AddAccountRequest", func(t *testing.T) { assertUnknownFieldsIgnored[AddAccountRequest](t) }},
		{"Mailbox", func(t *testing.T) { assertUnknownFieldsIgnored[Mailbox](t) }},
		{"MailSummary", func(t *testing.T) { assertUnknownFieldsIgnored[MailSummary](t) }},
		{"Attachment", func(t *testing.T) { assertUnknownFieldsIgnored[Attachment](t) }},
		{"MailMessage", func(t *testing.T) { assertUnknownFieldsIgnored[MailMessage](t) }},
		{"ListResult", func(t *testing.T) { assertUnknownFieldsIgnored[ListResult](t) }},
		{"SetFlagsRequest", func(t *testing.T) { assertUnknownFieldsIgnored[SetFlagsRequest](t) }},
		{"MoveRequest", func(t *testing.T) { assertUnknownFieldsIgnored[MoveRequest](t) }},
		{"MoveResult", func(t *testing.T) { assertUnknownFieldsIgnored[MoveResult](t) }},
		{"BatchMoveRequest", func(t *testing.T) { assertUnknownFieldsIgnored[BatchMoveRequest](t) }},
		{"BatchMoveItem", func(t *testing.T) { assertUnknownFieldsIgnored[BatchMoveItem](t) }},
		{"BatchMoveResult", func(t *testing.T) { assertUnknownFieldsIgnored[BatchMoveResult](t) }},
		{"SendRequest", func(t *testing.T) { assertUnknownFieldsIgnored[SendRequest](t) }},
		{"ClientSetting", func(t *testing.T) { assertUnknownFieldsIgnored[ClientSetting](t) }},
		{"HTTPRequest", func(t *testing.T) { assertUnknownFieldsIgnored[HTTPRequest](t) }},
		{"HTTPResponse", func(t *testing.T) { assertUnknownFieldsIgnored[HTTPResponse](t) }},
		{"MessageRef", func(t *testing.T) { assertUnknownFieldsIgnored[MessageRef](t) }},
		{"File", func(t *testing.T) { assertUnknownFieldsIgnored[File](t) }},
		{"Body", func(t *testing.T) { assertUnknownFieldsIgnored[Body](t) }},
		{"Call", func(t *testing.T) { assertUnknownFieldsIgnored[Call](t) }},
		{"Approval", func(t *testing.T) { assertUnknownFieldsIgnored[Approval](t) }},
		{"Apply", func(t *testing.T) { assertUnknownFieldsIgnored[Apply](t) }},
		{"Result", func(t *testing.T) { assertUnknownFieldsIgnored[Result](t) }},
		{"JSONResult", func(t *testing.T) { assertUnknownFieldsIgnored[JSONResult](t) }},
		{"SyncNote", func(t *testing.T) { assertUnknownFieldsIgnored[SyncNote](t) }},
		{"Changes", func(t *testing.T) { assertUnknownFieldsIgnored[Changes](t) }},
		{"ArchiveMessage", func(t *testing.T) { assertUnknownFieldsIgnored[ArchiveMessage](t) }},
		{"AccountRow", func(t *testing.T) { assertUnknownFieldsIgnored[AccountRow](t) }},
		{"RuntimeConfig", func(t *testing.T) { assertUnknownFieldsIgnored[RuntimeConfig](t) }},
		{"AccountSnapshot", func(t *testing.T) { assertUnknownFieldsIgnored[AccountSnapshot](t) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { tc.check(t) })
	}

	// Partial documents fill only the fields that were present.
	var summary MailSummary
	if err := json.Unmarshal([]byte(`{"subject":"Only subject","uid":7}`), &summary); err != nil {
		t.Fatal(err)
	}
	if summary.Subject != "Only subject" || summary.UID != 7 || summary.AccountID != "" || summary.From != (Address{}) || summary.To != nil {
		t.Fatalf("partial MailSummary decoded unexpectedly: %+v", summary)
	}
	var msg MailMessage
	if err := json.Unmarshal([]byte(`{"subject":"Hi","text":"Body","BodyDegraded":true,"body_degraded":true}`), &msg); err != nil {
		t.Fatal(err)
	}
	if msg.Subject != "Hi" || msg.Text != "Body" || msg.BodyDegraded {
		t.Fatalf("partial MailMessage decoded unexpectedly: %+v", msg)
	}
	out, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "BodyDegraded") || strings.Contains(string(out), "body_degraded") {
		t.Fatalf("inbound BodyDegraded leaked into JSON: %s", out)
	}
	var list ListResult
	if err := json.Unmarshal([]byte(`{"has_more":true,"uid_validity":42}`), &list); err != nil {
		t.Fatal(err)
	}
	if !list.HasMore || list.UIDValidity != 42 || list.Messages != nil || list.HeadersOnly || list.UIDNext != 0 {
		t.Fatalf("partial ListResult decoded unexpectedly: %+v", list)
	}
	var batch BatchMoveRequest
	if err := json.Unmarshal([]byte(`{"mailbox":"INBOX","uid_validity":9,"uids":[3,4],"to":"Archive"}`), &batch); err != nil {
		t.Fatal(err)
	}
	if batch.Mailbox != "INBOX" || batch.UIDValidity != 9 || batch.To != "Archive" || len(batch.UIDs) != 2 || batch.UIDs[0] != 3 || batch.UIDs[1] != 4 {
		t.Fatalf("embedded MoveRequest did not decode: %+v", batch)
	}
}

// TestWireJSONMalformedInputsRejected checks truncated, mistyped, overflowing
// and otherwise malformed JSON across the wire structs.
func TestWireJSONMalformedInputsRejected(t *testing.T) {
	cases := []struct {
		name   string
		raw    string
		target any
	}{
		{"MailSummary uid string", `{"uid":"x"}`, &MailSummary{}},
		{"MailSummary uid negative", `{"uid":-1}`, &MailSummary{}},
		{"MailSummary uid overflow", `{"uid":4294967296}`, &MailSummary{}},
		{"MailSummary seen number", `{"seen":1}`, &MailSummary{}},
		{"MailSummary to string", `{"to":"not-array"}`, &MailSummary{}},
		{"MailSummary from array", `{"from":[]}`, &MailSummary{}},
		{"MailSummary to nested bad email", `{"to":[{"email":1}]}`, &MailSummary{}},
		{"MailMessage cc object", `{"cc":{}}`, &MailMessage{}},
		{"MailMessage attachments string", `{"attachments":"x"}`, &MailMessage{}},
		{"MailMessage references string", `{"references":"x"}`, &MailMessage{}},
		{"MailMessage truncated", `{"to":[{"email":"a@example.com"}`, &MailMessage{}},
		{"Attachment size float", `{"size":1.5}`, &Attachment{}},
		{"Attachment size string", `{"size":"big"}`, &Attachment{}},
		{"MailAccount port float", `{"imap_port":993.5}`, &MailAccount{}},
		{"MailAccount id array", `{"id":["a"]}`, &MailAccount{}},
		{"ListResult messages object", `{"messages":{}}`, &ListResult{}},
		{"ListResult has_more number", `{"has_more":1}`, &ListResult{}},
		{"ListResult truncated", `{"messages":[`, &ListResult{}},
		{"SetFlagsRequest seen string", `{"seen":"yes"}`, &SetFlagsRequest{}},
		{"SetFlagsRequest flagged number", `{"flagged":0}`, &SetFlagsRequest{}},
		{"SendRequest to string", `{"to":"a@example.com"}`, &SendRequest{}},
		{"SendRequest references numbers", `{"references":[1]}`, &SendRequest{}},
		{"SendRequest references nested array", `{"references":[["a"]]}`, &SendRequest{}},
		{"BatchMoveRequest uids string", `{"uids":"1,2"}`, &BatchMoveRequest{}},
		{"BatchMoveRequest uids negative", `{"uids":[1,-1]}`, &BatchMoveRequest{}},
		{"BatchMoveRequest uids overflow", `{"uids":[1,4294967296]}`, &BatchMoveRequest{}},
		{"BatchMoveRequest uids mixed", `{"uids":[1,"2"]}`, &BatchMoveRequest{}},
		{"BatchMoveRequest uid_validity negative", `{"uid_validity":-1}`, &BatchMoveRequest{}},
		{"BatchMoveRequest truncated", `{"uids":[1,`, &BatchMoveRequest{}},
		{"BatchMoveItem status number", `{"status":1}`, &BatchMoveItem{}},
		{"ClientSetting found number", `{"found":1}`, &ClientSetting{}},
		{"ClientSetting enc array", `{"enc":[]}`, &ClientSetting{}},
		{"HTTPRequest header string", `{"Header":"bad"}`, &HTTPRequest{}},
		{"HTTPRequest body bad base64", `{"Body":"@@@"}`, &HTTPRequest{}},
		{"HTTPRequest method number", `{"Method":5}`, &HTTPRequest{}},
		{"HTTPResponse body bad base64", `{"Body":"@@@"}`, &HTTPResponse{}},
		{"HTTPResponse code string", `{"Code":"ok"}`, &HTTPResponse{}},
		{"Approval action string", `{"action":"send"}`, &Approval{}},
		{"Call name number", `{"Name":5}`, &Call{}},
		{"Call categories string", `{"Categories":"x"}`, &Call{}},
		{"Apply request_id number", `{"request_id":5}`, &Apply{}},
		{"Result text number", `{"text":5}`, &Result{}},
		{"JSONResult data bad base64", `{"Data":"@@@"}`, &JSONResult{}},
		{"File data bad base64", `{"Data":"@@@"}`, &File{}},
		{"SyncNote stage number", `{"Stage":5}`, &SyncNote{}},
		{"Changes accounts string", `{"accounts":"x"}`, &Changes{}},
		{"Changes more string", `{"more":"yes"}`, &Changes{}},
		{"AccountRow id number", `{"ID":5}`, &AccountRow{}},
		{"trailing garbage", `{"subject":"x"} trailing`, &MailSummary{}},
		{"MessageIDs number", `123`, new(MessageIDs)},
		{"MessageIDs boolean", `true`, new(MessageIDs)},
		{"MessageIDs object", `{"id":"a"}`, new(MessageIDs)},
		{"MessageIDs mixed array", `["a",42]`, new(MessageIDs)},
		{"MessageIDs nested array", `[["a"]]`, new(MessageIDs)},
		{"MessageIDs object array", `[{}]`, new(MessageIDs)},
		{"MessageIDs unterminated", `"unterminated`, new(MessageIDs)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := json.Unmarshal([]byte(tc.raw), tc.target); err == nil {
				t.Fatalf("Unmarshal(%s) accepted, want error", tc.raw)
			}
		})
	}
}

// TestWireJSONBoundaryValues pins numeric limits, omitempty rules and embedded
// struct flattening at the JSON boundary.
func TestWireJSONBoundaryValues(t *testing.T) {
	t.Run("uint32 limits", func(t *testing.T) {
		var s MailSummary
		if err := json.Unmarshal([]byte(`{"uid":4294967295}`), &s); err != nil {
			t.Fatal(err)
		}
		if s.UID != math.MaxUint32 {
			t.Fatalf("uid = %d, want %d", s.UID, uint32(math.MaxUint32))
		}
		raw, err := json.Marshal(s)
		if err != nil || !strings.Contains(string(raw), `"uid":4294967295`) {
			t.Fatalf("max uint32 did not marshal: %s (%v)", raw, err)
		}
		roundTripJSON(t, MailSummary{AccountID: "a", UID: math.MaxUint32, To: []Address{{Email: "x@example.com"}}})
		roundTripJSON(t, MoveResult{Mailbox: "Archive", UID: math.MaxUint32, UIDValidity: math.MaxUint32})
		roundTripJSON(t, BatchMoveItem{UID: math.MaxUint32, Status: BatchMoveMoved, DestUID: math.MaxUint32, DestUIDValidity: math.MaxUint32})
		roundTripJSON(t, ListResult{UIDValidity: math.MaxUint32, NextBeforeUID: math.MaxUint32, HasMore: true})
	})

	t.Run("int64 limits", func(t *testing.T) {
		roundTripJSON(t, Attachment{ID: "1", Filename: "f", Mime: "application/octet-stream", Size: math.MaxInt64})
		roundTripJSON(t, Attachment{ID: "1", Size: 0})
		roundTripJSON(t, Attachment{ID: "1", Size: -1})
	})

	t.Run("embedded move request flattening", func(t *testing.T) {
		req := BatchMoveRequest{
			MoveRequest: MoveRequest{Mailbox: "INBOX", UIDValidity: 7, To: "Archive", ToMailbox: "Old"},
			UIDs:        []uint32{1, 2, 3},
		}
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{`"mailbox":"INBOX"`, `"uid_validity":7`, `"to":"Archive"`, `"to_mailbox":"Old"`, `"uids":[1,2,3]`} {
			if !strings.Contains(string(raw), key) {
				t.Fatalf("BatchMoveRequest JSON missing %s: %s", key, raw)
			}
		}
		roundTripJSON(t, req)
		minimal, err := json.Marshal(BatchMoveRequest{MoveRequest: MoveRequest{Mailbox: "INBOX"}})
		if err != nil {
			t.Fatal(err)
		}
		for _, omitted := range []string{`"to"`, `"to_mailbox"`} {
			if strings.Contains(string(minimal), omitted) {
				t.Fatalf("minimal BatchMoveRequest JSON unexpectedly contains %s: %s", omitted, minimal)
			}
		}
	})

	t.Run("list result optional fields", func(t *testing.T) {
		lr := ListResult{
			Messages:      []MailSummary{{AccountID: "a", UID: 1}},
			HasMore:       true,
			NextBeforeUID: 9,
			UIDValidity:   11,
			UIDNext:       99,
			HeadersOnly:   true,
		}
		raw, err := json.Marshal(lr)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{`"next_before_uid":9`, `"uid_validity":11`, `"headers_only":true`} {
			if !strings.Contains(string(raw), key) {
				t.Fatalf("ListResult JSON missing %s: %s", key, raw)
			}
		}
		if strings.Contains(string(raw), "uid_next") || strings.Contains(string(raw), "UIDNext") {
			t.Fatalf("ListResult leaked UIDNext: %s", raw)
		}
		lr.UIDNext = 0
		roundTripJSON(t, lr)
	})

	t.Run("send request slices and omitempty", func(t *testing.T) {
		full := SendRequest{
			AccountID:  "acc-1",
			To:         []Address{{Name: "To", Email: "to@example.com"}},
			Cc:         []Address{{Email: "cc@example.com"}},
			Bcc:        []Address{{Email: "bcc@example.com"}},
			Subject:    "Hi",
			Text:       "Body",
			HTML:       "<p>Body</p>",
			InReplyTo:  "<m1@example.com>",
			References: "<m0@example.com> <m1@example.com>",
		}
		raw, err := json.Marshal(full)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{`"cc":`, `"bcc":`, `"html":`, `"in_reply_to":`, `"references":`} {
			if !strings.Contains(string(raw), key) {
				t.Fatalf("full SendRequest JSON missing %s: %s", key, raw)
			}
		}
		roundTripJSON(t, full)

		emptyTo := SendRequest{AccountID: "acc-1", To: []Address{}, Subject: "Hi", Text: "Body"}
		raw, err = json.Marshal(emptyTo)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"to":[]`) {
			t.Fatalf("empty To slice did not marshal as []: %s", raw)
		}
		roundTripJSON(t, emptyTo)

		noTo := SendRequest{AccountID: "acc-1", Subject: "Hi", Text: "Body"}
		raw, err = json.Marshal(noTo)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"to":null`) {
			t.Fatalf("nil To slice did not marshal as null: %s", raw)
		}
		for _, omitted := range []string{`"cc"`, `"bcc"`, `"html"`, `"in_reply_to"`, `"references"`} {
			if strings.Contains(string(raw), omitted) {
				t.Fatalf("minimal SendRequest JSON unexpectedly contains %s: %s", omitted, raw)
			}
		}
	})

	t.Run("mail account omitempty and oauth", func(t *testing.T) {
		raw, err := json.Marshal(MailAccount{ID: "acc-1"})
		if err != nil {
			t.Fatal(err)
		}
		for _, omitted := range []string{"imap_security", "web_url"} {
			if strings.Contains(string(raw), omitted) {
				t.Fatalf("minimal MailAccount JSON unexpectedly contains %s: %s", omitted, raw)
			}
		}
		acc := MailAccount{
			ID:           "acc-1",
			IMAPSecurity: "starttls",
			WebURL:       "https://mail.example.com",
			OAuth:        &OAuthCreds{Provider: "microsoft", ClientID: "cid", RefreshToken: "rt"},
		}
		raw, err = json.Marshal(acc)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{`"imap_security":"starttls"`, `"web_url":"https://mail.example.com"`} {
			if !strings.Contains(string(raw), key) {
				t.Fatalf("MailAccount JSON missing %s: %s", key, raw)
			}
		}
		roundTripJSON(t, OAuthCreds{Provider: "microsoft", ClientID: "cid", RefreshToken: "rt"})
		roundTripJSON(t, OAuthCreds{ClientID: "cid", RefreshToken: "rt"})
		raw, err = json.Marshal(OAuthCreds{ClientID: "cid", RefreshToken: "rt"})
		if err != nil || strings.Contains(string(raw), `"provider"`) {
			t.Fatalf("empty OAuth provider did not omit: %s (%v)", raw, err)
		}
	})

	t.Run("set flags both pointers", func(t *testing.T) {
		yes, no := true, false
		for _, tc := range []SetFlagsRequest{
			{Mailbox: "INBOX", Seen: &yes, Flagged: &no},
			{Mailbox: "INBOX", Seen: &no, Flagged: &yes},
			{Mailbox: "INBOX"},
		} {
			roundTripJSON(t, tc)
		}
		raw, err := json.Marshal(SetFlagsRequest{Mailbox: "INBOX", Seen: &no, Flagged: &yes})
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != `{"mailbox":"INBOX","seen":false,"flagged":true}` {
			t.Fatalf("SetFlagsRequest = %s", raw)
		}
	})

	t.Run("mail message open url and nil slices", func(t *testing.T) {
		msg := MailMessage{
			MailSummary: MailSummary{AccountID: "a", UID: 1, Subject: "Hi", To: nil},
			Cc:          []Address{},
			Attachments: []Attachment{},
			References:  []string{},
			OpenURL:     "https://mail.example.com/1",
		}
		roundTripJSON(t, msg)
		raw, err := json.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{`"open_url":"https://mail.example.com/1"`, `"cc":[]`, `"attachments":[]`, `"references":[]`} {
			if !strings.Contains(string(raw), key) {
				t.Fatalf("MailMessage JSON missing %s: %s", key, raw)
			}
		}
		minimal, err := json.Marshal(MailMessage{MailSummary: MailSummary{UID: 1}})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(minimal), "open_url") {
			t.Fatalf("empty OpenURL was not omitted: %s", minimal)
		}
	})

	t.Run("batch move result counts and statuses", func(t *testing.T) {
		statuses := []BatchMoveStatus{BatchMoveMoved, BatchMoveMissing, BatchMoveFailed, BatchMovePartial, BatchMoveUnknown, BatchMoveSkipped}
		items := make([]BatchMoveItem, 0, len(statuses))
		for i, st := range statuses {
			items = append(items, BatchMoveItem{
				UID:             uint32(i + 1),
				Status:          st,
				DestUID:         uint32(100 + i),
				DestUIDValidity: 5,
				Code:            "code",
				Message:         "message",
			})
		}
		res := BatchMoveResult{
			Mailbox: "Archive",
			Total:   len(items),
			Moved:   1, Missing: 1, Failed: 1, Partial: 1, Unknown: 1, Skipped: 1,
			Results: items,
		}
		roundTripJSON(t, res)
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{`"dest_uid":100`, `"dest_uid_validity":5`, `"code":"code"`, `"error":"message"`} {
			if !strings.Contains(string(raw), key) {
				t.Fatalf("BatchMoveResult JSON missing %s: %s", key, raw)
			}
		}
		empty := BatchMoveResult{Mailbox: "Archive", Results: []BatchMoveItem{}}
		raw, err = json.Marshal(empty)
		if err != nil || !strings.Contains(string(raw), `"results":[]`) {
			t.Fatalf("empty Results did not marshal as []: %s (%v)", raw, err)
		}
		roundTripJSON(t, empty)
		nilResults := BatchMoveResult{Mailbox: "Archive"}
		raw, err = json.Marshal(nilResults)
		if err != nil || !strings.Contains(string(raw), `"results":null`) {
			t.Fatalf("nil Results did not marshal as null: %s (%v)", raw, err)
		}
		roundTripJSON(t, nilResults)
		raw, err = json.Marshal(BatchMoveItem{UID: 1, Status: BatchMoveMoved})
		if err != nil {
			t.Fatal(err)
		}
		for _, omitted := range []string{"dest_uid", "dest_uid_validity", "code", "error"} {
			if strings.Contains(string(raw), omitted) {
				t.Fatalf("minimal BatchMoveItem unexpectedly contains %s: %s", omitted, raw)
			}
		}
	})
}

// TestMoveOutcomeMarshalBoundaries covers escaping, zero values, typed nils,
// large batches and deterministic error messages for MoveOutcome.
func TestMoveOutcomeMarshalBoundaries(t *testing.T) {
	t.Run("unicode and control mailbox escapes", func(t *testing.T) {
		mailbox := "Archive \"quoted\"\nline\t\u4e2d\u6587\u202e"
		raw, err := json.Marshal(MoveOutcome{Single: &MoveResult{Mailbox: mailbox, UID: 1, UIDValidity: 2}})
		if err != nil {
			t.Fatal(err)
		}
		var back MoveResult
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		if back.Mailbox != mailbox || back.UID != 1 || back.UIDValidity != 2 {
			t.Fatalf("escaped mailbox changed: got %+v", back)
		}
		if strings.ContainsAny(string(raw), "\n\t") {
			t.Fatalf("raw control characters leaked into JSON: %q", raw)
		}
	})

	t.Run("zero single and typed nil batch", func(t *testing.T) {
		raw, err := json.Marshal(MoveOutcome{Single: &MoveResult{}})
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != `{"mailbox":""}` {
			t.Fatalf("zero MoveResult = %s", raw)
		}
		var nilBatch *BatchMoveResult
		raw, err = json.Marshal(MoveOutcome{Single: &MoveResult{Mailbox: "Archive"}, Batch: nilBatch})
		if err != nil {
			t.Fatalf("typed nil batch should select single branch: %v", err)
		}
		if !strings.Contains(string(raw), `"mailbox":"Archive"`) {
			t.Fatalf("unexpected single output: %s", raw)
		}
		var nilSingle *MoveResult
		if _, err := json.Marshal(MoveOutcome{Single: nilSingle, Batch: nilBatch}); err == nil {
			t.Fatal("both typed nil pointers accepted")
		}
	})

	t.Run("large batch round trip", func(t *testing.T) {
		items := make([]BatchMoveItem, MaxBatchMove)
		for i := range items {
			items[i] = BatchMoveItem{UID: uint32(i + 1), Status: BatchMoveMoved, DestUID: uint32(i + 1000)}
		}
		outcome := MoveOutcome{Batch: &BatchMoveResult{
			Mailbox: "Archive",
			Total:   len(items),
			Moved:   len(items),
			Results: items,
		}}
		raw, err := json.Marshal(outcome)
		if err != nil {
			t.Fatal(err)
		}
		var back BatchMoveResult
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		if back.Total != MaxBatchMove || back.Moved != MaxBatchMove || len(back.Results) != MaxBatchMove {
			t.Fatalf("large batch changed: total=%d moved=%d results=%d", back.Total, back.Moved, len(back.Results))
		}
		if back.Results[0].UID != 1 || back.Results[MaxBatchMove-1].UID != MaxBatchMove {
			t.Fatalf("large batch ordering changed")
		}
	})

	t.Run("errors are deterministic and exact", func(t *testing.T) {
		const wantErr = "mailwire: move outcome must hold exactly one result"
		checkErr := func(label string, err error) {
			t.Helper()
			if err == nil {
				t.Fatalf("%s: expected an error", label)
			}
			var me *json.MarshalerError
			if !errors.As(err, &me) {
				t.Fatalf("%s: error %v is not a json.MarshalerError", label, err)
			}
			if me.Err == nil || me.Err.Error() != wantErr {
				t.Fatalf("%s: inner error = %v, want %q", label, me.Err, wantErr)
			}
			if err.Error() != "json: error calling MarshalJSON for type *mailwire.MoveOutcome: "+wantErr {
				t.Fatalf("%s: error text = %q", label, err.Error())
			}
		}
		_, err1 := json.Marshal(MoveOutcome{})
		_, err2 := json.Marshal(MoveOutcome{})
		checkErr("empty outcome", err1)
		checkErr("empty outcome repeat", err2)
		_, err3 := json.Marshal(MoveOutcome{Single: &MoveResult{}, Batch: &BatchMoveResult{}})
		_, err4 := json.Marshal(MoveOutcome{Single: &MoveResult{}, Batch: &BatchMoveResult{}})
		checkErr("both-set outcome", err3)
		checkErr("both-set outcome repeat", err4)
	})
}

// TestMessageIDsBoundaryAndAtomicity covers join semantics, whitespace and
// control preservation, large arrays and receiver atomicity on decode errors.
func TestMessageIDsBoundaryAndAtomicity(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		want    MessageIDs
		wantErr bool
	}{
		{"array with empty elements", `["a","","b"]`, "a  b", false},
		{"single empty element", `[""]`, "", false},
		{"string preserves surrounding whitespace", `"  <a@example.com>  "`, "  <a@example.com>  ", false},
		{"string preserves tabs and newlines", `"<a@x>\t<b@x>\n"`, "<a@x>\t<b@x>\n", false},
		{"nul and unicode", `"\u0000\u4e2d\u6587"`, "\x00\u4e2d\u6587", false},
		{"empty string", `""`, "", false},
		{"null clears", `null`, "", false},
		{"empty array clears", `[]`, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := MessageIDs("old")
			if err := json.Unmarshal([]byte(tc.raw), &m); (err != nil) != tc.wantErr {
				t.Fatalf("Unmarshal(%s) err = %v, wantErr = %v", tc.raw, err, tc.wantErr)
			}
			if m != tc.want {
				t.Fatalf("Unmarshal(%s) = %q, want %q", tc.raw, m, tc.want)
			}
			// Marshal then unmarshal is stable for every decoded value.
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			var back MessageIDs
			if err := json.Unmarshal(raw, &back); err != nil {
				t.Fatal(err)
			}
			if back != m {
				t.Fatalf("round trip changed %q to %q", m, back)
			}
		})
	}

	// A failed decode must leave the receiver untouched.
	for _, raw := range []string{`123`, `true`, `{}`, `["a",42]`, `[["a"]]`, `"unterminated`} {
		m := MessageIDs("old-value")
		if err := json.Unmarshal([]byte(raw), &m); err == nil {
			t.Fatalf("Unmarshal(%s) accepted, want error", raw)
		}
		if m != "old-value" {
			t.Fatalf("failed Unmarshal(%s) mutated receiver to %q", raw, m)
		}
	}

	// Large arrays join with single spaces and round-trip as one string.
	ids := make([]string, 1000)
	for i := range ids {
		ids[i] = "<id-" + strings.Repeat("x", i%5) + "@example.com>"
	}
	payload, err := json.Marshal(ids)
	if err != nil {
		t.Fatal(err)
	}
	var m MessageIDs
	if err := json.Unmarshal(payload, &m); err != nil {
		t.Fatal(err)
	}
	if string(m) != strings.Join(ids, " ") {
		t.Fatalf("large array join mismatch: got %d bytes", len(m))
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var back MessageIDs
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back != m {
		t.Fatalf("large MessageIDs round trip changed")
	}
}

// TestRuntimeWireShapes pins the JSON shapes of the process-pipe runtime
// structs, including omitted flags, nil headers and embedded wire fields.
func TestRuntimeWireShapes(t *testing.T) {
	t.Run("omitempty flags", func(t *testing.T) {
		raw, err := json.Marshal(ClientSetting{Enc: "sealed"})
		if err != nil || string(raw) != `{"enc":"sealed"}` {
			t.Fatalf("ClientSetting = %s (%v)", raw, err)
		}
		raw, err = json.Marshal(ClientSetting{Enc: "sealed", Found: true})
		if err != nil || string(raw) != `{"enc":"sealed","found":true}` {
			t.Fatalf("ClientSetting found = %s (%v)", raw, err)
		}

		raw, err = json.Marshal(Approval{Action: wire.ConnectorAction{Name: ToolSend}, Summary: "Send mail"})
		if err != nil {
			t.Fatal(err)
		}
		for _, omitted := range []string{`"files"`, `"token"`} {
			if strings.Contains(string(raw), omitted) {
				t.Fatalf("Approval unexpectedly contains %s: %s", omitted, raw)
			}
		}
		roundTripJSON(t, Approval{
			Action:  wire.ConnectorAction{Name: ToolSend, Visible: "Send", Format: "markdown"},
			Summary: "Send mail",
			Files:   "a.txt",
			Token:   "tok-1",
		})

		raw, err = json.Marshal(Result{ConnectorCallResult: wire.ConnectorCallResult{Text: "done"}})
		if err != nil || strings.Contains(string(raw), `"failed"`) {
			t.Fatalf("Result without failure leaked failed: %s (%v)", raw, err)
		}
		roundTripJSON(t, Result{ConnectorCallResult: wire.ConnectorCallResult{Text: "done"}, Failed: true})
	})

	t.Run("http request and response nil and multi headers", func(t *testing.T) {
		roundTripJSON(t, HTTPRequest{Method: http.MethodGet})
		roundTripJSON(t, HTTPResponse{Code: http.StatusNoContent})
		req := HTTPRequest{
			Method:   http.MethodPost,
			URI:      "/api/v1/mail/accounts",
			Language: "ja",
			Header: http.Header{
				"Accept":   []string{"application/json", "text/plain"},
				"X-Custom": []string{"a", "b"},
			},
			Body: []byte("hello"),
		}
		roundTripJSON(t, req)
		resp := HTTPResponse{
			Code: http.StatusPartialContent,
			Header: http.Header{
				"Content-Range": []string{"bytes 0-4/10"},
				"Set-Cookie":    []string{"a=1", "b=2"},
			},
			Body: []byte{0, 1, 2, 255},
		}
		roundTripJSON(t, resp)
	})

	t.Run("runtime config and account snapshot", func(t *testing.T) {
		snap := AccountSnapshot{
			Config: RuntimeConfig{
				Key:               []byte{0, 1, 2, 253, 254, 255},
				GoogleClientID:    "g-client",
				MicrosoftClientID: "m-client",
				GoogleProxy:       "https://proxy.example.com",
				MicrosoftRedirect: "https://redirect.example.com",
			},
			Rows: []AccountRow{{
				ID:          "acc-1",
				Email:       "user@example.com",
				Data:        json.RawMessage(`{"provider":"imap","nested":{"a":[1,2]}}`),
				PasswordEnc: "cipher-pw",
				OAuthEnc:    "cipher-oauth",
			}},
		}
		roundTripJSON(t, snap)
	})

	t.Run("embedded connector structs and misc wire values", func(t *testing.T) {
		roundTripJSON(t, Call{
			ConnectorCallParams: wire.ConnectorCallParams{
				Contribution: "mail",
				Name:         ToolSearch,
				Args:         json.RawMessage(`{"query":"x"}`),
				Categories:   []string{"general"},
			},
			Language: "en",
		})
		roundTripJSON(t, Apply{
			ConnectorDoParams: wire.ConnectorDoParams{
				Contribution: "mail",
				Name:         ToolMove,
				Args:         json.RawMessage(`{"uid":1}`),
				RequestID:    "req-1",
			},
			Token:         "tok-1",
			FilesApproved: true,
			Language:      "en",
		})
		roundTripJSON(t, Changes{
			ConnectorChangesResult: wire.ConnectorChangesResult{Next: "cursor-2", More: true},
			Accounts:               []MailAccountID{"acc-1", "acc-2"},
			Notes:                  []SyncNote{{Stage: "archive", Account: "acc-1", Code: "ok"}},
			Failure:                "partial",
		})
		roundTripJSON(t, JSONResult{Data: []byte(`{"a":1}`), Available: true})
		roundTripJSON(t, JSONResult{})
		roundTripJSON(t, File{Metadata: Attachment{ID: "p1", Filename: "a.txt", Mime: "text/plain", Size: 0}})
		roundTripJSON(t, Body{Message: &MailMessage{MailSummary: MailSummary{AccountID: "a", UID: 1}}, Degraded: true})
		roundTripJSON(t, Body{})
		roundTripJSON(t, MessageRef{Account: "acc-1", Mailbox: "INBOX", UID: 0, UIDs: []uint32{}, Attachment: "p1", Max: 0})
		roundTripJSON(t, MessageRef{Account: "acc-1", UID: math.MaxUint32, Max: math.MaxInt64})
		roundTripJSON(t, ArchiveMessage{Summary: MailSummary{AccountID: "acc-1", UID: 9}, Receipt: "id:<m9@example.com>"})
		roundTripJSON(t, SyncNote{Stage: "poll", Account: "acc-1", Code: "ok"})
	})
}
