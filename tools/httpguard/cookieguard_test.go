package httpguard

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// cookieGuardBaselineDescription is the text written when regenerating the
// baseline with UPDATE_COOKIEGUARD_BASELINE=1.
const cookieGuardBaselineDescription = "Shrink-only baseline of insecure cookie attributes in extensions/ non-test Go code: http.SetCookie cookies missing HttpOnly for credential/session names or explicitly setting HttpOnly:false, missing or default SameSite (and SameSite=None without Secure), and direct Set-Cookie response headers for session/auth cookies missing HttpOnly or SameSite. Pure UI preference/readable-theme cookies and JavaScript-readable CSRF double-submit cookies are exempt from the HttpOnly rule; deletion cookies (MaxAge<0, expired) are ignored. Entries here are retained for avoided directories or open-PR collisions. Counts may stay the same or decrease, never increase; files not listed allow 0."

func cookieGuardFindRepoRoot(t *testing.T) string {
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

func cookieGuardBaselineAbsPath(root string) string {
	return filepath.Join(root, filepath.FromSlash(cookieGuardBaselineRelPath))
}

// cookieGuardLoadBaselineAtBase reads the baseline at a base commit. BASE_SHA is
// honored first (the ratchet reference), then CI_BASE_SHA / BASE_REF, then the
// local upstream/main and origin/main refs. A missing file means the introducing
// PR.
func cookieGuardLoadBaselineAtBase(t *testing.T, repoRoot string) (CookieGuardBaseline, bool) {
	t.Helper()
	var refs []string
	if sha := strings.TrimSpace(os.Getenv(cookieGuardBaseSHAEnv)); sha != "" {
		refs = append(refs, sha)
	}
	if sha := strings.TrimSpace(os.Getenv("CI_BASE_SHA")); sha != "" {
		refs = append(refs, sha)
	}
	if ref := strings.TrimSpace(os.Getenv("BASE_REF")); ref != "" {
		refs = append(refs, ref)
	}
	refs = append(refs, "upstream/main", "origin/main")
	for _, ref := range refs {
		out, err := exec.Command("git", "-C", repoRoot, "show", ref+":"+cookieGuardBaselineRelPath).Output()
		if err != nil {
			continue
		}
		var b CookieGuardBaseline
		if err := json.Unmarshal(out, &b); err != nil {
			t.Fatalf("parse base baseline at %s: %v", ref, err)
		}
		if b.Files == nil {
			b.Files = map[string]int{}
		}
		return b, true
	}
	return CookieGuardBaseline{}, false
}

// TestCookieGuardExtensionsBaseline scans the real extensions/ tree and enforces
// the shrink-only baseline. Set UPDATE_COOKIEGUARD_BASELINE=1 to regenerate it;
// regeneration never adds a key or raises an existing count.
func TestCookieGuardExtensionsBaseline(t *testing.T) {
	repoRoot := cookieGuardFindRepoRoot(t)
	findings, checked, err := CookieGuardScanExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("CookieGuardScanExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no non-test Go files under extensions/ were checked")
	}

	baselinePath := cookieGuardBaselineAbsPath(repoRoot)

	if os.Getenv(cookieGuardUpdateEnv) == "1" {
		actual := CookieGuardCountByFile(findings)
		if prev, err := CookieGuardLoadBaseline(baselinePath); err == nil {
			for file, got := range actual {
				if got > prev.Files[file] {
					t.Fatalf("refusing to raise baseline for %s (%d -> %d)", file, prev.Files[file], got)
				}
			}
		}
		if prev, ok := cookieGuardLoadBaselineAtBase(t, repoRoot); ok {
			for _, problem := range CookieGuardBaselineDelta(prev.Files, actual) {
				t.Fatalf("refusing to raise baseline vs base: %s", problem)
			}
		}
		baseline := CookieGuardBaseline{Description: cookieGuardBaselineDescription, Files: actual}
		var buf strings.Builder
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(baseline); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(baselinePath, []byte(buf.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s with %d finding(s) across %d file(s)", cookieGuardBaselineFilename, len(findings), len(actual))
		return
	}

	baseline, err := CookieGuardLoadBaseline(baselinePath)
	if err != nil {
		t.Fatalf("CookieGuardLoadBaseline: %v", err)
	}
	t.Logf("checked %d non-test Go files under extensions/: %d cookie finding(s) across %d file(s)",
		checked, len(findings), len(CookieGuardCountByFile(findings)))

	if prev, ok := cookieGuardLoadBaselineAtBase(t, repoRoot); ok {
		for _, problem := range CookieGuardBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	problems, notices := CookieGuardEvaluateBaseline(findings, baseline.Files)
	for _, notice := range notices {
		t.Log(notice)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

func cookieGuardScanSrc(t *testing.T, src string) []CookieGuardFinding {
	t.Helper()
	findings, err := CookieGuardScanFile("extensions/x/x.go", []byte(src))
	if err != nil {
		t.Fatalf("scan source: %v\nsource:\n%s", err, src)
	}
	return findings
}

func cookieGuardKindCounts(findings []CookieGuardFinding) map[CookieGuardKind]int {
	out := map[CookieGuardKind]int{}
	for _, f := range findings {
		out[f.Kind]++
	}
	return out
}

func cookieGuardAssertCounts(t *testing.T, name, src string, want map[CookieGuardKind]int) {
	t.Helper()
	findings := cookieGuardScanSrc(t, src)
	got := cookieGuardKindCounts(findings)
	if len(got) != len(want) {
		t.Fatalf("%s: got %v want %v; findings: %+v", name, got, want, findings)
	}
	for kind, n := range want {
		if got[kind] != n {
			t.Fatalf("%s: kind %q got %d want %d (all=%v)", name, kind, got[kind], n, findings)
		}
	}
}

func cookieGuardHandler(body string) string {
	return "package ext\n\nimport \"net/http\"\n\nfunc h(w http.ResponseWriter, r *http.Request) {\n" + body + "\n}\n"
}

func TestCookieGuardHttpOnlyLiteral(t *testing.T) {
	cookieGuardAssertCounts(t, "session missing both", cookieGuardHandler(`
c := &http.Cookie{Name: "session", Value: "v"}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
		CookieGuardMissingSameSite: 1,
	})

	cookieGuardAssertCounts(t, "explicit true and lax safe", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.SameSiteLaxMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "explicit false flagged", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: false, SameSite: http.SameSiteLaxMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
	})

	cookieGuardAssertCounts(t, "explicit false on arbitrary name flagged", cookieGuardHandler(`
c := &http.Cookie{Name: "track", HttpOnly: false, SameSite: http.SameSiteStrictMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
	})
}

func TestCookieGuardHttpOnlySensitiveNames(t *testing.T) {
	names := []string{
		"session", "sessionid", "session_id", "sid", "auth", "auth_token",
		"access_token", "refresh_token", "token", "jwt", "oauth", "oauth_state",
		"state", "nonce", "login", "refresh", "credential", "password", "secret",
	}
	for _, name := range names {
		src := cookieGuardHandler(`
c := &http.Cookie{Name: ` + "`" + name + "`" + `, SameSite: http.SameSiteLaxMode}
http.SetCookie(w, c)`)
		findings := cookieGuardScanSrc(t, src)
		if cookieGuardKindCounts(findings)[CookieGuardMissingHttpOnly] != 1 {
			t.Errorf("name %q: expected missing_httponly, got %+v", name, findings)
		}
	}
}

func TestCookieGuardHttpOnlyExemptions(t *testing.T) {
	// Pure UI preference / readable theme cookies are exempt from HttpOnly.
	for _, name := range []string{"theme", "ui-theme", "locale", "language", "user_pref", "sidebar_collapsed", "color_scheme"} {
		src := cookieGuardHandler(`
c := &http.Cookie{Name: ` + "`" + name + "`" + `, HttpOnly: false, SameSite: http.SameSiteLaxMode}
http.SetCookie(w, c)`)
		if findings := cookieGuardScanSrc(t, src); len(findings) != 0 {
			t.Errorf("UI name %q: expected no findings, got %+v", name, findings)
		}
	}

	// JavaScript-readable CSRF double-submit cookies are exempt from HttpOnly.
	for _, name := range []string{"csrf_token", "csrf-token", "XSRF-TOKEN", "_csrf", "xsrf"} {
		src := cookieGuardHandler(`
c := &http.Cookie{Name: ` + "`" + name + "`" + `, HttpOnly: false, SameSite: http.SameSiteLaxMode}
http.SetCookie(w, c)`)
		if findings := cookieGuardScanSrc(t, src); len(findings) != 0 {
			t.Errorf("CSRF name %q: expected no findings, got %+v", name, findings)
		}
	}

	// Exemption does not swallow the general SameSite rule.
	src := cookieGuardHandler(`
c := &http.Cookie{Name: "csrf_token", HttpOnly: false}
http.SetCookie(w, c)`)
	cookieGuardAssertCounts(t, "csrf still needs SameSite", src, map[CookieGuardKind]int{
		CookieGuardMissingSameSite: 1,
	})
}

func TestCookieGuardHttpOnlyFlowAndBranches(t *testing.T) {
	cookieGuardAssertCounts(t, "assignment true clears", cookieGuardHandler(`
c := &http.Cookie{Name: "session", SameSite: http.SameSiteLaxMode}
c.HttpOnly = true
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "assignment false flags", cookieGuardHandler(`
c := &http.Cookie{Name: "session", SameSite: http.SameSiteLaxMode}
c.HttpOnly = false
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
	})

	cookieGuardAssertCounts(t, "local const true resolves", cookieGuardHandler(`
const httpOnly = true
c := &http.Cookie{Name: "session", HttpOnly: httpOnly, SameSite: http.SameSiteLaxMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "dynamic bool not treated as safe", cookieGuardHandler(`
var on bool
c := &http.Cookie{Name: "session", SameSite: http.SameSiteLaxMode}
c.HttpOnly = on
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
	})

	// Setting HttpOnly only inside one branch does not provably protect all paths.
	cookieGuardAssertCounts(t, "one-sided branch still flags", cookieGuardHandler(`
c := &http.Cookie{Name: "session", SameSite: http.SameSiteLaxMode}
if cond {
	c.HttpOnly = true
}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
	})

	// When both if/else branches set true, all paths are covered.
	cookieGuardAssertCounts(t, "both branches true clears", cookieGuardHandler(`
c := &http.Cookie{Name: "session", SameSite: http.SameSiteLaxMode}
if cond {
	c.HttpOnly = true
} else {
	c.HttpOnly = true
}
http.SetCookie(w, c)`), map[CookieGuardKind]int{})
}

func TestCookieGuardSameSite(t *testing.T) {
	cookieGuardAssertCounts(t, "omitted on UI cookie", cookieGuardHandler(`
c := &http.Cookie{Name: "theme", HttpOnly: true}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingSameSite: 1,
	})

	cookieGuardAssertCounts(t, "default mode flagged", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.SameSiteDefaultMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingSameSite: 1,
	})

	for _, mode := range []string{"SameSiteLaxMode", "SameSiteStrictMode"} {
		cookieGuardAssertCounts(t, mode+" safe", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.`+mode+`}
http.SetCookie(w, c)`), map[CookieGuardKind]int{})
	}

	cookieGuardAssertCounts(t, "none without secure flagged", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.SameSiteNoneMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingSameSite: 1,
	})

	cookieGuardAssertCounts(t, "none with secure safe", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, Secure: true, SameSite: http.SameSiteNoneMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "none with explicit false secure flagged", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, Secure: false, SameSite: http.SameSiteNoneMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingSameSite: 1,
	})

	cookieGuardAssertCounts(t, "assignment lax clears", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true}
c.SameSite = http.SameSiteStrictMode
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "dynamic sameSite flagged", cookieGuardHandler(`
var mode http.SameSite
c := &http.Cookie{Name: "session", HttpOnly: true}
c.SameSite = mode
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingSameSite: 1,
	})

	cookieGuardAssertCounts(t, "const none plus const secure resolves", cookieGuardHandler(`
const ss = http.SameSiteNoneMode
const sec = true
c := &http.Cookie{Name: "session", HttpOnly: true, Secure: sec, SameSite: ss}
http.SetCookie(w, c)`), map[CookieGuardKind]int{})
}

func TestCookieGuardCookieConstructorsAndAliases(t *testing.T) {
	cookieGuardAssertCounts(t, "var value literal", cookieGuardHandler(`
var c http.Cookie = http.Cookie{Name: "session"}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
		CookieGuardMissingSameSite: 1,
	})

	cookieGuardAssertCounts(t, "var zero cookie then fields", cookieGuardHandler(`
var c http.Cookie
c.Name = "session"
c.HttpOnly = true
c.SameSite = http.SameSiteLaxMode
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "new cookie unnamed still enforces SameSite", cookieGuardHandler(`
http.SetCookie(w, new(http.Cookie))`), map[CookieGuardKind]int{
		CookieGuardMissingSameSite: 1,
	})

	cookieGuardAssertCounts(t, "new cookie named and protected", cookieGuardHandler(`
c := new(http.Cookie)
c.Name = "session"
c.HttpOnly = true
c.SameSite = http.SameSiteLaxMode
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "inline composite pointer", cookieGuardHandler(`
http.SetCookie(w, &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.SameSiteLaxMode})`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "alias tracks fields", cookieGuardHandler(`
c := &http.Cookie{Name: "session"}
d := c
d.HttpOnly = true
d.SameSite = http.SameSiteLaxMode
http.SetCookie(w, d)`), map[CookieGuardKind]int{})
}

func TestCookieGuardDeletionCookiesExempt(t *testing.T) {
	cookieGuardAssertCounts(t, "negative maxage literal", cookieGuardHandler(`
c := &http.Cookie{Name: "session", MaxAge: -1}
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "negative maxage assignment", cookieGuardHandler(`
c := &http.Cookie{Name: "session"}
c.MaxAge = -1
http.SetCookie(w, c)`), map[CookieGuardKind]int{})

	srcTime := `package ext

import (
	"net/http"
	"time"
)

func h(w http.ResponseWriter) {
	c := &http.Cookie{Name: "session", Expires: time.Time{}}
	http.SetCookie(w, c)
}
`
	// The zero time is ignored by net/http, so it is not a deletion.
	cookieGuardAssertCounts(t, "zero expires is not deletion", srcTime, map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
		CookieGuardMissingSameSite: 1,
	})

	pastTime := `package ext

import (
	"net/http"
	"time"
)

func h(w http.ResponseWriter) {
	c := &http.Cookie{Name: "session", Expires: time.Unix(0, 0)}
	http.SetCookie(w, c)
}
`
	cookieGuardAssertCounts(t, "nonzero past expires deletes", pastTime, map[CookieGuardKind]int{})
}

func TestCookieGuardImportAliasesAndShadowing(t *testing.T) {
	// Real net/http aliased under a custom name is still recognized.
	src := `package ext

import h "net/http"

func hh(w h.ResponseWriter) {
	c := &h.Cookie{Name: "session"}
	h.SetCookie(w, c)
}
`
	cookieGuardAssertCounts(t, "custom import alias", src, map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
		CookieGuardMissingSameSite: 1,
	})

	// Dot import is recognized.
	srcDot := `package ext

import . "net/http"

func hd(w ResponseWriter) {
	SetCookie(w, &Cookie{Name: "session"})
}
`
	cookieGuardAssertCounts(t, "dot import", srcDot, map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
		CookieGuardMissingSameSite: 1,
	})

	// A different package imported as http is not net/http.
	srcOther := `package ext

import http "example.com/notnethttp"

func f() {
	http.SetCookie(nil, &http.Cookie{Name: "session"})
}
`
	cookieGuardAssertCounts(t, "non-net/http import path", srcOther, map[CookieGuardKind]int{})

	// A local variable shadowing the http package name is not the net/http API.
	srcShadow := `package ext

import "net/http"

func g(w http.ResponseWriter) {
	http := struct{ SetCookie func(interface{}, interface{}) }{}
	http.SetCookie(w, &http.Cookie{Name: "session"})
}
`
	cookieGuardAssertCounts(t, "local shadow", srcShadow, map[CookieGuardKind]int{})
}

func TestCookieGuardHeaderWrite(t *testing.T) {
	cookieGuardAssertCounts(t, "complete static header safe", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=abc; Path=/; HttpOnly; SameSite=Lax")`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "missing flags header", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=abc; Path=/")`), map[CookieGuardKind]int{
		CookieGuardHeaderMissingFlags: 1,
	})

	cookieGuardAssertCounts(t, "missing samesite header", cookieGuardHandler(`
w.Header().Add("Set-Cookie", "session=abc; Path=/; HttpOnly")`), map[CookieGuardKind]int{
		CookieGuardHeaderMissingFlags: 1,
	})

	cookieGuardAssertCounts(t, "none without secure header", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=abc; HttpOnly; SameSite=None")`), map[CookieGuardKind]int{
		CookieGuardHeaderMissingFlags: 1,
	})

	cookieGuardAssertCounts(t, "none with secure header safe", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=abc; HttpOnly; Secure; SameSite=None")`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "concatenated header skeleton", cookieGuardHandler(`
tok := "x"
w.Header().Set("Set-Cookie", "session=" + tok + "; Path=/; HttpOnly")`), map[CookieGuardKind]int{
		CookieGuardHeaderMissingFlags: 1,
	})

	cookieGuardAssertCounts(t, "ui cookie header not in scope", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "theme=dark")`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "csrf header not in scope", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "csrf_token=abc")`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "delete header max-age zero exempt", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=; Max-Age=0; HttpOnly; SameSite=Lax")`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "delete header negative max-age exempt", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=; Max-Age=-1")`), map[CookieGuardKind]int{})

	cookieGuardAssertCounts(t, "delete header past expires exempt", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=; Expires=Thu, 01 Jan 1970 00:00:00 GMT")`), map[CookieGuardKind]int{})
}

func TestCookieGuardHeaderRequestExcluded(t *testing.T) {
	// The request Cookie header must never be treated as a response Set-Cookie.
	cookieGuardAssertCounts(t, "request Cookie header key mismatch", cookieGuardHandler(`
r.Header().Set("Cookie", "session=abc")`), map[CookieGuardKind]int{})

	// Even a Set-Cookie-looking value on a *http.Request receiver is excluded.
	cookieGuardAssertCounts(t, "typed request receiver excluded", cookieGuardHandler(`
r.Header().Set("Set-Cookie", "session=abc")`), map[CookieGuardKind]int{})
}

func TestCookieGuardHeaderCookieString(t *testing.T) {
	cookieGuardAssertCounts(t, "cookie String header mirrors state", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true}
w.Header().Set("Set-Cookie", c.String())`), map[CookieGuardKind]int{
		CookieGuardHeaderMissingFlags: 1,
	})

	cookieGuardAssertCounts(t, "cookie String complete safe", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.SameSiteLaxMode}
w.Header().Set("Set-Cookie", c.String())`), map[CookieGuardKind]int{})
}

func TestCookieGuardBaselineDelta(t *testing.T) {
	prev := map[string]int{"extensions/a.go": 2, "extensions/b.go": 1}
	next := map[string]int{"extensions/a.go": 1, "extensions/b.go": 1}
	if problems := CookieGuardBaselineDelta(prev, next); len(problems) != 0 {
		t.Fatalf("decrease/equal should pass, got %v", problems)
	}

	if problems := CookieGuardBaselineDelta(prev, map[string]int{"extensions/a.go": 3}); len(problems) != 1 {
		t.Fatalf("rise should produce one problem, got %v", problems)
	}

	if problems := CookieGuardBaselineDelta(prev, map[string]int{"extensions/new.go": 1}); len(problems) != 1 {
		t.Fatalf("new key should be refused, got %v", problems)
	}
}

func TestCookieGuardBaselineLoadBaseSHA(t *testing.T) {
	dir := t.TempDir()
	rel := cookieGuardBaselineRelPath
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	base := CookieGuardBaseline{Description: "base", Files: map[string]int{"extensions/a.go": 1}}
	raw, err := json.MarshalIndent(base, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	runGit("add", ".")
	runGit("commit", "-q", "-m", "base")
	sha := runGit("rev-parse", "HEAD")

	t.Setenv(cookieGuardBaseSHAEnv, sha)
	got, ok := cookieGuardLoadBaselineAtBase(t, dir)
	if !ok {
		t.Fatal("expected BASE_SHA baseline to be loaded")
	}
	if got.Files["extensions/a.go"] != 1 {
		t.Fatalf("unexpected baseline: %+v", got.Files)
	}

	// A commit without the file reports no baseline rather than failing.
	if err := os.Remove(abs); err != nil {
		t.Fatal(err)
	}
	runGit("add", "-A")
	runGit("commit", "-q", "-m", "remove")
	second := runGit("rev-parse", "HEAD")
	t.Setenv(cookieGuardBaseSHAEnv, second)
	if _, ok := cookieGuardLoadBaselineAtBase(t, dir); ok {
		t.Fatal("expected missing baseline at commit without file")
	}
}

// TestCookieGuardTopLevelSymbolsPrefixed guards the naming contract: every
// package-level function/method/type/var/const added by cookieguard carries the
// cookieGuard/CookieGuard prefix. The fmt.Stringer method String is exempt.
func TestCookieGuardTopLevelSymbolsPrefixed(t *testing.T) {
	root := cookieGuardFindRepoRoot(t)
	path := filepath.Join(root, "tools", "httpguard", "cookieguard.go")
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse cookieguard.go: %v", err)
	}
	prefixed := func(name string) bool {
		return strings.HasPrefix(name, "cookieGuard") || strings.HasPrefix(name, "CookieGuard")
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			// String is the fmt.Stringer interface method and must keep its name.
			if d.Recv != nil && d.Name.Name == "String" {
				continue
			}
			if !prefixed(d.Name.Name) {
				t.Errorf("function/method %q must carry the cookieGuard/CookieGuard prefix", d.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					if !prefixed(s.Name.Name) {
						t.Errorf("type %q must carry the prefix", s.Name.Name)
					}
				case *ast.ValueSpec:
					for _, name := range s.Names {
						if !prefixed(name.Name) {
							t.Errorf("value %q must carry the prefix", name.Name)
						}
					}
				}
			}
		}
	}
}

// TestCookieGuardVarNotFolded ensures mutable vars are never constant-folded,
// even when initialized to true and later assigned false.
func TestCookieGuardVarNotFolded(t *testing.T) {
	cookieGuardAssertCounts(t, "var reassigned to false is unknown", cookieGuardHandler(`
var httpOnly = true
httpOnly = false
c := &http.Cookie{Name: "session", HttpOnly: httpOnly, SameSite: http.SameSiteLaxMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
	})

	// Cyclic const references must not make evaluation loop forever.
	cyclic := `package ext

import "net/http"

func h(w http.ResponseWriter) {
	const a = b
	const b = a
	c := &http.Cookie{Name: "session", HttpOnly: a, SameSite: http.SameSiteLaxMode}
	http.SetCookie(w, c)
}
`
	cookieGuardAssertCounts(t, "cyclic const resolves as unknown", cyclic, map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
	})
}

// TestCookieGuardClosureKeepsOuterCookie verifies a cookie captured by a
// function literal is still tracked and reported inside the closure.
func TestCookieGuardClosureKeepsOuterCookie(t *testing.T) {
	safe := cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.SameSiteLaxMode}
handle := func(w http.ResponseWriter) {
	http.SetCookie(w, c)
}
_ = handle`)
	cookieGuardAssertCounts(t, "safe outer cookie in closure", safe, map[CookieGuardKind]int{})

	unsafe := cookieGuardHandler(`
c := &http.Cookie{Name: "session"}
handle := func(w http.ResponseWriter) {
	http.SetCookie(w, c)
}
_ = handle`)
	cookieGuardAssertCounts(t, "unsafe outer cookie in closure", unsafe, map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
		CookieGuardMissingSameSite: 1,
	})
}

// TestCookieGuardEqualLengthMultiAssign covers a, b := c1, c2 pairing.
func TestCookieGuardEqualLengthMultiAssign(t *testing.T) {
	safe := cookieGuardHandler(`
c1 := &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.SameSiteLaxMode}
c2 := &http.Cookie{Name: "sid", HttpOnly: true, SameSite: http.SameSiteStrictMode}
a, b := c1, c2
http.SetCookie(w, a)
http.SetCookie(w, b)`)
	cookieGuardAssertCounts(t, "paired aliases stay protected", safe, map[CookieGuardKind]int{})

	unsafe := cookieGuardHandler(`
c1 := &http.Cookie{Name: "session"}
c2 := &http.Cookie{Name: "sid"}
a, b := c1, c2
http.SetCookie(w, a)
http.SetCookie(w, b)`)
	cookieGuardAssertCounts(t, "paired aliases reported", unsafe, map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 2,
		CookieGuardMissingSameSite: 2,
	})
}

// TestCookieGuardBranchMergeFalseAndDeletion verifies explicit false survives
// merging and deletion only counts when every branch deletes the cookie.
func TestCookieGuardBranchMergeFalseAndDeletion(t *testing.T) {
	cookieGuardAssertCounts(t, "true/false branches keep explicit false", cookieGuardHandler(`
c := &http.Cookie{Name: "track", SameSite: http.SameSiteLaxMode}
if cond {
	c.HttpOnly = true
} else {
	c.HttpOnly = false
}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
	})

	bothDelete := cookieGuardHandler(`
c := &http.Cookie{Name: "session"}
if cond {
	c.MaxAge = -1
} else {
	c.MaxAge = -1
}
http.SetCookie(w, c)`)
	cookieGuardAssertCounts(t, "all branches delete via MaxAge", bothDelete, map[CookieGuardKind]int{})

	oneBranchDeletes := cookieGuardHandler(`
c := &http.Cookie{Name: "session"}
if cond {
	c.MaxAge = -1
}
http.SetCookie(w, c)`)
	cookieGuardAssertCounts(t, "one branch deletes is not deletion", oneBranchDeletes, map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
		CookieGuardMissingSameSite: 1,
	})

	expires := `package ext

import (
	"net/http"
	"time"
)

func h(w http.ResponseWriter) {
	c := &http.Cookie{Name: "session"}
	if cond {
		c.Expires = time.Unix(0, 0)
	} else {
		c.Expires = time.Unix(0, 0)
	}
	http.SetCookie(w, c)
}
`
	cookieGuardAssertCounts(t, "all branches expire", expires, map[CookieGuardKind]int{})
}

// TestCookieGuardSensitiveNameBeatsUIWord ensures a session-ish name containing
// a UI keyword is still treated as sensitive.
func TestCookieGuardSensitiveNameBeatsUIWord(t *testing.T) {
	cookieGuardAssertCounts(t, "session_pref is sensitive", cookieGuardHandler(`
c := &http.Cookie{Name: "session_pref", HttpOnly: false, SameSite: http.SameSiteLaxMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
	})
}

// TestCookieGuardWriterNamedR verifies an http.ResponseWriter parameter named r
// is still recognized as a response writer, not a request.
func TestCookieGuardWriterNamedR(t *testing.T) {
	src := `package ext

import "net/http"

func h(r http.ResponseWriter) {
	r.Header().Set("Set-Cookie", "session=abc; HttpOnly; SameSite=Lax")
}
`
	cookieGuardAssertCounts(t, "writer named r", src, map[CookieGuardKind]int{})
}

// TestCookieGuardHeaderInvalidSameSite validates empty/unknown SameSite values.
func TestCookieGuardHeaderInvalidSameSite(t *testing.T) {
	cookieGuardAssertCounts(t, "empty samesite", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=abc; HttpOnly; SameSite=")`), map[CookieGuardKind]int{
		CookieGuardHeaderMissingFlags: 1,
	})
	cookieGuardAssertCounts(t, "unknown samesite", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=abc; HttpOnly; SameSite=weird")`), map[CookieGuardKind]int{
		CookieGuardHeaderMissingFlags: 1,
	})
	cookieGuardAssertCounts(t, "valid lax samesite", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=abc; HttpOnly; SameSite=Lax")`), map[CookieGuardKind]int{})
}

// TestCookieGuardHeaderSprintfSkeleton recovers attributes from fmt.Sprintf.
func TestCookieGuardHeaderSprintfSkeleton(t *testing.T) {
	src := `package ext

import (
	"fmt"
	"net/http"
)

func h(w http.ResponseWriter) {
	token := "x"
	w.Header().Set("Set-Cookie", fmt.Sprintf("session=%s; HttpOnly", token))
}
`
	cookieGuardAssertCounts(t, "sprintf missing samesite", src, map[CookieGuardKind]int{
		CookieGuardHeaderMissingFlags: 1,
	})
}

// TestCookieGuardPointerAliasShared verifies pointer cookies share state through
// aliases, while value cookies copy like Go assignment.
func TestCookieGuardPointerAliasShared(t *testing.T) {
	// Mutating an alias propagates to the original pointer sink.
	falseViaAlias := cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.SameSiteLaxMode}
d := c
d.HttpOnly = false
http.SetCookie(w, c)`)
	cookieGuardAssertCounts(t, "alias false propagates", falseViaAlias, map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
	})

	// Making an alias safe also protects the shared pointer cookie.
	safeViaAlias := cookieGuardHandler(`
c := &http.Cookie{Name: "session"}
d := c
d.HttpOnly = true
d.SameSite = http.SameSiteLaxMode
http.SetCookie(w, c)`)
	cookieGuardAssertCounts(t, "alias safe propagates", safeViaAlias, map[CookieGuardKind]int{})

	// Aliases stay shared inside a cloned branch when the sink is in the branch.
	insideBranch := cookieGuardHandler(`
c := &http.Cookie{Name: "session"}
d := c
if cond {
	d.HttpOnly = true
	d.SameSite = http.SameSiteLaxMode
	http.SetCookie(w, c)
}`)
	cookieGuardAssertCounts(t, "branch clone keeps alias sharing", insideBranch, map[CookieGuardKind]int{})

	// A value cookie is copied, so the original is not changed by its alias.
	valueCopy := cookieGuardHandler(`
c := http.Cookie{Name: "session"}
d := c
d.HttpOnly = true
d.SameSite = http.SameSiteLaxMode
http.SetCookie(w, c)`)
	cookieGuardAssertCounts(t, "value cookie aliases copy", valueCopy, map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
		CookieGuardMissingSameSite: 1,
	})
}

// TestCookieGuardMaxAgeExpiresPrecedence separates MaxAge and Expires state and
// applies RFC 6265 precedence.
func TestCookieGuardMaxAgeExpiresPrecedence(t *testing.T) {
	expired := `package ext

import (
	"net/http"
	"time"
)

func h(w http.ResponseWriter) {
	c := &http.Cookie{Name: "session", Expires: time.Unix(0, 0), MaxAge: 3600}
	http.SetCookie(w, c)
}
`
	// Positive MaxAge wins over a past Expires, so the cookie is not a deletion.
	cookieGuardAssertCounts(t, "positive maxage overrides past expires", expired, map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
		CookieGuardMissingSameSite: 1,
	})

	reassigned := cookieGuardHandler(`
c := &http.Cookie{Name: "session"}
c.MaxAge = -1
c.MaxAge = 3600
http.SetCookie(w, c)`)
	// The final positive MaxAge means the cookie is kept, not deleted.
	cookieGuardAssertCounts(t, "maxage reassigned positive", reassigned, map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
		CookieGuardMissingSameSite: 1,
	})

	negativeThenExpires := `package ext

import (
	"net/http"
	"time"
)

func h(w http.ResponseWriter) {
	c := &http.Cookie{Name: "session", Expires: time.Unix(0, 0)}
	c.MaxAge = -1
	http.SetCookie(w, c)
}
`
	cookieGuardAssertCounts(t, "negative maxage still deletes", negativeThenExpires, map[CookieGuardKind]int{})
}

// TestCookieGuardContainerSessionNames covers framework session cookie names
// whose "session" substring has a leading letter boundary.
func TestCookieGuardContainerSessionNames(t *testing.T) {
	for _, name := range []string{"JSESSIONID", "PHPSESSID", "ASPSESSIONID", "ASP.NET_SessionId"} {
		src := cookieGuardHandler(`
c := &http.Cookie{Name: ` + "`" + name + "`" + `, SameSite: http.SameSiteLaxMode}
http.SetCookie(w, c)`)
		if findings := cookieGuardScanSrc(t, src); cookieGuardKindCounts(findings)[CookieGuardMissingHttpOnly] != 1 {
			t.Errorf("container session name %q: expected missing_httponly, got %+v", name, findings)
		}
	}
}

// TestCookieGuardHeaderMaxAgeWinsExpires checks raw header precedence.
func TestCookieGuardHeaderMaxAgeWinsExpires(t *testing.T) {
	src := cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=; Max-Age=3600; Expires=Thu, 01 Jan 1970 00:00:00 GMT")`)
	// Positive Max-Age overrides the past Expires: not a deletion, so missing
	// attributes are still reported.
	cookieGuardAssertCounts(t, "header positive maxage overrides expires", src, map[CookieGuardKind]int{
		CookieGuardHeaderMissingFlags: 1,
	})
}

// TestCookieGuardReviewScenarios encodes the exact examples from the eleven
// ma-review comments so each finding stays fixed.
func TestCookieGuardReviewScenarios(t *testing.T) {
	// #5 a UI-looking prefix must not exempt a sensitive session name.
	cookieGuardAssertCounts(t, "ui_session sensitive", cookieGuardHandler(`
c := &http.Cookie{Name: "ui_session", SameSite: http.SameSiteLaxMode}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
	})

	// #7 SameSite=Default is invalid in a raw header.
	cookieGuardAssertCounts(t, "header default samesite invalid", cookieGuardHandler(`
w.Header().Set("Set-Cookie", "session=abc; HttpOnly; SameSite=Default")`), map[CookieGuardKind]int{
		CookieGuardHeaderMissingFlags: 1,
	})

	// #8 explicit false only inside one branch on a non-sensitive name is
	// retained after the merge and reported.
	cookieGuardAssertCounts(t, "one-sided false keeps explicit false", cookieGuardHandler(`
c := &http.Cookie{Name: "track", HttpOnly: true, SameSite: http.SameSiteLaxMode}
if cond {
	c.HttpOnly = false
}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
	})

	// #9 equal-length multi-RHS assignment replaces a stale safe cookie state.
	cookieGuardAssertCounts(t, "paired new cookie overwrites safe state", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.SameSiteLaxMode}
var x int
c, x = new(http.Cookie), 1
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingSameSite: 1,
	})
	cookieGuardAssertCounts(t, "paired named literal overwrites safe state", cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.SameSiteLaxMode}
var x int
c, x = &http.Cookie{Name: "sid"}, 1
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
		CookieGuardMissingSameSite: 1,
	})

	// #11 a writer parameter named req must be scanned by type, not name.
	writerReq := `package ext

import "net/http"

func h(req http.ResponseWriter) {
	req.Header().Set("Set-Cookie", "session=abc; HttpOnly; SameSite=Lax")
}
`
	cookieGuardAssertCounts(t, "writer named req", writerReq, map[CookieGuardKind]int{})
}

// TestCookieGuardMergeMissingBranchDegrades checks that an object absent from
// any path degrades to a fully unknown cookie.
func TestCookieGuardMergeMissingBranchDegrades(t *testing.T) {
	a := &ast.Object{Kind: ast.Var, Name: "a"}
	base := map[*ast.Object]*cookieGuardCookie{
		a: {name: "session", hasName: true, httpOnly: cookieGuardTriTrue, sameSite: cookieGuardSameLax},
	}
	got := cookieGuardMergeStates(base, map[*ast.Object]*cookieGuardCookie{})
	c := got[a]
	if c == nil || c.hasName || c.httpOnly != cookieGuardTriUnknown || c.sameSite != cookieGuardSameDefault {
		t.Fatalf("expected degraded unknown cookie, got %+v", c)
	}
}

// TestCookieGuardMergeAliasRetentionAndBreak checks alias sharing is kept only
// when every path still shares one pointer, and that reassignment in one branch
// does not contaminate the other alias.
func TestCookieGuardMergeAliasRetentionAndBreak(t *testing.T) {
	a := &ast.Object{Kind: ast.Var, Name: "a"}
	b := &ast.Object{Kind: ast.Var, Name: "b"}

	safe := &cookieGuardCookie{name: "session", hasName: true, httpOnly: cookieGuardTriTrue, sameSite: cookieGuardSameLax}
	other := &cookieGuardCookie{name: "session", hasName: true}
	base := map[*ast.Object]*cookieGuardCookie{a: safe, b: safe}
	sharedBranch := map[*ast.Object]*cookieGuardCookie{a: safe, b: safe}
	kept := cookieGuardMergeStates(base, sharedBranch)
	if kept[a] != kept[b] {
		t.Fatal("aliases shared on every path must remain one merged pointer")
	}

	// a is reassigned to a different cookie in the branch; b keeps its state.
	branch := map[*ast.Object]*cookieGuardCookie{a: other, b: safe}
	for i := 0; i < 200; i++ {
		got := cookieGuardMergeStates(base, branch)
		if got[a] == got[b] {
			t.Fatalf("iteration %d: broken aliases must not share a merged pointer", i)
		}
		if got[b].httpOnly != cookieGuardTriTrue {
			t.Fatalf("iteration %d: b state must not be contaminated by a's reassignment (%+v)", i, got[b])
		}
		if got[a].httpOnly != cookieGuardTriUnknown {
			t.Fatalf("iteration %d: reassigned a should merge to unknown (%+v)", i, got[a])
		}
	}
}

// TestCookieGuardBranchFieldDoesNotSurviveElse verifies a field assigned only
// in then is not treated as safe after an else that never assigns it.
func TestCookieGuardBranchFieldDoesNotSurviveElse(t *testing.T) {
	cookieGuardAssertCounts(t, "then-only HttpOnly not safe after merge", cookieGuardHandler(`
c := &http.Cookie{Name: "session"}
if cond {
	c.HttpOnly = true
} else {
	c.SameSite = http.SameSiteLaxMode
}
http.SetCookie(w, c)`), map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
		CookieGuardMissingSameSite: 1,
	})
}

// TestCookieGuardAliasReassignmentSink separates the original and the
// reassigned alias after a branch.
func TestCookieGuardAliasReassignmentSink(t *testing.T) {
	sinkOriginal := cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.SameSiteLaxMode}
d := c
if cond {
	d = &http.Cookie{Name: "session"}
}
http.SetCookie(w, c)`)
	cookieGuardAssertCounts(t, "original pointer stays safe", sinkOriginal, map[CookieGuardKind]int{})

	sinkAlias := cookieGuardHandler(`
c := &http.Cookie{Name: "session", HttpOnly: true, SameSite: http.SameSiteLaxMode}
d := c
if cond {
	d = &http.Cookie{Name: "session"}
}
http.SetCookie(w, d)`)
	cookieGuardAssertCounts(t, "reassigned alias is unsafe", sinkAlias, map[CookieGuardKind]int{
		CookieGuardMissingHttpOnly: 1,
		CookieGuardMissingSameSite: 1,
	})

	// Repeated scans must produce identical findings regardless of map order.
	src := sinkAlias
	var first string
	for i := 0; i < 100; i++ {
		findings := cookieGuardScanSrc(t, src)
		got := cookieGuardKindCounts(findings)
		line := fmt.Sprintf("%v", got)
		if first == "" {
			first = line
		} else if line != first {
			t.Fatalf("non-deterministic findings: %s vs %s", first, line)
		}
	}
}

// TestCookieGuardTimeDateMonthConstant recognizes time.January..December in
// time.Date so a past date with a named month constant is detected.
func TestCookieGuardTimeDateMonthConstant(t *testing.T) {
	src := `package ext

import (
	"net/http"
	"time"
)

func h(w http.ResponseWriter) {
	c := &http.Cookie{Name: "session", Expires: time.Date(1970, time.January, 1, 0, 0, 0, 0, time.UTC)}
	http.SetCookie(w, c)
}
`
	cookieGuardAssertCounts(t, "time.Date with January is past deletion", src, map[CookieGuardKind]int{})
}
