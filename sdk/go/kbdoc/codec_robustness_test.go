package kbdoc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestJSONDecodeRejectsMalformedPayloads checks that truncated, mistyped,
// overflowing and trailing-garbage JSON is rejected with an error and never
// panics for every DTO that crosses the wire.
func TestJSONDecodeRejectsMalformedPayloads(t *testing.T) {
	cases := []struct {
		name   string
		raw    string
		target any
	}{
		{"commit truncated", `{"domain_id":"d"`, &Commit{}},
		{"commit trailing garbage", `{"domain_id":"d"} {"domain_id":"e"}`, &Commit{}},
		{"commit wrong id type", `{"domain_id":1}`, &Commit{}},
		{"commit wrong base revision type", `{"base_revision":"1"}`, &Commit{}},
		{"commit base revision overflow", `{"base_revision":9223372036854775808}`, &Commit{}},
		{"commit docs wrong type", `{"docs":{}}`, &Commit{}},
		{"commit doc invalid base64", `{"docs":[{"kind":"meta","content":"!!!"}]}`, &Commit{}},
		{"commit asset data wrong type", `{"assets":[{"data":123}]}`, &Commit{}},
		{"commit invalid escape", `{"domain_id":"\q"}`, &Commit{}},
		{"doc part revision float", `{"kind":"meta","content":"eA==","revision":1.5}`, &DocPart{}},
		{"doc part bad content", `{"kind":"meta","content":"@@@"}`, &DocPart{}},
		{"book patch data number", `{"book":"photos","data":42}`, &BookPatch{}},
		{"asset ref bytes float", `{"id":"a","bytes":1.2}`, &AssetRef{}},
		{"asset ref width string", `{"id":"a","width":"x"}`, &AssetRef{}},
		{"asset put data bad base64", `{"id":"a","data":"***"}`, &AssetPut{}},
		{"asset chunk data bad base64", `{"data":"***"}`, &AssetChunk{}},
		{"asset chunk has_more number", `{"has_more":1}`, &AssetChunk{}},
		{"snapshot bad time", `{"updated_at":"not-a-time"}`, &Snapshot{}},
		{"snapshot parts bad content", `{"parts":[{"kind":"meta","content":"@@"}]}`, &Snapshot{}},
		{"snapshot assets wrong type", `{"assets":"x"}`, &Snapshot{}},
		{"receipt bad time type", `{"committed_at":123}`, &CommitReceipt{}},
		{"receipt assets wrong type", `{"assets":{}}`, &CommitReceipt{}},
		{"list page items wrong type", `{"items":{}}`, &ListPage{}},
		{"list page more wrong type", `{"more":"yes"}`, &ListPage{}},
		{"list query limit float", `{"limit":1.5}`, &ListQuery{}},
		{"list query limit string", `{"limit":"3"}`, &ListQuery{}},
		{"list page truncated", `{"items":[{"domain_id":"d"}`, &ListPage{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := json.Unmarshal([]byte(tc.raw), tc.target); err == nil {
				t.Fatalf("Unmarshal(%s) accepted, want error", tc.raw)
			}
		})
	}
}

// TestJSONDecodeIgnoresUnknownFieldsAndKeepsZeroDefaults pins forward-compatible
// decoding: unknown fields are dropped, missing fields stay zero, and unknown
// enum strings decode as values that validation later rejects.
func TestJSONDecodeIgnoresUnknownFieldsAndKeepsZeroDefaults(t *testing.T) {
	for _, raw := range []string{`{}`, `null`} {
		var c Commit
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			t.Fatalf("Unmarshal(%s) into Commit: %v", raw, err)
		}
		if c.DomainID != "" || c.IdempotencyKey != "" || c.BaseRevision != 0 || len(c.Docs) != 0 || len(c.Assets) != 0 {
			t.Fatalf("Unmarshal(%s) produced non-zero Commit: %+v", raw, c)
		}
	}

	raw := `{
		"domain_id":"d",
		"path":"/etc/passwd",
		"host_path":"/tmp/x",
		"future_field":{"nested":[1,2,3]},
		"docs":[{"kind":"meta","content":"eA==","extra_doc":"drop-me"}]
	}`
	var c Commit
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatalf("Unmarshal with unknown fields: %v", err)
	}
	if c.DomainID != "d" || len(c.Docs) != 1 || c.Docs[0].Kind != DocMeta || string(c.Docs[0].Content) != "x" {
		t.Fatalf("known fields lost: %+v", c)
	}
	if err := ValidateCommit(c); err != nil {
		t.Fatalf("decoded commit rejected: %v", err)
	}
	back, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, unknown := range []string{"path", "host_path", "future_field", "extra_doc", "nested"} {
		if strings.Contains(string(back), unknown) {
			t.Fatalf("re-marshaled commit retained unknown key %q: %s", unknown, back)
		}
	}

	// Unknown enum strings decode without error but fail validation with the
	// exact nested field path.
	var docCommit Commit
	if err := json.Unmarshal([]byte(`{"domain_id":"d","docs":[{"kind":"future","content":"eA=="}]}`), &docCommit); err != nil {
		t.Fatalf("unknown doc kind decode: %v", err)
	}
	assertInvalidField(t, ValidateCommit(docCommit), "docs[0].kind")

	var assetCommit Commit
	if err := json.Unmarshal([]byte(`{"domain_id":"d","assets":[{"id":"a","kind":"video","mime":"image/png","data":"eA=="}]}`), &assetCommit); err != nil {
		t.Fatalf("unknown asset kind decode: %v", err)
	}
	assertInvalidField(t, ValidateCommit(assetCommit), "assets[0].kind")

	var bookCommit Commit
	if err := json.Unmarshal([]byte(`{"domain_id":"d","replace_books":[{"book":"diary","revision":1,"data":"e30="}]}`), &bookCommit); err != nil {
		t.Fatalf("unknown book decode: %v", err)
	}
	assertInvalidField(t, ValidateCommit(bookCommit), "replace_books[0].book")

	var deleteCommit Commit
	if err := json.Unmarshal([]byte(`{"domain_id":"d","delete_docs":["future"]}`), &deleteCommit); err != nil {
		t.Fatalf("unknown delete kind decode: %v", err)
	}
	assertInvalidField(t, ValidateCommit(deleteCommit), "delete_docs[0].kind")

	// Missing nested fields default to zero values.
	var partial Commit
	if err := json.Unmarshal([]byte(`{"domain_id":"d","docs":[{"kind":"meta","content":"eA=="}]}`), &partial); err != nil {
		t.Fatal(err)
	}
	if partial.Docs[0].Name != "" || partial.Docs[0].Revision != 0 || partial.BaseRevision != 0 {
		t.Fatalf("missing fields not zeroed: %+v", partial.Docs[0])
	}
}

func assertInvalidField(t *testing.T, err error, wantField string) {
	t.Helper()
	if err == nil {
		t.Fatalf("accepted, want field %q", wantField)
	}
	var ke *Error
	if !errors.As(err, &ke) {
		t.Fatalf("error = %T, want *Error", err)
	}
	if ke.Code != CodeInvalidParams || ke.Field != wantField {
		t.Fatalf("error = {code:%q field:%q}, want {code:%q field:%q}", ke.Code, ke.Field, CodeInvalidParams, wantField)
	}
}

// TestJSONBinaryPayloadRoundTrip proves arbitrary binary payloads survive JSON
// base64 encoding byte-for-byte, including every byte value, NULs, invalid
// UTF-8 and the 1 MiB asset ceiling.
func TestJSONBinaryPayloadRoundTrip(t *testing.T) {
	all := make([]byte, 256)
	for i := range all {
		all[i] = byte(i)
	}
	p := DocPart{Kind: DocTranscript, Content: all}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"content":"`) {
		t.Fatalf("binary content was not base64 encoded: %s", raw)
	}
	var back DocPart
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(back.Content, all) {
		t.Fatalf("DocPart.Content changed across JSON round trip: %d bytes vs %d", len(back.Content), len(all))
	}
	if err := ValidateDocPart(back); err != nil {
		t.Fatalf("round-tripped doc part rejected: %v", err)
	}

	asset := AssetPut{
		ID:   "bin-1",
		Kind: AssetFile,
		MIME: "application/octet-stream",
		Data: all,
	}
	raw, err = json.Marshal(asset)
	if err != nil {
		t.Fatal(err)
	}
	var backAsset AssetPut
	if err := json.Unmarshal(raw, &backAsset); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(backAsset.Data, all) {
		t.Fatalf("AssetPut.Data changed across JSON round trip")
	}
	if err := ValidateAssetPut(backAsset); err != nil {
		t.Fatalf("round-tripped asset rejected: %v", err)
	}

	big := AssetPut{
		ID:   "big-1",
		Kind: AssetFile,
		MIME: "application/octet-stream",
		Data: make([]byte, MaxAssetBytes),
	}
	for i := range big.Data {
		big.Data[i] = byte(i * 31)
	}
	raw, err = json.Marshal(big)
	if err != nil {
		t.Fatal(err)
	}
	var bigBack AssetPut
	if err := json.Unmarshal(raw, &bigBack); err != nil {
		t.Fatal(err)
	}
	if len(bigBack.Data) != MaxAssetBytes || !bytes.Equal(bigBack.Data, big.Data) {
		t.Fatalf("1 MiB asset changed across JSON round trip: len=%d", len(bigBack.Data))
	}
	if err := ValidateAssetPut(bigBack); err != nil {
		t.Fatalf("round-tripped 1 MiB asset rejected: %v", err)
	}
}

// TestErrorFormattingAndCodeOfBoundaries covers the Error text variants and
// ErrorCodeOf over direct, wrapped, joined and foreign errors.
func TestErrorFormattingAndCodeOfBoundaries(t *testing.T) {
	noField := &Error{Code: CodeConflict, Message: "stale revision"}
	if got, want := noField.Error(), "kbdoc: conflict: stale revision"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	withField := &Error{Code: CodeUnavailable, Field: "domain_id", Message: "offline"}
	if got, want := withField.Error(), "kbdoc: kb_unavailable: domain_id: offline"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	if got := ErrorCodeOf(nil); got != "" {
		t.Fatalf("ErrorCodeOf(nil) = %q, want empty", got)
	}
	if got := ErrorCodeOf(noField); got != CodeConflict {
		t.Fatalf("ErrorCodeOf(direct) = %q, want conflict", got)
	}
	if got := ErrorCodeOf(&Error{Code: CodeNotFound, Message: "missing"}); got != CodeNotFound {
		t.Fatalf("ErrorCodeOf(not_found) = %q, want not_found", got)
	}
	joined := errors.Join(errors.New("outer"), fmt.Errorf("wrap: %w", noField))
	if got := ErrorCodeOf(joined); got != CodeConflict {
		t.Fatalf("ErrorCodeOf(joined) = %q, want conflict", got)
	}
	if got := ErrorCodeOf(errors.New("plain")); got != "" {
		t.Fatalf("ErrorCodeOf(plain) = %q, want empty", got)
	}
}

var propStringPool = []string{
	"plain", "with space", "line\nbreak", "tab\there", "nul\x00byte", "del\x7fbyte",
	"\u4e2d\u6587", "\u00e9", "\U0001F600", "\u202e", "\u2066", "\u200f", "\u200b", "\ufeff",
	"quote\"back\\slash", "<tag>&amp", "  padded  ",
}

func propString(r *rand.Rand) string {
	n := r.Intn(4)
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString(propStringPool[r.Intn(len(propStringPool))])
	}
	return b.String()
}

func propTime(r *rand.Rand) time.Time {
	return time.Unix(r.Int63n(4_000_000_000), r.Int63n(1_000_000_000)).UTC()
}

func propJSONBytes[T any](t *testing.T, v T) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	var back T
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal %T: %v", v, err)
	}
	again, err := json.Marshal(back)
	if err != nil {
		t.Fatalf("re-marshal %T: %v", v, err)
	}
	if !bytes.Equal(raw, again) {
		t.Fatalf("JSON round trip not stable for %T:\nfirst  %s\nsecond %s", v, raw, again)
	}
	if !reflect.DeepEqual(back, v) {
		t.Fatalf("JSON round trip lost or changed fields for %T:\n got %+v\nwant %+v", v, back, v)
	}
	return raw
}

// TestJSONRoundTripPropertiesAcrossSeeds generates 16 deterministic seeds of
// every kbdoc DTO with arbitrary binary and Unicode content and checks that
// marshal-unmarshal-marshal is stable, validation survives the round trip and
// the generator actually exercised diverse payloads.
func TestJSONRoundTripPropertiesAcrossSeeds(t *testing.T) {
	const seeds = 16
	const perSeed = 100

	commits := 0
	validCommits := 0
	invalidCommits := 0
	withDocs := 0
	withAssets := 0
	withBooks := 0
	binaryPayloads := 0
	unicodeStrings := 0
	distinct := map[string]bool{}
	validationFields := map[string]int{}

	for seed := int64(1); seed <= seeds; seed++ {
		r := rand.New(rand.NewSource(seed))
		for i := 0; i < perSeed; i++ {
			c := propCommit(r)
			if r.Intn(2) == 0 {
				// Occasionally make the commit invalid so both verdicts are
				// proven stable across the JSON round trip.
				switch r.Intn(3) {
				case 0:
					c.DomainID = "../bad"
				case 1:
					if len(c.Assets) == 0 {
						c.Assets = append(c.Assets, validAssetPut())
					}
					dup := c.Assets[0]
					c.Assets = append(c.Assets, dup)
				case 2:
					c.Docs = append(c.Docs, DocPart{Kind: DocKind("future"), Content: []byte("x")})
				}
			}
			beforeErr := ValidateCommit(c)
			raw := propJSONBytes(t, c)
			var decoded Commit
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("seed %d iter %d: decode commit: %v", seed, i, err)
			}
			afterErr := ValidateCommit(decoded)
			if (beforeErr == nil) != (afterErr == nil) {
				t.Fatalf("seed %d iter %d: validation changed across JSON round trip: %v -> %v", seed, i, beforeErr, afterErr)
			}
			if beforeErr != nil {
				var keBefore, keAfter *Error
				if !errors.As(beforeErr, &keBefore) || !errors.As(afterErr, &keAfter) {
					t.Fatalf("seed %d iter %d: non-*Error verdict: %v / %v", seed, i, beforeErr, afterErr)
				}
				if keBefore.Code != CodeInvalidParams || keBefore.Field == "" {
					t.Fatalf("seed %d iter %d: bad error shape: %v", seed, i, beforeErr)
				}
				if keAfter.Code != keBefore.Code || keAfter.Field != keBefore.Field || keAfter.Message != keBefore.Message {
					t.Fatalf("seed %d iter %d: validation error changed across JSON round trip: %v -> %v", seed, i, beforeErr, afterErr)
				}
				validationFields[keBefore.Field]++
				invalidCommits++
			} else {
				validCommits++
			}
			commits++
			if len(c.Docs) > 0 {
				withDocs++
			}
			if len(c.Assets) > 0 {
				withAssets++
			}
			if len(c.ReplaceBooks) > 0 {
				withBooks++
			}
			hasBinary := false
			for _, p := range c.Docs {
				for _, b := range p.Content {
					if b == 0x00 || b == 0xff {
						hasBinary = true
					}
				}
			}
			for _, a := range c.Assets {
				for _, b := range a.Data {
					if b == 0x00 || b == 0xff {
						hasBinary = true
					}
				}
			}
			if hasBinary {
				binaryPayloads++
			}
			if hasNonASCII(propString(r)) || hasNonASCII(string(raw)) {
				unicodeStrings++
			}
			distinct[string(raw)] = true

			propJSONBytes(t, AssetRef{
				ID:       AssetID(propToken(r, 1, 30)),
				Kind:     propAssetKinds[r.Intn(len(propAssetKinds))],
				MIME:     propMIMEs[r.Intn(len(propMIMEs))],
				Bytes:    r.Int63n(1 << 30),
				SHA256:   propHex(r, 64),
				Width:    r.Intn(8000),
				Height:   r.Intn(8000),
				Revision: r.Int63n(1000),
			})
			propJSONBytes(t, AssetPut{
				ID:     AssetID(propToken(r, 1, 30)),
				Kind:   propAssetKinds[r.Intn(len(propAssetKinds))],
				MIME:   propMIMEs[r.Intn(len(propMIMEs))],
				Data:   propBytes(r, 1, 48),
				SHA256: propHex(r, 64),
			})
			propJSONBytes(t, AssetChunk{
				Ref: AssetRef{
					ID:       AssetID(propToken(r, 1, 30)),
					Kind:     propAssetKinds[r.Intn(len(propAssetKinds))],
					MIME:     propMIMEs[r.Intn(len(propMIMEs))],
					Bytes:    r.Int63n(1 << 20),
					Revision: r.Int63n(100),
				},
				Data:    propBytes(r, 1, 48),
				Next:    r.Int63n(1 << 20),
				HasMore: r.Intn(2) == 0,
			})
			propJSONBytes(t, DocPart{
				Kind:     propDocKinds[r.Intn(len(propDocKinds))],
				Name:     propString(r),
				Content:  propBytes(r, 1, 48),
				Revision: r.Int63n(100),
			})
			propJSONBytes(t, BookPatch{
				Book:     propBooks[r.Intn(len(propBooks))],
				Revision: r.Int63n(100),
				Data:     propBytes(r, 1, 48),
			})
			propJSONBytes(t, CommitReceipt{
				DomainID:    DomainID(propToken(r, 1, 30)),
				Revision:    r.Int63n(1000),
				Created:     r.Intn(2) == 0,
				Unchanged:   r.Intn(2) == 0,
				Assets:      []AssetRef{{ID: AssetID(propToken(r, 1, 20)), Kind: AssetImage, MIME: "image/png", Bytes: r.Int63n(1 << 20), Revision: r.Int63n(10)}},
				CommittedAt: propTime(r),
			})
			propJSONBytes(t, Snapshot{
				DomainID: DomainID(propToken(r, 1, 30)),
				Revision: r.Int63n(1000),
				Parts: []DocPart{{
					Kind:     propDocKinds[r.Intn(len(propDocKinds))],
					Name:     propString(r),
					Content:  propBytes(r, 1, 32),
					Revision: r.Int63n(10),
				}},
				Assets: []AssetRef{{ID: AssetID(propToken(r, 1, 20)), Kind: AssetAudio, MIME: "audio/mp4", Bytes: r.Int63n(1 << 20), Revision: r.Int63n(10)}},
				Books:  []BookPatch{{Book: BookMeeting, Revision: r.Int63n(10), Data: propBytes(r, 1, 16)}},
				// Include a zero timestamp on some iterations to exercise omitzero.
				UpdatedAt: func() time.Time {
					if r.Intn(4) == 0 {
						return time.Time{}
					}
					return propTime(r)
				}(),
			})
			propJSONBytes(t, ListQuery{Cursor: propString(r), Limit: r.Intn(MaxListLimit + 50)})
			propJSONBytes(t, ListPage{
				Items: []Snapshot{{DomainID: DomainID(propToken(r, 1, 20)), Revision: r.Int63n(100)}},
				Next:  propString(r),
				More:  r.Intn(2) == 0,
			})
		}
	}

	// Anti-vacuity gates.
	if commits != seeds*perSeed {
		t.Fatalf("anti-vacuity: expected %d generated commits, got %d", seeds*perSeed, commits)
	}
	if validCommits < 100 || invalidCommits < 100 {
		t.Fatalf("anti-vacuity: valid=%d invalid=%d, want both >= 100", validCommits, invalidCommits)
	}
	if withDocs < 100 || withAssets < 100 || withBooks < 100 {
		t.Fatalf("anti-vacuity: docs=%d assets=%d books=%d, want all >= 100", withDocs, withAssets, withBooks)
	}
	if binaryPayloads < 100 {
		t.Fatalf("anti-vacuity: only %d commits carried binary 0x00/0xff bytes", binaryPayloads)
	}
	if unicodeStrings < 100 {
		t.Fatalf("anti-vacuity: only %d iterations carried non-ASCII strings", unicodeStrings)
	}
	if len(distinct) < commits/2 {
		t.Fatalf("anti-vacuity: generator produced only %d distinct payloads for %d commits", len(distinct), commits)
	}
	if len(validationFields) == 0 {
		t.Fatalf("anti-vacuity: no validation error fields observed")
	}

	// Witness gate: changing a field changes the marshaled bytes, so the
	// round-trip equality check above cannot pass for an arbitrary constant.
	a, err := json.Marshal(Commit{DomainID: "a"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(Commit{DomainID: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(a, b) {
		t.Fatal("witness: distinct commits marshaled identically")
	}
}

// TestJSONExactKeyContract pins the exact JSON key spelling and value encoding
// for the DTOs whose wire shape is consumed by adapters (including AssetPut and
// DeleteDocs, which the zero-value table did not spell out).
func TestJSONExactKeyContract(t *testing.T) {
	cases := []struct {
		name string
		v    any
		want string
	}{
		{
			"asset put minimal",
			AssetPut{ID: "a", Kind: AssetImage, MIME: "image/png", Data: []byte("x")},
			`{"id":"a","kind":"image","mime":"image/png","data":"eA=="}`,
		},
		{
			"asset put with sha256",
			AssetPut{ID: "a", Kind: AssetFile, MIME: "application/pdf", Data: []byte("x"), SHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"},
			`{"id":"a","kind":"file","mime":"application/pdf","data":"eA==","sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`,
		},
		{
			"full commit keys",
			Commit{
				DomainID:       "d",
				IdempotencyKey: "k",
				BaseRevision:   1,
				Docs:           []DocPart{{Kind: DocMeta, Content: []byte("x")}},
				DeleteDocs:     []DocKind{DocSummary},
				Assets:         []AssetPut{{ID: "a", Kind: AssetImage, MIME: "image/png", Data: []byte("x")}},
				ReplaceBooks:   []BookPatch{{Book: BookPhotos, Revision: 1, Data: []byte("{}")}},
			},
			`{"domain_id":"d","idempotency_key":"k","base_revision":1,"docs":[{"kind":"meta","content":"eA=="}],"delete_docs":["summary"],"assets":[{"id":"a","kind":"image","mime":"image/png","data":"eA=="}],"replace_books":[{"book":"photos","revision":1,"data":"e30="}]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := json.Marshal(tc.v)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("marshal = %s\nwant      %s", got, tc.want)
			}
		})
	}
}

func hasNonASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return true
		}
	}
	return false
}
