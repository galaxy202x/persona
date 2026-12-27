package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// taskHandoff is rendered after placement and launcher fitting. An optional node.info read must never turn a
// usable assignment into a failed or indefinitely waiting start merely because its handoff hint is unavailable.
func (s *Service) taskHandoff(ctx context.Context, machine string, fit models.StartAgent, task *PlanTask) string {
	entry := s.taskEntryWithHost(ctx, machine, fit, task.Host)
	entry.Readonly = task.Readonly
	if !s.promptWorkerSlimOn(ctx) {
		return prompts.RenderTaskHandoff(entry)
	}
	handoff := prompts.RenderSlimTaskHandoff(prompts.SlimTaskHandoff{TaskHandoff: entry, HasTodo: true, DeliveryPRHint: !task.Readonly})
	return handoff + "\n\n" + slimWorkerTaskFiles(task, entry.Language)
}

// taskEntry is the verified way the fitted Agent reaches its own Persona tools: the MCP tools, the terminal entry
// (the node's executable), or none. The handoff note names it, and a task leader's note follows it (#12136).
func (s *Service) taskEntry(ctx context.Context, machine string, fit models.StartAgent) prompts.TaskHandoff {
	return s.taskEntryWithHost(ctx, machine, fit, "")
}

func (s *Service) taskEntryWithHost(ctx context.Context, machine string, fit models.StartAgent, host string) prompts.TaskHandoff {
	return s.taskEntryFor(ctx, machine, models.TaskEntry(fit, host))
}

func (s *Service) adoptedTaskEntry(ctx context.Context, machine string, c proto.Session) prompts.TaskHandoff {
	return s.taskEntryFor(ctx, machine, models.AdoptedTaskEntry(c))
}

// A CLI entry needs the node's absolute executable. Missing metadata never implies MCP.
func (s *Service) taskEntryFor(ctx context.Context, machine string, entry models.TaskToolEntry) prompts.TaskHandoff {
	h := prompts.TaskHandoff{Language: answerLanguage(s.hello(ctx).Locale), MCP: entry.UsesMCP()}
	if entry.NeedsExecutable() {
		h.Executable = s.nodeExecutable(ctx, machine)
	}
	return h
}

// nodeExecutable is machine's node program as the node names it (node.info's Executable, an absolute path) for an
// Agent to run Persona's tools from a terminal, encoded as a JSON string: paths, quotes and line breaks included, it
// stays data rather than shell code. "" when the node names none (#9846, #13893).
//
// It is the path the node named when its connection began, as the devices keep it (devices.Summary.Executable).
// Asking again is not cheap: a node works node.info out whole, Claude Code's version from an interactive login shell
// included, so on a computer whose shell takes seconds to start the answer came after the second this hint may wait,
// and every handoff there lost its terminal entry (#14446). The node is asked, within that second, only when the
// devices name no such path (a machine this manager does not hold, a node that did not say): an optional hint never
// holds up a start.
func (s *Service) nodeExecutable(ctx context.Context, machine string) string {
	if machine == "" {
		return ""
	}
	exe := ""
	if s.devs != nil {
		if m, ok := s.devs.Summary(machine); ok {
			exe = m.Executable
		}
	}
	if !proto.NodeAbs(exe) {
		cctx, cancel := context.WithTimeout(ctx, min(agentStartListTimeout, time.Second))
		defer cancel()
		var info proto.NodeInfo
		if s.call(cctx, machine, "node.info", map[string]any{}, &info) != nil {
			return ""
		}
		exe = info.Executable
	}
	if !proto.NodeAbs(exe) {
		return ""
	}
	// Keep paths, including quotes and line breaks, as JSON data rather than constructing a shell command.
	encoded, _ := json.Marshal(exe)
	return string(encoded)
}

// workerPromptCriteria removes criteria already supplied as checklist lines or longer clauses in the assignment.
func workerPromptCriteria(t *PlanTask) []string {
	return taskapp.WorkerPromptCriteria(t.Prompt, t.Context, t.DoneWhen)
}

// A task can ask for a downloadable file in its text or criteria. Input attachments do not imply a file deliverable.
var workerFileDelivery = lazyre.New("(?im)" +
	`(?:^|[ \x60])file:[ \t]*(?:<|/|[a-z]:[\\/])|` +
	`\b(?:attach|deliver|export|provide|return|send)\b[^\n.!?]{0,64}\b(?:file|attachment|pdf|csv|xlsx|docx|zip|png|jpe?g|spreadsheet)s?\b|` +
	`(?:交付|导出|发送|提供|附上)[^\n。！？]{0,24}(?:文件|附件|表格|压缩包|pdf|csv|xlsx|docx|zip|png)|` + // i18n-ignore: Chinese words a task uses to ask for a file, matched in its own text
	`(?:ファイル|pdf|csv|xlsx|docx|zip|png)[^\n。！？]{0,24}(?:提出|納品|添付|出力|送付|エクスポート)`) // i18n-ignore: Japanese words a task uses to ask for a file, matched in its own text

func slimWorkerTaskFiles(t *PlanTask, language string) string {
	for _, texts := range [][]string{{t.Prompt, t.Goal, t.Context}, t.DoneWhen} {
		for _, text := range texts {
			if workerFileDelivery.MatchString(text) {
				return prompts.RenderTaskFiles(language)
			}
		}
	}
	return prompts.RenderSlimTaskFiles(language)
}
