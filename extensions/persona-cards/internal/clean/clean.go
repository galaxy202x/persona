// Package clean keeps only what the owner wrote and only its style: it parses the knowledge base's chat lines, drops
// what someone or something else wrote (quotes, code, forwards, pasted parts, voice transcripts, AI-written lines),
// and scrubs facts (people's, groups' and projects' names, numbers, links, addresses) before anything is shown,
// stored or sent to a model. Everything here is deterministic: no model call.
package clean

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Reason says why a line was left out; Kept is a line that stays.
type Reason string

// Why a line is left out.
const (
	Kept       Reason = ""
	Empty      Reason = "empty"
	Quote      Reason = "quote"
	Code       Reason = "code"
	Forward    Reason = "forward"
	Attachment Reason = "attachment"
	LinkOnly   Reason = "link_only"
	Slash      Reason = "slash_command"
	AIFooter   Reason = "ai_footer"
	AIWritten  Reason = "ai_written"
	Pasted     Reason = "pasted"
	Voice      Reason = "voice"
	Via        Reason = "via"
	TooLong    Reason = "too_long"
	CopiedBack Reason = "copied_back"
)

// MaxOwnerRunes is the longest message still taken as typed by hand: a longer one is almost always pasted.
const MaxOwnerRunes = 500

var (
	fenceRe      = regexp.MustCompile("(?s)```.*?(```|$)")
	urlRe        = regexp.MustCompile(`(?i)\b(?:https?://|www\.)[^\s<>"'）)】]+`)
	emailRe      = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	dateRe       = regexp.MustCompile(`[0-9０-９]{4}[-/.年][0-9０-９]{1,2}[-/.月][0-9０-９]{1,2}日?`)
	phoneRe      = regexp.MustCompile(`\+?[0-9０-９][0-9０-９ \-]{6,}[0-9０-９]`)
	mentionRe    = regexp.MustCompile(`@[\p{L}\p{N}_.\-]+`)
	moneyRe      = regexp.MustCompile(`[$¥￥€£]\s*[0-9０-９][0-9０-９,.]*`)
	numberRe     = regexp.MustCompile(`[0-9０-９]+(?:[.,:：][0-9０-９]+)*\s*[%％]?`)
	bigNumberRe  = regexp.MustCompile(`[0-9０-９]{3,}(?:[.,:：][0-9０-９]+)*\s*[%％]?|[0-9０-９]+(?:[.,][0-9０-９]+)+\s*[%％]?|[0-9０-９]+\s*[%％]`)
	attachmentRe = regexp.MustCompile(`^(?:\s*[\[【](?:图片|视频|文件|语音|附件|表情|贴纸|image|photo|file|video|voice|audio|sticker|attachment)[\]】]\s*)+$`)
	voiceTagRe   = regexp.MustCompile(`^\s*[\[【](?:语音|voice|audio|音声)[\]】]`)
	slashRe      = regexp.MustCompile(`^/[A-Za-z]`)
	pastedRe     = regexp.MustCompile(`(?s)<pasted_content[^>]*>.*?(</pasted_content[^>]*>|$)`)
	dayLineRe    = regexp.MustCompile(`(?s)^\s*(\d{1,2}:\d{2})\s+([^:：\n]{1,64}?)\s*[:：]\s?(.*)$`)
)

// forwardPrefixes start a forwarded message in the archive or in a pasted mail.
var forwardPrefixes = []string{"[转发]", "【转发】", "[合并转发]", "【合并转发】", "[聊天记录]", "转发自", "---------- forwarded", "forwarded message", "begin forwarded message", "[forwarded]", "転送"}

// aiFooters end the lines an agent wrote for the owner ("🤖 AI 代答" on Lark /agent replies).
var aiFooters = []string{"ai 代答", "ai代答", "ai 代回", "ai代回", "answered by ai", "ai reply", "ai 代理回答", "ai が代理"}

// OwnerSpeaker is the speaker the knowledge base writes for the owner in a chat's day file.
const OwnerSpeaker = "我"

// DayLine is one message of a knowledge-base day file: "HH:MM speaker: text".
type DayLine struct {
	Time    string
	Speaker string
	Text    string
}

// ParseDayLine reads one kb.day message. ok is false for a line in no known shape (a header, a hand edit).
func ParseDayLine(raw string) (DayLine, bool) {
	m := dayLineRe.FindStringSubmatch(raw)
	if m == nil {
		return DayLine{}, false
	}
	return DayLine{Time: m[1], Speaker: strings.TrimSpace(m[2]), Text: strings.TrimSpace(m[3])}, true
}

// OwnerText is the part of a message the owner wrote by hand, or why there is none. It drops quoted lines, code
// blocks and Persona's paste wrapper, and refuses a whole message that is a forward, an attachment, a voice message, a
// slash command, only links, an agent's reply (its "AI 代答" footer), or too long to have been typed.
func OwnerText(text string) (string, Reason) {
	t := strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if t == "" {
		return "", Empty
	}
	if hasAIFooter(t) {
		return "", AIFooter
	}
	lower := strings.ToLower(t)
	for _, p := range forwardPrefixes {
		if strings.HasPrefix(lower, p) {
			return "", Forward
		}
	}
	if voiceTagRe.MatchString(t) {
		return "", Voice
	}
	if attachmentRe.MatchString(t) {
		return "", Attachment
	}
	if slashRe.MatchString(t) {
		return "", Slash
	}
	stripped := pastedRe.ReplaceAllString(t, "")
	pasted := stripped != t
	withoutCode := fenceRe.ReplaceAllString(stripped, "")
	code := withoutCode != stripped
	var kept []string
	quoted := false
	for _, line := range strings.Split(withoutCode, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, ">") || strings.HasPrefix(trimmed, "＞") {
			quoted = true
			continue
		}
		if trimmed != "" {
			kept = append(kept, trimmed)
		}
	}
	out := strings.TrimSpace(strings.Join(kept, "\n"))
	if out == "" {
		switch {
		case pasted:
			return "", Pasted
		case code:
			return "", Code
		case quoted:
			return "", Quote
		}
		return "", Empty
	}
	if strings.TrimSpace(urlRe.ReplaceAllString(out, "")) == "" || !hasLetter(urlRe.ReplaceAllString(out, "")) {
		return "", LinkOnly
	}
	if utf8.RuneCountInString(out) > MaxOwnerRunes {
		return "", TooLong
	}
	return out, Kept
}

func hasAIFooter(t string) bool {
	tail := strings.ToLower(t)
	if r := []rune(tail); len(r) > 24 {
		tail = string(r[len(r)-24:])
	}
	for _, f := range aiFooters {
		if strings.Contains(tail, f) {
			return true
		}
	}
	return false
}

func hasLetter(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

// CopiedFrom says whether text repeats a long run (at least 30 characters) of source: an earlier reply or another
// person's line copied back, not the owner's own words.
func CopiedFrom(text, source string) bool {
	const run = 30
	t, s := []rune(normalize(text)), normalize(source)
	if len(t) < run || len([]rune(s)) < run {
		return false
	}
	for i := 0; i+run <= len(t); i += run / 2 {
		if strings.Contains(s, string(t[i:i+run])) {
			return true
		}
	}
	return false
}

// Normalize is text folded for comparisons: lower case, every space dropped.
func Normalize(s string) string { return normalize(s) }

func normalize(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if !unicode.IsSpace(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Lang is the language a line is mostly in: ja (any kana), zh (Chinese characters), en (Latin letters), or "".
func Lang(s string) string {
	var han, latin int
	for _, r := range s {
		switch {
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			return "ja"
		case unicode.Is(unicode.Han, r):
			han++
		case r < unicode.MaxLatin1 && unicode.IsLetter(r):
			latin++
		}
	}
	switch {
	case han == 0 && latin == 0:
		return ""
	case han*3 >= latin:
		return "zh"
	default:
		return "en"
	}
}

// Clip is s cut to at most n characters on a character boundary, with an ellipsis when it was cut.
func Clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:max(n-1, 1)])) + "…"
}

// Placeholders are what a scrubbed fact becomes, in the owner's language.
type Placeholders struct {
	Person, Group, Project, Number, Link, Email, Phone string
}

// PlaceholdersFor is the placeholder set for a language (zh-Hans, en or ja; anything else is zh-Hans's).
func PlaceholdersFor(lang string) Placeholders {
	switch lang {
	case "en":
		return Placeholders{"[someone]", "[a group]", "[a project]", "[number]", "[link]", "[email]", "[phone]"}
	case "ja":
		return Placeholders{"【誰か】", "【グループ】", "【プロジェクト】", "【数字】", "【リンク】", "【メール】", "【電話】"}
	}
	return Placeholders{"【某人】", "【某群】", "【某项目】", "【数字】", "【链接】", "【邮箱】", "【电话】"}
}

// Scrubber replaces facts with placeholders: people's names (the owner's included), group names, project names,
// mentions, links, email addresses, phone numbers and numbers.
type Scrubber struct {
	ph       Placeholders
	people   []compiledName
	groups   []compiledName
	projects []compiledName
}

type compiledName struct {
	raw   string
	ascii bool
	re    *regexp.Regexp
}

type scrubSegment struct {
	text      string
	protected bool
}

// NewScrubber is a scrubber for the owner's language and the names the knowledge base knows. A name shorter than two
// characters is ignored: replacing single characters would eat ordinary words.
func NewScrubber(lang string, people, groups, projects []string) *Scrubber {
	return &Scrubber{
		ph:       PlaceholdersFor(lang),
		people:   compileNames(people),
		groups:   compileNames(groups),
		projects: compileNames(projects),
	}
}

func compileNames(in []string) []compiledName {
	var raw []string
	seen := map[string]bool{}
	for _, n := range in {
		n = strings.TrimSpace(n)
		if utf8.RuneCountInString(n) < 2 || seen[strings.ToLower(n)] {
			continue
		}
		seen[strings.ToLower(n)] = true
		raw = append(raw, n)
	}
	// Longest first, so "Alex Example" goes before "Alex".
	slices.SortFunc(raw, func(a, b string) int { return utf8.RuneCountInString(b) - utf8.RuneCountInString(a) })
	out := make([]compiledName, len(raw))
	for i, n := range raw {
		cn := compiledName{raw: n, ascii: isASCII(n)}
		if cn.ascii {
			cn.re = regexp.MustCompile("(?i)" + regexp.QuoteMeta(n))
		}
		out[i] = cn
	}
	return out
}

// Text scrubs a line of evidence or model input: every fact, every number.
func (s *Scrubber) Text(in string) string { return s.scrub(in, numberRe) }

// Rule scrubs a rule or an example the model wrote: names, links and addresses, and numbers that read as facts (three
// or more digits, decimals, percentages, money). Small counts that are style ("at most 2 sentences") stay.
func (s *Scrubber) Rule(in string) string { return s.scrub(in, bigNumberRe) }

// Placeholders is the scrubber's placeholder set.
func (s *Scrubber) Placeholders() Placeholders { return s.ph }

func (s *Scrubber) scrub(in string, numbers *regexp.Regexp) string {
	if in == "" {
		return ""
	}
	segs := []scrubSegment{{text: in}}
	segs = replaceRegexpSegments(segs, urlRe, s.ph.Link)
	segs = replaceRegexpSegments(segs, emailRe, s.ph.Email)
	segs = replaceRegexpSegments(segs, mentionRe, "@"+s.ph.Person)
	segs = replaceNameSegments(segs, s.projects, s.ph.Project)
	segs = replaceNameSegments(segs, s.groups, s.ph.Group)
	segs = replaceNameSegments(segs, s.people, s.ph.Person)
	segs = replaceRegexpSegments(segs, dateRe, s.ph.Number)
	segs = replaceRegexpSegments(segs, phoneRe, s.ph.Phone)
	segs = replaceRegexpSegments(segs, moneyRe, s.ph.Number)
	segs = replaceRegexpSegments(segs, numbers, s.ph.Number)
	var b strings.Builder
	for _, seg := range segs {
		b.WriteString(seg.text)
	}
	return b.String()
}

// replaceRegexpSegments replaces every match of re in unprotected segments and marks emitted placeholders as protected
// so later passes never re-match or corrupt earlier replacements.
func replaceRegexpSegments(segs []scrubSegment, re *regexp.Regexp, with string) []scrubSegment {
	var out []scrubSegment
	for _, seg := range segs {
		if seg.protected || seg.text == "" {
			out = append(out, seg)
			continue
		}
		matches := re.FindAllStringIndex(seg.text, -1)
		if len(matches) == 0 {
			out = append(out, seg)
			continue
		}
		pos := 0
		for _, m := range matches {
			if m[0] > pos {
				out = append(out, scrubSegment{text: seg.text[pos:m[0]]})
			}
			out = append(out, scrubSegment{text: with, protected: true})
			pos = m[1]
		}
		if pos < len(seg.text) {
			out = append(out, scrubSegment{text: seg.text[pos:]})
		}
	}
	return out
}

func replaceNameSegments(segs []scrubSegment, list []compiledName, with string) []scrubSegment {
	for _, n := range list {
		if n.ascii {
			segs = replaceASCIIWordSegments(segs, n.re, with)
			continue
		}
		segs = replaceLiteralSegments(segs, n.raw, with)
	}
	return segs
}

func replaceLiteralSegments(segs []scrubSegment, name, with string) []scrubSegment {
	var out []scrubSegment
	for _, seg := range segs {
		if seg.protected || seg.text == "" || !strings.Contains(seg.text, name) {
			out = append(out, seg)
			continue
		}
		s := seg.text
		for {
			idx := strings.Index(s, name)
			if idx < 0 {
				if s != "" {
					out = append(out, scrubSegment{text: s})
				}
				break
			}
			if idx > 0 {
				out = append(out, scrubSegment{text: s[:idx]})
			}
			out = append(out, scrubSegment{text: with, protected: true})
			s = s[idx+len(name):]
		}
	}
	return out
}

// replaceASCIIWordSegments replaces every case-insensitive whole-word occurrence of an ASCII name in a single forward
// pass without ever re-scanning emitted placeholders.
func replaceASCIIWordSegments(segs []scrubSegment, re *regexp.Regexp, with string) []scrubSegment {
	var out []scrubSegment
	for _, seg := range segs {
		if seg.protected || seg.text == "" {
			out = append(out, seg)
			continue
		}
		s := seg.text
		copied, pos := 0, 0
		matched := false
		for pos < len(s) {
			loc := re.FindStringIndex(s[pos:])
			if loc == nil {
				break
			}
			start := pos + loc[0]
			end := pos + loc[1]
			leftOK := start == 0 || !isASCIIWordByte(s[start-1])
			rightOK := end == len(s) || !isASCIIWordByte(s[end])
			if leftOK && rightOK {
				matched = true
				if start > copied {
					out = append(out, scrubSegment{text: s[copied:start]})
				}
				out = append(out, scrubSegment{text: with, protected: true})
				copied = end
				pos = end
				continue
			}
			_, w := utf8.DecodeRuneInString(s[start:])
			pos = start + max(w, 1)
		}
		if !matched {
			out = append(out, seg)
		} else if copied < len(s) {
			out = append(out, scrubSegment{text: s[copied:]})
		}
	}
	return out
}

func isASCIIWordByte(b byte) bool {
	return b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '_'
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}
