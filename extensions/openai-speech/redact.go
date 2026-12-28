package main

import (
	"net/url"
	"os"
	"regexp"
	"strings"
)

// skPattern matches common provider secret prefixes even when they appear
// without a key/value separator.
var skPattern = regexp.MustCompile(`sk-[A-Za-z0-9_-]{6,}`)

// namedSecretKeys are credential field names accepted with either ":" or "="
// separators (including JSON quote wrapping).
var namedSecretKeys = []string{
	"x-api-access-key", "x-api-key", "api-key", "api_key", "apikey",
	"access_token", "refresh_token", "api_token", "token",
	"password", "passwd", "secret",
}

// secretQueryParams are query parameters that carry a credential.
var secretQueryParams = map[string]struct{}{
	"key": {}, "token": {}, "access_token": {}, "access_key": {},
	"api_key": {}, "api-key": {}, "apikey": {},
	"secret": {}, "signature": {}, "x-api-key": {}, "x-api-access-key": {},
	"password": {}, "passwd": {}, "refresh_token": {}, "client_secret": {},
}

// asciiFoldByte lowercases only ASCII A-Z bytes. Multi-byte runes are never
// rewritten, so byte offsets always refer to the original message.
func asciiFoldByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func asciiWordAt(s string, i int, word string) bool {
	if i < 0 || i+len(word) > len(s) {
		return false
	}
	for j := 0; j < len(word); j++ {
		if asciiFoldByte(s[i+j]) != word[j] {
			return false
		}
	}
	return true
}

// isAuthorityHardTerminator reports bytes that always end a URL authority
// (host[:port] or userinfo) when scanning an error message. ')' and ']' are
// excluded because passwords may contain them; authorityEnd treats them as
// terminators only after an '@' has been seen.
func isAuthorityHardTerminator(b byte) bool {
	switch b {
	case '/', '?', '#', '\\', ' ', '\t', '\r', '\n', '"', '\'':
		return true
	default:
		return false
	}
}

// authorityEnd returns the index just past the authority starting at start.
func authorityEnd(text string, start int) int {
	end := start
	seenAt := false
	for end < len(text) {
		c := text[end]
		if c == '@' {
			seenAt = true
			end++
			continue
		}
		if (c == ')' || c == ']') && seenAt {
			return end
		}
		if isAuthorityHardTerminator(c) {
			return end
		}
		end++
	}
	return end
}

// redactURLUserInfo replaces every userinfo span (user:password@) inside a URL
// authority while keeping the host and port. It scans original bytes and uses
// the last '@' so a password containing '@' or ')' stays hidden.
func redactURLUserInfo(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		rel := strings.Index(text[i:], "://")
		if rel < 0 {
			b.WriteString(text[i:])
			break
		}
		authStart := i + rel + 3
		authEnd := authorityEnd(text, authStart)
		authority := text[authStart:authEnd]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			b.WriteString(text[i:authStart])
			b.WriteString("[REDACTED]")
			b.WriteString(authority[at:])
			i = authEnd
			continue
		}
		// Advance past the scheme and authority, but stop before an overlapping
		// "://" whose colon was part of this malformed authority (for example
		// "https://host]https://user:pass@h"), so the next URL is still scanned.
		next := authEnd
		if authEnd >= 2 && authEnd+1 < len(text) && text[authEnd-1] == ':' && text[authEnd] == '/' && text[authEnd+1] == '/' {
			next = authEnd - 1
		}
		b.WriteString(text[i:next])
		i = next
	}
	return b.String()
}

func asciiLowerBytes(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		b.WriteByte(asciiFoldByte(s[i]))
	}
	return b.String()
}

// isQueryStop reports bytes that end a URL query parameter or value when
// scanning an error message. '/' and '?' are legal inside query values and
// must not truncate redaction; fragment, whitespace, quotes and brackets end
// the surrounding URL text.
func isQueryStop(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '"', '\'', ')', ']', '#', '<', '>', '`', '\\':
		return true
	default:
		return false
	}
}

// redactQuerySecrets hides credential values in URL query strings.
func redactQuerySecrets(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		c := text[i]
		if c != '?' && c != '&' {
			b.WriteByte(c)
			i++
			continue
		}
		b.WriteByte(c)
		i++
		start := i
		for i < len(text) && text[i] != '&' && text[i] != '?' && text[i] != '=' && !isQueryStop(text[i]) {
			i++
		}
		if i < len(text) && text[i] == '=' {
			eq := i
			name := asciiLowerBytes(text[start:eq])
			_, secret := secretQueryParams[name]
			i++
			if secret {
				for i < len(text) && text[i] != '&' && !isQueryStop(text[i]) {
					i++
				}
			} else {
				for i < len(text) && text[i] != '&' && text[i] != '?' && !isQueryStop(text[i]) {
					i++
				}
			}
			end := i
			if secret {
				b.WriteString(text[start:eq])
				b.WriteByte('=')
				b.WriteString("[REDACTED]")
				if end < len(text) {
					if text[end] == '&' {
						continue
					}
					b.WriteByte(text[end])
					i = end + 1
					continue
				}
				continue
			}
			b.WriteString(text[start:end])
			continue
		}
		b.WriteString(text[start:i])
	}
	return b.String()
}

func isSecretStop(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '"', '\'', ')', ',', ';', '&':
		return true
	default:
		return false
	}
}

// redactBareScheme redacts the secret that follows a standalone "Bearer" or
// "Basic" scheme separated by whitespace when no colon is present (for example
// `Bearer sk-abc`).
func redactBareScheme(text, scheme string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		prevWord := i > 0 && isWordByte(text[i-1])
		if !prevWord && asciiWordAt(text, i, scheme) {
			afterScheme := i + len(scheme)
			k := afterScheme
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			if k > afterScheme && k < len(text) && text[k] != ':' && text[k] != '=' {
				quote := byte(0)
				start := k
				if text[k] == '"' || text[k] == '\'' {
					quote = text[k]
					start = k + 1
				}
				end := start
				if quote != 0 {
					for end < len(text) {
						if text[end] == '\\' && end+1 < len(text) {
							end += 2
							continue
						}
						if text[end] == quote || text[end] == '\r' || text[end] == '\n' {
							break
						}
						end++
					}
				} else {
					for end < len(text) && !isSecretStop(text[end]) {
						end++
					}
				}
				if end > start {
					b.WriteString(text[i:start])
					b.WriteString("[REDACTED]")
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

// isSecretNameBoundary reports whether position i starts a standalone field
// name: only an ASCII letter or digit immediately before it continues a word.
// Underscores and hyphens separate names such as OPENAI_API_KEY or x-api-key.
func isSecretNameBoundary(text string, i int) bool {
	if i == 0 {
		return true
	}
	c := text[i-1]
	return !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'))
}

// redactNamedAssignment redacts the value after a credential name and a ":" or
// "=" separator, tolerating surrounding quotes and spaces (including JSON).
func redactNamedAssignment(text, name string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if isSecretNameBoundary(text, i) && asciiWordAt(text, i, name) {
			k := i + len(name)
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			if k < len(text) && (text[k] == '"' || text[k] == '\'') {
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
			}
			if k < len(text) && (text[k] == ':' || text[k] == '=') {
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
				var quote byte
				if k < len(text) && (text[k] == '"' || text[k] == '\'') {
					quote = text[k]
					k++
				}
				end := k
				if quote != 0 {
					for end < len(text) {
						if text[end] == '\\' && end+1 < len(text) {
							end += 2
							continue
						}
						if text[end] == quote || text[end] == '\r' || text[end] == '\n' {
							break
						}
						end++
					}
				} else {
					for end < len(text) && !isSecretStop(text[end]) {
						end++
					}
				}
				if end > k {
					b.WriteString(text[i:k])
					b.WriteString("[REDACTED]")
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

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// isSchemeByte reports bytes that can appear in an HTTP auth-scheme token.
func isSchemeByte(b byte) bool {
	if isASCIILetter(b) || (b >= '0' && b <= '9') {
		return true
	}
	switch b {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	default:
		return false
	}
}

func isKnownAuthScheme(word string) bool {
	switch strings.ToLower(word) {
	case "bearer", "basic", "token", "apikey", "api-key", "jwt", "bot", "sharedkey",
		"digest", "negotiate", "ntlm", "oauth", "aws4-hmac-sha256",
		"hoba", "mutual", "scram-sha-1", "scram-sha-256":
		return true
	default:
		return false
	}
}

// looksLikeAuthScheme reports whether an unrecognized leading token is more
// likely an auth scheme than a single plain secret word: any digit, uppercase
// letter or scheme punctuation marks it as scheme-like, so the whole remainder
// of the header can be redacted without leaving its credential exposed.
func looksLikeAuthScheme(word string) bool {
	if word == "" || !isASCIILetter(word[0]) {
		return false
	}
	if isKnownAuthScheme(word) {
		return true
	}
	for i := 0; i < len(word); i++ {
		c := word[i]
		if c < 'a' || c > 'z' {
			return true
		}
	}
	return false
}

// isMultiTokenAuthScheme reports schemes whose credential has several
// whitespace- or comma-separated parameters rather than a single token.
func isMultiTokenAuthScheme(word string) bool {
	switch strings.ToLower(word) {
	case "digest", "negotiate", "ntlm", "oauth", "aws4-hmac-sha256",
		"hoba", "mutual", "scram-sha-1", "scram-sha-256":
		return true
	default:
		return false
	}
}

// redactHeaderValue removes the credential following an authorization keyword,
// preserving a known HTTP auth scheme only for the two Authorization headers.
// The scan works on original bytes, so a Unicode fold that changes UTF-8 length
// cannot shift offsets.
func redactHeaderValue(text, keyword string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		prevWord := i > 0 && isWordByte(text[i-1])
		if !prevWord && asciiWordAt(text, i, keyword) {
			j := i + len(keyword)
			k := j
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			if k < len(text) && (text[k] == '"' || text[k] == '\'') {
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
			}
			if k < len(text) && text[k] == ':' {
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
				secretStart := k
				multiToken := false
				if keyword == "authorization" || keyword == "proxy-authorization" {
					schemeEnd := k
					for schemeEnd < len(text) && isSchemeByte(text[schemeEnd]) {
						schemeEnd++
					}
					if schemeEnd > k && schemeEnd < len(text) && (text[schemeEnd] == ' ' || text[schemeEnd] == '\t') {
						scheme := text[k:schemeEnd]
						if isKnownAuthScheme(scheme) {
							secretStart = schemeEnd + 1
							for secretStart < len(text) && (text[secretStart] == ' ' || text[secretStart] == '\t') {
								secretStart++
							}
							multiToken = isMultiTokenAuthScheme(scheme)
						} else if looksLikeAuthScheme(scheme) {
							// An unrecognized scheme keeps its credential and the rest of
							// the header line redacted from the scheme token onward.
							multiToken = true
						}
					}
				}
				var quote byte
				if secretStart < len(text) && (text[secretStart] == '"' || text[secretStart] == '\'') {
					quote = text[secretStart]
					secretStart++
				}
				end := secretStart
				if quote != 0 {
					for end < len(text) {
						if text[end] == '\\' && end+1 < len(text) {
							end += 2
							continue
						}
						if text[end] == quote || text[end] == '\r' || text[end] == '\n' {
							break
						}
						end++
					}
				} else if multiToken {
					for end < len(text) && text[end] != '\r' && text[end] != '\n' {
						end++
					}
				} else {
					for end < len(text) && !isSecretStop(text[end]) {
						end++
					}
				}
				if end > secretStart {
					b.WriteString(text[i:secretStart])
					b.WriteString("[REDACTED]")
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

// redactSecrets removes the configured API token, proxy credentials and common
// authorization header values before an error is logged or sent to a client.
func redactSecrets(text, token string) string {
	if token != "" {
		text = strings.ReplaceAll(text, token, "[REDACTED]")
		if escaped := url.QueryEscape(token); escaped != token {
			text = strings.ReplaceAll(text, escaped, "[REDACTED]")
		}
		if escaped := url.PathEscape(token); escaped != token {
			text = strings.ReplaceAll(text, escaped, "[REDACTED]")
		}
	}
	// Userinfo is redacted first so inserted brackets cannot truncate the authority scan.
	text = redactURLUserInfo(text)
	text = redactQuerySecrets(text)
	for _, keyword := range []string{"proxy-authorization", "authorization", "bearer", "basic"} {
		text = redactHeaderValue(text, keyword)
	}
	// Some errors quote the scheme without a colon: "Bearer sk-...", "Basic ...".
	text = redactBareScheme(text, "bearer")
	text = redactBareScheme(text, "basic")
	for _, name := range namedSecretKeys {
		text = redactNamedAssignment(text, name)
	}
	text = skPattern.ReplaceAllString(text, "[REDACTED]")
	for _, envKey := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		raw := strings.TrimSpace(os.Getenv(envKey))
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err == nil && u != nil && u.User != nil {
			if pass, ok := u.User.Password(); ok && pass != "" {
				text = strings.ReplaceAll(text, pass, "[REDACTED]")
				if escaped := url.QueryEscape(pass); escaped != pass {
					text = strings.ReplaceAll(text, escaped, "[REDACTED]")
				}
				if escaped := url.PathEscape(pass); escaped != pass {
					text = strings.ReplaceAll(text, escaped, "[REDACTED]")
				}
			}
		}
	}
	return text
}

// redactedError keeps the original error chain (errors.Is/As still work) while
// presenting a credential-free message.
type redactedError struct {
	err  error
	text string
}

func (e *redactedError) Error() string { return e.text }
func (e *redactedError) Unwrap() error { return e.err }

// scrubError redacts the configured key from err's message without breaking its
// chain. When nothing changes the original error is returned unchanged.
func scrubError(err error, key string) error {
	if err == nil {
		return nil
	}
	text := redactSecrets(err.Error(), key)
	if text == err.Error() {
		return err
	}
	return &redactedError{err: err, text: text}
}
