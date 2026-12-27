package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// inputorchLabel is what the apps call agy on a command-input card.
const inputorchLabel = "Antigravity"

// InputOrchDeps supplies the node-local process discovery, pane and cache
// helpers the command-input orchestration needs. The struct itself stays
// unexported; the alias lets the node shim name the port while the library
// declares no exported-field record.
type InputOrchDeps = inputorchDeps

type inputorchDeps struct {
	// AgentName is the node's agy agent id ("agy").
	AgentName string
	// NotDeliveredCode is the root refusal code for a session that cannot be reached.
	NotDeliveredCode string

	// AgentRows lists every live agent row the node holds (read under n.mu); the
	// orchestration filters the agy panes itself.
	AgentRows func() []InputOrchAgent
	// Agent returns one live agent with its freshly computed status.
	Agent func(id string) (InputOrchAgent, bool)
	// Conversation resolves the conversation of a pane bound to session id.
	Conversation func(id, pane string) string
	// ValidConversation reports whether conversation is a UUID agy accepts.
	ValidConversation func(conversation string) bool
	// RootFor resolves the agy data root holding a conversation.
	RootFor func(conversation string) string
	// Store holds the per-node command-input reading cache.
	Store *InputStore

	// PaneProcesses lists the processes the pane itself runs.
	PaneProcesses func(ctx context.Context, pane string) ([]int, error)
	// ProcessChildren builds the parent-to-children map of the whole process table.
	ProcessChildren func(ctx context.Context) (map[int][]int, error)
	// ProcEnv reads an agy command's environment (nil when it cannot be read).
	ProcEnv func(pid int) map[string]string
	// ProcessStartTime is the start time of one process.
	ProcessStartTime func(pid int) (time.Time, bool)
	// Tasks returns the transcript's reconciled background-task state for a reading.
	Tasks func(root, conversation string, now time.Time) BackgroundTasks
	// PaneTitle fills a session's title from its runtime row or native title.
	PaneTitle func(s *proto.Session, conversation string)

	// CompanionDriving reports whether the agy companion owns the conversation's turn.
	CompanionDriving func(conversation string) bool
	// Dismiss hands the card back to the computer side.
	Dismiss func(session, id string)
	// Logf writes a node log line.
	Logf func(format string, args ...any)
	// Refusal builds the coded RPC error the manager words in the app's language;
	// data is the typed JSON payload the root refusal helper would marshal.
	Refusal func(code, message string, data json.RawMessage) error
	// Unconfirmed builds the delivery-unknown error after a line may have been typed.
	Unconfirmed func(message string) error
}

// InputOrchAgent is the subset of a node agent row the orchestration reads.
type InputOrchAgent = inputorchAgent

type inputorchAgent struct {
	ID     string
	Agent  string
	Pane   string
	Cwd    string
	Status string
}

type inputorchPane struct {
	ID, Pane, Cwd, Conversation string
}

type inputorchWaitingTask struct {
	Conversation, Task string
	Path               string // the task's log
	Size               int64  // the log's size at the prompt
	Prompt, Output     string
	Secret             bool
}

type inputorchConv struct {
	Ended   map[string]bool
	Restart time.Time
}

type inputorchMessageNote struct {
	Task    string
	Restart time.Time
}

// inputorchPanes returns the live agy panes whose conversation is known, in id order.
func inputorchPanes(d InputOrchDeps) []inputorchPane {
	var rows []inputorchPane
	for _, a := range d.AgentRows() {
		if a.Agent == d.AgentName && a.Pane != "" && a.Status != proto.StatusOffline && a.Status != proto.StatusInterrupted {
			rows = append(rows, inputorchPane{ID: a.ID, Pane: a.Pane, Cwd: a.Cwd})
		}
	}
	var out []inputorchPane
	for _, r := range rows {
		if r.Conversation = d.Conversation(r.ID, r.Pane); r.Conversation != "" {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b inputorchPane) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// inputorchWaiting returns the tasks of p's conversation stopped at a prompt. With
// quiet the prompt must have been unchanged for the quiet span and the pane's
// process reading must still show an agy command; without quiet the prompt only
// has to be there and the caller reads the processes itself.
func inputorchWaiting(d InputOrchDeps, ctx context.Context, p inputorchPane, now time.Time, quiet bool) []inputorchWaitingTask {
	logs := inputorchTaskLogs(d, p, now)
	if len(logs) == 0 {
		return nil
	}
	words := inputorchWordsOf(d, p.Conversation, now)
	var out []inputorchWaitingTask
	for _, c := range logs {
		if quiet && !d.Store.quietFor(c.path, c.info, now) {
			continue
		}
		prompt, output, secret, ok := agyinput.LogPrompt(c.path, c.info.Size())
		if !ok {
			continue
		}
		if words.over(ctx, d, p, c.task, c.info) {
			d.Store.markOver(c.path, c.info, now)
			continue
		}
		if quiet {
			// A prompt nobody can answer any more: the command that printed it no longer runs.
			if scan := inputorchPaneScanKept(d, ctx, p.Pane, now); scan.None() && c.info.ModTime().Before(scan.At()) {
				d.Store.markOver(c.path, c.info, now)
				continue
			}
		}
		out = append(out, inputorchWaitingTask{Conversation: p.Conversation, Task: c.task, Path: c.path, Size: c.info.Size(),
			Prompt: prompt, Output: output, Secret: secret})
	}
	return out
}

// inputorchTaskFile is a task log of a conversation: the task's name, the log's path and how it looks.
type inputorchTaskFile struct {
	task, path string
	info       os.FileInfo
}

// inputorchTaskLogs returns the task logs of p's conversation written in the last day, but those known to be over.
func inputorchTaskLogs(d InputOrchDeps, p inputorchPane, now time.Time) []inputorchTaskFile {
	dir := filepath.Join(d.RootFor(p.Conversation), "brain", p.Conversation, ".system_generated", "tasks")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var found []inputorchTaskFile
	for _, e := range entries {
		task, ok := strings.CutSuffix(e.Name(), ".log")
		if !ok || !agyinput.TaskRe.MatchString(task) || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil || info.Size() == 0 || now.Sub(info.ModTime()) > agyinput.MaxAge {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if d.Store.isOver(path, info, now) {
			continue
		}
		found = append(found, inputorchTaskFile{task, path, info})
	}
	return found
}

// inputorchWords is what a conversation says of its tasks for one reading.
type inputorchWords struct {
	conversation, root string
	now                time.Time
	conv               inputorchConv
	tasks              *BackgroundTasks
	started            *time.Time
}

func inputorchWordsOf(d InputOrchDeps, conversation string, now time.Time) *inputorchWords {
	root := d.RootFor(conversation)
	dir := filepath.Join(root, "brain", conversation, ".system_generated", "messages")
	return &inputorchWords{conversation: conversation, root: root, now: now, conv: d.Store.messages(conversation, dir, now)}
}

// over says whether task, its log looking as info, waits for nothing any more.
func (w *inputorchWords) over(ctx context.Context, d InputOrchDeps, p inputorchPane, task string, info os.FileInfo) bool {
	if w.conv.Ended[task] || (!w.conv.Restart.IsZero() && !info.ModTime().After(w.conv.Restart)) {
		return true
	}
	if w.tasks == nil {
		tasks := d.Tasks(w.root, w.conversation, w.now)
		w.tasks = &tasks
	}
	if w.tasks.taskOver(w.conversation+"/"+task, info.ModTime()) {
		return true
	}
	if w.started == nil {
		started := inputorchPaneStart(d, ctx, p.Pane, w.now)
		w.started = &started
	}
	return !w.started.IsZero() && info.ModTime().Before(*w.started)
}

// inputorchPaneStart returns when the agy running pane started, zero when that
// cannot be told (cached by the store for agyinput.StartKeep).
func inputorchPaneStart(d InputOrchDeps, ctx context.Context, pane string, now time.Time) time.Time {
	if s, ok := d.Store.started(pane, now); ok {
		return s
	}
	var start time.Time
	if pids, err := d.PaneProcesses(ctx, pane); err == nil {
		for _, pid := range pids {
			if t, ok := d.ProcessStartTime(pid); ok && (start.IsZero() || t.Before(start)) {
				start = t
			}
		}
	}
	d.Store.setStarted(pane, start, now)
	return start
}

// InputOrchCards builds the cards of the commands waiting for input in agy panes,
// for the node's card list (syncCodexCards).
func InputOrchCards(d InputOrchDeps, ctx context.Context) []proto.Interaction {
	if runtime.GOOS == "windows" { // agy's environment cannot be read there, so no answer could reach a task
		return nil
	}
	snapGen := d.Store.snapshotGen()
	now := time.Now()
	var cards []proto.Interaction
	for _, p := range inputorchPanes(d) {
		for _, w := range inputorchWaiting(d, ctx, p, now, true) {
			cards = append(cards, inputorchCard(d, p, w, now))
		}
	}
	d.Store.pruneAt(now, snapGen)
	return cards
}

// inputorchCard is w's card, made once per id: the same CreatedAt and title on every list.
func inputorchCard(d InputOrchDeps, p inputorchPane, w inputorchWaitingTask, now time.Time) proto.Interaction {
	id := agyinput.CommandID(w.Conversation, w.Task, w.Size)
	if ix, ok := d.Store.card(id, now); ok {
		return ix
	}
	title := proto.Session{Cwd: p.Cwd}
	d.PaneTitle(&title, w.Conversation)
	if title.Title == "" && p.Cwd != "" {
		title.Title = filepath.Base(p.Cwd)
	}
	ix := InputOrchNewCard(id, p.ID, title.Title, p.Cwd, d.AgentName, inputorchLabel, now, proto.CommandInput{
		Command: inputorchTaskCommand(d, w.Conversation, w.Task), Task: w.Task, Prompt: w.Prompt, Output: w.Output, Masked: w.Secret,
	})
	d.Store.keepCard(id, ix, now)
	return ix
}

// InputOrchNewCard builds one command-input interaction for a waiting task.
func InputOrchNewCard(id, session, title, cwd, agent, label string, now time.Time, in proto.CommandInput) proto.Interaction {
	input, _ := json.Marshal(in)
	return proto.Interaction{
		ID: id, SessionID: session, SessionTitle: title, Cwd: cwd, Kind: proto.IxPermission,
		CreatedAt: now.UTC(), ExpiresAt: now.Add(agyinput.MaxAge).UTC(), ToolName: proto.CommandInputTool, ToolInput: input,
		Summary: i18n.T(i18n.Default, "command-input.summary", i18n.Args{"prompt": in.Prompt}),
		Fields: []proto.Field{{Key: proto.CommandInputField, Label: in.Prompt, Secret: true,
			Placeholder: i18n.T(i18n.Default, "command-input.placeholder")}},
		Agent: agent, AgentLabel: label,
	}
}

// inputorchTaskCommand is the command a task runs, as its start step describes it.
func inputorchTaskCommand(d InputOrchDeps, conversation, task string) string {
	path := filepath.Join(d.RootFor(conversation), "brain", conversation, agytranscript.TranscriptPath)
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	return agyinput.TaskCommandAt(f, info.Size(), conversation, task)
}

// InputOrchAnswer types the owner's answer to a command-input card into its task.
func InputOrchAnswer(d InputOrchDeps, ctx context.Context, session, id string, r proto.Resolution) error {
	switch {
	case r.Cancel:
		return fmt.Errorf("a command's prompt cannot be closed without an answer")
	case r.Dismiss || r.Allow == nil || !*r.Allow:
		d.Dismiss(session, id)
		return nil
	}
	line := r.Values[proto.CommandInputField]
	if problem := proto.CommandInputLineProblem(line); problem != "" {
		data, _ := json.Marshal(struct {
			Problem string `json:"problem"`
		}{Problem: problem})
		return d.Refusal(agyinput.CodeLine, i18n.T(i18n.Default, "command-input.line_"+problem), data)
	}
	now := time.Now()
	p, w, err := inputorchCardFor(d, ctx, session, id, now)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, agyinput.SendWait)
	defer cancel()
	scan, err := inputorchScan(d, ctx, p.Pane, now)
	if err == nil && scan.None() {
		d.Logf("command input %s: no command of agy's runs under the pane any more", id)
		if info, statErr := os.Stat(w.Path); statErr == nil && info.Size() == w.Size {
			d.Store.markOver(w.Path, info, now)
		}
		return inputorchGone(d, session, id)
	}
	var ls agyinput.LS
	if err == nil {
		ls, err = scan.LanguageServer()
	}
	if err != nil {
		d.Logf("command input %s: %v", id, err)
		return d.Refusal(agyinput.CodeUnreachable, i18n.T(i18n.Default, "command-input.unreachable"), nil)
	}
	if err := ls.SendTaskInput(ctx, w.Conversation, w.Task, line); err != nil {
		d.Logf("command input %s: %v", id, err) // the error never holds the line or the token
		if errors.Is(err, agyinput.ErrUnconfirmed) {
			// The request went out: agy may have typed the line. Not "nothing typed", so sending it again is the
			// owner's call after a look at the command (the card stays, saying so).
			return d.Unconfirmed(i18n.T(i18n.Default, "command-input.unconfirmed"))
		}
		return d.Refusal(agyinput.CodeRefused, i18n.T(i18n.Default, "command-input.refused", i18n.Args{"reason": err.Error()}), nil)
	}
	d.Logf("command input %s: typed a line into %s", id, w.Task)
	d.Dismiss(session, id)
	return nil
}

// inputorchGone ends card id of session: nothing was typed, and the card is not listed again.
func inputorchGone(d InputOrchDeps, session, id string) error {
	d.Dismiss(session, id)
	return d.Refusal(agyinput.CodeGone, i18n.T(i18n.Default, "command-input.gone"), nil)
}

// inputorchCardFor returns the pane and task of card id of session while the task still waits on the prompt the card
// was made from. Otherwise it is the refusal to answer: prompt_changed when the output went on past the prompt (or the
// card is not known here), command_input_gone when the task waits for nothing any more.
func inputorchCardFor(d InputOrchDeps, ctx context.Context, session, id string, now time.Time) (inputorchPane, inputorchWaitingTask, error) {
	moved := d.Refusal(screen.PromptChanged, i18n.T(i18n.Default, "command-input.prompt_changed"), nil)
	for _, p := range inputorchPanes(d) {
		if p.ID != session {
			continue
		}
		for _, w := range inputorchWaiting(d, ctx, p, now, false) {
			if agyinput.CommandID(w.Conversation, w.Task, w.Size) == id {
				return p, w, nil
			}
		}
		// Not waiting on that prompt: over, when the card's task is (its log as it looks now), else moved on.
		task := d.Store.cardTask(id)
		if task == "" {
			return p, inputorchWaitingTask{}, moved
		}
		path := filepath.Join(d.RootFor(p.Conversation), "brain", p.Conversation, ".system_generated", "tasks", task+".log")
		info, err := os.Stat(path)
		if err != nil || d.Store.isOver(path, info, now) || inputorchWordsOf(d, p.Conversation, now).over(ctx, d, p, task, info) {
			d.Logf("command input %s: the task waits for nothing any more", id)
			return p, inputorchWaitingTask{}, inputorchGone(d, session, id)
		}
		return p, inputorchWaitingTask{}, moved
	}
	return inputorchPane{}, inputorchWaitingTask{}, moved
}

// inputorchScan reads the processes under pane, breadth first from what the pane runs, up to the first of agy's
// commands. The traversal and language-server rule live in agyinput; the node supplies process discovery.
func inputorchScan(d InputOrchDeps, ctx context.Context, pane string, now time.Time) (agyinput.PaneScan, error) {
	roots, err := d.PaneProcesses(ctx, pane)
	if err != nil {
		return agyinput.PaneScan{}, fmt.Errorf("the pane's processes: %w", err)
	}
	if len(roots) == 0 {
		return agyinput.PaneScan{}, errors.New("the pane runs no process the engine names")
	}
	children, err := d.ProcessChildren(ctx)
	if err != nil {
		return agyinput.PaneScan{}, fmt.Errorf("the process table: %w", err)
	}
	return agyinput.ScanProcessTreeAt(ctx, roots, children, d.ProcEnv, now)
}

// inputorchPaneScanKept returns a reading of pane's processes for the card list, at most agyinput.ScanKeep old. A
// reading that failed counts as one that could not tell. The language server is not kept.
func inputorchPaneScanKept(d InputOrchDeps, ctx context.Context, pane string, now time.Time) agyinput.PaneScan {
	if s, ok := d.Store.scan(pane, now); ok {
		return s
	}
	s, err := inputorchScan(d, ctx, pane, now)
	if err != nil {
		s = agyinput.NewPaneScan(now)
		s.SetUnread(true)
	}
	s.ClearLS()
	d.Store.setScan(pane, s)
	return s
}

// InputOrchReadProcEnv reads the two language-server variables from pid's environment as it was started. A missing
// process reads as no variables; an unreadable environment reads as nil.
func InputOrchReadProcEnv(readEnv func(pid int) (string, error), pid int) map[string]string {
	env, err := readEnv(pid)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return map[string]string{}
	case err != nil || env == "":
		return nil
	}
	return agyinput.ReadProcEnvBlob(env)
}

// inputorchReadMessages reads the given message files and parses what each says of the conversation's tasks.
func inputorchReadMessages(dir, conversation string, names []string) map[string]inputorchMessageNote {
	notes := map[string]inputorchMessageNote{}
	for _, name := range names {
		if task, restart, ok := ReadTaskMessage(filepath.Join(dir, name), conversation); ok {
			notes[name] = inputorchMessageNote{Task: task, Restart: restart}
		}
	}
	return notes
}

// inputorchTerminalDirect sends a language-server call to the conversation of the agy pane id, after the same
// session, conversation and companion checks as the node's historical terminal direct send.
func inputorchTerminalDirect(d InputOrchDeps, ctx context.Context, id string, call func(agyinput.LS, context.Context, string) error) error {
	a, ok := d.Agent(id)
	if !ok || a.Agent != d.AgentName || a.Pane == "" || a.Status == proto.StatusOffline || a.Status == proto.StatusInterrupted {
		return d.Refusal(d.NotDeliveredCode, i18n.T(i18n.Default, "rpc-errors.not_delivered"), nil)
	}
	conversation := d.Conversation(id, a.Pane)
	if !d.ValidConversation(conversation) {
		return d.Refusal(d.NotDeliveredCode, i18n.T(i18n.Default, "rpc-errors.not_delivered"), nil)
	}
	ctx, cancel := context.WithTimeout(ctx, agyinput.SendWait)
	defer cancel()
	ls, err := inputorchLanguageServer(d, ctx, a.Pane)
	if err != nil {
		return err
	}
	if d.CompanionDriving(conversation) {
		data, _ := json.Marshal(struct {
			Reason string `json:"reason"`
		}{Reason: "agy_acp_active"})
		return d.Refusal(d.NotDeliveredCode, i18n.T(i18n.Default, "rpc-errors.not_delivered"), data)
	}
	return call(ls, ctx, conversation)
}

// inputorchLanguageServer is the language server of the agy running pane.
func inputorchLanguageServer(d InputOrchDeps, ctx context.Context, pane string) (agyinput.LS, error) {
	scan, err := inputorchScan(d, ctx, pane, time.Now())
	if err != nil {
		return agyinput.LS{}, err
	}
	return scan.LanguageServer()
}
