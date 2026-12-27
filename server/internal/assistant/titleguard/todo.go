package titleguard

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const maxTodo = 20 // characters, in Chinese; MaxTodo for the user's language

// MaxTodo is how many characters a todo title in the user's language may have.
func MaxTodo(locale string) int {
	if l := i18n.Lang(locale); i18n.Valid(l) && l != i18n.ZhHans && l != i18n.Ja {
		return 40
	}
	return maxTodo
}

// ContextBlock is a block a client puts in a message for the model.
var ContextBlock = lazyre.New(`(?s)<` + compat.ContextPattern() + `\b[^>]*>.*?</` + compat.ContextPattern() + `>`)

var (
	// Words that tune the agent's thinking, at the start of a prompt (Claude Code's ultrathink and the like).
	todoTitleKeyword = lazyre.New(`(?i)^/?(?:ultrathink|ultracode|ultraplan|megathink|think\s+(?:very\s+)?hard(?:er)?|think\s+deeply|think\s+harder)\b[\s,，、:：;；.。!！-]*`) // i18n-ignore: what a prompt opens with, matched
	// Where the request comes from and when: "the owner's feedback of 11-05 19:47," / "the message of 11/05 19:47:" (in Chinese). A date needs a time
	// or what came then after it, so a version number ("fix the crash in 3.2") is not taken for one.
	todoTitleStamp = lazyre.New(`^[^\s，,:：]{0,8}\s*\d{1,4}[-/.月]\d{1,2}日?(?:\s*\d{1,2}:\d{2}(?::\d{2})?\s*(?:的)?(?:反馈|消息|要求|需求|留言)?|\s*(?:的)?(?:反馈|消息|要求|需求|留言))[\s,，、:：;；]*`) // i18n-ignore: what a prompt opens with, matched
	// A note on who hands the work over, in brackets: "secretary hands out work (the owner allowed it…):" or "[hand out work]" (in Chinese, full-width brackets).
	todoTitleBracket = lazyre.New(`^[^\s（(【\[]{0,8}\s*(?:（[^）]*）|\([^)]*\)|【[^】]*】|\[[^\]]*\])[\s,，、:：;；]*`) // i18n-ignore: what a prompt opens with, matched
	// Permission the agent is given, which says nothing about the work.
	todoTitleGrant = lazyre.New(`^(?:已(?:经)?(?:获)?授权|授权)(?:过)?(?:，|,)?(?:直接|可以|你)?(?:开工|动手|开始|执行|做)?[\s,，、:：;；!！。]*`) // i18n-ignore: what a prompt opens with, matched
	// The bare go-ahead before a colon: "just do it:", "start now:" (in Chinese).
	todoTitleGo = lazyre.New(`^(?:直接|就|马上|立刻)(?:做|开工|动手|开始|执行|改)\s*[:：]\s*`) // i18n-ignore: what a prompt opens with, matched
)

// CleanTodo is s (a task's prompt, or a title made from it) on one line without what it opens with for the
// agent (keywords, where and when it was asked, who handed it over, the go-ahead), cut to max characters; "" when
// nothing is left.
func CleanTodo(s string, max int) string {
	s = strings.TrimSpace(ContextBlock.ReplaceAllString(s, " "))
	s = strings.Join(strings.Fields(CleanNoise(s)), " ")
	for {
		before := s
		for _, re := range []*lazyre.Regexp{todoTitleKeyword, todoTitleStamp, todoTitleBracket, todoTitleGrant, todoTitleGo} {
			if loc := re.FindStringIndex(s); loc != nil && loc[1] > 0 {
				s = strings.TrimSpace(s[loc[1]:])
			}
		}
		if s == before {
			break
		}
	}
	s = strings.Trim(s, "，。,.：:；;、 ")              // i18n-ignore: what a prompt opens with, matched
	return strings.Trim(Cut(s, max), "，。,.：:；;、 ") // i18n-ignore: what a prompt opens with, matched
}

// Cut is s cut to max characters, never inside a joined emoji (👨‍👩‍👧‍👦 is kept whole or dropped),
// a regional-indicator flag pair (🇺🇸), or before a combining/enclosing mark (1️⃣).
func Cut(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	n := max
	for n > 0 {
		if r[n] == '\u200d' || r[n-1] == '\u200d' || r[n] == '\ufe0f' ||
			unicode.Is(unicode.Mn, r[n]) || unicode.Is(unicode.Me, r[n]) ||
			(r[n] >= 0x1f3fb && r[n] <= 0x1f3ff) {
			n--
			continue
		}
		if isRegionalIndicator(r[n]) && oddPrecedingRegionalIndicators(r, n) {
			n--
			continue
		}
		break
	}
	return strings.TrimSpace(string(r[:n]))
}

func isRegionalIndicator(r rune) bool {
	return r >= 0x1f1e6 && r <= 0x1f1ff
}

func oddPrecedingRegionalIndicators(r []rune, n int) bool {
	count := 0
	for i := n - 1; i >= 0 && isRegionalIndicator(r[i]); i-- {
		count++
	}
	return count%2 == 1
}

// PromptLike: title reads as a prompt rather than a name for the work: longer than max, or it opens with what
// CleanTodo takes off (a keyword, a time stamp, a bracketed note, the go-ahead).
func PromptLike(title string, max int) bool {
	title = strings.TrimSpace(title)
	return title != "" && (utf8.RuneCountInString(title) > max || hasPromptOpening(title))
}

// hasPromptOpening: title opens with something CleanTodo takes off.
func hasPromptOpening(title string) bool {
	return CleanTodo(title, 1<<20) != strings.Trim(textfmt.OneLine(title), "，。,.：:；;、 ") // i18n-ignore: what a prompt opens with, matched
}

// openedFromPrompt: title is how notes starts (a todo titled with its prompt's first line, as before #2775).
func openedFromPrompt(title, notes string) bool {
	t := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(title), "…"))
	return t != "" && strings.HasPrefix(textfmt.OneLine(notes), textfmt.OneLine(t))
}

// Retitleable: a todo's title is still the one a task gave it before #2775, its prompt's first line cut: longer
// than max characters and how its notes (the prompt) start. A todo keeps no record of who titled it, so a title that only
// looks like a prompt ("[urgent] fix login", "11/05 feedback: fix login", in Chinese) is taken as the user's and left.
func Retitleable(title, notes string, max int) bool {
	return utf8.RuneCountInString(strings.TrimSuffix(strings.TrimSpace(title), "…")) > max && openedFromPrompt(title, notes)
}
