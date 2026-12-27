package titleguard

import (
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// MaxTopic is the topic length in Chinese characters, also for task names and first-message fallbacks (TopicLimit).
const MaxTopic = 14

var (
	// Markdown punctuation that is only syntax at the start of a line: an ATX heading, a quote, a list bullet and
	// the clock a scheduled task opens with. The same character mid-line is text: C#, A*, #3471, a>b (#3869). The
	// anchored group repeats, so a whole prefix chain (">>>", "> - x", "- # x") goes in one linear-time match.
	titleLineHead = lazyre.New(`(?m)^[ \t]*(?:[ \t]{0,3}#{1,6}[ \t]+|[ \t]*>+[ \t]?|[ \t]*[-*+][ \t]+|[ \t]*⏰)+`)
	// A paired inline wrap is unwrapped and the text inside is kept; a lone marker is not a wrap and stays.
	titleCodeWrap = lazyre.New("`([^`\n]+)`")
	titleBoldWrap = lazyre.New(`\*\*([^*\n]+)\*\*`)
)

// CleanNoise drops the tag blocks and markdown wrapping a title comes with, without deleting characters that
// are part of the text (# in C#, * in A*, a #-number, > in a>b, a path fragment): line syntax is only taken at the
// start of a line, inline markers only when they pair around text.
func CleanNoise(s string) string {
	s = stripTagBlocks(s)
	s = titleCodeWrap.ReplaceAllString(s, "$1")
	s = titleBoldWrap.ReplaceAllString(s, "$1")
	return titleLineHead.ReplaceAllString(s, "")
}

type tagSpan struct{ start, end int }

// stripTagBlocks replaces matched <name ...>...</name> tag blocks (case-insensitive on name,
// including nested blocks of the same name) with a single space while leaving mismatched or
// unclosed tags and generic/comparison syntax intact.
func stripTagBlocks(s string) string {
	if !strings.ContainsRune(s, '<') {
		return s
	}
	var (
		opens map[string][]int
		spans []tagSpan
	)
	for i := 0; i < len(s); {
		if s[i] != '<' {
			i++
			continue
		}
		if i+2 < len(s) && s[i+1] == '/' && isTagStart(s[i+2]) {
			nameEnd := scanTagName(s, i+2)
			j := nameEnd
			for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			if j < len(s) && s[j] == '>' {
				key := strings.ToLower(s[i+2 : nameEnd])
				if stack := opens[key]; len(stack) > 0 {
					for len(stack) > 0 {
						openStart := stack[len(stack)-1]
						stack = stack[:len(stack)-1]
						if offsetCovered(spans, openStart) {
							continue
						}
						for len(spans) > 0 && spans[len(spans)-1].start >= openStart {
							spans = spans[:len(spans)-1]
						}
						spans = append(spans, tagSpan{start: openStart, end: j + 1})
						break
					}
					opens[key] = stack
				}
				i = j + 1
				continue
			}
			i++
			continue
		}
		if i+1 < len(s) && isTagStart(s[i+1]) {
			nameEnd := scanTagName(s, i+1)
			if nameEnd < len(s) && isTagBoundary(s[nameEnd]) {
				j := nameEnd
				for j < len(s) && s[j] != '>' && s[j] != '<' {
					j++
				}
				if j >= len(s) {
					break
				}
				if s[j] == '<' {
					i = j
					continue
				}
				if !isSelfClosing(s, nameEnd, j) {
					if opens == nil {
						opens = map[string][]int{}
					}
					key := strings.ToLower(s[i+1 : nameEnd])
					opens[key] = append(opens[key], i)
				}
				i = j + 1
				continue
			}
		}
		i++
	}
	if len(spans) == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for _, sp := range spans {
		b.WriteString(s[last:sp.start])
		b.WriteByte(' ')
		last = sp.end
	}
	b.WriteString(s[last:])
	return b.String()
}

func isTagStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isTagNameChar(b byte) bool {
	return isTagStart(b) || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func isTagBoundary(b byte) bool {
	return b == '>' || b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func scanTagName(s string, start int) int {
	j := start
	for j < len(s) && isTagNameChar(s[j]) {
		j++
	}
	return j
}

func isSelfClosing(s string, attrStart, gt int) bool {
	k := gt - 1
	for k >= attrStart && (s[k] == ' ' || s[k] == '\t') {
		k--
	}
	return k >= attrStart && s[k] == '/'
}

func offsetCovered(spans []tagSpan, off int) bool {
	idx := sort.Search(len(spans), func(i int) bool { return spans[i].end > off })
	return idx < len(spans) && spans[idx].start <= off
}

// Topic is s on one line within a Chinese topic's limit, whatever the language: a task's name, or the fallback from
// the first message (without the tags and markdown around what the user wrote).
func Topic(s string) string {
	s = strings.Join(strings.Fields(CleanNoise(s)), " ")
	s = strings.Trim(s, "，。,.：:；; ") // i18n-ignore: punctuation trimmed from stored titles, not shown as copy
	return TopicLimit("").Cut(s)
}

// CutRunes shortens a title to n runes without leaving trailing space at the cut.
func CutRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n]))
	}
	return s
}
