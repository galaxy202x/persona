package agyprofiletest_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Off-limits secret paths (including managed Antigravity profile directories and ~/.ssh)
// must answer machine_file_boundary over RPC so the hub returns 403 Forbidden instead of 502 (#45523).
func TestFileReadRPCsAnswerBoundaryForOffLimitsPaths(t *testing.T) {
	home := t.TempDir()
	profileSecret := filepath.Join(home, ".persona", "agy-profiles", "oauth", "home", ".gemini", "antigravity-cli", "antigravity-oauth-token-unified")
	if err := os.MkdirAll(filepath.Dir(profileSecret), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profileSecret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	sshKey := filepath.Join(home, ".ssh", "id_rsa")
	if err := os.MkdirAll(filepath.Dir(sshKey), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sshKey, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	hub, cleanup := startNodePeer(t, home)
	defer cleanup()

	for _, path := range []string{profileSecret, sshKey} {
		cases := []struct {
			method string
			params any
		}{
			{"file.read", map[string]any{"path": path}},
			{"file.chunk", proto.FileChunkRequest{Path: path}},
			{"file.thumb", proto.FileThumbRequest{Path: path}},
			{"file.convert", proto.FileConvertRequest{Path: path, To: "pdf"}},
		}
		for _, tc := range cases {
			var out any
			err := hub.Call(t.Context(), tc.method, tc.params, &out)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != proto.CodeMachineFileBoundary {
				t.Errorf("%s on off-limits %s: got %#v, want rpc.Error code %s", tc.method, path, err, proto.CodeMachineFileBoundary)
			}
		}
	}
}
