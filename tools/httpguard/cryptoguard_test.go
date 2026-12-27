package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// cryptoGuardFindRepoRoot walks up from the test working directory (the
// tools/httpguard package directory) until it finds the repository root. It
// uses os.Getwd rather than runtime.Caller so the test stays green under
// -trimpath.
func cryptoGuardFindRepoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "extensions")); err == nil {
			if _, err := os.Stat(filepath.Join(dir, "tools", "httpguard")); err == nil {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate repository root from %q", wd)
		}
		dir = parent
	}
}

func TestCryptoGuardBaselineConstants(t *testing.T) {
	if CryptoGuardBaselineFilename != "weak_crypto_baseline.json" {
		t.Fatalf("filename = %q", CryptoGuardBaselineFilename)
	}
	if want := "tools/httpguard/weak_crypto_baseline.json"; CryptoGuardBaselinePath != want {
		t.Fatalf("path = %q, want %q", CryptoGuardBaselinePath, want)
	}
}

// TestExtensionsNoNewWeakCrypto scans the real extensions/ tree and enforces
// the shrink-only baseline. Set UPDATE_CRYPTOGUARD_BASELINE=1 to regenerate it;
// new files and raised counts are refused against the base ref when available.
func TestExtensionsNoNewWeakCrypto(t *testing.T) {
	repoRoot := cryptoGuardFindRepoRoot(t)
	findings, checked, err := ScanCryptoGuardExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ScanCryptoGuardExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	baselinePath := filepath.Join(repoRoot, CryptoGuardBaselinePath)
	var baseline Baseline
	if os.Getenv(cryptoGuardUpdateEnv) == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: cryptoGuardBaselineDescription, Files: actual}
		if prev, ok := cryptoGuardLoadBaselineAtBase(t, repoRoot); ok {
			for file, got := range actual {
				if got > prev.Files[file] {
					t.Fatalf("refusing to raise baseline for %s (%d -> %d)", file, prev.Files[file], got)
				}
			}
			baseline.Description = prev.Description
		}
		raw, err := json.MarshalIndent(baseline, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(baselinePath, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(filepath.Join("..", "..", CryptoGuardBaselinePath))
		if err != nil {
			// Fall back to the absolute repository path when the test binary
			// is launched from another working directory.
			baseline, err = LoadBaseline(baselinePath)
			if err != nil {
				t.Fatalf("LoadBaseline: %v", err)
			}
		}
	}

	t.Logf("checked %d non-test Go files under extensions/: %d weak-crypto finding(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	if prev, ok := cryptoGuardLoadBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}
	for _, problem := range EvaluateCryptoGuardBaseline(findings, baseline.Files) {
		t.Error(problem)
	}
}

func cryptoGuardLoadBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	baseRef := strings.TrimSpace(os.Getenv("CI_BASE_SHA"))
	if baseRef == "" {
		return Baseline{}, false
	}
	cmd := exec.Command("git", "-C", repoRoot, "show", baseRef+":"+CryptoGuardBaselinePath)
	out, err := cmd.Output()
	if err != nil {
		// The baseline did not exist at baseRef (the PR introducing the ratchet).
		return Baseline{}, false
	}
	var b Baseline
	if err := json.Unmarshal(out, &b); err != nil {
		t.Fatalf("parse base baseline at %s: %v", baseRef, err)
	}
	if b.Files == nil {
		b.Files = map[string]int{}
	}
	return b, true
}

func cryptoGuardScan(t *testing.T, src string) []Finding {
	t.Helper()
	findings, err := ScanCryptoGuardFile("extensions/example/x.go", []byte(src))
	if err != nil {
		t.Fatalf("scan failed: %v\nsrc:\n%s", err, src)
	}
	return findings
}

func cryptoGuardKindCounts(findings []Finding) map[FindingKind]int {
	counts := map[FindingKind]int{}
	for _, f := range findings {
		counts[f.Kind]++
	}
	return counts
}

func TestCryptoGuardBrokenCipher(t *testing.T) {
	cases := []struct {
		name      string
		src       string
		wantCount int
	}{
		{
			name: "des import and call",
			src: `package p
import "crypto/des"
func f() {
	_, _ = des.NewCipher([]byte("01234567"))
}
`,
			wantCount: 2, // import + call
		},
		{
			name: "rc4 import and call",
			src: `package p
import "crypto/rc4"
func f() {
	_, _ = rc4.NewCipher([]byte("secret"))
}
`,
			wantCount: 2,
		},
		{
			name: "blank import is flagged",
			src: `package p
import _ "crypto/des"
`,
			wantCount: 1,
		},
		{
			name: "aliased import resolves",
			src: `package p
import d "crypto/rc4"
func f() {
	_, _ = d.NewCipher([]byte("secret"))
}
`,
			wantCount: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := cryptoGuardScan(t, tc.src)
			if len(findings) != tc.wantCount {
				t.Fatalf("want %d findings, got %d: %+v", tc.wantCount, len(findings), findings)
			}
			for _, f := range findings {
				if f.Kind != CryptoGuardKindBrokenCipher {
					t.Fatalf("want broken cipher, got %s: %+v", f.Kind, f)
				}
			}
		})
	}
}

func TestCryptoGuardWeakHash(t *testing.T) {
	cases := []struct {
		name      string
		src       string
		wantCount int
	}{
		{
			name: "md5 sum",
			src: `package p
import "crypto/md5"
func f(b []byte) { _ = md5.Sum(b) }
`,
			wantCount: 1,
		},
		{
			name: "sha1 new called",
			src: `package p
import "crypto/sha1"
func f() { h := sha1.New(); _ = h }
`,
			wantCount: 1,
		},
		{
			name: "sha1 constructor passed as value for hmac",
			src: `package p
import "crypto/sha1"
func f(key []byte) { _ = sha1.New }
`,
			wantCount: 1,
		},
		{
			name: "aliased sha1",
			src: `package p
import crand "crypto/sha1"
func f(b []byte) { _ = crand.Sum(b) }
`,
			wantCount: 1,
		},
		{
			name: "dot imported md5",
			src: `package p
import . "crypto/md5"
func f(b []byte) { _ = Sum(b) }
`,
			wantCount: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := cryptoGuardScan(t, tc.src)
			if len(findings) != tc.wantCount {
				t.Fatalf("want %d findings, got %d: %+v", tc.wantCount, len(findings), findings)
			}
			for _, f := range findings {
				if f.Kind != CryptoGuardKindWeakHash {
					t.Fatalf("want weak hash, got %s: %+v", f.Kind, f)
				}
			}
		})
	}
}

func TestCryptoGuardInsecureRandPositive(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string // detail substring
	}{
		{
			name: "security function name",
			src: `package p
import "math/rand"
func newSessionToken() int { return rand.Intn(1000000) }
`,
			want: "function newSessionToken",
		},
		{
			name: "token LHS",
			src: `package p
import "math/rand"
func gen() int { token := rand.Intn(9); return token }
`,
			want: "assigned value token",
		},
		{
			name: "session field LHS",
			src: `package p
import "math/rand"
type Resp struct{ SessionID int }
func (r *Resp) set() { r.SessionID = rand.Intn(9) }
`,
			want: "SessionID",
		},
		{
			name: "api key field literal",
			src: `package p
import "math/rand"
type Config struct{ APIToken int }
func f() { _ = Config{APIToken: rand.Intn(9)} }
`,
			want: "APIToken",
		},
		{
			name: "nonce read buffer",
			src: `package p
import "math/rand"
func f() {
	nonce := make([]byte, 16)
	rand.Read(nonce[:])
}
`,
			want: "read buffer nonce",
		},
		{
			name: "v2 aliased secret",
			src: `package p
import mrand "math/rand/v2"
func f() int { secret := mrand.Int64(); return int(secret) }
`,
			want: "assigned value secret",
		},
		{
			name: "rand.New derived instance method",
			src: `package p
import "math/rand"
func f() uint64 {
	r := rand.New(rand.NewSource(1))
	token := r.Uint64()
	return token
}
`,
			want: "assigned value token",
		},
		{
			name: "inline derived receiver",
			src: `package p
import "math/rand"
func f() uint64 {
	token := rand.New(rand.NewSource(1)).Uint64()
	return token
}
`,
			want: "assigned value token",
		},
		{
			name: "typed rand.Rand parameter",
			src: `package p
import "math/rand"
func f(rng *rand.Rand) uint64 { token := rng.Uint64(); return token }
`,
			want: "assigned value token",
		},
		{
			name: "csrf function name",
			src: `package p
import "math/rand/v2"
func issueCsrfToken() int { return rand.IntN(9) }
`,
			want: "function issueCsrfToken",
		},
		{
			name: "signing function name",
			src: `package p
import "math/rand/v2"
func newSignature() int { return rand.IntN(9) }
`,
			want: "function newSignature",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := cryptoGuardScan(t, tc.src)
			if len(findings) != 1 {
				t.Fatalf("want exactly 1 finding, got %d: %+v", len(findings), findings)
			}
			if findings[0].Kind != CryptoGuardKindInsecureRand {
				t.Fatalf("want insecure rand, got %s: %+v", findings[0].Kind, findings[0])
			}
			if !strings.Contains(findings[0].Detail, tc.want) {
				t.Fatalf("detail %q does not contain %q", findings[0].Detail, tc.want)
			}
		})
	}
}

func TestCryptoGuardSafeRandUsesZeroFindings(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "jitter and backoff",
			src: `package p
import "math/rand"
func jitter() int { return rand.Intn(5) }
func backoffDelay() int64 { wait := rand.Int63n(3); return wait }
`,
		},
		{
			name: "shuffle",
			src: `package p
import "math/rand"
func shuffleSlice(x []int) { rand.Shuffle(len(x), func(i, j int) { x[i], x[j] = x[j], x[i] }) }
`,
		},
		{
			name: "sample and mahjong and animation",
			src: `package p
import "math/rand"
func sampleItem() int { return rand.Intn(10) }
func mahjongDraw() float64 { return rand.Float64() }
func renderAnim() float64 { return rand.Float64() }
`,
		},
		{
			name: "temp file name",
			src: `package p
import (
	"math/rand"
	"strconv"
)
func tempName() string { return strconv.FormatUint(rand.Uint64(), 36) }
`,
		},
		{
			name: "generic read buffer",
			src: `package p
import "math/rand"
func f() { b := make([]byte, 8); rand.Read(b[:]) }
`,
		},
		{
			name: "make buffer length token word ignored",
			src: `package p
import "math/rand"
func f(tokenLen int) { rand.Read(make([]byte, tokenLen)) }
`,
		},
		{
			name: "index variable name ignored",
			src: `package p
import "math/rand"
func f() {
	buf := make([]byte, 8)
	nonceIndex := 0
	buf[nonceIndex] = byte(rand.Intn(256))
}
`,
		},
		{
			name: "pacer field rng",
			src: `package p
import "math/rand"
type Pacer struct{ rng *rand.Rand }
func (p *Pacer) draw() float64 { return p.rng.Float64() }
`,
		},
		{
			name: "crypto/rand is not math/rand",
			src: `package p
import crand "crypto/rand"
func f() {
	token := make([]byte, 16)
	_, _ = crand.Read(token)
}
`,
		},
		{
			name: "author does not match auth root",
			src: `package p
import "math/rand"
func authorizeUser() int { return rand.Intn(3) }
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := cryptoGuardScan(t, tc.src)
			if len(findings) != 0 {
				t.Fatalf("want no findings, got %+v", findings)
			}
		})
	}
}

func TestCryptoGuardLexicalShadowing(t *testing.T) {
	t.Run("parameters shadow package", func(t *testing.T) {
		src := `package p
import (
	"crypto/md5"
	"math/rand"
)
func f(md5 interface{ Sum() []byte }, rand interface{ Intn(int) int }) {
	_ = md5.Sum
	_ = rand.Intn(1)
}
`
		findings := cryptoGuardScan(t, src)
		if len(findings) != 0 {
			t.Fatalf("shadowed identifiers must not resolve to packages: %+v", findings)
		}
	})

	t.Run("local declaration shadows package", func(t *testing.T) {
		src := `package p
import "math/rand"
func f() {
	rand := struct{}{}
	_ = rand.Intn(1)
}
`
		findings := cryptoGuardScan(t, src)
		if len(findings) != 0 {
			t.Fatalf("local rand must shadow package: %+v", findings)
		}
	})

	t.Run("if-init scope does not leak", func(t *testing.T) {
		src := `package p
import "math/rand"
func f() {
	if rand := struct{}{}; true {
		_ = rand.Intn(1)
	}
	token := rand.Intn(1)
	_ = token
}
`
		findings := cryptoGuardScan(t, src)
		if len(findings) != 1 {
			t.Fatalf("want only outer token finding, got %+v", findings)
		}
		if findings[0].Kind != CryptoGuardKindInsecureRand || !strings.Contains(findings[0].Detail, "token") {
			t.Fatalf("unexpected finding: %+v", findings[0])
		}
	})

	t.Run("closure binding does not leak to outer or sibling", func(t *testing.T) {
		src := `package p
import "math/rand"
func outer() {
	hidden := func() {
		rand := struct{}{}
		_ = rand.Intn(1)
	}
	token := rand.Intn(1)
	_ = hidden
	_ = token
}
`
		findings := cryptoGuardScan(t, src)
		if len(findings) != 1 {
			t.Fatalf("closure-local shadow must not affect outer scope: %+v", findings)
		}
	})

	t.Run("sibling closures are independent", func(t *testing.T) {
		src := `package p
import "math/rand"
func outer() {
	first := func() {
		rand := struct{}{}
		_ = rand.Intn(1)
	}
	second := func() {
		token := rand.Intn(1)
		_ = token
	}
	_ = first
	_ = second
}
`
		findings := cryptoGuardScan(t, src)
		if len(findings) != 1 {
			t.Fatalf("want one finding from second closure, got %+v", findings)
		}
		if !strings.Contains(findings[0].Detail, "token") {
			t.Fatalf("unexpected finding: %+v", findings[0])
		}
	})

	t.Run("package qualifier shadowed by receiver name", func(t *testing.T) {
		src := `package p
import "crypto/md5"
type md5 struct{}
func (m md5) Sum() {}
func f() {
	m := md5{}
	_ = m.Sum()
}
`
		// The type name "md5" is package-level and the import is also named md5;
		// the selector here is on a local value, never on the package.
		findings := cryptoGuardScan(t, src)
		for _, f := range findings {
			if f.Kind == CryptoGuardKindWeakHash {
				t.Fatalf("local type/value must not be treated as crypto/md5: %+v", f)
			}
		}
	})
}

func TestCryptoGuardWordBoundaryMatching(t *testing.T) {
	sensitive := []string{
		"token", "secretKey", "xSessionID", "csrf_token", "password", "passwd",
		"apiKey", "bearerToken", "salt", "otpCode", "challenge", "verifyNonce",
		"authToken", "credential", "signature", "signingKey", "tokens", "apikeys",
	}
	for _, name := range sensitive {
		if !cryptoGuardNameSensitive(name) {
			t.Errorf("expected %q to be sensitive", name)
		}
	}
	benign := []string{
		"jitter", "backoff", "delay", "sleep", "shuffle", "sample", "mahjong",
		"anim", "render", "authorize", "author", "draw", "wait", "name", "rand",
		"rng", "seed", "pace",
	}
	for _, name := range benign {
		if cryptoGuardNameSensitive(name) {
			t.Errorf("expected %q to be benign", name)
		}
	}
}

func TestCryptoGuardBaselineEvaluation(t *testing.T) {
	findings := []Finding{
		{File: "extensions/a.go", Line: 1, Kind: CryptoGuardKindWeakHash, Detail: "x"},
	}
	if problems := EvaluateCryptoGuardBaseline(findings, map[string]int{"extensions/a.go": 0}); len(problems) != 1 {
		t.Fatalf("over baseline must fail: %v", problems)
	}
	if problems := EvaluateCryptoGuardBaseline(findings, map[string]int{"extensions/a.go": 2}); len(problems) != 1 {
		t.Fatalf("below baseline must force tightening: %v", problems)
	}
	if problems := EvaluateCryptoGuardBaseline(findings, map[string]int{"extensions/a.go": 1}); len(problems) != 0 {
		t.Fatalf("equal baseline must pass: %v", problems)
	}
}

func TestCryptoGuardRealBaselineIsWellFormed(t *testing.T) {
	repoRoot := cryptoGuardFindRepoRoot(t)
	raw, err := os.ReadFile(filepath.Join(repoRoot, CryptoGuardBaselinePath))
	if err != nil {
		t.Skipf("baseline not generated yet: %v", err)
	}
	var baseline Baseline
	if err := json.Unmarshal(raw, &baseline); err != nil {
		t.Fatalf("parse baseline: %v", err)
	}
	if baseline.Description == "" {
		t.Fatal("baseline description is empty")
	}
	if len(baseline.Files) == 0 {
		t.Fatal("baseline has no entries")
	}
	for file, count := range baseline.Files {
		if !strings.HasPrefix(file, "extensions/") {
			t.Fatalf("baseline entry outside extensions/: %q", file)
		}
		if count <= 0 {
			t.Fatalf("baseline count for %s must be positive", file)
		}
	}

	// The checked-in baseline must equal the current scan (the gate enforces
	// this too); this keeps the file honest when run directly.
	findings, _, err := ScanCryptoGuardExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if problems := EvaluateCryptoGuardBaseline(findings, baseline.Files); len(problems) != 0 {
		t.Fatalf("checked-in baseline is stale:\n%s", strings.Join(problems, "\n"))
	}
}

// TestCryptoGuardReviewRegressions pins the five P2 fixes from review round 1.
func TestCryptoGuardReviewRegressions(t *testing.T) {
	t.Run("multi-assignment uses positional context", func(t *testing.T) {
		src := `package p
import "math/rand"
func f() {
	a, token := rand.Intn(1), rand.Intn(2)
	_ = a
	_ = token
}
`
		findings := cryptoGuardScan(t, src)
		if len(findings) != 1 {
			t.Fatalf("only the token-bound RHS must be flagged, got %+v", findings)
		}
		if findings[0].Kind != CryptoGuardKindInsecureRand ||
			!strings.Contains(findings[0].Detail, "token") {
			t.Fatalf("unexpected finding: %+v", findings[0])
		}
	})

	t.Run("nested call in assignment LHS is scanned", func(t *testing.T) {
		src := `package p
import "math/rand"
func newToken() {
	m := map[int]int{}
	m[rand.Intn(3)] = 1
}
`
		findings := cryptoGuardScan(t, src)
		if len(findings) != 1 {
			t.Fatalf("LHS index call must be scanned, got %+v", findings)
		}
	})

	t.Run("nested call in composite key is scanned", func(t *testing.T) {
		src := `package p
import "math/rand"
func newToken() {
	_ = map[int]int{rand.Intn(3): 1}
}
`
		findings := cryptoGuardScan(t, src)
		if len(findings) != 1 {
			t.Fatalf("composite-literal key call must be scanned, got %+v", findings)
		}
	})

	t.Run("range expression is scanned before range vars shadow", func(t *testing.T) {
		src := `package p
import "math/rand"
func newToken() {
	for rand := range rand.Intn(3) {
		_ = rand
	}
}
`
		findings := cryptoGuardScan(t, src)
		if len(findings) != 1 {
			t.Fatalf("s.X must resolve to the package before the range var is declared, got %+v", findings)
		}
	})

	t.Run("range assignment clears rand derivation", func(t *testing.T) {
		src := `package p
import "math/rand"
func f() {
	r := rand.New(rand.NewSource(1))
	for r = range []int{1} {
		_ = r
	}
	token := r.Uint64()
	_ = token
}
`
		if findings := cryptoGuardScan(t, src); len(findings) != 0 {
			t.Fatalf("range assignment must clear stale derivation, got %+v", findings)
		}
	})

	t.Run("inner shadow stops rand derivation lookup", func(t *testing.T) {
		src := `package p
import "math/rand"
func f() {
	r := rand.New(rand.NewSource(1))
	{
		r := struct{}{}
		token := r.Uint64()
		_ = token
	}
}
`
		if findings := cryptoGuardScan(t, src); len(findings) != 0 {
			t.Fatalf("inner non-Rand shadow must hide outer derivation, got %+v", findings)
		}
	})

	t.Run("non-new reassignment clears derivation", func(t *testing.T) {
		src := `package p
import "math/rand"
func f() {
	r := rand.New(rand.NewSource(1))
	r = nil
	token := r.Uint64()
	_ = token
}
`
		if findings := cryptoGuardScan(t, src); len(findings) != 0 {
			t.Fatalf("reassignment to a non-Rand value must clear derivation, got %+v", findings)
		}
	})

	t.Run("alias propagates derivation", func(t *testing.T) {
		src := `package p
import "math/rand"
func f() {
	r := rand.New(rand.NewSource(1))
	alias := r
	token := alias.Uint64()
	_ = token
}
`
		findings := cryptoGuardScan(t, src)
		if len(findings) != 1 {
			t.Fatalf("alias of a rand.New-derived variable must stay derived, got %+v", findings)
		}
		if findings[0].Kind != CryptoGuardKindInsecureRand ||
			!strings.Contains(findings[0].Detail, "token") {
			t.Fatalf("unexpected alias finding: %+v", findings[0])
		}
	})

	t.Run("swap snapshots RHS derivation before updating LHS", func(t *testing.T) {
		src := `package p
import "math/rand"
func f() {
	r1 := rand.New(rand.NewSource(1))
	r2 := 0
	r1, r2 = r2, r1
	token := r2.Uint64()
	_ = token
}
`
		// Snapshot semantics: after the swap r2 holds the old r1 derivation, so
		// its method call is flagged. Updating r1 first must not clear r2.
		findings := cryptoGuardScan(t, src)
		if len(findings) != 1 {
			t.Fatalf("swapped derived variable should retain provenance, got %+v", findings)
		}
	})

	t.Run("typed parameter alias propagates derivation", func(t *testing.T) {
		src := `package p
import "math/rand"
func f(rng *rand.Rand) {
	r := rand.New(rand.NewSource(1))
	r = rng
	token := r.Uint64()
	_ = token
}
`
		// rng is itself a typed *rand.Rand parameter, so the alias still derives;
		// use a plain non-Rand value in the dedicated clear case above. This
		// case guards that an identifier alias of a derived parameter propagates.
		findings := cryptoGuardScan(t, src)
		if len(findings) != 1 {
			t.Fatalf("alias of a typed rand.Rand parameter should derive, got %+v", findings)
		}
	})

	t.Run("unnamed closure inherits enclosing function name", func(t *testing.T) {
		src := `package p
import "math/rand"
func newSessionToken() {
	go func() {
		_ = rand.Intn(3)
	}()
}
`
		findings := cryptoGuardScan(t, src)
		if len(findings) != 1 || !strings.Contains(findings[0].Detail, "newSessionToken") {
			t.Fatalf("closure should inherit the enclosing function context, got %+v", findings)
		}
	})

	t.Run("dot-import hash passed as bare value is flagged", func(t *testing.T) {
		src := `package p
import . "crypto/sha1"
func f(key []byte) {
	_ = hmac.New(New, key)
}
`
		findings := cryptoGuardScan(t, src)
		if len(findings) != 1 || findings[0].Kind != CryptoGuardKindWeakHash {
			t.Fatalf("bare dot-imported constructor value must be flagged once, got %+v", findings)
		}
	})

	t.Run("dot-import hash called directly is flagged once", func(t *testing.T) {
		src := `package p
import . "crypto/md5"
func f(b []byte) { _ = Sum(b) }
`
		findings := cryptoGuardScan(t, src)
		if len(findings) != 1 {
			t.Fatalf("direct dot call must produce exactly one finding, got %+v", findings)
		}
	})

	t.Run("v2 receiver method names covered", func(t *testing.T) {
		src := `package p
import "math/rand/v2"
func f() uint64 {
	r := rand.New(rand.NewPCG(1, 2))
	token := r.UintN(9)
	return token
}
`
		findings := cryptoGuardScan(t, src)
		if len(findings) != 1 || !strings.Contains(findings[0].Detail, "UintN") {
			t.Fatalf("UintN derived method should be flagged, got %+v", findings)
		}
	})
}
