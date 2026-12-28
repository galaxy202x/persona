//go:build !node_shard || node_launcher

package node

import (
	"context"
	"encoding/base64"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func TestNativeLoginPrecheckClaudeSkipsModelRequestWhenSignedOut(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "claude-model-called")
	fakeClaudeHome(t, "\nif [ \"$1\" = \"--version\" ]; then echo \"2.1.50 (Claude Code)\"; exit 0; fi\nfor arg in \"$@\"; do [ \"$arg\" = \"auth\" ] && { printf '{\"loggedIn\":false,\"authMethod\":\"none\"}\\n'; exit 1; }; done\ntouch \""+marker+"\"\nprintf '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\"}\\n'\n")
	home := os.Getenv("HOME")
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), state: newState(), logger: log.New(io.Discard, "", 0)}
	if res := n.launcherCheck(context.Background(), "claude"); res.OK || !res.NotLoggedIn || res.Agent != "claude" {
		t.Fatalf("expected NotLoggedIn=true for signed-out native claude, got %+v", res)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("native claude precheck still invoked CLI model request (marker exists)")
	}
}

// Signed out, the codex pre-check answers without asking the model; signed in, it asks. On a model provider of the
// config's own whose key an auth command gives per request it asks too (#32720).
func TestNativeLoginPrecheckCodex(t *testing.T) {
	const ownProvider = "model_provider = \"custom\"\n\n[model_providers.custom]\nname = \"Custom\"\nbase_url = \"https://models.example/v1\"\n\n[model_providers.custom.auth]\ncommand = \"print-token\"\n"
	for _, c := range []struct {
		name, loginStatus, config string
		signedOut                 bool
	}{
		{"signed out", `echo "Not logged in" >&2; exit 1`, "", true},
		{"signed in", `echo "Logged in"; exit 0`, "", false},
		{"own provider", `echo "Not logged in" >&2; exit 1`, ownProvider, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "codex-model-called")
			home := fakeModelRunCLIHome(t, "codex", "codex", "[ \"$1 $2\" = \"login status\" ] && { "+c.loginStatus+"; }\ntouch \""+marker+"\"\necho OK\n")
			config := filepath.Join(home, ".codex", "config.toml")
			if os.MkdirAll(filepath.Dir(config), 0o700) != nil || os.WriteFile(config, []byte(c.config), 0o600) != nil {
				t.Fatal("writing config.toml")
			}
			n := &Node{home: home, dir: filepath.Join(home, ".persona"), state: newState(), logger: log.New(io.Discard, "", 0)}
			res := n.launcherCheck(context.Background(), "codex")
			if _, err := os.Stat(marker); res.Agent != "codex" || res.NotLoggedIn != c.signedOut || res.OK == c.signedOut || os.IsNotExist(err) != c.signedOut {
				t.Fatalf("got %+v (model asked: %v), want signed out: %v", res, err == nil, c.signedOut)
			}
		})
	}
}

func TestNativeLoginPrecheckAgyTokenFileAndKeychain(t *testing.T) {
	for _, k := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "ANTIGRAVITY_CLI_CONFIG_DIR", agy.FileSignInEnv} {
		t.Setenv(k, "")
	}
	_ = os.Unsetenv(agy.FileSignInEnv)
	marker := filepath.Join(t.TempDir(), "agy-model-called")
	home := fakeModelRunCLIHome(t, "agy", "agy", "touch \""+marker+"\"\necho OK\n")
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), state: newState(), logger: log.New(io.Discard, "", 0)}
	prevNodeOS, prevAgyOS, prevProg, prevKC := agyRuntimeGOOS, agy.RuntimeGOOS, agy.KeychainProgram, agy.KeychainStampFn
	t.Cleanup(func() {
		agyRuntimeGOOS, agy.RuntimeGOOS, agy.KeychainProgram, agy.KeychainStampFn = prevNodeOS, prevAgyOS, prevProg, prevKC
	})
	check := func(label string, wantOut, wantProbe bool) {
		t.Helper()
		res := n.launcherCheck(context.Background(), "agy")
		if res.OK == wantOut || res.NotLoggedIn != wantOut || (!wantOut && res.Agent != agyAgent) {
			t.Fatalf("%s: got %+v, want NotLoggedIn=%v", label, res, wantOut)
		}
		if _, err := os.Stat(marker); (wantOut && !os.IsNotExist(err)) || (wantProbe && err != nil) {
			t.Fatalf("%s: marker stat=%v (wantOut=%v wantProbe=%v)", label, err, wantOut, wantProbe)
		}
		_ = os.Remove(marker)
	}
	// 1. Linux and Windows without a token file fail open to the real probe (#19638).
	for _, goos := range []string{"linux", "windows"} {
		agyRuntimeGOOS = goos
		check(goos+" missing token file", false, true)
	}
	// 2. macOS wrapper/shim & shell overrides fail open (#45626); verified native Mach-O short-circuits.
	setNativeRow := func(fallback bool) {
		launcherCache.Lock()
		launcherCache.list = []proto.Launcher{{Name: agyAgent, Source: "zshrc", Agent: agyAgent, RuntimeFallback: fallback}}
		launcherCache.Unlock()
	}
	setNativeRow(true)
	agyRuntimeGOOS, agy.KeychainStampFn = "darwin", func() string { return "keychain:none" }
	check("darwin shim script + keychain:none", false, true)
	basePath, agyBin, machoDir := os.Getenv("PATH"), filepath.Join(home, "bin", "agy"), t.TempDir()
	if runtime.GOOS != "windows" {
		symDir, machoLinkDir, machoBin := t.TempDir(), t.TempDir(), filepath.Join(machoDir, "agy")
		mustNoErr(t, os.Symlink(agyBin, filepath.Join(symDir, "agy")))
		mustNoErr(t, os.WriteFile(machoBin, []byte{0xcf, 0xfa, 0xed, 0xfe, 0, 0, 0, 0}, 0o755))
		mustNoErr(t, os.Symlink(machoBin, filepath.Join(machoLinkDir, "agy")))
		t.Setenv("PATH", symDir+":"+basePath)
		check("darwin symlink to shim + keychain:none", false, true)
		for _, dir := range []string{machoDir, machoLinkDir} {
			t.Setenv("PATH", dir+":"+basePath)
			check("darwin native Mach-O + keychain:none", true, false)
		}
		setNativeRow(false) // shell function/alias shadowing agy must fail open even with native Mach-O on PATH
		shadowed := n.agyNativeNotLoggedIn(context.Background())
		setNativeRow(true)
		agy.KeychainStampFn = func() string { return "keychain:20261130000000Z:20261130010000Z" }
		if shadowed || n.agyNativeNotLoggedIn(context.Background()) {
			t.Fatalf("darwin shell override (%v) or valid keychain on native Mach-O must fail open", shadowed)
		}
		t.Setenv("PATH", basePath)
	}
	agy.KeychainStampFn = func() string { return "keychain:20261130000000Z:20261130010000Z" }
	check("darwin with keychain login", false, false)
	// 4. Real agy.KeychainStamp end-to-end with agy 1.6.4 antigravity-unified keychain item and unified-session marker.
	if runtime.GOOS != "windows" {
		kcDir := t.TempDir()
		script := "#!/bin/sh\nf=\"" + kcDir + "/$5\"; [ -f \"$f\" ] || exit 44\n[ \"$6\" = -w ] && { sed -n 2p \"$f\"; exit 0; }\nprintf '    \"cdat\"<timedate>=0x00  \"20261224010000Z\\\\000\"\\n    \"mdat\"<timedate>=0x00  \"%s\\\\000\"\\n' \"$(sed -n 1p \"$f\")\"\n"
		agy.RuntimeGOOS, agy.KeychainProgram, agy.KeychainStampFn = "darwin", fakeexe.Write(t, filepath.Join(kcDir, "security"), script), agy.KeychainStamp
		tok := agy.KeyringPrefix + base64.StdEncoding.EncodeToString([]byte(`{"token":{"access_token":"at-1","refresh_token":"rt-unified"},"id_token_email":"unified@example.com"}`))
		uFile := filepath.Join(kcDir, agy.KeychainUnifiedAccount)
		writeFile(t, filepath.Join(home, ".gemini", agy.KeychainUnifiedSessionFile), "")
		writeFile(t, uFile, "20261224010000Z\n"+tok+"\n")
		check("darwin unified keychain", false, false)
		if got, want := n.runtimeQuotaScope(agyRuntimeID, agyAgent), proto.RuntimeAccountQuotaScope(agyRuntimeID, agyAgent, "account:0874dfa7001863c8:c9ea13ed7e57649b"); got != want {
			t.Fatalf("unified runtimeQuotaScope = %q, want %q", got, want)
		}
		if view, err := n.agyProfilesView(); err != nil || len(view.Profiles) == 0 || view.Profiles[0].SignedIn != proto.BoolTrue || view.Profiles[0].IsolationMode != "keychain" {
			t.Fatalf("unified agyProfilesView = (%+v, %v)", view, err)
		}
		_ = os.Remove(uFile)
		t.Setenv("PATH", machoDir+":"+basePath)
		check("darwin both keychain accounts missing", true, false)
		t.Setenv("PATH", basePath)
	}
	// 5. Linux legacy token file and macOS unified token file pair both proceed to probe.
	agyCfgDir := filepath.Join(home, ".gemini", "antigravity-cli")
	writeFile(t, filepath.Join(agyCfgDir, "antigravity-oauth-token"), "oauth-token-value")
	agyRuntimeGOOS = "linux"
	check("linux with token file", false, false)
	_ = os.Remove(filepath.Join(agyCfgDir, "antigravity-oauth-token"))
	writeFile(t, filepath.Join(agyCfgDir, agy.UnifiedTokenFile), "unified-oauth-token")
	writeFile(t, filepath.Join(agyCfgDir, agy.UnifiedSessionFile), "")
	agyRuntimeGOOS, agy.KeychainStampFn = "darwin", func() string { return "keychain:none" }
	check("darwin with unified token file + keychain:none", false, false)
}

func TestManagedLauncherNeverHitsNativeLoginPrecheck(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), state: newState(), logger: log.New(io.Discard, "", 0)}
	n.setManaged([]proto.ManagedLauncher{{Name: "claude", BaseURL: "https://gw.example", APIKey: "k"}})
	if _, done := n.nativeLoginPrecheck(context.Background(), "claude", launcherCheckOpts{}); done {
		t.Fatal("managed launcher overriding name 'claude' must never short-circuit native login precheck")
	}
}

// A model provider with its own credentials (no requires_openai_auth) makes
// `codex login status` non-authoritative: the precheck must fail open without
// spawning codex at all, rather than running it and discarding the answer.
func TestNativeLoginPrecheckCustomProviderNeverRunsCodex(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "codex-ran")
	home := fakeModelRunCLIHome(t, "codex", "codex", "touch \""+marker+"\"\necho OK\n")
	config := filepath.Join(home, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(config), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("model_provider = \"custom\"\n\n[model_providers.custom]\nname = \"Custom\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), state: newState(), logger: log.New(io.Discard, "", 0)}
	if pre, done := n.nativeLoginPrecheck(context.Background(), "codex", launcherCheckOpts{}); done {
		t.Fatalf("custom provider must fail open: %+v", pre)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("codex login status ran even though the provider owns credentials: %v", err)
	}
}
