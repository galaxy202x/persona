//go:build !node_shard || node_assistant

package node

import (
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexAssistantCommandResolvedExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX launcher scripts")
	}
	shell, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_MODEL_SOURCE_HOSTS", "")
	dir := filepath.Join(home, "CLI tools")
	t.Setenv("PERSONA_ASSISTANT_BIN", dir)
	writeFile(t, filepath.Join(home, ".bashrc"), "export PATH=/usr/bin:/bin\n")
	args := []string{"-c", `mcp_servers.persona.command="path with spaces"`, "--disable", "memories"}
	for _, name := range []string{"codex", "custom-codex"} {
		t.Run(name, func(t *testing.T) {
			exe := writeExecutable(t, filepath.Join(dir, name), "#!/bin/sh\n[ \"${PATH%%:*}\" = \"$PERSONA_ASSISTANT_BIN\" ] || exit 1\nprintf '%s\\0' persona-args \"$@\"\n")
			withCodexLaunchers(t, map[string][]string{name: {exe}})
			cmd := (&Node{}).codexAssistantCommand(shell, name, args, false)
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			_, printed, _ := strings.Cut(string(out), "persona-args\x00") // the shell's rc files may print first (Ubuntu's sudo hint); the node's readers skip that too
			got := strings.Split(strings.TrimSuffix(printed, "\x00"), "\x00")
			if want := append([]string{"app-server"}, args...); !reflect.DeepEqual(got, want) {
				t.Fatalf("executable received %q, want %q", got, want)
			}
		})
	}
}

// Managed Codex must start app-server, retaining the gateway arguments,
// rather than execing the interactive command behind personad launch.
func TestManagedCodexAssistantCommandUsesAppServer(t *testing.T) {
	f := cliTest(t)
	n := f.n
	n.managed.mu.Lock()
	n.managed.byID = map[string]proto.ManagedLauncher{"provider": {
		Name: "provider", Agent: "codex", BaseURL: "https://models.example/v1", APIKey: "fake-key", Model: "sample-model",
		Args: []string{"-c", "features.apps=false"},
	}}
	n.managed.mu.Unlock()
	assistantArgs := n.codexAssistantArgs("proc-test", false)
	cmd := n.codexAssistantCommand("/bin/bash", "provider", assistantArgs, false)
	args := strings.Join(cmd.Args, " ")
	if !strings.Contains(args, "PERSONA_ASSISTANT_BIN") || strings.Contains(args, " launch ") || !strings.Contains(args, "app-server") || strings.Contains(args, "mcp_servers.persona") || !strings.Contains(args, "model_providers") {
		t.Fatalf("wrong assistant process: %v", cmd.Args)
	}
	if strings.Count(args, "features.apps=") != 1 || !strings.Contains(args, "features.apps=false") {
		t.Fatal("managed launcher's explicit Apps opt-out must be the only Apps override")
	}
	if strings.Contains(args, "fake-key") {
		t.Fatal("secret leaked into process arguments")
	}
}
