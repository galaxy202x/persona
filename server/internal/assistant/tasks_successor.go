package assistant

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/agentnaming"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A task whose agents have all stopped (read-only: node stopped.go, #4754) goes on with a new agent when the user asks
// it to: a message on its card (route) or its Retry. The new agent starts on the computer, in the directory and with
// the current configuration of the previous role when enabled; its first message is the user's, after who worked on the task before and
// that agent's last reply (prompts agents/task_successor); it is linked to the task as the first was, and the card's
// feed line says a new agent took it. Persona's own follow-ups (relayed answers, rework, digests) are not delivered to
// a stopped agent and start nothing: errTaskAgentsStopped.

// errTaskAgentsStopped: every agent of the task has stopped; nothing was sent.
var errTaskAgentsStopped = errors.New("every agent of this task has stopped and is read-only: nothing was sent. " +
	"A message on the task's card starts a new agent for it; to go on with a stopped agent's own context, resume it on " +
	"purpose with agent_send (resume true, resume_why), or the user can with Resume on its terminal page")

// liveTaskAgents are the task's agents that have not stopped; last is the latest of all when none is left.
func liveTaskAgents(agents []proto.Session) (live []proto.Session, last proto.Session) {
	for _, c := range agents {
		if !stoppedAgent(c) {
			live = append(live, c)
		} else if last.SessionID == "" || c.UpdatedAt.After(last.UpdatedAt) {
			last = c
		}
	}
	return live, last
}

// successorRuntimeKey is scoped to a single owner reply, including a replay of its saved receipt.
type successorRuntimeKey struct{}

// startTaskSuccessor starts a new agent for task t after its stopped agent last, with the user's text as its first
// message, and links it to t.
func (s *Service) startTaskSuccessor(ctx context.Context, t Todo, last proto.Session, text string) (proto.Session, error) {
	m, ok := s.device(ctx, last.MachineID)
	if !ok || !m.Reachable {
		return proto.Session{}, machineOffline(cmp.Or(m.Name, last.MachineID))
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartTimeout)
	defer cancel()
	sctx = context.WithValue(sctx, placementTaskKey{}, t.ID)
	prev, known := s.resolvedLaunchFor(sctx, last.MachineID, last.SessionID)
	var prior *assistantwire.ResolvedLaunchWire
	if known {
		prior = &prev
	}
	runtime, _ := ctx.Value(successorRuntimeKey{}).(string)
	var fit models.StartAgent
	var confirmed *PlanTask
	if prev.Capability != "readonly" && (last.PermissionMode != proto.ModePlan || prev.Todo == t.ID && dispatchcap.NamedWriteCapability(prev.Capability)) {
		var err error
		confirmed, err = s.confirmedExecution(sctx, t)
		if err != nil {
			return proto.Session{}, err
		}
		if last.PermissionMode == proto.ModePlan && confirmed != nil && confirmed.Permission != proto.ModePlan {
			confirmed = nil // Keep a later plan phase even if the original launch was writable.
		}
	}
	mode, planCap := confirmed.replacementPermission()
	resolved, pick, err := s.models().ResolveTaskSuccessor(sctx, m, last, t.ID, runtime, prior, mode, planCap, &fit)
	if err != nil {
		return proto.Session{}, err
	}
	if err := s.checkReplacement(sctx, confirmed, m, resolved, fit, last.Cwd); err != nil {
		return proto.Session{}, err
	}
	agent := last.Agent
	if pick != nil {
		agent = cmp.Or(resolved.Agent, resolved.Runtime)
	}
	if agent == "" {
		agent = s.models().LauncherAgent(sctx, last.MachineID, last.Launcher)
	}
	successor := prompts.TaskSuccessor{Previous: agentLabel(last), PreviousID: last.SessionID,
		LastReply: clip(last.LastText, 2000), Files: prompts.RenderTaskFiles(answerLanguage(s.hello(ctx).Locale))}
	prompt := ""
	if agent == agentprompt.Antigravity {
		if ordered, ok := agentprompt.WorkflowCommand(text); ok {
			successor.Text = ""
			context := strings.TrimSpace(prompts.RenderTaskSuccessor(successor))
			if decisions := s.todoHandoffDecisionsContext(sctx, t.ID); decisions != "" {
				context = strings.TrimSpace(context + "\n\n" + decisions)
			}
			prompt = agentprompt.WithContext(agent, ordered, context)
		}
	}
	if prompt == "" {
		successor.Text = text
		prompt = prompts.RenderTaskSuccessor(successor)
		prompt = s.withTodoDecisions(sctx, t.ID, prompt)
	}
	prompt = s.withRoleInstruction(sctx, agent, prompt, pick)
	params := map[string]any{"cwd": last.Cwd, "tab_name": t.Title, "prompt": prompt}
	taskapp.ApplyReplyImagesToParams(ctx, params, text, decisionTextMax)
	agentnaming.SetExplicitStartTitle(params, t.Title)
	if bc := proto.MergeBoundaryConstraints(s.sessionBoundaryConstraints(sctx, last.MachineID, last.SessionID), s.todoBoundaryConstraints(t.ID, confirmed)); bc.Active() {
		resolved.BoundaryConstraints, params[proto.ParamBoundaryConstraints] = bc, bc
	}
	if confirmed == nil && (pick == nil || last.PermissionMode == "" && resolved.Capability == "full" && resolved.Sources.Capability == "launcher_default") {
		if last.PermissionMode != "" {
			params["permission_mode"] = last.PermissionMode
		} else {
			s.models().ApplyResolvedToParams(sctx, resolved, params, fit)
			delete(params, "permission_mode")
			dispatchAllowAll(sctx, s, m, cmp.Or(resolved.LegacyLauncher, last.Launcher), params)
		}
	}
	sup := supervisorOf(t)
	c, err := s.startResolved(agentdelivery.ForSuccessor(sctx), resolved, params, launchCustodyMeta{
		ParentKind: db.CustodyParentConversation, ParentSession: sup, Origin: "task_successor", TodoID: t.ID, confirmed: confirmed,
	})
	if err != nil {
		if agentdelivery.StartUnsure(sctx, err, sendUnknown(err)) {
			return proto.Session{}, &uncertainTaskStart{Message: i18n.Message{
				Key: "assistant-tasks.route_start_unconfirmed", Args: i18n.Args{"reason": err},
			}, cause: err}
		}
		return proto.Session{}, err
	}
	c.MachineID = cmp.Or(c.MachineID, m.ID)
	link := s.linkTodoAgent
	if t.DoneAt != nil {
		link = s.linkTodoAgentOfDoneTask
	}
	if err := link(sctx, t.ID, m.ID, c.SessionID, t.Title, cmp.Or(c.Cwd, last.Cwd), cmp.Or(c.Agent, last.Agent)); err != nil {
		s.logf("task %s: new agent %s/%s not linked: %v", t.ID, m.ID, short(c.SessionID), err)
	}
	// The task's ledger goes on with the new agent: an open task without a supervisor gets one, as any Agent Persona
	// starts does (#4669); a done one is left as it is.
	s.ensureSupervisor(sctx, t.ID)
	s.logf("task %s: its agents had stopped; started %s/%s for the user's message", t.ID, m.ID, short(c.SessionID))
	return c, nil
}

// Keep the node's original result available to callers while giving the owner a localized explanation.
type uncertainTaskStart struct {
	i18n.Message
	cause error
}

func (e *uncertainTaskStart) Unwrap() error { return e.cause }

// taskStartWait bounds how long a message for a task waits for the start of its agent already on its way: that start's
// own bound and a margin (tests shorten it).
var taskStartWait = func() time.Duration { return agentStartTimeout + time.Minute }
