package formats

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Content-audit sensitive category names reported by Feishu/Lark (230028 and related codes).
const (
	AuditCategoryEmail    = "EMAIL_ADDRESS"
	AuditCategoryPhone    = "PHONE_NUMBER"
	AuditCategoryIDCard   = "ID_CARD"
	AuditCategoryBankCard = "BANK_CARD"
)

// auditRedactedElementID stays within Feishu Card JSON 2.0's 20-character element_id limit.
const auditRedactedElementID = "audit_redacted_note"

var allAuditCategories = []string{
	AuditCategoryEmail,
	AuditCategoryPhone,
	AuditCategoryIDCard,
	AuditCategoryBankCard,
}

const (
	auditMaskEmail uint8 = 1 << iota
	auditMaskPhone
	auditMaskIDCard
	auditMaskBankCard
	auditMaskAll = auditMaskEmail | auditMaskPhone | auditMaskIDCard | auditMaskBankCard
)

var (
	auditSensitiveDataRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)sensitive data\s*[:：]\s*([A-Za-z0-9_]+(?:\s*[,，|/;&]\s*[A-Za-z0-9_]+)*)`)
	})
	auditTypeSplitRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`[,，|/;&]`)
	})
	auditEmailTypeRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`EMAIL|MAIL_?ADDR`)
	})
	auditPhoneTypeRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`PHONE|MOBILE|TELEPHONE|\bTEL\b`)
	})
	auditIDCardTypeRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?:^|_)ID_?(?:CARD|NUM)|IDENTITY|CITIZEN|RESIDENT`)
	})
	auditBankCardTypeRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`BANK|CREDIT|DEBIT|CARD_?(?:NO|NUM)`)
	})

	auditProtectedRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?is)<at\b[^>]*>.*?</at>|<at\b[^>]*\/?>|\bhttps?://[^\s<>()"'\x60\]]+`)
	})
	auditMarkdownCodeRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile("(?s)```.*?(?:```|$)|`[^`\n]*`")
	})

	auditEmailCoreRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`([A-Za-z0-9_%+\-]+(?:\.[A-Za-z0-9_%+\-]+)*)@((?:[A-Za-z0-9](?:[A-Za-z0-9\-]*[A-Za-z0-9])?\.)+([A-Za-z]{2,24}))`)
	})
	auditMobileRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?:(?:\+|00)?86[\s\-]?)?1[3-9]\d(?:\d{8}|[\s\-]\d{4}[\s\-]\d{4})`)
	})
	auditLandlineRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`0\d{2,3}-\d{7,8}`)
	})
	auditIDCardRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`[1-9]\d{5}(?:18|19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}[\dXx]`)
	})
	auditBankCardRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?:\d{4}[\s\-]){3,4}\d{1,7}|\d{15,19}`)
	})
)

var auditCodeExtensionTLDs = map[string]struct{}{
	"ts": {}, "tsx": {}, "mts": {}, "cts": {}, "js": {}, "jsx": {}, "mjs": {}, "cjs": {},
	"json": {}, "py": {}, "rb": {}, "go": {}, "rs": {}, "java": {}, "kt": {}, "swift": {},
	"cpp": {}, "hpp": {}, "cc": {}, "md": {}, "mdx": {}, "yml": {}, "yaml": {}, "toml": {},
	"lock": {}, "sh": {}, "txt": {}, "css": {}, "scss": {}, "html": {}, "vue": {}, "svelte": {},
	"png": {}, "jpg": {}, "jpeg": {}, "gif": {}, "svg": {}, "webp": {}, "avif": {}, "bmp": {},
	"ico": {}, "pdf": {},
}

var auditCodeLabelLocals = map[string]struct{}{
	"this":  {},
	"super": {},
}

var auditStructuralKeys = map[string]struct{}{
	"tag": {}, "element_id": {}, "name": {}, "data_type": {}, "width": {}, "text_size": {},
	"text_align": {}, "text_color": {}, "color": {}, "background_style": {}, "img_key": {},
	"image_key": {}, "file_key": {}, "template_id": {}, "template_version_name": {}, "uuid": {},
	"schema": {}, "user_id": {}, "open_id": {}, "union_id": {}, "chat_id": {}, "message_id": {},
	"type": {}, "mode": {}, "style": {}, "size": {}, "icon": {}, "token": {}, "direction": {},
	"layout": {}, "flex_mode": {}, "horizontal_align": {}, "vertical_align": {}, "padding": {},
	"margin": {}, "height": {}, "lines": {}, "emoji_type": {}, "language": {}, "template": {},
	"horizontal_spacing": {}, "vertical_spacing": {}, "form_action_type": {}, "action_type": {},
	"page_size": {}, "row_height": {}, "background_color": {}, "border_color": {},
}

var auditSkippedSubtrees = map[string]struct{}{
	"value":            {},
	"behaviors":        {},
	"confirm_value":    {},
	"form_value":       {},
	"default_value":    {},
	"initial_option":   {},
	"initial_options":  {},
	"initial_date":     {},
	"initial_time":     {},
	"initial_datetime": {},
}

const (
	// maxAuditDerivedKeyLen matches botguard.MaxUUID - 4 (50 - 4 = 46), leaving room for
	// PostCard's "k:<key>:<kind>" wrapper without truncating the derived key.
	maxAuditDerivedKeyLen = 46
	auditDerivedPrefix    = "ar:"
	auditDerivedHashBytes = 12 // 24 lowercase hex characters (96 bits of SHA-256)
	auditDerivedMaxTagLen = maxAuditDerivedKeyLen - len(auditDerivedPrefix) - 1 - auditDerivedHashBytes*2
)

// AuditDerivedKey derives a deterministic, collision-resistant Feishu delivery key from base and
// tag. It returns "" when base is empty. Non-empty results are always <= 46 bytes and strictly
// match Feishu's caller key charset ([A-Za-z0-9:_-]+), so PostCard's "k:<key>:<kind>" wrapper
// never truncates trailing card-index suffixes on long occurrence keys.
func AuditDerivedKey(base, tag string) string {
	if base == "" {
		return ""
	}
	h := sha256.New()
	_, _ = h.Write([]byte("audit-derived-key\x00"))
	var lenBuf [8]byte
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(tag)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte(tag))
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(base)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte(base))
	digest := hex.EncodeToString(h.Sum(nil)[:auditDerivedHashBytes])

	shortTag := sanitizeAuditDerivedTag(tag, auditDerivedMaxTagLen)
	if shortTag == "" {
		return auditDerivedPrefix + digest
	}
	return auditDerivedPrefix + shortTag + ":" + digest
}

func sanitizeAuditDerivedTag(tag string, maxLen int) string {
	if tag == "" || maxLen <= 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(tag), maxLen))
	for i := 0; i < len(tag) && b.Len() < maxLen; i++ {
		c := tag[i]
		if isASCIIAlnum(c) || c == '_' || c == '-' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

var auditLinkKeys = map[string]struct{}{
	"href": {}, "url": {}, "pc_url": {}, "android_url": {}, "ios_url": {}, "default_url": {},
}

var auditMarkdownTags = map[string]struct{}{
	"markdown": {},
	"lark_md":  {},
	"md":       {},
}

var idCardWeights = [17]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2}

const idCardCheckChars = "10X98765432"

// ParseAuditCategories extracts the canonical sensitive categories (EMAIL_ADDRESS, PHONE_NUMBER,
// ID_CARD, BANK_CARD) from a Feishu content-audit rejection message. When the error omits specific
// types or names an unrecognized type, all four categories are returned as a safe fallback.
func ParseAuditCategories(errMsg string) []string {
	var mask uint8
	exact := false
	hasClause := false

	for _, m := range auditSensitiveDataRe().FindAllStringSubmatch(errMsg, -1) {
		hasClause = true
		exact = true
		for _, raw := range auditTypeSplitRe().Split(m[1], -1) {
			tok := strings.ToUpper(strings.TrimSpace(raw))
			if tok == "" {
				continue
			}
			bit := auditMaskForType(tok)
			if bit == 0 {
				return cloneAllAuditCategories()
			}
			mask |= bit
		}
	}

	if hasClause {
		if !exact || mask == 0 {
			return cloneAllAuditCategories()
		}
		return categoriesFromMask(mask)
	}

	// Fallback when a wrapped error cites canonical category tokens without the "sensitive data:" prefix.
	upper := strings.ToUpper(errMsg)
	for _, cat := range allAuditCategories {
		if containsWordToken(upper, cat) {
			mask |= auditMaskForType(cat)
		}
	}
	if mask == 0 {
		return cloneAllAuditCategories()
	}
	return categoriesFromMask(mask)
}

func cloneAllAuditCategories() []string {
	out := make([]string, len(allAuditCategories))
	copy(out, allAuditCategories)
	return out
}

func auditMaskForType(tok string) uint8 {
	switch strings.ToUpper(strings.TrimSpace(tok)) {
	case AuditCategoryEmail, "EMAIL":
		return auditMaskEmail
	case AuditCategoryPhone, "PHONE":
		return auditMaskPhone
	case AuditCategoryIDCard, "IDCARD":
		return auditMaskIDCard
	case AuditCategoryBankCard, "BANKCARD":
		return auditMaskBankCard
	}
	upper := strings.ToUpper(strings.TrimSpace(tok))
	if auditEmailTypeRe().MatchString(upper) {
		return auditMaskEmail
	}
	if auditPhoneTypeRe().MatchString(upper) {
		return auditMaskPhone
	}
	// Check ID card before bank card because ID_CARD_NUMBER also contains CARD_NUM.
	if auditIDCardTypeRe().MatchString(upper) {
		return auditMaskIDCard
	}
	if auditBankCardTypeRe().MatchString(upper) {
		return auditMaskBankCard
	}
	return 0
}

func maskFromCategories(cats []string) uint8 {
	if len(cats) == 0 {
		return auditMaskAll
	}
	var mask uint8
	for _, c := range cats {
		bit := auditMaskForType(c)
		if bit == 0 {
			return auditMaskAll
		}
		mask |= bit
	}
	if mask == 0 {
		return auditMaskAll
	}
	return mask
}

func categoriesFromMask(mask uint8) []string {
	out := make([]string, 0, len(allAuditCategories))
	if mask&auditMaskEmail != 0 {
		out = append(out, AuditCategoryEmail)
	}
	if mask&auditMaskPhone != 0 {
		out = append(out, AuditCategoryPhone)
	}
	if mask&auditMaskIDCard != 0 {
		out = append(out, AuditCategoryIDCard)
	}
	if mask&auditMaskBankCard != 0 {
		out = append(out, AuditCategoryBankCard)
	}
	return out
}

func containsWordToken(s, tok string) bool {
	for start := 0; start <= len(s)-len(tok); {
		idx := strings.Index(s[start:], tok)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(tok)
		beforeOK := pos == 0 || !isASCIIWordByte(s[pos-1])
		afterOK := end == len(s) || !isASCIIWordByte(s[end])
		if beforeOK && afterOK {
			return true
		}
		start = pos + 1
	}
	return false
}

// RedactCardJSON masks sensitive values in display text and Markdown nodes of an interactive card
// JSON copy while leaving structural keys, callback payloads (value/behaviors/confirm_value/form_value),
// interactive form initial values (default_value/initial_option*/initial_date*/initial_time*),
// non-summary config settings, <at> mentions, and non-email URLs untouched.
//
// When cats specifies a strict subset of categories and produces zero hits on the card, it falls
// back to all four categories. When hits > 0, fallback is redacted with the same effective
// categories and note (if non-empty) is appended once as a grey notation footer on the card.
// Calling RedactCardJSON again on its own output is strictly idempotent (hits == 0).
func RedactCardJSON(cardJSON, fallback string, cats []string, note string) (redactedCard, redactedFallback string, hits int) {
	if strings.TrimSpace(cardJSON) == "" {
		return cardJSON, fallback, 0
	}
	root, ok := decodeCardJSONObject(cardJSON)
	if !ok {
		return cardJSON, fallback, 0
	}

	mask := maskFromCategories(cats)
	redactedRoot, cardHits := redactCardRoot(root, mask)
	effectiveMask := mask
	if cardHits == 0 && mask != auditMaskAll {
		redactedRoot, cardHits = redactCardRoot(root, auditMaskAll)
		effectiveMask = auditMaskAll
	}
	if cardHits == 0 {
		return cardJSON, fallback, 0
	}

	if note != "" {
		appendAuditRedactedNote(redactedRoot, note)
	}
	encoded, ok := encodeCardJSONObject(redactedRoot)
	if !ok {
		return cardJSON, fallback, 0
	}
	redactedFB, _ := redactSensitiveText(fallback, effectiveMask, false)
	return encoded, redactedFB, cardHits
}

func decodeCardJSONObject(raw string) (map[string]any, bool) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil || root == nil {
		return nil, false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, false
	}
	return root, true
}

func encodeCardJSONObject(root map[string]any) (string, bool) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(root); err != nil {
		return "", false
	}
	return strings.TrimSuffix(b.String(), "\n"), true
}

func redactCardRoot(root map[string]any, mask uint8) (map[string]any, int) {
	hits := 0
	redacted := redactCardNode(root, "", mask, &hits, false)
	m, ok := redacted.(map[string]any)
	if !ok {
		return root, 0
	}
	return m, hits
}

func redactCardNode(node any, key string, mask uint8, hits *int, markdown bool) any {
	switch v := node.(type) {
	case string:
		if key != "" {
			if _, skip := auditStructuralKeys[key]; skip {
				return v
			}
			if _, isLink := auditLinkKeys[key]; isLink {
				if mask&auditMaskEmail == 0 || len(v) < len("mailto:") || !strings.EqualFold(v[:len("mailto:")], "mailto:") {
					return v
				}
				target, n := redactSensitiveText(v[len("mailto:"):], auditMaskEmail, false)
				*hits += n
				return v[:len("mailto:")] + target
			}
		}
		out, n := redactSensitiveText(v, mask, markdown)
		*hits += n
		return out

	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = redactCardNode(item, key, mask, hits, markdown)
		}
		return out

	case map[string]any:
		tag, _ := v["tag"].(string)
		_, isMarkdownNode := auditMarkdownTags[tag]
		var mdCols map[string]bool
		if tag == "table" {
			if cols, ok := v["columns"].([]any); ok {
				for _, rawCol := range cols {
					col, ok := rawCol.(map[string]any)
					if !ok {
						continue
					}
					dt, _ := col["data_type"].(string)
					if dt == "lark_md" || dt == "markdown" {
						if name, ok := col["name"].(string); ok && name != "" {
							if mdCols == nil {
								mdCols = map[string]bool{}
							}
							mdCols[name] = true
						}
					}
				}
			}
		}
		out := make(map[string]any, len(v))
		for childKey, child := range v {
			if _, skip := auditSkippedSubtrees[childKey]; skip {
				out[childKey] = child
				continue
			}
			if childKey == "config" {
				// Preserve all card config settings verbatim, only redacting display text inside config.summary.
				out[childKey] = redactCardConfig(child, mask, hits)
				continue
			}
			if tag == "table" && childKey == "rows" {
				if rows, ok := child.([]any); ok {
					outRows := make([]any, len(rows))
					for i, rawRow := range rows {
						row, ok := rawRow.(map[string]any)
						if !ok {
							outRows[i] = redactCardNode(rawRow, childKey, mask, hits, false)
							continue
						}
						outRow := make(map[string]any, len(row))
						for cellKey, cellVal := range row {
							outRow[cellKey] = redactCardNode(cellVal, "", mask, hits, mdCols[cellKey])
						}
						outRows[i] = outRow
					}
					out[childKey] = outRows
					continue
				}
			}
			childMarkdown := isMarkdownNode && (childKey == "content" || childKey == "text")
			out[childKey] = redactCardNode(child, childKey, mask, hits, childMarkdown)
		}
		return out

	default:
		return node
	}
}

// redactCardConfig preserves card configuration flags verbatim while redacting display text inside
// config.summary (which botcard.NewCard populates from message preview text and Feishu's audit scans).
func redactCardConfig(node any, mask uint8, hits *int) any {
	cfg, ok := node.(map[string]any)
	if !ok {
		return node
	}
	rawSummary, hasSummary := cfg["summary"]
	if !hasSummary {
		return node
	}
	summary, ok := rawSummary.(map[string]any)
	if !ok {
		return node
	}
	outSummary := make(map[string]any, len(summary))
	changed := false
	for k, v := range summary {
		switch k {
		case "content":
			if s, ok := v.(string); ok {
				red, n := redactSensitiveText(s, mask, false)
				*hits += n
				if n > 0 {
					changed = true
				}
				outSummary[k] = red
				continue
			}
		case "i18n_content":
			if m, ok := v.(map[string]any); ok {
				outI18n := make(map[string]any, len(m))
				for lk, lv := range m {
					if ls, ok := lv.(string); ok {
						red, n := redactSensitiveText(ls, mask, false)
						*hits += n
						if n > 0 {
							changed = true
						}
						outI18n[lk] = red
					} else {
						outI18n[lk] = lv
					}
				}
				outSummary[k] = outI18n
				continue
			}
		}
		outSummary[k] = v
	}
	if !changed {
		return node
	}
	outCfg := make(map[string]any, len(cfg))
	for k, v := range cfg {
		if k == "summary" {
			outCfg[k] = outSummary
		} else {
			outCfg[k] = v
		}
	}
	return outCfg
}

func appendAuditRedactedNote(card map[string]any, note string) {
	if body, ok := card["body"].(map[string]any); ok {
		if els, ok := body["elements"].([]any); ok {
			for _, raw := range els {
				if el, ok := raw.(map[string]any); ok && el["element_id"] == auditRedactedElementID {
					return
				}
			}
			noteEl := map[string]any{
				"tag":        "div",
				"element_id": auditRedactedElementID,
				"text": map[string]any{
					"tag":        "plain_text",
					"content":    note,
					"text_size":  "notation",
					"text_color": "grey",
				},
			}
			body["elements"] = append(els, noteEl)
			return
		}
	}
	if els, ok := card["elements"].([]any); ok {
		for _, raw := range els {
			el, ok := raw.(map[string]any)
			if !ok || el["tag"] != "note" {
				continue
			}
			if sub, ok := el["elements"].([]any); ok && len(sub) == 1 {
				if pt, ok := sub[0].(map[string]any); ok && pt["content"] == note {
					return
				}
			}
		}
		noteEl := map[string]any{
			"tag": "note",
			"elements": []any{
				map[string]any{"tag": "plain_text", "content": note},
			},
		}
		card["elements"] = append(els, noteEl)
	}
}

func redactSensitiveText(text string, mask uint8, markdown bool) (string, int) {
	if mask == 0 || text == "" {
		return text, 0
	}
	var codeRanges [][]int
	if markdown && strings.Contains(text, "`") {
		codeRanges = auditMarkdownCodeRe().FindAllStringIndex(text, -1)
	}

	var b strings.Builder
	hits := 0
	last := 0
	urlMask := mask & auditMaskEmail

	for _, loc := range auditProtectedRe().FindAllStringIndex(text, -1) {
		start, end := loc[0], loc[1]
		if start > last {
			seg, n := redactSegment(text[last:start], last, mask, markdown, codeRanges)
			hits += n
			if n > 0 || b.Len() > 0 {
				if b.Len() == 0 {
					b.Grow(len(text) + 16)
					b.WriteString(text[:last])
				}
				b.WriteString(seg)
			}
		}
		span := text[start:end]
		if len(span) >= 3 && strings.EqualFold(span[:3], "<at") {
			if b.Len() > 0 {
				b.WriteString(span)
			}
		} else {
			kept, n := redactSegment(span, start, urlMask, markdown, codeRanges)
			hits += n
			if n > 0 || b.Len() > 0 {
				if b.Len() == 0 {
					b.Grow(len(text) + 16)
					b.WriteString(text[:start])
				}
				b.WriteString(kept)
			}
		}
		last = end
	}

	if last < len(text) {
		seg, n := redactSegment(text[last:], last, mask, markdown, codeRanges)
		hits += n
		if n > 0 || b.Len() > 0 {
			if b.Len() == 0 {
				b.Grow(len(text) + 16)
				b.WriteString(text[:last])
			}
			b.WriteString(seg)
		}
	}

	if hits == 0 {
		return text, 0
	}
	return b.String(), hits
}

func redactSegment(seg string, baseOffset int, mask uint8, markdown bool, codeRanges [][]int) (string, int) {
	if mask == 0 || seg == "" {
		return seg, 0
	}
	// If markdown is active, slice seg along code-span boundaries so every sub-segment has a uniform mask token.
	if markdown && len(codeRanges) > 0 {
		return redactSegmentWithCodeRanges(seg, baseOffset, mask, codeRanges)
	}
	star := "*"
	if markdown {
		star = `\*`
	}
	return redactPlainSegment(seg, mask, star)
}

func redactSegmentWithCodeRanges(seg string, baseOffset int, mask uint8, codeRanges [][]int) (string, int) {
	segEnd := baseOffset + len(seg)
	var b strings.Builder
	hits := 0
	cur := baseOffset

	for _, r := range codeRanges {
		if r[1] <= cur {
			continue
		}
		if r[0] >= segEnd {
			break
		}
		if r[0] > cur {
			chunk := seg[cur-baseOffset : r[0]-baseOffset]
			red, n := redactPlainSegment(chunk, mask, `\*`)
			hits += n
			if n > 0 || b.Len() > 0 {
				if b.Len() == 0 {
					b.Grow(len(seg) + 16)
					b.WriteString(seg[:cur-baseOffset])
				}
				b.WriteString(red)
			}
			cur = r[0]
		}
		codeEnd := min(r[1], segEnd)
		if codeEnd > cur {
			chunk := seg[cur-baseOffset : codeEnd-baseOffset]
			red, n := redactPlainSegment(chunk, mask, "*")
			hits += n
			if n > 0 || b.Len() > 0 {
				if b.Len() == 0 {
					b.Grow(len(seg) + 16)
					b.WriteString(seg[:cur-baseOffset])
				}
				b.WriteString(red)
			}
			cur = codeEnd
		}
	}
	if cur < segEnd {
		chunk := seg[cur-baseOffset:]
		red, n := redactPlainSegment(chunk, mask, `\*`)
		hits += n
		if n > 0 || b.Len() > 0 {
			if b.Len() == 0 {
				b.Grow(len(seg) + 16)
				b.WriteString(seg[:cur-baseOffset])
			}
			b.WriteString(red)
		}
	}
	if hits == 0 {
		return seg, 0
	}
	return b.String(), hits
}

func redactPlainSegment(text string, mask uint8, star string) (string, int) {
	out := text
	hits := 0
	if mask&auditMaskEmail != 0 && strings.Contains(out, "@") {
		var n int
		out, n = redactEmails(out, star)
		hits += n
	}
	// Redact ID cards before bank cards because an 18-digit ID card can also pass Luhn.
	if mask&auditMaskIDCard != 0 {
		var n int
		out, n = redactIDCards(out, star)
		hits += n
	}
	if mask&auditMaskBankCard != 0 {
		var n int
		out, n = redactBankCards(out, star)
		hits += n
	}
	if mask&auditMaskPhone != 0 {
		var n int
		out, n = redactPhones(out, star)
		hits += n
	}
	return out, hits
}

func redactEmails(text, star string) (string, int) {
	re := auditEmailCoreRe()
	var b strings.Builder
	hits := 0
	written := 0
	for pos := 0; pos < len(text); {
		loc := re.FindStringSubmatchIndex(text[pos:])
		if loc == nil {
			break
		}
		start := pos + loc[0]
		end := pos + loc[1]
		local := text[pos+loc[2] : pos+loc[3]]
		tld := text[pos+loc[6] : pos+loc[7]]

		if validEmailBoundaries(text, start, end) {
			if _, isExt := auditCodeExtensionTLDs[strings.ToLower(tld)]; !isExt {
				if _, isLabel := auditCodeLabelLocals[local]; !isLabel {
					if b.Len() == 0 {
						b.Grow(len(text) + 16)
					}
					b.WriteString(text[written:start])
					b.WriteString(strings.Repeat(star, len(local)+1))
					b.WriteString(text[start+len(local)+1 : end])
					hits++
					written = end
					pos = end
					continue
				}
			}
		}
		_, size := utf8.DecodeRuneInString(text[start:])
		pos = start + max(size, 1)
	}
	if hits == 0 {
		return text, 0
	}
	b.WriteString(text[written:])
	return b.String(), hits
}

func validEmailBoundaries(text string, start, end int) bool {
	if start > 0 {
		prev := text[start-1]
		if isEmailLocalByte(prev) {
			return false
		}
		// Reject a single leading slash (e.g. @scope/pkg@example.com), while allowing "://" (ssh://git@host).
		if prev == '/' && !(start >= 2 && text[start-2] == '/') {
			return false
		}
	}
	if end < len(text) {
		next := text[end]
		if isASCIIAlnum(next) || next == '-' {
			return false
		}
		if next == '.' && end+1 < len(text) && isASCIIAlnum(text[end+1]) {
			return false
		}
	}
	return true
}

func redactIDCards(text, star string) (string, int) {
	return replaceNumericMatches(text, auditIDCardRe(), func(match string) (string, bool) {
		if !idCardValid(match) {
			return "", false
		}
		return strings.Repeat(star, len(match)), true
	})
}

func redactBankCards(text, star string) (string, int) {
	return replaceNumericMatches(text, auditBankCardRe(), func(match string) (string, bool) {
		digits := stripSpaceHyphen(match)
		if len(digits) < 15 || len(digits) > 19 || !bankCardPrefixValid(digits) || !luhnValid(digits) {
			return "", false
		}
		return maskDigits(match, star), true
	})
}

func redactPhones(text, star string) (string, int) {
	out, hits := replaceNumericMatches(text, auditMobileRe(), func(match string) (string, bool) {
		return maskDigits(match, star), true
	})
	out2, hits2 := replaceNumericMatches(out, auditLandlineRe(), func(match string) (string, bool) {
		return maskDigits(match, star), true
	})
	return out2, hits + hits2
}

func replaceNumericMatches(text string, re *regexp.Regexp, fn func(match string) (string, bool)) (string, int) {
	var b strings.Builder
	hits := 0
	written := 0
	for pos := 0; pos < len(text); {
		loc := re.FindStringIndex(text[pos:])
		if loc == nil {
			break
		}
		start := pos + loc[0]
		end := pos + loc[1]
		if validNumericBoundaries(text, start, end) {
			if repl, ok := fn(text[start:end]); ok {
				if b.Len() == 0 {
					b.Grow(len(text) + 16)
				}
				b.WriteString(text[written:start])
				b.WriteString(repl)
				hits++
				written = end
				pos = end
				continue
			}
		}
		_, size := utf8.DecodeRuneInString(text[start:])
		pos = start + max(size, 1)
	}
	if hits == 0 {
		return text, 0
	}
	b.WriteString(text[written:])
	return b.String(), hits
}

func validNumericBoundaries(text string, start, end int) bool {
	if start > 0 {
		prev := text[start-1]
		if isASCIIWordByte(prev) || prev == '.' || prev == '+' || prev == '-' || prev == '/' {
			return false
		}
	}
	if end < len(text) {
		next := text[end]
		if isASCIIWordByte(next) || next == '-' {
			return false
		}
		if next == '.' && end+1 < len(text) && isASCIIDigit(text[end+1]) {
			return false
		}
	}
	return true
}

func maskDigits(s, star string) string {
	var b strings.Builder
	b.Grow(len(s) * len(star))
	for i := 0; i < len(s); i++ {
		if isASCIIDigit(s[i]) {
			b.WriteString(star)
		} else {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func stripSpaceHyphen(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' && s[i] != '-' && s[i] != '\t' && s[i] != '\n' && s[i] != '\r' {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func idCardValid(id string) bool {
	if len(id) != 18 {
		return false
	}
	year, err1 := strconv.Atoi(id[6:10])
	month, err2 := strconv.Atoi(id[10:12])
	day, err3 := strconv.Atoi(id[12:14])
	if err1 != nil || err2 != nil || err3 != nil {
		return false
	}
	dt := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	if dt.Year() != year || int(dt.Month()) != month || dt.Day() != day {
		return false
	}
	sum := 0
	for i := 0; i < 17; i++ {
		d := id[i] - '0'
		if d > 9 {
			return false
		}
		sum += int(d) * idCardWeights[i]
	}
	got := id[17]
	if got == 'x' {
		got = 'X'
	}
	return got == idCardCheckChars[sum%11]
}

func bankCardPrefixValid(digits string) bool {
	n := len(digits)
	if strings.HasPrefix(digits, "62") {
		return n >= 16 && n <= 19
	}
	if strings.HasPrefix(digits, "4") {
		return n == 16 || n == 19
	}
	if len(digits) >= 2 && digits[0] == '5' && digits[1] >= '1' && digits[1] <= '5' {
		return n == 16
	}
	if len(digits) >= 4 {
		head4, err := strconv.Atoi(digits[:4])
		if err == nil && head4 >= 2221 && head4 <= 2720 {
			return n == 16
		}
	}
	if len(digits) >= 2 && digits[0] == '3' && (digits[1] == '4' || digits[1] == '7') {
		return n == 15
	}
	return false
}

func luhnValid(digits string) bool {
	sum := 0
	dbl := false
	for i := len(digits) - 1; i >= 0; i-- {
		if !isASCIIDigit(digits[i]) {
			return false
		}
		d := int(digits[i] - '0')
		if dbl {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		dbl = !dbl
	}
	return sum%10 == 0
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || isASCIIDigit(b)
}

func isASCIIWordByte(b byte) bool {
	return isASCIIAlnum(b) || b == '_'
}

func isEmailLocalByte(b byte) bool {
	return isASCIIAlnum(b) || b == '_' || b == '%' || b == '+' || b == '-'
}
