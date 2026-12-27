// Package journalwire holds the rows of an Orca chat's journal as Orca writes them (agentSession.history and
// agentSession.item; docs/integrations/orca.md "Structured sessions", Content). The journal grows with every Orca
// version, so kinds, roles and block types not named here stay readable, and a field of another shape than the one
// here reads as empty: it never costs the row, nor the row its page (JournalItem.UnmarshalJSON).
//
//persona:layer contract
package journalwire

import (
	"encoding/json"
	"errors"
)

// The kinds of a row (JournalBody.Kind) Persona reads. Orca writes others: prompts (cards), more bookkeeping. A turn's
// row stands where the turn began, after the message that began it.
const (
	KindMessage   = "message"
	KindTurn      = "turn"
	KindToolCall  = "tool-call"
	KindDiff      = "diff"
	KindStatus    = "status"
	KindAgent     = "agent-start"
	KindSchedule  = "automation-saved"
	KindRunFailed = "automation-run-not-started"
	KindItemNote  = "bot-item-note"
)

// The roles of a message row and the types of its blocks. A tool call is a row of its own (KindToolCall) in every
// version checked (1.4.277 to 1.4.322); its block form is an older one, still in chats imported from a transcript and,
// for a question Codex asks without waiting, in Codex's replies.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleReasoning = "reasoning"
	RoleSystem    = "system"

	BlockText       = "text"
	BlockToolCall   = "tool-call"
	BlockToolResult = "tool-result"
	BlockTask       = "background-task"
	BlockSubagent   = "subagent"
	BlockImage      = "image-ref"
)

// JournalReset is why Orca could not go on from a page's cursor, in its own word. ResetEpochChanged: the chat was
// rewound or cleared, and no place of its old journal counts any more. Every other one says that the journal does not
// know that place: past its end (cursor_ahead), or, for an "after" page, older than the events it keeps, a day's and at
// most 4,096 (cursor_compacted, journal_gap, schema_unreadable). The rows themselves are all still there.
type JournalReset string

// ResetEpochChanged is the reset of a cursor from another epoch.
const ResetEpochChanged JournalReset = "epoch_changed"

func (r JournalReset) Error() string { return "orca history: " + string(r) }

// CallState is how far a tool call is.
type CallState string

const (
	CallRunning   CallState = "running"
	CallCompleted CallState = "completed"
	CallFailed    CallState = "failed"
)

// CallInterrupted is JournalBody.EndedAs of a call its turn's end cut off.
const CallInterrupted = "interrupted"

// The ids a row names beside its own.
type (
	// CallID is a tool call's id, the provider's own.
	CallID string
	// AgentID is a subagent of the chat.
	AgentID string
	// JournalTaskID is a background task id in Orca's own journal (the taskId
	// field), an external provider identity rather than a Persona task id.
	JournalTaskID string
)

// CallInput is a tool call's input as the provider gave it: an object nearly always, any JSON value possible.
type CallInput []byte

// UnmarshalJSON keeps the value as written.
func (in *CallInput) UnmarshalJSON(b []byte) error {
	*in = append((*in)[:0], b...)
	return nil
}

// MarshalJSON writes the value as it was read.
func (in CallInput) MarshalJSON() ([]byte, error) {
	if len(in) == 0 {
		return []byte("null"), nil
	}
	return in, nil
}

// JournalItem is one row of the journal. Sequence is its place: the journal's sequence when it was first written,
// which writing it again (Revision) never moves, so a page after a cursor brings rows from before it too. Rows written
// together share a Sequence and are told apart by SequenceIndex.
type JournalItem struct {
	ItemID        string      `json:"itemId"`
	Revision      int64       `json:"revision"`
	Sequence      int64       `json:"sequence"`
	SequenceIndex int64       `json:"sequenceIndex,omitempty"`
	ObservedAt    int64       `json:"observedAt"`
	Body          JournalBody `json:"body"`
	// AgentID: a subagent wrote the row, not the chat's own agent.
	AgentID AgentID `json:"agentId,omitempty"`
	// Shortened: Orca cut something of the row for this page (an output or a patch past 16 KiB); agentSession.item has
	// it whole.
	Shortened bool `json:"shortened,omitempty"`
}

// UnmarshalJSON reads a row, a field whose shape is not the one known here (a newer Orca's) as empty.
func (it *JournalItem) UnmarshalJSON(b []byte) error {
	type plain JournalItem
	var shape *json.UnmarshalTypeError
	if err := json.Unmarshal(b, (*plain)(it)); err != nil && !errors.As(err, &shape) {
		return err
	}
	return nil
}

// JournalBody is what a row says. Kind tells which of the groups below it fills.
type JournalBody struct {
	Kind string `json:"kind"`

	// A message: who says it (user, assistant, reasoning, system) and its blocks.
	Role   string         `json:"role,omitempty"`
	Blocks []JournalBlock `json:"blocks,omitempty"`
	// Who wrote a user message when nobody typed it in Orca: a scheduled task's run (AutomationRun), another agent
	// (From), someone in a chat app (Asker), Orca itself (Origin alone), or a command run for the chat (Command).
	Origin        string          `json:"origin,omitempty"`
	AutomationRun *JournalRun     `json:"automationRun,omitempty"`
	From          *JournalSenders `json:"from,omitempty"`
	Asker         *JournalAsker   `json:"asker,omitempty"`
	Command       *JournalCommand `json:"command,omitempty"`

	// A status: Orca's own line about the chat, how serious it is (warning, error, failure…; mostly none) and what it
	// is about (compaction, automation-result, bot-memory-updated…), with that note's own facts.
	Text         string             `json:"text,omitempty"`
	Tone         string             `json:"tone,omitempty"`
	Presentation string             `json:"presentation,omitempty"`
	Compaction   *JournalCompaction `json:"compaction,omitempty"`
	RunResult    *JournalRunResult  `json:"automationResult,omitempty"`
	AgentSwitch  *JournalSwitch     `json:"harnessSwitch,omitempty"`
	BotRequest   *JournalRequest    `json:"botRequest,omitempty"`
	SentRequest  *JournalRequest    `json:"sentSessionRequest,omitempty"`
	// Frame is the provider's own event behind a status, when Orca kept it (Codex's plan).
	Frame *JournalFrame `json:"providerFrame,omitempty"`

	// A tool call: the provider's name for the tool and its input, how far it is, and once it ended what it gave. A
	// turn has only how far it is.
	CallID     CallID       `json:"callId,omitempty"`
	Name       string       `json:"name,omitempty"`
	Input      CallInput    `json:"input,omitempty"`
	State      CallState    `json:"state,omitempty"`
	EndedAs    string       `json:"endedAs,omitempty"`
	ExitCode   *int         `json:"exitCode,omitempty"`
	DurationMS *float64     `json:"durationMs,omitempty"`
	Output     *JournalText `json:"output,omitempty"`
	// MCP is the server and tool of an MCP call; WebResults the pages a web search found.
	MCP        *JournalMCP   `json:"mcpIdentity,omitempty"`
	WebResults []JournalPage `json:"webSearchResults,omitempty"`

	// A file change: the file (or "<n> files" with each of them in Paths) and the change as a unified diff.
	Path  string       `json:"path,omitempty"`
	Paths []string     `json:"paths,omitempty"`
	Patch *JournalText `json:"patch,omitempty"`

	// A scheduled task saved in the chat (Change: created, updated), or a run of one that could not start (Run, Reason).
	Change     string             `json:"change,omitempty"`
	Automation *JournalAutomation `json:"automation,omitempty"`
	Run        *JournalRun        `json:"run,omitempty"`
	Reason     string             `json:"error,omitempty"`

	// Changes of a bot's items.
	Entries []JournalItemChange `json:"entries,omitempty"`

	// An agent the chat's own agent set to work in a terminal or chat of its own (Worker; older versions name only its
	// provider, Agent), and its task.
	Task   string         `json:"task,omitempty"`
	Agent  string         `json:"agent,omitempty"`
	Worker *JournalWorker `json:"worker,omitempty"`
}

// JournalBlock is one block of a message row.
type JournalBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	Tone string `json:"tone,omitempty"`

	// A tool call and its result in their block form.
	Name    string    `json:"name,omitempty"`
	Input   CallInput `json:"input,omitempty"`
	Output  string    `json:"output,omitempty"`
	CallID  CallID    `json:"callId,omitempty"`
	IsError bool      `json:"isError,omitempty"`

	// A picture: a file on this computer or an address.
	Path string `json:"path,omitempty"`
	URL  string `json:"url,omitempty"`

	// A background task (TaskID, TaskKind) or a subagent (Subagent, LastMessage): what it is called, how far it is, the
	// call that started it, and what it came to (Summary; Failure when it failed).
	State       string        `json:"state,omitempty"`
	Summary     string        `json:"summary,omitempty"`
	TaskID      JournalTaskID `json:"taskId,omitempty"`
	TaskKind    TaskKind      `json:"kind,omitempty"`
	Label       string        `json:"label,omitempty"`
	StartedBy   CallID        `json:"parentToolUseId,omitempty"`
	OutputFile  string        `json:"outputFile,omitempty"`
	Failure     string        `json:"error,omitempty"`
	Subagent    AgentID       `json:"id,omitempty"`
	LastMessage string        `json:"lastMessage,omitempty"`
}

// TaskKind is what a background task is.
type TaskKind string

const (
	TaskCommand  TaskKind = "command"
	TaskMonitor  TaskKind = "monitor"
	TaskAgent    TaskKind = "agent"
	TaskWorkflow TaskKind = "workflow"
)

// The states of a background task (JournalBlock.State) once it ended, as Orca words them, and of a subagent.
const (
	TaskDone    = "done"
	TaskBlocked = "blocked" // it failed
	TaskIdle    = "idle"    // it was stopped

	AgentCompleted = "completed"
	AgentFailed    = "failed"
	AgentStopped   = "stopped"
)

// What a status row is about (JournalBody.Presentation), of the ones Persona shows. The rest is Orca's bookkeeping (what
// it told a bot, a tidy-up, an offer to connect an app).
const (
	NoteCompaction  = "compaction"
	NoteRunResult   = "automation-result"
	NoteMemory      = "bot-memory-updated"
	NoteAgentSwitch = "harness-switched"
	NoteBotRequest  = "bot-request"
	NoteSentRequest = "sent-session-request"
	NoteTooLarge    = "history-item-too-large"
	NoteRepaired    = "history-repaired"
	NoteNewHome     = "continued-in-new-home"
)

// JournalText is a text Orca may have cut: its first bytes, its whole size, and whether something is missing.
type JournalText struct {
	Head       string `json:"head"`
	ByteLength int    `json:"byteLength,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
}

// JournalMCP names an MCP call's server and tool.
type JournalMCP struct {
	Server string `json:"server"`
	Tool   string `json:"tool"`
}

// JournalPage is a page a web search found.
type JournalPage struct {
	Title string `json:"title,omitempty"`
	URL   string `json:"url"`
}

// JournalCompaction is the context's size before a compaction, and whether it ran on its own in a quiet chat.
type JournalCompaction struct {
	TokensBefore int  `json:"tokensBefore,omitempty"`
	Idle         bool `json:"idle,omitempty"`
}

// JournalAutomation is one of Orca's scheduled tasks.
type JournalAutomation struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled,omitempty"`
}

// JournalRun is a run of a scheduled task.
type JournalRun struct {
	Automation JournalAutomation `json:"automation"`
}

// RunFinished is JournalRunResult.Outcome of a run that ended well.
const RunFinished = "finished"

// JournalRunResult is what a scheduled task's run came to, noted in the chat it reports to.
type JournalRunResult struct {
	AutomationName string `json:"automationName"`
	Outcome        string `json:"outcome"`
	Result         string `json:"result,omitempty"`
}

// JournalSwitch is a chat going on with another agent, or another model of the same one.
type JournalSwitch struct {
	FromAgent      string `json:"fromAgent"`
	ToAgent        string `json:"toAgent"`
	FromModel      string `json:"fromModel,omitempty"`
	ToModel        string `json:"toModel,omitempty"`
	FromModelLabel string `json:"fromModelLabel,omitempty"`
	ToModelLabel   string `json:"toModelLabel,omitempty"`
}

// JournalRequest is a request the chat sent to another bot (ToBotName) or chat (Recipient).
type JournalRequest struct {
	ToBotName string `json:"toBotName,omitempty"`
	Recipient string `json:"recipient,omitempty"`
	Subject   string `json:"subject,omitempty"`
}

// The events (JournalFrame.Event) Persona reads: Codex's plan, whose payload holds the whole to-do list, and Orca's own
// mark (FrameOrca) between a reply that was finished and what the agent went on to do in the same turn.
const (
	FramePlan     = "notification:turn/plan/updated"
	FrameReplyEnd = "reply-boundary"
	FrameOrca     = "orca"
)

// JournalFrame is a provider's own event as Orca kept it.
type JournalFrame struct {
	Provider string      `json:"provider"`
	Event    string      `json:"kind"`
	Payload  JournalText `json:"payload"`
}

// The events of an item change Persona shows: the item was made, or its status changed.
const (
	ItemMade   = "made"
	ItemStatus = "status"
)

// JournalItemChange is one change of one of a bot's items.
type JournalItemChange struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Event  string `json:"event"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
}

// JournalSenders are the agents a message came from.
type JournalSenders struct {
	Senders []JournalSender `json:"senders,omitempty"`
}

// JournalSender is one of them; Orca knows no name for some (its own notice about a bot's items).
type JournalSender struct {
	Name string `json:"name,omitempty"`
}

// OriginAutomation is JournalBody.Origin of a scheduled task's run, OriginConnector of a message from a chat app.
const (
	OriginAutomation = "automation-run"
	OriginConnector  = "connector"
)

// AskerRole is who a person in a chat app is to the bot.
type AskerRole string

// AskerOwner: the bot's owner wrote it, from the chat app.
const AskerOwner AskerRole = "owner"

// JournalAsker is the person in a chat app a message came from.
type JournalAsker struct {
	Name string    `json:"name,omitempty"`
	Role AskerRole `json:"role,omitempty"`
}

// JournalCommand is a slash command run in the chat; Idle: Orca ran it on its own in a quiet chat.
type JournalCommand struct {
	Name string `json:"name"`
	Idle bool   `json:"idle,omitempty"`
}

// JournalWorker is the agent a chat's agent set to work.
type JournalWorker struct {
	Name  string `json:"name,omitempty"`
	Agent string `json:"agent,omitempty"`
}
