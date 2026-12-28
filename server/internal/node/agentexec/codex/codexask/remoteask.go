package codexask

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// RemoteAsk planning and claim rules for the Codex app-server observer
// (#33387 W9-A5b). The node owns the codexRemote maps, locks, peer call and
// wire reply (and the forbidden codex_remote.go keeps those fields); this core
// owns the method classification, card projection, typed response builders and
// the claim/delivery predicates so the remote-ask state machine is testable.

// RemoteAskWait is how long a card waits for its owner. Codex itself waits without an end, so a card must not be gone
// after the half hour that a hook may take; it waits for as long as one read from a terminal's screen.
const RemoteAskWait = 24 * time.Hour

// RemoteAskPorts are the node-owned text helpers the planner needs.
type RemoteAskPorts struct {
	shellQuote  func(string) string
	unwrapShell func(string) string
	lang        i18n.Lang
}

// NewRemoteAskPorts builds the text-helper port.
func NewRemoteAskPorts(shellQuote, unwrapShell func(string) string, lang i18n.Lang) RemoteAskPorts {
	return RemoteAskPorts{shellQuote: shellQuote, unwrapShell: unwrapShell, lang: lang}
}

// RemoteAskInput is everything PlanRemoteAsk needs from one incoming request.
type RemoteAskInput struct {
	method    string
	req       RemoteRequest
	base      proto.Interaction // id/session/cwd/title/timestamps/tool id/reason already set
	basePaths []string          // t.files[itemID]
	home      string            // c.spec.Home
	ports     RemoteAskPorts
}

// NewRemoteAskInput builds one planner input.
func NewRemoteAskInput(method string, req RemoteRequest, base proto.Interaction, basePaths []string, home string, ports RemoteAskPorts) RemoteAskInput {
	return RemoteAskInput{method: method, req: req, base: base, basePaths: basePaths, home: home, ports: ports}
}

// ParseRemote reads one request of the app-server; false when it cannot be read.
func ParseRemote(method string, params json.RawMessage) (r RemoteRequest, ok bool) {
	ok = json.Unmarshal(params, &r) == nil
	r.ThreadID, r.ItemID = firstNonEmpty(r.ThreadID, r.ConversationID), firstNonEmpty(r.ItemID, r.CallID)
	r.NormalizeAdvertisedDecisions(method)
	return r, ok
}

// WaitReady waits until a thread that is being resumed is there, or ctx ends; ready is nil when it is there already.
func WaitReady(ctx context.Context, ready <-chan struct{}) {
	if ready != nil {
		select {
		case <-ready:
		case <-ctx.Done():
		}
	}
}

// RemoteAskPlan is the projected card and its response builder.
type RemoteAskPlan struct {
	interaction           proto.Interaction
	respond               func(proto.Resolution) (any, bool)
	commandOrFileApproval bool
	legacy                bool
}

// Interaction is the projected card.
func (p RemoteAskPlan) Interaction() proto.Interaction { return p.interaction }

// Respond builds the wire response for a hub resolution.
func (p RemoteAskPlan) Respond() func(proto.Resolution) (any, bool) { return p.respond }

// CommandOrFileApproval reports a command/file approval card.
func (p RemoteAskPlan) CommandOrFileApproval() bool { return p.commandOrFileApproval }

// Legacy reports a legacy approval method.
func (p RemoteAskPlan) Legacy() bool { return p.legacy }

// PlanRemoteAsk classifies an app-server request and builds its interaction and
// wire response. ok is false when the request must be dropped without a card
// (unsupported method, unparsable command, unrepresentable input).
func PlanRemoteAsk(in RemoteAskInput) (RemoteAskPlan, bool) {
	r := in.req
	ix := in.base
	paths := append([]string(nil), in.basePaths...)
	commandOrFileApproval := false
	switch in.method {
	case "item/commandExecution/requestApproval", "execCommandApproval", "item/fileChange/requestApproval", "applyPatchApproval":
		ix.Kind = proto.IxPermission
		commandOrFileApproval = true
		legacy := in.method == "execCommandApproval" || in.method == "applyPatchApproval"
		var amendments ApprovalAmendments
		if in.method == "item/commandExecution/requestApproval" || in.method == "execCommandApproval" {
			var command string
			if json.Unmarshal(r.Command, &command) != nil && len(r.Command) > 0 {
				var argv []string
				if json.Unmarshal(r.Command, &argv) != nil {
					return RemoteAskPlan{}, false
				}
				for i, arg := range argv {
					argv[i] = in.ports.shellQuote(arg)
				}
				command = strings.Join(argv, " ")
			}
			ix.ToolName, ix.Summary = "Bash", in.ports.unwrapShell(command)
			if r.Kind != "humanCommand" && r.OffersDecision("acceptForSession") {
				ix.AlwaysLabel = "本会话不再问这个命令"
			}
			if r.Kind != "humanCommand" {
				amendments = r.ApprovalAmendments(&ix, in.home, in.ports.lang)
			}
			ix.ToolInput, _ = json.Marshal(commandToolInput{Command: ix.Summary})
		} else {
			paths = append(paths, slices.Sorted(maps.Keys(r.FileChanges))...)
			if r.GrantRoot != "" {
				paths = append(paths, r.GrantRoot)
			}
			ix.ToolName, ix.AlwaysLabel = "Edit", "本会话不再问这些文件"
			ix.Summary = firstNonEmpty(strings.Join(paths, "\n"), "修改文件")
			ix.ToolInput, _ = json.Marshal(filePathToolInput{FilePath: firstNonEmpty(paths...)})
		}
		response := func(res proto.Resolution) (any, bool) {
			if res.Always && r.Kind == "humanCommand" {
				return nil, false
			}
			// The list is what Codex's own dialog shows, where to refuse is to cancel the turn. A plain refusal is taken
			// although it is not listed: held back, it leaves Codex waiting for an answer that was given.
			decision := amendments.Approval(res, legacy)
			return approvalDecisionWire{Decision: decision}, decision != nil && (decision == "decline" || r.OffersDecision(decision))
		}
		return RemoteAskPlan{interaction: ix, respond: response, commandOrFileApproval: commandOrFileApproval, legacy: legacy}, true
	case "item/permissions/requestApproval":
		ix.Kind, ix.ToolName, ix.Summary, ix.ToolInput = proto.IxPermission, "权限", "Codex 要更多权限："+CompactJSON(r.Permissions), r.Permissions
		ix.AlwaysLabel = "本会话都给这些权限"
		return RemoteAskPlan{interaction: ix, respond: func(res proto.Resolution) (any, bool) {
			return PermissionsDecision(r.Permissions, res)
		}}, true
	case "item/tool/requestUserInput":
		if !r.UserInputCard(&ix) {
			return RemoteAskPlan{}, false
		}
		return RemoteAskPlan{interaction: ix, respond: func(res proto.Resolution) (any, bool) {
			return UserInputDecision(&r, ix.Kind, res)
		}}, true
	case "mcpServer/elicitation/request":
		if r.Meta.Kind == "mcp_tool_call" {
			ix.Kind, ix.ToolName, ix.Summary = proto.IxPermission, "mcp__"+r.ServerName, r.Message
			ix.ToolInput, _ = json.Marshal(r.Meta.ToolParams)
		} else {
			switch r.Mode {
			case "form", "openai/form", "openaiForm":
				if !ElicitationObject(r.RequestedSchema) {
					return RemoteAskPlan{}, false
				}
				r.Mode = "form"
			case "url":
			default:
				return RemoteAskPlan{}, false
			}
			ix.Kind, ix.MCPServerName, ix.CanCancel = proto.IxElicitation, r.ServerName, true
			ix.Elicitation = &proto.Elicitation{Mode: r.Mode, Message: firstNonEmpty(r.Message, r.Description, r.Title),
				RequestedSchema: r.RequestedSchema, URL: r.URL, ID: r.ElicitationID}
		}
		return RemoteAskPlan{interaction: ix, respond: func(res proto.Resolution) (any, bool) {
			return ElicitationDecision(res)
		}}, true
	default:
		return RemoteAskPlan{}, false
	}
}

type commandToolInput struct {
	Command string `json:"command"`
}

type filePathToolInput struct {
	FilePath string `json:"file_path"`
}

type approvalDecisionWire struct {
	Decision any `json:"decision"`
}

// NormalizeAdvertisedDecisions drops the experimental decision list from
// methods whose protocol does not define it. Modern command and file-change
// approvals both carry authoritative availableDecisions.
func (r *remoteRequest) NormalizeAdvertisedDecisions(method string) {
	if method != "item/commandExecution/requestApproval" && method != "item/fileChange/requestApproval" {
		r.AvailableDecisions = nil
	}
}

// NewRemoteAskArgs builds the private interaction.create payload. Supervisor
// route facts stay outside Resolution and are interpreted only by the Hub.
func NewRemoteAskArgs(ix proto.Interaction, origin, parent string, answers, decline bool) any {
	return struct {
		Interaction            proto.Interaction `json:"interaction"`
		Origin                 string            `json:"origin"`
		CodexParentSessionID   string            `json:"codex_parent_session_id,omitempty"`
		CodexSupervisorAnswers bool              `json:"codex_supervisor_answers,omitempty"`
		CodexSupervisorDecline bool              `json:"codex_supervisor_decline"`
	}{ix, origin, parent, answers, decline}
}

// Hub takes a card and tells when it is gone.
type Hub interface {
	Call(ctx context.Context, method string, params, result any) error
	Notify(method string, params any) error
}

// cardEnded names the card that ends: a later one can have the same id.
type cardEnded struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
}

// AskHub shows ix to its owner and waits for what the hub answers until ctx ends. why and again are RemoteUnanswered's.
// A hub that is there and does not take the card, its database being away for a moment, is asked again for as long as Codex
// waits: it is the same card. One that ends without an answer is withdrawn.
func AskHub(ctx context.Context, hub Hub, logf func(format string, args ...any), ix proto.Interaction, origin, parent string, answers, decline bool) (res proto.Resolution, why string, again bool) {
	var reply struct {
		proto.Resolution
		SupervisorDecision bool `json:"supervisor_decision"`
	}
	args := NewRemoteAskArgs(ix, origin, parent, answers, decline)
	err := hub.Call(ctx, "interaction.create", args, &reply)
	for wait := time.Second; err != nil && ctx.Err() == nil && !errors.Is(err, rpc.ErrClosed); wait = min(2*wait, 5*time.Minute) {
		if wait == time.Second {
			logf("codex %s: the hub does not take card %s yet, asking it again: %v", ix.SessionID, ix.ID, err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
			err = hub.Call(ctx, "interaction.create", args, &reply)
		}
	}
	if err != nil {
		method := "interaction.cancel"
		if ix.Kind == proto.IxPlan && errors.Is(ctx.Err(), context.Canceled) {
			method = "interaction.dismiss"
		}
		_ = hub.Notify(method, cardEnded{ix.ID, ix.CreatedAt})
	}
	res = reply.Resolution
	fromSupervisor := reply.SupervisorDecision && (parent != "" || answers) && ix.Kind == proto.IxPermission
	why, again = RemoteUnanswered(err, ctx.Err(), res, fromSupervisor, ix, decline)
	return res, why, again
}

// SupervisorDecisionPolicy reports whether this command/file request can carry
// a supervisor's one-shot allow and whether it also offers a non-interrupting
// decline. Codex's ordinary command default is accept, optional execpolicy,
// cancel; cancel interrupts the turn and must never be treated as decline.
// Extra permissions, managed network access and terminal input stay with the
// owner. Both 0.179 and 0.180 use "local" for the local environment.
func (r remoteRequest) SupervisorDecisionPolicy(method string) (allow, decline bool) {
	if method == "execCommandApproval" || method == "applyPatchApproval" {
		// Legacy callbacks are not eligible for the new direct-task capability,
		// but an existing native child supervisor may still use their decline.
		return false, true
	}
	command := method == "item/commandExecution/requestApproval"
	file := method == "item/fileChange/requestApproval"
	if !command && !file {
		return false, false
	}
	absent := func(raw json.RawMessage) bool { return len(raw) == 0 || string(raw) == "null" }
	if (r.EnvironmentID != "" && r.EnvironmentID != "local") || !absent(r.AdditionalPermissions) ||
		!absent(r.NetworkContext) || !absent(r.NetworkAmendments) || !r.OffersDecision("accept") {
		return false, false
	}
	// An omitted list predates availableDecisions and retains legacy decline
	// compatibility. An explicit modern list is authoritative, including the
	// common accept/execpolicy/cancel set with no non-interrupting decline.
	decline = r.AvailableDecisions == nil || r.OffersDecision("decline")
	if command && r.Kind != "" && r.Kind != "command" {
		return false, decline
	}
	return true, decline
}

// SupervisorAnswerable reports whether a supervisor can at least allow this
// request once. Use SupervisorDecisionPolicy for the separate decline fact.
func (r remoteRequest) SupervisorAnswerable(method string) bool {
	allow, _ := r.SupervisorDecisionPolicy(method)
	return allow
}

// CanStartClaim is the first readiness guard before an ask is built: the
// connection is ready, the thread exists and is joined, and the key is not
// finished or already tracked.
func CanStartClaim(ready, threadExists, joined, finished, existing bool) bool {
	return ready && threadExists && joined && !finished && !existing
}

// CanRegisterClaim is the second guard under the claim lock: nothing finished
// or tracked the key in the meantime.
func CanRegisterClaim(ready, finished, existing bool) bool {
	return ready && !finished && !existing
}

// CanDeliver is the post-answer guard: this goroutine still owns the claim, the
// ask is not finished, the connection and joined thread are current and not
// provisional, and the request context is alive.
func CanDeliver(claimCurrent, finished, ready, joined, provisional, ctxDone bool) bool {
	return claimCurrent && !finished && ready && joined && !provisional && !ctxDone
}

// ValidRemoteResolution is the acceptance predicate for a hub answer. The
// request must succeed with a live context; dismiss/remembered/late answers are
// rejected; a supervisor decision is accepted only for a permission on a
// verified child or direct task answered by the assistant; cancellations must match the card's
// cancel policy.
func ValidRemoteResolution(reqErr, ctxErr error, res proto.Resolution, fromSupervisor bool, ix proto.Interaction, declineSupported ...bool) bool {
	validCancel := ix.Kind != proto.IxQuestion || (ix.CanCancel && res.IsQuestionCancel())
	decline := true
	if len(declineSupported) > 0 {
		decline = declineSupported[0]
	}
	// A plain refusal by the assistant grants nothing and Codex always takes it, so it counts without a supervisor's mark.
	refused := ix.Kind == proto.IxPermission && res.ValidSupervisorPermissionDecision(true) && !*res.Allow
	validSupervisor := !fromSupervisor || ix.Kind == proto.IxPermission && res.ValidSupervisorPermissionDecision(decline)
	return (validSupervisor || refused) && reqErr == nil && ctxErr == nil && !res.Dismiss && !res.Remembered &&
		(res.AnsweredBy == "" || fromSupervisor || refused) &&
		!res.Late && (!res.Cancel || validCancel)
}

// CardAgain is ix as it is shown for the second time: it says that the last answer did not reach Codex.
func CardAgain(ix proto.Interaction, lang i18n.Lang) proto.Interaction {
	ix.Reason = strings.TrimSpace(i18n.T(lang, "node-codex-approval.answer_unsent") + "\n" + ix.Reason)
	return ix
}

// keptFor is how long an answer waits for Codex to ask again. It asks at once when a connection is back; an answer from
// longer ago is not given for the owner, who is asked again.
const keptFor = time.Hour

// KeptAnswers has the answers to commands and file changes until Codex says that it has them. When the connection went
// before that, it asks the next one the same question in the same words, start time included, and is told then. The
// owner is not asked twice. The zero value is ready;
// nil keeps nothing.
type KeptAnswers struct {
	mu   sync.Mutex
	kept map[string]keptAnswer // by the question's thread and id: Codex names it so when it has the answer
}

type keptAnswer struct {
	question string
	res      proto.Resolution
	at       time.Time
}

// Keep keeps res for the question r, asked as id with these parameters.
func (k *KeptAnswers) Keep(r RemoteRequest, id string, question json.RawMessage, res proto.Resolution) {
	if k == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.kept == nil {
		k.kept = map[string]keptAnswer{}
	}
	maps.DeleteFunc(k.kept, func(_ string, a keptAnswer) bool { return time.Since(a.at) > keptFor })
	k.kept[r.ThreadID+" "+id] = keptAnswer{CompactJSON(question), res, time.Now()}
}

// Answer is what the owner has already said to this very question.
func (k *KeptAnswers) Answer(r RemoteRequest, id string, question json.RawMessage) (proto.Resolution, bool) {
	if k == nil {
		return proto.Resolution{}, false
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	a, ok := k.kept[r.ThreadID+" "+id]
	return a.res, ok && a.question == CompactJSON(question) && time.Since(a.at) <= keptFor
}

// Settled drops the answer to the question id of a thread: Codex has it, or needs none any more.
func (k *KeptAnswers) Settled(thread, id string) {
	if k == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.kept, thread+" "+id)
}

// RemoteUnanswered is why an answer of the hub does not go to Codex, for the node's log ("" when it does), and whether
// its owner is asked again: not once they left the question to its terminal, or there was no answer at all.
func RemoteUnanswered(reqErr, ctxErr error, res proto.Resolution, fromSupervisor bool, ix proto.Interaction, declineSupported ...bool) (why string, again bool) {
	switch {
	case ValidRemoteResolution(reqErr, ctxErr, res, fromSupervisor, ix, declineSupported...):
		return "", false
	case reqErr != nil && !errors.Is(reqErr, context.DeadlineExceeded) && !errors.Is(reqErr, context.Canceled):
		return "the hub did not take the card", false
	case reqErr != nil || ctxErr != nil:
		return "nobody answered in time", false
	case res.AnsweredBy == proto.AnsweredByTerminal || res.Dismiss && res.AnsweredBy == "" && res.Reason == "":
		return "it is left to its terminal", false
	case res.Dismiss && res.AnsweredBy == "" && strings.Trim(res.Reason, "abcdefghijklmnopqrstuvwxyz_") == "": // a word of the hub's
		return "its card was closed (" + res.Reason + ")", false
	case res.Dismiss:
		return "its card was closed by the hub", false
	case res.Late:
		return "the answer came after the card had ended", true
	case res.Remembered || res.AnsweredBy != "":
		return "it was answered by another than its owner", true
	}
	return "the answer does not fit the question", true
}

// RefusalWords is what Codex is told besides a refusal, and whether the owner wrote it. What a rule of the session or a
// supervisor says is shown as Persona's words, never as the owner's.
func RefusalWords(res proto.Resolution) (text string, owners bool) {
	if text = strings.TrimSpace(res.Message); res.Reason != "" || res.AnsweredBy != "" {
		return prompts.RenderRefusedByPersona(text), false
	}
	return prompts.RenderRefused(text), true
}

// steerParams is turn/steer's input: words for the turn that runs.
type steerParams struct {
	ThreadID       string      `json:"threadId"`
	ExpectedTurnID string      `json:"expectedTurnId"`
	ClientID       string      `json:"clientUserMessageId"`
	Input          []steerText `json:"input"`
}

type steerText struct {
	Type         string     `json:"type"`
	Text         string     `json:"text"`
	TextElements []struct{} `json:"text_elements"`
}

// RefusalSteer is turn/steer's params for the words of a refusal (RefusalWords) within turn: about item, "" for none known.
func RefusalSteer(thread, turn, item string, res proto.Resolution) any {
	text, owners := RefusalWords(res)
	return refusalSteer(thread, turn, item, text, owners)
}

// refusalSteer gives the words an id, which Codex keeps with them: Persona's say so (prompts.SaidByPersona), and the owner's have
// another one, whatever they say.
func refusalSteer(thread, turn, item, text string, owners bool) steerParams {
	id := prompts.RefusalID
	if owners {
		id = prompts.OwnerRefusalID
	}
	return steerParams{thread, turn, id + turn + ":" + item, []steerText{{"text", text, []struct{}{}}}}
}

// TellTurn says text within the turn that r belongs to. When Codex does not answer it says it once more: twice in one turn is
// better than not at all. unsaid: the owner's words are surely not in the conversation, because Codex refused them or the turn
// is over without them; they are a message then, unless the turn was stopped, which says more than they do. What a rule or a
// supervisor says never is one: a rule refuses as often as Codex asks, and each refusal would be one more turn, with nobody
// watching. In doubt only err says so.
func TellTurn(ctx context.Context, call func(ctx context.Context, method string, params, result any) error, r RemoteRequest, text string, owners bool) (unsaid bool, err error) {
	if r.TurnID == "" {
		return owners, errors.New("the request names no turn")
	}
	ask := func(method string, params, result any) error {
		ctx, stop := context.WithTimeout(ctx, 10*time.Second)
		defer stop()
		return call(ctx, method, params, result)
	}
	steer := refusalSteer(r.ThreadID, r.TurnID, r.ItemID, text, owners)
	if err = ask("turn/steer", steer, nil); err == nil {
		return false, nil
	}
	var code interface{ RPCCode() int }
	refused := errors.As(err, &code)
	if !refused && ask("turn/steer", steer, nil) == nil {
		return false, nil
	}
	var page struct {
		Data []struct {
			ID     string          `json:"id"`
			Status string          `json:"status"`
			Items  json.RawMessage `json:"items"`
		} `json:"data"`
	}
	if !owners || ask("thread/turns/list", LatestTurns(r.ThreadID, 3, true), &page) != nil {
		return refused && owners, err
	}
	for _, turn := range page.Data {
		var items any
		if turn.ID != r.TurnID || turn.Status != "interrupted" && json.Unmarshal(turn.Items, &items) != nil {
			continue
		}
		if !refused && strings.Contains(string(marshalJSON(items)), string(marshalJSON(text))) {
			return false, err // they are there, unless the owner refused two actions in the same words
		}
		return refused && turn.Status != "interrupted" || turn.Status == "completed" || turn.Status == "failed", err
	}
	return refused, err
}

// RefusedFollowUp reports whether a non-legacy permission denial with feedback
// should be rendered back into the Codex thread as the next message.
func RefusedFollowUp(method string, ix proto.Interaction, res proto.Resolution) bool {
	return method != "execCommandApproval" && method != "applyPatchApproval" &&
		method != "item/tool/requestUserInput" &&
		ix.Kind == proto.IxPermission && res.Allow != nil && !*res.Allow &&
		strings.TrimSpace(res.Message) != "" && !res.Cancel && res.Action != "cancel"
}
