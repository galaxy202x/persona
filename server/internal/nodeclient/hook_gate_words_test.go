package nodeclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func bashPreToolInput(command string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       "Bash",
		"tool_input":      map[string]any{"command": command},
	})
	return b
}

func TestMentionsGateWordLineContinuationsAndCompoundVarRefs(t *testing.T) {
	const words = "cua-driver,op,ol"

	mustMatch := []struct {
		name string
		cmd  string
		cua  bool
	}{
		{"subshell_op_line_cont", "(o\\\np vault list)", false},
		{"subshell_op_crlf_line_cont", "(o\\\r\np vault list)", false},
		{"brace_op_line_cont", "{ o\\\np item get Secret; }", false},
		{"heredoc_op_line_cont", "sh <<EOF\no\\\np vault list\nEOF", false},
		{"dquoted_op_subshell_line_cont", "(\"o\\\np\" vault list)", false},
		{"subshell_cua_line_cont", "(cua-\\\ndriver call click '{}')", true},
		{"brace_cua_line_cont", "{ cua-\\\ndriver call click '{}'; }", true},
		{"heredoc_cua_line_cont", "sh <<EOF\ncua-\\\ndriver call click '{}'\nEOF", true},
		{"compound_after_subshell_cua_line_cont", "(true) && cua-\\\ndriver call click '{}'", true},
		{"subshell_ol_line_cont", "(o\\\nl GET /me)", false},
		{"subshell_var_op", "($OP vault list)", false},
		{"subshell_braced_var_op", "(${OP} vault list)", false},
		{"brace_var_ol", "{ $OL GET /me; }", false},
		{"heredoc_var_op", "sh <<EOF\n$OP vault list\nEOF", false},
		{"compound_var_op", "(true) && $OP vault list", false},
		{"line_cont_var_op", "$O\\\nP vault list", false},
		{"line_cont_braced_var_op", "${O\\\nP} vault list", false},
		{"default_expansion_var_op", "(${OP:-fallback} vault list)", false},
	}
	for _, tc := range mustMatch {
		t.Run(tc.name, func(t *testing.T) {
			in := bashPreToolInput(tc.cmd)
			if !mentionsGateWord(in, words) {
				t.Errorf("mentionsGateWord(%q, %q) = false, want true", tc.cmd, words)
			}
			if tc.cua && !runsCua(in) {
				t.Errorf("runsCua(%q) = false, want true", tc.cmd)
			}
		})
	}

	mustNotMatch := []struct {
		name string
		cmd  string
	}{
		{"plain_uppercase_op", "(echo OP)"},
		{"prefix_var_open", "($OPEN file.txt)"},
		{"braced_suffix_var", "(${OL_BIN} GET /me)"},
		{"underscore_var", "{ $OP_VERSION; }"},
		{"subshell_open", "(open README.md)"},
		{"subshell_ls", "{ ls -la; }"},
	}
	for _, tc := range mustNotMatch {
		t.Run("negative_"+tc.name, func(t *testing.T) {
			in := bashPreToolInput(tc.cmd)
			if mentionsGateWord(in, words) {
				t.Errorf("mentionsGateWord(%q, %q) = true, want false", tc.cmd, words)
			}
		})
	}
}

func TestRunHookGateWordsForwardsLineContinuationAndCompoundVarRef(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_MAIN_WRITE_BOUNDARY", "")
	t.Setenv(DispatchReadonlyEnv, "")

	sock := SocketPath()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen %s: %v", sock, err)
	}
	defer ln.Close()

	const denyOut = `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"blocked by node gate"}}`
	cases := []struct {
		name string
		args []string
		cmd  string
	}{
		{"gate_words_subshell_cua_cont", []string{GateWordsFlag, "cua-driver,op,ol"}, "(cua-\\\ndriver call click '{}')"},
		{"cua_only_heredoc_cua_cont", []string{CuaOnlyFlag}, "sh <<EOF\ncua-\\\ndriver call click '{}'\nEOF"},
		{"gate_words_subshell_var_op", []string{GateWordsFlag, "cua-driver,op,ol"}, "($OP vault list)"},
	}

	done := make(chan error, 1)
	go func() {
		for range cases {
			conn, err := ln.Accept()
			if err != nil {
				done <- err
				return
			}
			var req Request
			if err := json.NewDecoder(conn).Decode(&req); err != nil {
				conn.Close()
				done <- err
				return
			}
			_, err = fmt.Fprintln(conn, `{"ok":true,"output":`+denyOut+`}`)
			conn.Close()
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, tc := range cases {
		var out bytes.Buffer
		RunHook(ctx, tc.args, bytes.NewReader(bashPreToolInput(tc.cmd)), &out)
		if got := strings.TrimSpace(out.String()); got != denyOut {
			t.Fatalf("%s: RunHook(%v, %q) = %q, want %q (socket=%s)", tc.name, tc.args, tc.cmd, got, denyOut, filepath.Base(sock))
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRapidMentionsGateWordLineContinuationsAndVarRefs(t *testing.T) {
	if testing.Short() {
		t.Skip("property test skipped in -short mode")
	}
	const words = "cua-driver,op,ol"
	gateWords := []string{"cua-driver", "op", "ol"}
	varWords := []string{"op", "ol"}
	conts := []string{"\\\n", "\\\r\n"}
	wrappers := []func(string) string{
		func(c string) string { return c },
		func(c string) string { return "(" + c + ")" },
		func(c string) string { return "{ " + c + "; }" },
		func(c string) string { return "sh <<EOF\n" + c + "\nEOF" },
		func(c string) string { return "(true) && " + c },
	}

	rapid.Check(t, func(t *rapid.T) {
		word := rapid.SampledFrom(gateWords).Draw(t, "word")
		splitAt := rapid.IntRange(1, len(word)-1).Draw(t, "splitAt")
		cont := rapid.SampledFrom(conts).Draw(t, "cont")
		wrap := wrappers[rapid.IntRange(0, len(wrappers)-1).Draw(t, "wrap")]
		quoted := rapid.Bool().Draw(t, "dquote")

		token := word[:splitAt] + cont + word[splitAt:]
		if quoted {
			token = `"` + token + `"`
		}
		cmd := wrap(token + " arg1")
		if !mentionsGateWord(bashPreToolInput(cmd), words) {
			t.Fatalf("line-continued gate word %q missed in %q", word, cmd)
		}
		if word == "cua-driver" && !runsCua(bashPreToolInput(cmd)) {
			t.Fatalf("line-continued cua-driver missed in %q", cmd)
		}

		vw := rapid.SampledFrom(varWords).Draw(t, "varWord")
		var sb strings.Builder
		for i := range len(vw) {
			ch := vw[i]
			if rapid.Bool().Draw(t, fmt.Sprintf("upper_%d", i)) {
				ch = strings.ToUpper(string(ch))[0]
			}
			sb.WriteByte(ch)
		}
		cased := sb.String()
		if rapid.Bool().Draw(t, "varCont") {
			cased = cased[:1] + cont + cased[1:]
		}
		var expr string
		switch rapid.IntRange(0, 2).Draw(t, "varForm") {
		case 0:
			expr = "$" + cased
		case 1:
			expr = "${" + cased + "}"
		default:
			expr = "${" + cased + ":-fallback}"
		}
		varCmd := wrap(expr + " arg1")
		if !mentionsGateWord(bashPreToolInput(varCmd), words) {
			t.Fatalf("var-ref gate word %q missed in %q", vw, varCmd)
		}

		// Extended variable names must not false-match.
		suffix := rapid.StringMatching(`[A-Za-z0-9_]{1,6}`).Draw(t, "suffix")
		negCmd := wrap("${" + strings.ToUpper(vw) + "_" + suffix + "} arg1")
		if mentionsGateWord(bashPreToolInput(negCmd), words) {
			t.Fatalf("extended var ref %q falsely matched gate words", negCmd)
		}
	})
}
