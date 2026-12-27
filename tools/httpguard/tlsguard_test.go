package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTLSGuardBaselinePathConstant(t *testing.T) {
	if TLSBaselineFilename != "insecure_tls_baseline.json" {
		t.Fatalf("filename = %q", TLSBaselineFilename)
	}
	if want := "tools/httpguard/insecure_tls_baseline.json"; TLSGuardBaselinePath != want {
		t.Fatalf("path = %q, want %q", TLSGuardBaselinePath, want)
	}
}

// TestExtensionsNoNewInsecureTLS scans the real extensions/ tree and enforces
// the shrink-only baseline. Set UPDATE_TLSGUARD_BASELINE=1 to regenerate the
// baseline; new files and raised counts are refused.
func TestExtensionsNoNewInsecureTLS(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	findings, checked, err := ScanTLSExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ScanTLSExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	var baseline Baseline
	if os.Getenv("UPDATE_TLSGUARD_BASELINE") == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: tlsBaselineDescription, Files: actual}
		if prev, err := LoadBaseline(TLSBaselineFilename); err == nil {
			// Shrink-only update: refuse to add unlisted files or raise counts.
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
		if err := os.WriteFile(TLSBaselineFilename, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(TLSBaselineFilename)
		if err != nil {
			t.Fatalf("LoadBaseline: %v", err)
		}
	}

	t.Logf("checked %d non-test Go files under extensions/: %d unsafe crypto/tls.Config setting(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	// If a git base ref already carries the baseline, verify it only shrank.
	if prev, ok := loadTLSGuardBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	for _, problem := range EvaluateTLSBaseline(findings, baseline.Files) {
		t.Error(problem)
	}
}

func loadTLSGuardBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	baseRef := strings.TrimSpace(os.Getenv("CI_BASE_SHA"))
	if baseRef == "" {
		return Baseline{}, false
	}
	// Use the full repository-relative path constant for `git show`.
	cmd := exec.Command("git", "-C", repoRoot, "show", baseRef+":"+TLSGuardBaselinePath)
	out, err := cmd.Output()
	if err != nil {
		// Baseline did not exist at baseRef (the PR introducing the ratchet).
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

func TestTLSGuardPlantedInsecureConfig(t *testing.T) {
	cases := []struct {
		name      string
		src       string
		wantCount int
		wantKinds []FindingKind
		wantText  string
	}{
		{
			name: "value composite literal",
			src: `package p
import "crypto/tls"
var cfg = tls.Config{InsecureSkipVerify: true}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSInsecureSkipVerify},
			wantText:  "InsecureSkipVerify: true",
		},
		{
			name: "pointer composite literal",
			src: `package p
import "crypto/tls"
func f() {
	cfg := &tls.Config{InsecureSkipVerify: true}
	_ = cfg
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSInsecureSkipVerify},
			wantText:  "InsecureSkipVerify: true",
		},
		{
			name: "aliased import",
			src: `package p
import ctls "crypto/tls"
func f() {
	_ = ctls.Config{InsecureSkipVerify: true}
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSInsecureSkipVerify},
			wantText:  "InsecureSkipVerify: true",
		},
		{
			name: "dot import",
			src: `package p
import . "crypto/tls"
func f() {
	_ = Config{InsecureSkipVerify: true}
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSInsecureSkipVerify},
			wantText:  "Config",
		},
		{
			name: "local variable field assignment after literal",
			src: `package p
import "crypto/tls"
func f() {
	cfg := &tls.Config{}
	cfg.InsecureSkipVerify = true
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSInsecureSkipVerify},
			wantText:  "cfg.InsecureSkipVerify = true",
		},
		{
			name: "declared value variable field assignment",
			src: `package p
import "crypto/tls"
func f() {
	var cfg tls.Config
	cfg.InsecureSkipVerify = true
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSInsecureSkipVerify},
			wantText:  "cfg.InsecureSkipVerify = true",
		},
		{
			name: "parameter pointer field assignment",
			src: `package p
import "crypto/tls"
func f(cfg *tls.Config) {
	cfg.InsecureSkipVerify = true
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSInsecureSkipVerify},
			wantText:  "cfg.InsecureSkipVerify = true",
		},
		{
			name: "declared pointer variable field assignment",
			src: `package p
import "crypto/tls"
func f() {
	var cfg *tls.Config
	cfg = &tls.Config{}
	cfg.InsecureSkipVerify = true
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSInsecureSkipVerify},
			wantText:  "cfg.InsecureSkipVerify = true",
		},
		{
			name: "new pointer field assignment",
			src: `package p
import "crypto/tls"
func f() {
	cfg := new(tls.Config)
	cfg.InsecureSkipVerify = true
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSInsecureSkipVerify},
			wantText:  "cfg.InsecureSkipVerify = true",
		},
		{
			name: "named result field assignment",
			src: `package p
import "crypto/tls"
func f() (cfg *tls.Config) {
	cfg.InsecureSkipVerify = true
	return cfg
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSInsecureSkipVerify},
			wantText:  "cfg.InsecureSkipVerify = true",
		},
		{
			name: "transport TLSClientConfig selector chain assignment",
			src: `package p
import (
	"crypto/tls"
	"net/http"
)
func f(tr *http.Transport) {
	tr.TLSClientConfig.InsecureSkipVerify = true
}
var _ = tls.VersionTLS12
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSInsecureSkipVerify},
			wantText:  "tr.TLSClientConfig.InsecureSkipVerify = true",
		},
		{
			name: "transport whole TLSClientConfig literal assignment",
			src: `package p
import (
	"crypto/tls"
	"net/http"
)
func f(tr *http.Transport) {
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSInsecureSkipVerify},
			wantText:  "InsecureSkipVerify: true",
		},
		{
			name: "min version TLS10 literal",
			src: `package p
import "crypto/tls"
func f() {
	_ = &tls.Config{MinVersion: tls.VersionTLS10}
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSWeakVersion},
			wantText:  "MinVersion",
		},
		{
			name: "max version TLS11 literal",
			src: `package p
import "crypto/tls"
func f() {
	_ = &tls.Config{MaxVersion: tls.VersionTLS11}
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSWeakVersion},
			wantText:  "MaxVersion",
		},
		{
			name: "ssl30 literal name",
			src: `package p
import "crypto/tls"
func f() {
	_ = &tls.Config{MinVersion: tls.VersionSSL30}
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSWeakVersion},
			wantText:  "VersionSSL30",
		},
		{
			name: "aliased weak version constant",
			src: `package p
import ctls "crypto/tls"
func f() {
	_ = &ctls.Config{MinVersion: ctls.VersionTLS10}
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSWeakVersion},
			wantText:  "VersionTLS10",
		},
		{
			name: "numeric SSL30 literal",
			src: `package p
import "crypto/tls"
func f() {
	_ = &tls.Config{MinVersion: 0x0300}
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSWeakVersion},
			wantText:  "0x0300",
		},
		{
			name: "numeric TLS10 literal",
			src: `package p
import "crypto/tls"
func f() {
	_ = &tls.Config{MinVersion: 0x0301}
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSWeakVersion},
			wantText:  "0x0301",
		},
		{
			name: "numeric TLS11 literal",
			src: `package p
import "crypto/tls"
func f() {
	_ = &tls.Config{MaxVersion: 0x0302}
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSWeakVersion},
			wantText:  "0x0302",
		},
		{
			name: "weak version assignment",
			src: `package p
import "crypto/tls"
func f(cfg *tls.Config) {
	cfg.MinVersion = tls.VersionTLS11
}
`,
			wantCount: 1,
			wantKinds: []FindingKind{KindTLSWeakVersion},
			wantText:  "MinVersion",
		},
		{
			name: "insecure and weak in one literal",
			src: `package p
import "crypto/tls"
func f() {
	_ = &tls.Config{
		InsecureSkipVerify: true,
		MinVersion:          tls.VersionTLS10,
	}
}
`,
			wantCount: 2,
			wantKinds: []FindingKind{KindTLSInsecureSkipVerify, KindTLSWeakVersion},
			wantText:  "tls.Config",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanTLSFile("extensions/planted/bad.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanTLSFile: %v", err)
			}
			if len(findings) != tc.wantCount {
				t.Fatalf("expected %d finding(s), got %d: %v", tc.wantCount, len(findings), findings)
			}
			gotKinds := map[FindingKind]int{}
			for _, f := range findings {
				gotKinds[f.Kind]++
				if !strings.Contains(f.Detail, tc.wantText) {
					t.Errorf("detail %q does not contain %q", f.Detail, tc.wantText)
				}
				if f.File != "extensions/planted/bad.go" || f.Line <= 0 {
					t.Errorf("bad location in finding: %v", f)
				}
			}
			for _, kind := range tc.wantKinds {
				if gotKinds[kind] == 0 {
					t.Errorf("expected a %q finding, got %v", kind, findings)
				}
			}
		})
	}
}

func TestTLSGuardSafeConfigs(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "websocket AcceptOptions with crypto/tls imported",
			src: `package p
import (
	"crypto/tls"

	"github.com/coder/websocket"
)
func f() {
	_ = &websocket.AcceptOptions{InsecureSkipVerify: true}
	_ = &tls.Config{MinVersion: tls.VersionTLS12}
}
`,
		},
		{
			name: "websocket AcceptOptions without crypto/tls",
			src: `package p
import "github.com/coder/websocket"
func f() {
	_ = &websocket.AcceptOptions{InsecureSkipVerify: true}
}
`,
		},
		{
			name: "InsecureSkipVerify false",
			src: `package p
import "crypto/tls"
func f() {
	_ = &tls.Config{InsecureSkipVerify: false}
}
`,
		},
		{
			name: "TLS12 and TLS13 versions",
			src: `package p
import "crypto/tls"
func f() {
	_ = &tls.Config{
		MinVersion: tls.VersionTLS12,
		MaxVersion: tls.VersionTLS13,
	}
}
`,
		},
		{
			name: "TLS12 version assignment",
			src: `package p
import "crypto/tls"
func f(cfg *tls.Config) {
	cfg.MinVersion = tls.VersionTLS12
}
`,
		},
		{
			name: "VerifyPeerCertificate in literal pins peer",
			src: `package p
import (
	"crypto/tls"
	"crypto/x509"
	"errors"
)
func f() {
	_ = &tls.Config{
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("the server sent no certificate")
			}
			return nil
		},
	}
}
`,
		},
		{
			name: "VerifyConnection in literal pins peer",
			src: `package p
import (
	"crypto/tls"
	"errors"
)
func f() {
	_ = &tls.Config{
		InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			if !state.Verified {
				return errors.New("certificate not verified")
			}
			return nil
		},
	}
}
`,
		},
		{
			name: "callback assigned unconditionally in same block",
			src: `package p
import "crypto/tls"
func f(pin func(...interface{}) error) {
	cfg := &tls.Config{}
	cfg.InsecureSkipVerify = true
	cfg.VerifyPeerCertificate = pin
}
`,
		},
		{
			name: "literal then unconditional callback assignment",
			src: `package p
import "crypto/tls"
func f(pin func(...interface{}) error) {
	cfg := &tls.Config{InsecureSkipVerify: true}
	cfg.VerifyPeerCertificate = pin
}
`,
		},
		{
			name: "transport TLSClientConfig callback assignment",
			src: `package p
import (
	"crypto/tls"
	"net/http"
)
func f(tr *http.Transport, pin func(...interface{}) error) {
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	tr.TLSClientConfig.VerifyPeerCertificate = pin
}
`,
		},
		{
			name: "custom struct with same field",
			src: `package p
import "crypto/tls"
type options struct{ InsecureSkipVerify bool }
func f() {
	_ = options{InsecureSkipVerify: true}
}
`,
		},
		{
			name: "local variable of custom type with same field",
			src: `package p
import "crypto/tls"
type options struct{ InsecureSkipVerify bool }
func f() {
	cfg := options{}
	cfg.InsecureSkipVerify = true
}
func g() {
	_ = &tls.Config{MinVersion: tls.VersionTLS12}
}
`,
		},
		{
			name: "unrelated package selector",
			src: `package p
import "crypto/tls"
type other struct{}
func (other) Config() struct{ InsecureSkipVerify bool } {
	return struct{ InsecureSkipVerify bool }{}
}
func f(o other) {
	o.Config().InsecureSkipVerify = true
	_ = &tls.Config{MaxVersion: tls.VersionTLS13}
}
`,
		},
		{
			name: "variable reassigned away from tls.Config",
			src: `package p
import "crypto/tls"
type options struct{ InsecureSkipVerify bool }
func f() {
	cfg := &tls.Config{}
	cfg = options{}
	cfg.InsecureSkipVerify = true
}
`,
		},
		{
			name: "package selector shadowing import",
			src: `package p
import "crypto/tls"
func f() {
	tls := 1
	_ = tls.Config{InsecureSkipVerify: true}
}
`,
		},
		{
			name: "dot import Config shadowed by local",
			src: `package p
import . "crypto/tls"
func f() {
	Config := 1
	_ = Config{InsecureSkipVerify: true}
}
`,
		},
		{
			name: "comments and strings only",
			src: `package p
import "crypto/tls"
// tls.Config{InsecureSkipVerify: true} is forbidden.
const doc = "tls.Config{InsecureSkipVerify: true}"
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanTLSFile("extensions/planted/safe.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanTLSFile: %v", err)
			}
			if len(findings) != 0 {
				t.Fatalf("expected 0 findings, got %v", findings)
			}
		})
	}
}

func TestTLSGuardHalfBranchCallbackStillDetected(t *testing.T) {
	src := `package p
import "crypto/tls"
func f(enabled bool, pin func(...interface{}) error) {
	cfg := &tls.Config{}
	cfg.InsecureSkipVerify = true
	if enabled {
		cfg.VerifyPeerCertificate = pin
	}
}
`
	findings, err := ScanTLSFile("extensions/planted/half.go", []byte(src))
	if err != nil {
		t.Fatalf("ScanTLSFile: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("expected exactly 1 finding for half-branch callback, got %v", findings)
	}
}

func TestTLSGuardBlockControlFlow(t *testing.T) {
	cases := []struct {
		name      string
		src       string
		wantCount int
	}{
		{
			name: "unrelated block between insecure set and callback stays clean",
			src: `package p
import "crypto/tls"
func f(debug bool, fn func(...interface{}) error) {
	cfg := &tls.Config{InsecureSkipVerify: true}
	if debug {
		_ = 1
	}
	cfg.VerifyPeerCertificate = fn
}
`,
			wantCount: 0,
		},
		{
			name: "early return without callback is reported",
			src: `package p
import "crypto/tls"
func f(fast bool, fn func(...interface{}) error) *tls.Config {
	cfg := &tls.Config{InsecureSkipVerify: true}
	if fast {
		return cfg
	}
	cfg.VerifyPeerCertificate = fn
	return cfg
}
`,
			wantCount: 1,
		},
		{
			name: "callback cleared inside a branch is propagated",
			src: `package p
import "crypto/tls"
func f(drop bool, fn func(...interface{}) error) {
	cfg := &tls.Config{InsecureSkipVerify: true, VerifyPeerCertificate: fn}
	if drop {
		cfg.VerifyPeerCertificate = nil
	}
}
`,
			wantCount: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanTLSFile("extensions/planted/flow.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanTLSFile: %v", err)
			}
			if len(findings) != tc.wantCount {
				t.Fatalf("want %d finding(s), got %v", tc.wantCount, findings)
			}
		})
	}
}

func TestTLSGuardNonIdentifierChainKeysDoNotCollide(t *testing.T) {
	src := `package p
import (
	"crypto/tls"
	"net/http"
)
func getA() *http.Transport { return nil }
func getB() *http.Transport { return nil }
func f(fn func(...interface{}) error) {
	getA().TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	getB().TLSClientConfig.VerifyPeerCertificate = fn
}
`
	findings, err := ScanTLSFile("extensions/planted/chain.go", []byte(src))
	if err != nil {
		t.Fatalf("ScanTLSFile: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("want exactly the getA literal finding, got %v", findings)
	}
	if !strings.Contains(findings[0].Detail, "InsecureSkipVerify: true") {
		t.Fatalf("unexpected finding: %v", findings[0])
	}
}

func TestTLSGuardLoopHeaderScopeDoesNotLeak(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "for init shadows outer non-TLS variable only inside loop",
			src: `package p
import "crypto/tls"
type fake struct{ InsecureSkipVerify bool }
func f() {
	var cfg fake
	for cfg := (&tls.Config{}); false; {
		_ = cfg
	}
	cfg.InsecureSkipVerify = true
}
`,
		},
		{
			name: "range variables do not leak into outer scope",
			src: `package p
import "crypto/tls"
type fake struct{ InsecureSkipVerify bool }
func f() {
	var cfg fake
	for _, cfg := range []int{1} {
		_ = cfg
	}
	cfg.InsecureSkipVerify = true
}
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanTLSFile("extensions/planted/loop.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanTLSFile: %v", err)
			}
			if len(findings) != 0 {
				t.Fatalf("expected 0 findings after loop scope closed, got %v", findings)
			}
		})
	}
}

func TestTLSGuardCallbackClearedWithNilDetected(t *testing.T) {
	src := `package p
import "crypto/tls"
func f(pin func(...interface{}) error) {
	cfg := &tls.Config{InsecureSkipVerify: true, VerifyPeerCertificate: pin}
	cfg.VerifyPeerCertificate = nil
}
`
	findings, err := ScanTLSFile("extensions/planted/cleared.go", []byte(src))
	if err != nil {
		t.Fatalf("ScanTLSFile: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("expected 1 finding after callback cleared, got %v", findings)
	}
}

func TestTLSGuardReassignmentResetsCallback(t *testing.T) {
	// A fresh Config must not inherit the previous verification callback.
	src := `package p
import "crypto/tls"
func f(pin func(...interface{}) error) {
	cfg := &tls.Config{InsecureSkipVerify: true, VerifyPeerCertificate: pin}
	cfg = &tls.Config{}
	cfg.InsecureSkipVerify = true
}
`
	findings, err := ScanTLSFile("extensions/planted/reassign.go", []byte(src))
	if err != nil {
		t.Fatalf("ScanTLSFile: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("expected exactly 1 finding after reassignment, got %v", findings)
	}
	if findings[0].Line != 6 {
		t.Fatalf("finding line = %d, want the post-reassignment assignment line 6: %v", findings[0].Line, findings)
	}

	// Replacing an already-unsafe config flushes the old risk before reset.
	unsafeThenClean := `package p
import "crypto/tls"
func f() {
	cfg := &tls.Config{InsecureSkipVerify: true}
	cfg = &tls.Config{}
}
`
	findings, err = ScanTLSFile("extensions/planted/reassign2.go", []byte(unsafeThenClean))
	if err != nil {
		t.Fatalf("ScanTLSFile: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("expected the old risk flushed once, got %v", findings)
	}
}

func TestTLSGuardFunctionStateIsolation(t *testing.T) {
	src := `package p
import "crypto/tls"

type options struct{ InsecureSkipVerify bool }

func insecureParam(cfg *tls.Config) {
	cfg.InsecureSkipVerify = true
}

func customParam(cfg options) {
	cfg.InsecureSkipVerify = true
}

func insecureLocal() {
	cfg := &tls.Config{}
	cfg.InsecureSkipVerify = true
}

func customLocal() {
	cfg := options{}
	cfg.InsecureSkipVerify = true
}

func outerWithClosure() {
	cfg := &tls.Config{}
	visit := func(cfg options) {
		cfg.InsecureSkipVerify = true
	}
	_ = visit
	cfg.InsecureSkipVerify = true
}
`
	findings, err := ScanTLSFile("extensions/planted/isolation.go", []byte(src))
	if err != nil {
		t.Fatalf("ScanTLSFile: %v", err)
	}
	// Only insecureParam, insecureLocal and outerWithClosure's outer cfg.
	if len(findings) != 3 {
		t.Fatalf("expected 3 findings across isolated functions, got %v", findings)
	}
	for _, f := range findings {
		if f.Kind != KindTLSInsecureSkipVerify {
			t.Fatalf("unexpected kind %q: %v", f.Kind, f)
		}
	}
}

func TestTLSGuardSkipsTestFilesAndTestData(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "extensions", "demo")
	testdata := filepath.Join(dir, "testdata")
	if err := os.MkdirAll(testdata, 0o755); err != nil {
		t.Fatal(err)
	}
	bad := []byte(`package demo
import "crypto/tls"
var cfg = &tls.Config{InsecureSkipVerify: true}
`)
	if err := os.WriteFile(filepath.Join(dir, "bad.go"), bad, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad_test.go"), bad, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(testdata, "fixture.go"), bad, 0o644); err != nil {
		t.Fatal(err)
	}

	findings, checked, err := ScanTLSExtensionsDir(root)
	if err != nil {
		t.Fatalf("ScanTLSExtensionsDir: %v", err)
	}
	if checked != 1 {
		t.Fatalf("checked = %d, want only bad.go (test files and testdata skipped)", checked)
	}
	if len(findings) != 1 {
		t.Fatalf("expected exactly 1 finding, got %v", findings)
	}
	if findings[0].File != filepath.ToSlash(filepath.Join("extensions", "demo", "bad.go")) {
		t.Fatalf("unexpected finding file: %s", findings[0].File)
	}
}

func TestTLSGuardBaselineRatchet(t *testing.T) {
	baseline := map[string]int{
		"extensions/a/client.go": 1,
		"extensions/b/site.go":   2,
	}

	exact := []Finding{
		{File: "extensions/a/client.go", Line: 10, Kind: KindTLSInsecureSkipVerify, Detail: "cfg.InsecureSkipVerify = true"},
		{File: "extensions/b/site.go", Line: 20, Kind: KindTLSWeakVersion, Detail: "MinVersion: tls.VersionTLS10"},
		{File: "extensions/b/site.go", Line: 30, Kind: KindTLSInsecureSkipVerify, Detail: "cfg.InsecureSkipVerify = true"},
	}
	if problems := EvaluateTLSBaseline(exact, baseline); len(problems) != 0 {
		t.Fatalf("exact baseline match failed: %v", problems)
	}

	unlisted := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/new/client.go", Line: 12, Kind: KindTLSInsecureSkipVerify, Detail: "cfg.InsecureSkipVerify = true",
	})
	problems := EvaluateTLSBaseline(unlisted, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/new/client.go") ||
		!strings.Contains(problems[0], "baseline allows 0") ||
		!strings.Contains(problems[0], "VerifyPeerCertificate") {
		t.Fatalf("unlisted file regression not caught: %v", problems)
	}

	grown := append(append([]Finding(nil), exact...), Finding{
		File: "extensions/b/site.go", Line: 40, Kind: KindTLSWeakVersion, Detail: "MaxVersion: tls.VersionTLS11",
	})
	problems = EvaluateTLSBaseline(grown, baseline)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/b/site.go") ||
		!strings.Contains(problems[0], "found 3") {
		t.Fatalf("baseline growth not caught: %v", problems)
	}

	shrunk := exact[2:] // only one of the two b findings remains
	problems = EvaluateTLSBaseline(shrunk, baseline)
	if len(problems) != 2 {
		t.Fatalf("expected tighten problems for both shrunk files, got %v", problems)
	}
	var sawA, sawB bool
	for _, p := range problems {
		switch {
		case strings.Contains(p, "extensions/a/client.go") && strings.Contains(p, "1 -> 0"):
			sawA = true
		case strings.Contains(p, "extensions/b/site.go") && strings.Contains(p, "2 -> 1"):
			sawB = true
		}
		if !strings.Contains(p, TLSBaselineFilename) || !strings.Contains(p, "UPDATE_TLSGUARD_BASELINE=1") {
			t.Errorf("tighten message must name the baseline and update env: %s", p)
		}
	}
	if !sawA || !sawB {
		t.Fatalf("missing shrink guidance: a=%v b=%v in %v", sawA, sawB, problems)
	}

	// The baseline JSON itself may only shrink relative to the base revision.
	if delta := EvaluateBaselineDelta(baseline, map[string]int{
		"extensions/a/client.go": 1,
		"extensions/b/site.go":   1,
	}); len(delta) != 0 {
		t.Fatalf("shrinking baseline rejected: %v", delta)
	}
	delta := EvaluateBaselineDelta(baseline, map[string]int{
		"extensions/a/client.go":   2,
		"extensions/new/client.go": 1,
	})
	if len(delta) != 2 {
		t.Fatalf("baseline rise/new entry not caught: %v", delta)
	}
}

func TestTLSGuardReviewFollowups(t *testing.T) {
	cases := []struct {
		name      string
		src       string
		wantCount int
	}{
		{
			name: "empty no-op callback literal does not whitelist",
			src: `package p
import "crypto/tls"
func f() {
	_ = &tls.Config{
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(raw [][]byte) error { return nil },
	}
}
`,
			wantCount: 1,
		},
		{
			name: "empty no-op callback assignment does not whitelist",
			src: `package p
import "crypto/tls"
func f() {
	cfg := &tls.Config{}
	cfg.InsecureSkipVerify = true
	cfg.VerifyPeerCertificate = func() error { return nil }
}
`,
			wantCount: 1,
		},
		{
			name: "callback with a real check whitelists",
			src: `package p
import "crypto/tls"
func f() {
	cfg := &tls.Config{}
	cfg.InsecureSkipVerify = true
	cfg.VerifyPeerCertificate = func(raw [][]byte) error {
		if len(raw) == 0 {
			return errors.New("no certificate")
		}
		return nil
	}
}
`,
			wantCount: 0,
		},
		{
			name: "nested tls.Config inside a literal closure is scanned",
			src: `package p
import "crypto/tls"
func f() {
	_ = &tls.Config{
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			return &tls.Config{InsecureSkipVerify: true}, nil
		},
	}
}
`,
			wantCount: 1,
		},
		{
			name: "if init shadow does not erase outer config state",
			src: `package p
import "crypto/tls"
func f(cond bool) {
	cfg := &tls.Config{InsecureSkipVerify: true}
	if cfg := (&tls.Config{}); cond {
		_ = cfg
	}
}
`,
			wantCount: 1,
		},
		{
			name: "else-if init callback does not whitelist outer config",
			src: `package p
import "crypto/tls"
func f(cond, ok bool, pin func() error) {
	cfg := &tls.Config{InsecureSkipVerify: true}
	if cond {
		_ = cond
	} else if cfg.VerifyPeerCertificate = pin; ok {
		_ = ok
	}
}
`,
			wantCount: 1,
		},
		{
			name: "new risky config introduced in if init is still reported",
			src: `package p
import "crypto/tls"
func f(cond bool) {
	if cfg := (&tls.Config{InsecureSkipVerify: true}); cond {
		_ = cfg
	}
}
`,
			wantCount: 1,
		},
		{
			name: "two insecure literals on one line count twice",
			src: `package p
import "crypto/tls"
func f() {
	a, b := &tls.Config{InsecureSkipVerify: true}, &tls.Config{InsecureSkipVerify: true}
	_ = a
	_ = b
}
`,
			wantCount: 2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanTLSFile("extensions/planted/review.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanTLSFile: %v", err)
			}
			if len(findings) != tc.wantCount {
				t.Fatalf("want %d finding(s), got %d: %v", tc.wantCount, len(findings), findings)
			}
		})
	}
}

func TestTLSGuardRoundThreeFollowups(t *testing.T) {
	cases := []struct {
		name      string
		src       string
		wantCount int
	}{
		{
			name: "top-level if init clears insecure skip verify",
			src: `package p
import "crypto/tls"
func f(cond bool) {
	cfg := &tls.Config{InsecureSkipVerify: true}
	if cfg.InsecureSkipVerify = false; cond {
		_ = cfg
	}
}
`,
			wantCount: 0,
		},
		{
			name: "top-level if init installs a verification callback",
			src: `package p
import "crypto/tls"
func f(cond bool, pin func() error) {
	cfg := &tls.Config{InsecureSkipVerify: true}
	if cfg.VerifyPeerCertificate = pin; cond {
		_ = cfg
	}
}
`,
			wantCount: 0,
		},
		{
			name: "else-if init callback stays isolated from outer",
			src: `package p
import "crypto/tls"
func f(cond, ok bool, pin func() error) {
	cfg := &tls.Config{InsecureSkipVerify: true}
	if cond {
		_ = cond
	} else if cfg.VerifyPeerCertificate = pin; ok {
		_ = ok
	}
}
`,
			wantCount: 1,
		},
		{
			name: "call-rooted chain literal closure is scanned",
			src: `package p
import (
	"crypto/tls"
	"net/http"
)
func getTr() *http.Transport { return nil }
func f() {
	getTr().TLSClientConfig = &tls.Config{
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			return &tls.Config{InsecureSkipVerify: true}, nil
		},
	}
}
`,
			wantCount: 1,
		},
		{
			name: "parenthesized nil callback is absent",
			src: `package p
import "crypto/tls"
func f() {
	_ = &tls.Config{InsecureSkipVerify: true, VerifyPeerCertificate: (nil)}
}
`,
			wantCount: 1,
		},
		{
			name: "parenthesized nil in trivial callback body is no-op",
			src: `package p
import "crypto/tls"
func f() {
	cfg := &tls.Config{InsecureSkipVerify: true}
	cfg.VerifyPeerCertificate = func() error { return (nil) }
}
`,
			wantCount: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanTLSFile("extensions/planted/round3.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanTLSFile: %v", err)
			}
			if len(findings) != tc.wantCount {
				t.Fatalf("want %d finding(s), got %d: %v", tc.wantCount, len(findings), findings)
			}
		})
	}
}

func TestTLSGuardInitShadowDoesNotDescendIntoCallback(t *testing.T) {
	src := `package p
import "crypto/tls"
func f(ok bool, err error) {
	cfg := &tls.Config{InsecureSkipVerify: true}
	if cfg.VerifyPeerCertificate = func(raw [][]byte) error {
		cfg := raw
		if len(cfg) == 0 {
			return err
		}
		return nil
	}; ok {
		_ = ok
	}
}
`
	findings, err := ScanTLSFile("extensions/planted/round4.go", []byte(src))
	if err != nil {
		t.Fatalf("ScanTLSFile: %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("expected the top-level init callback to whitelist cfg, got %v", findings)
	}
}
