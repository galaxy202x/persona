//go:build darwin || linux

package ossandbox

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

var rapidOssDangerTokens = []string{
	"plain",
	"space here",
	`"double quote"`,
	`'single quote'`,
	`back\slash`,
	"semi;colon",
	"paren(1)",
	"dollar$HOME",
	"tick`cmd`",
	"hash#tag",
	"amp&and",
	"pipe|x",
	"bracket[0]",
	"star*x",
	"quest?x",
	"unicode-\u53ef\u5199",
}

func rapidOssCanonicalTempDir(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temporary directory: %v", err)
	}
	return base
}

func rapidOssMkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
}

func rapidOssSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

func rapidOssRequireBranchHits(t *testing.T, hits map[string]int, names []string) {
	t.Helper()
	var missing []string
	for _, name := range names {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("rapid generator branches never executed: %v (all hits: %v)", missing, hits)
	}
}

func rapidOssExpectedSpellings(root string) []string {
	trimmed := strings.TrimRight(root, string(filepath.Separator))
	if trimmed == "" {
		return []string{root}
	}
	if base := filepath.Base(trimmed); base == "." || base == ".." {
		return []string{root}
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil || real == root || real == filepath.VolumeName(real)+string(filepath.Separator) || strings.ContainsAny(real, "\x00\r\n") {
		return []string{root}
	}
	if info, err := os.Lstat(trimmed); err != nil || info.Mode()&os.ModeSymlink != 0 {
		return []string{root}
	}
	return []string{root, real}
}

func rapidOssDecodeSeatbeltLiteral(literal string) (string, bool) {
	if len(literal) < 2 || literal[0] != '"' || literal[len(literal)-1] != '"' {
		return "", false
	}
	inner := literal[1 : len(literal)-1]
	var b strings.Builder
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if c == '\\' {
			if i+1 >= len(inner) {
				return "", false
			}
			next := inner[i+1]
			if next != '"' && next != '\\' {
				return "", false
			}
			b.WriteByte(next)
			i++
			continue
		}
		if c == '"' {
			return "", false
		}
		b.WriteByte(c)
	}
	return b.String(), true
}

func rapidOssParseProfile(profile string) ([]string, bool) {
	const header = "(version 1)\n(allow default)\n(deny file-write*)\n" +
		"(allow file-write-data (literal \"/dev/null\" \"/dev/tty\" \"/dev/ptmx\"))\n" +
		"(allow file-write-data (require-all (regex #\"^/dev/ttys[0-9]+$\") (extension \"com.apple.sandbox.pty\")))\n"
	if !strings.HasPrefix(profile, header) {
		return nil, false
	}
	body := profile[len(header):]
	if body == "" {
		return []string{}, true
	}
	if !strings.HasSuffix(body, "\n") {
		return nil, false
	}
	const rulePrefix = "(allow file-write* (subpath "
	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	rules := make([]string, 0, len(lines))
	for _, line := range lines {
		if !strings.HasPrefix(line, rulePrefix) || !strings.HasSuffix(line, "))") {
			return nil, false
		}
		decoded, ok := rapidOssDecodeSeatbeltLiteral(line[len(rulePrefix) : len(line)-2])
		if !ok {
			return nil, false
		}
		rules = append(rules, decoded)
	}
	return rules, true
}

func rapidOssExtractPrefixRoots(prefix []string) ([]string, error) {
	switch runtime.GOOS {
	case "darwin":
		if len(prefix) != 3 || prefix[0] != "/usr/bin/sandbox-exec" || prefix[1] != "-p" {
			return nil, fmt.Errorf("unexpected darwin prefix: %q", prefix)
		}
		rules, ok := rapidOssParseProfile(prefix[2])
		if !ok {
			return nil, fmt.Errorf("malformed profile: %q", prefix[2])
		}
		return rules, nil
	default:
		if len(prefix) != 4 || prefix[1] != Command || prefix[3] != "--" || !filepath.IsAbs(prefix[0]) {
			return nil, fmt.Errorf("unexpected linux prefix: %q", prefix)
		}
		var roots []string
		if err := json.Unmarshal([]byte(prefix[2]), &roots); err != nil {
			return nil, fmt.Errorf("invalid linux roots JSON: %w", err)
		}
		return roots, nil
	}
}

// TestRapidSeatbeltStringEscaping generates quotes, backslashes, newlines, Unicode and invalid
// UTF-8 bytes and verifies Seatbelt literals escape only quote and backslash, preserve every
// other rune (invalid bytes as U+FFFD) and are deterministic.
func TestRapidSeatbeltStringEscaping(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{"empty", ""},
		{"plain", "/a/b/c"},
		{"space", "/a b/c"},
		{"quote", `/a"b`},
		{"backslash", `/a\b`},
		{"quote-and-backslash", `/a\"b`},
		{"paren", "/a)b(c"},
		{"semicolon", "/a;b;c"},
		{"hash", "/a#b"},
		{"dollar", "/a$HOME"},
		{"backtick", "/a`cmd`"},
		{"newline", "/a\nb"},
		{"carriage", "/a\rb"},
		{"tab", "/a\tb"},
		{"nul", "/a\x00b"},
		{"unicode", "/\u4e2d\u6587/\u53ef\u5199"},
		{"emoji", "/emoji-\U0001F600-\u2764\uFE0F-\U0001F468\u200D\U0001F4BB"},
		{"invalid-single", "/tmp\xff"},
		{"invalid-multi", "/tmp\xff\xfe\xfd"},
		{"invalid-pair", "/tmp\xff\xff"},
		{"literal-u", `/tmp/\u0041`},
	}
	hits := map[string]int{}
	required := []string{"all-cases", "random-string", "random-bytes"}
	rapid.Check(t, func(t *rapid.T) {
		hits["all-cases"]++
		for _, tc := range cases {
			out := seatbeltString(tc.in)
			if again := seatbeltString(tc.in); out != again {
				t.Fatalf("%s: seatbeltString not deterministic: %q vs %q", tc.name, out, again)
			}
			if len(out) < 2 || out[0] != '"' || out[len(out)-1] != '"' {
				t.Fatalf("%s: output is not one quoted literal: %q", tc.name, out)
			}
			var want strings.Builder
			for _, r := range tc.in {
				want.WriteRune(r)
			}
			decoded, ok := rapidOssDecodeSeatbeltLiteral(out)
			if !ok {
				t.Fatalf("%s: literal has invalid escapes or unescaped quote: %q", tc.name, out)
			}
			if decoded != want.String() {
				t.Fatalf("%s: literal %q decoded to %q, want %q", tc.name, out, decoded, want.String())
			}
			// Ignore the surrounding quotes while checking every escape sequence.
			inner := out[1 : len(out)-1]
			for i := 0; i < len(inner); i++ {
				if inner[i] != '\\' {
					continue
				}
				if i+1 >= len(inner) || (inner[i+1] != '"' && inner[i+1] != '\\') {
					t.Fatalf("%s: unsupported escape in %q", tc.name, out)
				}
				i++
			}
		}

		random := rapid.String().Draw(t, "random_string")
		hits["random-string"]++
		out := seatbeltString(random)
		if again := seatbeltString(random); out != again {
			t.Fatalf("random seatbeltString not deterministic: %q vs %q", out, again)
		}
		var wantRandom strings.Builder
		for _, r := range random {
			wantRandom.WriteRune(r)
		}
		if decoded, ok := rapidOssDecodeSeatbeltLiteral(out); !ok || decoded != wantRandom.String() {
			t.Fatalf("random literal %q decoded (%q, %v), want %q", out, decoded, ok, wantRandom.String())
		}

		n := rapid.IntRange(0, 8).Draw(t, "byte_count")
		raw := make([]byte, n)
		for i := range raw {
			raw[i] = byte(rapid.IntRange(0, 255).Draw(t, "byte"))
		}
		randomBytes := string(raw)
		hits["random-bytes"]++
		outBytes := seatbeltString(randomBytes)
		var wantBytes strings.Builder
		for _, r := range randomBytes {
			wantBytes.WriteRune(r)
		}
		if decoded, ok := rapidOssDecodeSeatbeltLiteral(outBytes); !ok || decoded != wantBytes.String() {
			t.Fatalf("random bytes literal %q decoded (%q, %v), want %q", outBytes, decoded, ok, wantBytes.String())
		}
	})
	rapidOssRequireBranchHits(t, hits, required)
}

// TestRapidSeatbeltProfileSpellingsAndDeterminism verifies profile structure, exact quoting of
// every dangerous token, deterministic dedup, ancestor-link spelling and that self-links,
// missing roots and trailing dot segments never widen a root.
func TestRapidSeatbeltProfileSpellingsAndDeterminism(t *testing.T) {
	base := rapidOssCanonicalTempDir(t)
	tokenDirs := map[string]string{}
	for i, token := range rapidOssDangerTokens {
		dir := filepath.Join(base, fmt.Sprintf("dir-%02d-%s", i, token))
		rapidOssMkdir(t, dir)
		tokenDirs[token] = dir
	}
	plainDir := tokenDirs["plain"]
	missingDir := filepath.Join(base, "missing-root")
	realParent := filepath.Join(base, "real-parent")
	child := filepath.Join(realParent, "child")
	rapidOssMkdir(t, realParent)
	rapidOssMkdir(t, child)
	ancestorLink := filepath.Join(base, "ancestor-link")
	rapidOssSymlink(t, realParent, ancestorLink)
	ancestorRoot := filepath.Join(ancestorLink, "child")
	selfTarget := filepath.Join(base, "self-target")
	rapidOssMkdir(t, selfTarget)
	selfLink := filepath.Join(base, "self-link")
	rapidOssSymlink(t, selfTarget, selfLink)
	dotdotBase := selfTarget + string(filepath.Separator) + ".."
	dotSegment := plainDir + string(filepath.Separator) + "."
	trailingSep := plainDir + string(filepath.Separator)

	hits := map[string]int{}
	required := []string{
		"token-load", "kind:ancestor-link", "kind:self-link", "kind:missing", "kind:dotdot-base",
		"kind:dot-segment", "kind:trailing-sep", "kind:plain", "combo", "balanced",
	}
	for _, token := range rapidOssDangerTokens {
		required = append(required, "token:"+token)
	}

	checkOne := func(t *rapid.T, label, root string) []string {
		profile := seatbeltProfile([]string{root})
		if again := seatbeltProfile([]string{root}); profile != again {
			t.Fatalf("%s: profile not deterministic:\n%s\nvs\n%s", label, profile, again)
		}
		if bal := balancedParens(profile); bal != 0 {
			t.Fatalf("%s: unbalanced profile parens: %d\n%s", label, bal, profile)
		}
		hits["balanced"]++
		rules, ok := rapidOssParseProfile(profile)
		if !ok {
			t.Fatalf("%s: malformed profile:\n%s", label, profile)
		}
		want := rapidOssExpectedSpellings(root)
		if !slices.Equal(rules, want) {
			t.Fatalf("%s: rules = %q, want %q (root %q)", label, rules, want, root)
		}
		for _, rule := range rules {
			if rule == "/" {
				t.Fatalf("%s: emitted volume root for %q:\n%s", label, root, profile)
			}
			if rule == root {
				continue
			}
			rootReal, err1 := filepath.EvalSymlinks(root)
			ruleReal, err2 := filepath.EvalSymlinks(rule)
			if err1 != nil || err2 != nil || rootReal != ruleReal {
				t.Fatalf("%s: emitted spelling %q does not resolve to the same directory as root %q", label, rule, root)
			}
		}
		return rules
	}

	rapid.Check(t, func(t *rapid.T) {
		hits["token-load"]++
		for _, token := range rapidOssDangerTokens {
			hits["token:"+token]++
			rules := checkOne(t, "token-"+token, tokenDirs[token])
			if !slices.Equal(rules, []string{tokenDirs[token]}) {
				t.Fatalf("token %q rules = %q", token, rules)
			}
		}
		hits["kind:plain"]++
		checkOne(t, "plain", plainDir)

		hits["kind:ancestor-link"]++
		ancestorRules := checkOne(t, "ancestor-link", ancestorRoot)
		if !slices.Equal(ancestorRules, []string{ancestorRoot, child}) {
			t.Fatalf("ancestor-link rules = %q, want [%q %q]", ancestorRules, ancestorRoot, child)
		}

		hits["kind:self-link"]++
		selfRules := checkOne(t, "self-link", selfLink)
		if len(selfRules) != 1 || selfRules[0] != selfLink || slices.Contains(selfRules, selfTarget) {
			t.Fatalf("self-link widened to target %q: rules=%q", selfTarget, selfRules)
		}

		hits["kind:missing"]++
		if rules := checkOne(t, "missing", missingDir); !slices.Equal(rules, []string{missingDir}) {
			t.Fatalf("missing rules = %q", rules)
		}
		hits["kind:dotdot-base"]++
		dotdotRules := checkOne(t, "dotdot-base", dotdotBase)
		if !slices.Equal(dotdotRules, []string{dotdotBase}) || slices.Contains(dotdotRules, base) || slices.Contains(dotdotRules, "/") {
			t.Fatalf("dotdot-base rules = %q, base=%q", dotdotRules, base)
		}
		hits["kind:dot-segment"]++
		if rules := checkOne(t, "dot-segment", dotSegment); !slices.Equal(rules, []string{dotSegment}) {
			t.Fatalf("dot-segment rules = %q", rules)
		}
		hits["kind:trailing-sep"]++
		checkOne(t, "trailing-sep", trailingSep)

		// A random combination with aliases and duplicates deduplicates identical spellings in order.
		pool := []string{plainDir, ancestorRoot, plainDir, selfLink, missingDir, dotdotBase, dotSegment, trailingSep}
		count := rapid.IntRange(1, 6).Draw(t, "root_count")
		roots := make([]string, 0, count)
		for i := 0; i < count; i++ {
			roots = append(roots, rapid.SampledFrom(pool).Draw(t, "root_pick"))
		}
		var wantRules []string
		seen := map[string]bool{}
		for _, root := range roots {
			for _, spelling := range rapidOssExpectedSpellings(root) {
				if seen[spelling] {
					continue
				}
				seen[spelling] = true
				wantRules = append(wantRules, spelling)
			}
		}
		profile := seatbeltProfile(roots)
		if again := seatbeltProfile(roots); profile != again {
			t.Fatalf("combo profile not deterministic for roots %q", roots)
		}
		if bal := balancedParens(profile); bal != 0 {
			t.Fatalf("combo profile unbalanced: %d\n%s", bal, profile)
		}
		rules, ok := rapidOssParseProfile(profile)
		if !ok {
			t.Fatalf("combo profile malformed for roots %q:\n%s", roots, profile)
		}
		if !slices.Equal(rules, wantRules) {
			t.Fatalf("combo roots %q: rules = %q, want %q", roots, rules, wantRules)
		}
		if slices.Contains(rules, "/") || slices.Contains(rules, selfTarget) {
			t.Fatalf("combo rules widened: %q", rules)
		}
		hits["combo"]++
	})
	rapidOssRequireBranchHits(t, hits, required)
}

// TestRapidPrefixValidationDeterminismAndPlatformShape checks Prefix root validation, root
// fidelity, deterministic emission, the absence of filesystem mutation and platform-specific
// argument shape on real temporary directories named with metacharacters.
func TestRapidPrefixValidationDeterminismAndPlatformShape(t *testing.T) {
	base := rapidOssCanonicalTempDir(t)
	tokenDirs := map[string]string{}
	for i, token := range rapidOssDangerTokens {
		dir := filepath.Join(base, fmt.Sprintf("prefix-%02d-%s", i, token))
		rapidOssMkdir(t, dir)
		tokenDirs[token] = dir
	}
	realParent := filepath.Join(base, "real-parent")
	child := filepath.Join(realParent, "child")
	rapidOssMkdir(t, realParent)
	rapidOssMkdir(t, child)
	ancestorLink := filepath.Join(base, "ancestor-link")
	rapidOssSymlink(t, realParent, ancestorLink)
	ancestorRoot := filepath.Join(ancestorLink, "child")

	hits := map[string]int{}
	required := []string{
		"invalid:empty-roots", "invalid:relative", "invalid:volume-root", "invalid:nul",
		"invalid:cr", "invalid:lf", "valid:single", "valid:multi", "valid:alias",
		"valid:duplicate", "deterministic", "no-mutation", "platform:" + runtime.GOOS,
	}
	if runtime.GOOS == "darwin" {
		required = append(required, "bin:empty", "bin:relative")
	} else {
		required = append(required, "bin:empty-error", "bin:relative-error")
	}
	iter := 0
	rapid.Check(t, func(t *rapid.T) {
		iter++
		token := rapidOssDangerTokens[iter%len(rapidOssDangerTokens)]
		token2 := rapid.SampledFrom(rapidOssDangerTokens).Draw(t, "second_token")
		rootA := tokenDirs[token]
		rootB := tokenDirs[token2]

		snapshot := func() []string {
			entries, err := os.ReadDir(base)
			if err != nil {
				t.Fatalf("read base: %v", err)
			}
			names := make([]string, 0, len(entries))
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			slices.Sort(names)
			return names
		}
		before := snapshot()

		checkCase := func(label string, roots []string) {
			prefix, err := Prefix("/bin/true", roots)
			if err != nil {
				t.Fatalf("%s: Prefix(%q): %v", label, roots, err)
			}
			prefix2, err := Prefix("/bin/true", roots)
			if err != nil {
				t.Fatalf("%s: second Prefix: %v", label, err)
			}
			if !slices.Equal(prefix, prefix2) {
				t.Fatalf("%s: non-deterministic prefix: %q vs %q", label, prefix, prefix2)
			}
			hits["deterministic"]++
			parsed, err := rapidOssExtractPrefixRoots(prefix)
			if err != nil {
				t.Fatalf("%s: %v", label, err)
			}
			if runtime.GOOS == "darwin" {
				var want []string
				seen := map[string]bool{}
				for _, root := range roots {
					for _, spelling := range rapidOssExpectedSpellings(root) {
						if !seen[spelling] {
							seen[spelling] = true
							want = append(want, spelling)
						}
					}
				}
				if !slices.Equal(parsed, want) {
					t.Fatalf("%s: darwin profile roots = %q, want %q", label, parsed, want)
				}
				if !strings.HasPrefix(prefix[2], "(version 1)\n") || balancedParens(prefix[2]) != 0 {
					t.Fatalf("%s: malformed profile %q", label, prefix[2])
				}
			} else if !slices.Equal(parsed, roots) {
				t.Fatalf("%s: linux JSON roots = %q, want %q", label, parsed, roots)
			}
		}

		hits["valid:single"]++
		checkCase("single", []string{rootA})
		hits["valid:multi"]++
		checkCase("multi", []string{rootA, rootB})
		hits["valid:alias"]++
		checkCase("alias", []string{ancestorRoot})
		hits["valid:duplicate"]++
		checkCase("duplicate", []string{rootA, rootA})

		invalid := []struct {
			name  string
			roots []string
		}{
			{"empty-roots", nil},
			{"relative", []string{"relative/" + token}},
			{"volume-root", []string{"/"}},
			{"nul", []string{rootA + "\x00x"}},
			{"cr", []string{rootA + "\rx"}},
			{"lf", []string{rootA + "\nx"}},
		}
		for _, tc := range invalid {
			hits["invalid:"+tc.name]++
			if prefix, err := Prefix("/bin/true", tc.roots); err == nil {
				t.Fatalf("%s: expected error for roots %q, got %q", tc.name, tc.roots, prefix)
			}
		}
		if after := snapshot(); !slices.Equal(before, after) {
			t.Fatalf("Prefix mutated base directory entries: %v -> %v", before, after)
		}
		hits["no-mutation"]++

		switch runtime.GOOS {
		case "darwin":
			hits["platform:darwin"]++
			pEmpty, err := Prefix("", []string{rootA})
			if err != nil {
				t.Fatalf("darwin empty bin: %v", err)
			}
			pRelative, err := Prefix("relative/bin", []string{rootA})
			if err != nil {
				t.Fatalf("darwin relative bin: %v", err)
			}
			pAbs, err := Prefix("/bin/true", []string{rootA})
			if err != nil {
				t.Fatalf("darwin abs bin: %v", err)
			}
			if !slices.Equal(pEmpty, pAbs) || !slices.Equal(pRelative, pAbs) {
				t.Fatalf("darwin bin changed prefix: empty=%q relative=%q abs=%q", pEmpty, pRelative, pAbs)
			}
			hits["bin:empty"]++
			hits["bin:relative"]++
		default:
			hits["platform:linux"]++
			p, err := Prefix("/bin/true", []string{rootA})
			if err != nil {
				t.Fatalf("linux prefix: %v", err)
			}
			if len(p) != 4 || p[0] != "/bin/true" || p[1] != Command || p[3] != "--" {
				t.Fatalf("linux prefix shape = %q", p)
			}
			if prefix, err := Prefix("", []string{rootA}); err == nil {
				t.Fatalf("linux empty bin accepted: %q", prefix)
			}
			if prefix, err := Prefix("relative/bin", []string{rootA}); err == nil {
				t.Fatalf("linux relative bin accepted: %q", prefix)
			}
			hits["bin:empty-error"]++
			hits["bin:relative-error"]++
		}
	})
	rapidOssRequireBranchHits(t, hits, required)
}

// TestRapidRunValidationAndSupportedOverride checks that Run rejects malformed arguments before
// process replacement and that nested Supported overrides restore in LIFO order and are idempotent.
func TestRapidRunValidationAndSupportedOverride(t *testing.T) {
	hits := map[string]int{}
	required := []string{
		"run:too-few-0", "run:too-few-1", "run:too-few-2", "run:wrong-separator",
		"run:invalid-json", "run:empty-roots", "run:null-roots", "run:nonstring-roots",
		"run:object-roots", "override-true", "override-false", "pop", "depth-zero",
		"depth-positive", "supported-false-real",
	}
	realSupported := supportedOS()
	if Supported() != realSupported {
		t.Fatalf("Supported() = %v before overrides, want %v", Supported(), realSupported)
	}
	rapid.Check(t, func(t *rapid.T) {
		runCases := []struct {
			name string
			args []string
		}{
			{"too-few-0", nil},
			{"too-few-1", []string{"[]"}},
			{"too-few-2", []string{"[]", "--"}},
			{"wrong-separator", []string{"[]", "x", "/bin/true"}},
			{"invalid-json", []string{"{", "--", "/bin/true"}},
			{"empty-roots", []string{"[]", "--", "/bin/true"}},
			{"null-roots", []string{"null", "--", "/bin/true"}},
			{"nonstring-roots", []string{"[1,2]", "--", "/bin/true"}},
			{"object-roots", []string{`{"a":1}`, "--", "/bin/true"}},
		}
		for _, tc := range runCases {
			hits["run:"+tc.name]++
			if err := Run(tc.args); err == nil {
				t.Fatalf("%s: Run(%q) unexpectedly succeeded", tc.name, tc.args)
			}
		}

		depth := rapid.IntRange(0, 4).Draw(t, "depth")
		var stack []func()
		var wants []bool
		defer func() {
			for i := len(stack) - 1; i >= 0; i-- {
				stack[i]()
			}
		}()
		for i := 0; i < depth; i++ {
			val := rapid.Bool().Draw(t, fmt.Sprintf("override_%d", i))
			restore := SetSupportedForTest(func() bool { return val })
			stack = append(stack, restore)
			wants = append(wants, val)
			if Supported() != val {
				t.Fatalf("overridden Supported() = %v, want %v (depth %d level %d)", Supported(), val, depth, i)
			}
			if supported(false) != realSupported {
				t.Fatalf("supported(false) = %v, want real %v", supported(false), realSupported)
			}
			hits["supported-false-real"]++
			if val {
				hits["override-true"]++
			} else {
				hits["override-false"]++
			}
		}
		for i := len(stack) - 1; i >= 0; i-- {
			restore := stack[i]
			restore()
			restore() // idempotent repeated restore
			want := realSupported
			if i-1 >= 0 {
				want = wants[i-1]
			}
			if Supported() != want {
				t.Fatalf("after pop %d Supported() = %v, want %v", i, Supported(), want)
			}
			hits["pop"]++
		}
		stack = nil
		if depth == 0 {
			hits["depth-zero"]++
		} else {
			hits["depth-positive"]++
		}
	})
	rapidOssRequireBranchHits(t, hits, required)
	if Supported() != realSupported {
		t.Fatalf("Supported() = %v after test, want %v", Supported(), realSupported)
	}
	hits["final-restore"]++
	rapidOssRequireBranchHits(t, hits, required)
}
