package agentexec

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// ManagedModelFlag reports whether arg is a model option for the launcher
// family: the common --model/-m spellings, plus Codex's attached short form
// (-m<id>).
func ManagedModelFlag(agent, arg string) bool {
	if arg == "-m" || arg == "--model" || strings.HasPrefix(arg, "--model=") || strings.HasPrefix(arg, "-m=") {
		return true
	}
	return agent == "codex" && len(arg) > 2 && strings.HasPrefix(arg, "-m")
}

// PrepareManagedLaunchArgs cleans the launcher response arguments for the
// requested agent and returns the base vector (the agent word followed by the
// cleaned response args), the cleaned response args, the model value the family
// still applies (cleared for `agy models`), and whether a model or settings flag
// was already present. Claude and Codex own their final argv assembly on top of
// this shared ordering.
func PrepareManagedLaunchArgs(agent string, args, respArgs []string, respModel string, withoutModelArgs func([]string) []string) (launchArgs, cleanRespArgs []string, cleanModel string, hasModelArg, hasSettingsArg bool) {
	cleanModel = respModel
	if agent == "agy" && slices.Equal(args, []string{"models"}) {
		respArgs = withoutModelArgs(respArgs)
		cleanModel = ""
	}
	cleanRespArgs = slices.Clone(respArgs)
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if ManagedModelFlag(agent, arg) {
			hasModelArg = true
			cleanRespArgs = withoutModelArgs(cleanRespArgs)
		}
		if arg == "--settings" || strings.HasPrefix(arg, "--settings=") {
			hasSettingsArg = true
		}
	}
	for _, arg := range cleanRespArgs {
		if arg == "--" {
			break
		}
		if ManagedModelFlag(agent, arg) {
			hasModelArg = true
		}
		if arg == "--settings" || strings.HasPrefix(arg, "--settings=") {
			hasSettingsArg = true
		}
	}
	return append([]string{agent}, cleanRespArgs...), cleanRespArgs, cleanModel, hasModelArg, hasSettingsArg
}

// WithoutModelArgs leaves one unambiguous model flag: the purpose-specific
// caller's. It drops every --model/-m/--model=/-m= flag and its value, stopping
// at the `--` separator so prompt words after it are untouched.
func WithoutModelArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" { // prompt words after the separator are not the launcher's model options
			out = append(out, args[i:]...)
			break
		}
		if arg == "--model" || arg == "-m" {
			if i+1 < len(args) && args[i+1] != "--" {
				i++
			}
			continue
		}
		if strings.HasPrefix(arg, "--model=") || strings.HasPrefix(arg, "-m=") {
			continue
		}
		out = append(out, arg)
	}
	return out
}

// CodexModelRunArgs is the one-shot, read-only Codex invocation model.run uses.
// It clears local execution, file access, connectors, lifecycle hooks and
// persistence features, and reads the prompt from stdin ("-").
func CodexModelRunArgs(p proto.ModelRunParams) []string {
	args := []string{
		"exec", "--ephemeral", "--ignore-rules", "--skip-git-repo-check",
		"-s", "read-only", "--color", "never", "--json",
	}
	args = withoutCodexTools(args)
	if p.Model != "" {
		args = append(args, "-m", p.Model)
	}
	return append(args, "-") // Read the prompt from stdin.
}

func withoutCodexTools(args []string) []string {
	for _, feature := range []string{
		"shell_tool", "unified_exec", "apps", "plugins", "hooks", "multi_agent_v2", "multi_agent",
		"sleep_tool", "view_image", "goals", "code_mode_host", "browser_use", "computer_use", "image_generation", "memories",
		"current_time_reminder",
	} {
		args = append(args, "--disable", feature)
	}
	return args
}

// VisitorCodexArgs pins the manager-scoped Persona MCP server. Each transport
// also disables other servers discovered in the effective Codex configuration.
func VisitorCodexArgs(bin, home, id string, assistant bool) []string {
	flag := "0"
	if assistant {
		flag = "1"
	}
	servers := fmt.Sprintf(`mcp_servers={persona={command=%q,args=["mcp"],env={PERSONA_HOME=%q,PERSONA_SESSION_ID=%q,PERSONA_ASSISTANT=%q}}}`, bin, home, id, flag)
	return withoutCodexTools([]string{"-c", servers, "-c", "project_doc_max_bytes=0", "-c", "web_search=\"disabled\""})
}

// AgyModelRunArgs is the isolated Antigravity one-turn invocation: stream JSON
// on both sides with slash commands disabled and a strict settings file.
// agentName is the workspace-scoped custom agent the node writes for the run.
func AgyModelRunArgs(p proto.ModelRunParams, settingsPath, agentName string) []string {
	args := []string{"--agent", agentName, "--input-format", "stream-json", "--output-format", "stream-json",
		"--disable-slash-commands", "--settings", settingsPath}
	if p.Model != "" {
		args = append(args, "--model", p.Model)
	}
	if p.Effort != "" && !proto.IsOrchestratorModelID(p.Model) {
		args = append(args, "--effort", p.Effort)
	}
	return args
}

// agyUserEvent is the JSONL user event fed to the isolated Antigravity run.
type agyUserEvent struct {
	Event   string         `json:"event"`
	Message agyUserMessage `json:"message"`
}

type agyUserMessage struct {
	Content string `json:"content"`
}

// AgyModelRunInput is the JSONL user event fed to the isolated Antigravity run.
func AgyModelRunInput(prompt string) []byte {
	line, _ := json.Marshal(agyUserEvent{Event: "user", Message: agyUserMessage{Content: prompt}})
	return append(line, '\n')
}
