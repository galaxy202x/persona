package lark

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/pushrefuse"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Host is what the module's assistant layer needs of the core: the assistant's Service, through
// internal/larkhost.Host, which has the same methods (internal/modules/all checks it). Each takes and gives only what
// both sides can name: the standard library's, internal/botcard's, internal/channel's and the contract packages'.
// What each method is for is said there; the comments here are the module's own.
type Host interface {
	Post(ctx context.Context, to assistantwire.ChannelTarget, replyTo string, card *botcard.Card, fallback, key string) (string, error)
	Note(ctx context.Context, to assistantwire.ChannelTarget, replyTo, text string)
	UpdateCard(ctx context.Context, messageID string, card *botcard.Card) error

	ThreadOf(todoID string) (chatID, threadID string, ok bool)
	DeliverTopicLine(ctx context.Context, todoID, chatID, threadID, anchor, key, text string, send func() error) error

	RunCtx() context.Context
	SendAs(ctx context.Context, kind, machine, session string) context.Context
	Call(ctx context.Context, method string, params, out any) error
	CallApp(ctx context.Context, app, method string, params, out any) error
	PostContent(ctx context.Context, to assistantwire.ChannelTarget, replyTo, content, fallback, key string) (string, error)
	LinkNamer(ctx context.Context) func(*url.URL) string
	OpenButton(ctx context.Context, machine, session string) botcard.Button
	AnswerDefinitelyRejected(err error) bool
	StepParts(l i18n.Lang, it proto.Item) (verb, detail string)
	RunProgress(r *channel.Run) assistantwire.RunProgress

	RunExt(r *channel.Run, key string) string
	RunExts(r *channel.Run, keys ...string) map[string]string
	SetRunExt(r *channel.Run, key, value string)
	SetLiveRunExt(r *channel.Run, key, value string)
	RunState(id string, kept bool, make func() any) (state any, done <-chan struct{}, ok bool)
	RunItems(id string) ([]proto.Item, bool)
	RunSteps(id string) []string
	PersistRunExt(id string, state any, still func() bool, ext map[string]string) (live, kept bool)
	SaveRuns()

	Location(ctx context.Context) *time.Location
	WorkbenchAgents(ctx context.Context, now time.Time) (assistantwire.WorkbenchCounts, []assistantwire.WorkbenchAgent)
	WorkbenchInbox(ctx context.Context, l i18n.Lang, projectLimit int) []assistantwire.WorkbenchItem
	WorkbenchItem(id string) (assistantwire.WorkbenchItem, bool)
	WorkbenchBoard(ctx context.Context, l i18n.Lang, web string, now time.Time) []assistantwire.WorkbenchBoardRow
	NextMeeting(ctx context.Context, now time.Time) *assistantwire.WorkbenchMeeting
	TodayBody(ctx context.Context) json.RawMessage
	TasksOverview(ctx context.Context) (cards []*botcard.Card, fallbacks []string)
	DecisionGroupsCards(ctx context.Context) (cards []*botcard.Card, fallbacks []string)
	BoardCard(ctx context.Context, now time.Time) (card *botcard.Card, fallback, said string)
	// OverviewDigest is the server-owned read-only projection consumed by overviewcard.
	OverviewDigest(ctx context.Context, axis string, limit int) (assistantwire.OverviewDigest, error)
	SecondOpinion() assistantwire.CardReview
	FleetReady() bool
	InboxDone(ctx context.Context, id string, dismissed bool) error
	InboxMute(ctx context.Context, source, tag, value, name string) error
	DraftReply(ctx context.Context, id, instruction string, expectedVersion int, strictVersion bool) (item assistantwire.WorkbenchItem, text string, err error)
	ReplyInbox(ctx context.Context, id, text, clientID string, expectedVersion int) (filed bool, err error)

	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
	ForgetTurns()
	RecallRun(messageID string)

	ResolveTarget(ctx context.Context, t assistantwire.ChatTarget) (assistantwire.ChatResolved, error)
	SessionExists(ctx context.Context, machine, session string) bool
	TargetLabel(ctx context.Context, t assistantwire.ChatTarget) string
	Allowed(l i18n.Lang, f assistantwire.FeishuFeatures, t assistantwire.ChatTarget) error
	StartRun(ctx context.Context, rt assistantwire.ChatResolved, t assistantwire.ChatTarget, messageID, text string, images []proto.Image, probe, reaction string, ext map[string]string, start *proto.ExecutionSpec) error
	PVactKey(ctx context.Context) []byte
	Hello(ctx context.Context) assistantwire.Hello
	ReminderTodo(ctx context.Context, todoID string) *prompts.BotTodo
	ReportTodoRecipientInvalid(ctx context.Context, todoID string, code int)

	NoReplyCommand(text string) bool
	ChatNoReply(ctx context.Context, ev botcard.MessageEvent) bool
	ConclusionQuestion(ctx context.Context, ev *botcard.MessageEvent, content *botcard.Content, f assistantwire.FeishuFeatures) bool
	AcceptReply(ctx context.Context, messageID, text string, media bool, parent, root string) bool
	ApproveOwnerAction(ctx context.Context, ev botcard.MessageEvent, text, action string) bool
	ProjectReviewOwnerInput(ctx context.Context, ref, machine, session string) error

	InterruptConversation(ctx context.Context, rt assistantwire.ChatResolved) (kind, message string)
	TurnPending(machine, session string) bool
	// FindInterruptibleRun rechecks match under the channel state lock and calls interrupt under the progress lock alone.
	FindInterruptibleRun(match func(*channel.Run) bool) (guard func(session proto.Session, interrupt func(lastStop string) string))
	Conversations(ctx context.Context) (list []proto.Session, main string)
	ConversationName(sess proto.Session, main string) string
	Devices(ctx context.Context) []assistantwire.Device
	Device(ctx context.Context, id string) (assistantwire.Device, bool)
	Sessions(ctx context.Context, machine string) ([]proto.Session, error)
	UseHerdrTabName(ctx context.Context) bool
	SessionNamesAs(sess proto.Session, preferTab bool) (primary, secondary string)
	FeishuRuns() int
	VisiblePending() []proto.Interaction
	PendingQuestion(ix proto.Interaction) string
	MainChat(ctx context.Context) (main, machine string)
	SessionModelCatalog(context.Context, assistantwire.ChatModelQuery) (assistantwire.ChatModelCatalog, error)
	SwitchSessionModel(context.Context, assistantwire.ChatModelSwitchReq) (assistantwire.ChatModelSwitchResult, error)

	EndedText(l i18n.Lang, status, fallback string) string
	ResolutionText(l i18n.Lang, ix proto.Interaction, r proto.Resolution) string
	ResolveInteractionAt(ctx context.Context, id string, r proto.Resolution, action string, expected *time.Time) (assistantwire.InteractionResolveReceipt, error)
	ValidateClarifyQuestion(text string) error
	ClarifyInteractionAt(ctx context.Context, id, question, clientMsgID, action, chatID, messageID string, expected *time.Time) (bool, error)
	AcceptAction(ctx context.Context, a *botcard.CardAction) (kind, text string)
	BatchDecisionAction(ctx context.Context, a *botcard.CardAction) *botcard.CardResponse
	LaterHandled(ctx context.Context, id string) (bool, error)
	ApplyModel(ctx context.Context, kind string, params map[string]any) error
	StartAgent(ctx context.Context, machine string, params map[string]any) (proto.Session, error)
	StartChannelRun(r *channel.Run)

	AskView(ctx context.Context, ix proto.Interaction) assistantwire.AskView
	AskRoute(ctx context.Context, ix proto.Interaction) assistantwire.AskRoute
	AskSensitive(ctx context.Context, ix proto.Interaction) bool
	AskDirect(ctx context.Context, ix proto.Interaction) bool
	AskPersonaStarted(ctx context.Context, ix proto.Interaction) bool
	SameMachine(a, b string) bool
	AskStateFor(ix proto.Interaction) (ended, pending bool)
	AskPending(id string) (proto.Interaction, bool)

	AgentGone(ix proto.Interaction) bool
	ApprovalNudgeDeadline(ix proto.Interaction) (time.Time, bool)

	EnsureTodosLoaded(ctx context.Context) error
	TodoOfThread(chatID, threadID string) (assistantwire.ChatTodo, bool)
	ThreadNoReply(ctx context.Context, messageID, todoID string, to assistantwire.ChannelTarget)
	ThreadRouteCandidates(ctx context.Context, todoID string) []assistantwire.ChatTarget
	TopicDecision(ctx context.Context, todoID, question, text, messageID string) string
	TopicWake(ctx context.Context, todoID, label, text, key string)
	AskTodoTopicAnswer(ctx context.Context, todoID, text string) (answer string, ok bool)
	SettleAskClaim(ctx context.Context, todoID string, ok bool)
	CloseAskTodo(ctx context.Context, todoID string) error
	TodoTitle(ctx context.Context, words string, l i18n.Lang, linkLabel bool) (title string, retitle bool)
	OpenTodo(ctx context.Context, t assistantwire.ChatOpenTodo) (todoID string, err error)
	// What a proxy reply asks of the core (handoff.go): start its guest, and ask the owner before a confirm reply
	// is posted. The guest is registered before the node starts it.
	StartHandoffGuest(ctx context.Context, handoff, text, launcher string) (machine, session string, err error)
	RaiseHandoffDecision(ctx context.Context, handoff string, req assistantwire.OutsideDecisionRequest) (id string, err error)
	WithdrawHandoffDecision(ctx context.Context, id string)
	// What a group guest asks of the core (guest.go): start its conversation, and send a later question into the one
	// it already has. A conversation the node no longer has returns an error whose text is guestGone (guest.go).
	StartGroupGuest(ctx context.Context, group, text, launcher string, tools []string) (machine, session string, err error)
	SendGroupGuest(ctx context.Context, machine, session, turn, text string) error
}

type start struct {
	Logf                  func(format string, args ...any)
	Timings               func() (one map[string]time.Duration, lists map[string][]time.Duration)
	Now, ChatNow, PostNow func() time.Time
	PostLater             func(d time.Duration, f func())
	ErrOffline            error
}

// Start is what the core gives the layer once, when it is made (internal/larkhost.Start has the same fields and says
// what they are).
type Start = start

// host is the core as the module's code calls it: what it asks (Host), what it was given (Start) and what it works
// out itself (below). Pass s.h.Host to code that looks for a host's optional methods: this type would hide them.
type host struct {
	Host
	Start
}

// Lang is the language of what the bot writes: the request's, else the owner's.
func (h host) Lang(ctx context.Context) i18n.Lang {
	if l := i18n.From(ctx); l != "" {
		return l
	}
	return i18n.Lang(h.Hello(ctx).Locale).Or(i18n.Default)
}

// AnswerLanguage is the language a prompt asks the answer in, for the owner's locale ("" for the default).
func (h host) AnswerLanguage(locale string) string {
	if l := i18n.Lang(locale); i18n.Valid(l) && l != i18n.ZhHans {
		return l.Name()
	}
	return ""
}

// WebBase is the hub's web app without the trailing slash: from its hello, else (an older hub) from the bot's status.
func (h host) WebBase(ctx context.Context) string {
	st := FeishuStatus{PublicURL: h.Hello(ctx).PublicURL}
	if st.PublicURL == "" && h.Call(ctx, assistantwire.FeishuStatusGet, map[string]any{}, &st) != nil {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(st.PublicURL), "/")
}

func (h host) TodoLink(web, todoID string) string { return deeplink.Web(web, deeplink.Todo(todoID)) }

func (h host) SessionLink(web, machine, session string, assistant bool) string {
	if assistant {
		return deeplink.Web(web, deeplink.Conversation(session))
	}
	return deeplink.Web(web, deeplink.Session(machine, session))
}

// OpenLinkButton opens a page of the web app, named by what it opens; nil for an address a card cannot carry.
func (h host) OpenLinkButton(ctx context.Context, web string) botcard.Button {
	u, err := url.Parse(web)
	if err != nil || strings.ContainsAny(web, " \t\r\n") || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil
	}
	return botcard.PageBtn(h.LinkNamer(ctx)(u), web)
}

// FeishuCardChartsEnabled is the owner's switch for charts in cards: on unless the setting says off.
func (h host) FeishuCardChartsEnabled(ctx context.Context) bool {
	var on bool
	ok, err := h.Setting(ctx, assistantwire.FeishuCardChartsSetting, &on)
	return err != nil || !ok || on
}

func (h host) Offline(err error) bool { return errors.Is(err, h.ErrOffline) }

// Unreachable: the call did not reach the hub or did not come back.
func (h host) Unreachable(err error) bool {
	return h.Offline(err) || errors.Is(err, rpc.ErrClosed) || errors.Is(err, context.DeadlineExceeded)
}

// Answered: the hub refused for good, so a status failure does not consume a push retry.
func (h host) Answered(err error) bool {
	var coded interface{ RelayCode() string }
	var re *rpc.Error
	retry := func(code string) bool { return code == "store_unavailable" || code == CodeTryAgain } // the hub asks for another try
	if (errors.As(err, &coded) && retry(coded.RelayCode())) || (errors.As(err, &re) && retry(re.Code)) {
		return false
	}
	return pushrefuse.Answered(err)
}

// Layer is the core's outbound chat port and Feishu turn driver (internal/larkhost.Layer).
type Layer struct {
	h     Host
	turns *turns
	// done and tasks share keyedCoalescer for Agent completion and per-conversation task digests.
	done  *keyedCoalescer[agentDigestEntry]
	tasks *keyedCoalescer[taskDigestEntry]
	// blocks coalesces repeated waiting cards per session.
	blocks *blockCoalescer
}

// New is the layer of one manager's host.
func New(h Host, given Start) *Layer {
	l := &Layer{h: h, turns: newTurns(host{h, given})}
	l.done = newKeyedCoalescer[agentDigestEntry](digestWindow, digestRenotify, digestMost, agentDigestDriver{l: l})
	l.tasks = newKeyedCoalescer[taskDigestEntry](digestWindow, digestRenotify, digestMost, taskDigestDriver{l: l})
	l.blocks = newBlockCoalescer(l)
	// Same turn replayed (mirror retry/redrive) counts once per task window via turn.Turn.
	l.tasks.dedupKey = func(e taskDigestEntry) string { return e.turnID }
	return l
}

// Status is the bot as the hub has it now: on and paired, its switches.
func (l *Layer) Status(ctx context.Context) (assistantwire.FeishuStatus, error) {
	return l.chat().feishuStatus(ctx)
}

// Features are the bot's switches and whether it can post now.
func (l *Layer) Features(ctx context.Context) (assistantwire.FeishuFeatures, bool) {
	return l.chat().feishuFeatures(ctx)
}

// Post sends a card as a reply to replyTo, else into to's chat.
func (l *Layer) Post(ctx context.Context, to assistantwire.ChannelTarget, replyTo string, card *botcard.Card, fallback, key string) (string, error) {
	card = l.chat().stampSecondOpinionDecisionButton(ctx, card)
	return l.h.Post(ctx, to, replyTo, card, fallback, key)
}

// Note writes a line of text under replyTo; a failure is only logged.
func (l *Layer) Note(ctx context.Context, to assistantwire.ChannelTarget, replyTo, text string) {
	l.h.Note(ctx, to, replyTo, text)
}

// Reply writes a line of text under replyTo and says whether it went.
func (l *Layer) Reply(ctx context.Context, to assistantwire.ChannelTarget, replyTo, text, key string, full bool) error {
	return l.chat().botReplyTo(ctx, to, replyTo, text, key, full)
}

// AnswerCards lays out an answer as the bot's cards, each with the text it goes as when the card is refused.
func (l *Layer) AnswerCards(lang i18n.Lang, name func(*url.URL) string, answer string, quiet bool, steps []string, foot string) ([]*botcard.Card, []string) {
	return answerCardParts(answerCards(context.Background(), lang, name, answer, quiet, steps, foot, nil, nil))
}

func answerCardParts(acs []botAnswerCard) ([]*botcard.Card, []string) {
	cards, fallbacks := make([]*botcard.Card, len(acs)), make([]string, len(acs))
	for i, ac := range acs {
		cards[i], fallbacks[i] = ac.card, ac.fallback
	}
	return cards, fallbacks
}

// UpdateCard edits a card the bot sent.
func (l *Layer) UpdateCard(ctx context.Context, messageID string, card *botcard.Card) error {
	card = l.chat().stampSecondOpinionDecisionButton(ctx, card)
	return l.h.UpdateCard(ctx, messageID, card)
}

// ThreadPost queues a line for a to-do's chat thread (thread_posts.go): nothing for a to-do bound to none.
func (l *Layer) ThreadPost(todoID string, ev assistantwire.ThreadEvent) {
	l.turns.sink().s.threadPost(todoID, threadPostFromPort(ev))
}

// TurnProgress shows a run's progress: its progress card, and its agent message in a topic.
func (l *Layer) TurnProgress(ctx context.Context, r *channel.Run, took time.Duration, steps []string, live string) {
	l.turns.sink().progress(ctx, r, took, steps, live)
}

// TurnFolded closes the progress of run o, folded into a later message; owner is the later run's state (RunState),
// nil when it has none.
func (l *Layer) TurnFolded(ctx context.Context, o *channel.Run, owner any) {
	p, _ := owner.(*runLive)
	l.turns.sink().folded(ctx, o, p)
}

// TurnRecalled takes the marks off a recalled message that was folded into a run.
func (l *Layer) TurnRecalled(ctx context.Context, m channel.Folded) { l.turns.sink().recalled(ctx, m) }

// TurnAnswer sends a run's answer (channels_runs.go's channelSink.answer).
func (l *Layer) TurnAnswer(ctx context.Context, r *channel.Run, answer, note string, took time.Duration, final, quiet bool, end channel.End, strictTopic bool) (assistantwire.FeishuAnswerDelivery, error) {
	delivery := assistantwire.FeishuAnswerDelivery{AllRefused: true}
	err := l.turns.sink().answer(ctx, r, answer, note, took, final, quiet, end, strictTopic, &delivery)
	return delivery, err
}

// Wait waits until the layer's background work (the agent messages' workers, the chat's messages being handled) has
// ended, or ctx ends.
func (l *Layer) Wait(ctx context.Context) error { return l.turns.wait(ctx) }

// TurnProgressAfter and TurnProgressIdle are when the first progress card goes out and how long it may stay unchanged.
func (l *Layer) TurnProgressAfter(r *channel.Run) time.Duration {
	return l.turns.sink().progressAfter(r)
}
func (l *Layer) TurnProgressIdle() time.Duration { return l.turns.sink().progressIdle() }

// WorkbenchCommand answers /home, /today and /inbox with the workbench on; false when cmd is none of them.
func (l *Layer) WorkbenchCommand(ctx context.Context, f assistantwire.FeishuFeatures, cmd string) bool {
	return l.turns.sink().s.workbenchCommand(ctx, f, cmd)
}

// WorkbenchNav answers a workbench button ({a: nav}).
func (l *Layer) WorkbenchNav(ctx context.Context, a *botcard.CardAction) *botcard.CardResponse {
	return l.turns.sink().s.workbenchNav(ctx, a)
}

// WorkbenchInboxAction answers an Inbox button of the workbench ({a: ib}).
func (l *Layer) WorkbenchInboxAction(ctx context.Context, a *botcard.CardAction) *botcard.CardResponse {
	return l.turns.sink().s.workbenchInboxAction(ctx, a)
}

// WorkbenchDraftCard renders the same draft card as the action path for an already captured item snapshot.
func (l *Layer) WorkbenchDraftCard(ctx context.Context, it assistantwire.WorkbenchItem, text string, err error, list string) *botcard.Card {
	return l.turns.sink().s.draftCard(ctx, it, text, err, list)
}

// HomeCard is the workbench's home card; said is the card without its "updated at" note.
func (l *Layer) HomeCard(ctx context.Context, f assistantwire.FeishuFeatures) (card *botcard.Card, fallback, said string) {
	return l.turns.sink().s.homeCard(ctx, f)
}

// chat is the layer as the chat's code calls it.
func (l *Layer) chat() core { return l.turns.sink().s }

// ---- the chat's inbound path: the hub's bus hands these over ----

// Message takes the owner's message to the bot (feishu.message): once, and in the background, one at a time in the
// order they came.
func (l *Layer) Message(ctx context.Context, p assistantwire.FeishuMessage) error {
	return l.chat().FeishuMessage(ctx, p)
}

// Menu takes the owner's press on the bot's menu (feishu.menu): in line with the messages, once, and in the
// background (menu.go).
func (l *Layer) Menu(ctx context.Context, p assistantwire.FeishuMenu) error {
	return l.chat().FeishuMenu(ctx, p)
}

// Action answers a press of one of the bot's cards (feishu.card_action, or a companion's); action is the owner's
// action for the card it presses.
func (l *Layer) Action(ctx context.Context, a *botcard.CardAction, action string) *botcard.CardResponse {
	return l.chat().botCardAction(ctx, a, action)
}

// Owner: the bot was paired or unpaired (feishu.owner).
func (l *Layer) Owner(ctx context.Context, p assistantwire.FeishuOwner) { l.chat().FeishuOwner(ctx, p) }

// Recalled: the owner recalled a message in the bot's chat (feishu.recalled).
func (l *Layer) Recalled(p assistantwire.FeishuRecalled) { l.chat().FeishuRecalled(p) }

// View is where the chat's messages go now, and the agents bound to its threads (feishu.view).
func (l *Layer) View(ctx context.Context) assistantwire.FeishuView { return l.chat().FeishuView(ctx) }

// ---- what the core asks of the chat ----

// StatusKept is Status kept a moment: for what looks every second.
func (l *Layer) StatusKept(ctx context.Context) (assistantwire.FeishuStatus, error) {
	return l.chat().feishuStatusKept(ctx)
}

// ForgetStatus drops the status kept (the bot's switches changed).
func (l *Layer) ForgetStatus() { l.chat().feishuForgetStatus() }

// Unpaired: the owner went (from the channels' page): the chat's state and what it waited on go.
func (l *Layer) Unpaired() { l.chat().feishuUnpaired() }

// Route is where a message replying to parent in the thread rooted at root goes.
func (l *Layer) Route(root, parent string) assistantwire.ChatTarget {
	return l.chat().botTargetFor(root, parent)
}

// SetTarget makes the chat's messages go to t.
func (l *Layer) SetTarget(t assistantwire.ChatTarget) { l.chat().setBotCurrent(t) }

// RememberThread binds a message the bot posted to a target: replying to it talks to that target.
func (l *Layer) RememberThread(messageID string, t assistantwire.ChatTarget, title string) {
	l.chat().rememberBotThread(messageID, t, title)
}

// RememberTopicSession binds a group chat topic to a conversation target so follow-up replies route back to it.
func (l *Layer) RememberTopicSession(ctx context.Context, chatID, threadID string, t assistantwire.ChatTarget, title string) {
	l.chat().rememberTopicSession(ctx, chatID, threadID, t, title)
}

// Send passes a message of the chat on to its target and starts the run that answers it.
func (l *Layer) Send(ctx context.Context, ev *botcard.MessageEvent, content botcard.Content, t assistantwire.ChatTarget) error {
	return l.chat().botSend(ctx, ev, content, t)
}

// CardsWaiting is how many cards asking something are open in the chat.
func (l *Layer) CardsWaiting() int { return l.chat().feishuCardsWaiting() }

// CardNudged: the card asking interaction id was nudged under.
func (l *Layer) CardNudged(id string) bool { return l.chat().cardNudged(id) }

// LegacyRuns are the runs an older hub kept in the chat's state, taken out of it (once).
func (l *Layer) LegacyRuns(ctx context.Context) []*channel.Run {
	return l.chat().takeLegacyBotRuns(ctx)
}

// TopicAnchor is the message to reply to in a topic, "" when none is known.
func (l *Layer) TopicAnchor(ctx context.Context, chatID, threadID string) string {
	return l.chat().topicMessage(ctx, chatID, threadID)
}

// NudgeTick nudges under the cards nobody answered that are due.
func (l *Layer) NudgeTick(ctx context.Context) { l.chat().nudgeTick(ctx) }

// Book runs f on the chat's records under the chat's lock, the state read first (the core's cards, standing board
// and companion bots).
func (l *Layer) Book(ctx context.Context, f func(assistantwire.ChatBook)) {
	l.chat().book(ctx, func(b chatBook) { f(b) })
}

// ---- the interaction port: what the core tells the chat of what Persona and the agents ask (asks.go) ----

// AskAnnounced: a new interaction (interaction.announced): its card is posted when the bot's switches want one.
func (l *Layer) AskAnnounced(ix proto.Interaction) { l.chat().feishuInteraction(ix) }

// AskPost posts ix's card whatever the cards switches say, once, unless it ended meanwhile or its agent is gone.
func (l *Layer) AskPost(ctx context.Context, ix proto.Interaction) error {
	return l.chat().postInteractionCard(ctx, ix)
}

// AskWanted: the bot posts a card for ix when it is announced.
func (l *Layer) AskWanted(ctx context.Context, ix proto.Interaction) bool {
	return l.chat().feishuCardWanted(ctx, ix)
}

// AskEnded: ix is over (answered anywhere, withdrawn, expired), how says how: its card says so. inChat: it was taken
// back because the user wrote in the conversation.
func (l *Layer) AskEnded(ix proto.Interaction, how string, inChat bool) {
	l.chat().feishuInteractionEnded(ix, how, inChat)
}

// AskDetached: the cards ids are about to end because their node went away, or their terminal cannot be read (reason);
// they are kept for grace in case they come back (AskBack).
func (l *Layer) AskDetached(ids []string, grace time.Duration, reason string) {
	l.chat().feishuDetach(ids, grace, reason)
}

// AskBack: ix is back on the apps within its grace: its card asks again.
func (l *Layer) AskBack(ix proto.Interaction) { l.chat().feishuCardBack(ix) }

// AsksCatchUp closes the cards whose interaction is over for good; pending are the interactions up now.
func (l *Layer) AsksCatchUp(ctx context.Context, pending map[string]proto.Interaction) {
	l.chat().closeEndedBotCards(ctx, pending, true)
}
func (l *Layer) AskSessionVerified(machine string, sessionIDs []string) {
	l.chat().feishuSessionVerified(machine, sessionIDs)
}

// AskCard and AnsweredCard are the card asking ix and the card it becomes once over, as posted: for the assistant's
// black-box tests of what the cards say of the core. Not part of the port (larkhost.Asks).
func (l *Layer) AskCard(ctx context.Context, ix proto.Interaction) *botcard.Card {
	s := l.chat()
	return interactionCard(s.botLang(ctx), ix, s.h.AskView(ctx, ix))
}

func (l *Layer) AnsweredCard(ctx context.Context, ix proto.Interaction, how string) *botcard.Card {
	return l.chat().answeredCard(ctx, ix, how)
}
