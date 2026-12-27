package agentexec

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestResolveLauncherListOutcomeCases(t *testing.T) {
	shellErr := errors.New("login shell failed")
	cases := []struct {
		name             string
		shellErr         error
		shellListMissing bool
		forced           bool
		hasOverlay       bool
		wantPartial      bool
		wantErr          bool
	}{
		{
			name:             "complete shell scan without overlays",
			shellErr:         nil,
			shellListMissing: false,
			forced:           false,
			hasOverlay:       false,
			wantPartial:      false,
			wantErr:          false,
		},
		{
			name:             "complete shell scan with overlays",
			shellErr:         nil,
			shellListMissing: false,
			forced:           false,
			hasOverlay:       true,
			wantPartial:      false,
			wantErr:          false,
		},
		{
			name:             "shell scan failed with overlay on ordinary read",
			shellErr:         shellErr,
			shellListMissing: true,
			forced:           false,
			hasOverlay:       true,
			wantPartial:      true,
			wantErr:          false,
		},
		{
			name:             "shell scan failed without overlay on ordinary read",
			shellErr:         shellErr,
			shellListMissing: true,
			forced:           false,
			hasOverlay:       false,
			wantPartial:      true,
			wantErr:          true,
		},
		{
			name:             "shell scan failed with overlay on forced refresh",
			shellErr:         shellErr,
			shellListMissing: true,
			forced:           true,
			hasOverlay:       true,
			wantPartial:      true,
			wantErr:          true,
		},
		{
			name:             "cold cache-only read without shell scan",
			shellErr:         nil,
			shellListMissing: true,
			forced:           false,
			hasOverlay:       true,
			wantPartial:      true,
			wantErr:          false,
		},
		{
			name:             "cold cache-only read without overlays",
			shellErr:         nil,
			shellListMissing: true,
			forced:           false,
			hasOverlay:       false,
			wantPartial:      true,
			wantErr:          false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			partial, err := ResolveLauncherListOutcome(tc.shellErr, tc.shellListMissing, tc.forced, tc.hasOverlay)
			if partial != tc.wantPartial {
				t.Fatalf("partial = %v, want %v", partial, tc.wantPartial)
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr=%v", err, tc.wantErr)
			}
			if tc.wantErr && !errors.Is(err, tc.shellErr) {
				t.Fatalf("err = %v, want %v", err, tc.shellErr)
			}
		})
	}
}

func TestLauncherListReplyWireCompatibility(t *testing.T) {
	complete := LauncherListReply{
		Launchers: TypedLaunchers([]proto.Launcher{{Name: "claude", Agent: "claude"}}, nil),
		Shell:     "zsh",
		RCFile:    "~/.zshrc",
		Partial:   false,
	}
	completeJSON, err := json.Marshal(complete)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(completeJSON), `"partial"`) {
		t.Fatalf("complete reply unexpectedly serialized partial key: %s", completeJSON)
	}

	partial := LauncherListReply{
		Launchers: TypedLaunchers([]proto.Launcher{{Name: "dsh", Agent: "dsh", Source: "dsh"}}, nil),
		Shell:     "bash",
		RCFile:    "~/.bashrc",
		Partial:   true,
	}
	partialJSON, err := json.Marshal(partial)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(partialJSON), `"partial":true`) {
		t.Fatalf("partial reply missing partial=true: %s", partialJSON)
	}
	var decoded LauncherListReply
	if err := json.Unmarshal(partialJSON, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.Partial || len(decoded.Launchers) != 1 || decoded.Launchers[0].Name != "dsh" {
		t.Fatalf("decoded partial reply = %+v", decoded)
	}

	// Legacy nodes omit "partial", which must decode as false.
	var legacy LauncherListReply
	if err := json.Unmarshal([]byte(`{"launchers":[{"name":"claude"}],"shell":"zsh","rc_file":"~/.zshrc"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Partial {
		t.Fatalf("legacy payload decoded Partial = true, want false")
	}
}

func TestLauncherListOutcomeProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		hasShellErr := rapid.Bool().Draw(rt, "hasShellErr")
		shellListMissing := rapid.Bool().Draw(rt, "shellListMissing")
		forced := rapid.Bool().Draw(rt, "forced")
		hasOverlay := rapid.Bool().Draw(rt, "hasOverlay")

		var shellErr error
		if hasShellErr {
			shellErr = errors.New("shell scan failed")
		}
		partial, outErr := ResolveLauncherListOutcome(shellErr, shellListMissing, forced, hasOverlay)

		if partial != (hasShellErr || shellListMissing) {
			rt.Fatalf("partial=%v want %v", partial, hasShellErr || shellListMissing)
		}
		switch {
		case !hasShellErr:
			if outErr != nil {
				rt.Fatalf("unexpected error %v without shellErr", outErr)
			}
		case forced:
			if !errors.Is(outErr, shellErr) {
				rt.Fatalf("forced refresh dropped shellErr: got %v", outErr)
			}
		case hasOverlay:
			if outErr != nil {
				rt.Fatalf("ordinary read with overlay kept shellErr: %v", outErr)
			}
		default:
			if !errors.Is(outErr, shellErr) {
				rt.Fatalf("ordinary read without overlay dropped shellErr: %v", outErr)
			}
		}

		// Wire round-trip invariant for LauncherListReply.
		nLaunchers := rapid.IntRange(0, 4).Draw(rt, "nLaunchers")
		in := make([]proto.Launcher, 0, nLaunchers)
		for range nLaunchers {
			name := rapid.StringMatching(`[a-z][a-z0-9-]{0,8}`).Draw(rt, "name")
			in = append(in, proto.Launcher{Name: name, Agent: "claude"})
		}
		reply := LauncherListReply{
			Launchers: TypedLaunchers(in, nil),
			Shell:     "zsh",
			RCFile:    "~/.zshrc",
			Partial:   partial,
		}
		raw, err := json.Marshal(reply)
		if err != nil {
			rt.Fatal(err)
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			rt.Fatal(err)
		}
		_, hasPartialKey := obj["partial"]
		if hasPartialKey != partial {
			rt.Fatalf("JSON partial key presence = %v, want %v (%s)", hasPartialKey, partial, raw)
		}
		var roundTrip LauncherListReply
		if err := json.Unmarshal(raw, &roundTrip); err != nil {
			rt.Fatal(err)
		}
		if roundTrip.Partial != partial || roundTrip.Launchers == nil {
			rt.Fatalf("round-trip = %+v, want partial=%v non-nil launchers", roundTrip, partial)
		}
		// Deleting "partial" simulates an older node and must always decode as false.
		delete(obj, "partial")
		legacyRaw, err := json.Marshal(obj)
		if err != nil {
			rt.Fatal(err)
		}
		var legacy LauncherListReply
		if err := json.Unmarshal(legacyRaw, &legacy); err != nil {
			rt.Fatal(err)
		}
		if legacy.Partial {
			rt.Fatalf("legacy payload decoded partial=true: %s", legacyRaw)
		}
	})
}
