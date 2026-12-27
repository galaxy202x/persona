package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func listenAddrGuardFindRepoRoot(t *testing.T) string {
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

func listenAddrGuardLoadBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	baseRef := strings.TrimSpace(os.Getenv("CI_BASE_SHA"))
	if baseRef == "" {
		return Baseline{}, false
	}
	cmd := exec.Command("git", "-C", repoRoot, "show", baseRef+":"+ListenAddrGuardBaselinePath)
	out, err := cmd.Output()
	if err != nil {
		return Baseline{}, false
	}
	var baseline Baseline
	if err := json.Unmarshal(out, &baseline); err != nil {
		t.Fatalf("parse base baseline at %s: %v", baseRef, err)
	}
	if baseline.Files == nil {
		baseline.Files = map[string]int{}
	}
	return baseline, true
}

func listenAddrGuardScan(t *testing.T, src string) []Finding {
	t.Helper()
	findings, err := ListenAddrGuardScanFile("extensions/example/x.go", []byte(src))
	if err != nil {
		t.Fatalf("scan failed: %v\nsrc:\n%s", err, src)
	}
	return findings
}

func listenAddrGuardRequireCount(t *testing.T, findings []Finding, want int) {
	t.Helper()
	if len(findings) != want {
		var details []string
		for _, finding := range findings {
			details = append(details, finding.String())
		}
		t.Fatalf("want %d finding(s), got %d:\n%s", want, len(findings), strings.Join(details, "\n"))
	}
}

func TestListenAddrGuardBaselineConstants(t *testing.T) {
	if ListenAddrGuardBaselineFilename != "wildcard_listen_baseline.json" {
		t.Fatalf("filename = %q", ListenAddrGuardBaselineFilename)
	}
	if want := "tools/httpguard/wildcard_listen_baseline.json"; ListenAddrGuardBaselinePath != want {
		t.Fatalf("path = %q, want %q", ListenAddrGuardBaselinePath, want)
	}
	if ListenAddrGuardKindWildcard != FindingKind("listenaddrguard_wildcard_listen") {
		t.Fatalf("kind = %q", ListenAddrGuardKindWildcard)
	}
}

func TestListenAddrGuardWildcardLiterals(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"empty net address", `package p
import "net"
func f() { _, _ = net.Listen("tcp", "") }
`},
		{"colon port", `package p
import "net"
func f() { _, _ = net.Listen("tcp", ":8080") }
`},
		{"ipv4 unspecified", `package p
import "net"
func f() { _, _ = net.Listen("tcp4", "0.0.0.0:8080") }
`},
		{"ipv6 unspecified", `package p
import "net"
func f() { _, _ = net.Listen("tcp6", "[::]:8080") }
`},
		{"full ipv6 unspecified", `package p
import "net"
func f() { _, _ = net.Listen("tcp6", "[0:0:0:0:0:0:0:0]:8080") }
`},
		{"http listen and serve", `package p
import "net/http"
func f() { _ = http.ListenAndServe(":8080", nil) }
`},
		{"http tls listen and serve", `package p
import "net/http"
func f() { _ = http.ListenAndServeTLS("0.0.0.0:8443", "cert", "key", nil) }
`},
		{"http server literal", `package p
import "net/http"
func f() { _ = &http.Server{Addr: ":8080"} }
`},
		{"http server addr assignment", `package p
import "net/http"
func f() {
	srv := &http.Server{}
	srv.Addr = ":8080"
	_ = srv
}
`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := listenAddrGuardScan(t, tc.src)
			listenAddrGuardRequireCount(t, findings, 1)
			if findings[0].Kind != ListenAddrGuardKindWildcard {
				t.Fatalf("kind = %q", findings[0].Kind)
			}
		})
	}
}

func TestListenAddrGuardLoopbackAllowed(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"ipv4 loopback", `package p
import "net"
func f() { _, _ = net.Listen("tcp", "127.0.0.1:8080") }
`},
		{"ipv4 loopback range", `package p
import "net"
func f() { _, _ = net.Listen("tcp", "127.1.2.3:8080") }
`},
		{"ipv6 loopback", `package p
import "net"
func f() { _, _ = net.Listen("tcp", "[::1]:8080") }
`},
		{"localhost", `package p
import "net"
func f() { _, _ = net.Listen("tcp", "localhost:8080") }
`},
		{"join host port loopback", `package p
import "net"
func f(port string) { _, _ = net.Listen("tcp", net.JoinHostPort("127.0.0.1", port)) }
`},
		{"http loopback", `package p
import "net/http"
func f() { _ = http.ListenAndServe("127.0.0.1:8080", nil) }
`},
		{"http server loopback", `package p
import "net/http"
func f() { _ = &http.Server{Addr: "localhost:8080"} }
`},
		{"http server assignment loopback", `package p
import "net/http"
func f() {
	srv := &http.Server{}
	srv.Addr = "[::1]:8080"
	_ = srv
}
`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := listenAddrGuardScan(t, tc.src)
			listenAddrGuardRequireCount(t, findings, 0)
		})
	}
}

func TestListenAddrGuardNetworkFilter(t *testing.T) {
	t.Run("unix socket excluded", func(t *testing.T) {
		src := `package p
import "net"
func f() { _, _ = net.Listen("unix", ":0") }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
	})
	t.Run("unixpacket excluded", func(t *testing.T) {
		src := `package p
import "net"
func f() { _, _ = net.Listen("unixpacket", ":0") }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
	})
	t.Run("unknown dynamic network excluded", func(t *testing.T) {
		src := `package p
import "net"
func f(network string) { _, _ = net.Listen(network, ":0") }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
	})
	t.Run("tcp constant propagated", func(t *testing.T) {
		src := `package p
import "net"
func f() {
	network := "tcp"
	_, _ = net.Listen(network, ":0")
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
}

func TestListenAddrGuardImportsAndShadowing(t *testing.T) {
	t.Run("aliased net import", func(t *testing.T) {
		src := `package p
import n "net"
func f() { _, _ = n.Listen("tcp", ":8080") }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("dot net import", func(t *testing.T) {
		src := `package p
import . "net"
func f() { _, _ = Listen("tcp", ":8080") }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("aliased http import", func(t *testing.T) {
		src := `package p
import h "net/http"
func f() { _ = h.ListenAndServe(":8080", nil) }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("local net shadows package", func(t *testing.T) {
		src := `package p
import "net"
func f() {
	net := "not a package"
	_ = net
	_, _ = net.Listen("tcp", ":8080")
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
	})
	t.Run("local Listen shadows dot import", func(t *testing.T) {
		src := `package p
import . "net"
func Listen(network, addr string) error { return nil }
func f() { _ = Listen("tcp", ":8080") }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
	})
}

func TestListenAddrGuardAddressDataflow(t *testing.T) {
	t.Run("variable literal", func(t *testing.T) {
		src := `package p
import "net"
func f() {
	addr := ":8080"
	_, _ = net.Listen("tcp", addr)
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("same block reassignment", func(t *testing.T) {
		src := `package p
import "net"
func f() {
	addr := "127.0.0.1:8080"
	addr = ":8080"
	_, _ = net.Listen("tcp", addr)
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("nested block shadow does not overwrite outer", func(t *testing.T) {
		src := `package p
import "net"
func f() {
	addr := "127.0.0.1:8080"
	{
		addr := ":8080"
		_, _ = net.Listen("tcp", addr)
	}
	_, _ = net.Listen("tcp", addr)
}
`
		findings := listenAddrGuardScan(t, src)
		listenAddrGuardRequireCount(t, findings, 1)
		if findings[0].Line != 7 {
			t.Fatalf("finding line = %d, want inner line 7: %+v", findings[0].Line, findings)
		}
	})
	t.Run("if fallback merges wildcard", func(t *testing.T) {
		src := `package p
import "net"
func f(addr string) {
	if addr == "" {
		addr = ":8080"
	}
	_, _ = net.Listen("tcp", addr)
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("if else wildcard branch merges", func(t *testing.T) {
		src := `package p
import "net"
func f(ok bool) {
	addr := "127.0.0.1:8080"
	if ok {
		addr = ":8080"
	} else {
		addr = "127.0.0.1:9090"
	}
	_, _ = net.Listen("tcp", addr)
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("multi assignment snapshots RHS", func(t *testing.T) {
		src := `package p
import "net"
func f() {
	a := ":8080"
	b := "127.0.0.1:9090"
	a, b = b, a
	_, _ = net.Listen("tcp", a)
	_, _ = net.Listen("tcp", b)
}
`
		findings := listenAddrGuardScan(t, src)
		listenAddrGuardRequireCount(t, findings, 1)
		if findings[0].Line != 8 {
			t.Fatalf("finding line = %d, want line 8: %+v", findings[0].Line, findings)
		}
	})
	t.Run("closure write does not propagate", func(t *testing.T) {
		src := `package p
import "net"
func f() {
	addr := "127.0.0.1:8080"
	go func() {
		addr = ":8080"
		_, _ = net.Listen("tcp", addr)
	}()
	_, _ = net.Listen("tcp", addr)
}
`
		findings := listenAddrGuardScan(t, src)
		listenAddrGuardRequireCount(t, findings, 1)
		if findings[0].Line != 7 {
			t.Fatalf("finding line = %d, want closure line 7: %+v", findings[0].Line, findings)
		}
	})
	t.Run("declaration after use is not known", func(t *testing.T) {
		src := `package p
import "net"
func f() {
	_, _ = net.Listen("tcp", addr)
	addr := ":8080"
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
	})
}

func TestListenAddrGuardRuntimeConfigAllowed(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "function parameter",
			src: `package p
import "net"
func f(addr string) { _, _ = net.Listen("tcp", addr) }
`,
		},
		{
			name: "config field",
			src: `package p
import "net/http"
type Config struct{ Addr string }
func f(cfg Config) { _ = http.ListenAndServe(cfg.Addr, nil) }
`,
		},
		{
			name: "config field assigned from parameter without wildcard",
			src: `package p
import "net"
type Config struct{ Listen string }
func f(cfg Config) {
	addr := cfg.Listen
	_, _ = net.Listen("tcp", addr)
}
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			listenAddrGuardRequireCount(t, listenAddrGuardScan(t, tc.src), 0)
		})
	}
}

func TestListenAddrGuardJoinHostPortAndSprintf(t *testing.T) {
	t.Run("join empty host", func(t *testing.T) {
		src := `package p
import "net"
func f(port string) { _, _ = net.Listen("tcp", net.JoinHostPort("", port)) }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("join unspecified ipv4", func(t *testing.T) {
		src := `package p
import "net"
func f(port string) { _, _ = net.Listen("tcp", net.JoinHostPort("0.0.0.0", port)) }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("join unspecified ipv6", func(t *testing.T) {
		src := `package p
import "net"
func f(port string) { _, _ = net.Listen("tcp", net.JoinHostPort("::", port)) }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("join loopback", func(t *testing.T) {
		src := `package p
import "net"
func f(port string) { _, _ = net.Listen("tcp", net.JoinHostPort("127.0.0.1", port)) }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
	})
	t.Run("sprintf colon port", func(t *testing.T) {
		src := `package p
import (
	"fmt"
	"net"
)
func f(port int) { _, _ = net.Listen("tcp", fmt.Sprintf(":%d", port)) }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("sprintf ipv4 wildcard", func(t *testing.T) {
		src := `package p
import (
	"fmt"
	"net"
)
func f(port int) { _, _ = net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", port)) }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("sprintf loopback", func(t *testing.T) {
		src := `package p
import (
	"fmt"
	"net"
)
func f(port int) { _, _ = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)) }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
	})
	t.Run("sprintf dynamic host stays unknown", func(t *testing.T) {
		src := `package p
import (
	"fmt"
	"net"
)
func f(host string, port int) { _, _ = net.Listen("tcp", fmt.Sprintf("%s:%d", host, port)) }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
	})
}

func TestListenAddrGuardListenConfig(t *testing.T) {
	t.Run("composite literal receiver", func(t *testing.T) {
		src := `package p
import (
	"context"
	"net"
)
func f(ctx context.Context) {
	lc := &net.ListenConfig{}
	_, _ = lc.Listen(ctx, "tcp", ":8080")
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("explicit value receiver", func(t *testing.T) {
		src := `package p
import (
	"context"
	"net"
)
func f(ctx context.Context) {
	var lc net.ListenConfig
	_, _ = lc.Listen(ctx, "tcp4", "0.0.0.0:8080")
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("inline pointer receiver", func(t *testing.T) {
		src := `package p
import (
	"context"
	"net"
)
func f(ctx context.Context) {
	_, _ = (&net.ListenConfig{}).Listen(ctx, "tcp6", "[::]:8080")
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("unix network excluded", func(t *testing.T) {
		src := `package p
import (
	"context"
	"net"
)
func f(ctx context.Context) {
	lc := &net.ListenConfig{}
	_, _ = lc.Listen(ctx, "unix", ":8080")
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
	})
}

func TestListenAddrGuardNonServerAddrNotTracked(t *testing.T) {
	src := `package p
type Config struct{ Addr string }
func f() {
	cfg := Config{}
	cfg.Addr = ":8080"
	_ = cfg
}
`
	listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
}

func TestListenAddrGuardServerReplacementClearsAddrCache(t *testing.T) {
	src := `package p
import "net/http"
func f() {
	srv := &http.Server{}
	srv.Addr = ":8080"
	srv = &http.Server{Addr: "127.0.0.1:9090"}
	_ = http.ListenAndServe(srv.Addr, nil)
}
`
	findings := listenAddrGuardScan(t, src)
	listenAddrGuardRequireCount(t, findings, 1)
	if findings[0].Line != 5 {
		t.Fatalf("only the explicit wildcard assignment should report, got line %d: %+v", findings[0].Line, findings)
	}
}

func TestListenAddrGuardShortDeclarationReuseClearsAddrCache(t *testing.T) {
	src := `package p
import "net/http"
func f() {
	srv := &http.Server{}
	srv.Addr = ":8080"
	srv, err := &http.Server{Addr: "127.0.0.1:9090"}, nil
	_ = err
	_ = http.ListenAndServe(srv.Addr, nil)
}
`
	listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
}

func TestListenAddrGuardBranchScopes(t *testing.T) {
	t.Run("for loop merge", func(t *testing.T) {
		src := `package p
import "net"
func f() {
	addr := "127.0.0.1:8080"
	for i := 0; i < 1; i++ {
		addr = ":8080"
	}
	_, _ = net.Listen("tcp", addr)
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("switch merge", func(t *testing.T) {
		src := `package p
import "net"
func f(kind int) {
	addr := "127.0.0.1:8080"
	switch kind {
	case 1:
		addr = ":8080"
	}
	_, _ = net.Listen("tcp", addr)
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("select merge", func(t *testing.T) {
		src := `package p
import "net"
func f(ch chan struct{}) {
	addr := "127.0.0.1:8080"
	select {
	case <-ch:
		addr = ":8080"
	}
	_, _ = net.Listen("tcp", addr)
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
}

func TestListenAddrGuardBaselineEvaluation(t *testing.T) {
	findings := []Finding{{File: "extensions/a.go", Line: 12, Kind: ListenAddrGuardKindWildcard, Detail: `net.Listen("tcp", ":8080")`}}

	if problems := ListenAddrGuardEvaluateBaseline(findings, map[string]int{}); len(problems) != 1 {
		t.Fatalf("want one excess problem, got %v", problems)
	}
	if problems := ListenAddrGuardEvaluateBaseline(findings, map[string]int{"extensions/a.go": 1}); len(problems) != 0 {
		t.Fatalf("want no problems at exact count, got %v", problems)
	}
	problems := ListenAddrGuardEvaluateBaseline(findings, map[string]int{"extensions/a.go": 2})
	if len(problems) != 1 || !strings.Contains(problems[0], "improved below baseline") {
		t.Fatalf("want one stale baseline problem, got %v", problems)
	}
}

func TestListenAddrGuardDeltaRatchet(t *testing.T) {
	prev := map[string]int{"extensions/a.go": 1}
	next := map[string]int{"extensions/a.go": 1, "extensions/b.go": 1}
	problems := EvaluateBaselineDelta(prev, next)
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/b.go") {
		t.Fatalf("want new-entry rise problem, got %v", problems)
	}

	next = map[string]int{"extensions/a.go": 0}
	if problems := EvaluateBaselineDelta(prev, next); len(problems) != 0 {
		t.Fatalf("removing an entry must be allowed, got %v", problems)
	}
}

func TestListenAddrGuardCompoundAssignment(t *testing.T) {
	t.Run("loopback prefix plus port", func(t *testing.T) {
		src := `package p
import "net"
func f() {
	addr := "127.0.0.1"
	addr += ":8080"
	_, _ = net.Listen("tcp", addr)
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
	})
	t.Run("empty host prefix plus port", func(t *testing.T) {
		src := `package p
import "net"
func f() {
	addr := ":"
	addr += "8080"
	_, _ = net.Listen("tcp", addr)
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("known empty string plus wildcard port", func(t *testing.T) {
		src := `package p
import "net"
func f() {
	addr := ""
	addr += ":8080"
	_, _ = net.Listen("tcp", addr)
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("dynamic host appended to empty string stays unknown", func(t *testing.T) {
		src := `package p
import "net"
func f(host string) {
	addr := ""
	addr += host
	_, _ = net.Listen("tcp", addr)
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
	})
	t.Run("zero value string plus wildcard port", func(t *testing.T) {
		src := `package p
import "net"
func f() {
	var addr string
	addr += ":8080"
	_, _ = net.Listen("tcp", addr)
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("multi-return declaration values stay unknown", func(t *testing.T) {
		src := `package p
import "net"
func pair() (string, string) { return "", "" }
func f() {
	var first, addr string = pair()
	addr += ":8080"
	_, _ = net.Listen("tcp", addr)
	_ = first
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
	})
	t.Run("binary concatenation with unknown host stays unknown", func(t *testing.T) {
		src := `package p
import "net"
func f(host string) {
	var addr string
	addr = addr + host
	_, _ = net.Listen("tcp", addr)
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
	})
}

func TestListenAddrGuardBranchScopeIsolation(t *testing.T) {
	t.Run("if init local does not overwrite outer", func(t *testing.T) {
		src := `package p
import "net"
func f() {
	addr := "127.0.0.1:8080"
	if addr := ":9090"; true {
		_, _ = net.Listen("tcp", addr)
	}
	_, _ = net.Listen("tcp", addr)
}
`
		findings := listenAddrGuardScan(t, src)
		listenAddrGuardRequireCount(t, findings, 1)
	})
	t.Run("loop body sees value changed after first iteration", func(t *testing.T) {
		src := `package p
import "net"
func f() {
	addr := "127.0.0.1:8080"
	for i := 0; i < 2; i++ {
		_, _ = net.Listen("tcp", addr)
		addr = ":9090"
	}
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
}

func TestListenAddrGuardPackageConstantsAndVarTypes(t *testing.T) {
	t.Run("forward constant in same file", func(t *testing.T) {
		src := `package p
import "net"
const port = "8080"
const addr = ":" + port
func f() { _, _ = net.Listen("tcp", addr) }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("forward reference intermediate value is not a conflict", func(t *testing.T) {
		src := `package p
import "net"
const addr = ":" + port
const port = "8080"
func f() { _, _ = net.Listen("tcp", addr) }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("package-level string variable stays unknown", func(t *testing.T) {
		src := `package p
import "net"
var addr string
func f() {
	addr += ":8080"
	_, _ = net.Listen("tcp", addr)
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
	})
	t.Run("var type declared after function", func(t *testing.T) {
		src := `package p
import "net/http"
func f() {
	srv.Addr = ":8080"
	_ = srv
}
var srv *http.Server
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("same package constant index across files", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, "extensions", "p")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		a := `package p

const wildcardHost = "0.0.0.0"
`
		b := `package p

import "net"

func f() { _, _ = net.Listen("tcp", wildcardHost + ":8080") }
`
		if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(a), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "b.go"), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
		findings, checked, err := ListenAddrGuardScanExtensionsDir(root)
		if err != nil {
			t.Fatal(err)
		}
		if checked != 2 {
			t.Fatalf("checked = %d, want 2", checked)
		}
		listenAddrGuardRequireCount(t, findings, 1)
	})
	t.Run("build-tag-specific conflicting constants stay ambiguous", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, "extensions", "p")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		files := map[string]string{
			"wildcard.go": "package p\n\nconst taggedHost = \"0.0.0.0\"\n",
			"loopback.go": "package p\n\nconst taggedHost = \"127.0.0.1\"\n",
			"listen.go": `package p

import "net"

func f() { _, _ = net.Listen("tcp", taggedHost + ":8080") }
`,
		}
		for name, content := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		findings, checked, err := ListenAddrGuardScanExtensionsDir(root)
		if err != nil {
			t.Fatal(err)
		}
		if checked != 3 {
			t.Fatalf("checked = %d, want 3", checked)
		}
		listenAddrGuardRequireCount(t, findings, 0)
	})
	t.Run("derived constant from conflicting constants stays ambiguous", func(t *testing.T) {
		root := t.TempDir()
		dir := filepath.Join(root, "extensions", "p")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		files := map[string]string{
			"a_wildcard.go": `package p

const taggedHost = "0.0.0.0"
const derivedHost = taggedHost + ":8080"
`,
			"z_loopback.go": `package p

const taggedHost = "127.0.0.1"
`,
			"listen.go": `package p

import "net"

func f() { _, _ = net.Listen("tcp", derivedHost) }
`,
		}
		for name, content := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		findings, checked, err := ListenAddrGuardScanExtensionsDir(root)
		if err != nil {
			t.Fatal(err)
		}
		if checked != 3 {
			t.Fatalf("checked = %d, want 3", checked)
		}
		listenAddrGuardRequireCount(t, findings, 0)
	})
}

func TestListenAddrGuardSprintfKnownValues(t *testing.T) {
	t.Run("known empty host", func(t *testing.T) {
		src := `package p
import (
	"fmt"
	"net"
)
func f(port int) { _, _ = net.Listen("tcp", fmt.Sprintf("%s:%d", "", port)) }
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("unknown host with v verb stays unknown", func(t *testing.T) {
		src := `package p
import (
	"fmt"
	"net"
)
func f(host string, port int) {
	_, _ = net.Listen("tcp", fmt.Sprintf("%v:%d", host, port))
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
	})
	t.Run("known zero host with v verb", func(t *testing.T) {
		src := `package p
import (
	"fmt"
	"net"
)
func f(port int) {
	_, _ = net.Listen("tcp", fmt.Sprintf("%v:%d", net.IPv4zero, port))
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 1)
	})
	t.Run("known loopback with s verb", func(t *testing.T) {
		src := `package p
import (
	"fmt"
	"net"
)
func f(port int) {
	_, _ = net.Listen("tcp", fmt.Sprintf("%s:%d", "127.0.0.1", port))
}
`
		listenAddrGuardRequireCount(t, listenAddrGuardScan(t, src), 0)
	})
}

func TestListenAddrGuardAdditionalSinksAndHosts(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "net.ListenPacket",
			src: `package p
import "net"
func f() { _, _ = net.ListenPacket("udp", ":8080") }
`,
			want: 1,
		},
		{
			name: "ListenConfig.ListenPacket",
			src: `package p
import (
	"context"
	"net"
)
func f(ctx context.Context) {
	lc := &net.ListenConfig{}
	_, _ = lc.ListenPacket(ctx, "udp", ":8080")
}
`,
			want: 1,
		},
		{
			name: "tls.Listen",
			src: `package p
import "crypto/tls"
func f() { _, _ = tls.Listen("tcp", ":8080", nil) }
`,
			want: 1,
		},
		{
			name: "wildcard star host",
			src: `package p
import "net"
func f() { _, _ = net.Listen("tcp", "*:8080") }
`,
			want: 1,
		},
		{
			name: "shadowed new is not http.Server",
			src: `package p
import "net/http"
func f() {
	new := func(string) any { return nil }
	srv := new(http.Server)
	srv.Addr = ":8080"
	_ = srv
}
`,
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			listenAddrGuardRequireCount(t, listenAddrGuardScan(t, tc.src), tc.want)
		})
	}
}

// TestExtensionsNoNewWildcardListen scans the real extensions/ tree and
// enforces the shrink-only baseline. Set UPDATE_LISTENADDRGUARD_BASELINE=1 to
// regenerate it; a rise against CI_BASE_SHA is refused.
func TestExtensionsNoNewWildcardListen(t *testing.T) {
	repoRoot := listenAddrGuardFindRepoRoot(t)
	findings, checked, err := ListenAddrGuardScanExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ListenAddrGuardScanExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no non-test Go files under extensions/ were checked")
	}

	baselinePath := filepath.Join(repoRoot, ListenAddrGuardBaselinePath)
	var baseline Baseline
	if os.Getenv(listenAddrGuardUpdateEnv) == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: listenAddrGuardBaselineDescription, Files: actual}
		if prev, ok := listenAddrGuardLoadBaselineAtBase(t, repoRoot); ok {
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
		baseline, err = LoadBaseline(filepath.Join("..", "..", ListenAddrGuardBaselinePath))
		if err != nil {
			baseline, err = LoadBaseline(baselinePath)
			if err != nil {
				t.Fatalf("LoadBaseline: %v", err)
			}
		}
	}

	t.Logf("checked %d non-test Go files under extensions/: %d wildcard listener finding(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	if prev, ok := listenAddrGuardLoadBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}
	for _, problem := range ListenAddrGuardEvaluateBaseline(findings, baseline.Files) {
		t.Error(problem)
	}
}
