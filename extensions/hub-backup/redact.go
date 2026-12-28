//persona:layer library
package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
)

const (
	maxStatusFileBytes = 256 * 1024 // 256 KiB ceiling for status.json
	maxLogReadBytes    = 64 * 1024  // read at most the trailing 64 KiB of backup.log
	maxLogRenderRunes  = 3200       // keep rendered log block compact on mobile and web
)

var (
	reAuthHeader = regexp.MustCompile(`(?i)\b(Bearer|Basic)(\s+)([A-Za-z0-9._~+/=-]+)`)
	reQuotedKV   = regexp.MustCompile(`(?im)(["']?[A-Za-z0-9_.-]*(?:password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|authorization|cookie)[A-Za-z0-9_.-]*["']?\s*[:=]\s*)(?:"(?:[^"\\\r\n]|\\[^\r\n])*"|'(?:[^'\\\r\n]|\\[^\r\n])*'|"(?:[^"\\\r\n]|\\[^\r\n])*\\?\r?$|'(?:[^'\\\r\n]|\\[^\r\n])*\\?\r?$)`)
	reUnquotedKV = regexp.MustCompile(`(?i)(["']?[A-Za-z0-9_.-]*(?:password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|authorization|cookie)[A-Za-z0-9_.-]*["']?\s*[:=]\s*)([^\s"',}\]]+)`)
	reTokenPref  = regexp.MustCompile(`\b(jd_[A-Za-z0-9_-]{8,}|sk-[A-Za-z0-9_-]{8,}|gh[pousr]_[A-Za-z0-9_]{12,}|AKIA[0-9A-Z]{16})\b`)
	rePEMBlock   = regexp.MustCompile(`(?s)-----BEGIN [^-]+-----.*?-----END [^-]+-----`)
	reCtrlUnsafe = regexp.MustCompile(`[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]`)
)

// redactURLUserinfo scrubs userinfo (user:password@ or token@) from URLs up to the
// last '@' before the authority terminator, so passwords containing '@' or ':' and
// token-only userinfo never leak while adjacent URLs remain intact.
func redactURLUserinfo(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); {
		idx := strings.Index(s[i:], "://")
		if idx < 0 {
			out.WriteString(s[i:])
			break
		}
		authStart := i + idx + 3
		out.WriteString(s[i:authStart])
		rest := s[authStart:]
		end := 0
		for end < len(rest) {
			b := rest[end]
			if b == '/' || b == '?' || b == '#' || b == ' ' || b == '\t' || b == '\r' || b == '\n' ||
				b == '"' || b == '\'' || b == ')' || b == ']' || b == '>' || b == ',' || b == ';' {
				break
			}
			if b == ':' && strings.HasPrefix(rest[end:], "://") {
				for end > 0 {
					p := rest[end-1]
					if (p >= 'a' && p <= 'z') || (p >= 'A' && p <= 'Z') || (p >= '0' && p <= '9') || p == '+' || p == '-' || p == '.' {
						end--
					} else {
						break
					}
				}
				break
			}
			end++
		}
		authority := rest[:end]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			out.WriteString("[REDACTED]@")
			out.WriteString(authority[at+1:])
			i = authStart + end
		} else {
			i = authStart
		}
	}
	return out.String()
}

// RedactSensitive strips credentials, tokens, URL passwords, JSON/quoted secrets with spaces,
// prefixed secret env vars, PEM blocks, and control characters before any log line or error
// string reaches Persona UI or Inbox surfaces.
func RedactSensitive(s string) string {
	if s == "" {
		return ""
	}
	out := rePEMBlock.ReplaceAllString(s, "[REDACTED_PEM]")
	out = redactURLUserinfo(out)
	out = reAuthHeader.ReplaceAllString(out, "${1}${2}[REDACTED]")
	out = reQuotedKV.ReplaceAllString(out, `${1}"[REDACTED]"`)
	out = reUnquotedKV.ReplaceAllString(out, "${1}[REDACTED]")
	out = reTokenPref.ReplaceAllString(out, "[REDACTED]")
	out = reCtrlUnsafe.ReplaceAllString(out, "")
	return out
}

// readBoundedFile reads at most maxBytes from path, rejecting files that exceed the cap.
func readBoundedFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("file exceeds maximum allowed size")
	}
	return data, nil
}

// readTailLines reads up to maxLines trailing non-empty lines from path, reading at most
// maxLogReadBytes from the end of the file, and redacts sensitive material from each line.
func readTailLines(path string, maxLines int) ([]string, error) {
	if path == "" || maxLines <= 0 {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if size == 0 {
		return nil, nil
	}
	offset := int64(0)
	if size > maxLogReadBytes {
		offset = size - maxLogReadBytes
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	buf, err := io.ReadAll(io.LimitReader(f, maxLogReadBytes))
	if err != nil {
		return nil, err
	}
	// If we seeked into the middle of a line, drop the leading partial fragment.
	if offset > 0 {
		if idx := bytes.IndexByte(buf, '\n'); idx >= 0 {
			buf = buf[idx+1:]
		}
	}

	rawLines := strings.Split(strings.ReplaceAll(string(buf), "\r\n", "\n"), "\n")
	filtered := make([]string, 0, len(rawLines))
	for _, ln := range rawLines {
		cleaned := strings.TrimRight(RedactSensitive(ln), " \t")
		if strings.TrimSpace(cleaned) == "" {
			continue
		}
		filtered = append(filtered, cleaned)
	}
	if len(filtered) > maxLines {
		filtered = filtered[len(filtered)-maxLines:]
	}
	return filtered, nil
}
