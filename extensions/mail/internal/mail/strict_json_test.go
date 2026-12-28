package mail

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

type stubBox struct{}

func (stubBox) Seal(s string) (string, error) { return s, nil }
func (stubBox) Open(s string) (string, error) { return s, nil }

func TestDecodeStrictJSONTable(t *testing.T) {
	type inner struct {
		Email string `json:"email"`
		Name  string `json:"name,omitempty"`
	}
	type sample struct {
		ID     string          `json:"id"`
		UID    uint32          `json:"uid"`
		Seen   *bool           `json:"seen,omitempty"`
		Items  []inner         `json:"items,omitempty"`
		Nested *inner          `json:"nested,omitempty"`
		Raw    json.RawMessage `json:"raw,omitempty"`
	}

	cases := []struct {
		name            string
		raw             string
		disallowUnknown bool
		foldKeys        bool
		wantErr         bool
		errContains     string
		check           func(*testing.T, sample)
	}{
		{
			name:            "valid nested object array and raw message with whitespace",
			raw:             " \t\n{\"id\":\"a\",\"uid\":42,\"seen\":null,\"items\":[{\"email\":\"x@example.com\",\"name\":\"X\"},{\"email\":\"y@example.com\"}],\"nested\":{\"email\":\"z@example.com\"},\"raw\":{\"k\":[1,2]}}\r\n ",
			disallowUnknown: true,
			foldKeys:        true,
			check: func(t *testing.T, got sample) {
				if got.ID != "a" || got.UID != 42 || got.Seen != nil || len(got.Items) != 2 || got.Nested == nil || got.Nested.Email != "z@example.com" || string(got.Raw) != `{"k":[1,2]}` {
					t.Fatalf("unexpected decoded sample: %+v", got)
				}
			},
		},
		{
			name:            "same key in parent and child objects allowed",
			raw:             `{"id":"a","uid":1,"items":[{"email":"a@example.com"},{"email":"b@example.com"}]}`,
			disallowUnknown: true,
			foldKeys:        true,
			check: func(t *testing.T, got sample) {
				if len(got.Items) != 2 || got.Items[0].Email != "a@example.com" || got.Items[1].Email != "b@example.com" {
					t.Fatalf("unexpected items: %+v", got.Items)
				}
			},
		},
		{
			name:            "unknown field allowed when disallowUnknown is false",
			raw:             `{"id":"a","uid":7,"future_field":{"k":1}}`,
			disallowUnknown: false,
			foldKeys:        true,
			check: func(t *testing.T, got sample) {
				if got.ID != "a" || got.UID != 7 {
					t.Fatalf("unexpected decoded sample: %+v", got)
				}
			},
		},
		{
			name:            "unknown field rejected when disallowUnknown is true",
			raw:             `{"id":"a","uid":7,"future_field":1}`,
			disallowUnknown: true,
			foldKeys:        true,
			wantErr:         true,
			errContains:     "unknown field",
		},
		{
			name:            "empty input rejected",
			raw:             "",
			disallowUnknown: true,
			foldKeys:        true,
			wantErr:         true,
			errContains:     "empty",
		},
		{
			name:            "whitespace only rejected",
			raw:             " \r\n\t ",
			disallowUnknown: true,
			foldKeys:        true,
			wantErr:         true,
			errContains:     "empty",
		},
		{
			name:            "top-level null rejected",
			raw:             "null",
			disallowUnknown: true,
			foldKeys:        true,
			wantErr:         true,
			errContains:     "null",
		},
		{
			name:            "top-level null with whitespace rejected even when disallowUnknown false",
			raw:             "  null \n",
			disallowUnknown: false,
			foldKeys:        false,
			wantErr:         true,
			errContains:     "null",
		},
		{
			name:            "trailing object rejected",
			raw:             `{"id":"a","uid":1}{"id":"b"}`,
			disallowUnknown: true,
			foldKeys:        true,
			wantErr:         true,
			errContains:     "trailing",
		},
		{
			name:            "trailing scalar rejected",
			raw:             `{"id":"a","uid":1} 0`,
			disallowUnknown: false,
			foldKeys:        false,
			wantErr:         true,
			errContains:     "trailing",
		},
		{
			name:            "trailing garbage rejected",
			raw:             `{"id":"a","uid":1} nope`,
			disallowUnknown: true,
			foldKeys:        true,
			wantErr:         true,
			errContains:     "invalid character",
		},
		{
			name:            "duplicate top-level key rejected",
			raw:             `{"id":"a","id":"b","uid":1}`,
			disallowUnknown: true,
			foldKeys:        true,
			wantErr:         true,
			errContains:     "duplicate JSON key",
		},
		{
			name:            "unicode escaped duplicate key rejected",
			raw:             `{"id":"a","\u0069d":"b","uid":1}`,
			disallowUnknown: false,
			foldKeys:        false,
			wantErr:         true,
			errContains:     "duplicate JSON key",
		},
		{
			name:            "ASCII case-colliding duplicate key rejected under foldKeys",
			raw:             `{"uid":1,"UID":2}`,
			disallowUnknown: false,
			foldKeys:        true,
			wantErr:         true,
			errContains:     "duplicate JSON key",
		},
		{
			name:            "Unicode SimpleFold long-s duplicate key rejected under foldKeys",
			raw:             `{"seen":true,"\u017feen":false}`,
			disallowUnknown: true,
			foldKeys:        true,
			wantErr:         true,
			errContains:     "duplicate JSON key",
		},
		{
			name:            "Unicode SimpleFold Kelvin-sign duplicate key rejected under foldKeys",
			raw:             `{"raw":{"k":1,"\u212a":2}}`,
			disallowUnknown: false,
			foldKeys:        true,
			wantErr:         true,
			errContains:     "duplicate JSON key",
		},
		{
			name:            "duplicate key inside nested object rejected",
			raw:             `{"id":"a","nested":{"email":"x@example.com","email":"y@example.com"}}`,
			disallowUnknown: true,
			foldKeys:        true,
			wantErr:         true,
			errContains:     "duplicate JSON key",
		},
		{
			name:            "duplicate key inside array element object rejected",
			raw:             `{"id":"a","items":[{"email":"ok@example.com"},{"email":"a@example.com","email":"b@example.com"}]}`,
			disallowUnknown: false,
			foldKeys:        false,
			wantErr:         true,
			errContains:     "duplicate JSON key",
		},
		{
			name:            "duplicate key after container value rejected",
			raw:             `{"items":[],"items":[]}`,
			disallowUnknown: true,
			foldKeys:        true,
			wantErr:         true,
			errContains:     "duplicate JSON key",
		},
		{
			name:            "excessive array nesting depth rejected",
			raw:             strings.Repeat("[", maxStrictJSONDepth+1) + strings.Repeat("]", maxStrictJSONDepth+1),
			disallowUnknown: true,
			foldKeys:        true,
			wantErr:         true,
			errContains:     "depth",
		},
		{
			name:            "excessive object nesting depth rejected",
			raw:             strings.Repeat(`{"a":`, maxStrictJSONDepth+1) + `1` + strings.Repeat(`}`, maxStrictJSONDepth+1),
			disallowUnknown: true,
			foldKeys:        true,
			wantErr:         true,
			errContains:     "depth",
		},
	}

	var accepted, rejected int
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got sample
			err := DecodeStrictJSONFold([]byte(tc.raw), &got, tc.disallowUnknown, tc.foldKeys)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("DecodeStrictJSONFold(%s) succeeded with %+v, want error", tc.raw, got)
				}
				if tc.errContains != "" && !strings.Contains(err.Error(), tc.errContains) {
					t.Fatalf("err = %q, want substring %q", err.Error(), tc.errContains)
				}
				rejected++
				return
			}
			if err != nil {
				t.Fatalf("DecodeStrictJSONFold(%s) unexpected error: %v", tc.raw, err)
			}
			if tc.check != nil {
				tc.check(t, got)
			}
			accepted++
		})
	}
	if accepted != 3 || rejected != len(cases)-3 {
		t.Fatalf("anti-vacuity gate failed: accepted=%d rejected=%d total=%d", accepted, rejected, len(cases))
	}

	// Exact depth boundary: maxStrictJSONDepth arrays/objects pass with dst == nil, +1 fails.
	exactArr := []byte(strings.Repeat("[", maxStrictJSONDepth) + strings.Repeat("]", maxStrictJSONDepth))
	if err := DecodeStrictJSON(exactArr, nil, true); err != nil {
		t.Fatalf("exact depth %d array rejected: %v", maxStrictJSONDepth, err)
	}
	exactObj := []byte(strings.Repeat(`{"a":`, maxStrictJSONDepth) + `1` + strings.Repeat(`}`, maxStrictJSONDepth))
	if err := DecodeStrictJSON(exactObj, nil, true); err != nil {
		t.Fatalf("exact depth %d object rejected: %v", maxStrictJSONDepth, err)
	}
	// Top-level json.RawMessage target works cleanly.
	var rawDst json.RawMessage
	if err := DecodeStrictJSON([]byte(`{"a":1}`), &rawDst, true); err != nil || string(rawDst) != `{"a":1}` {
		t.Fatalf("json.RawMessage decode = %q, %v", rawDst, err)
	}
}

func TestCanonicalJSONEquivalenceAndStrictness(t *testing.T) {
	a, err := CanonicalJSON([]byte(`{"uid":4294967295,"to":[{"name":"A","email":"a@example.com"}],"account_id":"acc_1"}`))
	if err != nil {
		t.Fatalf("CanonicalJSON(a): %v", err)
	}
	b, err := CanonicalJSON([]byte("{\n  \"account_id\" : \"acc_1\" ,\n  \"to\" : [ { \"email\" : \"a@example.com\", \"name\" : \"A\" } ],\n  \"uid\" : 4294967295\n}"))
	if err != nil {
		t.Fatalf("CanonicalJSON(b): %v", err)
	}
	if !bytes.Equal(a, b) {
		t.Fatalf("CanonicalJSON mismatch:\n a=%s\n b=%s", a, b)
	}
	if !strings.Contains(string(a), "4294967295") {
		t.Fatalf("CanonicalJSON corrupted large integer: %s", a)
	}

	// Array order is semantically significant and must NOT collapse.
	arr1, err := CanonicalJSON([]byte(`{"uids":[1,2]}`))
	if err != nil {
		t.Fatal(err)
	}
	arr2, err := CanonicalJSON([]byte(`{"uids":[2,1]}`))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(arr1, arr2) {
		t.Fatalf("CanonicalJSON collapsed distinct array orders: %s", arr1)
	}

	// Oversized input is rejected before DOM allocation.
	oversized := append([]byte(`{"a":"`), append(bytes.Repeat([]byte("x"), maxCanonicalBytes), []byte(`"}`)...)...)
	if _, err := CanonicalJSON(oversized); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("CanonicalJSON(oversized) err = %v, want too large", err)
	}

	for _, tc := range []struct{ raw, want string }{
		{"", "empty"},
		{"null", "null"},
		{`{}{}`, "trailing"},
		{`{"a":1,"a":2}`, "duplicate"},
		{`{"a":1} extra`, "invalid character"},
	} {
		if got, err := CanonicalJSON([]byte(tc.raw)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("CanonicalJSON(%q) = %s, %v; want error containing %q", tc.raw, got, err, tc.want)
		}
	}
}

func TestStoreAndExportStrictJSONCompatibility(t *testing.T) {
	// LegacyRows preserves compatibility with historical extra fields (error/web_url)
	// while still rejecting trailing tokens, top-level null, and duplicate keys.
	rows, err := LegacyRows([]byte(`{"accounts":[{"id":"a","email":"a@example.com","error":"old","web_url":"https://mail.example"}]}`))
	if err != nil || len(rows) != 1 || rows[0].ID != "a" {
		t.Fatalf("LegacyRows compat = %+v, %v", rows, err)
	}
	for _, bad := range []string{
		`null`,
		`{"accounts":[]}{}`,
		`{"accounts":[],"accounts":[]}`,
		`{"accounts":[{"id":"a","id":"b","email":"a@example.com"}]}`,
	} {
		if _, err := LegacyRows([]byte(bad)); err == nil || !strings.Contains(err.Error(), "parse legacy accounts") {
			t.Fatalf("LegacyRows(%s) err = %v, want parse legacy accounts", bad, err)
		}
	}

	// DecodeAccount accepts historical extra fields in row.Data and OAuthEnc while
	// rejecting trailing tokens, top-level null, and duplicate keys.
	okRow := AccountRow{
		ID:       "acc_1",
		Email:    "a@example.com",
		Data:     []byte(`{"id":"acc_1","email":"a@example.com","auth":"oauth2","future_col":"ignored"}`),
		OAuthEnc: `{"client_id":"cid","refresh_token":"rt","future_oauth":"ignored"}`,
	}
	if a, err := DecodeAccount(stubBox{}, okRow); err != nil || a.OAuth == nil || a.OAuth.RefreshToken != "rt" {
		t.Fatalf("DecodeAccount compat = %+v, %v", a, err)
	}
	for _, badData := range []string{`null`, `{"id":"acc_1","email":"a@example.com"}{}`, `{"id":"acc_1","id":"acc_1","email":"a@example.com"}`} {
		row := okRow
		row.Data = []byte(badData)
		if _, err := DecodeAccount(stubBox{}, row); err == nil || !strings.Contains(err.Error(), "parse account") {
			t.Fatalf("DecodeAccount(badData=%s) err = %v, want parse account", badData, err)
		}
	}
	for _, badOAuth := range []string{`null`, `{"client_id":"c","refresh_token":"r"}{}`, `{"client_id":"c","client_id":"d","refresh_token":"r"}`} {
		row := okRow
		row.OAuthEnc = badOAuth
		if _, err := DecodeAccount(stubBox{}, row); err == nil || !strings.Contains(err.Error(), "invalid oauth credentials") {
			t.Fatalf("DecodeAccount(badOAuth=%s) err = %v, want invalid oauth credentials", badOAuth, err)
		}
	}

	// DecodeTransfer rejects unknown fields, duplicate keys, null, and trailing tokens
	// specifically at JSON decode ("not valid JSON"), never quoting secrets.
	for _, bad := range []string{
		`null`,
		`{"id":"a","email":"a@example.com","password":"secret-token"}{}`,
		`{"id":"a","id":"b","email":"a@example.com","password":"secret-token"}`,
		`{"id":"a","email":"a@example.com","password":"secret-token","extra":true}`,
		`{"id":"a","email":"a@example.com","password":"secret-token","pa\u017fsword":"other"}`,
	} {
		_, err := DecodeTransfer([]byte(bad))
		if err == nil || !strings.Contains(err.Error(), "not valid JSON") {
			t.Fatalf("DecodeTransfer(%s) err = %v, want not valid JSON", bad, err)
		}
		if strings.Contains(err.Error(), "secret-token") {
			t.Fatalf("DecodeTransfer leaked secret in error: %v", err)
		}
	}

	// ParseSend accepts valid string and array MessageIDs and rejects strict JSON violations.
	for _, refs := range []string{`"<r1@example.com> <r2@example.com>"`, `["<r1@example.com>","<r2@example.com>"]`, `null`} {
		raw := `{"account_id":"a","to":[{"email":"b@example.com"}],"subject":"s","text":"t","references":` + refs + `}`
		if _, err := ParseSend(json.RawMessage(raw)); err != nil {
			t.Fatalf("ParseSend(valid refs=%s) err = %v", refs, err)
		}
	}
	for _, tc := range []struct{ raw, want string }{
		{`null`, "null"},
		{`{"account_id":"a","to":[{"email":"b@example.com"}],"subject":"s","text":"t"} 1`, "trailing"},
		{`{"account_id":"a","to":[{"email":"b@example.com"}],"subject":"s","subject":"x","text":"t"}`, "duplicate"},
		{`{"account_id":"a","to":[{"email":"b@example.com"}],"subject":"s","\u017fubject":"x","text":"t"}`, "duplicate"},
		{`{"account_id":"a","to":[{"email":"b@example.com"}],"subject":"s","text":"t","extra":1}`, "unknown field"},
		{`{"account_id":"a","to":[{"email":"b@example.com"}],"subject":"s","text":"t","references":["ok",2]}`, "references must be a string or an array of strings"},
	} {
		_, err := ParseSend(json.RawMessage(tc.raw))
		if err == nil || !strings.Contains(err.Error(), "invalid arguments") || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("ParseSend(%s) err = %v, want invalid arguments containing %q", tc.raw, err, tc.want)
		}
	}
}
