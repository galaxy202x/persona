package mailwire

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"sort"
	"strings"
	"testing"
)

var propMailPieces = []string{
	"acc", "mail", "Sent", "Archive", "INBOX", "inbox", "InBoX", ":m:", "/", "\\", " ",
	"\t", "\n", "\x00", "\x1f", "\x7f", "\u4e2d\u6587", "\u5f52\u6863", "\u00e9",
	"\u00a0", "\u3000", "\u202e", "\u2066", "\u200f", "\u200b", "\U0001F600",
	"Re: ", "Fwd: ", "\u56de\u590d\uff1a", "[tag]", "[team] ",
}

func propMailString(r *rand.Rand, minPieces, maxPieces int) string {
	n := minPieces + r.Intn(maxPieces-minPieces+1)
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString(propMailPieces[r.Intn(len(propMailPieces))])
	}
	return b.String()
}

func propASCIIWord(r *rand.Rand) string {
	const alpha = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	n := 1 + r.Intn(10)
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteByte(alpha[r.Intn(len(alpha))])
	}
	return b.String()
}

func hasNonASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return true
		}
	}
	return false
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func isRawURLBase64(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func hasControlOrSpace(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}

// TestFolderKeyPropertiesAcrossSeeds checks the folder key encoding across 16
// deterministic seeds: INBOX case folding, injective base64 suffixes, delimiter
// safety and case sensitivity of non-INBOX names.
func TestFolderKeyPropertiesAcrossSeeds(t *testing.T) {
	const seeds = 16
	const perSeed = 200

	inboxVariants := 0
	nonInbox := 0
	withDelimiter := 0
	withUnicode := 0
	withControl := 0
	distinct := map[string]bool{}

	for seed := int64(1); seed <= seeds; seed++ {
		r := rand.New(rand.NewSource(seed))
		for i := 0; i < perSeed; i++ {
			account := "acc-" + propASCIIWord(r)
			if r.Intn(4) == 0 {
				account = propMailString(r, 1, 3)
			}

			var mailbox string
			isInbox := r.Intn(5) == 0
			if isInbox {
				variants := []string{"", "INBOX", "inbox", "InBoX", "Inbox"}
				mailbox = variants[r.Intn(len(variants))]
			} else {
				mailbox = propMailString(r, 1, 4)
				if mailbox == "" || strings.EqualFold(mailbox, "INBOX") {
					mailbox = "x" + mailbox
				}
			}

			key1 := FolderKey(account, mailbox)
			key2 := FolderKey(account, mailbox)
			if key1 != key2 {
				t.Fatalf("seed %d iter %d: FolderKey not deterministic", seed, i)
			}
			distinct[key1] = true

			if mailbox == "" || strings.EqualFold(mailbox, "INBOX") {
				inboxVariants++
				if key1 != account {
					t.Fatalf("seed %d iter %d: INBOX mailbox %q key = %q, want account %q", seed, i, mailbox, key1, account)
				}
				if key1 != FolderKey(account, "") {
					t.Fatalf("seed %d iter %d: INBOX variant differs from empty mailbox key", seed, i)
				}
				continue
			}

			nonInbox++
			prefix := account + ":m:"
			if !strings.HasPrefix(key1, prefix) {
				t.Fatalf("seed %d iter %d: key %q lacks prefix %q", seed, i, key1, prefix)
			}
			suffix := key1[len(prefix):]
			if suffix == "" || !isRawURLBase64(suffix) || hasControlOrSpace(suffix) {
				t.Fatalf("seed %d iter %d: suffix %q is not a safe raw-URL base64 token", seed, i, suffix)
			}
			decoded, err := base64.RawURLEncoding.DecodeString(suffix)
			if err != nil || string(decoded) != mailbox {
				t.Fatalf("seed %d iter %d: suffix %q decoded to %q (%v), want %q", seed, i, suffix, decoded, err, mailbox)
			}
			if key1 == account {
				t.Fatalf("seed %d iter %d: non-INBOX mailbox %q collided with INBOX key", seed, i, mailbox)
			}
			if strings.ContainsAny(mailbox, ":m:/\\") {
				withDelimiter++
			}
			if hasNonASCII(mailbox) {
				withUnicode++
			}
			if hasControlOrSpace(mailbox) {
				withControl++
			}
		}
	}

	// Case sensitivity witness for non-INBOX names.
	if FolderKey("acc-1", "Sent") == FolderKey("acc-1", "sent") {
		t.Fatal("non-INBOX folder keys must stay case-sensitive")
	}
	// Delimiter injection witness: a mailbox containing the separator text must
	// still decode to itself.
	mailbox := "Work:m:/2026/\u5f52\u6863"
	key := FolderKey("acc-1", mailbox)
	suffix := strings.TrimPrefix(key, "acc-1:m:")
	decoded, err := base64.RawURLEncoding.DecodeString(suffix)
	if err != nil || string(decoded) != mailbox {
		t.Fatalf("delimiter mailbox decode = %q (%v), want %q", decoded, err, mailbox)
	}

	if inboxVariants < 100 || nonInbox < 500 {
		t.Fatalf("anti-vacuity: inbox=%d nonInbox=%d", inboxVariants, nonInbox)
	}
	if withDelimiter == 0 || withUnicode == 0 || withControl == 0 {
		t.Fatalf("anti-vacuity: delimiter=%d unicode=%d control=%d", withDelimiter, withUnicode, withControl)
	}
	if len(distinct) < 500 {
		t.Fatalf("anti-vacuity: only %d distinct folder keys", len(distinct))
	}
}

// stripPropertyOK is the predicate checked on generated subjects; the witness
// test below confirms it rejects a deliberately wrong result.
func stripPropertyOK(in, out string) bool {
	return strings.HasSuffix(in, out) && len(out) <= len(in) && StripSubjectPrefix(out) == out
}

// TestStripSubjectPrefixPropertiesAcrossSeeds checks idempotence, suffix
// preservation, tag length boundaries, structured prefix composition and large
// inputs across 16 deterministic seeds.
func TestStripSubjectPrefixPropertiesAcrossSeeds(t *testing.T) {
	const seeds = 16
	const perSeed = 300

	changed := 0
	unchanged := 0
	emptyOut := 0
	structured := 0
	distinctIn := map[string]bool{}

	prefixes := []string{
		"Re: ", "RE: ", "re :  ", "Fwd: ", "Fw: ", "fw: ", "AW:", "aw : ",
		"\u56de\u590d\uff1a", "\u7b54\u590d: ", "\u8f6c\u53d1\uff1a ", "\tRe:\n", "[tag]", "[team] ", "[eng-list]  ",
		"[012345678901234567890123456789]",
	}
	topics := []string{
		"Topic 42", "Weekly sync", "Release checklist", "x",
		"\u9879\u76ee\u8fdb\u5ea6", "\u4e2d\u6587\u4e3b\u9898", "\U0001F600 emoji",
	}
	spaces := []string{"", " ", "  ", "\t", "\n"}

	for seed := int64(1); seed <= seeds; seed++ {
		r := rand.New(rand.NewSource(seed))
		for i := 0; i < perSeed; i++ {
			s := propMailString(r, 0, 8)
			distinctIn[s] = true
			out := StripSubjectPrefix(s)
			if out != StripSubjectPrefix(s) {
				t.Fatalf("seed %d iter %d: StripSubjectPrefix not deterministic for %q", seed, i, s)
			}
			if !stripPropertyOK(s, out) {
				t.Fatalf("seed %d iter %d: property failed for %q -> %q (idem=%q)", seed, i, s, out, StripSubjectPrefix(out))
			}
			if out == s {
				unchanged++
			} else {
				changed++
			}
			if out == "" && s != "" {
				emptyOut++
			}

			// Structured composition: any run of known prefixes in front of a
			// plain topic must be removed completely.
			if i%3 == 0 {
				topic := topics[r.Intn(len(topics))]
				var b strings.Builder
				b.WriteString(spaces[r.Intn(len(spaces))])
				n := 1 + r.Intn(6)
				for j := 0; j < n; j++ {
					b.WriteString(prefixes[r.Intn(len(prefixes))])
					if r.Intn(2) == 0 {
						b.WriteString(spaces[r.Intn(len(spaces))])
					}
				}
				composed := b.String() + topic
				if got := StripSubjectPrefix(composed); got != topic {
					t.Fatalf("seed %d iter %d: composed %q stripped to %q, want %q", seed, i, composed, got, topic)
				}
				if composed == topic {
					t.Fatalf("seed %d iter %d: structured composition did not add a prefix", seed, i)
				}
				structured++
			}
		}
	}

	// Tag length boundary: 1..30 stripped, 31+ preserved.
	boundaryStripped := 0
	boundaryPreserved := 0
	for n := 1; n <= 40; n++ {
		subject := "[" + strings.Repeat("a", n) + "] Topic"
		want := "Topic"
		if n > 30 {
			want = subject
		}
		if got := StripSubjectPrefix(subject); got != want {
			t.Errorf("tag length %d: StripSubjectPrefix = %q, want %q", n, got, want)
		}
		if n <= 30 {
			boundaryStripped++
		} else {
			boundaryPreserved++
		}
	}

	// Large inputs stay linear and bounded without stack growth.
	largePrefixes := strings.Repeat("Re: ", 1<<14) + "Topic"
	if got := StripSubjectPrefix(largePrefixes); got != "Topic" {
		t.Fatalf("large prefix chain = %q, want Topic", got)
	}
	largeTags := strings.Repeat("[a] ", 1<<14) + "Topic"
	if got := StripSubjectPrefix(largeTags); got != "Topic" {
		t.Fatalf("large tag chain = %q, want Topic", got)
	}
	largeUnmatched := "[" + strings.Repeat("a", 1<<16) + "] Topic"
	if got := StripSubjectPrefix(largeUnmatched); got != largeUnmatched {
		t.Fatalf("large unmatched tag changed length %d -> %d", len(largeUnmatched), len(got))
	}

	// Witness gate: the predicate must reject a wrong output and a wrong
	// idempotence claim.
	if stripPropertyOK("Re: Topic", "Topic ") {
		t.Fatal("witness: suffix predicate accepted a non-suffix output")
	}
	if stripPropertyOK("Re: Topic", "Re: Topic") {
		t.Fatal("witness: predicate accepted a result that still carries a prefix")
	}
	if !stripPropertyOK("Re: Topic", "Topic") {
		t.Fatal("witness: predicate rejected the known good output")
	}

	if changed == 0 || unchanged == 0 || emptyOut == 0 {
		t.Fatalf("anti-vacuity: changed=%d unchanged=%d empty=%d", changed, unchanged, emptyOut)
	}
	if structured < seeds*perSeed/6 {
		t.Fatalf("anti-vacuity: only %d structured prefix cases", structured)
	}
	if boundaryStripped == 0 || boundaryPreserved == 0 {
		t.Fatalf("anti-vacuity: boundary stripped=%d preserved=%d", boundaryStripped, boundaryPreserved)
	}
	if len(distinctIn) < 200 {
		t.Fatalf("anti-vacuity: only %d distinct generated subjects", len(distinctIn))
	}
}

// TestThreadKeyPropertiesAcrossSeeds checks thread key stability under case,
// whitespace and reply-prefix transforms, sender fallback behavior and key
// formatting across 16 deterministic seeds.
func TestThreadKeyPropertiesAcrossSeeds(t *testing.T) {
	const seeds = 16
	const perSeed = 200

	variantChecks := 0
	variantDifferent := 0
	fallbackCases := 0
	unicodeCases := 0
	distinctKeys := map[string]bool{}

	emptyHash := sha1.Sum(nil)
	wantEmpty := hex.EncodeToString(emptyHash[:6])

	for seed := int64(1); seed <= seeds; seed++ {
		r := rand.New(rand.NewSource(seed))
		for i := 0; i < perSeed; i++ {
			base := "Topic " + propASCIIWord(r)
			sender := "user-" + propASCIIWord(r) + "@example.com"
			baseKey := ThreadKey(base, sender)
			if len(baseKey) != 12 || !isLowerHex(baseKey) {
				t.Fatalf("seed %d iter %d: ThreadKey(%q) = %q, want 12 lowercase hex chars", seed, i, base, baseKey)
			}
			distinctKeys[baseKey] = true
			if ThreadKey(base, sender) != baseKey {
				t.Fatalf("seed %d iter %d: ThreadKey not deterministic", seed, i)
			}
			if ThreadKey(base, "other@example.com") != baseKey || ThreadKey(base, "") != baseKey {
				t.Fatalf("seed %d iter %d: sender affected non-empty subject key", seed, i)
			}

			// Prefix + case + whitespace transform must produce the same key
			// while differing from the base text.
			pre := []string{"", "Re: ", "  Fwd: [team]  ", "\t\u56de\u590d\uff1a", "AW: Fw: "}
			variant := pre[r.Intn(len(pre))] + strings.ToUpper(base) + strings.Repeat(" ", 1+r.Intn(3))
			variantChecks++
			if variant != base {
				variantDifferent++
			}
			if got := ThreadKey(variant, "bob@example.com"); got != baseKey {
				t.Fatalf("seed %d iter %d: variant %q key = %q, want %q", seed, i, variant, got, baseKey)
			}

			// Extra internal whitespace collapses to the same key.
			spaced := strings.ReplaceAll(base, " ", strings.Repeat(" \t\n", 1+r.Intn(3)))
			if got := ThreadKey(spaced, sender); got != baseKey {
				t.Fatalf("seed %d iter %d: spaced %q key = %q, want %q", seed, i, spaced, got, baseKey)
			}

			// Unicode subject: deterministic 12-hex key, lowercasing invariant.
			uni := propMailString(r, 1, 4) + propASCIIWord(r)
			uniKey := ThreadKey(uni, "")
			if len(uniKey) != 12 || !isLowerHex(uniKey) {
				t.Fatalf("seed %d iter %d: unicode key %q is malformed", seed, i, uniKey)
			}
			if got := ThreadKey(strings.ToLower(uni), ""); got != uniKey {
				t.Fatalf("seed %d iter %d: lowercased unicode subject changed key", seed, i)
			}
			if ThreadKey(uni, "") != uniKey {
				t.Fatalf("seed %d iter %d: unicode key not deterministic", seed, i)
			}
			unicodeCases++

			// Subjectless messages group by normalized sender when known.
			prefixOnly := []string{"", "Re: ", "  Fwd:  ", "\u56de\u590d\uff1a", "Re: Fwd: [tag] "}[r.Intn(5)]
			senderKey := ThreadKey("", sender)
			if got := ThreadKey(prefixOnly, sender); got != senderKey {
				t.Fatalf("seed %d iter %d: subjectless %q key = %q, want sender key %q", seed, i, prefixOnly, got, senderKey)
			}
			if got := ThreadKey("", "  "+strings.ToUpper(sender)+" \t"); got != senderKey {
				t.Fatalf("seed %d iter %d: sender normalization changed key", seed, i)
			}
			if got := ThreadKey(prefixOnly, ""); got != wantEmpty {
				t.Fatalf("seed %d iter %d: empty sender key = %q, want %q", seed, i, got, wantEmpty)
			}
			if got := ThreadKey(prefixOnly, "   \t\n"); got != wantEmpty {
				t.Fatalf("seed %d iter %d: whitespace sender key = %q, want %q", seed, i, got, wantEmpty)
			}
			if senderKey == wantEmpty {
				t.Fatalf("seed %d iter %d: non-empty sender produced empty-string hash", seed, i)
			}
			fallbackCases++
		}
	}

	// Literal subject namespace cannot collide with the sender fallback.
	senderKey := ThreadKey("", "alice@example.com")
	if literal := ThreadKey("from:alice@example.com", ""); literal == senderKey {
		t.Fatal("literal subject collided with sender fallback namespace")
	}
	if ThreadKey("", "alice@example.com") == ThreadKey("", "bob@example.com") {
		t.Fatal("different senders with empty subject share a key")
	}

	// Large subject and sender stay bounded and fast.
	largeSubject := strings.Repeat("word ", 1<<13) + propASCIIWord(rand.New(rand.NewSource(1)))
	largeKey := ThreadKey(largeSubject, strings.Repeat("a", 1<<13)+"@example.com")
	if len(largeKey) != 12 || !isLowerHex(largeKey) {
		t.Fatalf("large subject key = %q", largeKey)
	}

	if variantChecks == 0 || variantDifferent < variantChecks/2 {
		t.Fatalf("anti-vacuity: variantChecks=%d variantDifferent=%d", variantChecks, variantDifferent)
	}
	if fallbackCases < 100 || unicodeCases < 100 {
		t.Fatalf("anti-vacuity: fallback=%d unicode=%d", fallbackCases, unicodeCases)
	}
	if len(distinctKeys) < 200 {
		t.Fatalf("anti-vacuity: only %d distinct thread keys", len(distinctKeys))
	}
	// Witness gate: a malformed key fails the format check.
	if isLowerHex("ABCDEF") || isLowerHex("xyz") || !isLowerHex("abc012") {
		t.Fatal("witness: hex format check is not discriminating")
	}
}

// TestReceiptPropertiesAcrossSeeds checks id precedence, deterministic
// SHA-256 fallback, field-boundary collision resistance and large inputs.
func TestReceiptPropertiesAcrossSeeds(t *testing.T) {
	const seeds = 16
	const perSeed = 200

	idCases := 0
	hashCases := 0
	fieldChangeCases := 0
	boundaryPairs := 0
	distinct := map[string]bool{}

	for seed := int64(1); seed <= seeds; seed++ {
		r := rand.New(rand.NewSource(seed))
		for i := 0; i < perSeed; i++ {
			from := propMailString(r, 0, 3)
			date := propMailString(r, 0, 2)
			subject := propMailString(r, 0, 3)
			snippet := propMailString(r, 0, 3)

			if r.Intn(3) == 0 {
				id := propMailString(r, 1, 2) + propASCIIWord(r)
				got := Receipt(id, from, date, subject, snippet)
				if got != "id:"+id {
					t.Fatalf("seed %d iter %d: Receipt with id = %q, want id:%s", seed, i, got, id)
				}
				if Receipt(id, "other", "other", "other", "other") != got {
					t.Fatalf("seed %d iter %d: id precedence changed with other fields", seed, i)
				}
				distinct[got] = true
				idCases++
				continue
			}

			got := Receipt("", from, date, subject, snippet)
			sum := sha256.Sum256([]byte(from + "\x00" + date + "\x00" + subject + "\x00" + snippet))
			want := fmt.Sprintf("hash:%x", sum)
			if got != want {
				t.Fatalf("seed %d iter %d: fallback receipt = %q, want %q", seed, i, got, want)
			}
			if len(got) != len("hash:")+64 || !isLowerHex(got[len("hash:"):]) {
				t.Fatalf("seed %d iter %d: malformed fallback receipt %q", seed, i, got)
			}
			if got != Receipt("", from, date, subject, snippet) {
				t.Fatalf("seed %d iter %d: fallback receipt not deterministic", seed, i)
			}
			distinct[got] = true
			hashCases++

			// Changing exactly one field must change the fallback receipt.
			alt := snippet + "x"
			if Receipt("", from, date, subject, alt) == got {
				t.Fatalf("seed %d iter %d: changing snippet did not change receipt", seed, i)
			}
			fieldChangeCases++

			// Field-boundary resistance: two different splits of one NUL-free
			// string produce distinct tuples and must not collide.
			joined := propASCIIWord(r) + propASCIIWord(r) + propASCIIWord(r)
			for len(joined) < 4 {
				joined += "xyz"
			}
			last := len(joined) - 1
			a := Receipt("", joined[:1], joined[1:2], joined[2:last], joined[last:])
			b := Receipt("", joined[:1], joined[1:3], joined[3:last], joined[last:])
			if a == b {
				t.Fatalf("seed %d iter %d: distinct field splits collided: %q", seed, i, a)
			}
			boundaryPairs++
		}
	}

	// Large fields stay bounded in output length.
	big := strings.Repeat("x", 1<<15)
	large := Receipt("", big, big, big, big)
	if len(large) != len("hash:")+64 || !isLowerHex(large[len("hash:"):]) {
		t.Fatalf("large fallback receipt = %q", large)
	}
	if large != Receipt("", big, big, big, big) {
		t.Fatal("large fallback receipt not deterministic")
	}
	largeID := strings.Repeat("i", 1<<15)
	if got := Receipt(largeID, big, big, big, big); got != "id:"+largeID {
		t.Fatalf("large id receipt length = %d, want %d", len(got), len("id:")+len(largeID))
	}

	// Witness gate: the receipt format check distinguishes id and hash forms.
	if Receipt("id-1", "", "", "", "") == Receipt("", "", "", "", "") {
		t.Fatal("witness: id form collided with hash form")
	}
	if Receipt("", "a", "b", "c", "d") == Receipt("", "a", "b", "c", "e") {
		t.Fatal("witness: single-field change kept the same receipt")
	}

	if idCases < 100 || hashCases < 100 {
		t.Fatalf("anti-vacuity: id=%d hash=%d", idCases, hashCases)
	}
	if fieldChangeCases < 100 || boundaryPairs < 100 {
		t.Fatalf("anti-vacuity: fieldChange=%d boundaryPairs=%d", fieldChangeCases, boundaryPairs)
	}
	if len(distinct) < 500 {
		t.Fatalf("anti-vacuity: only %d distinct receipts", len(distinct))
	}
}

type propReplayItem struct {
	uid uint32
	id  string
	seq int
}

func propReplayReceipt(m propReplayItem) string {
	return Receipt(m.id, "", "", "", "")
}

// TestWithoutReplaysPropertiesAcrossSeeds checks replay filtering preserves
// order, never mutates its input, honors the fast path and filters every
// occurrence of a previous-generation receipt.
func TestWithoutReplaysPropertiesAcrossSeeds(t *testing.T) {
	const seeds = 16
	const perSeed = 120

	droppedTotal := 0
	keptTotal := 0
	emptyPrev := 0
	nonEmptyPrev := 0
	duplicateGroups := 0
	nilPages := 0
	distinctReceipts := map[string]bool{}

	for seed := int64(1); seed <= seeds; seed++ {
		r := rand.New(rand.NewSource(seed))
		for i := 0; i < perSeed; i++ {
			n := r.Intn(60)
			if i%20 == 0 {
				n = 0
			}
			var page []propReplayItem
			if n > 0 {
				page = make([]propReplayItem, n)
			} else {
				nilPages++
			}
			idPool := 1 + r.Intn(15)
			for j := range page {
				page[j] = propReplayItem{
					uid: uint32(j + 1),
					id:  fmt.Sprintf("m%d", r.Intn(idPool)),
					seq: j,
				}
				distinctReceipts[propReplayReceipt(page[j])] = true
			}
			orig := slices.Clone(page)

			var prev map[string]bool
			if r.Intn(4) == 0 {
				if r.Intn(2) == 0 {
					prev = nil
				} else {
					prev = map[string]bool{}
				}
				emptyPrev++
			} else {
				prev = map[string]bool{}
				for j := 0; j < idPool; j++ {
					if r.Intn(2) == 0 {
						prev[Receipt(fmt.Sprintf("m%d", j), "", "", "", "")] = r.Intn(4) != 0
					}
				}
				nonEmptyPrev++
			}

			expected := make([]propReplayItem, 0, len(page))
			for _, m := range page {
				if !prev[propReplayReceipt(m)] {
					expected = append(expected, m)
				}
			}

			if len(prev) == 0 {
				// Fast path must not call the receipt function.
				called := false
				got := WithoutReplays(page, prev, func(m propReplayItem) string {
					called = true
					return propReplayReceipt(m)
				})
				if called {
					t.Fatalf("seed %d iter %d: receipt func called on empty previous map", seed, i)
				}
				if !slices.Equal(got, page) {
					t.Fatalf("seed %d iter %d: fast path changed page", seed, i)
				}
			} else {
				got := WithoutReplays(page, prev, propReplayReceipt)
				if !slices.Equal(got, expected) {
					t.Fatalf("seed %d iter %d: WithoutReplays mismatch\n got %+v\nwant %+v", seed, i, got, expected)
				}
				if len(got) > 0 {
					// Returned slice is independent of the caller's page.
					got[0] = propReplayItem{uid: 999999, id: "mutated", seq: -1}
					if !slices.Equal(page, orig) {
						t.Fatalf("seed %d iter %d: mutating result changed input page", seed, i)
					}
				}
			}
			if !slices.Equal(page, orig) {
				t.Fatalf("seed %d iter %d: input page mutated", seed, i)
			}

			// Every occurrence of a filtered receipt must be dropped together.
			dropped := len(page) - len(expected)
			kept := len(expected)
			droppedTotal += dropped
			keptTotal += kept
			counts := map[string]int{}
			for _, m := range page {
				counts[propReplayReceipt(m)]++
			}
			for _, c := range counts {
				if c > 1 {
					duplicateGroups++
				}
			}
		}
	}

	// Witness gate: the expected-output builder must reject a wrong filter.
	witnessPage := []propReplayItem{{uid: 1, id: "a"}, {uid: 2, id: "b"}}
	witnessPrev := map[string]bool{"id:a": true}
	wantWitness := []propReplayItem{{uid: 2, id: "b"}}
	if !slices.Equal(WithoutReplays(witnessPage, witnessPrev, propReplayReceipt), wantWitness) {
		t.Fatal("witness: WithoutReplays did not drop the previous-generation item")
	}
	if got := WithoutReplays(witnessPage, nil, propReplayReceipt); !slices.Equal(got, witnessPage) {
		t.Fatal("witness: fast path unexpectedly dropped items")
	}

	if droppedTotal < 100 || keptTotal < 100 {
		t.Fatalf("anti-vacuity: dropped=%d kept=%d", droppedTotal, keptTotal)
	}
	if emptyPrev < 100 || nonEmptyPrev < 100 || nilPages == 0 {
		t.Fatalf("anti-vacuity: emptyPrev=%d nonEmptyPrev=%d nilPages=%d", emptyPrev, nonEmptyPrev, nilPages)
	}
	if duplicateGroups == 0 {
		t.Fatal("anti-vacuity: no duplicate receipt groups were exercised")
	}
	if len(distinctReceipts) < 10 {
		t.Fatalf("anti-vacuity: only %d distinct receipts generated", len(distinctReceipts))
	}
}

type propThreadItem struct {
	uid    uint32
	thread string
	tag    int
}

func propThreadOf(m propThreadItem) string { return m.thread }
func propUIDOf(m propThreadItem) uint32    { return m.uid }

// TestThreadsPropertiesAcrossSeeds checks grouping order, UID de-duplication,
// ascending order within a thread, input non-mutation, early cancellation and
// large page behavior across 16 deterministic seeds.
func TestThreadsPropertiesAcrossSeeds(t *testing.T) {
	const seeds = 16
	const perSeed = 120

	duplicateItems := 0
	multiThreadPages := 0
	emptyThreadKey := 0
	unsortedInputs := 0
	uidZero := 0
	uidMax := 0
	earlyStops := 0

	for seed := int64(1); seed <= seeds; seed++ {
		r := rand.New(rand.NewSource(seed))
		for i := 0; i < perSeed; i++ {
			n := r.Intn(40)
			page := make([]propThreadItem, n)
			threadPool := 1 + r.Intn(6)
			var seenUIDs []uint32
			for j := range page {
				var uid uint32
				switch {
				case j > 0 && r.Intn(5) == 0:
					uid = seenUIDs[r.Intn(len(seenUIDs))]
					duplicateItems++
				case j == 0 && i%7 == 0:
					uid = 0
					uidZero++
				case j == 1 && i%11 == 0:
					uid = math.MaxUint32
					uidMax++
				default:
					uid = uint32(r.Intn(1000) + 1)
				}
				seenUIDs = append(seenUIDs, uid)
				thread := fmt.Sprintf("t%d", r.Intn(threadPool))
				if r.Intn(10) == 0 {
					thread = ""
					emptyThreadKey++
				} else if r.Intn(8) == 0 {
					thread = propMailString(r, 1, 2)
				}
				page[j] = propThreadItem{uid: uid, thread: thread, tag: j}
			}
			orig := slices.Clone(page)

			// Independent reference grouping.
			type expectedGroup struct {
				key  string
				list []propThreadItem
			}
			groups := map[string][]propThreadItem{}
			var order []string
			seen := map[uint32]bool{}
			uniqueCount := 0
			for _, m := range page {
				if seen[m.uid] {
					continue
				}
				seen[m.uid] = true
				uniqueCount++
				if _, ok := groups[m.thread]; !ok {
					order = append(order, m.thread)
				}
				groups[m.thread] = append(groups[m.thread], m)
			}
			var expected []expectedGroup
			for _, key := range order {
				list := groups[key]
				sort.Slice(list, func(a, b int) bool { return list[a].uid < list[b].uid })
				expected = append(expected, expectedGroup{key: key, list: list})
			}

			var got []expectedGroup
			for key, list := range Threads(page, propThreadOf, propUIDOf) {
				got = append(got, expectedGroup{key: key, list: list})
			}
			if len(got) != len(expected) {
				t.Fatalf("seed %d iter %d: %d groups, want %d", seed, i, len(got), len(expected))
			}
			total := 0
			for k := range expected {
				if got[k].key != expected[k].key {
					t.Fatalf("seed %d iter %d: group %d key = %q, want %q", seed, i, k, got[k].key, expected[k].key)
				}
				if !slices.Equal(got[k].list, expected[k].list) {
					t.Fatalf("seed %d iter %d: group %q list mismatch\n got %+v\nwant %+v", seed, i, got[k].key, got[k].list, expected[k].list)
				}
				total += len(got[k].list)
				for j := 1; j < len(got[k].list); j++ {
					if got[k].list[j-1].uid >= got[k].list[j].uid {
						t.Fatalf("seed %d iter %d: group %q UIDs not strictly ascending", seed, i, got[k].key)
					}
				}
			}
			if total != uniqueCount {
				t.Fatalf("seed %d iter %d: total items %d != unique UIDs %d", seed, i, total, uniqueCount)
			}
			if !slices.Equal(page, orig) {
				t.Fatalf("seed %d iter %d: Threads mutated input page", seed, i)
			}
			if len(expected) > 1 {
				multiThreadPages++
			}
			// Detect unsorted input: some UID order out of ascending order.
			for j := 1; j < len(page); j++ {
				if page[j-1].uid > page[j].uid {
					unsortedInputs++
					break
				}
			}

			// Early cancellation yields only the prefix of groups seen.
			if len(expected) > 0 {
				stopAfter := 1 + r.Intn(len(expected))
				var produced []string
				Threads(page, propThreadOf, propUIDOf)(func(key string, list []propThreadItem) bool {
					produced = append(produced, key)
					return len(produced) < stopAfter
				})
				if len(produced) != stopAfter {
					t.Fatalf("seed %d iter %d: early stop produced %d keys, want %d", seed, i, len(produced), stopAfter)
				}
				for j := range produced {
					if produced[j] != expected[j].key {
						t.Fatalf("seed %d iter %d: early stop key %d = %q, want %q", seed, i, j, produced[j], expected[j].key)
					}
				}
				earlyStops++
			}
		}
	}

	// Large page bounded and invariant-preserving.
	const largeN = 5000
	large := make([]propThreadItem, largeN)
	for i := range large {
		large[i] = propThreadItem{
			uid:    uint32(i % 2000),
			thread: fmt.Sprintf("t%d", i%50),
			tag:    i,
		}
	}
	seen := map[uint32]bool{}
	groupCount := 0
	total := 0
	for key, list := range Threads(large, propThreadOf, propUIDOf) {
		groupCount++
		total += len(list)
		for j := 1; j < len(list); j++ {
			if list[j-1].uid >= list[j].uid {
				t.Fatalf("large page group %q not ascending", key)
			}
		}
		for _, m := range list {
			if seen[m.uid] {
				t.Fatalf("large page repeated UID %d across groups", m.uid)
			}
			seen[m.uid] = true
		}
	}
	if total != 2000 || len(seen) != 2000 || groupCount == 0 || groupCount > 50 {
		t.Fatalf("large page partition: total=%d seen=%d groups=%d", total, len(seen), groupCount)
	}

	// Witness gate: reversing two distinct thread keys must not match expected.
	witnessPage := []propThreadItem{{uid: 2, thread: "b"}, {uid: 1, thread: "a"}}
	var witnessKeys []string
	for key := range Threads(witnessPage, propThreadOf, propUIDOf) {
		witnessKeys = append(witnessKeys, key)
	}
	if !slices.Equal(witnessKeys, []string{"b", "a"}) {
		t.Fatalf("witness thread order = %v, want [b a]", witnessKeys)
	}
	var otherKeys []string
	for key := range Threads([]propThreadItem{{uid: 1, thread: "a"}, {uid: 2, thread: "b"}}, propThreadOf, propUIDOf) {
		otherKeys = append(otherKeys, key)
	}
	if !slices.Equal(otherKeys, []string{"a", "b"}) {
		t.Fatalf("witness other thread order = %v, want [a b]", otherKeys)
	}
	if slices.Equal(otherKeys, witnessKeys) {
		t.Fatal("witness: different inputs produced identical thread keys")
	}

	if duplicateItems < 100 || multiThreadPages < 100 {
		t.Fatalf("anti-vacuity: duplicateItems=%d multiThreadPages=%d", duplicateItems, multiThreadPages)
	}
	if emptyThreadKey == 0 || unsortedInputs == 0 || earlyStops < 100 {
		t.Fatalf("anti-vacuity: emptyThread=%d unsorted=%d earlyStops=%d", emptyThreadKey, unsortedInputs, earlyStops)
	}
	if uidZero == 0 || uidMax == 0 {
		t.Fatalf("anti-vacuity: uidZero=%d uidMax=%d", uidZero, uidMax)
	}
}

// TestIdentityLargeInputsBounded exercises very large inputs for every
// identity helper and confirms outputs stay bounded and deterministic.
func TestIdentityLargeInputsBounded(t *testing.T) {
	big := strings.Repeat("segment ", 1<<13) // ~64 KiB

	key := FolderKey("acc-large", big)
	suffix := strings.TrimPrefix(key, "acc-large:m:")
	decoded, err := base64.RawURLEncoding.DecodeString(suffix)
	if err != nil || string(decoded) != big {
		t.Fatalf("large mailbox round trip failed: len=%d err=%v", len(decoded), err)
	}
	if key != FolderKey("acc-large", big) {
		t.Fatal("large FolderKey not deterministic")
	}

	if got := StripSubjectPrefix(strings.Repeat("Re: ", 1<<14) + big); got != big {
		t.Fatalf("large prefix chain stripped to %d bytes, want %d", len(got), len(big))
	}
	if got := StripSubjectPrefix(big); got != big {
		t.Fatal("plain large subject changed")
	}

	tk := ThreadKey(big, big)
	if len(tk) != 12 || !isLowerHex(tk) || tk != ThreadKey(big, big) {
		t.Fatalf("large ThreadKey = %q", tk)
	}

	rc := Receipt("", big, big, big, big)
	rcSum := sha256.Sum256([]byte(big + "\x00" + big + "\x00" + big + "\x00" + big))
	wantRC := "hash:" + hex.EncodeToString(rcSum[:])
	if rc != wantRC {
		t.Fatalf("large Receipt = %q, want %q", rc, wantRC)
	}
	if rc != Receipt("", big, big, big, big) {
		t.Fatal("large Receipt not deterministic")
	}

	// A page larger than MaxBatchMove still threads and filters in order.
	items := make([]propReplayItem, MaxBatchMove*2)
	for i := range items {
		items[i] = propReplayItem{uid: uint32(i), id: fmt.Sprintf("m%d", i), seq: i}
	}
	prev := map[string]bool{}
	for i := 0; i < len(items); i += 3 {
		prev[propReplayReceipt(items[i])] = true
	}
	got := WithoutReplays(items, prev, propReplayReceipt)
	expected := make([]propReplayItem, 0, len(items)-len(prev))
	for _, it := range items {
		if !prev[propReplayReceipt(it)] {
			expected = append(expected, it)
		}
	}
	if len(expected) != len(items)-len(prev) {
		t.Fatalf("test setup: expected %d kept, want %d", len(expected), len(items)-len(prev))
	}
	if !slices.Equal(got, expected) {
		t.Fatalf("large replay filter kept %d items, want the exact %d non-replayed items in order", len(got), len(expected))
	}
}
