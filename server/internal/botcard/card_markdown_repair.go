package botcard

import (
	"math"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

const bareURLMaxLabelRunes = 60

var bareURLLabelEscaper = strings.NewReplacer(
	`\`, "&#92;",
	"[", "&#91;",
	"]", "&#93;",
	"_", "&#95;",
	"*", "&#42;",
	"~", "&#126;",
	"`", "&#96;",
)

var imageAltEscaper = strings.NewReplacer(
	`\`, "&#92;",
	"[", "&#91;",
	"]", "&#93;",
	"_", "&#95;",
	"*", "&#42;",
	"~", "&#126;",
	"`", "&#96;",
	"<", "&#60;",
	">", "&#62;",
	"|", "&#124;",
)

const (
	nonProseNone = iota
	nonProseInlineCode
	nonProseImage
	nonProseExplicitLink
	nonProseRefLink
	nonProseAutolink
	nonProseFeishuTag
)

// rewriteExternalMarkdownImages rewrites non-Feishu Markdown images (`![alt](dest)`) outside fenced/indented code,
// inline code, reference link definitions, autolinks, and Feishu tags so Feishu Card 2.0 does not reject the whole
// card with 230099:
//   - Feishu-hosted image keys (`^img_v\d+_[A-Za-z0-9_-]+$`) are preserved verbatim.
//   - Images inside explicit or reference link labels (e.g. `[![CI](https://...)](https://...)`) degrade to their
//     escaped alt text (or a short URL/basename fallback) to avoid invalid nested links.
//   - External HTTP(S) images outside links become `[label](encoded-url)`.
//   - Local paths, `data:` URIs, and other non-HTTP(S) destinations degrade to escaped alt text (or `[image]`).
//
// The transform is strictly idempotent.
func rewriteExternalMarkdownImages(s string) string {
	if !strings.Contains(s, "![") {
		return s
	}
	return transformMarkdownProseLines(s, rewriteExternalMarkdownImagesLine)
}

func rewriteExternalMarkdownImagesLine(line string) string {
	if !strings.Contains(line, "![") {
		return line
	}
	return rewriteExternalMarkdownImagesSpan(line, false)
}

func rewriteExternalMarkdownImagesSpan(s string, inLink bool) string {
	if !strings.Contains(s, "![") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if end, kind := nextNonProseSpan(s, i); kind != nonProseNone {
			span := s[i:end]
			switch kind {
			case nonProseImage:
				b.WriteString(rewriteInlineImage(span, inLink))
			case nonProseExplicitLink, nonProseRefLink:
				if strings.Contains(span, "![") {
					if closeBracket := findClosingBracket(span, 0); closeBracket > 0 {
						b.WriteByte('[')
						b.WriteString(rewriteExternalMarkdownImagesSpan(span[1:closeBracket], true))
						b.WriteString(span[closeBracket:])
						i = end
						continue
					}
				}
				b.WriteString(span)
			default:
				b.WriteString(span)
			}
			i = end
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func rewriteInlineImage(span string, inLink bool) string {
	closeBracket := findClosingBracket(span, 1)
	if closeBracket < 1 || closeBracket+1 >= len(span) || span[closeBracket+1] != '(' || span[len(span)-1] != ')' {
		return span
	}
	alt := strings.TrimSpace(span[2:closeBracket])
	dest := parseImageDest(span[closeBracket+2 : len(span)-1])
	if isFeishuImageKey(dest) {
		return span
	}

	var label string
	if alt != "" {
		label = imageAltEscaper.Replace(unescapeMarkdownPunct(alt))
	}
	encodedURL, isHTTP := normalizeImageLinkDest(dest)

	if inLink {
		if label != "" {
			return label
		}
		if isHTTP {
			return strings.ReplaceAll(bareURLLabel(dest), "|", "&#124;")
		}
		if name := shortPathBasename(dest); name != "" {
			return name
		}
		return "image"
	}

	if isHTTP {
		if label == "" {
			label = strings.ReplaceAll(bareURLLabel(dest), "|", "&#124;")
		}
		return "[" + label + "](" + encodedURL + ")"
	}

	if label != "" {
		return label
	}
	return "[image]"
}

// isFeishuImageKey reports whether s matches Feishu's hosted image key format (`^img_v\d+_[A-Za-z0-9_-]+$`).
func isFeishuImageKey(s string) bool {
	if !strings.HasPrefix(s, "img_v") {
		return false
	}
	i := len("img_v")
	digitsStart := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == digitsStart || i >= len(s) || s[i] != '_' {
		return false
	}
	i++
	if i >= len(s) {
		return false
	}
	for ; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// parseImageDest extracts the Markdown image destination from inside `(...)`, handling angle-bracket destinations,
// balanced inner parentheses, backslash-escaped punctuation, and optional titles.
func parseImageDest(inner string) string {
	rest := strings.TrimSpace(inner)
	if rest == "" {
		return ""
	}
	if rest[0] == '<' {
		for i := 1; i < len(rest); i++ {
			if rest[i] == '\\' && i+1 < len(rest) {
				i++
				continue
			}
			if rest[i] == '>' {
				return unescapeMarkdownPunct(rest[1:i])
			}
		}
		return ""
	}
	depth := 0
	i := 0
	for i < len(rest) {
		ch := rest[i]
		if ch == '\\' && i+1 < len(rest) {
			i += 2
			continue
		}
		if (ch == ' ' || ch == '\t') && depth == 0 {
			break
		}
		if ch == '(' {
			depth++
		} else if ch == ')' && depth > 0 {
			depth--
		}
		i++
	}
	return unescapeMarkdownPunct(rest[:i])
}

func unescapeMarkdownPunct(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && isASCIIPunct(s[i+1]) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isASCIIPunct(c byte) bool {
	return (c >= '!' && c <= '/') || (c >= ':' && c <= '@') || (c >= '[' && c <= '`') || (c >= '{' && c <= '~')
}

func normalizeImageLinkDest(dest string) (string, bool) {
	if !hasHTTPScheme(dest) || strings.ContainsAny(dest, "\r\n\t\x00<>") {
		return "", false
	}
	if strings.ContainsRune(dest, ' ') {
		dest = strings.ReplaceAll(dest, " ", "%20")
	}
	if !validBareHTTPURL(dest) {
		return "", false
	}
	return linkAddress(dest), true
}

func shortPathBasename(dest string) string {
	if colon := strings.IndexByte(dest, ':'); colon > 0 {
		if !(colon == 1 && len(dest) > 2 && (dest[2] == '\\' || dest[2] == '/')) {
			if !hasPrefixFold(dest, "file://") {
				return ""
			}
			dest = dest[len("file://"):]
		}
	}
	if q := strings.IndexAny(dest, "?#"); q >= 0 {
		dest = dest[:q]
	}
	dest = strings.TrimRight(dest, `/\`)
	if dest == "" {
		return ""
	}
	if idx := strings.LastIndexAny(dest, `/\`); idx >= 0 {
		dest = dest[idx+1:]
	}
	dest = strings.TrimSpace(dest)
	if dest == "" || dest == "." || dest == ".." {
		return ""
	}
	return imageAltEscaper.Replace(clipRunes(dest, bareURLMaxLabelRunes))
}

// repairStrongPunctuation fixes same-line CommonMark flanking failures on `**...**` spans by moving movable inner
// boundary punctuation across the delimiter (e.g. `**label:**text` -> `**label**:text`,
// `prefix**(note)**suffix` -> `prefix(**note**)suffix`). Already-valid spans and non-prose regions are left
// unchanged, and the transform is idempotent.
func repairStrongPunctuation(s string) string {
	if !strings.Contains(s, "**") {
		return s
	}
	return transformMarkdownProseLines(s, repairStrongPunctuationLine)
}

// protectMarkdownURLs hardens HTTP(S) URLs in prose for Feishu Card 2.0 Markdown:
//   - Explicit `[label](url)` link destinations have link-breaking characters (`(`, `)`, `[`, `]`) percent-encoded
//     outside IPv6 host brackets while RFC 3986 unreserved `_` and `~` remain raw.
//   - Bare HTTP(S) URLs containing `_`, `~`, `(`, `)`, `[`, or `]` are wrapped into concise, syntax-safe
//     `[short-label](encoded-url)` links after trimming trailing prose punctuation and unmatched outer brackets.
//
// Non-prose regions (fenced/indented code, inline code, images, reference links/definitions, `<url>` autolinks, and
// Feishu tags) are skipped untouched. The transform is idempotent.
func protectMarkdownURLs(s string) string {
	if !strings.Contains(s, "://") {
		return s
	}
	return transformMarkdownProseLines(s, protectMarkdownURLsLine)
}

// transformMarkdownProseLines applies fn to each line outside fenced code blocks, indented code blocks, and reference
// link definitions.
func transformMarkdownProseLines(s string, fn func(string) string) string {
	return transformMarkdownLines(s, true, fn)
}

type markdownBlockTracker struct {
	fenceChar      byte
	fenceLen       int
	fenceMaxClose  int
	fenceMinIndent int
	listCols       []int // content columns of open containing list items, outermost first
	prevBlank      bool
	inIndentedCode bool
}

func newMarkdownBlockTracker() markdownBlockTracker {
	return markdownBlockTracker{prevBlank: true}
}

// step advances CommonMark code-block and list-container state for line and reports whether line is a code-block line
// (fence delimiter, fenced code body, or indented code body) that prose transforms must leave untouched.
func (t *markdownBlockTracker) step(line string) bool {
	if t.fenceChar != 0 {
		if isClosingFenceAt(line, t.fenceChar, t.fenceLen, t.fenceMaxClose) {
			t.fenceChar = 0
			t.fenceLen = 0
			t.fenceMaxClose = 0
			t.fenceMinIndent = 0
			t.prevBlank = false
			return true
		}
		if strings.TrimSpace(line) == "" {
			t.prevBlank = true
			return true
		}
		if t.fenceMinIndent > 0 && leadingIndentColumns(line) < t.fenceMinIndent {
			// A non-blank line outdented past the containing list item's content column ends that list item and
			// closes any unclosed fenced code block inside it; fall through to process this line normally.
			t.fenceChar = 0
			t.fenceLen = 0
			t.fenceMaxClose = 0
			t.fenceMinIndent = 0
		} else {
			t.prevBlank = false
			return true
		}
	}

	if strings.TrimSpace(line) == "" {
		t.prevBlank = true
		return false
	}

	indent := leadingIndentColumns(line)
	for len(t.listCols) > 0 && indent < t.listCols[len(t.listCols)-1] {
		t.listCols = t.listCols[:len(t.listCols)-1]
	}
	inList := len(t.listCols) > 0

	maxOpenIndent := 3
	if inList {
		maxOpenIndent = math.MaxInt
	}
	if ch, n, indentCols := openingFenceAt(line, maxOpenIndent); ch != 0 {
		t.fenceChar = ch
		t.fenceLen = n
		if inList {
			t.fenceMaxClose = indentCols + 3
			t.fenceMinIndent = t.listCols[len(t.listCols)-1]
		} else {
			t.fenceMaxClose = 3
			t.fenceMinIndent = 0
		}
		t.inIndentedCode = false
		t.prevBlank = false
		return true
	}

	if t.inIndentedCode {
		if indent >= 4 {
			t.prevBlank = false
			return true
		}
		t.inIndentedCode = false
	} else if indent >= 4 && t.prevBlank && !inList {
		t.inIndentedCode = true
		t.prevBlank = false
		return true
	}

	if contentCol, ok := listItemContentCol(line); ok && (inList || indent <= 3) {
		t.listCols = append(t.listCols, contentCol)
	}
	t.prevBlank = false
	return false
}

// listItemContentCol returns the CommonMark content column for a bullet or ordered list item line.
func listItemContentCol(line string) (int, bool) {
	idx, markerCol := leadingIndentPos(line)
	if idx >= len(line) {
		return 0, false
	}
	var afterMarker, markerWidth int
	switch line[idx] {
	case '-', '*', '+':
		if (line[idx] == '-' || line[idx] == '*') && isThematicBreak(line[idx:]) {
			return 0, false
		}
		afterMarker = idx + 1
		markerWidth = 1
	default:
		digits := 0
		for idx+digits < len(line) && line[idx+digits] >= '0' && line[idx+digits] <= '9' && digits < 9 {
			digits++
		}
		if digits == 0 || idx+digits >= len(line) || (line[idx+digits] != '.' && line[idx+digits] != ')') {
			return 0, false
		}
		afterMarker = idx + digits + 1
		markerWidth = digits + 1
	}
	markerEndCol := markerCol + markerWidth
	if afterMarker >= len(line) || line[afterMarker] == '\r' {
		return markerEndCol + 1, true
	}
	if line[afterMarker] != ' ' && line[afterMarker] != '\t' {
		return 0, false
	}
	col := markerEndCol
	pos := afterMarker
	for pos < len(line) {
		switch line[pos] {
		case ' ':
			col++
			pos++
		case '\t':
			col += 4 - (col % 4)
			pos++
		default:
			if line[pos] == '\r' || col-markerEndCol >= 5 {
				return markerEndCol + 1, true
			}
			return col, true
		}
	}
	return markerEndCol + 1, true
}

func isThematicBreak(rest string) bool {
	if len(rest) == 0 {
		return false
	}
	ch := rest[0]
	count := 0
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case ch:
			count++
		case ' ', '\t', '\r':
		default:
			return false
		}
	}
	return count >= 3
}

func transformMarkdownLines(s string, skipRefDefs bool, fn func(string) string) string {
	lines := strings.Split(s, "\n")
	tracker := newMarkdownBlockTracker()
	for i, line := range lines {
		if tracker.step(line) || strings.TrimSpace(line) == "" {
			continue
		}
		if skipRefDefs && isRefLinkDefLine(line) {
			continue
		}
		lines[i] = fn(line)
	}
	return strings.Join(lines, "\n")
}

func leadingIndentPos(line string) (idx, cols int) {
	for idx < len(line) {
		switch line[idx] {
		case ' ':
			cols++
			idx++
		case '\t':
			cols += 4 - (cols % 4)
			idx++
		default:
			return idx, cols
		}
	}
	return idx, cols
}

func leadingIndentColumns(line string) int {
	_, cols := leadingIndentPos(line)
	return cols
}

func openingFenceAt(line string, maxIndent int) (byte, int, int) {
	idx, cols := leadingIndentPos(line)
	if cols > maxIndent || idx >= len(line) {
		return 0, 0, 0
	}
	ch := line[idx]
	if ch != '`' && ch != '~' {
		return 0, 0, 0
	}
	j := idx
	for j < len(line) && line[j] == ch {
		j++
	}
	n := j - idx
	if n < 3 {
		return 0, 0, 0
	}
	if ch == '`' && strings.IndexByte(line[j:], '`') >= 0 {
		return 0, 0, 0
	}
	return ch, n, cols
}

func isClosingFenceAt(line string, ch byte, minLen, maxIndent int) bool {
	idx, cols := leadingIndentPos(line)
	if cols > maxIndent || idx >= len(line) {
		return false
	}
	j := idx
	for j < len(line) && line[j] == ch {
		j++
	}
	if j-idx < minLen {
		return false
	}
	for k := j; k < len(line); k++ {
		if line[k] != ' ' && line[k] != '\t' && line[k] != '\r' {
			return false
		}
	}
	return true
}

// isRefLinkDefLine reports whether line is a CommonMark link reference definition (`[label]: destination [title]`).
func isRefLinkDefLine(line string) bool {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i >= len(line) || line[i] != '[' {
		return false
	}
	closeBracket := findClosingBracket(line, i)
	if closeBracket < 0 || closeBracket == i+1 || closeBracket+1 >= len(line) || line[closeBracket+1] != ':' {
		return false
	}
	if strings.TrimSpace(line[i+1:closeBracket]) == "" {
		return false
	}
	rest := strings.TrimLeft(line[closeBracket+2:], " \t")
	if rest == "" {
		return false
	}
	var afterDest string
	if rest[0] == '<' {
		end := strings.IndexByte(rest[1:], '>')
		if end < 0 {
			return false
		}
		afterDest = rest[end+2:]
	} else {
		j := 0
		for j < len(rest) && rest[j] != ' ' && rest[j] != '\t' && rest[j] != '\r' {
			j++
		}
		if j == 0 {
			return false
		}
		afterDest = rest[j:]
	}
	afterDest = strings.TrimSpace(afterDest)
	if afterDest == "" {
		return true
	}
	first, last := afterDest[0], afterDest[len(afterDest)-1]
	return (first == '"' && last == '"' && len(afterDest) >= 2) ||
		(first == '\'' && last == '\'' && len(afterDest) >= 2) ||
		(first == '(' && last == ')' && len(afterDest) >= 2)
}

// nextNonProseSpan checks whether a non-prose inline construct starts at line[i].
func nextNonProseSpan(line string, i int) (int, int) {
	if escapedAt(line[:i]) {
		return -1, nonProseNone
	}
	switch line[i] {
	case '`':
		if end := scanInlineCode(line, i); end > i {
			return end, nonProseInlineCode
		}
	case '!':
		if i+1 < len(line) && line[i+1] == '[' {
			if end, kind := scanLinkOrImage(line, i+1, true); end > i {
				return end, kind
			}
		}
	case '[':
		if end, kind := scanLinkOrImage(line, i, false); end > i {
			return end, kind
		}
	case '<':
		if end := scanAutolink(line, i); end > i {
			return end, nonProseAutolink
		}
		if end := scanFeishuTag(line, i); end > i {
			return end, nonProseFeishuTag
		}
	}
	return -1, nonProseNone
}

func scanInlineCode(line string, start int) int {
	n := 0
	for start+n < len(line) && line[start+n] == '`' {
		n++
	}
	for i := start + n; i < len(line); i++ {
		if line[i] != '`' {
			continue
		}
		m := 0
		for i+m < len(line) && line[i+m] == '`' {
			m++
		}
		if m == n {
			return i + m
		}
		i += m - 1
	}
	return -1
}

// findClosingBracket finds the matching `]` for line[open] == `[`, respecting backslash escapes, inline code spans,
// and balanced nested brackets.
func findClosingBracket(line string, open int) int {
	depth := 0
	for i := open; i < len(line); i++ {
		if line[i] == '\\' && i+1 < len(line) {
			i++
			continue
		}
		if line[i] == '`' {
			if end := scanInlineCode(line, i); end > i {
				i = end - 1
				continue
			}
		}
		switch line[i] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// scanLinkOrImage scans `[label](dest)` / `[label][ref]` (and their `!...` image counterparts) starting at the `[`.
func scanLinkOrImage(line string, openBracket int, isImage bool) (int, int) {
	closeBracket := findClosingBracket(line, openBracket)
	if closeBracket < 0 || closeBracket+1 >= len(line) {
		return -1, nonProseNone
	}
	switch line[closeBracket+1] {
	case '(':
		if closeParen := scanLinkParens(line, closeBracket+1); closeParen > closeBracket+1 {
			if isImage {
				return closeParen + 1, nonProseImage
			}
			return closeParen + 1, nonProseExplicitLink
		}
	case '[':
		if refEnd := findClosingBracket(line, closeBracket+1); refEnd > closeBracket+1 {
			if isImage {
				return refEnd + 1, nonProseImage
			}
			return refEnd + 1, nonProseRefLink
		}
	}
	return -1, nonProseNone
}

// scanLinkParens returns the index of the closing `)` matching line[openParen] == `(`, honoring backslash escapes,
// angle-bracket destinations, balanced inner parentheses, and quoted titles.
func scanLinkParens(line string, openParen int) int {
	depth := 0
	var quote byte
	inAngle := false
	beforeDest := true
	seenSpace := false
	for i := openParen; i < len(line); i++ {
		ch := line[i]
		if ch == '\\' && i+1 < len(line) {
			beforeDest = false
			i++
			continue
		}
		if inAngle {
			if ch == '>' {
				inAngle = false
			}
			continue
		}
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			continue
		}
		if i > openParen && beforeDest {
			if ch == ' ' || ch == '\t' {
				continue
			}
			beforeDest = false
			if ch == '<' {
				inAngle = true
				continue
			}
		}
		if seenSpace && (ch == '"' || ch == '\'') {
			quote = ch
			continue
		}
		if ch == ' ' || ch == '\t' {
			if i > openParen {
				seenSpace = true
			}
			continue
		}
		switch ch {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func scanAutolink(line string, start int) int {
	rest := line[start:]
	if len(rest) < 3 || rest[0] != '<' {
		return -1
	}
	closeIdx := strings.IndexByte(rest[1:], '>')
	if closeIdx <= 0 {
		return -1
	}
	inner := rest[1 : 1+closeIdx]
	if strings.ContainsAny(inner, " \t\r\n<>") {
		return -1
	}
	switch {
	case hasPrefixFold(inner, "https://") && len(inner) > len("https://"):
	case hasPrefixFold(inner, "http://") && len(inner) > len("http://"):
	case hasPrefixFold(inner, "mailto:") && len(inner) > len("mailto:"):
	default:
		return -1
	}
	return start + 1 + closeIdx + 1
}

func scanFeishuTag(line string, start int) int {
	rest := line[start:]
	if len(rest) < 4 || rest[0] != '<' {
		return -1
	}
	closing := rest[1] == '/'
	nameStart := 1
	if closing {
		nameStart = 2
	}
	var tag string
	for _, cand := range []string{"text_tag", "font", "at"} {
		if hasPrefixFold(rest[nameStart:], cand) {
			after := nameStart + len(cand)
			if after < len(rest) && (rest[after] == '>' || rest[after] == ' ' || rest[after] == '\t' || rest[after] == '/') {
				tag = cand
				break
			}
		}
	}
	if tag == "" {
		return -1
	}
	gt := strings.IndexByte(rest, '>')
	if gt < 0 {
		return -1
	}
	tagEnd := start + gt + 1
	if closing || (gt > 0 && rest[gt-1] == '/') {
		return tagEnd
	}
	closeNeedle := "</" + tag + ">"
	if rel := indexFold(line[tagEnd:], closeNeedle); rel >= 0 {
		return tagEnd + rel + len(closeNeedle)
	}
	return tagEnd
}

func hasHTTPScheme(s string) bool {
	return hasPrefixFold(s, "https://") || hasPrefixFold(s, "http://")
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func indexFold(s, needle string) int {
	if len(needle) == 0 || len(s) < len(needle) {
		return -1
	}
	for i := 0; i+len(needle) <= len(s); i++ {
		if strings.EqualFold(s[i:i+len(needle)], needle) {
			return i
		}
	}
	return -1
}

// --- Strong emphasis punctuation repair ---

type strongRepair struct {
	start, end int
	repl       string
}

func repairStrongPunctuationLine(line string) string {
	if !strings.Contains(line, "**") {
		return line
	}
	var (
		delims []int
		skips  [][2]int
	)
	for i := 0; i < len(line); {
		if end, kind := nextNonProseSpan(line, i); kind != nonProseNone {
			skips = append(skips, [2]int{i, end})
			i = end
			continue
		}
		if line[i] == '*' {
			j := i
			for j < len(line) && line[j] == '*' {
				j++
			}
			if j-i == 2 && !escapedAt(line[:i]) {
				delims = append(delims, i)
			}
			i = j
			continue
		}
		i++
	}
	if len(delims) < 2 {
		return line
	}

	var repairs []strongRepair
	openPos := -1
	for _, pos := range delims {
		before := beforeRune(line, pos)
		after := afterRune(line, pos+2)
		canOpen := after != 0 && !isCMWhitespace(after)
		canClose := before != 0 && !isCMWhitespace(before)
		if openPos < 0 {
			if canOpen {
				openPos = pos
			}
			continue
		}
		if canClose {
			if repl, ok := tryRepairStrongSpan(line, openPos, pos, skips); ok {
				repairs = append(repairs, strongRepair{start: openPos, end: pos + 2, repl: repl})
			}
			openPos = -1
			continue
		}
		if canOpen {
			openPos = pos
		}
	}
	if len(repairs) == 0 {
		return line
	}

	var b strings.Builder
	b.Grow(len(line))
	last := 0
	for _, r := range repairs {
		b.WriteString(line[last:r.start])
		b.WriteString(r.repl)
		last = r.end
	}
	b.WriteString(line[last:])
	return b.String()
}

func tryRepairStrongSpan(line string, openPos, closePos int, skips [][2]int) (string, bool) {
	innerStart := openPos + 2
	innerEnd := closePos
	if innerStart >= innerEnd {
		return "", false
	}
	outerBefore := beforeRune(line, openPos)
	outerAfter := afterRune(line, closePos+2)
	innerFirst, _ := utf8.DecodeRuneInString(line[innerStart:innerEnd])
	innerLast, _ := utf8.DecodeLastRuneInString(line[innerStart:innerEnd])

	openOK := isLeftFlanking(outerBefore, innerFirst)
	closeOK := isRightFlanking(innerLast, outerAfter)
	if openOK && closeOK {
		return "", false
	}

	leadEnd := innerStart
	if !openOK {
		for leadEnd < innerEnd {
			r, sz := utf8.DecodeRuneInString(line[leadEnd:innerEnd])
			if !isMovablePunct(r) || overlapsSkip(leadEnd, leadEnd+sz, skips) {
				break
			}
			leadEnd += sz
		}
	}

	trailStart := innerEnd
	if !closeOK {
		for trailStart > leadEnd {
			r, sz := utf8.DecodeLastRuneInString(line[leadEnd:trailStart])
			if !isMovablePunct(r) || overlapsSkip(trailStart-sz, trailStart, skips) {
				break
			}
			if r == ';' && endsWithHTMLEntity(line[leadEnd:trailStart]) {
				break
			}
			trailStart -= sz
		}
	}

	if leadEnd == innerStart && trailStart == innerEnd {
		return "", false
	}
	core := line[leadEnd:trailStart]
	if core == "" {
		return "", false
	}
	newFirst, _ := utf8.DecodeRuneInString(core)
	newLast, _ := utf8.DecodeLastRuneInString(core)
	if isCMWhitespace(newFirst) || isCMWhitespace(newLast) {
		return "", false
	}

	newOuterBefore := outerBefore
	if leadEnd > innerStart {
		newOuterBefore, _ = utf8.DecodeLastRuneInString(line[innerStart:leadEnd])
	}
	newOuterAfter := outerAfter
	if trailStart < innerEnd {
		newOuterAfter, _ = utf8.DecodeRuneInString(line[trailStart:innerEnd])
	}

	newOpenOK := isLeftFlanking(newOuterBefore, newFirst)
	newCloseOK := isRightFlanking(newLast, newOuterAfter)
	if openOK && !newOpenOK {
		return "", false
	}
	if closeOK && !newCloseOK {
		return "", false
	}
	if leadEnd > innerStart && !newOpenOK {
		return "", false
	}
	if trailStart < innerEnd && !newCloseOK {
		return "", false
	}

	return line[innerStart:leadEnd] + "**" + core + "**" + line[trailStart:innerEnd], true
}

func overlapsSkip(start, end int, skips [][2]int) bool {
	for _, s := range skips {
		if s[0] < end && start < s[1] {
			return true
		}
	}
	return false
}

func beforeRune(s string, idx int) rune {
	if idx <= 0 {
		return 0
	}
	r, _ := utf8.DecodeLastRuneInString(s[:idx])
	return r
}

func afterRune(s string, idx int) rune {
	if idx >= len(s) {
		return 0
	}
	r, _ := utf8.DecodeRuneInString(s[idx:])
	return r
}

func isCMWhitespace(r rune) bool {
	return r == 0 || r == '\t' || r == '\n' || r == '\f' || r == '\r' || unicode.Is(unicode.Zs, r)
}

func isCMPunct(r rune) bool {
	return r != 0 && (unicode.IsPunct(r) || unicode.IsSymbol(r))
}

func isLeftFlanking(before, after rune) bool {
	if isCMWhitespace(after) {
		return false
	}
	if !isCMPunct(after) {
		return true
	}
	return isCMWhitespace(before) || isCMPunct(before)
}

func isRightFlanking(before, after rune) bool {
	if isCMWhitespace(before) {
		return false
	}
	if !isCMPunct(before) {
		return true
	}
	return isCMWhitespace(after) || isCMPunct(after)
}

func isMovablePunct(r rune) bool {
	if !isCMPunct(r) {
		return false
	}
	switch r {
	case '\\', '*', '_', '`', '[', ']', '<', '>', '|', '~', '&':
		return false
	}
	return true
}

// endsWithHTMLEntity reports whether s ends with an HTML character reference like `&amp;`, `&#60;`, or `&#x3c;`.
func endsWithHTMLEntity(s string) bool {
	if !strings.HasSuffix(s, ";") {
		return false
	}
	amp := strings.LastIndexByte(s, '&')
	if amp < 0 {
		return false
	}
	body := s[amp+1 : len(s)-1]
	if len(body) == 0 || len(body) > 32 {
		return false
	}
	if body[0] == '#' {
		if len(body) < 2 {
			return false
		}
		if body[1] == 'x' || body[1] == 'X' {
			if len(body) < 3 {
				return false
			}
			for i := 2; i < len(body); i++ {
				c := body[i]
				if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
					return false
				}
			}
			return true
		}
		for i := 1; i < len(body); i++ {
			if body[i] < '0' || body[i] > '9' {
				return false
			}
		}
		return true
	}
	for i := 0; i < len(body); i++ {
		c := body[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (i > 0 && c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

// --- URL protection ---

func protectMarkdownURLsLine(line string) string {
	if !strings.Contains(line, "://") {
		return line
	}
	var b strings.Builder
	b.Grow(len(line))
	for i := 0; i < len(line); {
		if end, kind := nextNonProseSpan(line, i); kind != nonProseNone {
			if kind == nonProseExplicitLink {
				b.WriteString(protectExplicitLink(line[i:end]))
			} else {
				b.WriteString(line[i:end])
			}
			i = end
			continue
		}
		if hasHTTPScheme(line[i:]) && (i == 0 || !isURLPrefixWordByte(line[i-1])) {
			rawEnd := scanRawBareURL(line, i)
			raw := line[i:rawEnd]
			trimmed := trimBareURL(raw, line[:i])
			if trimmed != "" && validBareHTTPURL(trimmed) {
				if needsBareURLProtection(trimmed) {
					b.WriteString("[")
					b.WriteString(bareURLLabel(trimmed))
					b.WriteString("](")
					b.WriteString(linkAddress(trimmed))
					b.WriteString(")")
					i += len(trimmed)
					continue
				}
				b.WriteString(trimmed)
				i += len(trimmed)
				continue
			}
		}
		b.WriteByte(line[i])
		i++
	}
	return b.String()
}

// protectExplicitLink percent-encodes link-breaking characters in the destination of an explicit `[label](url)` link
// while preserving IPv6 host brackets, RFC 3986 `_`/`~`, `<url>` angle-bracket targets, and optional link titles.
func protectExplicitLink(link string) string {
	closeBracket := findClosingBracket(link, 0)
	if closeBracket < 0 || closeBracket+1 >= len(link) || link[closeBracket+1] != '(' || link[len(link)-1] != ')' {
		return link
	}
	inner := link[closeBracket+2 : len(link)-1]
	leadLen := len(inner) - len(strings.TrimLeft(inner, " \t"))
	lead := inner[:leadLen]
	rest := inner[leadLen:]
	if rest == "" || rest[0] == '<' {
		return link
	}
	destEnd := 0
	for destEnd < len(rest) && rest[destEnd] != ' ' && rest[destEnd] != '\t' {
		destEnd++
	}
	dest := rest[:destEnd]
	tail := rest[destEnd:]
	if !hasHTTPScheme(dest) {
		return link
	}
	encoded := linkAddress(dest)
	if encoded == dest {
		return link
	}
	return link[:closeBracket+2] + lead + encoded + tail + ")"
}

func isURLPrefixWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func scanRawBareURL(line string, start int) int {
	i := start
	for i < len(line) {
		r, sz := utf8.DecodeRuneInString(line[i:])
		if isBareURLStopRune(r) {
			break
		}
		i += sz
	}
	return i
}

func isBareURLStopRune(r rune) bool {
	if unicode.IsSpace(r) {
		return true
	}
	switch r {
	case '<', '>', '"', '\'', '`', '|', '\\',
		'（', '）', '【', '】', '，', '。', '；', '：', '、', '！', '？',
		'「', '」', '『', '』', '《', '》', '“', '”', '‘', '’':
		return true
	}
	return false
}

// trimBareURL strips trailing prose punctuation, matching markdown emphasis wrappers, and unmatched outer closing
// brackets/parentheses from a bare URL candidate.
func trimBareURL(u, prefix string) string {
	for {
		t := strings.TrimRight(u, ".,;:!?'\"")
		switch {
		case strings.HasSuffix(t, "**") && strings.Count(prefix, "**")%2 == 1:
			t = strings.TrimSuffix(t, "**")
		case strings.HasSuffix(t, "*") && !strings.HasSuffix(t, "**") && hasOddSingleStar(prefix):
			t = strings.TrimSuffix(t, "*")
		case strings.HasSuffix(t, "~~") && strings.Count(prefix, "~~")%2 == 1:
			t = strings.TrimSuffix(t, "~~")
		}
		if strings.HasSuffix(t, ")") && strings.Count(t, "(") < strings.Count(t, ")") {
			t = t[:len(t)-1]
		}
		if strings.HasSuffix(t, "]") && strings.Count(t, "[") < strings.Count(t, "]") {
			t = t[:len(t)-1]
		}
		if strings.HasSuffix(t, "}") && strings.Count(t, "{") < strings.Count(t, "}") {
			t = t[:len(t)-1]
		}
		if t == u {
			return u
		}
		u = t
	}
}

// hasOddSingleStar reports whether prefix has an unmatched single-`*` emphasis opener
// (unescaped prose `*` runs of odd length such as `*` or `***` flip parity, while `**` does not).
func hasOddSingleStar(prefix string) bool {
	odd := false
	for i := 0; i < len(prefix); {
		if end, kind := nextNonProseSpan(prefix, i); kind != nonProseNone {
			i = end
			continue
		}
		if prefix[i] == '*' && !escapedAt(prefix[:i]) {
			j := i
			for j < len(prefix) && prefix[j] == '*' {
				j++
			}
			if (j-i)%2 == 1 {
				odd = !odd
			}
			i = j
			continue
		}
		i++
	}
	return odd
}

func validBareHTTPURL(u string) bool {
	if p, err := url.Parse(u); err == nil {
		return (strings.EqualFold(p.Scheme, "http") || strings.EqualFold(p.Scheme, "https")) && p.Host != ""
	}
	if !hasHTTPScheme(u) {
		return false
	}
	idx := strings.Index(u, "://")
	after := u[idx+3:]
	hostEnd := len(after)
	if j := strings.IndexAny(after, "/?#"); j >= 0 {
		hostEnd = j
	}
	host := after[:hostEnd]
	return host != "" && !strings.ContainsAny(host, " \t\r\n")
}

func needsBareURLProtection(u string) bool {
	return strings.ContainsAny(u, "_~()[]")
}

// bareURLLabel builds a concise, Markdown-safe visible label for a wrapped bare HTTP(S) URL.
func bareURLLabel(u string) string {
	label := u
	if idx := strings.Index(label, "://"); idx >= 0 {
		label = label[idx+3:]
	}
	if strings.HasSuffix(label, "/") && strings.Count(label, "/") == 1 {
		label = strings.TrimSuffix(label, "/")
	}
	label = clipRunes(label, bareURLMaxLabelRunes)
	return bareURLLabelEscaper.Replace(label)
}
