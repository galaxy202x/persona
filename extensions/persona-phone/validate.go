package main

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	defaultWaitSeconds = 25
	minWaitSeconds     = 1
	maxWaitSeconds     = 50
	defaultMaxSteps    = 40
	minConfigMaxSteps  = 10
	maxConfigMaxSteps  = 60
	minTaskMaxSteps    = 5
	maxTaskMaxSteps    = 60
	waitTimeoutSlack   = 15 * time.Second
	defaultListLimit   = 10
	maxListLimit       = 50
	maxGoalChars       = 4000
	maxAnswerChars     = 2000
	maxSteerChars      = 4000
	maxDeviceSel       = 64
)

var (
	taskIDRe             = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	uuidRe               = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	convIDRe             = regexp.MustCompile(`^(?:pp|mcp)-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	deviceIDRe           = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	uriSchemeRe          = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_+.-])([a-z][a-z0-9_+.-]*)://`)
	opaqueAppURISchemeRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_+.-])(intent|javascript|vbscript|android-app|alipays|alipay|weixin|wechat|taobao|meituan|pinduoduo|jd|snssdk[0-9]*|tel|sms|smsto):[^\s]`)
	opaqueAnyURISchemeRe = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*:[^\s]`)
)

func validTaskID(id string) error {
	if !taskIDRe.MatchString(id) {
		return fmt.Errorf("%w: task_id must match [A-Za-z0-9_-]{1,128}", errInvalidArgument)
	}
	return nil
}

func validConversationID(id string) error {
	if !convIDRe.MatchString(id) {
		return fmt.Errorf("%w: conversation_id must match pp-<lowercase-uuid> or mcp-<lowercase-uuid>", errInvalidArgument)
	}
	return nil
}

func validRequestUUID(id string) error {
	if !uuidRe.MatchString(id) {
		return fmt.Errorf("%w: request_id must be a canonical lowercase UUID", errInvalidArgument)
	}
	return nil
}

func validDeviceID(id string) bool {
	return deviceIDRe.MatchString(id)
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r == 0 || unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// forEachIdentifierToken visits every lowercased ASCII identifier token in raw,
// splitting on non-alphanumeric characters, camelCase boundaries and letter/digit
// transitions. It stops and returns true when fn returns true.
func forEachIdentifierToken(raw string, fn func(lowerToken string) bool) bool {
	isLetter := func(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }
	isDigit := func(b byte) bool { return b >= '0' && b <= '9' }
	isUpper := func(b byte) bool { return b >= 'A' && b <= 'Z' }
	isLower := func(b byte) bool { return b >= 'a' && b <= 'z' }
	var token []byte
	flush := func() bool {
		if len(token) == 0 {
			return false
		}
		lowerToken := strings.ToLower(string(token))
		token = token[:0]
		return fn(lowerToken)
	}
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if !isLetter(b) && !isDigit(b) {
			if flush() {
				return true
			}
			continue
		}
		if len(token) > 0 {
			prev := raw[i-1]
			nextLower := i+1 < len(raw) && isLower(raw[i+1])
			split := (isLower(prev) && isUpper(b)) ||
				(isUpper(prev) && isUpper(b) && nextLower) ||
				(isLetter(prev) != isLetter(b))
			if split {
				if flush() {
					return true
				}
			}
		}
		token = append(token, b)
	}
	return flush()
}

// containsIdentifierWord reports whether raw contains word as a standalone ASCII
// identifier word, splitting on non-alphanumeric characters, camelCase boundaries
// and letter/digit transitions. It matches "etPinCode", "otp_input", "PIN码" and
// "输入otp" for "pin"/"otp" while leaving unrelated words such as "hotpot" or
// "slotPicker" alone.
func containsIdentifierWord(raw, word string) bool {
	if word == "" {
		return false
	}
	lowerWord := strings.ToLower(word)
	return forEachIdentifierToken(raw, func(lowerToken string) bool {
		return lowerToken == lowerWord
	})
}

func validDeviceSelector(raw string) (string, error) {
	sel := strings.TrimSpace(raw)
	if len([]rune(sel)) > maxDeviceSel {
		return "", fmt.Errorf("%w: device selector must be at most %d characters", errInvalidArgument, maxDeviceSel)
	}
	for _, r := range sel {
		if r == 0 || unicode.IsControl(r) {
			return "", fmt.Errorf("%w: device selector contains unsupported control characters", errInvalidArgument)
		}
	}
	return sel, nil
}

func validTextInput(value, name string, maxChars int) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || len([]rune(trimmed)) > maxChars {
		return "", fmt.Errorf("%w: %s must be nonempty and at most %d characters", errInvalidArgument, name, maxChars)
	}
	for _, r := range trimmed {
		if r == 0 || (unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t') {
			return "", fmt.Errorf("%w: %s contains unsupported control characters", errInvalidArgument, name)
		}
	}
	return trimmed, nil
}

// rejectAppURIScheme blocks custom app URI schemes / deep links (taobao://, alipays://,
// meituan://, weixin://, intent://, intent:#Intent;..., tel:..., etc.) in user goals or
// follow-up instructions while permitting ordinary http:// and https:// web page references.
func rejectAppURIScheme(text, field string) error {
	matches := uriSchemeRe.FindAllStringSubmatch(text, -1)
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		scheme := strings.ToLower(m[1])
		if scheme == "http" || scheme == "https" {
			continue
		}
		return fmt.Errorf(
			"%w: %s must not contain app URI scheme / deep link (%s://); describe the app name and normal UI navigation instead",
			errInvalidArgument, field, scheme,
		)
	}
	if om := opaqueAppURISchemeRe.FindStringSubmatch(text); len(om) >= 2 {
		scheme := strings.ToLower(om[1])
		return fmt.Errorf(
			"%w: %s must not contain app URI scheme / deep link (%s:); describe the app name and normal UI navigation instead",
			errInvalidArgument, field, scheme,
		)
	}
	return nil
}

// rejectAnyURIScheme unconditionally rejects any URI scheme (including http://, https://,
// and opaque Android/web schemes such as intent:#Intent;..., tel:..., file:...) in launch_app
// targets, enforcing the anti-fraud red line before touching the phone.
func rejectAnyURIScheme(appTarget string) error {
	trimmed := strings.TrimSpace(appTarget)
	if strings.Contains(trimmed, "://") || uriSchemeRe.MatchString(trimmed) || opaqueAnyURISchemeRe.MatchString(trimmed) {
		return errors.New("URI schemes / deep links are strictly forbidden in launch_app; use a package name or app label from list_apps instead")
	}
	return nil
}

func collectScrubTokens(first string, more ...string) []string {
	seen := make(map[string]struct{}, 1+len(more))
	out := make([]string, 0, 1+len(more))
	add := func(raw string) {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			return
		}
		if _, ok := seen[tok]; ok {
			return
		}
		seen[tok] = struct{}{}
		out = append(out, tok)
	}
	add(first)
	for _, tok := range more {
		add(tok)
	}
	slices.SortFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out
}

func scrubSecrets(text string, secrets []string) string {
	if text == "" || len(secrets) == 0 {
		return text
	}
	out := text
	for _, secret := range secrets {
		if secret != "" {
			out = strings.ReplaceAll(out, secret, "[redacted]")
		}
	}
	return out
}

func clipText(text string, limit int) string {
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}
