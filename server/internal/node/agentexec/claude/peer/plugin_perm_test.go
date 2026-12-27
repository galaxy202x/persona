package peer

import (
	"context"
	"errors"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestCCPluginInteractionIDIncludesProcessScope verifies two concurrent
// processes on the same session without tool_use_id produce distinct Hub
// interaction IDs even if both choose the same req_id in the same millisecond,
// while renewals keep the same ID.
func TestCCPluginInteractionIDIncludesProcessScope(t *testing.T) {
	in := hookwire.Input{
		HookEventName: "PermissionRequest",
		SessionID:     "0d000000-0000-4000-8000-00000000000a",
		ToolName:      "Bash",
		ToolInput:     hookwire.Payload(`{"command":"ls"}`),
	}
	id1 := hooks.InteractionID(in, PermAttempt(1001, "p_1000_1"))
	id1Renew := hooks.InteractionID(in, PermAttempt(1001, "p_1000_1"))
	id2 := hooks.InteractionID(in, PermAttempt(1002, "p_1000_1"))
	if id1 != id1Renew {
		t.Fatalf("same process renewal changed hooks.InteractionID: %q vs %q", id1, id1Renew)
	}
	if id1 == id2 {
		t.Fatalf("two processes sharing (session, req_id) collided on hooks.InteractionID %q", id1)
	}
}

// TestArgvHasPersonaHooks pins the managed-hook argv matcher: only Persona's
// own hook directories, settings files, and launcher readonly settings under
// baseDir match, and arguments after "--" or under unrelated directories never
// suppress plugin permission bridging.
func TestArgvHasPersonaHooks(t *testing.T) {
	base := filepath.Join(t.TempDir(), ".persona")
	other := filepath.Join(t.TempDir(), "other")
	same := func(a, b string) bool { return filepath.Clean(a) == filepath.Clean(b) }

	for _, tc := range []struct {
		name string
		args []string
		base string
		want bool
	}{
		{"empty args", nil, base, false},
		{"empty base", []string{"claude", "--plugin-dir", filepath.Join(base, "claude-hooks")}, "", false},
		{"plain claude", []string{"claude"}, base, false},
		{"claude hooks flag", []string{"claude", "--plugin-dir", filepath.Join(base, "claude-hooks")}, base, true},
		{"claude hooks equals", []string{"claude", "--plugin-dir=" + filepath.Join(base, "claude-hooks")}, base, true},
		{"assistant hooks flag", []string{"claude", "--plugin-dir", filepath.Join(base, "assistant-hooks")}, base, true},
		{"claude settings flag", []string{"claude", "--settings", filepath.Join(base, "claude-settings.json")}, base, true},
		{"claude settings equals", []string{"claude", "--settings=" + filepath.Join(base, "claude-settings.json")}, base, true},
		{"assistant settings", []string{"claude", "--settings", filepath.Join(base, "assistant-settings.json")}, base, true},
		{"readonly launcher settings", []string{"claude", "--settings", filepath.Join(base, "launcher-settings", "readonly-abc.json")}, base, true},
		{"non-readonly launcher settings", []string{"claude", "--settings", filepath.Join(base, "launcher-settings", "custom.json")}, base, false},
		{"unrelated user hooks and settings", []string{"claude", "--settings", filepath.Join(other, "claude-settings.json"), "--plugin-dir", filepath.Join(other, "claude-hooks")}, base, false},
		{"after double-dash terminator", []string{"claude", "--", "--plugin-dir", filepath.Join(base, "claude-hooks")}, base, false},
		{"dangling flag", []string{"claude", "--plugin-dir"}, base, false},
		{"settings value double-dash does not terminate before managed hooks", []string{"claude", "--settings", "--", "--plugin-dir", filepath.Join(base, "claude-hooks")}, base, true},
		{"plugin-dir value double-dash does not terminate before managed settings", []string{"claude", "--plugin-dir", "--", "--settings", filepath.Join(base, "claude-settings.json")}, base, true},
		{"settings value named --plugin-dir is not re-parsed as a flag", []string{"claude", "--settings", "--plugin-dir", filepath.Join(base, "claude-hooks")}, base, false},
		{"plugin-dir value named --settings is not re-parsed as a flag", []string{"claude", "--plugin-dir", "--settings", filepath.Join(base, "claude-settings.json")}, base, false},
		{"readonly launcher settings with trailing separator", []string{"claude", "--settings", filepath.Join(base, "launcher-settings", "readonly-abc.json") + string(filepath.Separator)}, base, true},
		{"readonly launcher settings with dot segment", []string{"claude", "--settings", filepath.Join(base, "launcher-settings") + string(filepath.Separator) + "." + string(filepath.Separator) + "readonly-abc.json"}, base, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ArgvHasPersonaHooks(tc.args, tc.base, same); got != tc.want {
				t.Fatalf("ArgvHasPersonaHooks(%v) = %v, want %v", tc.args, got, tc.want)
			}
		})
	}
	if ArgvHasPersonaHooks([]string{"claude", "--settings="}, base, func(a, b string) bool {
		t.Fatalf("empty --settings value must not call sameDir(%q, %q)", a, b)
		return false
	}) {
		t.Fatal("empty --settings= must return false")
	}
	if ArgvHasPersonaHooks([]string{"claude", "--plugin-dir", filepath.Join(base, "claude-hooks")}, base, nil) {
		t.Fatal("nil sameDir must return false")
	}
	sameWin := func(a, b string) bool { return strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) }
	if !argvHasPersonaHooksForOS([]string{"claude", "--settings", filepath.Join(base, "CLAUDE-SETTINGS.JSON")}, base, sameWin, "windows") {
		t.Fatal("windows case-folded claude-settings.json must match")
	}
	if !argvHasPersonaHooksForOS([]string{"claude", "--settings", filepath.Join(base, "launcher-settings", "READONLY-abc.json")}, base, sameWin, "windows") {
		t.Fatal("windows case-folded readonly- launcher settings must match")
	}
	if argvHasPersonaHooksForOS([]string{"claude", "--settings", filepath.Join(base, "CLAUDE-SETTINGS.JSON")}, base, same, "linux") {
		t.Fatal("linux must remain case-sensitive for claude-settings.json")
	}
}

func TestPluginHTTPHelpers(t *testing.T) {
	t.Run("PluginRoute", func(t *testing.T) {
		for _, ep := range []string{"poll", "ack", "compact", "permission", "elicitation", "permission-done"} {
			got, ok := PluginRoute(http.MethodPost, pluginPrefix+ep)
			if !ok || got != ep {
				t.Fatalf("PluginRoute(POST, %s) = (%q, %v)", ep, got, ok)
			}
		}
		for _, bad := range []struct{ method, path string }{
			{http.MethodGet, pluginPrefix + "poll"},
			{http.MethodPost, pluginPrefix + "nothing"},
			{http.MethodPost, "/other/poll"},
		} {
			if got, ok := PluginRoute(bad.method, bad.path); ok || got != "" {
				t.Fatalf("PluginRoute(%s, %s) = (%q, %v), want false", bad.method, bad.path, got, ok)
			}
		}
	})

	t.Run("RequestLimits", func(t *testing.T) {
		b, r := RequestLimits([]byte("POST /claude-plugin/v1/poll HTTP/1.1\r\n"))
		if b != pluginBodyMost || r != pluginRequestMost {
			t.Fatalf("poll limits = (%d, %d)", b, r)
		}
		for _, ep := range []string{"permission", "elicitation"} {
			b, r := RequestLimits([]byte("POST /claude-plugin/v1/" + ep + " HTTP/1.1\r\n"))
			if b != pluginPermBodyMost || r != pluginPermRequestMost {
				t.Fatalf("%s limits = (%d, %d)", ep, b, r)
			}
		}
	})

	t.Run("ClampPollWait", func(t *testing.T) {
		if got := ClampPollWait(0); got != pluginPollMost {
			t.Fatalf("0ms -> %v", got)
		}
		if got := ClampPollWait(-5); got != pluginPollMost {
			t.Fatalf("-5ms -> %v", got)
		}
		if got := ClampPollWait(500); got != 500*time.Millisecond {
			t.Fatalf("500ms -> %v", got)
		}
		if got := ClampPollWait(60_000); got != pluginPollMost {
			t.Fatalf("60s -> %v", got)
		}
		for _, overflowMS := range []int64{18_446_744_073_710, math.MaxInt64, math.MinInt64} {
			if got := ClampPollWait(overflowMS); got != pluginPollMost {
				t.Fatalf("%dms -> %v, want %v", overflowMS, got, pluginPollMost)
			}
		}
	})

	t.Run("ParsePluginCaps", func(t *testing.T) {
		got := ParsePluginCaps([]string{"busy_input", "settings", "unknown"})
		want := PluginCaps{BusyInput: true, Settings: true}
		if got != want {
			t.Fatalf("ParsePluginCaps = %+v, want %+v", got, want)
		}
	})

	t.Run("NormalizeObservedEffort", func(t *testing.T) {
		in := PluginEffort{AtMS: 42, Level: "high"}
		if got := NormalizeObservedEffort(false, in, "auto", proto.EffortLevels); got != (PluginEffort{}) {
			t.Fatalf("non-desktop effort leaked: %+v", got)
		}
		if got := NormalizeObservedEffort(true, PluginEffort{AtMS: 42, Level: "auto"}, "auto", proto.EffortLevels); got.Level != "auto" || got.AtMS != 42 {
			t.Fatalf("auto effort cleared: %+v", got)
		}
		if got := NormalizeObservedEffort(true, PluginEffort{AtMS: 42, Level: "bogus", Reset: true}, "auto", proto.EffortLevels); got.Level != "" || !got.Reset || got.AtMS != 42 {
			t.Fatalf("unknown effort not sanitized: %+v", got)
		}
	})

	t.Run("ValidCompactionReport", func(t *testing.T) {
		for _, phase := range []string{"start", "end"} {
			for _, trig := range []string{"manual", "auto", "plugin", "precompute"} {
				if !ValidCompactionReport(phase, trig) {
					t.Fatalf("rejected valid (%s, %s)", phase, trig)
				}
			}
		}
		if ValidCompactionReport("later", "manual") || ValidCompactionReport("start", "guess") {
			t.Fatal("accepted invalid compaction report")
		}
	})

	t.Run("ClipReason", func(t *testing.T) {
		long := strings.Repeat("a", 80)
		if got := ClipReason(long); len(got) != 64 {
			t.Fatalf("ClipReason len = %d, want 64", len(got))
		}
		if got := ClipReason("short"); got != "short" {
			t.Fatalf("ClipReason(short) = %q", got)
		}
	})
}

func TestPeerSendRefusalAndHeldNoticeRules(t *testing.T) {
	ctx := context.Background()
	checkRefusal := func(name string, err error, wantCode string) {
		t.Helper()
		var se *SendError
		if !errors.As(err, &se) || se.Code() != wantCode {
			t.Fatalf("%s: err = %v, want code %q", name, err, wantCode)
		}
		if se.Message() == "" || se.Error() == "" {
			t.Fatalf("%s: empty SendError text", name)
		}
	}

	checkRefusal("empty socket", Send(ctx, Peer{}, "s1", "hi", ""), CodeUnsupported)
	pBadProto, ok := NewPeer(1, "/tmp/1.sock", 99, "")
	if !ok || pBadProto.Socket() != "/tmp/1.sock" {
		t.Fatalf("NewPeer failed: %+v %v", pBadProto, ok)
	}
	checkRefusal("bad protocol", Send(ctx, pBadProto, "s1", "hi", ""), CodeUnsupported)
	pBadPath, _ := NewPeer(1, "relative/not-usable", protocol, "")
	checkRefusal("unusable path", Send(ctx, pBadPath, "s1", "hi", ""), CodeUnsupported)

	// HeldCauseFromNotice & HeldNotice
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	lines := strings.Join([]string{
		`{"type":"system","content":"Held peer message — from someone (peer claims name: Other); did not attest its permission mode"}`,
		`{"type":"system","content":"Held peer message — from an unidentified session (peer claims name: Persona); did not attest its permission mode"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HeldSeen(path, 0) {
		t.Fatal("HeldSeen missed Persona notice")
	}
	if cause, ok := HeldNotice(path, 0); !ok || cause != dialogwire.HeldNoMode {
		t.Fatalf("HeldNotice = (%q, %v), want (%q, true)", cause, ok, dialogwire.HeldNoMode)
	}
	if got := heldCauseFromNotice("permission mode class doesn't match"); got != dialogwire.HeldMismatch {
		t.Fatalf("mismatch cause = %q", got)
	}
	if got := heldCauseFromNotice(`policy "crossSessionInbound"`); got != dialogwire.HeldSetting {
		t.Fatalf("setting cause = %q", got)
	}

	// Relay context round-trip
	held := dialogwire.HeldSend{From: "alice", FromSession: "sess-1"}
	rctx := WithRelayFrom(ctx, held, "macbook")
	if got := RelayFromOf(rctx); got != held {
		t.Fatalf("RelayFromOf = %+v, want %+v", got, held)
	}
	if got := RelayMachineOf(rctx); got != "macbook" {
		t.Fatalf("RelayMachineOf = %q, want macbook", got)
	}
}
