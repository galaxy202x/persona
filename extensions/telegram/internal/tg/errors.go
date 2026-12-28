package telegram

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tgerr"
)

var (
	authSchemeRe = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[^\s,;"]+`)
	authHeaderRe = regexp.MustCompile(`(?i)\b(proxy-authorization|authorization)\b(\s*[:=]\s*)(?:(?:bearer|basic|digest|token)\s+)?[^\s,;"]+`)
)

func isURLAuthorityStop(b byte) bool {
	switch b {
	case '/', '?', '#', '\\', ' ', '\t', '\r', '\n', '"', '\'', ')', ']':
		return true
	}
	return false
}

// redactURLUserinfo strips userinfo up to the last '@' inside each URL authority
// so proxy passwords containing '@' cannot leak their trailing fragment.
func redactURLUserinfo(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if i+3 <= len(s) && s[i:i+3] == "://" {
			start := i + 3
			j := start
			for j < len(s) && !isURLAuthorityStop(s[j]) {
				j++
			}
			authority := s[start:j]
			if at := strings.LastIndexByte(authority, '@'); at >= 0 {
				b.WriteString(s[i:start])
				b.WriteString("[redacted]@")
				i = start + at + 1
				continue
			}
			b.WriteString(s[i:j])
			i = j
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func isBiDiControl(r rune) bool {
	return r == 0x061C || r == 0x200E || r == 0x200F ||
		(r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2066 && r <= 0x2069)
}

func isUnsafeControl(r rune) bool {
	return isBiDiControl(r) || r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == 0x2028 || r == 0x2029
}

// sanitizeInline collapses line breaks to spaces and strips BiDi/control runes
// for single-line labels, names, usernames, and status fragments.
func sanitizeInline(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t' || r == '\u0085' || r == '\u2028' || r == '\u2029':
			if !space && b.Len() > 0 {
				b.WriteByte(' ')
				space = true
			}
		case isBiDiControl(r) || r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
		default:
			b.WriteRune(r)
			space = false
		}
	}
	return strings.TrimSpace(b.String())
}

// sanitizeMultiline preserves ordinary newlines and tabs while stripping BiDi
// overrides and C0/C1 control characters from approval card message previews.
func sanitizeMultiline(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r == '\u2028' || r == '\u2029':
			b.WriteByte('\n')
		case isBiDiControl(r) || r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func sanitizeErrorLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	line, _, _ = strings.Cut(line, "\r")
	line = redactURLUserinfo(line)
	line = authHeaderRe.ReplaceAllString(line, "${1}${2}[redacted]")
	line = authSchemeRe.ReplaceAllString(line, "${1} [redacted]")
	var b strings.Builder
	b.Grow(len(line))
	for _, r := range line {
		if isUnsafeControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	return clip(b.String(), 200)
}

// isError says whether err is one of Telegram's RPC errors of these types (PHONE_CODE_INVALID…).
func isError(err error, types ...string) bool {
	return err != nil && tgerr.Is(err, types...)
}

// userError is a mistake the user can fix, said for people (the sign-in asks the same step again with it).
func userError(err error) (string, bool) {
	var held heldError
	if errors.As(err, &held) {
		return held.Error(), true
	}
	if d, ok := tgerr.AsFloodWait(err); ok {
		return fmt.Sprintf("Telegram 说请求太频繁，%d 秒后再试", int(d.Seconds())), true
	}
	if errors.Is(err, auth.ErrPasswordInvalid) {
		return "密码不对", true
	}
	for _, m := range []struct {
		types []string
		say   string
	}{
		{[]string{"PHONE_NUMBER_INVALID"}, "手机号不对（要带国家区号）"},
		{[]string{"PHONE_NUMBER_BANNED"}, "这个号码被 Telegram 停用了"},
		{[]string{"PHONE_NUMBER_UNOCCUPIED"}, "这个号码还没注册 Telegram"},
		{[]string{"PHONE_NUMBER_FLOOD"}, "这个号码最近收验证码太多次了，过一阵再试"},
		{[]string{"PHONE_CODE_INVALID", "PHONE_CODE_EMPTY"}, "验证码不对"},
		{[]string{"PASSWORD_HASH_INVALID"}, "密码不对"},
	} {
		if isError(err, m.types...) {
			return m.say, true
		}
	}
	return "", false
}

// explain is a short reason for a log or a status: the RPC error's type, or the error itself. Telegram's errors
// carry no secrets (not the API hash, the session, a phone number or a code), but a network error could carry an
// address: it is kept to one line.
func explain(err error) string {
	if err == nil {
		return ""
	}
	if d, ok := tgerr.AsFloodWait(err); ok {
		return fmt.Sprintf("限流，%d 秒后再试", seconds(d))
	}
	if rpc, ok := tgerr.As(err); ok {
		return rpc.Type
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "超时"
	}
	return sanitizeErrorLine(err.Error())
}

// scrubbed is err as explain says it: what leaves the program.
func scrubbed(err error) error { return errors.New(explain(err)) }
