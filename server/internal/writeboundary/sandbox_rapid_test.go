//go:build darwin || linux

package writeboundary

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
	"pgregory.net/rapid"
)

var rapidDangerTokens = []string{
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

func rapidDangerName(t *rapid.T, prefix string, iter int) string {
	first := rapidDangerTokens[iter%len(rapidDangerTokens)]
	second := rapid.SampledFrom(rapidDangerTokens).Draw(t, "danger_token")
	return prefix + "-" + first + "-" + second
}

func rapidPropMkdir(t *rapid.T, dir string) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
}

func rapidPropWrite(t *rapid.T, path, content string) {
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func rapidPropSymlink(t *rapid.T, target, link string) {
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

func rapidDecodeSeatbeltString(literal string) (string, bool) {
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

func rapidParseSeatbeltProfile(profile string) ([]string, bool) {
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
		decoded, ok := rapidDecodeSeatbeltString(line[len(rulePrefix) : len(line)-2])
		if !ok {
			return nil, false
		}
		rules = append(rules, decoded)
	}
	return rules, true
}

// rapidExtractSandboxPrefix parses the shared /usr/bin/env TMPDIR=... wrapper produced by
// BuildSandboxPrefix and AgyReadonlySandboxPrefix and returns its writable roots and TMPDIR.
func rapidExtractSandboxPrefix(prefix []string) (roots []string, tmpdir string, err error) {
	if len(prefix) < 4 || prefix[0] != "/usr/bin/env" {
		return nil, "", fmt.Errorf("unexpected sandbox wrapper prefix: %q", prefix)
	}
	tmpdir, ok := strings.CutPrefix(prefix[1], "TMPDIR=")
	if !ok {
		return nil, "", fmt.Errorf("sandbox wrapper missing TMPDIR argument: %q", prefix)
	}
	rest := prefix[2:]
	switch runtime.GOOS {
	case "darwin":
		if len(rest) != 3 || rest[0] != "/usr/bin/sandbox-exec" || rest[1] != "-p" {
			return nil, "", fmt.Errorf("unexpected darwin sandbox prefix: %q", prefix)
		}
		rules, ok := rapidParseSeatbeltProfile(rest[2])
		if !ok {
			return nil, "", fmt.Errorf("malformed seatbelt profile: %q", rest[2])
		}
		return rules, tmpdir, nil
	case "linux":
		if len(rest) != 4 || !filepath.IsAbs(rest[0]) || rest[1] != ossandbox.Command || rest[3] != "--" {
			return nil, "", fmt.Errorf("unexpected linux sandbox prefix: %q", prefix)
		}
		var parsed []string
		if err := json.Unmarshal([]byte(rest[2]), &parsed); err != nil {
			return nil, "", fmt.Errorf("linux sandbox roots not JSON: %w", err)
		}
		return parsed, tmpdir, nil
	default:
		return nil, "", fmt.Errorf("unsupported platform %s", runtime.GOOS)
	}
}

// TestRapidBuildSandboxPrefixRootAndQuotingFidelity feeds paths containing spaces, quotes,
// backslashes and shell/Seatbelt metacharacters through BuildSandboxPrefix and verifies root
// fidelity, deterministic emission, directory creation and error handling for unusable roots.
func TestRapidBuildSandboxPrefixRootAndQuotingFidelity(t *testing.T) {
	base := rapidCanonicalTempDir(t)
	home := filepath.Join(base, "home")
	rapidMustMkdirAll(t, home)
	bin := "/bin/true"
	hits := map[string]int{}
	var required []string
	for _, token := range rapidDangerTokens {
		required = append(required, "token:"+token)
	}
	for _, name := range []string{
		"cand:metachar-dir", "cand:nested-child", "cand:missing-dir", "cand:alias-dir",
		"cand:file-root", "cand:loop-root", "cand:volume-root", "cand:relative-root", "cand:home-relative",
		"dedupe-alias", "deterministic", "error:no-roots", "error:unusable-roots", "error:empty-string-root",
		"platform:" + runtime.GOOS,
	} {
		required = append(required, name)
	}
	iter := 0
	rapid.Check(t, func(t *rapid.T) {
		iter++
		hits["token:"+rapidDangerTokens[iter%len(rapidDangerTokens)]]++
		caseDir := filepath.Join(base, fmt.Sprintf("case-%03d", iter))
		rapidPropMkdir(t, caseDir)
		danger := rapidDangerName(t, "d", iter)
		realDir := filepath.Join(caseDir, danger)
		rapidPropMkdir(t, realDir)
		child := filepath.Join(realDir, "child-"+rapidDangerName(t, "c", iter))
		rapidPropMkdir(t, child)
		missing := filepath.Join(caseDir, "missing-"+danger)
		filePath := filepath.Join(caseDir, "file-"+danger)
		rapidPropWrite(t, filePath, "content")
		loopName := "loop-" + rapid.StringMatching(`[a-z]{1,6}`).Draw(t, "loop_name")
		loopPath := filepath.Join(caseDir, loopName)
		rapidPropSymlink(t, loopName, loopPath)
		aliasPath := filepath.Join(caseDir, "alias-"+danger)
		rapidPropSymlink(t, realDir, aliasPath)
		rapidPropMkdir(t, filepath.Join(home, "extra-"+danger))
		tmpDir := filepath.Join(caseDir, "tmp-"+danger)

		verify := func(label string, boundaryRoots []string, engineRoots []string, wantRoots []string) {
			prefix, err := BuildSandboxPrefix(bin, home, tmpDir, boundaryRoots, engineRoots)
			if err != nil {
				t.Fatalf("%s: BuildSandboxPrefix: %v", label, err)
			}
			roots, tmpOut, err := rapidExtractSandboxPrefix(prefix)
			if err != nil {
				t.Fatalf("%s: %v", label, err)
			}
			if tmpOut != tmpDir {
				t.Fatalf("%s: TMPDIR = %q, want raw %q", label, tmpOut, tmpDir)
			}
			if !slices.Equal(roots, wantRoots) {
				t.Fatalf("%s: roots = %v, want %v", label, roots, wantRoots)
			}
			for _, root := range roots {
				if !strings.HasPrefix(root, base+string(filepath.Separator)) {
					t.Fatalf("%s: root %q escaped %s", label, root, base)
				}
				info, err := os.Stat(root)
				if err != nil || !info.IsDir() {
					t.Fatalf("%s: root %q not created as directory: %v", label, root, err)
				}
			}
			prefix2, err := BuildSandboxPrefix(bin, home, tmpDir, boundaryRoots, engineRoots)
			if err != nil || !slices.Equal(prefix, prefix2) {
				t.Fatalf("%s: non-deterministic prefix: %q vs %q (err %v)", label, prefix, prefix2, err)
			}
			hits["deterministic"]++
			switch runtime.GOOS {
			case "darwin":
				if len(prefix) != 5 || prefix[2] != "/usr/bin/sandbox-exec" || prefix[3] != "-p" {
					t.Fatalf("%s: darwin prefix shape = %q", label, prefix)
				}
			case "linux":
				if len(prefix) != 6 || prefix[2] != bin || prefix[3] != ossandbox.Command || prefix[5] != "--" {
					t.Fatalf("%s: linux prefix shape = %q", label, prefix)
				}
			}
			hits["platform:"+runtime.GOOS]++
		}

		candidates := []struct {
			name  string
			input string
		}{
			{"metachar-dir", realDir},
			{"nested-child", child},
			{"missing-dir", missing},
			{"alias-dir", aliasPath},
			{"file-root", filePath},
			{"loop-root", loopPath},
			{"volume-root", "/"},
			{"relative-root", "relative/" + danger},
			{"home-relative", "~/extra-" + danger},
		}
		for _, cand := range candidates {
			hits["cand:"+cand.name]++
			want := rapidOracleCanonicalRoots(home, []string{cand.input, tmpDir})
			if len(want) == 0 {
				t.Fatalf("candidate %s produced empty canonical roots", cand.name)
			}
			verify(cand.name, []string{cand.input}, nil, want)
		}

		// Duplicate and aliased spellings must collapse to one canonical root each.
		doubleWant := rapidOracleCanonicalRoots(home, []string{realDir, aliasPath, child, tmpDir, child, missing})
		verify("dedupe-alias", []string{realDir, aliasPath, child}, []string{child, missing}, doubleWant)
		hits["dedupe-alias"]++

		// Unusable roots fail closed without creating directories.
		errorCases := []struct {
			name     string
			tempDir  string
			boundary []string
			engine   []string
		}{
			{name: "no-roots", tempDir: "", boundary: nil, engine: nil},
			{name: "unusable-roots", tempDir: "", boundary: []string{filePath, loopPath, "/", "relative/x"}, engine: nil},
			{name: "empty-string-root", tempDir: "", boundary: []string{""}, engine: nil},
		}
		for _, tc := range errorCases {
			hits["error:"+tc.name]++
			if prefix, err := BuildSandboxPrefix(bin, home, tc.tempDir, tc.boundary, tc.engine); err == nil {
				t.Fatalf("%s: expected error, got prefix %q", tc.name, prefix)
			}
		}
		if info, err := os.Stat(filePath); err != nil || info.IsDir() || info.Size() != int64(len("content")) {
			t.Fatalf("error cases mutated the regular file root: info=%v err=%v", info, err)
		}
	})
	rapidRequireBranchHits(t, hits, required)
}

// TestRapidAgyReadonlySandboxPrefixFidelity checks the Antigravity read-only prefix over all
// temp-dir input kinds, channel extra directory filtering, alias dedup, determinism, root
// creation and fail-closed behavior without touching paths outside the test temp dir.
func TestRapidAgyReadonlySandboxPrefixFidelity(t *testing.T) {
	base := rapidCanonicalTempDir(t)
	systemTmp := filepath.Join(base, "system-tmp")
	rapidMustMkdirAll(t, systemTmp)
	t.Setenv("TMPDIR", systemTmp)
	bin := "/bin/true"
	hits := map[string]int{}
	required := []string{
		"supported-true", "supported-false", "tmp:dir", "tmp:home", "tmp:random",
		"extra:valid", "extra:home", "extra:relative", "extra:blank", "extra:tilde",
		"deterministic", "random-distinct", "alias-dedupe", "error-no-state-dirs", "platform:" + runtime.GOOS,
	}
	if runtime.GOOS == "linux" {
		required = append(required, "linux-relative-bin-error")
	} else {
		required = append(required, "darwin-ignores-bin")
	}
	iter := 0
	rapid.Check(t, func(t *rapid.T) {
		iter++
		hits["platform:"+runtime.GOOS]++
		caseDir := filepath.Join(base, fmt.Sprintf("agy-%03d", iter))
		rapidPropMkdir(t, caseDir)
		danger := rapidDangerName(t, "agy", iter)
		nodeDir := filepath.Join(caseDir, "node-"+danger)
		rapidPropMkdir(t, nodeDir)
		homeDir := filepath.Join(caseDir, "home-"+danger)
		rapidPropMkdir(t, homeDir)
		agyDir1 := filepath.Join(caseDir, "agy-one-"+danger)
		rapidPropMkdir(t, agyDir1)
		agyDir2 := filepath.Join(caseDir, "agy-two-"+danger)
		aliasAgy := filepath.Join(caseDir, "alias-agy-"+danger)
		rapidPropSymlink(t, agyDir1, aliasAgy)
		validExtra := filepath.Join(caseDir, "extra-"+danger)
		extras := []string{
			validExtra,
			"~/home-extra-" + danger,
			"relative/" + danger,
			"   ",
			"~",
		}
		for _, name := range []string{"valid", "home", "relative", "blank", "tilde"} {
			hits["extra:"+name]++
		}

		// Supported=false refuses before creating any state directory.
		rapidRunWithSupported(false, func() {
			hits["supported-false"]++
			noMutate := filepath.Join(caseDir, "no-mutate-"+danger)
			prefix, err := AgyReadonlySandboxPrefix(bin, nodeDir, homeDir, []string{noMutate}, nil)
			if err == nil {
				t.Fatalf("AgyReadonlySandboxPrefix succeeded while unsupported: %q", prefix)
			}
			if _, statErr := os.Lstat(noMutate); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("unsupported prefix mutated %s: %v", noMutate, statErr)
			}
		})

		rapidRunWithSupported(true, func() {
			hits["supported-true"]++
			tmpKinds := []struct {
				name string
				dir  string
				home string
			}{
				{name: "dir", dir: nodeDir, home: homeDir},
				{name: "home", dir: "", home: homeDir},
				{name: "random", dir: "", home: ""},
			}
			for _, tk := range tmpKinds {
				hits["tmp:"+tk.name]++
				prefix, err := AgyReadonlySandboxPrefix(bin, tk.dir, tk.home, []string{agyDir1, agyDir2}, extras)
				if err != nil {
					t.Fatalf("%s: AgyReadonlySandboxPrefix: %v", tk.name, err)
				}
				roots, tmpOut, err := rapidExtractSandboxPrefix(prefix)
				if err != nil {
					t.Fatalf("%s: %v", tk.name, err)
				}
				rawTmp := tmpOut
				switch {
				case tk.dir != "":
					rawTmp = filepath.Join(tk.dir, "agy-readonly-tmp")
				case tk.home != "":
					rawTmp = filepath.Join(tk.home, ".persona", "agy-readonly-tmp")
				}
				rawRoots := []string{agyDir1, agyDir2, rawTmp}
				for _, extra := range extras {
					expanded := rapidOracleExpandHome(tk.home, strings.TrimSpace(extra))
					if expanded != "" && filepath.IsAbs(expanded) {
						rawRoots = append(rawRoots, filepath.Clean(expanded))
					}
				}
				wantCanon := rapidOracleCanonicalRoots(tk.home, rawRoots)
				if !slices.Equal(roots, wantCanon) {
					t.Fatalf("%s: roots = %v, want %v", tk.name, roots, wantCanon)
				}
				for _, root := range roots {
					if !strings.HasPrefix(root, base+string(filepath.Separator)) {
						t.Fatalf("%s: root %q escaped %s", tk.name, root, base)
					}
					info, err := os.Stat(root)
					if err != nil || !info.IsDir() {
						t.Fatalf("%s: root %q not created as directory: %v", tk.name, root, err)
					}
				}
				if tk.dir != "" || tk.home != "" {
					resolvedTmp, err := filepath.EvalSymlinks(rawTmp)
					if err != nil {
						t.Fatalf("%s: EvalSymlinks(%q): %v", tk.name, rawTmp, err)
					}
					if tmpOut != resolvedTmp {
						t.Fatalf("%s: TMPDIR = %q, want resolved %q", tk.name, tmpOut, resolvedTmp)
					}
					prefix2, err := AgyReadonlySandboxPrefix(bin, tk.dir, tk.home, []string{agyDir1, agyDir2}, extras)
					if err != nil || !slices.Equal(prefix, prefix2) {
						t.Fatalf("%s: non-deterministic prefix: %q vs %q (err %v)", tk.name, prefix, prefix2, err)
					}
					hits["deterministic"]++
					continue
				}
				// Random fallback temp dir lives under TMPDIR, exists, and differs per call.
				if !strings.HasPrefix(tmpOut, systemTmp+string(filepath.Separator)) ||
					!strings.HasPrefix(filepath.Base(tmpOut), "persona-agy-readonly-tmp-") {
					t.Fatalf("random TMPDIR = %q, want persona-agy-readonly-tmp-* under %s", tmpOut, systemTmp)
				}
				if info, err := os.Stat(tmpOut); err != nil || !info.IsDir() {
					t.Fatalf("random TMPDIR %q not created: %v", tmpOut, err)
				}
				prefix2, err := AgyReadonlySandboxPrefix(bin, tk.dir, tk.home, []string{agyDir1, agyDir2}, extras)
				if err != nil {
					t.Fatalf("random second call: %v", err)
				}
				_, tmpOut2, err := rapidExtractSandboxPrefix(prefix2)
				if err != nil {
					t.Fatalf("random second call prefix: %v", err)
				}
				if tmpOut2 == tmpOut || !strings.HasPrefix(filepath.Base(tmpOut2), "persona-agy-readonly-tmp-") {
					t.Fatalf("random fallback reused TMPDIR %q vs %q", tmpOut, tmpOut2)
				}
				hits["random-distinct"]++
			}

			// Aliased and duplicated state directories collapse to one canonical root.
			aliasPrefix, err := AgyReadonlySandboxPrefix(bin, nodeDir, homeDir, []string{agyDir1, aliasAgy, agyDir1}, []string{validExtra, validExtra})
			if err != nil {
				t.Fatalf("alias dedupe call: %v", err)
			}
			aliasRoots, _, err := rapidExtractSandboxPrefix(aliasPrefix)
			if err != nil {
				t.Fatalf("alias dedupe prefix: %v", err)
			}
			aliasWant := rapidOracleCanonicalRoots(homeDir, []string{agyDir1, aliasAgy, filepath.Join(nodeDir, "agy-readonly-tmp"), validExtra, validExtra})
			if !slices.Equal(aliasRoots, aliasWant) {
				t.Fatalf("alias roots = %v, want %v", aliasRoots, aliasWant)
			}
			hits["alias-dedupe"]++

			// A relative temp dir and relative state dirs canonicalize to nothing: fail closed.
			relativePrefix, err := AgyReadonlySandboxPrefix(bin, "relative/"+danger, "", []string{"relative/" + danger}, []string{"relative/extra"})
			if err == nil {
				t.Fatalf("relative-only roots accepted: %q", relativePrefix)
			}
			hits["error-no-state-dirs"]++

			if runtime.GOOS == "linux" {
				if prefix, err := AgyReadonlySandboxPrefix("relative/bin", nodeDir, homeDir, []string{agyDir1}, nil); err == nil {
					t.Fatalf("linux accepted relative node binary: %q", prefix)
				}
				hits["linux-relative-bin-error"]++
			} else {
				p1, err := AgyReadonlySandboxPrefix("/bin/true", nodeDir, homeDir, []string{agyDir1}, nil)
				if err != nil {
					t.Fatalf("darwin prefix with absolute bin: %v", err)
				}
				p2, err := AgyReadonlySandboxPrefix("relative/bin", nodeDir, homeDir, []string{agyDir1}, nil)
				if err != nil {
					t.Fatalf("darwin prefix with relative bin: %v", err)
				}
				if !slices.Equal(p1, p2) {
					t.Fatalf("darwin bin changed prefix: %q vs %q", p1, p2)
				}
				hits["darwin-ignores-bin"]++
			}
		})
	})
	rapidRequireBranchHits(t, hits, required)
}

// TestRapidAgyReadonlySandboxSupportedOverride checks the support probe under both override values
// and verifies its temporary probe directory is removed from the test-controlled TMPDIR.
func TestRapidAgyReadonlySandboxSupportedOverride(t *testing.T) {
	base := rapidCanonicalTempDir(t)
	probeTmp := filepath.Join(base, "probe-tmp")
	rapidMustMkdirAll(t, probeTmp)
	t.Setenv("TMPDIR", probeTmp)
	hits := map[string]int{}
	required := []string{"override-false", "override-true", "entries-stable-false", "entries-stable-true"}
	rapid.Check(t, func(t *rapid.T) {
		for _, supported := range []bool{false, true} {
			rapidRunWithSupported(supported, func() {
				before, err := os.ReadDir(probeTmp)
				if err != nil {
					t.Fatalf("read probe tmp: %v", err)
				}
				got := AgyReadonlySandboxSupported()
				if got != supported {
					t.Fatalf("AgyReadonlySandboxSupported() = %v, want %v", got, supported)
				}
				after, err := os.ReadDir(probeTmp)
				if err != nil {
					t.Fatalf("read probe tmp after: %v", err)
				}
				if len(before) != len(after) {
					t.Fatalf("probe left temp entries: %d -> %d", len(before), len(after))
				}
				if supported {
					hits["override-true"]++
					hits["entries-stable-true"]++
				} else {
					hits["override-false"]++
					hits["entries-stable-false"]++
				}
			})
		}
	})
	rapidRequireBranchHits(t, hits, required)
}
