package kbdoc

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"math/rand"
	"strings"
	"testing"
)

// TestTokenBoundaryRejectsReservedAndUnicode pins the single-segment logical-id
// rule across both id validators. Every path separator, URL delimiter, control
// byte and non-ASCII rune must be refused so an id can never become a host path
// or an unescaped URL segment.
func TestTokenBoundaryRejectsReservedAndUnicode(t *testing.T) {
	validators := []struct {
		name  string
		field string
		check func(string) error
	}{
		{"asset id", "id", func(s string) error { return ValidateAssetID(AssetID(s)) }},
		{"domain id", "domain_id", func(s string) error { return ValidateDomainID(DomainID(s)) }},
	}

	accepted := []string{
		"a",
		"A",
		"0",
		"a.b",
		"a_b",
		"a-b",
		"a.b_c-d",
		"..a", // dots are allowed inside a segment; only the exact segments are refused
		"a..",
		"photo-3",
		"7c9e6679-7425-40de-944b-e07fc1f90ae7",
		strings.Repeat("a", MaxAssetIDLen),
		strings.Repeat("A0._-", MaxAssetIDLen/5),
	}
	rejected := []string{
		"",
		".",
		"..",
		"a/",
		"/a",
		"a/b",
		"../etc/passwd",
		"..\\secret",
		`a\b`,
		"/",
		`\`,
		"a:b",
		"a;b",
		"a?b",
		"a#b",
		"a%b",
		"a&b",
		"a=b",
		"a@b",
		"a+b",
		"a b",
		"a\u00a0b", // no-break space
		"a\u3000b", // ideographic space
		"a\tb",
		"a\nb",
		"a\rb",
		"a\x00b",
		"a\x1fb",
		"a\x7fb",
		"a\u202eb", // right-to-left override (BiDi control)
		"a\u2066b", // left-to-right isolate (BiDi control)
		"a\u200fb", // right-to-left mark (BiDi control)
		"a\u200bb", // zero-width space
		"a\ufeffb", // byte-order mark
		"\u00e9",
		"\u4e2d\u6587",
		"\uff41", // fullwidth letter
		"\U0001F600",
		strings.Repeat("a", MaxAssetIDLen+1),
		strings.Repeat("\u4e2d", 41), // 123 bytes, over the byte limit and non-ASCII
	}
	// "..." is accepted by the rune rule (only "." and ".." are exact path
	// segments); keep it out of the rejected list and assert it explicitly.
	accepted = append(accepted, "...")

	for _, v := range validators {
		t.Run(v.name+"/accept", func(t *testing.T) {
			for _, id := range accepted {
				if err := v.check(id); err != nil {
					t.Errorf("%s(%q) rejected: %v", v.name, id, err)
				}
			}
		})
		t.Run(v.name+"/reject", func(t *testing.T) {
			for _, id := range rejected {
				err := v.check(id)
				if err == nil {
					t.Errorf("%s(%q) accepted, want rejection", v.name, id)
					continue
				}
				var ke *Error
				if !errors.As(err, &ke) {
					t.Errorf("%s(%q) error = %T, want *Error", v.name, id, err)
					continue
				}
				if ke.Code != CodeInvalidParams || ke.Field != v.field {
					t.Errorf("%s(%q) error = {code:%q field:%q}, want {code:%q field:%q}", v.name, id, ke.Code, ke.Field, CodeInvalidParams, v.field)
				}
				if ke.Message == "" {
					t.Errorf("%s(%q) error message is empty", v.name, id)
				}
			}
		})
	}
}

// TestDocPartNameBoundaries covers the optional logical part name: empty is
// allowed, otherwise it must obey the same single-segment token rule.
func TestDocPartNameBoundaries(t *testing.T) {
	for _, name := range []string{"", "a", "en", "zh-Hans", "part_1", "v1.2", strings.Repeat("n", MaxAssetIDLen)} {
		p := DocPart{Kind: DocSummary, Name: name, Content: []byte("x")}
		if err := ValidateDocPart(p); err != nil {
			t.Errorf("ValidateDocPart name %q rejected: %v", name, err)
		}
	}
	for _, name := range []string{
		".",
		"..",
		"../evil",
		"a/b",
		`a\b`,
		"a b",
		"a\x00b",
		"a\nb",
		"a\x7fb",
		"a\u202eb",
		"\u4e2d\u6587",
		"\U0001F600",
		strings.Repeat("n", MaxAssetIDLen+1),
	} {
		err := ValidateDocPart(DocPart{Kind: DocSummary, Name: name, Content: []byte("x")})
		if err == nil {
			t.Errorf("ValidateDocPart name %q accepted, want rejection", name)
			continue
		}
		var ke *Error
		if !errors.As(err, &ke) || ke.Code != CodeInvalidParams || ke.Field != "name" {
			t.Errorf("ValidateDocPart name %q error = %v, want name invalid_params", name, err)
		}
	}
}

// TestValidateCommitNestedFieldErrors pins the exact dotted field path for
// every nested slice element so callers can map an error back to the DTO slot.
func TestValidateCommitNestedFieldErrors(t *testing.T) {
	cases := []struct {
		name  string
		edit  func(*Commit)
		field string
	}{
		{"docs kind", func(c *Commit) {
			c.Docs = []DocPart{{Kind: "future", Content: []byte("x")}}
		}, "docs[0].kind"},
		{"docs content", func(c *Commit) {
			c.Docs = []DocPart{{Kind: DocMeta, Content: nil}}
		}, "docs[0].content"},
		{"docs revision", func(c *Commit) {
			c.Docs = []DocPart{{Kind: DocMeta, Content: []byte("x"), Revision: -1}}
		}, "docs[0].revision"},
		{"docs name", func(c *Commit) {
			c.Docs = []DocPart{{Kind: DocMeta, Name: "../x", Content: []byte("x")}}
		}, "docs[0].name"},
		{"second docs element", func(c *Commit) {
			c.Docs = []DocPart{
				{Kind: DocMeta, Content: []byte("x")},
				{Kind: DocSummary, Content: nil},
			}
		}, "docs[1].content"},
		{"delete kind", func(c *Commit) {
			c.DeleteDocs = []DocKind{DocSummary, DocKind("future")}
		}, "delete_docs[1].kind"},
		{"assets id", func(c *Commit) {
			a := validAssetPut()
			a.ID = "../x"
			c.Assets = []AssetPut{a}
		}, "assets[0].id"},
		{"assets kind", func(c *Commit) {
			a := validAssetPut()
			a.Kind = "video"
			c.Assets = []AssetPut{a}
		}, "assets[0].kind"},
		{"assets mime", func(c *Commit) {
			a := validAssetPut()
			a.MIME = "image/png\n"
			c.Assets = []AssetPut{a}
		}, "assets[0].mime"},
		{"assets data", func(c *Commit) {
			a := validAssetPut()
			a.Data = nil
			c.Assets = []AssetPut{a}
		}, "assets[0].data"},
		{"assets sha256", func(c *Commit) {
			a := validAssetPut()
			a.SHA256 = strings.Repeat("z", 64)
			c.Assets = []AssetPut{a}
		}, "assets[0].sha256"},
		{"second assets element", func(c *Commit) {
			a := validAssetPut()
			b := validAssetPut()
			b.ID = "photo-2"
			b.MIME = "not-a-mime"
			c.Assets = []AssetPut{a, b}
		}, "assets[1].mime"},
		{"replace book name", func(c *Commit) {
			c.ReplaceBooks = []BookPatch{{Book: "diary", Data: []byte("{}")}}
		}, "replace_books[0].book"},
		{"replace book revision", func(c *Commit) {
			c.ReplaceBooks = []BookPatch{{Book: BookPhotos, Revision: -1, Data: []byte("{}")}}
		}, "replace_books[0].revision"},
		{"replace book data", func(c *Commit) {
			c.ReplaceBooks = []BookPatch{{Book: BookPhotos, Revision: 1}}
		}, "replace_books[0].data"},
		{"second replace book", func(c *Commit) {
			c.ReplaceBooks = []BookPatch{
				{Book: BookPhotos, Revision: 1, Data: []byte("{}")},
				{Book: BookArtifacts, Revision: 1, Data: nil},
			}
		}, "replace_books[1].data"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := validCommit()
			tc.edit(&c)
			err := ValidateCommit(c)
			if err == nil {
				t.Fatalf("commit accepted, want field error %q", tc.field)
			}
			var ke *Error
			if !errors.As(err, &ke) {
				t.Fatalf("error = %T, want *Error", err)
			}
			if ke.Code != CodeInvalidParams {
				t.Fatalf("code = %q, want %q", ke.Code, CodeInvalidParams)
			}
			if ke.Field != tc.field {
				t.Fatalf("field = %q, want %q (err: %v)", ke.Field, tc.field, err)
			}
			if ErrorCodeOf(err) != CodeInvalidParams {
				t.Fatalf("ErrorCodeOf = %q, want invalid_params", ErrorCodeOf(err))
			}
		})
	}
}

// TestValidateCommitIdempotencyKeyByteBoundaries checks every C0 control byte
// and DEL, plus the exact byte-length boundary of the idempotency key.
func TestValidateCommitIdempotencyKeyByteBoundaries(t *testing.T) {
	rejected := 0
	for b := 0; b < 0x20; b++ {
		c := validCommit()
		c.IdempotencyKey = "pre" + string([]byte{byte(b)}) + "post"
		err := ValidateCommit(c)
		if err == nil {
			t.Errorf("idempotency key with byte 0x%02x accepted", b)
			continue
		}
		var ke *Error
		if !errors.As(err, &ke) || ke.Code != CodeInvalidParams || ke.Field != "idempotency_key" {
			t.Errorf("byte 0x%02x error = %v, want idempotency_key invalid_params", b, err)
		}
		rejected++
	}
	c := validCommit()
	c.IdempotencyKey = "del\x7fbyte"
	if err := ValidateCommit(c); err == nil {
		t.Error("idempotency key with DEL accepted")
	} else {
		var ke *Error
		if !errors.As(err, &ke) || ke.Code != CodeInvalidParams || ke.Field != "idempotency_key" {
			t.Errorf("DEL key error = %v, want idempotency_key invalid_params", err)
		}
	}
	// Boundary bytes: space and tilde are printable and allowed.
	for _, key := range []string{" ", "~", "\x20\x7e", strings.Repeat("k", MaxIdempotencyKeyLen)} {
		c := validCommit()
		c.IdempotencyKey = key
		if err := ValidateCommit(c); err != nil {
			t.Errorf("printable key %q rejected: %v", key, err)
		}
	}
	c = validCommit()
	c.IdempotencyKey = strings.Repeat("k", MaxIdempotencyKeyLen+1)
	if err := ValidateCommit(c); err == nil {
		t.Error("over-length idempotency key accepted")
	} else {
		var ke *Error
		if !errors.As(err, &ke) || ke.Code != CodeInvalidParams || ke.Field != "idempotency_key" {
			t.Errorf("over-length key error = %v, want idempotency_key invalid_params", err)
		}
	}
	if rejected != 0x20 {
		t.Fatalf("control-byte gate exercised %d of 32 bytes", rejected)
	}
}

// TestValidateMIMEParameterBoundaries extends the MIME cases with parameter
// parsing edges: quoted values, several parameters, and malformed parameters.
func TestValidateMIMEParameterBoundaries(t *testing.T) {
	accept := []string{
		"image/png; charset=utf-8",
		`image/png; charset="utf-8"`,
		"image/png; charset=utf-8; boundary=abc",
		"image/png ; charset=utf-8",
		`text/plain; format=flowed; charset="utf-8"`,
		`image/png; note="a;b"`,
		"application/vnd.api+json",
		"audio/mpeg",
	}
	for _, m := range accept {
		a := validAssetPut()
		a.MIME = m
		if err := ValidateAssetPut(a); err != nil {
			t.Errorf("MIME %q rejected: %v", m, err)
		}
	}

	reject := []string{
		"image/png; a=x y",
		"image/png; charset=",
		"image/png; =x",
		"image/png; a",
		`image/png; a="unterminated`,
		"image/png; a=\"x\ny\"",
		"image/png\x00; charset=utf-8",
		"image/png; charset=utf-8\x7f",
		"image/png; charset=\u00e9",
		"image/png; a=" + strings.Repeat("b", MaxMIMELen),
	}
	for _, m := range reject {
		a := validAssetPut()
		a.MIME = m
		err := ValidateAssetPut(a)
		if err == nil {
			t.Errorf("MIME %q accepted, want rejection", m)
			continue
		}
		var ke *Error
		if !errors.As(err, &ke) || ke.Code != CodeInvalidParams || ke.Field != "mime" {
			t.Errorf("MIME %q error = %v, want mime invalid_params", m, err)
		}
	}
}

// TestValidateCommitDeleteDocsShapeBoundary pins the SDK shape contract for
// DeleteDocs: every known DocKind is structurally accepted here, while the
// Core decides which parts are actually deletable (journaled core triple and
// the CAS-managed meeting book are rejected by the Core, not by this DTO).
func TestValidateCommitDeleteDocsShapeBoundary(t *testing.T) {
	for _, kind := range []DocKind{DocMeta, DocSegments, DocTranscript, DocSummary, DocMinutes, DocRecap, DocMeeting} {
		if err := ValidateCommit(Commit{DomainID: "d", DeleteDocs: []DocKind{kind}}); err != nil {
			t.Errorf("delete docs kind %q rejected at shape layer: %v", kind, err)
		}
	}
	max := make([]DocKind, MaxDocParts)
	for i := range max {
		max[i] = DocSummary
	}
	if err := ValidateCommit(Commit{DomainID: "d", DeleteDocs: max}); err != nil {
		t.Fatalf("exact MaxDocParts delete docs rejected: %v", err)
	}
	over := append(append([]DocKind(nil), max...), DocSummary)
	err := ValidateCommit(Commit{DomainID: "d", DeleteDocs: over})
	if err == nil {
		t.Fatal("over-limit delete docs accepted")
	}
	var ke *Error
	if !errors.As(err, &ke) || ke.Field != "delete_docs" || ke.Code != CodeInvalidParams {
		t.Fatalf("over-limit delete docs error = %v, want delete_docs invalid_params", err)
	}
}

// TestListQueryClampBoundaries pins the value-receiver clamp: it only cuts
// limits above MaxListLimit, keeps the cursor and the receiver untouched, and
// is idempotent.
func TestListQueryClampBoundaries(t *testing.T) {
	cases := []struct {
		limit int
		want  int
		valid bool
	}{
		{limit: math.MinInt, want: math.MinInt, valid: false},
		{limit: -1, want: -1, valid: false},
		{limit: 0, want: 0, valid: true},
		{limit: 1, want: 1, valid: true},
		{limit: DefaultListLimit, want: DefaultListLimit, valid: true},
		{limit: MaxListLimit - 1, want: MaxListLimit - 1, valid: true},
		{limit: MaxListLimit, want: MaxListLimit, valid: true},
		{limit: MaxListLimit + 1, want: MaxListLimit, valid: true},
		{limit: math.MaxInt, want: MaxListLimit, valid: true},
	}
	for _, tc := range cases {
		q := ListQuery{Cursor: "cursor-token", Limit: tc.limit}
		got := q.Clamped()
		if got.Limit != tc.want {
			t.Errorf("Clamped(%d).Limit = %d, want %d", tc.limit, got.Limit, tc.want)
		}
		if got.Cursor != q.Cursor {
			t.Errorf("Clamped(%d) changed cursor to %q", tc.limit, got.Cursor)
		}
		if q.Limit != tc.limit {
			t.Errorf("Clamped mutated receiver: limit now %d, want %d", q.Limit, tc.limit)
		}
		if again := got.Clamped(); again != got {
			t.Errorf("Clamped not idempotent for %d: %+v -> %+v", tc.limit, got, again)
		}
		if err := ValidateListQuery(got); tc.valid {
			if err != nil {
				t.Errorf("ValidateListQuery(Clamped(%d)) rejected: %v", tc.limit, err)
			}
		} else {
			var ke *Error
			if !errors.As(err, &ke) || ke.Code != CodeInvalidParams || ke.Field != "limit" {
				t.Errorf("ValidateListQuery(Clamped(%d)) error = %v, want limit invalid_params", tc.limit, err)
			}
		}
	}
}

// TestValidateLargeInputsBounded exercises the upper bounds at and just past
// their limits with large payloads, without panicking or mutating input.
func TestValidateLargeInputsBounded(t *testing.T) {
	docs := make([]DocPart, MaxDocParts)
	for i := range docs {
		docs[i] = DocPart{Kind: DocMeta, Content: []byte("x")}
	}
	c := Commit{DomainID: "d", Docs: docs}
	if err := ValidateCommit(c); err != nil {
		t.Fatalf("MaxDocParts docs rejected: %v", err)
	}
	c.Docs = append(docs, DocPart{Kind: DocMeta, Content: []byte("x")})
	if err := ValidateCommit(c); err == nil {
		t.Fatal("MaxDocParts+1 docs accepted")
	}

	// 64 distinct assets validate; the asset list has no count cap at the SDK
	// layer, only per-asset byte, id and kind rules.
	assets := make([]AssetPut, 64)
	for i := range assets {
		assets[i] = AssetPut{
			ID:   AssetID("a-" + strings.Repeat("x", i%8) + string(rune('a'+i%26)) + "-" + string(rune('A'+i/26))),
			Kind: AssetImage,
			MIME: "image/png",
			Data: []byte{byte(i)},
		}
	}
	if err := ValidateCommit(Commit{DomainID: "d", Assets: assets}); err != nil {
		t.Fatalf("64 distinct assets rejected: %v", err)
	}
	dup := append(append([]AssetPut(nil), assets...), assets[0])
	if err := ValidateCommit(Commit{DomainID: "d", Assets: dup}); err == nil {
		t.Fatal("duplicate asset in large commit accepted")
	}

	// Exact 1 MiB asset payload round-trips validation; one byte over fails.
	big := validAssetPut()
	big.Data = make([]byte, MaxAssetBytes)
	for i := range big.Data {
		big.Data[i] = byte(i)
	}
	if err := ValidateCommit(Commit{DomainID: "d", Assets: []AssetPut{big}}); err != nil {
		t.Fatalf("1 MiB asset rejected: %v", err)
	}
	big.Data = append(big.Data, 0)
	err := ValidateCommit(Commit{DomainID: "d", Assets: []AssetPut{big}})
	if err == nil {
		t.Fatal("1 MiB + 1 asset accepted")
	}
	var ke *Error
	if !errors.As(err, &ke) || ke.Field != "assets[0].data" {
		t.Fatalf("oversized asset error = %v, want assets[0].data", err)
	}

	// A large document payload has no SDK byte ceiling; shape validation only
	// checks non-empty content and deterministic results.
	largeDoc := Commit{
		DomainID: "d",
		Docs:     []DocPart{{Kind: DocTranscript, Content: []byte(strings.Repeat("line\n", 1<<18))}},
	}
	if err := ValidateCommit(largeDoc); err != nil {
		t.Fatalf("large doc content rejected: %v", err)
	}
	if err := ValidateCommit(largeDoc); err != nil {
		t.Fatalf("large doc validation not deterministic: %v", err)
	}
}

var (
	propDocKinds   = []DocKind{DocMeta, DocSegments, DocTranscript, DocSummary, DocMinutes, DocRecap, DocMeeting}
	propAssetKinds = []AssetKind{AssetImage, AssetFile, AssetAudio}
	propBooks      = []BookName{BookPhotos, BookArtifacts, BookMeeting}
	propMIMEs      = []string{
		"image/png", "image/jpeg", "image/jpeg; charset=utf-8", "image/webp",
		"application/pdf", "application/octet-stream", "text/plain; charset=utf-8", "audio/mp4",
	}
	propTokenChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-"
	propHexChars   = "0123456789abcdefABCDEF"
	oversizedAsset = make([]byte, MaxAssetBytes+1)
)

func propToken(r *rand.Rand, minLen, maxLen int) string {
	n := minLen + r.Intn(maxLen-minLen+1)
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteByte(propTokenChars[r.Intn(len(propTokenChars))])
	}
	s := b.String()
	if s == "." || s == ".." {
		return "a" + s
	}
	return s
}

func propBytes(r *rand.Rand, minLen, maxLen int) []byte {
	n := minLen + r.Intn(maxLen-minLen+1)
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Intn(256))
	}
	return b
}

func propHex(r *rand.Rand, n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteByte(propHexChars[r.Intn(len(propHexChars))])
	}
	return b.String()
}

func propCommit(r *rand.Rand) Commit {
	c := Commit{
		DomainID:     DomainID(propToken(r, 1, 40)),
		BaseRevision: int64(r.Intn(10)),
	}
	if r.Intn(2) == 0 {
		c.IdempotencyKey = propToken(r, 0, 32)
	}
	for i := 0; i < r.Intn(5); i++ {
		p := DocPart{
			Kind:     propDocKinds[r.Intn(len(propDocKinds))],
			Content:  propBytes(r, 1, 32),
			Revision: int64(r.Intn(6)),
		}
		if r.Intn(2) == 0 {
			p.Name = propToken(r, 1, 12)
		}
		c.Docs = append(c.Docs, p)
	}
	for i := 0; i < r.Intn(4); i++ {
		c.DeleteDocs = append(c.DeleteDocs, propDocKinds[r.Intn(len(propDocKinds))])
	}
	for i := 0; i < r.Intn(4); i++ {
		a := AssetPut{
			ID:   AssetID("a" + string(rune('a'+i)) + propToken(r, 1, 20)),
			Kind: propAssetKinds[r.Intn(len(propAssetKinds))],
			MIME: propMIMEs[r.Intn(len(propMIMEs))],
			Data: propBytes(r, 1, 64),
		}
		if r.Intn(2) == 0 {
			a.SHA256 = propHex(r, 64)
		}
		c.Assets = append(c.Assets, a)
	}
	for i := 0; i < r.Intn(3); i++ {
		c.ReplaceBooks = append(c.ReplaceBooks, BookPatch{
			Book:     propBooks[r.Intn(len(propBooks))],
			Revision: int64(r.Intn(6)),
			Data:     []byte(`{"n":` + string(rune('0'+r.Intn(10))) + `}`),
		})
	}
	return c
}

// TestValidateCommitPropertiesAcrossSeeds drives ValidateCommit with 16
// deterministic seeds over generated commits, one round-robin mutation per
// iteration. It checks deterministic verdicts, non-mutation of inputs, exact
// error field prefixes, and anti-vacuity coverage of every acceptance and
// rejection branch.
func TestValidateCommitPropertiesAcrossSeeds(t *testing.T) {
	const seeds = 16
	const perSeed = 200
	const categories = 23

	type category struct {
		name   string
		prefix string
		apply  func(*rand.Rand, *Commit)
	}
	cats := []category{
		{"valid", "", func(r *rand.Rand, c *Commit) {}},
		{"bad domain", "domain_id", func(r *rand.Rand, c *Commit) { c.DomainID = "../evil" }},
		{"long key", "idempotency_key", func(r *rand.Rand, c *Commit) {
			c.IdempotencyKey = strings.Repeat("k", MaxIdempotencyKeyLen+1)
		}},
		{"control key", "idempotency_key", func(r *rand.Rand, c *Commit) { c.IdempotencyKey = "a\nb" }},
		{"negative base", "base_revision", func(r *rand.Rand, c *Commit) { c.BaseRevision = -1 }},
		{"too many docs", "docs", func(r *rand.Rand, c *Commit) {
			c.Docs = make([]DocPart, MaxDocParts+1)
			for i := range c.Docs {
				c.Docs[i] = DocPart{Kind: DocMeta, Content: []byte("x")}
			}
		}},
		{"bad doc kind", "docs[", func(r *rand.Rand, c *Commit) {
			c.Docs = append(c.Docs, DocPart{Kind: "future", Content: []byte("x")})
		}},
		{"empty doc content", "docs[", func(r *rand.Rand, c *Commit) {
			if len(c.Docs) == 0 {
				c.Docs = append(c.Docs, DocPart{Kind: DocMeta})
			}
			c.Docs[0].Content = nil
		}},
		{"negative doc revision", "docs[", func(r *rand.Rand, c *Commit) {
			if len(c.Docs) == 0 {
				c.Docs = append(c.Docs, DocPart{Kind: DocMeta, Content: []byte("x")})
			}
			c.Docs[0].Revision = -1
		}},
		{"bad doc name", "docs[", func(r *rand.Rand, c *Commit) {
			if len(c.Docs) == 0 {
				c.Docs = append(c.Docs, DocPart{Kind: DocMeta, Content: []byte("x")})
			}
			c.Docs[0].Name = "../x"
		}},
		{"too many delete docs", "delete_docs", func(r *rand.Rand, c *Commit) {
			c.DeleteDocs = make([]DocKind, MaxDocParts+1)
			for i := range c.DeleteDocs {
				c.DeleteDocs[i] = DocSummary
			}
		}},
		{"bad delete kind", "delete_docs[", func(r *rand.Rand, c *Commit) {
			c.DeleteDocs = append(c.DeleteDocs, DocKind("future"))
		}},
		{"bad asset id", "assets[", func(r *rand.Rand, c *Commit) {
			if len(c.Assets) == 0 {
				c.Assets = append(c.Assets, validAssetPut())
			}
			c.Assets[0].ID = "../x"
		}},
		{"bad asset kind", "assets[", func(r *rand.Rand, c *Commit) {
			if len(c.Assets) == 0 {
				c.Assets = append(c.Assets, validAssetPut())
			}
			c.Assets[0].Kind = "video"
		}},
		{"bad mime", "assets[", func(r *rand.Rand, c *Commit) {
			if len(c.Assets) == 0 {
				c.Assets = append(c.Assets, validAssetPut())
			}
			c.Assets[0].MIME = "image/png\n"
		}},
		{"empty asset data", "assets[", func(r *rand.Rand, c *Commit) {
			if len(c.Assets) == 0 {
				c.Assets = append(c.Assets, validAssetPut())
			}
			c.Assets[0].Data = nil
		}},
		{"oversized asset data", "assets[", func(r *rand.Rand, c *Commit) {
			if len(c.Assets) == 0 {
				c.Assets = append(c.Assets, validAssetPut())
			}
			c.Assets[0].Data = oversizedAsset
		}},
		{"bad sha256", "assets[", func(r *rand.Rand, c *Commit) {
			if len(c.Assets) == 0 {
				c.Assets = append(c.Assets, validAssetPut())
			}
			c.Assets[0].SHA256 = "xyz"
		}},
		{"duplicate asset id", "assets[", func(r *rand.Rand, c *Commit) {
			if len(c.Assets) == 0 {
				c.Assets = append(c.Assets, validAssetPut())
			}
			dup := c.Assets[0]
			dup.Kind = AssetFile
			dup.MIME = "application/pdf"
			c.Assets = append(c.Assets, dup)
		}},
		{"bad book name", "replace_books[", func(r *rand.Rand, c *Commit) {
			if len(c.ReplaceBooks) == 0 {
				c.ReplaceBooks = append(c.ReplaceBooks, BookPatch{Book: BookPhotos, Data: []byte("{}")})
			}
			c.ReplaceBooks[len(c.ReplaceBooks)-1].Book = "diary"
		}},
		{"negative book revision", "replace_books[", func(r *rand.Rand, c *Commit) {
			if len(c.ReplaceBooks) == 0 {
				c.ReplaceBooks = append(c.ReplaceBooks, BookPatch{Book: BookPhotos, Data: []byte("{}")})
			}
			c.ReplaceBooks[len(c.ReplaceBooks)-1].Revision = -1
		}},
		{"empty book data", "replace_books[", func(r *rand.Rand, c *Commit) {
			if len(c.ReplaceBooks) == 0 {
				c.ReplaceBooks = append(c.ReplaceBooks, BookPatch{Book: BookPhotos})
			}
			c.ReplaceBooks[len(c.ReplaceBooks)-1].Data = nil
		}},
		{"over-long domain", "domain_id", func(r *rand.Rand, c *Commit) {
			c.DomainID = DomainID(strings.Repeat("d", MaxAssetIDLen+1))
		}},
	}
	if len(cats) != categories {
		t.Fatalf("test setup: %d categories, want %d", len(cats), categories)
	}

	accepted := 0
	rejected := 0
	hit := make([]int, len(cats))
	seenDocKinds := map[DocKind]int{}
	seenAssetKinds := map[AssetKind]int{}
	seenBooks := map[BookName]int{}
	seenFields := map[string]int{}
	distinctJSON := map[string]bool{}

	for seed := int64(1); seed <= seeds; seed++ {
		r := rand.New(rand.NewSource(seed))
		for i := 0; i < perSeed; i++ {
			c := propCommit(r)
			ci := (i + int(seed)) % len(cats)
			cats[ci].apply(r, &c)
			hit[ci]++

			var before []byte
			if cats[ci].name != "oversized asset data" {
				var err error
				before, err = json.Marshal(c)
				if err != nil {
					t.Fatalf("seed %d iter %d: marshal generated commit: %v", seed, i, err)
				}
			}
			verdict1 := ValidateCommit(c)
			verdict2 := ValidateCommit(c)
			if cats[ci].name == "oversized asset data" {
				if len(c.Assets[0].Data) != MaxAssetBytes+1 {
					t.Fatalf("seed %d iter %d: ValidateCommit mutated oversized asset data", seed, i)
				}
			} else {
				after, err := json.Marshal(c)
				if err != nil {
					t.Fatalf("seed %d iter %d: re-marshal commit: %v", seed, i, err)
				}
				if string(before) != string(after) {
					t.Fatalf("seed %d iter %d: ValidateCommit mutated its input", seed, i)
				}
			}
			if (verdict1 == nil) != (verdict2 == nil) {
				t.Fatalf("seed %d iter %d: non-deterministic verdict: %v vs %v", seed, i, verdict1, verdict2)
			}

			if cats[ci].name == "valid" {
				if verdict1 != nil {
					t.Fatalf("seed %d iter %d: valid generated commit rejected: %v\ncommit=%s", seed, i, verdict1, before)
				}
				accepted++
				distinctJSON[string(before)] = true
				for _, p := range c.Docs {
					seenDocKinds[p.Kind]++
				}
				for _, a := range c.Assets {
					seenAssetKinds[a.Kind]++
				}
				for _, b := range c.ReplaceBooks {
					seenBooks[b.Book]++
				}
				// Round-trip JSON and confirm the decoded value validates the same.
				var decoded Commit
				if err := json.Unmarshal(before, &decoded); err != nil {
					t.Fatalf("seed %d iter %d: unmarshal valid commit: %v", seed, i, err)
				}
				if err := ValidateCommit(decoded); err != nil {
					t.Fatalf("seed %d iter %d: round-tripped valid commit rejected: %v", seed, i, err)
				}
				continue
			}

			rejected++
			if verdict1 == nil {
				t.Fatalf("seed %d iter %d: category %q accepted, want rejection", seed, i, cats[ci].name)
			}
			var ke *Error
			if !errors.As(verdict1, &ke) {
				t.Fatalf("seed %d iter %d: category %q error = %T, want *Error", seed, i, cats[ci].name, verdict1)
			}
			if ke.Code != CodeInvalidParams {
				t.Fatalf("seed %d iter %d: category %q code = %q, want invalid_params", seed, i, cats[ci].name, ke.Code)
			}
			if ke.Message == "" {
				t.Fatalf("seed %d iter %d: category %q error has empty message", seed, i, cats[ci].name)
			}
			if !strings.HasPrefix(ke.Field, cats[ci].prefix) {
				t.Fatalf("seed %d iter %d: category %q field = %q, want prefix %q", seed, i, cats[ci].name, ke.Field, cats[ci].prefix)
			}
			if ErrorCodeOf(verdict1) != CodeInvalidParams {
				t.Fatalf("seed %d iter %d: ErrorCodeOf = %q", seed, i, ErrorCodeOf(verdict1))
			}
			if !strings.Contains(verdict1.Error(), string(CodeInvalidParams)) || !strings.Contains(verdict1.Error(), ke.Field) {
				t.Fatalf("seed %d iter %d: error text %q lacks code or field", seed, i, verdict1.Error())
			}
			root := ke.Field
			if idx := strings.IndexByte(root, '.'); idx >= 0 {
				root = root[:idx]
			}
			if idx := strings.IndexByte(root, '['); idx >= 0 {
				root = root[:idx]
			}
			seenFields[root]++
		}
	}

	// Anti-vacuity gates: every branch must have been exercised, with both
	// accepted and rejected outcomes well represented.
	if accepted < 100 {
		t.Fatalf("anti-vacuity: only %d accepted commits across %d seeds", accepted, seeds)
	}
	if rejected < seeds*perSeed/2 {
		t.Fatalf("anti-vacuity: only %d rejected commits across %d seeds", rejected, seeds)
	}
	for i, c := range cats {
		if hit[i] == 0 {
			t.Fatalf("anti-vacuity: category %q was never exercised", c.name)
		}
	}
	for _, k := range propDocKinds {
		if seenDocKinds[k] == 0 {
			t.Fatalf("anti-vacuity: doc kind %q never appeared in accepted commits", k)
		}
	}
	for _, k := range propAssetKinds {
		if seenAssetKinds[k] == 0 {
			t.Fatalf("anti-vacuity: asset kind %q never appeared in accepted commits", k)
		}
	}
	for _, b := range propBooks {
		if seenBooks[b] == 0 {
			t.Fatalf("anti-vacuity: book %q never appeared in accepted commits", b)
		}
	}
	for _, root := range []string{"domain_id", "idempotency_key", "base_revision", "docs", "delete_docs", "assets", "replace_books"} {
		if seenFields[root] == 0 {
			t.Fatalf("anti-vacuity: error field root %q never produced", root)
		}
	}
	if len(distinctJSON) < accepted/2 {
		t.Fatalf("anti-vacuity: generated commits are not diverse (%d distinct JSON of %d accepted)", len(distinctJSON), accepted)
	}

	// Witness gate: the validation predicate must accept a known good commit
	// and reject a known bad one, so the property above cannot pass vacuously.
	if err := ValidateCommit(validCommit()); err != nil {
		t.Fatalf("witness good commit rejected: %v", err)
	}
	if err := ValidateCommit(Commit{}); err == nil {
		t.Fatal("witness empty commit accepted")
	}
	if len(propHex(rand.New(rand.NewSource(1)), 64)) != 64 {
		t.Fatal("hex generator witness is malformed")
	}
	if _, err := hex.DecodeString(propHex(rand.New(rand.NewSource(2)), 64)); err != nil {
		t.Fatalf("hex generator produced non-hex: %v", err)
	}
}
