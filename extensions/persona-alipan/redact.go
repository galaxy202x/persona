package main

import (
	"net/url"
	"regexp"
	"strings"
)

// passwordPattern covers share passwords when they appear in raw output; the
// share code itself is returned only through the dedicated share tool result.
var passwordPattern = regexp.MustCompile(`(?i)((?:sharePwd|share_password|提取码)["']?\s*[:：=]\s*["']?)([A-Za-z0-9]{4})`)

const redactionMask = "[REDACTED]"

// asciiEqualFoldAt reports whether text[i:i+len(word)] matches word ignoring
// ASCII case. Matching stays on the original bytes so a rune whose lowercase
// form changes byte length can never shift a slice offset.
func asciiEqualFoldAt(text string, i int, word string) bool {
	if i < 0 || i+len(word) > len(text) {
		return false
	}
	for j := 0; j < len(word); j++ {
		a := text[i+j]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		b := word[j]
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

func isSecretWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') || b == '-' || b == '_'
}

func isSecretStop(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '"', '\'', ')', ']', ',', ';', '&', '}':
		return true
	default:
		return false
	}
}

func isAuthorityEnd(b byte) bool {
	switch b {
	case '/', '?', '#', '\\', ' ', '\t', '\r', '\n', '"', '\'', ']', ',', ';':
		return true
	default:
		return false
	}
}

// redactURLUserInfo removes userinfo (user:password@) from every URL authority
// while preserving host, path and query. The closing parenthesis only ends an
// authority after an "@" has been seen, so a password may itself contain ")"
// (for example proxy(https://user:sec)ret@host)).
func redactURLUserInfo(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		if asciiEqualFoldAt(text, i, "://") {
			start := i + 3
			stop := start
			atSeen := false
			for stop < len(text) {
				c := text[stop]
				switch {
				case c == '@':
					atSeen = true
					stop++
				case c == ')' && !atSeen:
					// A ")" inside userinfo (before "@") is part of the password.
					stop++
				case c == ')' && atSeen:
					// Wrapped form proxy(https://u:p@host): the wrapper closes here.
					goto authorityDone
				case isAuthorityEnd(c):
					goto authorityDone
				default:
					stop++
				}
			}
		authorityDone:
			authority := text[start:stop]
			if at := strings.LastIndexByte(authority, '@'); at >= 0 {
				b.WriteString(text[i : i+3])
				b.WriteString(redactionMask)
				b.WriteByte('@')
				i = start + at + 1
				continue
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// isBareUserInfoStop are bytes that cannot occur inside a scheme-less
// userinfo run such as the proxyconnect error text "user:pass@host".
func isBareUserInfoStop(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '/', '?', '#', '\\', '"', '\'', '(', '[', ']', ',', ';', '{', '}':
		return true
	default:
		return false
	}
}

// redactBareUserInfo masks "user:password@host" authorities that carry no
// "://" prefix, for example the credentials embedded in a proxyconnect
// *url.Error. A colon is required so ordinary emails ("user@host") are kept.
func redactBareUserInfo(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	i := 0
	for i < len(text) {
		rel := strings.IndexByte(text[i:], '@')
		if rel < 0 {
			b.WriteString(text[i:])
			break
		}
		at := i + rel
		start := at
		for start > i && !isBareUserInfoStop(text[start-1]) {
			start--
		}
		if start < at && strings.IndexByte(text[start:at], ':') >= 0 &&
			(start == 0 || !isSecretWordByte(text[start-1])) {
			b.WriteString(text[i:start])
			b.WriteString(redactionMask)
			b.WriteByte('@')
			i = at + 1
			continue
		}
		b.WriteString(text[i : at+1])
		i = at + 1
	}
	return b.String()
}

// secretKeywords are matched at a word boundary and require an assignment
// separator so ordinary prose (for example "next_marker") is untouched.
var secretKeywords = []string{
	"proxy-authorization",
	"x-api-key",
	"api-key",
	"api_key",
	"apikey",
	"authorization",
	"access_token",
	"accesstoken",
	"refresh_token",
	"refreshtoken",
	"secure_refresh_token",
	"secure_refreshtoken",
	"ticketid",
	"cookie",
	"token",
	"secret",
	"password",
	"passwd",
	"signature",
	"security-token",
	"security_token",
	"ossaccesskeyid",
	"oss_access_key_id",
	"x-oss-signature",
	"x-oss-security-token",
	"x-oss-credential",
	"x-oss-access-key-id",
	// QR login session tokens appear as short query/form keys.
	"t",
	"ck",
}

// skipAssignmentPrefix consumes optional quotes/whitespace after a keyword and
// then the ":"/"=" separator and its surrounding quotes/whitespace. It returns
// the index of the value start, or -1 when no assignment separator follows.
func skipAssignmentPrefix(text string, k int) int {
	j := k
	for j < len(text) && (text[j] == ' ' || text[j] == '\t' || text[j] == '"' || text[j] == '\'') {
		j++
	}
	if j >= len(text) || (text[j] != ':' && text[j] != '=') {
		return -1
	}
	j++
	for j < len(text) && (text[j] == ' ' || text[j] == '\t' || text[j] == '"' || text[j] == '\'') {
		j++
	}
	return j
}

// authSchemePrefix advances past a Bearer/Basic scheme and its separating
// whitespace to the credential itself.
func authSchemePrefix(text string, k int) int {
	for _, scheme := range []string{"bearer", "basic"} {
		if asciiEqualFoldAt(text, k, scheme) {
			p := k + len(scheme)
			if p < len(text) && (text[p] == ' ' || text[p] == '\t') {
				return p + 1
			}
		}
	}
	return k
}

// redactAssignedValues masks every keyword=value or keyword:value occurrence.
func redactAssignedValues(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		matched := -1
		if i == 0 || !isSecretWordByte(text[i-1]) {
			bestLen := 0
			for _, kw := range secretKeywords {
				if len(kw) > bestLen && asciiEqualFoldAt(text, i, kw) {
					matched = i
					bestLen = len(kw)
				}
			}
		}
		if matched >= 0 {
			kwLen := 0
			for _, kw := range secretKeywords {
				if asciiEqualFoldAt(text, matched, kw) && len(kw) > kwLen {
					kwLen = len(kw)
				}
			}
			valueStart := skipAssignmentPrefix(text, matched+kwLen)
			if valueStart >= 0 {
				credStart := authSchemePrefix(text, valueStart)
				end := credStart
				for end < len(text) && !isSecretStop(text[end]) {
					end++
				}
				if end > credStart {
					// Preserve the keyword and its separator exactly.
					b.WriteString(text[matched:valueStart])
					b.WriteString(redactionMask)
					i = end
					continue
				}
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// redactBearerScheme masks a bare "Bearer"/"Basic <credential>" even without
// an authorization keyword. The scheme must start at a word boundary and be
// followed by at least one whitespace byte, so "basically" and "basic_auth"
// are left untouched.
func redactBearerScheme(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		matched := ""
		if i == 0 || !isSecretWordByte(text[i-1]) {
			for _, scheme := range []string{"bearer", "basic"} {
				if asciiEqualFoldAt(text, i, scheme) {
					p := i + len(scheme)
					if p < len(text) && (text[p] == ' ' || text[p] == '\t') {
						matched = scheme
						break
					}
				}
			}
		}
		if matched != "" {
			j := i + len(matched)
			k := j
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			if k > j && k < len(text) && !isSecretStop(text[k]) {
				end := k
				for end < len(text) && !isSecretStop(text[end]) {
					end++
				}
				b.WriteString(text[i:j])
				b.WriteByte(' ')
				b.WriteString(redactionMask)
				i = end
				continue
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// xmlSecretPattern matches OSS/XML error fields whose values carry credentials.
var xmlSecretPattern = regexp.MustCompile(`(?i)<(OSSAccessKeyId|AccessKeyId|AccessKeySecret|Signature|SignatureProvided|SecurityToken|Credential)([^>]*)>([^<]*)</`)

// redactXMLSecrets masks credential values inside XML error responses while
// preserving the surrounding tag names.
func redactXMLSecrets(text string) string {
	if !strings.Contains(text, "<") {
		return text
	}
	return xmlSecretPattern.ReplaceAllStringFunc(text, func(m string) string {
		loc := xmlSecretPattern.FindStringSubmatchIndex(m)
		if loc == nil {
			return m
		}
		tag := m[loc[2]:loc[3]]
		attrs := m[loc[4]:loc[5]]
		return "<" + tag + attrs + ">" + redactionMask + "</"
	})
}

// redactOutput removes credential material from text. known holds tokens this
// process currently owns and are removed verbatim (and URL-escaped).
func redactOutput(text string, known ...string) string {
	if text == "" {
		return text
	}
	text = redactURLUserInfo(text)
	text = redactBareUserInfo(text)
	for _, secret := range known {
		if secret == "" {
			continue
		}
		text = strings.ReplaceAll(text, secret, redactionMask)
		if escaped := url.QueryEscape(secret); escaped != secret {
			text = strings.ReplaceAll(text, escaped, redactionMask)
		}
		if escaped := url.PathEscape(secret); escaped != secret {
			text = strings.ReplaceAll(text, escaped, redactionMask)
		}
	}
	text = redactAssignedValues(text)
	text = redactBearerScheme(text)
	text = redactXMLSecrets(text)
	text = passwordPattern.ReplaceAllString(text, "${1}"+redactionMask)
	return text
}
