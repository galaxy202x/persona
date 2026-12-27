package shellread

import (
	"strings"
	"unicode"
)

func isGoDocIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !unicode.IsLetter(r) && r != '_' {
				return false
			}
			continue
		}
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			return false
		}
	}
	return true
}

func isGoDocSymbol(s string) bool {
	if s == "" {
		return false
	}
	first, rest, hasDot := strings.Cut(s, ".")
	if !isGoDocIdent(first) {
		return false
	}
	if !hasDot {
		return true
	}
	return isGoDocIdent(rest)
}

func hasUnsafeGoDocChars(s string) bool {
	return s == "" || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~") ||
		strings.Contains(s, "..") || strings.ContainsRune(s, '\\') || strings.ContainsRune(s, '\x00')
}

func stripGoDocSymbolSuffix(parts []string) string {
	// Try stripping a 2-part symbol (.Type.Method) then a 1-part symbol (.Sym),
	// keeping at least the first segment as the package name.
	for strip := 2; strip >= 1; strip-- {
		k := len(parts) - strip
		if k >= 1 && isGoDocSymbol(strings.Join(parts[k:], ".")) {
			return strings.Join(parts[:k], ".")
		}
	}
	return strings.Join(parts, ".")
}

// SplitGoDocArgs separates the package path portion from symbol/method syntax in
// `go doc` positional arguments (`[package|[package.]symbol[.methodOrField]]` or
// `<package> <symbol[.methodOrField]>`). When exists is non-nil, it is probed to
// detect local directories or symlinks under cwd (including names containing dots)
// that `go doc` resolves directly as packages.
//
// Returns pkgPath (empty when querying a symbol in the current package), isLocal
// (true when pkgPath is dot-relative, contains a hidden segment, or exists locally),
// and ok (false when the arguments are malformed or carry unsafe path syntax).
func SplitGoDocArgs(pos []string, exists func(string) bool) (pkgPath string, isLocal bool, ok bool) {
	switch len(pos) {
	case 0:
		return "", false, true
	case 2:
		pkg, sym := pos[0], pos[1]
		if hasUnsafeGoDocChars(pkg) || !isGoDocSymbol(sym) {
			return "", false, false
		}
		if pkg == "." {
			return ".", true, true
		}
		if strings.HasPrefix(pkg, ".") && !strings.HasPrefix(pkg, "./") {
			return "", false, false
		}
		local := strings.HasPrefix(pkg, "./") || strings.Contains(pkg, "/.") || (exists != nil && exists(pkg))
		return pkg, local, true
	case 1:
		arg := pos[0]
		if hasUnsafeGoDocChars(arg) {
			return "", false, false
		}
		if arg == "." {
			return ".", true, true
		}
		if !strings.ContainsRune(arg, '/') {
			if strings.HasPrefix(arg, ".") {
				// Leading-dot single-segment forms (.Key, .T.Env) always query
				// symbols in the current package; `go doc` never opens ./.name from them.
				return "", false, isGoDocSymbol(arg[1:])
			}
			if exists != nil && exists(arg) {
				return "./" + arg, true, true
			}
			if !strings.ContainsRune(arg, '.') {
				return arg, false, true
			}
			parts := strings.Split(arg, ".")
			if exists != nil {
				for k := len(parts) - 1; k >= 1; k-- {
					if len(parts)-k > 2 {
						break
					}
					if isGoDocSymbol(strings.Join(parts[k:], ".")) {
						cand := strings.Join(parts[:k], ".")
						if exists(cand) {
							return "./" + cand, true, true
						}
					}
				}
			}
			return stripGoDocSymbolSuffix(parts), false, true
		}
		if strings.HasPrefix(arg, ".") && !strings.HasPrefix(arg, "./") {
			return "", false, false
		}
		lastSlash := strings.LastIndexByte(arg, '/')
		dir, tail := arg[:lastSlash], arg[lastSlash+1:]
		if tail == "" {
			local := dir == "." || strings.HasPrefix(dir, "./") || strings.Contains(dir, "/.") || (exists != nil && exists(dir))
			return dir, local, true
		}
		if strings.HasPrefix(tail, ".") {
			parts := strings.Split(tail[1:], ".")
			if exists != nil {
				if exists(arg) {
					return arg, true, true
				}
				for k := len(parts) - 1; k >= 1; k-- {
					if len(parts)-k > 2 {
						break
					}
					if isGoDocSymbol(strings.Join(parts[k:], ".")) {
						cand := dir + "/." + strings.Join(parts[:k], ".")
						if exists(cand) {
							return cand, true, true
						}
					}
				}
			}
			return dir + "/." + stripGoDocSymbolSuffix(parts), true, true
		}
		if !strings.ContainsRune(tail, '.') {
			local := strings.HasPrefix(arg, "./") || strings.Contains(arg, "/.") || (exists != nil && exists(arg))
			return arg, local, true
		}
		parts := strings.Split(tail, ".")
		if exists != nil {
			if exists(arg) {
				return arg, true, true
			}
			for k := len(parts) - 1; k >= 1; k-- {
				if len(parts)-k > 2 {
					break
				}
				if isGoDocSymbol(strings.Join(parts[k:], ".")) {
					cand := dir + "/" + strings.Join(parts[:k], ".")
					if exists(cand) {
						return cand, true, true
					}
				}
			}
		}
		pkg := dir + "/" + stripGoDocSymbolSuffix(parts)
		local := strings.HasPrefix(pkg, "./") || strings.Contains(pkg, "/.") || (exists != nil && exists(pkg))
		return pkg, local, true
	default:
		return "", false, false
	}
}
