package cmdrules

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCommandGateTildePathGlob(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(home, "workspace")
	prod := filepath.Join(home, "prod")
	binDir := filepath.Join(home, "bin")
	realBin := filepath.Join(home, "realbin")
	for _, dir := range []string{workspace, prod, binDir, realBin} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(workspace, "ok.txt"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prod, "db.sqlite"), []byte("prod\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mockRm := filepath.Join(realBin, "rm")
	if err := os.WriteFile(mockRm, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mockRm, filepath.Join(binDir, "del")); err != nil {
		t.Fatal(err)
	}

	wsGlob := filepath.ToSlash(workspace) + "/**"
	prodGlob := filepath.ToSlash(prod) + "/**"
	homeGlob := filepath.ToSlash(home) + "/**"

	t.Run("allow_path_glob_rejects_tilde_escape_outside_workspace", func(t *testing.T) {
		allowRules := []proto.CommandGateRule{
			{Name: "allow-ws-rm", Executable: "rm", PathGlob: wsGlob, Action: proto.CommandGateActionAllow},
			{Name: "allow-ws-cp", Executable: "cp", PathGlob: wsGlob, Action: proto.CommandGateActionAllow},
			{Name: "allow-ws-cat", Executable: "cat", PathGlob: wsGlob, Action: proto.CommandGateActionAllow},
			{Name: "allow-ws-any", Regex: `^~/`, PathGlob: wsGlob, Action: proto.CommandGateActionAllow},
		}

		// Legitimate tilde path pointing inside the allowed workspace stays allowed.
		got, ok := matchCommandGateRules(allowRules, commandGateRuleRequest{
			rawCommand:     "cat ~/workspace/ok.txt",
			cwd:            workspace,
			home:           home,
			permissionMode: proto.ModeDefault,
			allowEligible:  true,
		})
		if !ok || got.action != proto.CommandGateActionAllow {
			t.Fatalf("cat ~/workspace/ok.txt: got (%+v, %v), want allow", got, ok)
		}

		// Tilde paths pointing outside the allowed workspace or to another user must never be allowed.
		for _, cmd := range []string{
			"rm -rf ~/prod/db.sqlite",
			"rm -rf ~",
			"cp --target-directory=~/prod ok.txt",
			"cat ~root/.ssh/id_rsa",
			"cat ok.txt > ~root/.ssh/authorized_keys",
			"~/prod/evil.sh",
		} {
			if got, ok := matchCommandGateRules(allowRules, commandGateRuleRequest{
				rawCommand:     cmd,
				cwd:            workspace,
				home:           home,
				permissionMode: proto.ModeDefault,
				allowEligible:  true,
			}); ok {
				t.Fatalf("allow rule must reject %q outside %s, got %+v", cmd, wsGlob, got)
			}
		}
	})

	t.Run("tightening_path_glob_catches_tilde_args_and_redirs", func(t *testing.T) {
		denyProd := []proto.CommandGateRule{
			{Name: "deny-prod", PathGlob: prodGlob, Action: proto.CommandGateActionDeny, Reason: "prod protected"},
		}
		for _, cmd := range []string{
			"rm -rf ~/prod/db.sqlite",
			"cat ~/prod/db.sqlite",
			"cp --target-directory=~/prod ok.txt",
			"echo x > ~/prod/config",
			`echo x > ~/prod/"$FILE"`,
			`cat ~/prod/"$FILE"`,
		} {
			got, ok := matchCommandGateRules(denyProd, commandGateRuleRequest{
				rawCommand:     cmd,
				cwd:            workspace,
				home:           home,
				permissionMode: proto.ModeDefault,
				allowEligible:  true,
			})
			if !ok || got.action != proto.CommandGateActionDeny || got.rule.Name != "deny-prod" {
				t.Fatalf("deny prod for %q: got (%+v, %v), want exact deny", cmd, got, ok)
			}
		}

		denyHome := []proto.CommandGateRule{
			{Name: "deny-home", PathGlob: homeGlob, Action: proto.CommandGateActionDeny, Reason: "home protected"},
		}
		got, ok := matchCommandGateRules(denyHome, commandGateRuleRequest{
			rawCommand:     "ls ~",
			cwd:            "/tmp",
			home:           home,
			permissionMode: proto.ModeDefault,
			allowEligible:  true,
		})
		if !ok || got.action != proto.CommandGateActionDeny {
			t.Fatalf("deny home for `ls ~`: got (%+v, %v), want exact deny", got, ok)
		}

		// Unresolvable ~otheruser paths conservatively require confirmation on tightening path_glob rules.
		for _, cmd := range []string{
			"cat ~root/secret",
			"echo x > ~root/secret",
			"cp --target-directory=~root/dir ok.txt",
		} {
			got, ok := matchCommandGateRules(denyProd, commandGateRuleRequest{
				rawCommand:     cmd,
				cwd:            workspace,
				home:           home,
				permissionMode: proto.ModeDefault,
				allowEligible:  true,
			})
			if !ok || got.action != proto.CommandGateActionConfirm || !got.conservative {
				t.Fatalf("unresolvable tilde %q: got (%+v, %v), want conservative confirm", cmd, got, ok)
			}
		}
	})

	t.Run("tightening_executable_resolves_tilde_symlink_alias", func(t *testing.T) {
		denyRm := []proto.CommandGateRule{
			{Name: "deny-rm", Executable: "/bin/rm", Action: proto.CommandGateActionDeny, Reason: "rm blocked"},
		}
		got, ok := matchCommandGateRules(denyRm, commandGateRuleRequest{
			rawCommand:     "~/bin/del -rf /tmp/x",
			cwd:            workspace,
			home:           home,
			permissionMode: proto.ModeDefault,
			allowEligible:  true,
		})
		if !ok || got.action != proto.CommandGateActionDeny {
			t.Fatalf("tilde symlink alias `~/bin/del`: got (%+v, %v), want exact deny", got, ok)
		}
	})
}
