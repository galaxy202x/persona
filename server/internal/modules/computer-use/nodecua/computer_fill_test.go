package nodecua

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

const (
	computerFillUser = `synthetic-user "q" \ é` // a value JSON must escape, to see it written and hidden in escaped form
	computerFillApp  = "com.example.signin"
)

// computerFillTest is a resident node with staged values and a cua-driver that keeps every call (calls.log: the tool,
// then its input on the next line) and answers as Cua Driver does: run_steps with the element its last step acted on
// ([2] in window 7 of pid 42) and its input echoed (as an observe read shows a field's value), get_window_state with
// element 2 as mode says: "secure" a password field holding text, "plain" a text field showing the probe, "flip"
// secure on the first read and plain after. Input with fail-step fails as Cua Driver does, saying the input.
func computerFillTest(t *testing.T, mode string, values ...string) (string, proto.ComputerSecretFill) {
	t.Helper()
	mem := computerFillMemory
	computerFillMemory = nodekit.NewFillMemory()
	t.Cleanup(func() { computerFillMemory = mem })
	// Stage the synthetic values through the injected ticket taker (the core secret stage's role), one use like the
	// real stage: startComputerFill takes the ticket once and stop zeroes the returned bytes.
	ticket := "test-fill-ticket-" + t.Name()
	raw := make([][]byte, 0, len(values))
	for _, v := range values {
		raw = append(raw, []byte(v))
	}
	consumed := false
	oldTaker := fillTaker
	SetFillTaker(func(got string) [][]byte {
		if got != ticket || consumed {
			return nil
		}
		consumed = true
		return raw
	})
	t.Cleanup(func() { SetFillTaker(oldTaker) })
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mode"), []byte(mode), 0o644); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
d="` + dir + `"
case "$1" in
status) echo "Cua Driver daemon is running"; exit 0 ;;
call) tool="$4"; input=$(cat); printf '%s\n%s\n' "$tool" "$input" >> "$d/calls.log"
  case "$input" in *fail-step*) printf 'step 1 failed: %s\n' "$input" >&2; exit 3 ;; esac
  case "$tool" in
  get_window_state)
    n=$(cat "$d/reads" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$d/reads"; mode=$(cat "$d/mode")
    if [ "$mode" = read-fail ] && [ $n -gt 1 ]; then
      printf 'window state unavailable\n' >&2; exit 2
    fi
    if [ "$mode" = secure ] || { { [ "$mode" = flip ] || [ "$mode" = read-fail ]; } && [ $n -eq 1 ]; }; then
      el='{"element_index": 2, "element_token": "s00000001:2", "role": "AXTextField", "value": "", "value_description": "contains secure text"}'
    else
      el='{"element_index": 2, "element_token": "s00000001:2", "role": "AXTextField", "value": "x"}'
    fi
    printf '{"snapshot_id": "s00000001", "elements": [{"element_index": 1, "element_token": "s00000001:1", "role": "AXTextField", "value": ""}, %s]}\n' "$el" ;;
  *) printf '{"ok": true, "executed": 1, "failed_step": null, "steps": [{"index": 0, "ok": true, "tool": "t", "target": {"element": "[2] AXTextField \\"\\"", "window": {"pid": 42, "window_id": 7}}}], "observe": %s}\n' "$input" ;;
  esac ;;
esac
`
	bin := filepath.Join(dir, "cua-driver")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cuaBin = func() string { return bin }
	t.Cleanup(func() { cuaBin = findCua })
	sec := proto.ComputerSecretFill{Ticket: ticket, App: computerFillApp, Items: []proto.BrowserSecretItem{
		{Ref: "op://Personal/Example Login/username", Kind: proto.SecretKindText},
		{Ref: "op://Personal/Example Login/password", Kind: proto.SecretKindConcealed},
		{Ref: "op://Personal/Example Login/one-time password", Kind: proto.SecretKindOTP},
	}[:len(values)]}
	return dir, sec
}

// fakeCuaCall is one call the fake cua-driver got.
type fakeCuaCall struct {
	tool  string
	input string
	args  map[string]any
}

func fakeCuaCalls(t *testing.T, dir string) []fakeCuaCall {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "calls.log"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	var out []fakeCuaCall
	for i := 0; i+1 < len(lines); i += 2 {
		c := fakeCuaCall{tool: lines[i], input: lines[i+1]}
		if err := json.Unmarshal([]byte(c.input), &c.args); err != nil {
			t.Fatalf("Cua Driver's input does not read: %v: %s", err, c.input)
		}
		out = append(out, c)
	}
	return out
}

// stepArgs is the arguments of step i of a run_steps call, whichever way it is written.
func stepArgs(c fakeCuaCall, i int, tool string) map[string]any {
	steps, _ := c.args["steps"].([]any)
	if i >= len(steps) {
		return nil
	}
	step, _ := steps[i].(map[string]any)
	if a, ok := step[tool].(map[string]any); ok {
		return a
	}
	if step["tool"] == tool {
		a, _ := step["args"].(map[string]any)
		return a
	}
	return nil
}

func computerFillParams(t *testing.T, sec proto.ComputerSecretFill, args string) json.RawMessage {
	t.Helper()
	s, _ := json.Marshal(sec)
	return json.RawMessage(`{"session": "persona-c1", "tool": "run_steps", "secrets": ` + string(s) + `, "args": ` + args + `}`)
}

const computerFillSteps = `{"app": "com.example.signin", "steps": [
	{"type_text": {"role": "textfield", "name": "Username", "secret": "op://Personal/Example Login/username"}},
	{"tool": "set_value", "args": {"role": "textfield", "name": "Password", "secret": "op://Personal/Example Login/password"}},
	{"type_text": {"role": "textfield", "name": "Code", "secret": "op://Personal/Example Login/one-time password"}},
	{"click": {"role": "button", "name": "Sign In"}, "expect": [{"text": "Welcome"}]},
	{"press_key": {"key": "return"}}], "observe": {}}`

// The password goes only into the field its probe proved to be a password field, by that element's token, after the
// probe is deleted; the steps around it run in their own run_steps, observe with the last.
func TestComputerFillPutsValuesOnlyIntoCuaDriversInput(t *testing.T) {
	dir, sec := computerFillTest(t, "secure", computerFillUser, fillTestPassword, fillTestOTP)
	res, err := computerCall(context.Background(), computerFillParams(t, sec, computerFillSteps))
	if err != nil {
		t.Fatal(err)
	}
	calls := fakeCuaCalls(t, dir)
	var tools []string
	for _, c := range calls {
		tools = append(tools, c.tool)
	}
	if strings.Join(tools, " ") != "run_steps run_steps get_window_state run_steps run_steps get_window_state run_steps" {
		t.Fatalf("calls: %v", tools)
	}
	code, _ := nodekit.CurrentCode([]byte(fillTestOTP), time.Now())
	if a := stepArgs(calls[0], 0, "type_text"); a["text"] != computerFillUser || calls[0].args["app"] != computerFillApp || calls[0].args["session"] != "persona-c1" || calls[0].args["observe"] != nil {
		t.Fatalf("the user name's run: %s", calls[0].input)
	}
	if a := stepArgs(calls[1], 0, "type_text"); a["text"] != fillProbe || a["role"] != "textfield" || a["name"] != "Password" {
		t.Fatalf("the probe: %s", calls[1].input)
	}
	if calls[2].args["pid"] != float64(42) || calls[2].args["window_id"] != float64(7) || calls[2].args["tree_format"] != "elements" {
		t.Fatalf("the read: %s", calls[2].input)
	}
	if a := stepArgs(calls[3], 0, "press_key"); a["element_token"] != "s00000001:2" || a["key"] != "delete" {
		t.Fatalf("the probe deleted: %s", calls[3].input)
	}
	if a := stepArgs(calls[4], 0, "set_value"); a["element_token"] != "s00000001:2" || a["value"] != fillTestPassword || a["role"] != nil {
		t.Fatalf("the password by the probed element's token: %s", calls[4].input)
	}
	if a := stepArgs(calls[6], 0, "type_text"); a["text"] != code || calls[6].args["observe"] == nil || stepArgs(calls[6], 1, "click") == nil {
		t.Fatalf("the code and the rest, with observe: %s", calls[6].input)
	}
	for i, c := range calls {
		if i != 4 && strings.Contains(c.input, fillTestPassword) {
			t.Fatalf("call %d (%s) holds the password: %s", i, c.tool, c.input)
		}
		if strings.Contains(c.input, "secret") || strings.Contains(c.input, "op://") || strings.Contains(c.input, "otpauth") {
			t.Fatalf("a reference or the one-time password's secret reached Cua Driver: %s", c.input)
		}
	}
	out := string(res.Output) + res.Text
	for _, v := range []string{"synthetic-user", fillTestPassword, code, "GEZDGNBV"} {
		if strings.Contains(out, v) {
			t.Fatalf("%q in the answer: %s", v, out)
		}
	}
	var runs struct {
		Runs []json.RawMessage `json:"runs"`
	}
	if !json.Valid(res.Output) || json.Unmarshal(res.Output, &runs) != nil || len(runs.Runs) != 3 || !strings.Contains(out, "***") {
		t.Fatalf("the answer: each run's JSON, scrubbed: %s", out)
	}
	// The conversation's next computer results stay scrubbed (a computer_state that reads the field).
	res, err = computerCall(context.Background(), json.RawMessage(`{"session": "persona-c1", "tool": "list_windows", "args": {"note": `+
		string(fillJSONString([]byte(computerFillUser)))+`}}`))
	if err != nil || strings.Contains(string(res.Output)+res.Text, "synthetic-user") {
		t.Fatalf("a later read shows the value: %s %v", res.Output, err)
	}
	// Another conversation's are not touched.
	res, _ = computerCall(context.Background(), json.RawMessage(`{"session": "persona-c2", "tool": "list_windows", "args": {"note": "synthetic-user"}}`))
	if !strings.Contains(string(res.Output), "synthetic-user") {
		t.Fatalf("another conversation's result was scrubbed: %s", res.Output)
	}
}

// A field that shows the probe is no password field: the probe is deleted, the password never sent, nothing after runs.
func TestComputerFillProbeKeepsThePasswordOutOfATextField(t *testing.T) {
	dir, sec := computerFillTest(t, "plain", computerFillUser, fillTestPassword)
	_, err := computerCall(context.Background(), computerFillParams(t, sec, `{"app": "com.example.signin", "steps": [
		{"type_text": {"role": "textfield", "name": "Username", "secret": "op://Personal/Example Login/username"}},
		{"type_text": {"role": "textfield", "name": "Username", "secret": "op://Personal/Example Login/password"}},
		{"click": {"role": "button", "name": "Sign In"}}]}`))
	if err == nil || !strings.Contains(err.Error(), "not a password field") || !strings.Contains(err.Error(), "nothing after it ran") {
		t.Fatalf("want the stop at the probe: %v", err)
	}
	calls := fakeCuaCalls(t, dir)
	var tools []string
	for _, c := range calls {
		tools = append(tools, c.tool)
		if strings.Contains(c.input, fillTestPassword) {
			t.Fatalf("the password was sent to Cua Driver (%s): %s", c.tool, c.input)
		}
	}
	if strings.Join(tools, " ") != "run_steps run_steps get_window_state run_steps" || stepArgs(calls[3], 0, "press_key")["key"] != "delete" {
		t.Fatalf("user name, probe, read, probe deleted; nothing more: %v", tools)
	}
	if strings.Contains(err.Error(), fillTestPassword) || strings.Contains(err.Error(), "synthetic-user") {
		t.Fatalf("a value in the error: %v", err)
	}
}

// A password that can be read back after the fill (the field changed between the probe and the fill) is emptied and
// the call stops there.
func TestComputerFillEmptiesAFieldThatShowsThePassword(t *testing.T) {
	dir, sec := computerFillTest(t, "flip", computerFillUser, fillTestPassword)
	_, err := computerCall(context.Background(), computerFillParams(t, sec, `{"app": "com.example.signin", "steps": [
		{"set_value": {"role": "textfield", "name": "Password", "secret": "op://Personal/Example Login/password"}},
		{"click": {"role": "button", "name": "Sign In"}}]}`))
	if err == nil || !strings.Contains(err.Error(), "emptied the field") {
		t.Fatalf("want the stop after the fill: %v", err)
	}
	calls := fakeCuaCalls(t, dir)
	last := calls[len(calls)-1]
	if a := stepArgs(last, 0, "set_value"); last.tool != "run_steps" || a["element_token"] != "s00000001:2" || a["value"] != "" {
		t.Fatalf("the field emptied last: %s", last.input)
	}
	for _, c := range calls {
		if stepArgs(c, 0, "click") != nil {
			t.Fatal("the steps after the password ran")
		}
	}
}

// When the post-fill get_window_state read fails, Persona still empties the probed password field using its known token.
func TestComputerFillEmptiesFieldWhenPostFillReadFails(t *testing.T) {
	dir, sec := computerFillTest(t, "read-fail", computerFillUser, fillTestPassword)
	_, err := computerCall(context.Background(), computerFillParams(t, sec, `{"app": "com.example.signin", "steps": [
		{"set_value": {"role": "textfield", "name": "Password", "secret": "op://Personal/Example Login/password"}},
		{"click": {"role": "button", "name": "Sign In"}}]}`))
	if err == nil || !strings.Contains(err.Error(), "emptied the field") {
		t.Fatalf("want the stop after the fill: %v", err)
	}
	calls := fakeCuaCalls(t, dir)
	last := calls[len(calls)-1]
	if a := stepArgs(last, 0, "set_value"); last.tool != "run_steps" || a["element_token"] != "s00000001:2" || a["value"] != "" {
		t.Fatalf("expected password field to be emptied via fallback token, got last call %s: %s", last.tool, last.input)
	}
	for _, c := range calls {
		if stepArgs(c, 0, "click") != nil {
			t.Fatal("the steps after the password ran")
		}
	}
}

func TestComputerFillHidesValuesInAFailure(t *testing.T) {
	_, sec := computerFillTest(t, "secure", computerFillUser, fillTestPassword)
	_, err := computerCall(context.Background(), computerFillParams(t, sec, `{"app": "com.example.signin", "steps": [
		{"type_text": {"role": "textfield", "name": "fail-step", "secret": "op://Personal/Example Login/username"}}]}`))
	if err == nil || strings.Contains(err.Error(), "synthetic-user") || !strings.Contains(err.Error(), "***") {
		t.Fatalf("Cua Driver's failure, scrubbed: %v", err)
	}
}

func TestComputerFillRefusesStepsThatCouldCarryTheValueElsewhere(t *testing.T) {
	for _, c := range []struct{ name, args, want string }{
		{"no app", `{"steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}]}`, "approved"},
		{"another app", `{"app": "com.example.editor", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}]}`, "approved"},
		{"the batch's pid", `{"app": "com.example.signin", "pid": 42, "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}]}`, `"pid"`},
		{"a step's own app", `{"app": "com.example.signin", "steps": [{"click": {"app": "TextEdit", "role": "button", "name": "New"}},
			{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}]}`, `"app"`},
		{"an element token", `{"app": "com.example.signin", "steps": [{"type_text": {"element_token": "s0000002a:11", "secret": "op://Personal/Example Login/username"}}]}`, `"element_token"`},
		{"a point", `{"app": "com.example.signin", "steps": [{"click": {"x": 10, "y": 20}}, {"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}]}`, `"x"`},
		{"a shortcut", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}, {"hotkey": {"keys": ["cmd", "c"]}}]}`, `"hotkey"`},
		{"a shortcut as tool", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}, {"tool": "hotkey", "args": {"keys": ["cmd", "a"]}}]}`, `"hotkey"`},
		{"a modifier", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}, {"press_key": {"key": "c", "modifiers": ["cmd"]}}]}`, `"modifiers"`},
		{"a drag", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}, {"drag": {}}]}`, `"drag"`},
		{"a value check", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}, "expect": [{"role": "textfield", "value_contains": "a"}]}]}`, `"value_contains"`},
		{"a value wait", `{"app": "com.example.signin", "steps": [{"wait_for": {"value": "x"}}, {"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}]}`, `"value"`},
		{"a check in another app", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}, "expect": {"app": "TextEdit", "text": "x"}}]}`, `"app"`},
		{"a password without a role", `{"app": "com.example.signin", "steps": [{"set_value": {"name": "Password", "secret": "op://Personal/Example Login/password"}}]}`, "text field"},
		{"a user name into a button", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "button", "secret": "op://Personal/Example Login/username"}}]}`, "text field"},
		{"secret and text", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "text": "x", "secret": "op://Personal/Example Login/username"}}]}`, "not both"},
		{"a click with a secret", `{"app": "com.example.signin", "steps": [{"click": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}]}`, `"secret"`},
		{"an unapproved reference", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Other/username"}}]}`, "not approved"},
		{"no fill", `{"app": "com.example.signin", "steps": [{"click": {"role": "button", "name": "Sign In"}}]}`, "no step fills"},
		{"otp without secret", `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "text": "x", "otp": true}}]}`, "otp goes with secret"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, sec := computerFillTest(t, "secure", computerFillUser, fillTestPassword)
			_, err := computerCall(context.Background(), computerFillParams(t, sec, c.args))
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.HasPrefix(err.Error(), "Nothing was filled") {
				t.Fatalf("want a refusal with %s: %v", c.want, err)
			}
			if strings.Contains(err.Error(), fillTestPassword) || strings.Contains(err.Error(), "synthetic-user") {
				t.Fatalf("a value in the refusal: %v", err)
			}
			if calls := fakeCuaCalls(t, dir); len(calls) != 0 {
				t.Fatalf("Cua Driver was called: %v", calls)
			}
			if _, err := computerCall(context.Background(), computerFillParams(t, sec, computerFillSteps)); err == nil {
				t.Fatal("a refused call's ticket worked again")
			}
		})
	}
}

func TestComputerFillTicketAndToolChecks(t *testing.T) {
	_, sec := computerFillTest(t, "secure", computerFillUser)
	ok := `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "secret": "op://Personal/Example Login/username"}}]}`
	for name, params := range map[string]string{
		"not run_steps":  `{"session": "persona-c1", "tool": "run_script", "secrets": {"ticket": "x", "app": "a", "items": [{"ref": "op://a/b/c"}]}, "args": {"script": "1"}}`,
		"no session":     `{"tool": "run_steps", "secrets": {"ticket": "x", "app": "a", "items": [{"ref": "op://a/b/c"}]}, "args": {}}`,
		"unknown ticket": string(computerFillParams(t, proto.ComputerSecretFill{Ticket: "nope", App: computerFillApp, Items: sec.Items}, ok)),
		"no items":       string(computerFillParams(t, proto.ComputerSecretFill{Ticket: sec.Ticket, App: computerFillApp}, ok)),
		"items and values": string(computerFillParams(t, proto.ComputerSecretFill{Ticket: sec.Ticket, App: computerFillApp,
			Items: append(sec.Items, proto.BrowserSecretItem{Ref: "op://Personal/Example Login/password"})}, ok)),
	} {
		if _, err := computerCall(context.Background(), json.RawMessage(params)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := LCUCall(context.Background(), computerFillParams(t, sec, ok), nil); err == nil || !strings.Contains(err.Error(), "LCU") {
		t.Fatalf("LCU ran a call that fills: %v", err)
	}
}

func TestFillJSONStringWritesWhatEncodingJSONReads(t *testing.T) {
	for _, v := range []string{"plain", `q"uote\back`, "tab\tnl\n", "é ü 中文 🙂", "  ", "\x01\x1f<>&"} {
		var back string
		if err := json.Unmarshal(fillJSONString([]byte(v)), &back); err != nil || back != v {
			t.Errorf("%q: %q %v", v, back, err)
		}
	}
}

func TestComputerFillRejectsCrossSessionOverrideAndKeepsScrubbingBound(t *testing.T) {
	for _, tc := range []struct {
		name string
		args string
	}{
		{
			name: "different_session_string",
			args: `{"session": "other-session", "app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "name": "Username", "secret": "op://Personal/Example Login/username"}}]}`,
		},
		{
			name: "empty_session_string",
			args: `{"session": "", "app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "name": "Username", "secret": "op://Personal/Example Login/username"}}]}`,
		},
		{
			name: "null_session",
			args: `{"session": null, "app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "name": "Username", "secret": "op://Personal/Example Login/username"}}]}`,
		},
		{
			name: "numeric_session",
			args: `{"session": 42, "app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "name": "Username", "secret": "op://Personal/Example Login/username"}}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, sec := computerFillTest(t, "secure", computerFillUser, fillTestPassword)
			_, err := computerCall(context.Background(), computerFillParams(t, sec, tc.args))
			if err == nil || !strings.HasPrefix(err.Error(), "Nothing was filled") {
				t.Fatalf("expected secret fill refusal for %s, got err=%v", tc.name, err)
			}
			if calls := fakeCuaCalls(t, dir); len(calls) != 0 {
				t.Fatalf("Cua Driver must not be invoked on session override: %v", calls)
			}
		})
	}

	// Explicitly repeating the conversation's own session remains allowed.
	dir, sec := computerFillTest(t, "secure", computerFillUser)
	res, err := computerCall(context.Background(), computerFillParams(t, sec,
		`{"session": "persona-c1", "app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "name": "Username", "secret": "op://Personal/Example Login/username"}}]}`))
	if err != nil {
		t.Fatalf("same-session secret fill failed: %v", err)
	}
	if strings.Contains(string(res.Output)+res.Text, "synthetic-user") {
		t.Fatalf("secret leaked in response: %s", res.Output)
	}
	if calls := fakeCuaCalls(t, dir); len(calls) != 1 || calls[0].args["session"] != "persona-c1" {
		t.Fatalf("unexpected calls: %v", calls)
	}
}

func TestComputerFillRejectsPressKeyModifierChordsAndBareModifiers(t *testing.T) {
	badKeys := []string{
		`"cmd+c"`,
		`"cmd+a"`,
		`"command+v"`,
		`"ctrl+c"`,
		`"Control+A"`,
		`"shift+tab"`,
		`"alt+f4"`,
		`"cmd+shift+c"`,
		`"cmd-c"`,
		`"ctrl-a"`,
		`"cmd c"`,
		`"⌘c"`,
		`"cmd"`,
		`"control"`,
		`"shift"`,
		`""`,
		`["cmd", "c"]`,
	}
	for _, keyJSON := range badKeys {
		t.Run(keyJSON, func(t *testing.T) {
			dir, sec := computerFillTest(t, "secure", computerFillUser)
			args := `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "name": "Username", "secret": "op://Personal/Example Login/username"}}, {"press_key": {"key": ` + keyJSON + `}}]}`
			_, err := computerCall(context.Background(), computerFillParams(t, sec, args))
			if err == nil || !strings.HasPrefix(err.Error(), "Nothing was filled") {
				t.Fatalf("expected refusal for press_key key=%s, got err=%v", keyJSON, err)
			}
			if calls := fakeCuaCalls(t, dir); len(calls) != 0 {
				t.Fatalf("Cua Driver must not be invoked for press_key key=%s: %v", keyJSON, calls)
			}
		})
	}

	// Single unmodified keys still work.
	for _, okKey := range []string{"return", "tab", "escape", "delete", "page_down", "page-down", "a"} {
		t.Run("allow_"+okKey, func(t *testing.T) {
			_, sec := computerFillTest(t, "secure", computerFillUser)
			keyRaw, _ := json.Marshal(okKey)
			args := `{"app": "com.example.signin", "steps": [{"type_text": {"role": "textfield", "name": "Username", "secret": "op://Personal/Example Login/username"}}, {"press_key": {"key": ` + string(keyRaw) + `}}]}`
			if _, err := computerCall(context.Background(), computerFillParams(t, sec, args)); err != nil {
				t.Fatalf("expected press_key %q to succeed, got %v", okKey, err)
			}
		})
	}
}

func TestFillElementHidesRejectsNegatedOrSubstringSecureDescriptions(t *testing.T) {
	negated := []string{
		"insecure",
		"insecure text field",
		"unsecure",
		"unsecure input",
		"nonsecure text",
		"non-secure text",
		"non_secure",
		"not secure",
		"not a secure text field",
		"contains no secure text",
		"without secure text",
		"",
	}
	for _, desc := range negated {
		el := fillElement{Role: "AXTextField", Value: "", Description: desc}
		if el.hides([]byte(fillProbe)) {
			t.Errorf("fillElement{Description: %q}.hides(probe) = true, want false", desc)
		}
	}

	accepted := []string{
		"contains secure text",
		"secure text",
		"Secure Text Field",
		"secure",
		"not empty, contains secure text",
	}
	for _, desc := range accepted {
		el := fillElement{Role: "AXTextField", Value: "", Description: desc}
		if !el.hides([]byte(fillProbe)) {
			t.Errorf("fillElement{Description: %q}.hides(probe) = false, want true", desc)
		}
		elEcho := fillElement{Role: "AXTextField", Value: fillProbe, Description: desc}
		if elEcho.hides([]byte(fillProbe)) {
			t.Errorf("fillElement{Description: %q, Value: %q}.hides(probe) = true, want false", desc, fillProbe)
		}
	}
}

func TestRapidComputerFillKeyAndSecureDescriptionInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		mod := rapid.SampledFrom([]string{"cmd", "command", "ctrl", "control", "alt", "opt", "option", "shift", "meta", "super", "fn"}).Draw(rt, "mod")
		if rapid.Bool().Draw(rt, "upperMod") {
			mod = strings.ToUpper(mod)
		}
		sep := rapid.SampledFrom([]string{"+", "-", "_", " ", ","}).Draw(rt, "sep")
		target := rapid.SampledFrom([]string{"a", "c", "v", "x", "tab", "return", "f4"}).Draw(rt, "target")
		chord := mod + sep + target
		if validFillPressKey(chord) {
			rt.Fatalf("validFillPressKey(%q) = true, want false", chord)
		}
		if validFillPressKey(mod) {
			rt.Fatalf("validFillPressKey(%q) = true for bare modifier, want false", mod)
		}
		sym := rapid.SampledFrom([]string{"⌘", "⌃", "⌥", "⇧"}).Draw(rt, "sym")
		if validFillPressKey(sym + target) {
			rt.Fatalf("validFillPressKey(%q) = true, want false", sym+target)
		}

		// Prefixed or negated secure descriptions must never be treated as password fields.
		badPrefix := rapid.SampledFrom([]string{"in", "un", "non"}).Draw(rt, "badPrefix")
		suffix := rapid.SampledFrom([]string{"", " text", " field", " input"}).Draw(rt, "suffix")
		if isSecureFieldDescription(badPrefix + "secure" + suffix) {
			rt.Fatalf("isSecureFieldDescription(%q) = true, want false", badPrefix+"secure"+suffix)
		}
		negWord := rapid.SampledFrom([]string{"not", "non", "no", "without", "never"}).Draw(rt, "negWord")
		negSep := rapid.SampledFrom([]string{" ", "-", "_", "/"}).Draw(rt, "negSep")
		if isSecureFieldDescription(negWord + negSep + "secure" + suffix) {
			rt.Fatalf("isSecureFieldDescription(%q) = true, want false", negWord+negSep+"secure"+suffix)
		}

		// Positive standalone "secure" without negation must be recognized.
		posPrefix := rapid.SampledFrom([]string{"", "contains ", "holds ", "field "}).Draw(rt, "posPrefix")
		if !isSecureFieldDescription(posPrefix + "secure" + suffix) {
			rt.Fatalf("isSecureFieldDescription(%q) = false, want true", posPrefix+"secure"+suffix)
		}
	})
}
