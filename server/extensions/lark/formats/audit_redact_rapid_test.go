package formats

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

var rapidFeishuKeyRE = regexp.MustCompile(`^[A-Za-z0-9:_-]+$`)

func genSyntheticEmail(t *rapid.T) string {
	local := rapid.StringMatching(`[a-z][a-z0-9_+-]{1,8}(\.[a-z0-9_+-]{1,5})?`).Draw(t, "local")
	if local == "this" || local == "super" {
		local = "user_" + local
	}
	domain := rapid.SampledFrom([]string{
		"example.com",
		"example.org",
		"example.net",
		"team.example.com",
	}).Draw(t, "domain")
	return local + "@" + domain
}

func genMentionTag(t *rapid.T) string {
	id := rapid.StringMatching(`ou_[a-z0-9]{4,10}`).Draw(t, "mentionID")
	label := rapid.StringMatching(`[A-Za-z0-9 _.-]{1,12}`).Draw(t, "mentionLabel")
	return `<at id="` + id + `">` + label + `</at>`
}

func TestRedactCardJSONRapidInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		email := genSyntheticEmail(rt)
		mention := genMentionTag(rt)
		prefix := rapid.StringMatching(`[A-Za-z0-9 :,.!?_\-]{0,20}`).Draw(rt, "prefix")
		suffix := rapid.StringMatching(`[A-Za-z0-9 :,.!?_\-]{0,20}`).Draw(rt, "suffix")
		useInlineCode := rapid.Bool().Draw(rt, "inlineCode")
		useFencedCode := rapid.Bool().Draw(rt, "fencedCode")

		var md strings.Builder
		md.WriteString(prefix)
		md.WriteString(" ")
		md.WriteString(mention)
		md.WriteString(" ")
		switch {
		case useFencedCode:
			md.WriteString("\n```\n")
			md.WriteString(email)
			md.WriteString("\n```\n")
		case useInlineCode:
			md.WriteString("`")
			md.WriteString(email)
			md.WriteString("`")
		default:
			md.WriteString(email)
		}
		md.WriteString(" ")
		md.WriteString(suffix)

		callbackEmail := genSyntheticEmail(rt)
		callbackToken := rapid.StringMatching(`[a-zA-Z0-9_-]{4,16}`).Draw(rt, "cbToken")
		callbackID := rapid.Int64Range(1_000_000_000_000_000, 9_000_000_000_000_000).Draw(rt, "cbID")

		callbackVal := map[string]any{
			"a":     "approve",
			"email": callbackEmail,
			"tok":   callbackToken,
			"seq":   callbackID,
		}
		behaviors := []any{
			map[string]any{
				"type":  "callback",
				"value": callbackVal,
			},
		}

		card := map[string]any{
			"schema": "2.0",
			"config": map[string]any{
				"update_multi": true,
				"summary": map[string]any{
					"content": "Summary " + email,
				},
			},
			"header": map[string]any{
				"template": "blue",
				"title": map[string]any{
					"tag":     "plain_text",
					"content": "Title " + prefix,
				},
			},
			"body": map[string]any{
				"elements": []any{
					map[string]any{
						"tag":     "markdown",
						"content": md.String(),
					},
					map[string]any{
						"tag":       "button",
						"type":      "primary",
						"text":      map[string]any{"tag": "plain_text", "content": "OK"},
						"value":     callbackVal,
						"behaviors": behaviors,
					},
				},
			},
		}

		raw, err := json.Marshal(card)
		if err != nil {
			rt.Fatalf("marshal input card: %v", err)
		}
		origValJSON, _ := json.Marshal(callbackVal)
		origBehJSON, _ := json.Marshal(behaviors)
		fallback := "Fallback " + email + " " + mention
		const note = "Sensitive details were automatically masked."

		cats := rapid.SampledFrom([][]string{
			nil,
			{AuditCategoryEmail},
			{AuditCategoryPhone}, // triggers 0-hit fallback to all categories
		}).Draw(rt, "cats")

		redCard, redFB, hits := RedactCardJSON(string(raw), fallback, cats, note)
		if hits == 0 {
			rt.Fatalf("expected hits > 0 for email %q in card %s", email, raw)
		}

		// 1. Redacted card must be valid JSON object.
		parsed, ok := decodeCardJSONObject(redCard)
		if !ok {
			rt.Fatalf("redacted card is not a valid JSON object: %s", redCard)
		}

		// 2. Display fields must not retain the original email; mention tag must remain intact.
		bodyEls := parsed["body"].(map[string]any)["elements"].([]any)
		gotMD := bodyEls[0].(map[string]any)["content"].(string)
		if strings.Contains(gotMD, email) {
			rt.Fatalf("original email %q remained in markdown: %q", email, gotMD)
		}
		if !strings.Contains(gotMD, mention) {
			rt.Fatalf("mention %q was corrupted in markdown: %q", mention, gotMD)
		}
		gotSummary := parsed["config"].(map[string]any)["summary"].(map[string]any)["content"].(string)
		if strings.Contains(gotSummary, email) {
			rt.Fatalf("original email %q remained in config.summary.content: %q", email, gotSummary)
		}
		if strings.Contains(redFB, email) {
			rt.Fatalf("original email %q remained in fallback: %q", email, redFB)
		}
		if !strings.Contains(redFB, mention) {
			rt.Fatalf("mention %q was corrupted in fallback: %q", mention, redFB)
		}

		// 3. Callback value and behaviors must remain byte-for-byte identical.
		gotBtn := bodyEls[1].(map[string]any)
		gotValJSON, _ := json.Marshal(gotBtn["value"])
		gotBehJSON, _ := json.Marshal(gotBtn["behaviors"])
		if string(gotValJSON) != string(origValJSON) {
			rt.Fatalf("button.value changed:\n got: %s\nwant: %s", gotValJSON, origValJSON)
		}
		if string(gotBehJSON) != string(origBehJSON) {
			rt.Fatalf("button.behaviors changed:\n got: %s\nwant: %s", gotBehJSON, origBehJSON)
		}

		// 4. Strictly idempotent on second invocation.
		redCard2, redFB2, hits2 := RedactCardJSON(redCard, redFB, cats, note)
		if hits2 != 0 || redCard2 != redCard || redFB2 != redFB {
			rt.Fatalf("second RedactCardJSON not idempotent: hits2=%d cardEq=%v fbEq=%v",
				hits2, redCard2 == redCard, redFB2 == redFB)
		}
	})
}

func isCanonicalCategorySlice(got []string) bool {
	if len(got) == 0 || len(got) > len(allAuditCategories) {
		return false
	}
	pos := -1
	for _, c := range got {
		idx := slices.Index(allAuditCategories, c)
		if idx < 0 || idx <= pos {
			return false
		}
		pos = idx
	}
	return true
}

func randomASCIICase(rt *rapid.T, label, s string) string {
	mode := rapid.IntRange(0, 2).Draw(rt, label+"_case")
	switch mode {
	case 0:
		return strings.ToUpper(s)
	case 1:
		return strings.ToLower(s)
	default:
		var b strings.Builder
		b.Grow(len(s))
		for i := 0; i < len(s); i++ {
			ch := s[i]
			if i%2 == 0 && ch >= 'A' && ch <= 'Z' {
				ch += 'a' - 'A'
			} else if i%2 == 1 && ch >= 'a' && ch <= 'z' {
				ch -= 'a' - 'A'
			}
			b.WriteByte(ch)
		}
		return b.String()
	}
}

func TestParseAuditCategoriesArbitraryInputProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		msg := rapid.String().Draw(rt, "msg")
		got := ParseAuditCategories(msg)

		if !isCanonicalCategorySlice(got) {
			rt.Fatalf("ParseAuditCategories(%q) = %v, want non-empty strictly ordered subset of %v", msg, got, allAuditCategories)
		}

		// Idempotence on canonicalized clause and bare canonical tokens.
		clause := "contain sensitive data: " + strings.Join(got, ", ")
		if again := ParseAuditCategories(clause); !slices.Equal(again, got) {
			rt.Fatalf("clause round-trip not idempotent: %q -> %v -> %q -> %v", msg, got, clause, again)
		}
		bare := strings.Join(got, " ")
		if again := ParseAuditCategories(bare); !slices.Equal(again, got) {
			rt.Fatalf("bare round-trip not idempotent: %q -> %v -> %q -> %v", msg, got, bare, again)
		}

		// Returned slice must not alias internal package state.
		orig := slices.Clone(got)
		got[0] = "MUTATED"
		if fresh := ParseAuditCategories(msg); !slices.Equal(fresh, orig) {
			rt.Fatalf("mutating result affected subsequent call: got %v, want %v", fresh, orig)
		}
	})
}

func TestParseAuditCategoriesKnownAliasesAndMultiClauseProperty(t *testing.T) {
	aliasGroups := []struct {
		canonical string
		aliases   []string
	}{
		{AuditCategoryEmail, []string{"EMAIL_ADDRESS", "EMAIL", "MAIL_ADDR", "MAILADDR", "USER_EMAIL"}},
		{AuditCategoryPhone, []string{"PHONE_NUMBER", "PHONE", "MOBILE", "TELEPHONE", "TEL"}},
		{AuditCategoryIDCard, []string{"ID_CARD", "IDCARD", "ID_CARD_NUMBER", "ID_NUM", "IDENTITY", "CITIZEN", "RESIDENT"}},
		{AuditCategoryBankCard, []string{"BANK_CARD", "BANKCARD", "BANK_CARD_NO", "CREDIT_CARD", "DEBIT_CARD", "CARD_NUM", "CARD_NO"}},
	}
	colons := []string{":", "：", " : ", " ： "}
	seps := []string{",", ", ", "，", "|", " | ", "/", ";", "&"}
	clauseJoiners := []string{". ", "\n", " — "}

	rapid.Check(t, func(rt *rapid.T) {
		numClauses := rapid.IntRange(1, 3).Draw(rt, "numClauses")
		wantPresent := make(map[string]bool, len(aliasGroups))
		clauses := make([]string, 0, numClauses)

		for ci := 0; ci < numClauses; ci++ {
			numTokens := rapid.IntRange(1, 4).Draw(rt, "numTokens")
			var cb strings.Builder
			cb.WriteString(randomASCIICase(rt, "prefix", "sensitive data"))
			cb.WriteString(rapid.SampledFrom(colons).Draw(rt, "colon"))
			for ti := 0; ti < numTokens; ti++ {
				if ti > 0 {
					cb.WriteString(rapid.SampledFrom(seps).Draw(rt, "sep"))
				}
				gi := rapid.IntRange(0, len(aliasGroups)-1).Draw(rt, "group")
				grp := aliasGroups[gi]
				wantPresent[grp.canonical] = true
				alias := rapid.SampledFrom(grp.aliases).Draw(rt, "alias")
				cb.WriteString(randomASCIICase(rt, "tok", alias))
			}
			clauses = append(clauses, cb.String())
		}

		joiner := rapid.SampledFrom(clauseJoiners).Draw(rt, "clauseJoiner")
		msg := "feishu 230028 rejected: " + strings.Join(clauses, joiner)
		got := ParseAuditCategories(msg)

		var want []string
		for _, cat := range allAuditCategories {
			if wantPresent[cat] {
				want = append(want, cat)
			}
		}
		if !slices.Equal(got, want) {
			rt.Fatalf("ParseAuditCategories(%q) = %v, want %v", msg, got, want)
		}
	})
}

func TestParseAuditCategoriesUnknownTokenFailSafeProperty(t *testing.T) {
	knownAliases := []string{
		"EMAIL_ADDRESS", "PHONE_NUMBER", "ID_CARD", "BANK_CARD",
		"EMAIL", "MOBILE", "ID_CARD_NUMBER", "CREDIT_CARD",
	}
	seps := []string{", ", "，", " | ", "/", ";", "&"}
	unknownGen := rapid.StringMatching(`[A-Za-z][A-Za-z0-9_]{2,15}`).Filter(func(s string) bool {
		return auditMaskForType(s) == 0
	})

	rapid.Check(t, func(rt *rapid.T) {
		unknown := unknownGen.Draw(rt, "unknown")
		numKnown := rapid.IntRange(0, 3).Draw(rt, "numKnown")
		tokens := make([]string, 0, numKnown+1)
		for i := 0; i < numKnown; i++ {
			tokens = append(tokens, rapid.SampledFrom(knownAliases).Draw(rt, "known"))
		}
		insertAt := rapid.IntRange(0, len(tokens)).Draw(rt, "insertAt")
		tokens = slices.Insert(tokens, insertAt, unknown)

		var b strings.Builder
		b.WriteString("contain sensitive data: ")
		for i, tok := range tokens {
			if i > 0 {
				b.WriteString(rapid.SampledFrom(seps).Draw(rt, "sep"))
			}
			b.WriteString(tok)
		}
		msg := b.String()
		got := ParseAuditCategories(msg)
		if !slices.Equal(got, allAuditCategories) {
			rt.Fatalf("ParseAuditCategories(%q) = %v, want all %v on unknown token %q", msg, got, allAuditCategories, unknown)
		}
	})
}

func TestAuditDerivedKeyInvariantsProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		tag := rapid.String().Draw(rt, "tag")
		if got := AuditDerivedKey("", tag); got != "" {
			rt.Fatalf("AuditDerivedKey(\"\", %q) = %q, want empty", tag, got)
		}

		base := rapid.StringOfN(rapid.Rune(), 1, 200, -1).Draw(rt, "base")
		got := AuditDerivedKey(base, tag)
		if got == "" {
			rt.Fatalf("AuditDerivedKey(%q, %q) returned empty for non-empty base", base, tag)
		}
		if len(got) > maxAuditDerivedKeyLen {
			rt.Fatalf("AuditDerivedKey(%q, %q) = %q has len %d > %d", base, tag, got, len(got), maxAuditDerivedKeyLen)
		}
		if !rapidFeishuKeyRE.MatchString(got) {
			rt.Fatalf("AuditDerivedKey(%q, %q) = %q does not match %s", base, tag, got, rapidFeishuKeyRE)
		}
		// PostCard wraps non-empty caller keys as "k:<key>:<kind>" (50-byte Feishu UUID cap).
		wrapped := "k:" + got + ":c"
		if len(wrapped) > 50 || !rapidFeishuKeyRE.MatchString(wrapped) {
			rt.Fatalf("wrapped PostCard UUID %q invalid (len=%d)", wrapped, len(wrapped))
		}
		// Deterministic across repeated calls.
		if again := AuditDerivedKey(base, tag); again != got {
			rt.Fatalf("AuditDerivedKey not deterministic: %q != %q", again, got)
		}
	})
}

func TestAuditDerivedKeyCollisionResistanceProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// 1. Long shared prefixes (>= 40 bytes) differing only in trailing card index/suffix.
		prefix := rapid.StringMatching(`[A-Za-z0-9:_-]{40,90}`).Draw(rt, "prefix")
		s1 := rapid.StringMatching(`[A-Za-z0-9_-]{1,4}`).Draw(rt, "s1")
		s2 := rapid.StringMatching(`[A-Za-z0-9_-]{1,4}`).Filter(func(s string) bool {
			return s != s1
		}).Draw(rt, "s2")
		tag := rapid.String().Draw(rt, "tag")

		k1 := AuditDerivedKey(prefix+s1, tag)
		k2 := AuditDerivedKey(prefix+s2, tag)
		if k1 == k2 {
			rt.Fatalf("collision on long shared prefix: base1=%q base2=%q tag=%q -> %q", prefix+s1, prefix+s2, tag, k1)
		}
		if "k:"+k1+":c" == "k:"+k2+":c" {
			rt.Fatalf("PostCard UUID collision on long shared prefix: %q", k1)
		}

		// 2. Arbitrary distinct (base, tag) pairs with non-empty bases.
		base1 := rapid.StringOfN(rapid.Rune(), 1, 120, -1).Draw(rt, "base1")
		tag1 := rapid.String().Draw(rt, "tag1")
		base2 := rapid.StringOfN(rapid.Rune(), 1, 120, -1).Draw(rt, "base2")
		tag2 := rapid.String().Draw(rt, "tag2")
		if base1 == base2 && tag1 == tag2 {
			return
		}
		d1 := AuditDerivedKey(base1, tag1)
		d2 := AuditDerivedKey(base2, tag2)
		if d1 == d2 {
			rt.Fatalf("collision on distinct pair (%q,%q) vs (%q,%q): %q", base1, tag1, base2, tag2, d1)
		}
	})
}
