package formats

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func syntheticGB11643(prefix17 string) string {
	sum := 0
	for i := 0; i < 17; i++ {
		sum += int(prefix17[i]-'0') * idCardWeights[i]
	}
	return prefix17 + string(idCardCheckChars[sum%11])
}

func syntheticLuhn(prefix string) string {
	for d := 0; d <= 9; d++ {
		cand := prefix + strconv.Itoa(d)
		if luhnValid(cand) {
			return cand
		}
	}
	panic("unreachable: no valid luhn check digit")
}

func TestParseAuditCategories(t *testing.T) {
	all := []string{AuditCategoryEmail, AuditCategoryPhone, AuditCategoryIDCard, AuditCategoryBankCard}

	cases := []struct {
		name string
		msg  string
		want []string
	}{
		{
			name: "feishu 230028 email",
			msg:  "feishu send: 230028 The messages do NOT pass the audit, ext=contain sensitive data: EMAIL_ADDRESS",
			want: []string{AuditCategoryEmail},
		},
		{
			name: "multiple categories with fullwidth colon and separator",
			msg:  "contain sensitive data：PHONE_NUMBER, EMAIL_ADDRESS",
			want: []string{AuditCategoryEmail, AuditCategoryPhone},
		},
		{
			name: "id card before bank card",
			msg:  "contain sensitive data: ID_CARD_NUMBER | BANK_CARD_NO",
			want: []string{AuditCategoryIDCard, AuditCategoryBankCard},
		},
		{
			name: "unknown type falls back to all",
			msg:  "contain sensitive data: EMAIL_ADDRESS, CUSTOM_SECRET_TOKEN",
			want: all,
		},
		{
			name: "bare canonical token without sensitive data prefix",
			msg:  "feishu send: 230028 EMAIL_ADDRESS",
			want: []string{AuditCategoryEmail},
		},
		{
			name: "generic audit error without type falls back to all",
			msg:  "feishu send: 230028 The messages do NOT pass the audit",
			want: all,
		},
		{
			name: "empty error falls back to all",
			msg:  "",
			want: all,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseAuditCategories(tc.msg)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ParseAuditCategories(%q) = %v, want %v", tc.msg, got, tc.want)
			}
		})
	}
}

func TestRedactCardJSONFourCategoriesAndFalsePositives(t *testing.T) {
	validID := syntheticGB11643("11010519900101001")
	invalidCheckDigit := "0"
	if validID[17] == '0' {
		invalidCheckDigit = "1"
	}
	invalidID := validID[:17] + invalidCheckDigit
	invalidDateID := syntheticGB11643("11010520200231001")

	validUnionPay := syntheticLuhn("622202000000000")
	validVisa := "4111-1111-1111-1111"
	invalidLuhnVisa := "4111-1111-1111-1112"
	feishuSnowflake := "7412345678901234567"

	card := map[string]any{
		"schema": "2.0",
		"config": map[string]any{
			"update_multi": true,
			"summary": map[string]any{
				"content": "Co-Authored-By: Alice <alice@example.com>",
			},
			"streaming_config": map[string]any{
				"print_frequency_ms": map[string]any{"default": 50},
			},
		},
		"header": map[string]any{
			"template": "blue",
			"title": map[string]any{
				"tag":     "plain_text",
				"content": "Report from dev@example.org",
			},
		},
		"body": map[string]any{
			"elements": []any{
				map[string]any{
					"tag": "markdown",
					"content": strings.Join([]string{
						"Co-Authored-By: Dev <dev.team+bot@example.com>",
						"Inline code: `dev.team+bot@example.com`",
						"```",
						"git@example.net",
						"```",
						"Phone: +86 138-0013-8000 and 010-12345678",
						"Valid ID: " + validID + " Invalid ID: " + invalidID + " Bad date ID: " + invalidDateID,
						"UnionPay: " + validUnionPay + " Visa: " + validVisa + " Bad Luhn: " + invalidLuhnVisa + " Snowflake: " + feishuSnowflake,
						"Code refs: icon@2x.png app@main.ts pkg@v1.go helper@util.py this@MainActivity.run super@Base.init @scope/pkg@example.com bun@1.4.3 HEAD@{1}",
						"Mention: <at id=\"ou_123\">alice@example.com</at> and <at id=\"all\"/>",
						"URL: https://example.com/orders/13800138000/card/4111111111111111?user=invite@example.com",
					}, "\n"),
				},
				map[string]any{
					"tag":  "button",
					"type": "primary",
					"text": map[string]any{"tag": "plain_text", "content": "Confirm"},
					"value": map[string]any{
						"email": "callback@example.com",
						"phone": "13800138000",
						"id":    json.Number("7412345678901234567"),
					},
					"behaviors": []any{
						map[string]any{
							"type": "callback",
							"value": map[string]any{
								"email": "behavior@example.com",
								"phone": "13800138000",
							},
						},
					},
				},
			},
		},
	}

	raw, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	fallback := "Fallback: alice@example.com phone 13800138000 id " + validID + " card " + validUnionPay
	const note = "Sensitive details were automatically masked."

	redactedCard, redactedFB, hits := RedactCardJSON(string(raw), fallback, nil, note)
	if hits == 0 {
		t.Fatalf("expected hits > 0, got 0")
	}

	// Verify redacted output is valid JSON and preserves 64-bit integers losslessly.
	parsed, ok := decodeCardJSONObject(redactedCard)
	if !ok {
		t.Fatalf("redactedCard is invalid JSON:\n%s", redactedCard)
	}

	// Display sensitive values must be redacted.
	for _, secret := range []string{
		"dev@example.org",
		"dev.team+bot@example.com",
		"git@example.net",
		"138-0013-8000",
		"010-12345678",
		validID,
		validUnionPay,
		validVisa,
		"invite@example.com",
	} {
		if strings.Contains(redactedCard, secret) {
			t.Fatalf("redactedCard still contains sensitive value %q:\n%s", secret, redactedCard)
		}
	}

	// Markdown prose escapes stars as \* while code blocks and inline code use unescaped *.
	bodyEls := parsed["body"].(map[string]any)["elements"].([]any)
	mdContent := bodyEls[0].(map[string]any)["content"].(string)
	if !strings.Contains(mdContent, `Co-Authored-By: Dev <\*\*\*\*\*\*\*\*\*\*\*\*\*example.com>`) {
		t.Fatalf("expected escaped stars in markdown prose, got:\n%s", mdContent)
	}
	if !strings.Contains(mdContent, "`*************example.com`") {
		t.Fatalf("expected unescaped stars in inline code, got:\n%s", mdContent)
	}
	if !strings.Contains(mdContent, "\n****example.net\n") {
		t.Fatalf("expected unescaped stars in fenced code block, got:\n%s", mdContent)
	}

	// Code extensions, Kotlin labels, package paths, versions, reflogs, invalid ID/Luhn, and snowflake IDs stay intact.
	for _, kept := range []string{
		"icon@2x.png",
		"app@main.ts",
		"pkg@v1.go",
		"helper@util.py",
		"this@MainActivity.run",
		"super@Base.init",
		"@scope/pkg@example.com",
		"bun@1.4.3",
		"HEAD@{1}",
		invalidID,
		invalidDateID,
		invalidLuhnVisa,
		feishuSnowflake,
		`<at id="ou_123">alice@example.com</at>`,
		`<at id="all"/>`,
		"https://example.com/orders/13800138000/card/4111111111111111?user=",
	} {
		if !strings.Contains(mdContent, kept) {
			t.Fatalf("expected %q to remain intact in markdown content, got:\n%s", kept, mdContent)
		}
	}

	// Config summary display text is redacted, while config flags remain untouched.
	cfg := parsed["config"].(map[string]any)
	if cfg["update_multi"] != true {
		t.Fatalf("config.update_multi changed: %v", cfg["update_multi"])
	}
	summaryContent := cfg["summary"].(map[string]any)["content"].(string)
	if strings.Contains(summaryContent, "alice@example.com") {
		t.Fatalf("config.summary.content leaked email: %q", summaryContent)
	}
	if !strings.Contains(summaryContent, "******example.com") {
		t.Fatalf("config.summary.content should use plain stars: %q", summaryContent)
	}

	// Callback value and behaviors subtrees must remain byte-for-byte identical.
	origBtn := card["body"].(map[string]any)["elements"].([]any)[1].(map[string]any)
	gotBtn := bodyEls[1].(map[string]any)
	for _, subKey := range []string{"value", "behaviors"} {
		wantSub, _ := json.Marshal(origBtn[subKey])
		gotSub, _ := json.Marshal(gotBtn[subKey])
		if string(wantSub) != string(gotSub) {
			t.Fatalf("button.%s mutated:\n got: %s\nwant: %s", subKey, gotSub, wantSub)
		}
	}

	// Notation footer appended once at the end of body.elements.
	lastEl := bodyEls[len(bodyEls)-1].(map[string]any)
	if lastEl["tag"] != "div" || lastEl["element_id"] != auditRedactedElementID {
		t.Fatalf("expected notation footer element, got %#v", lastEl)
	}
	noteText := lastEl["text"].(map[string]any)
	if noteText["content"] != note || noteText["text_size"] != "notation" || noteText["text_color"] != "grey" {
		t.Fatalf("unexpected notation footer text: %#v", noteText)
	}

	// Fallback text is redacted in sync.
	for _, secret := range []string{"alice@example.com", "13800138000", validID, validUnionPay} {
		if strings.Contains(redactedFB, secret) {
			t.Fatalf("redactedFallback still contains %q: %q", secret, redactedFB)
		}
	}

	// Strict idempotency on second pass.
	secondCard, secondFB, secondHits := RedactCardJSON(redactedCard, redactedFB, nil, note)
	if secondHits != 0 || secondCard != redactedCard || secondFB != redactedFB {
		t.Fatalf("second RedactCardJSON not idempotent: hits=%d cardEq=%v fbEq=%v",
			secondHits, secondCard == redactedCard, secondFB == redactedFB)
	}
}

func TestRedactCardJSONExactCategoryAndFallbackToAll(t *testing.T) {
	// Card with both email and phone: requesting only EMAIL_ADDRESS redacts only email.
	bothCard := `{"schema":"2.0","body":{"elements":[{"tag":"markdown","content":"mail alice@example.com tel 13800138000"}]}}`
	redCard, redFB, hits := RedactCardJSON(bothCard, "mail alice@example.com tel 13800138000", []string{AuditCategoryEmail}, "masked")
	if hits != 1 {
		t.Fatalf("exact email hits = %d, want 1", hits)
	}
	if strings.Contains(redCard, "alice@example.com") {
		t.Fatalf("email was not redacted: %s", redCard)
	}
	if !strings.Contains(redCard, "13800138000") || !strings.Contains(redFB, "13800138000") {
		t.Fatalf("phone should stay untouched when EMAIL_ADDRESS matched: card=%s fb=%s", redCard, redFB)
	}

	// Card with only phone: requesting EMAIL_ADDRESS gets 0 hits and falls back to all categories.
	phoneOnlyCard := `{"schema":"2.0","body":{"elements":[{"tag":"markdown","content":"tel 13800138000"}]}}`
	redCard2, redFB2, hits2 := RedactCardJSON(phoneOnlyCard, "tel 13800138000", []string{AuditCategoryEmail}, "masked")
	if hits2 != 1 {
		t.Fatalf("fallback-to-all hits = %d, want 1", hits2)
	}
	if strings.Contains(redCard2, "13800138000") || strings.Contains(redFB2, "13800138000") {
		t.Fatalf("phone should be redacted on 0-hit exact-category fallback: card=%s fb=%s", redCard2, redFB2)
	}

	// Clean card: 0 hits across all categories -> returns inputs unchanged without appending note.
	cleanCard := `{"schema":"2.0","body":{"elements":[{"tag":"markdown","content":"all clear"}]}}`
	redCard3, redFB3, hits3 := RedactCardJSON(cleanCard, "all clear", []string{AuditCategoryEmail}, "masked")
	if hits3 != 0 || redCard3 != cleanCard || redFB3 != "all clear" {
		t.Fatalf("clean card mutated: hits=%d card=%s fb=%s", hits3, redCard3, redFB3)
	}
}

func TestRedactCardJSONTableAndMailtoAndSchema10(t *testing.T) {
	// Card 2.0 table with a column named "name" (same as structural key) and markdown column.
	tableCard := `{
		"schema": "2.0",
		"body": {
			"elements": [{
				"tag": "table",
				"columns": [
					{"name": "name", "display_name": "Owner", "data_type": "text"},
					{"name": "details", "display_name": "Details", "data_type": "lark_md"}
				],
				"rows": [
					{"name": "alice@example.com", "details": "Reach bob@example.org"}
				]
			}]
		}
	}`
	red, _, hits := RedactCardJSON(tableCard, "", []string{AuditCategoryEmail}, "masked")
	if hits != 2 {
		t.Fatalf("table hits = %d, want 2", hits)
	}
	if strings.Contains(red, "alice@example.com") || strings.Contains(red, "bob@example.org") {
		t.Fatalf("table cells not redacted: %s", red)
	}
	// Plain text cell uses *, markdown cell uses \*.
	if !strings.Contains(red, `"name":"******example.com"`) {
		t.Fatalf("plain table cell expected unescaped stars: %s", red)
	}
	if !strings.Contains(red, `\\*\\*\\*\\*example.org`) {
		t.Fatalf("markdown table cell expected escaped stars: %s", red)
	}

	// Card 1.0 schema with elements at root and mailto link key.
	v1Card := `{"elements":[{"tag":"div","text":{"tag":"plain_text","content":"contact a@example.com"},"extra":{"tag":"button","url":"mailto:b@example.com"}}]}`
	redV1, _, hitsV1 := RedactCardJSON(v1Card, "", []string{AuditCategoryEmail}, "masked")
	if hitsV1 != 2 {
		t.Fatalf("v1 hits = %d, want 2", hitsV1)
	}
	if strings.Contains(redV1, "a@example.com") || strings.Contains(redV1, "b@example.com") {
		t.Fatalf("v1 card not redacted: %s", redV1)
	}
	if !strings.Contains(redV1, `"tag":"note"`) {
		t.Fatalf("v1 card missing note element: %s", redV1)
	}
}

func TestRedactCardJSONPlainTextTableStructuralAndSkippedKeys(t *testing.T) {
	validID := syntheticGB11643("11010519900101001")
	validCard := syntheticLuhn("622202000000000")

	// Card 2.0 table with only plain-text columns (no lark_md/markdown column) whose
	// column keys collide with structural keys, skipped subtrees, config, and link keys.
	tableCard := map[string]any{
		"schema": "2.0",
		"body": map[string]any{
			"elements": []any{
				map[string]any{
					"tag": "table",
					"columns": []any{
						map[string]any{"name": "name", "display_name": "Contact", "data_type": "text"},
						map[string]any{"name": "value", "display_name": "Value", "data_type": "text"},
						map[string]any{"name": "type", "display_name": "Type", "data_type": "text"},
						map[string]any{"name": "config", "display_name": "Config", "data_type": "text"},
						map[string]any{"name": "url", "display_name": "Link", "data_type": "text"},
					},
					"rows": []any{
						map[string]any{
							"name":   "alice@example.com",
							"value":  "13800138000",
							"type":   validID,
							"config": validCard,
							"url":    "bob@example.org",
						},
					},
				},
			},
		},
	}
	raw, err := json.Marshal(tableCard)
	if err != nil {
		t.Fatal(err)
	}

	red, _, hits := RedactCardJSON(string(raw), "", nil, "masked")
	if hits != 5 {
		t.Fatalf("plain-text table hits = %d, want 5; card=%s", hits, red)
	}
	for _, secret := range []string{"alice@example.com", "13800138000", validID, validCard, "bob@example.org"} {
		if strings.Contains(red, secret) {
			t.Fatalf("plain-text table leaked %q: %s", secret, red)
		}
	}
	// Column schema names stay intact and plain-text cells use unescaped stars.
	if !strings.Contains(red, `"name":"******example.com"`) {
		t.Fatalf("expected plain-text masked email in name cell: %s", red)
	}
	if !strings.Contains(red, `"value":"***********"`) {
		t.Fatalf("expected plain-text masked phone in value cell: %s", red)
	}
	if !strings.Contains(red, `"name":"name"`) || !strings.Contains(red, `"name":"value"`) {
		t.Fatalf("column definitions should keep original column keys: %s", red)
	}

	// Second pass must remain strictly idempotent.
	again, _, againHits := RedactCardJSON(red, "", nil, "masked")
	if againHits != 0 || again != red {
		t.Fatalf("second pass not idempotent: hits=%d eq=%v", againHits, again == red)
	}
}

func TestRedactCardJSONTableProperty(t *testing.T) {
	colKeyPool := []string{"name", "value", "type", "config", "url", "behaviors", "lines", "token", "details"}
	dataTypes := []string{"text", "number", "lark_md", "markdown"}
	secretValues := []string{
		"alice@example.com",
		"13800138000",
		syntheticGB11643("11010519900101001"),
		syntheticLuhn("622202000000000"),
	}

	rapid.Check(t, func(rt *rapid.T) {
		numCols := rapid.IntRange(1, 4).Draw(rt, "numCols")
		picked := make([]string, 0, numCols)
		seen := make(map[string]bool, numCols)
		for len(picked) < numCols {
			k := rapid.SampledFrom(colKeyPool).Draw(rt, "colKey")
			if seen[k] {
				continue
			}
			seen[k] = true
			picked = append(picked, k)
		}

		cols := make([]any, 0, numCols)
		row := make(map[string]any, numCols)
		secrets := make(map[string]string, numCols)
		isMD := make(map[string]bool, numCols)
		for _, k := range picked {
			dt := rapid.SampledFrom(dataTypes).Draw(rt, "dataType_"+k)
			sec := rapid.SampledFrom(secretValues).Draw(rt, "secret_"+k)
			cols = append(cols, map[string]any{
				"name":         k,
				"display_name": "Col " + k,
				"data_type":    dt,
			})
			row[k] = sec
			secrets[k] = sec
			isMD[k] = dt == "lark_md" || dt == "markdown"
		}

		card := map[string]any{
			"schema": "2.0",
			"body": map[string]any{
				"elements": []any{
					map[string]any{
						"tag":     "table",
						"columns": cols,
						"rows":    []any{row},
					},
				},
			},
		}
		raw, err := json.Marshal(card)
		if err != nil {
			rt.Fatal(err)
		}

		red, _, hits := RedactCardJSON(string(raw), "", nil, "masked")
		if hits != numCols {
			rt.Fatalf("hits = %d, want %d; raw=%s red=%s", hits, numCols, raw, red)
		}
		parsed, ok := decodeCardJSONObject(red)
		if !ok {
			rt.Fatalf("redacted card is invalid JSON: %s", red)
		}
		el := parsed["body"].(map[string]any)["elements"].([]any)[0].(map[string]any)
		gotRow := el["rows"].([]any)[0].(map[string]any)
		for k, sec := range secrets {
			val, _ := gotRow[k].(string)
			if strings.Contains(val, sec) {
				rt.Fatalf("column %q still contains secret %q: got %q", k, sec, val)
			}
			hasEscaped := strings.Contains(val, `\*`)
			if isMD[k] != hasEscaped {
				rt.Fatalf("column %q markdown=%v but escaped stars=%v in %q", k, isMD[k], hasEscaped, val)
			}
		}

		again, _, againHits := RedactCardJSON(red, "", nil, "masked")
		if againHits != 0 || again != red {
			rt.Fatalf("not idempotent: hits=%d", againHits)
		}
	})
}

func TestAuditDerivedKey(t *testing.T) {
	feishuKeyRE := regexp.MustCompile(`^[A-Za-z0-9:_-]+$`)

	if got := AuditDerivedKey("", "redacted"); got != "" {
		t.Fatalf("AuditDerivedKey empty base = %q, want empty", got)
	}
	if got := AuditDerivedKey("", "sensitive"); got != "" {
		t.Fatalf("AuditDerivedKey empty base = %q, want empty", got)
	}

	// 40+ byte occurrence_key with trailing multi-card indices 0 and 1 (matching push.go / postMirror).
	longBase := "occ:task_digest:2026-12-28:1234567890abcdef1234:"
	if len(longBase) < 40 {
		t.Fatalf("test setup error: longBase len = %d, want >= 40", len(longBase))
	}
	keys := []string{
		AuditDerivedKey(longBase+"0", "redacted"),
		AuditDerivedKey(longBase+"1", "redacted"),
		AuditDerivedKey(longBase+"0", "sensitive"),
		AuditDerivedKey(longBase+"1", "sensitive"),
	}
	seenKeys := make(map[string]bool, len(keys))
	seenUUIDs := make(map[string]bool, len(keys))
	for _, k := range keys {
		if k == "" || len(k) > maxAuditDerivedKeyLen {
			t.Fatalf("derived key %q has invalid len %d (want 1..%d)", k, len(k), maxAuditDerivedKeyLen)
		}
		if !feishuKeyRE.MatchString(k) {
			t.Fatalf("derived key %q fails feishuKeyRE", k)
		}
		if seenKeys[k] {
			t.Fatalf("duplicate derived key: %q in %v", k, keys)
		}
		seenKeys[k] = true

		// PostCard wraps key as "k:<key>:<kind>" after capping key to 46 bytes.
		uuid := "k:" + k + ":c"
		if len(uuid) > 50 {
			t.Fatalf("PostCard UUID %q exceeds 50 bytes (len=%d)", uuid, len(uuid))
		}
		if seenUUIDs[uuid] {
			t.Fatalf("duplicate PostCard UUID: %q", uuid)
		}
		seenUUIDs[uuid] = true
	}

	// Arbitrary, long, punctuation-only, and NUL-byte boundary-shift tags must stay valid and distinct.
	longTag := strings.Repeat("verylongtag_segment-", 4)
	for _, tag := range []string{"", "!!!:::/\\", longTag, "tag\x00with\x00nul", "tag with spaces"} {
		k := AuditDerivedKey(longBase+"0", tag)
		if k == "" || len(k) > maxAuditDerivedKeyLen || !feishuKeyRE.MatchString(k) {
			t.Fatalf("AuditDerivedKey(base, %q) = %q (len=%d), want valid <=%d", tag, k, len(k), maxAuditDerivedKeyLen)
		}
	}
	if a, b := AuditDerivedKey("c", "a\x00b"), AuditDerivedKey("b\x00c", "a"); a == b {
		t.Fatalf("domain separation failed on NUL boundary shift: both produced %q", a)
	}
}

func TestRedactCardJSONPreservesFormInitialValues(t *testing.T) {
	const (
		draftEmail  = "recipient@example.com"
		draftPhone  = "13800138000"
		proseEmail  = "sender@example.org"
		optEmail    = "option@example.net"
		optPhone    = "13900139000"
		initDate    = "2026-12-28"
		initTime    = "09:30"
		initDT      = "2026-12-28 09:30"
		redactedTag = "Sensitive details were masked."
	)

	makeFormCard := func(prose string) string {
		card := map[string]any{
			"schema": "2.0",
			"header": map[string]any{
				"template": "orange",
				"title":    map[string]any{"tag": "plain_text", "content": "Review draft"},
			},
			"body": map[string]any{
				"elements": []any{
					map[string]any{"tag": "markdown", "content": prose},
					map[string]any{
						"tag":  "form",
						"name": "draft",
						"elements": []any{
							map[string]any{
								"tag":           "input",
								"name":          "edited_text",
								"default_value": "Reply to " + draftEmail + " or call " + draftPhone,
							},
							map[string]any{
								"tag":            "select_static",
								"name":           "sender",
								"initial_option": optEmail,
							},
							map[string]any{
								"tag":             "multi_select_static",
								"name":            "recipients",
								"initial_options": []any{optEmail, optPhone},
							},
							map[string]any{
								"tag":          "date_picker",
								"name":         "due_date",
								"initial_date": initDate,
							},
							map[string]any{
								"tag":          "picker_time",
								"name":         "due_time",
								"initial_time": initTime,
							},
							map[string]any{
								"tag":              "picker_datetime",
								"name":             "scheduled_at",
								"initial_datetime": initDT,
							},
						},
					},
				},
			},
		}
		raw, err := json.Marshal(card)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	// Case 1: Sensitive values exist only in form initial/default fields -> hits == 0, card untouched.
	cleanProseCard := makeFormCard("Edit the draft below before sending.")
	gotCard, gotFB, hits := RedactCardJSON(cleanProseCard, "Review draft", []string{AuditCategoryEmail, AuditCategoryPhone}, redactedTag)
	if hits != 0 || gotCard != cleanProseCard || gotFB != "Review draft" {
		t.Fatalf("form-default-only card should yield hits=0 and stay unchanged; got hits=%d changed=%v", hits, gotCard != cleanProseCard)
	}

	// Case 2: Sensitive value appears in display prose alongside form initial fields ->
	// only display prose is redacted; all form default/initial fields stay intact.
	mixedCard := makeFormCard("Original message from " + proseEmail)
	redCard, redFB, hits2 := RedactCardJSON(mixedCard, "From "+proseEmail, []string{AuditCategoryEmail, AuditCategoryPhone}, redactedTag)
	if hits2 != 1 {
		t.Fatalf("mixed form card hits = %d, want 1", hits2)
	}
	if strings.Contains(redCard, proseEmail) || strings.Contains(redFB, proseEmail) {
		t.Fatalf("prose email was not redacted: card=%s fb=%s", redCard, redFB)
	}
	for _, preserved := range []string{
		`"default_value":"Reply to ` + draftEmail + ` or call ` + draftPhone + `"`,
		`"initial_option":"` + optEmail + `"`,
		`"initial_options":["` + optEmail + `","` + optPhone + `"]`,
		`"initial_date":"` + initDate + `"`,
		`"initial_time":"` + initTime + `"`,
		`"initial_datetime":"` + initDT + `"`,
	} {
		if !strings.Contains(redCard, preserved) {
			t.Fatalf("expected form initial field %s to stay intact in:\n%s", preserved, redCard)
		}
	}

	// Second pass must remain strictly idempotent.
	againCard, againFB, againHits := RedactCardJSON(redCard, redFB, nil, redactedTag)
	if againHits != 0 || againCard != redCard || againFB != redFB {
		t.Fatalf("second pass on mixed form card not idempotent: hits=%d", againHits)
	}
}
