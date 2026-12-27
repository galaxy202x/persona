package codexdaemon_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"pgregory.net/rapid"
)

func TestHasRemoteFlagAndOwnProcessFlagTerminator(t *testing.T) {
	t.Parallel()

	flags := []string{"-c", "--config", "-p", "--profile", "--enable", "--disable", "--oss", "--strict-config", "--no-daemon"}

	if !codexdaemon.HasRemoteFlag([]string{"codex", "--remote", "ws://127.0.0.1:9000"}) {
		t.Fatal("expected --remote before -- to match")
	}
	if !codexdaemon.HasRemoteFlag([]string{"codex", "--remote=ws://127.0.0.1:9000"}) {
		t.Fatal("expected --remote=... before -- to match")
	}
	if codexdaemon.HasRemoteFlag([]string{"codex", "--", "--remote", "ws://127.0.0.1:9000"}) {
		t.Fatal("--remote after -- must not match")
	}
	if codexdaemon.HasRemoteFlag([]string{"codex", "--", "--remote=ws://127.0.0.1:9000"}) {
		t.Fatal("--remote=... after -- must not match")
	}

	if got := codexdaemon.OwnProcessFlag([]string{"codex", "-cmodel=o3"}, false, flags); got != "-c" {
		t.Fatalf("OwnProcessFlag attached -c = %q, want -c", got)
	}
	if got := codexdaemon.OwnProcessFlag([]string{"codex", "-pprod"}, false, flags); got != "-p" {
		t.Fatalf("OwnProcessFlag attached -p = %q, want -p", got)
	}
	if got := codexdaemon.OwnProcessFlag([]string{"codex", "-C/tmp/work"}, false, flags); got != "" {
		t.Fatalf("OwnProcessFlag uppercase -C = %q, want empty", got)
	}
	if got := codexdaemon.OwnProcessFlag([]string{"codex", "--", "-c", "model=o3", "-pprod", "--profile=prod"}, false, flags); got != "" {
		t.Fatalf("OwnProcessFlag after -- = %q, want empty", got)
	}
}

func TestRapidDaemonArgvFlags(t *testing.T) {
	t.Parallel()

	flags := []string{"-c", "--config", "-p", "--profile", "--enable", "--disable", "--oss", "--strict-config", "--no-daemon"}

	rapid.Check(t, func(rt *rapid.T) {
		flag := rapid.SampledFrom(flags).Draw(rt, "flag")
		val := rapid.StringMatching(`[a-z][a-z0-9_=-]{0,10}`).Draw(rt, "val")

		// Anything after "--" is positional and must never be classified as remote or own-process.
		afterDash := []string{"codex", "--", "--remote", "ws://x", "--remote=ws://x", flag, val, flag + val, flag + "=" + val}
		if codexdaemon.HasRemoteFlag(afterDash) {
			rt.Fatalf("HasRemoteFlag matched after --: %q", afterDash)
		}
		if got := codexdaemon.OwnProcessFlag(afterDash, false, flags); got != "" {
			rt.Fatalf("OwnProcessFlag matched after --: %q -> %q", afterDash, got)
		}

		// Attached short flags before "--" must match their short flag name.
		if len(flag) == 2 && flag[0] == '-' && flag[1] != '-' {
			sep := rapid.SampledFrom([]string{"", "="}).Draw(rt, "sep")
			argv := []string{"codex", flag + sep + val}
			if got := codexdaemon.OwnProcessFlag(argv, false, flags); got != flag {
				rt.Fatalf("OwnProcessFlag(%q) = %q, want %q", argv, got, flag)
			}
			if got := codexdaemon.OwnProcessFlag(argv, true, flags); got != "" {
				rt.Fatalf("OwnProcessFlag(%q, remote=true) = %q, want empty", argv, got)
			}
		}
	})
}
