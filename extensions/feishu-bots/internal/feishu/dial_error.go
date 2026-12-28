package feishu

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxHandshakeHeaderBytes = 120

// sanitizeDialError strips credentials, query parameters and fragments from any
// endpoint URL embedded in a WebSocket dial failure or handshake response
// headers while preserving scheme://host/path, HTTP status codes, underlying
// transport errors and errors.Is semantics (such as context.Canceled).
func sanitizeDialError(err error, resp *http.Response) error {
	if err == nil {
		return nil
	}
	cleaned := cleanErrorCause(err)
	if resp != nil {
		if status := sanitizeHandshakeHeader(resp.Header.Get("Handshake-Status")); status != "" {
			detail := status
			if msg := sanitizeHandshakeHeader(resp.Header.Get("Handshake-Msg")); msg != "" {
				detail = truncateUTF8Bytes(status+" "+msg, maxHandshakeHeaderBytes)
			}
			if errors.Is(cleaned, context.Canceled) || errors.Is(cleaned, context.DeadlineExceeded) {
				return fmt.Errorf("handshake: %s: %w", detail, cleaned)
			}
			return fmt.Errorf("handshake: %s", detail)
		}
	}
	if resp != nil && resp.StatusCode > 0 {
		code := strconv.Itoa(resp.StatusCode)
		msg := cleaned.Error()
		if !strings.Contains(msg, "HTTP "+code) && !strings.Contains(msg, "got "+code) {
			return fmt.Errorf("dial: HTTP %d: %w", resp.StatusCode, cleaned)
		}
	}
	return fmt.Errorf("dial: %w", cleaned)
}

func cleanErrorCause(err error) error {
	if err == nil {
		return nil
	}
	if ue, ok := err.(*url.Error); ok {
		return &url.Error{
			Op:  sanitizeURLsInText(ue.Op),
			URL: sanitizeURL(ue.URL),
			Err: cleanErrorCause(ue.Err),
		}
	}
	if u, ok := err.(interface{ Unwrap() error }); ok {
		origInner := u.Unwrap()
		cleanInner := cleanErrorCause(origInner)
		rawMsg := err.Error()
		cleanMsg := sanitizeURLsInText(rawMsg)
		if cleanInner == origInner && cleanMsg == rawMsg {
			return err
		}
		if origInner != nil {
			if origInnerMsg := origInner.Error(); origInnerMsg != "" {
				if idx := strings.Index(rawMsg, origInnerMsg); idx >= 0 {
					prefix := sanitizeURLsInText(rawMsg[:idx])
					suffix := sanitizeURLsInText(rawMsg[idx+len(origInnerMsg):])
					return fmt.Errorf("%s%w%s", prefix, cleanInner, suffix)
				}
			}
		}
		if cleanInner != nil {
			return fmt.Errorf("%s: %w", cleanMsg, cleanInner)
		}
		return errors.New(cleanMsg)
	}
	if u, ok := err.(interface{ Unwrap() []error }); ok {
		origCauses := u.Unwrap()
		changed := false
		cleanCauses := make([]error, len(origCauses))
		for i, c := range origCauses {
			cleanCauses[i] = cleanErrorCause(c)
			if cleanCauses[i] != c {
				changed = true
			}
		}
		rawMsg := err.Error()
		cleanMsg := sanitizeURLsInText(rawMsg)
		if !changed && cleanMsg == rawMsg {
			return err
		}
		return errors.Join(cleanCauses...)
	}
	rawMsg := err.Error()
	cleanMsg := sanitizeURLsInText(rawMsg)
	if cleanMsg == rawMsg {
		return err
	}
	return errors.New(cleanMsg)
}

func sanitizeURL(raw string) string {
	if raw == "" {
		return ""
	}
	if u, err := url.Parse(raw); err == nil && u.Opaque == "" {
		clean := url.URL{
			Scheme:  u.Scheme,
			Host:    u.Host,
			Path:    u.Path,
			RawPath: u.RawPath,
		}
		return clean.String()
	}
	s := raw
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	if u, err := url.Parse(s); err == nil && u.Opaque == "" {
		clean := url.URL{
			Scheme:  u.Scheme,
			Host:    u.Host,
			Path:    u.Path,
			RawPath: u.RawPath,
		}
		return clean.String()
	}
	if idx := strings.Index(s, "://"); idx >= 0 {
		prefix := s[:idx+3]
		rest := s[idx+3:]
		authority, path := rest, ""
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			authority, path = rest[:slash], rest[slash:]
		}
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			authority = authority[at+1:]
		}
		return prefix + authority + path
	}
	return s
}

func matchURLScheme(s string) int {
	for _, prefix := range [...]string{"https://", "http://", "wss://", "ws://"} {
		if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
			return len(prefix)
		}
	}
	return 0
}

func isASCIIAlphaNum(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

func sanitizeURLsInText(s string) string {
	if !strings.Contains(s, "://") {
		return s
	}
	var b strings.Builder
	wrote := false
	last := 0
	for i := 0; i < len(s); {
		if i > 0 && isASCIIAlphaNum(s[i-1]) {
			i++
			continue
		}
		schemeLen := matchURLScheme(s[i:])
		if schemeLen == 0 {
			i++
			continue
		}
		end := i + schemeLen
		for end < len(s) {
			r, size := utf8.DecodeRuneInString(s[end:])
			if r <= ' ' || unicode.IsSpace(r) || unicode.IsControl(r) ||
				r == '"' || r == '\'' || r == '<' || r == '>' || r == '`' {
				break
			}
			end += size
		}
		quoted := i > 0 && end < len(s) &&
			((s[i-1] == '"' && s[end] == '"') ||
				(s[i-1] == '\'' && s[end] == '\'') ||
				(s[i-1] == '<' && s[end] == '>') ||
				(s[i-1] == '`' && s[end] == '`'))
		rawEnd := end
		if !quoted {
		trimLoop:
			for rawEnd > i+schemeLen {
				switch s[rawEnd-1] {
				case '.', ',', ';', ':':
					rawEnd--
				case ')':
					if strings.Count(s[i:rawEnd], ")") > strings.Count(s[i:rawEnd], "(") {
						rawEnd--
					} else {
						break trimLoop
					}
				case ']':
					if strings.Count(s[i:rawEnd], "]") > strings.Count(s[i:rawEnd], "[") {
						rawEnd--
					} else {
						break trimLoop
					}
				default:
					break trimLoop
				}
			}
		}
		raw := s[i:rawEnd]
		clean := sanitizeURL(raw)
		if clean != raw {
			if !wrote {
				b.Grow(len(s))
				wrote = true
			}
			b.WriteString(s[last:i])
			b.WriteString(clean)
			last = rawEnd
		}
		i = rawEnd
	}
	if !wrote {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func sanitizeHandshakeHeader(v string) string {
	if v == "" {
		return ""
	}
	s := stripQueryTokens(sanitizeURLsInText(v))
	var b strings.Builder
	b.Grow(min(len(s), maxHandshakeHeaderBytes))
	pendingSpace := false
	for _, r := range s {
		if r == '\r' || r == '\n' || r == '\t' || unicode.IsSpace(r) {
			if b.Len() > 0 {
				pendingSpace = true
			}
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		if pendingSpace {
			b.WriteByte(' ')
			pendingSpace = false
		}
		b.WriteRune(r)
	}
	return truncateUTF8Bytes(b.String(), maxHandshakeHeaderBytes)
}

func stripQueryTokens(s string) string {
	if !strings.ContainsRune(s, '?') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '?' && i+1 < len(s) {
			next, _ := utf8.DecodeRuneInString(s[i+1:])
			if next > ' ' && !unicode.IsSpace(next) && !unicode.IsControl(next) &&
				next != '"' && next != '\'' && next != '<' && next != '>' && next != '`' {
				i++
				for i < len(s) {
					r, size := utf8.DecodeRuneInString(s[i:])
					if r <= ' ' || unicode.IsSpace(r) || unicode.IsControl(r) ||
						r == '"' || r == '\'' || r == '<' || r == '>' || r == '`' {
						break
					}
					i += size
				}
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		b.WriteRune(r)
		i += size
	}
	return b.String()
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
