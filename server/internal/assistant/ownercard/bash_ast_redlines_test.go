package ownercard

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"pgregory.net/rapid"
)

func TestBashASTGitAndGoRedlinesNotBypassed(t *testing.T) {
	cases := []struct {
		name      string
		command   string
		wantOwner bool
		wantClass proto.DecisionClass
	}{
		// Destructive git push flags missed by gitPushWordsRiskText.
		{
			name:      "redline_git_push_mirror",
			command:   `git push --mirror origin`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_prune",
			command:   `git push --prune origin refs/heads/*:refs/heads/*`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_push_mirror_with_untrusted_env",
			command:   `FOO=bar git push --mirror origin`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},

		// Bundled short flags on git checkout / switch and --discard-changes.
		{
			name:      "redline_git_checkout_bundled_force",
			command:   `git checkout -fb feat/new main`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_switch_bundled_force",
			command:   `git switch -fc feat/new main`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_switch_discard_changes",
			command:   `git switch --discard-changes main`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},

		// git notes remove/prune preceded by --ref.
		{
			name:      "redline_git_notes_ref_eq_remove",
			command:   `git notes --ref=reviews remove HEAD`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "redline_git_notes_ref_separate_prune",
			command:   `git notes --ref reviews prune`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},

		// Bundled -x on git rebase executes arbitrary commands.
		{
			name:      "fail_closed_git_rebase_bundled_ix_delete",
			command:   `git rebase -ix "./delete_old.sh" main`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_git_rebase_bundled_mx_send",
			command:   `git rebase -mx "./send_notify.sh" main`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},

		// git grep -O / --open-files-in-pager executes arbitrary commands.
		{
			name:      "fail_closed_git_grep_short_O_delete",
			command:   `git grep -O "./delete_runner.sh" needle`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_git_grep_bundled_iO_send",
			command:   `git grep -iO "./send_runner.sh" needle`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},
		{
			name:      "fail_closed_git_grep_long_open_files_in_pager",
			command:   `git grep --open-files-in-pager="./delete_runner.sh" needle`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_git_grep_long_open_files_in_pager_separate",
			command:   `git grep --open-files-in-pager "./send_runner.sh" needle`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},

		// go vet -vettool executes an arbitrary binary.
		{
			name:      "fail_closed_go_vet_vettool_eq",
			command:   `go vet -vettool=./delete_analyzer ./...`,
			wantOwner: true,
			wantClass: proto.DecisionIrreversible,
		},
		{
			name:      "fail_closed_go_vet_double_dash_vettool_separate",
			command:   `go vet --vettool ./send_analyzer ./...`,
			wantOwner: true,
			wantClass: proto.DecisionOutward,
		},

		// Benign sibling commands remain supervisor-safe (no false escalations).
		{
			name:      "benign_git_diff_orderfile_O_stays_safe",
			command:   `git diff -O orderfile.txt -- delete.go`,
			wantOwner: false,
			wantClass: "",
		},
		{
			name:      "benign_git_notes_ref_add_stays_safe",
			command:   `git notes --ref=reviews add -m "Update comments"`,
			wantOwner: false,
			wantClass: "",
		},
		{
			name:      "benign_git_grep_pattern_after_dashdash_stays_safe",
			command:   `git grep -- -O delete`,
			wantOwner: false,
			wantClass: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]string{"command": tc.command})
			if err != nil {
				t.Fatalf("marshal command: %v", err)
			}
			ix := proto.Interaction{
				Kind:      proto.IxPermission,
				ToolName:  "Bash",
				ToolInput: raw,
			}
			why := Approval(ix)
			cls := PermissionClass(ix)
			if (why != "") != tc.wantOwner {
				t.Errorf("Approval(%q) = %q (owner=%v), want owner=%v", tc.command, why, why != "", tc.wantOwner)
			}
			if cls != tc.wantClass {
				t.Errorf("PermissionClass(%q) = %q, want %q", tc.command, cls, tc.wantClass)
			}
			if (why != "") != cls.Valid() {
				t.Errorf("Approval/PermissionClass diverged: Approval=%q PermissionClass=%q", why, cls)
			}

			screenIx := proto.Interaction{
				Kind: proto.IxScreen,
				Dialog: &screen.Dialog{
					Question: "Proceed?",
					Command:  tc.command,
					Options:  []screen.Option{{Key: "1", Label: "Yes"}, {Key: "2", Label: "No"}},
				},
			}
			sWhy := Screen(screenIx)
			sCls := ScreenClass(screenIx)
			if (sWhy != "") != tc.wantOwner || sCls != tc.wantClass {
				t.Errorf("Screen(%q) = (%q, %q), want (owner=%v, %q)", tc.command, sWhy, sCls, tc.wantOwner, tc.wantClass)
			}
		})
	}
}

func TestBashASTGitAndGoRedlinesRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		prefix := rapid.SampledFrom([]string{
			"",
			"git status && ",
			"FOO=bar ",
			"git -C /repo ",
		}).Draw(t, "prefix")
		kind := rapid.SampledFrom([]string{
			"push_mirror",
			"push_prune",
			"checkout_bundled_f",
			"switch_discard",
			"notes_ref_remove",
			"rebase_bundled_x",
			"grep_bundled_O",
			"go_vet_vettool",
		}).Draw(t, "kind")
		branch := rapid.StringMatching(`[a-z]{3,8}`).Draw(t, "branch")

		var cmd string
		wantClass := proto.DecisionIrreversible
		switch kind {
		case "push_mirror":
			cmd = fmt.Sprintf("git push --mirror %s", branch)
		case "push_prune":
			cmd = fmt.Sprintf("git push --prune %s", branch)
		case "checkout_bundled_f":
			flag := rapid.SampledFrom([]string{"-fq", "-qf", "-fb"}).Draw(t, "flag")
			cmd = fmt.Sprintf("git checkout %s %s", flag, branch)
		case "switch_discard":
			cmd = fmt.Sprintf("git switch --discard-changes %s", branch)
		case "notes_ref_remove":
			op := rapid.SampledFrom([]string{"remove", "prune"}).Draw(t, "op")
			cmd = fmt.Sprintf("git notes --ref=%s %s HEAD", branch, op)
		case "rebase_bundled_x":
			flag := rapid.SampledFrom([]string{"-ix", "-mx", "-rx", "-qx", "-kx"}).Draw(t, "flag")
			cmd = fmt.Sprintf("git rebase %s ./delete_%s.sh main", flag, branch)
		case "grep_bundled_O":
			flag := rapid.SampledFrom([]string{"-O", "-iO", "-nO", "--open-files-in-pager"}).Draw(t, "flag")
			cmd = fmt.Sprintf("git grep %s ./send_%s.sh needle", flag, branch)
			wantClass = proto.DecisionOutward
		case "go_vet_vettool":
			flag := rapid.SampledFrom([]string{"-vettool", "--vettool"}).Draw(t, "flag")
			cmd = fmt.Sprintf("go vet %s ./delete_%s ./...", flag, branch)
		}
		if prefix == "git -C /repo " {
			if kind == "go_vet_vettool" {
				prefix = "CGO_ENABLED=0 "
			} else {
				cmd = "git -C /repo " + cmd[4:]
				prefix = ""
			}
		}
		full := prefix + cmd
		raw, _ := json.Marshal(map[string]string{"command": full})
		ix := proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: raw}
		why := Approval(ix)
		cls := PermissionClass(ix)
		if why == "" || cls != wantClass {
			t.Fatalf("command %q escaped owner gate: Approval=%q PermissionClass=%q (want %q)", full, why, cls, wantClass)
		}
	})
}
