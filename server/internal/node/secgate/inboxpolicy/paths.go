// Package inboxpolicy is the pure Inbox path/secret isolation rule engine extracted from the
// node root. It owns path normalization that preserves symlink-and-".." ordering, fail-closed
// candidate expansion, deny-pattern matching and glob validation, the tool-payload path
// collector, and the runtime permission decision orchestration.
//
// The node root supplies the Node-bound environment (home, symlink resolution, off-limits
// checks and the assembled secret/memory pattern lists) through Environment; this package
// never imports internal/node and declares //persona:layer library.
//
//persona:layer library
package inboxpolicy

import (
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// TruncatedNoteRe matches the runtime's "command output truncated" marker appended to a note.
// A path-bearing note carrying this marker is untrustworthy and fails closed. The node root
// aliases its own historical variable to this canonical definition.
var TruncatedNoteRe = lazyre.New(`\n…（已截断，共 [0-9]+ 字节）$`)

// foldPath compares paths as the default file systems of macOS and Windows do (identity.FoldName).
func foldPath(p string) string { return identity.FoldName(filepath.ToSlash(p)) }

// absPath makes a path absolute against the process working directory, spelling Windows short
// names out (longPath). It mirrors the node root's package-level absPath.
func absPath(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return localpath.LongPath(a)
	}
	return p
}

// PathKey compares paths as the file system does: exactly, except on Windows.
func PathKey(p string) string {
	p = filepath.ToSlash(filepath.Clean(p))
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}

// DecodeFileURI decodes a file: URI. isFileURI reports whether raw was a file URI; bad reports
// a malformed or non-local URI that must fail closed.
func DecodeFileURI(raw string) (decoded string, isFileURI, bad bool) {
	if !strings.HasPrefix(strings.ToLower(raw), "file:") {
		return raw, false, false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", true, true
	}
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		return "", true, true
	}
	p := u.Path
	if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	if strings.TrimSpace(p) == "" {
		return "", true, true
	}
	return filepath.FromSlash(p), true, false
}

// JoinUncleaned concatenates baseCwd and rel WITHOUT calling filepath.Clean so symlink + ".."
// traversals (e.g. /tmp/link/../secret.key where /tmp/link -> ~/.persona/assistant) are
// evaluated against the filesystem before lexical ".." collapse.
func JoinUncleaned(baseCwd, rel string) string {
	if baseCwd == "" {
		return absPath(rel)
	}
	return strings.TrimRight(baseCwd, `/\`) + string(os.PathSeparator) + rel
}

// ExpandHomeUncleaned expands "~" and "~/..." (and `~\...` on Windows) against home without
// calling filepath.Join/filepath.Clean, preserving any symlink + ".." components so resolution
// follows symlinks before ".." climbs.
func ExpandHomeUncleaned(p, home string) string {
	if home == "" {
		return p
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") || (filepath.Separator == '\\' && strings.HasPrefix(p, `~\`)) {
		return JoinUncleaned(home, p[2:])
	}
	return p
}

// LiteralTildePresent reports whether baseCwd contains a literal "~" entry (or cannot be
// safely checked), which could make a quoted "~/..." diverge between $HOME/... and <baseCwd>/~/....
func LiteralTildePresent(baseCwd string) bool {
	if strings.TrimSpace(baseCwd) == "" || !filepath.IsAbs(baseCwd) {
		return true
	}
	_, err := os.Lstat(JoinUncleaned(baseCwd, "~"))
	return !errors.Is(err, fs.ErrNotExist)
}

// UncleanedCandidates expands rawPath against home and baseCwd without trimming literal
// filename whitespace or collapsing symlink + ".." segments. Leading/trailing whitespace yields
// both the verbatim and trimmed variants; a literal "~" under baseCwd yields both $HOME and
// <baseCwd>/~ forms. A non-empty relative baseCwd fails closed (bad == true).
func UncleanedCandidates(rawPath, baseCwd, home string) ([]string, bool) {
	if rawPath == "" {
		return nil, false
	}
	variants := []string{rawPath}
	if trimmed := strings.TrimSpace(rawPath); trimmed != rawPath && trimmed != "" {
		variants = append(variants, trimmed)
	}
	var out []string
	add := func(cand string) {
		if cand != "" && !slices.Contains(out, cand) {
			out = append(out, cand)
		}
	}
	anyBad := false
	for _, v := range variants {
		if TruncatedNoteRe.MatchString(v) {
			anyBad = true
			continue
		}
		if decoded, isURI, bad := DecodeFileURI(v); isURI {
			if bad {
				anyBad = true
				continue
			}
			v = decoded
		}
		exp := ExpandHomeUncleaned(v, home)
		resolveBase := baseCwd
		if filepath.IsAbs(exp) {
			add(exp)
			if strings.HasPrefix(v, "~") {
				if resolveBase == "" {
					if wd, err := os.Getwd(); err == nil && filepath.IsAbs(wd) {
						resolveBase = wd
					} else {
						anyBad = true
						continue
					}
				} else if !filepath.IsAbs(resolveBase) {
					anyBad = true
					continue
				}
				if LiteralTildePresent(resolveBase) {
					add(JoinUncleaned(resolveBase, v))
				}
			}
			continue
		}
		if resolveBase == "" && !shellcmd.HostMisreads(exp) {
			if wd, err := os.Getwd(); err == nil && filepath.IsAbs(wd) {
				resolveBase = wd
			} else {
				anyBad = true
				continue
			}
		} else if !filepath.IsAbs(resolveBase) || shellcmd.HostMisreads(exp) { // Windows: /proc, /c/Users are not under it
			anyBad = true
			continue
		}
		add(JoinUncleaned(resolveBase, exp))
	}
	return out, anyBad
}

// SensitiveVirtualRoot flags the kernel virtual filesystems whose contents hand out secrets.
func SensitiveVirtualRoot(candidate string) bool {
	cand := foldPath(filepath.Clean(candidate))
	return cand == "/" || cand == "/proc" || strings.HasPrefix(cand, "/proc/") || cand == "/sys" || strings.HasPrefix(cand, "/sys/")
}

// PathIsAncestorOfPattern reports whether candidate is the deny pattern's directory or an
// ancestor of it (used for recursive search fail-closed).
func PathIsAncestorOfPattern(candidate, pattern string) bool {
	cand := foldPath(filepath.Clean(candidate))
	pat := foldPath(strings.TrimSpace(pattern))
	if cand == "" || pat == "" {
		return false
	}
	target := strings.TrimSuffix(pat, "/**")
	if target == "" {
		return false
	}
	if cand == "/" {
		return strings.HasPrefix(target, "/")
	}
	return target == cand || strings.HasPrefix(target, cand+"/")
}

// DenyPatternMatches reports whether candidate (cleaned, folded) matches a slash-normalized
// deny pattern: a "/**" directory tree, a same-directory glob, or an exact path.
func DenyPatternMatches(candidate, pattern string) bool {
	cand := foldPath(filepath.Clean(candidate))
	pat := foldPath(strings.TrimSpace(pattern))
	if cand == "" || pat == "" {
		return false
	}
	if strings.HasSuffix(pat, "/**") {
		dir := strings.TrimSuffix(pat, "/**")
		return cand == dir || strings.HasPrefix(cand, dir+"/")
	}
	if strings.Contains(pat, "*") {
		if path.Dir(cand) != path.Dir(pat) {
			return false
		}
		matched, err := path.Match(path.Base(pat), path.Base(cand))
		return err == nil && matched
	}
	return cand == pat
}

// PatternCheck validates a glob/pattern coming from a tool payload and returns its safe static
// prefix. A denied result means the pattern contains a traversal/class/brace trick that must
// fail closed rather than be honored.
func PatternCheck(pat string) (prefix string, denied bool) {
	if pat == "" {
		return "", false
	}
	trimmed := strings.TrimSpace(pat)
	if TruncatedNoteRe.MatchString(pat) || (trimmed != pat && TruncatedNoteRe.MatchString(trimmed)) {
		return "", true
	}
	norm := strings.ReplaceAll(pat, `\`, "/")
	// Reject any ".." or 2-char wildcard/brace parent-dir segment (e.g. "../secret.key",
	// ".?/.ssh/*", "??/secret.key", ".{.,a}/secret.key", "{../a,b}").
	for _, piece := range strings.FieldsFunc(norm, func(r rune) bool { return r == '/' || r == '{' || r == '}' || r == ',' }) {
		if isParentDirPiece(piece) {
			return "", true
		}
	}
	for _, seg := range strings.Split(norm, "/") {
		if segmentCanMatchParentDir(strings.TrimSpace(seg)) {
			return "", true
		}
	}
	// Reject character classes [...] that can match "/" or, before a "/", can match "."
	// (including literal-first "]", ASCII ranges like [--0], and POSIX classes like [[:punct:]]).
	for i := 0; i < len(norm); i++ {
		if norm[i] != '[' {
			continue
		}
		closeIdx, malformed := scanCharClass(norm, i)
		if malformed {
			return "", true
		}
		if closeIdx < 0 {
			tail := norm[i+1:]
			if charClassBodyCanMatch(tail, '/') || charClassBodyCanMatch(tail, '.') {
				return "", true
			}
			break
		}
		body := norm[i+1 : closeIdx]
		after := norm[closeIdx+1:]
		if charClassBodyCanMatch(body, '/') {
			return "", true
		}
		if strings.Contains(after, "/") && (strings.HasPrefix(body, "^") || strings.HasPrefix(body, "!") || charClassBodyCanMatch(body, '.')) {
			return "", true
		}
		i = closeIdx
	}
	// Reject brace expansions {...} containing path separators, "~", or ".." (e.g. "{/Users/.../secret.key,*.md}"),
	// while preserving safe extension braces such as "**/*.{ts,tsx}".
	braceDepth := 0
	for i := 0; i < len(norm); i++ {
		switch norm[i] {
		case '{':
			braceDepth++
		case '}':
			if braceDepth > 0 {
				braceDepth--
			}
		default:
			if braceDepth > 0 {
				if norm[i] == '/' || norm[i] == '~' || (norm[i] == '.' && i+1 < len(norm) && norm[i+1] == '.') {
					return "", true
				}
			}
		}
	}
	if braceDepth > 0 && (strings.ContainsAny(norm, "/~") || strings.Contains(norm, "..")) {
		return "", true
	}
	trimmedNorm := strings.TrimSpace(norm)
	if !strings.ContainsAny(norm, "/") && !strings.HasPrefix(norm, "~") && !strings.HasPrefix(trimmedNorm, "~") &&
		!strings.HasPrefix(strings.ToLower(pat), "file:") && !strings.HasPrefix(strings.ToLower(trimmed), "file:") {
		return "", false
	}
	if idx := strings.IndexAny(pat, "*?[{"); idx >= 0 {
		head := pat[:idx]
		if slash := strings.LastIndexAny(head, `/\`); slash >= 0 {
			head = head[:slash+1]
		} else if strings.TrimSpace(head) == "~" {
			return head, false
		} else {
			return "", false
		}
		return head, false
	}
	return pat, false
}

func isParentDirPiece(piece string) bool {
	p := strings.TrimSpace(piece)
	return len(p) == 2 && (p[0] == '.' || p[0] == '?') && (p[1] == '.' || p[1] == '?')
}

// segmentCanMatchParentDir reports whether a single "/"-separated glob segment (possibly
// containing nested brace expansions) can expand to a 2-character parent-directory match
// ("..", ".?", "?.", or "??"). It tracks reachable lengths {0, 1, 2} of pure [.?] strings
// in a 3-bit mask; '*' can consume zero or more dots. Nested braces evaluate in linear
// time without combinatorial blowup.
func segmentCanMatchParentDir(seg string) bool {
	if seg == "" || !strings.ContainsAny(seg, ".?") {
		return false
	}
	pos := 0
	mask, bad := evalBraceDotMask(seg, &pos, 1<<0, 0, false)
	if bad || pos != len(seg) {
		return true // fail closed on unbalanced or deeply nested braces carrying '.' or '?'
	}
	return mask&(1<<2) != 0
}

func evalBraceDotMask(s string, pos *int, mask uint8, depth int, inBrace bool) (uint8, bool) {
	if depth > 16 {
		return 0, true
	}
	cur := mask
	for *pos < len(s) {
		ch := s[*pos]
		if inBrace && (ch == ',' || ch == '}') {
			return cur, false
		}
		if ch == '}' {
			return 0, true
		}
		if ch == '{' {
			*pos++
			var combined uint8
			for {
				branch, bad := evalBraceDotMask(s, pos, cur, depth+1, true)
				if bad {
					return 0, true
				}
				combined |= branch
				if *pos >= len(s) {
					return 0, true
				}
				if s[*pos] == ',' {
					*pos++
					continue
				}
				if s[*pos] == '}' {
					*pos++
					break
				}
				return 0, true
			}
			cur = combined
			continue
		}
		*pos++
		if ch == '*' {
			cur = (cur | cur<<1 | cur<<2) & 0b111
		} else if ch == '.' || ch == '?' {
			cur = (cur << 1) & 0b111
		} else {
			cur = 0
		}
	}
	if inBrace {
		return 0, true
	}
	return cur, false
}

// scanCharClass locates the closing ']' for the character class starting at norm[openIdx] == '['.
// It honors POSIX leading '^'/'!' negation, a literal ']' immediately after '[' / '[^' / '[!',
// and nested POSIX classes like [:punct:].
func scanCharClass(norm string, openIdx int) (closeIdx int, malformed bool) {
	j := openIdx + 1
	if j < len(norm) && (norm[j] == '^' || norm[j] == '!') {
		j++
	}
	if j < len(norm) && norm[j] == ']' {
		j++
	}
	for j < len(norm) {
		if norm[j] == '[' && j+1 < len(norm) && norm[j+1] == ':' {
			end := strings.Index(norm[j+2:], ":]")
			if end < 0 {
				return -1, true
			}
			j += 2 + end + 2
			continue
		}
		if norm[j] == ']' {
			return j, false
		}
		j++
	}
	return -1, false
}

// charClassBodyCanMatch reports whether the members of a glob character class body (excluding
// negation handling) can match target ('.' or '/') via a literal byte, an ASCII range lo-hi,
// or a POSIX named class [:name:].
func charClassBodyCanMatch(body string, target byte) bool {
	if strings.HasPrefix(body, "^") || strings.HasPrefix(body, "!") {
		body = body[1:]
	}
	for k := 0; k < len(body); {
		if body[k] == '[' && k+1 < len(body) && body[k+1] == ':' {
			end := strings.Index(body[k+2:], ":]")
			if end < 0 {
				return true
			}
			name := body[k+2 : k+2+end]
			switch name {
			case "alnum", "alpha", "blank", "cntrl", "digit", "lower", "space", "upper", "word", "xdigit":
			default:
				return true
			}
			k += 2 + end + 2
			continue
		}
		lo := body[k]
		if k+2 < len(body) && body[k+1] == '-' && !(body[k+2] == '[' && k+3 < len(body) && body[k+3] == ':') {
			hi := body[k+2]
			if lo <= target && target <= hi {
				return true
			}
			k += 3
			continue
		}
		if lo == target {
			return true
		}
		k++
	}
	return false
}

// OriginalAndResolved includes a missing path's physical form too: EvalSymlinks resolves its
// deepest existing parent and the missing suffix is then restored. This does not read the
// path's contents.
func OriginalAndResolved(path string) []string {
	path = filepath.Clean(path)
	paths := []string{path}
	current, suffix := path, []string{}
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			if resolved != path {
				paths = append(paths, resolved)
			}
			return paths
		}
		parent := filepath.Dir(current)
		if parent == current {
			return paths
		}
		suffix = append(suffix, filepath.Base(current))
		current = parent
	}
}

// ReadDenyRule renders a Claude Code Read deny rule for a path, adding "/**" for directories.
func ReadDenyRule(path string, directory bool) string {
	if path == "" {
		return ""
	}
	path = filepath.ToSlash(filepath.Clean(path))
	if path[0] != '/' {
		path = "/" + path // a Windows drive path
	}
	if directory {
		path += "/**"
	}
	return "Read(/" + path + ")"
}
