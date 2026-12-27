package httpguard

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func originGuardFindRepoRoot(t *testing.T) string {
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

func originGuardScanSrc(t *testing.T, src string) []Finding {
	t.Helper()
	findings, err := OriginGuardScanFile("extensions/example/x.go", []byte(src), nil)
	if err != nil {
		t.Fatalf("scan failed: %v\nsrc:\n%s", err, src)
	}
	return findings
}

func originGuardRequireKindCount(t *testing.T, findings []Finding, kind OriginGuardKind, want int) {
	t.Helper()
	got := 0
	for _, f := range findings {
		if f.Kind == FindingKind(kind) {
			got++
		}
	}
	if got != want {
		var details []string
		for _, f := range findings {
			details = append(details, f.String())
		}
		t.Fatalf("kind %s: want %d finding(s), got %d:\n%s", kind, want, got, strings.Join(details, "\n"))
	}
}

func originGuardRequireNoFindings(t *testing.T, findings []Finding) {
	t.Helper()
	if len(findings) != 0 {
		var details []string
		for _, f := range findings {
			details = append(details, f.String())
		}
		t.Fatalf("want no findings, got %d:\n%s", len(findings), strings.Join(details, "\n"))
	}
}

func TestOriginGuardBaselineConstants(t *testing.T) {
	if OriginGuardBaselineFilename != "insecure_origin_baseline.json" {
		t.Fatalf("filename = %q", OriginGuardBaselineFilename)
	}
	if want := "tools/httpguard/insecure_origin_baseline.json"; OriginGuardBaselinePath != want {
		t.Fatalf("path = %q, want %q", OriginGuardBaselinePath, want)
	}
	if string(OriginGuardKindGorillaAlwaysAllow) != "originguard_gorilla_checkorigin_always_allow" {
		t.Fatalf("unexpected gorilla kind %q", OriginGuardKindGorillaAlwaysAllow)
	}
}

func TestOriginGuardGorillaCheckOrigin(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "inline always-true callback",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_ = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
}`,
			want: 1,
		},
		{
			name: "named same-package function",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func allowAll(*http.Request) bool { return true }
func h(w http.ResponseWriter, r *http.Request) {
	_ = websocket.Upgrader{CheckOrigin: allowAll}
}`,
			want: 1,
		},
		{
			name: "local variable callback",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	allow := func(*http.Request) bool { return true }
	_ = websocket.Upgrader{CheckOrigin: allow}
}`,
			want: 1,
		},
		{
			name: "package variable callback",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
var allow = func(*http.Request) bool { return true }
func h(w http.ResponseWriter, r *http.Request) {
	u := websocket.Upgrader{}
	u.CheckOrigin = allow
}`,
			want: 1,
		},
		{
			name: "assignment of inline callback",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	u := websocket.Upgrader{}
	u.CheckOrigin = func(*http.Request) bool { return true }
}`,
			want: 1,
		},
		{
			name: "aliased import",
			src: `package p
import ("net/http"; ws "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_ = ws.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
}`,
			want: 1,
		},
		{
			name: "dot import",
			src: `package p
import ("net/http"; . "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_ = Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
}`,
			want: 1,
		},
		{
			name: "real same-origin validation",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	u := websocket.Upgrader{}
	u.CheckOrigin = func(r *http.Request) bool {
		return r.Header.Get("Origin") == "https://example.com"
	}
}`,
			want: 0,
		},
		{
			name: "conditional false branch is not always allow",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func allow(r *http.Request) bool {
	if r.Header.Get("Origin") != "https://example.com" {
		return false
	}
	return true
}
func h(w http.ResponseWriter, r *http.Request) {
	_ = websocket.Upgrader{CheckOrigin: allow}
}`,
			want: 0,
		},
		{
			name: "local package shadow is not the websocket package",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	websocket := struct{ Upgrader int }{Upgrader: 1}
	_ = websocket
}`,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := originGuardScanSrc(t, tc.src)
			if tc.want == 0 {
				originGuardRequireNoFindings(t, findings)
				return
			}
			originGuardRequireKindCount(t, findings, OriginGuardKindGorillaAlwaysAllow, tc.want)
		})
	}
}

func TestOriginGuardWebSocketAcceptOptions(t *testing.T) {
	cases := []struct {
		name string
		src  string
		kind OriginGuardKind
		want int
	}{
		{
			name: "coder insecure skip verify",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
}`,
			kind: OriginGuardKindWebSocketInsecure, want: 1,
		},
		{
			name: "nhooyr insecure skip verify",
			src: `package p
import ("net/http"; "nhooyr.io/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
}`,
			kind: OriginGuardKindWebSocketInsecure, want: 1,
		},
		{
			name: "aliased coder import",
			src: `package p
import ("net/http"; ws "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = ws.Accept(w, r, &ws.AcceptOptions{InsecureSkipVerify: true})
}`,
			kind: OriginGuardKindWebSocketInsecure, want: 1,
		},
		{
			name: "literal false is allowed",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: false})
}`,
			want: 0,
		},
		{
			name: "default options keep verification",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = websocket.Accept(w, r, nil)
}`,
			want: 0,
		},
		{
			name: "wildcard origin pattern",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"*"}})
}`,
			kind: OriginGuardKindWebSocketWildcard, want: 1,
		},
		{
			name: "wildcard among allowlist",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"https://example.com", "*"}})
}`,
			kind: OriginGuardKindWebSocketWildcard, want: 1,
		},
		{
			name: "loopback patterns are allowed",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"http://localhost:*", "127.0.0.1:8080", "[::1]"}})
}`,
			want: 0,
		},
		{
			name: "explicit host pattern is allowed",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_, _ = websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"example.com"}})
}`,
			want: 0,
		},
		{
			name: "insecure verify assignment on options variable",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	opts := &websocket.AcceptOptions{}
	opts.InsecureSkipVerify = true
	_, _ = websocket.Accept(w, r, opts)
}`,
			kind: OriginGuardKindWebSocketInsecure, want: 1,
		},
		{
			name: "tls config field is not a websocket option",
			src: `package p
import "crypto/tls"
func h() {
	_ = &tls.Config{InsecureSkipVerify: true}
}`,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := originGuardScanSrc(t, tc.src)
			if tc.want == 0 {
				originGuardRequireNoFindings(t, findings)
				return
			}
			originGuardRequireKindCount(t, findings, tc.kind, tc.want)
		})
	}
}

func TestOriginGuardCORS(t *testing.T) {
	cases := []struct {
		name string
		src  string
		kind OriginGuardKind
		want int
	}{
		{
			name: "wildcard origin with credentials",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	w.Header().Set("Access-Control-Allow-Origin", "*")
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
		{
			name: "wildcard credentials through header alias",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Access-Control-Allow-Credentials", "true")
	h.Set("Access-Control-Allow-Origin", "*")
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
		{
			name: "static wildcard without credentials is allowed",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
}`,
			want: 0,
		},
		{
			name: "credentials with fixed allowlist origin is allowed",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	w.Header().Set("Access-Control-Allow-Origin", "https://example.com")
}`,
			want: 0,
		},
		{
			name: "unconditional origin reflection",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
		{
			name: "reflection through header alias",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
		{
			name: "map index slice write reflection",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header()["Access-Control-Allow-Origin"] = []string{r.Header.Get("Origin")}
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
		{
			name: "same-origin check with early return",
			src: `package p
import ("net/http"; "net/url"; "strings")
func h(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	u, _ := url.Parse(origin)
	if !strings.EqualFold(u.Host, r.Host) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
}`,
			want: 0,
		},
		{
			name: "allowlist map guard",
			src: `package p
import "net/http"
var allowed = map[string]bool{"https://example.com": true}
func h(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if !allowed[origin] {
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
}`,
			want: 0,
		},
		{
			name: "slices.Contains allowlist guard",
			src: `package p
import ("net/http"; "slices")
var allowed = []string{"https://example.com"}
func h(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if !slices.Contains(allowed, origin) {
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
}`,
			want: 0,
		},
		{
			name: "loopback prefix exemption",
			src: `package p
import ("net/http"; "strings")
func h(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if strings.HasPrefix(origin, "http://localhost:") {
		w.Header().Set("Access-Control-Allow-Origin", origin)
	}
}`,
			want: 0,
		},
		{
			name: "named validator function with early return",
			src: `package p
import "net/http"
func isAllowedOrigin(r *http.Request) bool { return true }
func h(w http.ResponseWriter, r *http.Request) {
	if !isAllowedOrigin(r) {
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
}`,
			want: 0,
		},
		{
			name: "named validator on origin variable",
			src: `package p
import "net/http"
func originAllowed(origin string) bool { return true }
func h(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if originAllowed(origin) {
		w.Header().Set("Access-Control-Allow-Origin", origin)
	}
}`,
			want: 0,
		},
		{
			name: "validation only in one branch does not cover post-if reflection",
			src: `package p
import "net/http"
var allowed = map[string]bool{}
func h(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if allowed[origin] {
		_ = origin
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
		{
			name: "header name resolved from constant case-insensitive",
			src: `package p
import "net/http"
const allowOriginHeader = "ACCESS-CONTROL-ALLOW-ORIGIN"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	w.Header().Set(allowOriginHeader, "*")
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
		{
			name: "reflection inside handler function literal",
			src: `package p
import "net/http"
func h() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
	})
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := originGuardScanSrc(t, tc.src)
			if tc.want == 0 {
				originGuardRequireNoFindings(t, findings)
				return
			}
			originGuardRequireKindCount(t, findings, tc.kind, tc.want)
		})
	}
}

// TestExtensionsNoUnsafeOrigin scans the real extensions/ tree and enforces the
// shrink-only baseline. Set UPDATE_ORIGINGUARD_BASELINE=1 to regenerate it; a rise
// or a newly listed file against CI_BASE_SHA is refused.
func TestExtensionsNoUnsafeOrigin(t *testing.T) {
	repoRoot := originGuardFindRepoRoot(t)
	findings, checked, err := OriginGuardScanExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("OriginGuardScanExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no non-test Go files under extensions/ were checked")
	}

	baselinePath := filepath.Join(repoRoot, OriginGuardBaselinePath)
	var baseline Baseline
	if os.Getenv(originGuardUpdateEnv) == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: originGuardBaselineDescription, Files: actual}
		if prev, ok := originGuardLoadBaselineAtBase(repoRoot, os.Getenv("CI_BASE_SHA")); ok {
			for file, got := range actual {
				if got > prev.Files[file] {
					t.Fatalf("refusing to raise baseline for %s (%d -> %d)", file, prev.Files[file], got)
				}
				if _, existed := prev.Files[file]; !existed {
					t.Fatalf("refusing to add a new baseline file %s", file)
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
		baseline, err = LoadBaseline(filepath.Join("..", "..", OriginGuardBaselinePath))
		if err != nil {
			baseline, err = LoadBaseline(baselinePath)
			if err != nil {
				t.Fatalf("LoadBaseline: %v", err)
			}
		}
	}

	t.Logf("checked %d non-test Go files under extensions/: %d unsafe origin finding(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	if prev, ok := originGuardLoadBaselineAtBase(repoRoot, os.Getenv("CI_BASE_SHA")); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}
	for _, problem := range OriginGuardEvaluateBaseline(findings, baseline.Files) {
		t.Error(problem)
	}
}

// TestOriginGuardReviewRegressions pins the edge cases found in review:
// boolean polarity, strict validator recognition, flow isolation and type
// tracking.
func TestOriginGuardReviewRegressions(t *testing.T) {
	cases := []struct {
		name string
		src  string
		kind OriginGuardKind
		want int
	}{
		{
			name: "OR branch with unrelated flag does not validate origin",
			src: `package p
import "net/http"
func isAllowed(o string) bool { return true }
func h(w http.ResponseWriter, r *http.Request) {
	o := r.Header.Get("Origin")
	flag := true
	if isAllowed(o) || flag {
		w.Header().Set("Access-Control-Allow-Origin", o)
	}
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
		{
			name: "negated unrelated flag does not validate origin",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	o := r.Header.Get("Origin")
	ok := true
	flag := true
	if !ok && flag {
		w.Header().Set("Access-Control-Allow-Origin", o)
	}
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
		{
			name: "both validators in AND validate the origin",
			src: `package p
import "net/http"
func originAllowed(o string) bool { return true }
func sameOrigin(o string) bool { return true }
func h(w http.ResponseWriter, r *http.Request) {
	o := r.Header.Get("Origin")
	if originAllowed(o) && sameOrigin(o) {
		w.Header().Set("Access-Control-Allow-Origin", o)
	}
}`,
			want: 0,
		},
		{
			name: "both validators in OR validate the origin",
			src: `package p
import "net/http"
func originAllowed(o string) bool { return true }
func sameOrigin(o string) bool { return true }
func h(w http.ResponseWriter, r *http.Request) {
	o := r.Header.Get("Origin")
	if originAllowed(o) || sameOrigin(o) {
		w.Header().Set("Access-Control-Allow-Origin", o)
	}
}`,
			want: 0,
		},
		{
			name: "generic checkAuth is not an origin validator",
			src: `package p
import "net/http"
func checkAuth(r *http.Request) bool { return true }
func h(w http.ResponseWriter, r *http.Request) {
	if checkAuth(r) {
		w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
	}
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
		{
			name: "scheme prefix HasPrefix is not an origin allowlist",
			src: `package p
import ("net/http"; "strings")
func h(w http.ResponseWriter, r *http.Request) {
	o := r.Header.Get("Origin")
	if strings.HasPrefix(o, "https://") {
		w.Header().Set("Access-Control-Allow-Origin", o)
	}
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
		{
			name: "equality to an arbitrary variable is not an allowlist",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	o := r.Header.Get("Origin")
	candidate := r.Header.Get("X-Allowed")
	if o == candidate {
		w.Header().Set("Access-Control-Allow-Origin", o)
	}
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
		{
			name: "exact origin literal equality is an allowlist",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	o := r.Header.Get("Origin")
	if o == "https://example.com" {
		w.Header().Set("Access-Control-Allow-Origin", o)
	}
}`,
			want: 0,
		},
		{
			name: "validation inside a loop does not cover a later reflection",
			src: `package p
import "net/http"
var allowed = map[string]bool{"https://example.com": true}
func h(w http.ResponseWriter, r *http.Request) {
	o := r.Header.Get("Origin")
	for i := 0; i < 1; i++ {
		if allowed[o] {
			break
		}
	}
	w.Header().Set("Access-Control-Allow-Origin", o)
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
		{
			name: "switch case allowlist validates its own body",
			src: `package p
import "net/http"
var allowed = map[string]bool{"https://example.com": true}
func h(w http.ResponseWriter, r *http.Request) {
	o := r.Header.Get("Origin")
	switch {
	case allowed[o]:
		w.Header().Set("Access-Control-Allow-Origin", o)
	default:
		_ = o
	}
}`,
			want: 0,
		},
		{
			name: "credentials index write with []string true is detected",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header()["Access-Control-Allow-Credentials"] = []string{"true"}
	w.Header().Set("Access-Control-Allow-Origin", "*")
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
		{
			name: "request header writes are not response CORS findings",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	r.Header.Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
}`,
			want: 0,
		},
		{
			name: "credentials in nested handler do not taint outer handler",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	_ = http.HandlerFunc(func(w2 http.ResponseWriter, r2 *http.Request) {
		w2.Header().Set("Access-Control-Allow-Credentials", "true")
		w2.Header().Set("Access-Control-Allow-Origin", "*")
	})
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
		{
			name: "var Upgrader with field assignment is tracked",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	var u websocket.Upgrader
	u.CheckOrigin = func(*http.Request) bool { return true }
}`,
			kind: OriginGuardKindGorillaAlwaysAllow, want: 1,
		},
		{
			name: "var AcceptOptions with field assignment is tracked",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	var opts websocket.AcceptOptions
	opts.InsecureSkipVerify = true
	_, _ = websocket.Accept(w, r, &opts)
}`,
			kind: OriginGuardKindWebSocketInsecure, want: 1,
		},
		{
			name: "new(AcceptOptions) with field assignment is tracked",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	opts := new(websocket.AcceptOptions)
	opts.InsecureSkipVerify = true
	_, _ = websocket.Accept(w, r, opts)
}`,
			kind: OriginGuardKindWebSocketInsecure, want: 1,
		},
		{
			name: "parenthesized return true is accepted",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_ = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return (true) }}
}`,
			kind: OriginGuardKindGorillaAlwaysAllow, want: 1,
		},
		{
			name: "constant boolean callback is accepted",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
const allowAll = true
func f() bool { return allowAll }
func h(w http.ResponseWriter, r *http.Request) {
	_ = websocket.Upgrader{CheckOrigin: f}
}`,
			kind: OriginGuardKindGorillaAlwaysAllow, want: 1,
		},
		{
			name: "shadowed true is not the predeclared true",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	_ = websocket.Upgrader{CheckOrigin: func(*http.Request) bool {
		true := false
		return true
	}}
}`,
			want: 0,
		},
		{
			name: "conditional boolean reassignment is not a constant true",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	skip := false
	if true {
		skip = true
	}
	opts := &websocket.AcceptOptions{}
	opts.InsecureSkipVerify = skip
	_, _ = websocket.Accept(w, r, opts)
}`,
			want: 0,
		},
		{
			name: "linear constant boolean assignment is tracked",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	skip := true
	opts := &websocket.AcceptOptions{}
	opts.InsecureSkipVerify = skip
	_, _ = websocket.Accept(w, r, opts)
}`,
			kind: OriginGuardKindWebSocketInsecure, want: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := originGuardScanSrc(t, tc.src)
			if tc.want == 0 {
				originGuardRequireNoFindings(t, findings)
				return
			}
			originGuardRequireKindCount(t, findings, tc.kind, tc.want)
		})
	}
}

// TestOriginGuardRoundTwoRegressions covers the second review round: switch
// reachability and OR-case key intersection, flow-sensitive credential and
// wildcard tracking, non-static boolean reassignment and local constants.
func TestOriginGuardRoundTwoRegressions(t *testing.T) {
	cases := []struct {
		name string
		src  string
		kind OriginGuardKind
		want int
	}{
		{
			name: "switch without default keeps unmatched path reachable",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	switch origin {
	case "https://a.example":
		return
	case "https://b.example":
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
		{
			name: "multi-expression case intersects keys validated by every expression",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request, other *http.Request) {
	origin := r.Header.Get("Origin")
	switch {
	case origin == "https://a.example", other.Header.Get("Origin") == "https://b.example":
		w.Header().Set("Access-Control-Allow-Origin", origin)
	}
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
		{
			name: "multi-expression case validates a key shared by every expression",
			src: `package p
import "net/http"
var allowedA = map[string]bool{"https://a.example": true}
var allowedB = map[string]bool{"https://b.example": true}
func h(w http.ResponseWriter, r *http.Request) {
	o := r.Header.Get("Origin")
	switch {
	case allowedA[o], allowedB[o]:
		w.Header().Set("Access-Control-Allow-Origin", o)
	}
}`,
			want: 0,
		},
		{
			name: "wildcard written before credentials is detected",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Credentials", "true")
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
		{
			name: "credentials and wildcard in exclusive if else branches are not paired",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X") == "a" {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
	} else {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
}`,
			want: 0,
		},
		{
			name: "wildcard and credentials in exclusive if else branches are not paired",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X") == "a" {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	} else {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
	}
}`,
			want: 0,
		},
		{
			name: "non-static reassignment makes boolean unknown",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func isDev() bool { return false }
func h(w http.ResponseWriter, r *http.Request) {
	skip := true
	skip = isDev()
	opts := &websocket.AcceptOptions{}
	opts.InsecureSkipVerify = skip
	_, _ = websocket.Accept(w, r, opts)
}`,
			want: 0,
		},
		{
			name: "function-local const boolean callback is tracked",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	const allowAll = true
	_ = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return allowAll }}
}`,
			kind: OriginGuardKindGorillaAlwaysAllow, want: 1,
		},
		{
			name: "function-local mutable boolean is not treated as a constant callback",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	allowAll := true
	_ = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return allowAll }}
}`,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := originGuardScanSrc(t, tc.src)
			if tc.want == 0 {
				originGuardRequireNoFindings(t, findings)
				return
			}
			originGuardRequireKindCount(t, findings, tc.kind, tc.want)
		})
	}
}

// TestOriginGuardLoopbackNeedleBoundaries ensures a HasPrefix needle must end
// at the host/port boundary, so a bare host prefix cannot match a lookalike
// domain and a broad "127." prefix is rejected.
func TestOriginGuardLoopbackNeedleBoundaries(t *testing.T) {
	accepted := []string{
		"http://localhost:3000",
		"https://localhost:8443/path",
		"127.0.0.1:8080",
		"http://127.0.0.1:8080",
		"https://127.0.0.1:8443",
		"[::1]:8080",
		"http://[::1]:8080",
		"https://[::1]:8443",
	}
	for _, v := range accepted {
		if !originGuardIsLoopbackNeedle(v) {
			t.Errorf("expected %q to be accepted as a loopback prefix", v)
		}
	}
	rejected := []string{
		"http://localhost",
		"http://localhost/",
		"http://127.0.0.1",
		"https://127.0.0.1",
		"127.0.0.1",
		"127.",
		"http://[::1]",
		"http://localhost.evil.com:8080",
		"http://127.0.0.1.evil.com:8080",
		"http://evil.com/",
	}
	for _, v := range rejected {
		if originGuardIsLoopbackNeedle(v) {
			t.Errorf("expected %q to be rejected as a loopback prefix", v)
		}
	}
}

// TestOriginGuardConstStringRepeatedReference ensures a constant object can be
// referenced more than once in one expression without the shared cycle marker
// making the second reference unresolved.
func TestOriginGuardConstStringRepeatedReference(t *testing.T) {
	src := `package p
const base = "http://localhost:"
const doubled = base + base
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "x.go", src, 0)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	a := originGuardNewAnalyzer(fset, "x.go", file, nil)
	var got string
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range vs.Names {
			if name.Name == "doubled" && i < len(vs.Values) {
				v, ok := a.constString(vs.Values[i])
				if !ok {
					t.Fatalf("failed to resolve %s", name.Name)
				}
				got = v
				found = true
			}
		}
		return true
	})
	if !found {
		t.Fatal("doubled constant not found")
	}
	if want := "http://localhost:http://localhost:"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestOriginGuardRoundThreeRegressions covers the third review round:
// OR-merged credential/wildcard flags across branches, repeated callback
// assignments and multi-return assignments to boolean variables.
func TestOriginGuardRoundThreeRegressions(t *testing.T) {
	cases := []struct {
		name string
		src  string
		kind OriginGuardKind
		want int
	}{
		{
			name: "conditional credentials then unconditional wildcard is detected",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X") == "a" {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
		{
			name: "conditional wildcard then unconditional credentials is detected",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X") == "a" {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
	w.Header().Set("Access-Control-Allow-Credentials", "true")
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
		{
			name: "same callback variable assigned twice is not a cycle",
			src: `package p
import ("net/http"; "github.com/gorilla/websocket")
func h(w http.ResponseWriter, r *http.Request) {
	allow := func(*http.Request) bool { return true }
	cb := allow
	cb = allow
	_ = websocket.Upgrader{CheckOrigin: cb}
}`,
			kind: OriginGuardKindGorillaAlwaysAllow, want: 1,
		},
		{
			name: "multi-return assignment makes an earlier boolean literal unknown",
			src: `package p
import ("net/http"; "github.com/coder/websocket")
func getConfig() (error, bool) { return nil, false }
func h(w http.ResponseWriter, r *http.Request) {
	skip := true
	var err error
	err, skip = getConfig()
	opts := &websocket.AcceptOptions{}
	opts.InsecureSkipVerify = skip
	_, _ = websocket.Accept(w, r, opts)
}`,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := originGuardScanSrc(t, tc.src)
			if tc.want == 0 {
				originGuardRequireNoFindings(t, findings)
				return
			}
			originGuardRequireKindCount(t, findings, tc.kind, tc.want)
		})
	}
}

// TestOriginGuardRoundThreeSupplements covers the follow-up review points:
// credential/wildcard flags escaping loops, typed/parameter/append allowlists
// and strict rejection of ordinary call results.
func TestOriginGuardRoundThreeSupplements(t *testing.T) {
	cases := []struct {
		name string
		src  string
		kind OriginGuardKind
		want int
	}{
		{
			name: "credentials inside for loop reach wildcard written after loop",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	for i := 0; i < 3; i++ {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
		{
			name: "credentials inside range loop reach wildcard written after loop",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	for _, v := range []string{"a"} {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		_ = v
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
		{
			name: "allowlist map parameter validates index access",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request, allowed map[string]bool) {
	o := r.Header.Get("Origin")
	if allowed[o] {
		w.Header().Set("Access-Control-Allow-Origin", o)
	}
}`,
			want: 0,
		},
		{
			name: "allowlist slice parameter validates slices.Contains",
			src: `package p
import ("net/http"; "slices")
func h(w http.ResponseWriter, r *http.Request, allowed []string) {
	o := r.Header.Get("Origin")
	if slices.Contains(allowed, o) {
		w.Header().Set("Access-Control-Allow-Origin", o)
	}
}`,
			want: 0,
		},
		{
			name: "explicitly typed local map declaration is an allowlist",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	var allowed map[string]bool
	o := r.Header.Get("Origin")
	if allowed[o] {
		w.Header().Set("Access-Control-Allow-Origin", o)
	}
}`,
			want: 0,
		},
		{
			name: "append-built slice is an allowlist",
			src: `package p
import ("net/http"; "slices")
func h(w http.ResponseWriter, r *http.Request) {
	allowed := append([]string{"https://example.com"}, "https://other.com")
	o := r.Header.Get("Origin")
	if slices.Contains(allowed, o) {
		w.Header().Set("Access-Control-Allow-Origin", o)
	}
}`,
			want: 0,
		},
		{
			name: "ordinary call result is not an allowlist",
			src: `package p
import ("net/http"; "slices")
func getList() []string { return nil }
func h(w http.ResponseWriter, r *http.Request) {
	allowed := getList()
	o := r.Header.Get("Origin")
	if slices.Contains(allowed, o) {
		w.Header().Set("Access-Control-Allow-Origin", o)
	}
}`,
			kind: OriginGuardKindCORSReflected, want: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := originGuardScanSrc(t, tc.src)
			if tc.want == 0 {
				originGuardRequireNoFindings(t, findings)
				return
			}
			originGuardRequireKindCount(t, findings, tc.kind, tc.want)
		})
	}
}

// TestOriginGuardRoundFourRegressions covers terminating loop bodies and
// mutually exclusive branch polarity when pairing credentials with a wildcard
// origin written on a later branch.
func TestOriginGuardRoundFourRegressions(t *testing.T) {
	cases := []struct {
		name string
		src  string
		kind OriginGuardKind
		want int
	}{
		{
			name: "for body always returns does not propagate credentials after loop",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	for i := 0; i < 3; i++ {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
}`,
			want: 0,
		},
		{
			name: "range body always returns does not propagate credentials after loop",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	for _, v := range []string{"a"} {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		_ = v
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
}`,
			want: 0,
		},
		{
			name: "break exits loop and keeps credentials reachable after loop",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	for i := 0; i < 3; i++ {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		break
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
		{
			name: "break inside conditional before return keeps credentials reachable",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	for {
		if r.Header.Get("X") == "a" {
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			break
		}
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
		{
			name: "exclusive if else flags are not paired by a later opposite branch",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	cond := r.Header.Get("X") == "a"
	if cond {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
	} else {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
	if !cond {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
}`,
			want: 0,
		},
		{
			name: "conditional credentials still pair with unconditional wildcard",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	cond := r.Header.Get("X") == "a"
	if cond {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
		{
			name: "same polarity branch still pairs the earlier exclusive flag",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	cond := r.Header.Get("X") == "a"
	if cond {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
	} else {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
	if cond {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := originGuardScanSrc(t, tc.src)
			if tc.want == 0 {
				originGuardRequireNoFindings(t, findings)
				return
			}
			originGuardRequireKindCount(t, findings, tc.kind, tc.want)
		})
	}
}

// TestOriginGuardRoundFiveRegressions covers guard relaxation on repeated
// unconditional writes and invalidation when a condition variable is rebound.
func TestOriginGuardRoundFiveRegressions(t *testing.T) {
	cases := []struct {
		name string
		src  string
		kind OriginGuardKind
		want int
	}{
		{
			name: "unconditional rewrite relaxes stale branch guard",
			src: `package p
import "net/http"
func h(w http.ResponseWriter, r *http.Request) {
	cond := r.Header.Get("X") == "a"
	if cond {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
	}
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	if !cond {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
		{
			name: "reassigned condition variable drops stale polarity guard",
			src: `package p
import "net/http"
func other() bool { return false }
func h(w http.ResponseWriter, r *http.Request) {
	cond := r.Header.Get("X") == "a"
	if cond {
		w.Header().Set("Access-Control-Allow-Credentials", "true")
	}
	cond = other()
	if !cond {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
}`,
			kind: OriginGuardKindCORSWildcardCreds, want: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := originGuardScanSrc(t, tc.src)
			if tc.want == 0 {
				originGuardRequireNoFindings(t, findings)
				return
			}
			originGuardRequireKindCount(t, findings, tc.kind, tc.want)
		})
	}
}
