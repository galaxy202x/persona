package filelinks

import (
	"path"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	refDefRe   = lazyre.New(`^([ ]{0,3}\[[^\]\n]+\]:[ \t]+)(<([^>\r\n]+)>|(\S+))(.*)$`)
	linkTailRe = lazyre.New(`^[ \t]*(?:(?:"(?:\\[\s\S]|[^"\\])*"|'(?:\\[\s\S]|[^'\\])*'|\((?:\\[\s\S]|[^)\\])*\))[ \t]*)?\)`)
	winDriveRe = lazyre.New(`^/([A-Za-z])(?::|%3[Aa])/(.+)$`)
)

func ContainsFileScheme(s string) bool {
	for off := 0; off < len(s); {
		idx := strings.Index(s[off:], "://")
		if idx < 0 {
			return false
		}
		pos := off + idx
		if pos >= 4 && (s[pos-4]|0x20) == 'f' && (s[pos-3]|0x20) == 'i' && (s[pos-2]|0x20) == 'l' && (s[pos-1]|0x20) == 'e' {
			return true
		}
		off = pos + 3
	}
	return false
}

func hexNibble(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	default:
		return 0, false
	}
}

// agyDecodeSafe decodes every valid %XX escape piecewise without failing open on unrelated invalid % sequences,
// matching decodeSafe in integrations/antigravity/src/file-links.ts.
func decodeSafe(s string) string {
	if !strings.ContainsRune(s, '%') {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '%' && i+2 < len(s) {
			if hi, ok1 := hexNibble(s[i+1]); ok1 {
				if lo, ok2 := hexNibble(s[i+2]); ok2 {
					out.WriteByte((hi << 4) | lo)
					i += 3
					continue
				}
			}
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

func isValidAgyProfileID(id string) bool {
	if len(id) == 0 || len(id) > 32 || id == "default" || id == "native" {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isLowerAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 {
			if !isLowerAlphaNum {
				return false
			}
			continue
		}
		if !isLowerAlphaNum && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func hasControlByte(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// CanonicalizeManagedBrainPath rewrites a managed Antigravity profile's virtual-HOME brain path
// (<home>/.persona/agy-profiles/<id>/home/.gemini/antigravity-cli/brain/...) to the shared brain
// path (<home>/.gemini/antigravity-cli/brain/...), mirroring canonicalizeManagedBrainPath in
// integrations/antigravity/src/file-links.ts. Any non-brain path, invalid profile ID, or
// traversal/empty segment is returned untouched.
func CanonicalizeManagedBrainPath(raw string) string {
	return rewriteManagedBrainPath(raw, false)
}

func rewriteManagedBrainPath(raw string, urlEncoded bool) string {
	if raw == "" || hasControlByte(raw) {
		return raw
	}
	if urlEncoded && strings.Contains(strings.ToLower(raw), "%00") {
		return raw
	}
	lower := strings.ToLower(raw)
	if !strings.Contains(lower, ".persona") || !strings.Contains(lower, "agy-profiles") || !strings.Contains(lower, "brain") {
		return raw
	}
	var rootLen int
	switch {
	case raw[0] == '/':
		if len(raw) > 1 && raw[1] == '/' {
			return raw
		}
		rootLen = 1
	case len(raw) >= 3 && ((raw[0] >= 'a' && raw[0] <= 'z') || (raw[0] >= 'A' && raw[0] <= 'Z')) && raw[1] == ':' && (raw[2] == '/' || raw[2] == '\\'):
		rootLen = 3
	default:
		return raw
	}

	endLimit := len(raw)
	if endLimit > rootLen && (raw[endLimit-1] == '/' || raw[endLimit-1] == '\\') {
		endLimit--
	}
	type seg struct {
		text  string
		start int
	}
	var segs []seg
	for pos := rootLen; pos < endLimit; {
		next := pos
		for next < endLimit && raw[next] != '/' && raw[next] != '\\' {
			next++
		}
		text := raw[pos:next]
		if text == "" || text == "." || text == ".." {
			return raw
		}
		if urlEncoded {
			dec := decodeSafe(text)
			if dec == "" || dec == "." || dec == ".." || strings.ContainsAny(dec, `/\`) || hasControlByte(dec) {
				return raw
			}
		}
		segs = append(segs, seg{text: text, start: pos})
		pos = next + 1
		if next < endLimit && pos == endLimit {
			return raw
		}
	}

	for i := range segs {
		low := strings.ToLower(segs[i].text)
		if low == "agy-profiles" {
			return raw
		}
		if low != ".persona" {
			continue
		}
		if i < 1 || i+6 >= len(segs) {
			return raw
		}
		if !strings.EqualFold(segs[i+1].text, "agy-profiles") ||
			!isValidAgyProfileID(segs[i+2].text) ||
			!strings.EqualFold(segs[i+3].text, "home") ||
			!strings.EqualFold(segs[i+4].text, ".gemini") ||
			!strings.EqualFold(segs[i+5].text, "antigravity-cli") ||
			!strings.EqualFold(segs[i+6].text, "brain") {
			return raw
		}
		return raw[:segs[i].start] + raw[segs[i+4].start:]
	}
	return raw
}

func LocalFileURLToPath(dest string) string {
	if len(dest) <= 8 || !strings.EqualFold(dest[:7], "file://") {
		return ""
	}
	for i := 0; i < len(dest); i++ {
		if dest[i] < 0x20 || dest[i] == 0x7f {
			return ""
		}
	}
	if strings.Contains(strings.ToLower(dest), "%00") {
		return ""
	}
	raw, frag := dest[7:], ""
	if hash := strings.IndexByte(raw, '#'); hash >= 0 {
		raw, frag = raw[:hash], raw[hash:]
	}
	if strings.ContainsRune(raw, '?') {
		return ""
	}
	var p string
	switch {
	case strings.HasPrefix(raw, "/"):
		p = raw
	case len(raw) >= 10 && strings.EqualFold(raw[:10], "localhost/"):
		p = raw[9:]
	default:
		return ""
	}
	decoded := decodeSafe(p)
	if p == "/" || strings.HasPrefix(p, "//") || decoded == "/" || strings.HasPrefix(decoded, "//") {
		return ""
	}
	for i := 0; i < len(decoded); i++ {
		if decoded[i] < 0x20 || decoded[i] == 0x7f {
			return ""
		}
	}
	norm := strings.ToLower(path.Clean(decoded))
	if norm == "/api/v1" || strings.HasPrefix(norm, "/api/v1/") {
		return ""
	}
	plain := p
	if m := winDriveRe.FindStringSubmatch(p); m != nil {
		plain = m[1] + ":/" + m[2]
	}
	return rewriteManagedBrainPath(plain, true) + frag
}

func unescapedBracket(line string, idx int) bool {
	slashes := 0
	for i := idx - 1; i >= 0 && line[i] == '\\'; i-- {
		slashes++
	}
	return slashes%2 == 0
}

func RewriteFileLinksLine(line string) string {
	if !ContainsFileScheme(line) {
		return line
	}
	if def := refDefRe.FindStringSubmatch(line); def != nil {
		dest, angled := def[4], false
		if def[3] != "" {
			dest, angled = def[3], true
		}
		if next := LocalFileURLToPath(dest); next != "" {
			if angled {
				return def[1] + "<" + next + ">" + def[5]
			}
			return def[1] + next + def[5]
		}
	}
	var out strings.Builder
	for i := 0; i < len(line); {
		if line[i] == '`' {
			n := 0
			for i+n < len(line) && line[i+n] == '`' {
				n++
			}
			j, closed := i+n, -1
			for j < len(line) {
				if line[j] == '`' {
					m := 0
					for j+m < len(line) && line[j+m] == '`' {
						m++
					}
					if m == n {
						closed = j + m
						break
					}
					j += m
				} else {
					j++
				}
			}
			end := i + n
			if closed >= 0 {
				end = closed
			}
			out.WriteString(line[i:end])
			i = end
			continue
		}
		if line[i] == ']' && i+1 < len(line) && line[i+1] == '(' && unescapedBracket(line, i) {
			j := i + 2
			for j < len(line) && (line[j] == ' ' || line[j] == '\t') {
				j++
			}
			if j < len(line) && line[j] == '<' {
				k := j + 1
				for k < len(line) && line[k] != '>' && line[k] != '<' {
					if line[k] == '\\' && k+1 < len(line) {
						k += 2
					} else {
						k++
					}
				}
				if k < len(line) && line[k] == '>' && linkTailRe.MatchString(line[k+1:]) {
					if next := LocalFileURLToPath(line[j+1 : k]); next != "" {
						out.WriteString(line[i:j])
						out.WriteByte('<')
						out.WriteString(next)
						out.WriteByte('>')
						i = k + 1
						continue
					}
				}
			} else {
				k, depth := j, 0
				for k < len(line) {
					ch := line[k]
					if ch == '\\' && k+1 < len(line) {
						k += 2
						continue
					}
					if ch == ' ' || ch == '\t' || ch == '\r' {
						break
					}
					if ch == '(' {
						depth++
						k++
					} else if ch == ')' {
						if depth == 0 {
							break
						}
						depth--
						k++
					} else {
						k++
					}
				}
				if k > j && depth == 0 && linkTailRe.MatchString(line[k:]) {
					if next := LocalFileURLToPath(line[j:k]); next != "" {
						out.WriteString(line[i:j])
						out.WriteString(next)
						i = k
						continue
					}
				}
			}
		}
		out.WriteByte(line[i])
		i++
	}
	return out.String()
}

// agyAssistantText mirrors cleanAssistantText in integrations/antigravity/lib/file-links.js:
// Antigravity assistant replies emit local file:// links and images, which Persona clients
// exclude at the generic Markdown boundary (#12102, #12296). Normalize local file:// links
// outside code blocks and inline code spans into plain machine paths.
