package codexclaims_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexclaims"
	"pgregory.net/rapid"
)

// realPath mirrors the node adapter's longest-existing-ancestor resolution so
// the endpoint canonicalization cases see the same symlink behavior.
func realPath(p string) string {
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}

func TestCanonicalCodexEndpoint(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "run")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "app.sock")
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias.sock")
	if err := os.Symlink(sock, alias); err != nil {
		t.Skip("no symlinks here:", err)
	}
	real := realPath(sock)
	for _, c := range []struct{ in, want string }{
		{"unix://" + sock, "unix://" + real},
		{"unix://" + alias, "unix://" + real},
		{"unix://~/run/app.sock", "unix://" + real},
		{"unix://" + filepath.Join(dir, "later.sock"), "unix://" + filepath.Join(filepath.Dir(real), "later.sock")},
		{"unix://run/app.sock", ""},
		{"ws://127.0.0.1:4500", "ws://127.0.0.1:4500"},
		{"ws://127.0.0.1:4500/", "ws://127.0.0.1:4500"},
		{"ws://[::1]:4500", "ws://[::1]:4500"},
		{"ws://localhost:4500", ""},
		{"ws://127.0.0.1", ""},
		{"ws://127.0.0.1:4500/rpc", ""},
		{"ws://me@127.0.0.1:4500", ""},
		{"ws://127.0.0.1:4500/?token=x", ""},
		{"wss://127.0.0.1:4500", ""},
		{"http://127.0.0.1:4500", ""},
		{"", ""},
	} {
		if got := codexclaims.CanonicalEndpoint(c.in, base, realPath); got != c.want {
			t.Errorf("canonicalCodexEndpoint(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCleanCodexClaims(t *testing.T) {
	long := strings.Repeat("x", codexclaims.MaxText+1)
	got := codexclaims.Clean([]codexclaims.Claim{{Home: " /a "}, {}, {Home: " "}, {Home: "/a"}, {Endpoint: long}, {Home: "/b", Endpoint: " unix:///s "}})
	want := []codexclaims.Claim{{Home: "/a"}, {Home: "/b", Endpoint: "unix:///s"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	var many []codexclaims.Claim
	for i := range codexclaims.MaxClaims + 4 {
		many = append(many, codexclaims.Claim{Home: "/h" + strconv.Itoa(i)})
	}
	if got := codexclaims.Clean(many); len(got) != codexclaims.MaxClaims || got[0].Home != "/h0" {
		t.Fatalf("got %d claims, first %+v", len(got), got[0])
	}
	if codexclaims.Clean([]codexclaims.Claim{{}}) != nil {
		t.Fatal("claims that name nothing were kept")
	}
}

func TestCanonicalEndpointPortBoundsAndNilRealPath(t *testing.T) {
	base := t.TempDir()
	// Nil realPath must fall back to filepath.Clean instead of panicking.
	rawUnix := filepath.Join(base, "run", "..", "app.sock")
	wantUnix := "unix://" + filepath.Join(base, "app.sock")
	if got := codexclaims.CanonicalEndpoint("unix://"+rawUnix, base, nil); got != wantUnix {
		t.Fatalf("nil realPath CanonicalEndpoint = %q, want %q", got, wantUnix)
	}
	// Empty resolved path must return "".
	if got := codexclaims.CanonicalEndpoint("unix://"+rawUnix, base, func(string) string { return "" }); got != "" {
		t.Fatalf("empty realPath CanonicalEndpoint = %q, want empty", got)
	}

	// Out-of-range TCP ports must be rejected; leading-zero valid ports canonicalize.
	for _, tc := range []struct{ in, want string }{
		{"ws://127.0.0.1:0", ""},
		{"ws://127.0.0.1:65536", ""},
		{"ws://127.0.0.1:999999", ""},
		{"ws://[::1]:0", ""},
		{"ws://[::1]:70000", ""},
		{"ws://127.0.0.1:004500", "ws://127.0.0.1:4500"},
		{"ws://127.0.0.1:65535", "ws://127.0.0.1:65535"},
		{"ws://127.0.0.1:1", "ws://127.0.0.1:1"},
	} {
		if got := codexclaims.CanonicalEndpoint(tc.in, base, realPath); got != tc.want {
			t.Errorf("CanonicalEndpoint(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRapidCanonicalEndpointPorts(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		port := rapid.IntRange(0, 80_000).Draw(rt, "port")
		host := rapid.SampledFrom([]string{"127.0.0.1", "[::1]"}).Draw(rt, "host")
		in := fmt.Sprintf("ws://%s:%d", host, port)
		got := codexclaims.CanonicalEndpoint(in, "", nil)
		if port < 1 || port > 65535 {
			if got != "" {
				rt.Fatalf("out-of-range port %d accepted as %q", port, got)
			}
			return
		}
		if got != in {
			rt.Fatalf("CanonicalEndpoint(%q) = %q, want %q", in, got, in)
		}
		if again := codexclaims.CanonicalEndpoint(got, "", nil); again != got {
			rt.Fatalf("CanonicalEndpoint not idempotent: %q -> %q", got, again)
		}
	})
}
