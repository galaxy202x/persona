package assembly

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/modruntime"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// LogicalHistoryPorts are the conversation, physical-call, switch, fleet and feed questions logical history and its
// write core ask of the root. The exported alias names an unexported constructor record, keeping the composition API
// explicit without adding an exported-field record to the domain ratchet.
type LogicalHistoryPorts = logicalHistoryPorts

type logicalHistoryPorts struct {
	// Read Host.
	CachedFeed               func(conversation string, ids []proto.FeedID) []assistantwire.FeedItem
	Canonical                func(machine string) string
	ConversationAvailable    func(ctx context.Context, machine string, id string) error
	Handoff                  func(summary string, recent []prompts.HandoffTurn, partial bool) (json.RawMessage, error)
	HiddenFromExtension      func(ctx context.Context, id string) bool
	HistoryAnswer            func(ctx context.Context, machine string, method string, raw json.RawMessage) (json.RawMessage, bool, error)
	HistoryRewound           func(machine string, sid string)
	Hub                      func() ports.Hub
	IsMain                   func(ctx context.Context, machine string, sid string) bool
	ListedSession            func(ctx context.Context, machine string, sid string) (proto.Session, bool)
	LogicalChanged           func()
	LogicalConversation      func(ctx context.Context, st ports.LogicalConversationStore, machine string, session string) (*db.LogicalConversation, error)
	LogicalRewind            func(ctx context.Context, machine string, call devicewire.NodeCall) (json.RawMessage, bool, error)
	MissingTranscript        func(err error) bool
	PhysicalDevices          func() ports.Devices
	PresentFeed              func(ctx context.Context, items []assistantwire.FeedItem)
	RawFeed                  func(ctx context.Context, conversation string, since time.Time) ([]assistantwire.FeedItem, error)
	ReadPhysical             func(ctx context.Context, machine string, method string, params any) (json.RawMessage, error)
	Refusal                  func(ctx context.Context, code string) error
	SupersedeQuotes          func(ctx context.Context, conversation string, truncatedIDs []string)
	Supervises               func(ctx context.Context, id string) bool
	UnwrittenSegmentReadable func(ctx context.Context, c *db.LogicalConversation, seg logwire.Segment) bool

	// WritePort.
	DeviceLayer                 func() ports.Devices
	Epoch                       func() string
	PhysicalSameMachine         func(a, b string) bool
	PhysicalAliases             func(machine string) []string
	PhysicalLogicalIndex        func(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error)
	LogicalCall                 func(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, bool, error)
	LogicalCaller               func(ctx context.Context, machine, session string) (string, string, *db.LogicalConversation, error)
	NodeRequest                 func(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error)
	NodeAnswer                  func(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error)
	NodeEvent                   func(machine, event string, params json.RawMessage) bool
	Tool                        func(ctx context.Context, call assistantwire.ToolCall) proto.ToolResult
	ModuleRuntime               func() *modruntime.Runtime
	Models                      func() *models.Component
	WakeSchedule                func()
	ActiveSupervisor            func(ctx context.Context, id string) (supervisionstore.Record, bool)
	SupervisionRoleOf           func(ctx context.Context, id string) supervisionrole.Role
	SupervisionRuntimeRefusal   func(ctx context.Context, machine string) error
	ElicitationReachable        func(ix proto.Interaction) bool
	PendingInteractions         func() []proto.Interaction
	SettingsMachineID           func(ctx context.Context) string
	SegmentsEnabled             func(ctx context.Context) bool
	GuestOf                     func(ctx context.Context, machine, session string) ([]string, bool, error)
	Followed                    func(machine, session string) bool
	MachinePhysicallyOffline    func(ctx context.Context, machine string) bool
	ReadNotedSpaces             func(ctx context.Context, ids []string) (map[string]string, error)
	TrackStrictness             func(ctx context.Context, space string) int
	DirectionClearFacts         func(ctx context.Context, id string) (outside, ended, loaded bool)
	LogicalTargetCheck          func(ctx context.Context, machine, launcher string) (supervisionPolicy bool, engine string, err error)
	UnlistedSessionMissing      func(ctx context.Context, machine, session string, matchPrefix bool) bool
	FleetInteraction            func(id string) (live proto.Interaction, local bool, graceEnded bool, exists bool)
	FleetInteractionLive        func(id string) bool
	PersistentOwnerProposal     func(ix proto.Interaction) bool
	ReservedCardError           func(ix proto.Interaction) error
	BusError                    func(err error) error
	ConversationInputHandoff    func(ctx context.Context, st ports.LogicalSwitchStore, c *db.LogicalConversation, segment string) (json.RawMessage, error)
	RelayReleaseUnstartedTurn   func(id, clientMsgID string)
	QueuedFor                   func(id string) int
	DrainIfIdle                 func(ctx context.Context, machine, id string)
	DrainLogicalInput           func(ctx context.Context, st ports.LogicalSwitchStore, c *db.LogicalConversation) error
	WakeRelaysFor               func(machine, sid string)
	AdoptLogicalSwitchSource    func(ctx context.Context, st ports.LogicalConversationStore, machine string, id string, row proto.Session, known, offlineSource bool) (*db.LogicalConversation, error)
	AdvanceLogicalSwitch        func(ctx context.Context, st ports.LogicalSwitchStore, c *db.LogicalConversation, clear *logicalhistory.DirectionClearIntent) error
	AfterLogicalSwitchCancel    func(ctx context.Context, st ports.LogicalSwitchStore, machine, id string)
	ExpireLogicalSwitch         func(ctx context.Context, st ports.LogicalSwitchStore, c *db.LogicalConversation, now time.Time) bool
	LogicalSwitchTail           func(ctx context.Context, c *db.LogicalConversation, source logwire.Segment) (int, error)
	LogicalSwitchRejectedNotice func(ctx context.Context, c *db.LogicalConversation, op *db.ConversationSwitch, reason string)
	HistoryWake                 func()
	HistorySignal               func(machine, event string, raw json.RawMessage)
	PublishSoon                 func()
	AppendFeedItem              func(ctx context.Context, id string, once bool, conversation, kind, ref string, body any, at time.Time) (assistantwire.FeedItem, bool, error)
	SetSessions                 func(machine string, list []proto.Session)
	SetSessionsFromNode         func(machine string, list []proto.Session)
	InOrder                     func(fn func())
	ForgetSearchRefusals        func()
	PhysicalCall                func(ctx context.Context, basis logicalhistory.PhysicalBasis, epoch int64, lease *logicalhistory.HeldLease, machine, method string, params any) (json.RawMessage, error)
	Now                         func() time.Time
}

// NewLogicalHistory constructs logical history and its write core on the root's narrow ports. The same adapter implements
// both the frozen read Host and the separate WritePort. SetSessionsFromNode is optional and falls back to SetSessions.
func NewLogicalHistory(base platform.Base, routes platform.Routes, p LogicalHistoryPorts, opts ...logicalhistory.Option) *logicalhistory.Component {
	requirePorts("NewLogicalHistory",
		portCheck{"Base", base != nil},
		portCheck{"Routes", routes != nil},
		portCheck{"CachedFeed", p.CachedFeed != nil},
		portCheck{"Canonical", p.Canonical != nil},
		portCheck{"ConversationAvailable", p.ConversationAvailable != nil},
		portCheck{"Handoff", p.Handoff != nil},
		portCheck{"HiddenFromExtension", p.HiddenFromExtension != nil},
		portCheck{"HistoryAnswer", p.HistoryAnswer != nil},
		portCheck{"HistoryRewound", p.HistoryRewound != nil},
		portCheck{"Hub", p.Hub != nil},
		portCheck{"IsMain", p.IsMain != nil},
		portCheck{"ListedSession", p.ListedSession != nil},
		portCheck{"LogicalChanged", p.LogicalChanged != nil},
		portCheck{"LogicalConversation", p.LogicalConversation != nil},
		portCheck{"LogicalRewind", p.LogicalRewind != nil},
		portCheck{"MissingTranscript", p.MissingTranscript != nil},
		portCheck{"PhysicalDevices", p.PhysicalDevices != nil},
		portCheck{"PresentFeed", p.PresentFeed != nil},
		portCheck{"RawFeed", p.RawFeed != nil},
		portCheck{"ReadPhysical", p.ReadPhysical != nil},
		portCheck{"Refusal", p.Refusal != nil},
		portCheck{"SupersedeQuotes", p.SupersedeQuotes != nil},
		portCheck{"Supervises", p.Supervises != nil},
		portCheck{"UnwrittenSegmentReadable", p.UnwrittenSegmentReadable != nil},
		portCheck{"DeviceLayer", p.DeviceLayer != nil},
		portCheck{"Epoch", p.Epoch != nil},
		portCheck{"PhysicalSameMachine", p.PhysicalSameMachine != nil},
		portCheck{"PhysicalAliases", p.PhysicalAliases != nil},
		portCheck{"PhysicalLogicalIndex", p.PhysicalLogicalIndex != nil},
		portCheck{"LogicalCall", p.LogicalCall != nil},
		portCheck{"LogicalCaller", p.LogicalCaller != nil},
		portCheck{"NodeRequest", p.NodeRequest != nil},
		portCheck{"NodeAnswer", p.NodeAnswer != nil},
		portCheck{"NodeEvent", p.NodeEvent != nil},
		portCheck{"Tool", p.Tool != nil},
		portCheck{"ModuleRuntime", p.ModuleRuntime != nil},
		portCheck{"Models", p.Models != nil},
		portCheck{"WakeSchedule", p.WakeSchedule != nil},
		portCheck{"ActiveSupervisor", p.ActiveSupervisor != nil},
		portCheck{"SupervisionRoleOf", p.SupervisionRoleOf != nil},
		portCheck{"SupervisionRuntimeRefusal", p.SupervisionRuntimeRefusal != nil},
		portCheck{"ElicitationReachable", p.ElicitationReachable != nil},
		portCheck{"PendingInteractions", p.PendingInteractions != nil},
		portCheck{"SettingsMachineID", p.SettingsMachineID != nil},
		portCheck{"SegmentsEnabled", p.SegmentsEnabled != nil},
		portCheck{"GuestOf", p.GuestOf != nil},
		portCheck{"Followed", p.Followed != nil},
		portCheck{"MachinePhysicallyOffline", p.MachinePhysicallyOffline != nil},
		portCheck{"ReadNotedSpaces", p.ReadNotedSpaces != nil},
		portCheck{"TrackStrictness", p.TrackStrictness != nil},
		portCheck{"DirectionClearFacts", p.DirectionClearFacts != nil},
		portCheck{"LogicalTargetCheck", p.LogicalTargetCheck != nil},
		portCheck{"UnlistedSessionMissing", p.UnlistedSessionMissing != nil},
		portCheck{"FleetInteraction", p.FleetInteraction != nil},
		portCheck{"FleetInteractionLive", p.FleetInteractionLive != nil},
		portCheck{"PersistentOwnerProposal", p.PersistentOwnerProposal != nil},
		portCheck{"ReservedCardError", p.ReservedCardError != nil},
		portCheck{"BusError", p.BusError != nil},
		portCheck{"ConversationInputHandoff", p.ConversationInputHandoff != nil},
		portCheck{"RelayReleaseUnstartedTurn", p.RelayReleaseUnstartedTurn != nil},
		portCheck{"QueuedFor", p.QueuedFor != nil},
		portCheck{"DrainIfIdle", p.DrainIfIdle != nil},
		portCheck{"DrainLogicalInput", p.DrainLogicalInput != nil},
		portCheck{"WakeRelaysFor", p.WakeRelaysFor != nil},
		portCheck{"AdoptLogicalSwitchSource", p.AdoptLogicalSwitchSource != nil},
		portCheck{"AdvanceLogicalSwitch", p.AdvanceLogicalSwitch != nil},
		portCheck{"AfterLogicalSwitchCancel", p.AfterLogicalSwitchCancel != nil},
		portCheck{"ExpireLogicalSwitch", p.ExpireLogicalSwitch != nil},
		portCheck{"LogicalSwitchTail", p.LogicalSwitchTail != nil},
		portCheck{"LogicalSwitchRejectedNotice", p.LogicalSwitchRejectedNotice != nil},
		portCheck{"HistoryWake", p.HistoryWake != nil},
		portCheck{"HistorySignal", p.HistorySignal != nil},
		portCheck{"PublishSoon", p.PublishSoon != nil},
		portCheck{"AppendFeedItem", p.AppendFeedItem != nil},
		portCheck{"SetSessions", p.SetSessions != nil},
		portCheck{"InOrder", p.InOrder != nil},
		portCheck{"ForgetSearchRefusals", p.ForgetSearchRefusals != nil},
		portCheck{"PhysicalCall", p.PhysicalCall != nil},
		portCheck{"Now", p.Now != nil},
	)
	h := logicalHistoryHost{Base: base, Routes: routes, logicalHistoryPorts: p}
	return logicalhistory.New(h, h, opts...)
}

type logicalHistoryHost struct {
	platform.Base
	platform.Routes
	logicalHistoryPorts
}

var (
	_ logicalhistory.Host      = logicalHistoryHost{}
	_ logicalhistory.WritePort = logicalHistoryHost{}
)

func (h logicalHistoryHost) CachedFeed(conversation string, ids []proto.FeedID) []assistantwire.FeedItem {
	return h.logicalHistoryPorts.CachedFeed(conversation, ids)
}

func (h logicalHistoryHost) Canonical(machine string) string {
	return h.logicalHistoryPorts.Canonical(machine)
}

func (h logicalHistoryHost) ConversationAvailable(ctx context.Context, machine string, id string) error {
	return h.logicalHistoryPorts.ConversationAvailable(ctx, machine, id)
}

func (h logicalHistoryHost) Handoff(summary string, recent []prompts.HandoffTurn, partial bool) (json.RawMessage, error) {
	return h.logicalHistoryPorts.Handoff(summary, recent, partial)
}

func (h logicalHistoryHost) HiddenFromExtension(ctx context.Context, id string) bool {
	return h.logicalHistoryPorts.HiddenFromExtension(ctx, id)
}

func (h logicalHistoryHost) HistoryAnswer(ctx context.Context, machine string, method string, raw json.RawMessage) (json.RawMessage, bool, error) {
	return h.logicalHistoryPorts.HistoryAnswer(ctx, machine, method, raw)
}

func (h logicalHistoryHost) HistoryRewound(machine string, sid string) {
	h.logicalHistoryPorts.HistoryRewound(machine, sid)
}

func (h logicalHistoryHost) Hub() ports.Hub { return h.logicalHistoryPorts.Hub() }

func (h logicalHistoryHost) IsMain(ctx context.Context, machine string, sid string) bool {
	return h.logicalHistoryPorts.IsMain(ctx, machine, sid)
}

func (h logicalHistoryHost) ListedSession(ctx context.Context, machine string, sid string) (proto.Session, bool) {
	return h.logicalHistoryPorts.ListedSession(ctx, machine, sid)
}

func (h logicalHistoryHost) LogicalChanged() { h.logicalHistoryPorts.LogicalChanged() }

func (h logicalHistoryHost) LogicalConversation(ctx context.Context, st ports.LogicalConversationStore, machine string, session string) (*db.LogicalConversation, error) {
	return h.logicalHistoryPorts.LogicalConversation(ctx, st, machine, session)
}

func (h logicalHistoryHost) LogicalRewind(ctx context.Context, machine string, call devicewire.NodeCall) (json.RawMessage, bool, error) {
	return h.logicalHistoryPorts.LogicalRewind(ctx, machine, call)
}

func (h logicalHistoryHost) MissingTranscript(err error) bool {
	return h.logicalHistoryPorts.MissingTranscript(err)
}

func (h logicalHistoryHost) PhysicalDevices() ports.Devices {
	return h.logicalHistoryPorts.PhysicalDevices()
}

func (h logicalHistoryHost) PresentFeed(ctx context.Context, items []assistantwire.FeedItem) {
	h.logicalHistoryPorts.PresentFeed(ctx, items)
}

func (h logicalHistoryHost) RawFeed(ctx context.Context, conversation string, since time.Time) ([]assistantwire.FeedItem, error) {
	return h.logicalHistoryPorts.RawFeed(ctx, conversation, since)
}

func (h logicalHistoryHost) ReadPhysical(ctx context.Context, machine string, method string, params any) (json.RawMessage, error) {
	return h.logicalHistoryPorts.ReadPhysical(ctx, machine, method, params)
}

func (h logicalHistoryHost) Refusal(ctx context.Context, code string) error {
	return h.logicalHistoryPorts.Refusal(ctx, code)
}

func (h logicalHistoryHost) SupersedeQuotes(ctx context.Context, conversation string, truncatedIDs []string) {
	h.logicalHistoryPorts.SupersedeQuotes(ctx, conversation, truncatedIDs)
}

func (h logicalHistoryHost) Supervises(ctx context.Context, id string) bool {
	return h.logicalHistoryPorts.Supervises(ctx, id)
}

func (h logicalHistoryHost) UnwrittenSegmentReadable(ctx context.Context, c *db.LogicalConversation, seg logwire.Segment) bool {
	return h.logicalHistoryPorts.UnwrittenSegmentReadable(ctx, c, seg)
}

func (h logicalHistoryHost) DeviceLayer() ports.Devices { return h.logicalHistoryPorts.DeviceLayer() }
func (h logicalHistoryHost) Epoch() string              { return h.logicalHistoryPorts.Epoch() }

func (h logicalHistoryHost) PhysicalSameMachine(a, b string) bool {
	return h.logicalHistoryPorts.PhysicalSameMachine(a, b)
}

func (h logicalHistoryHost) PhysicalAliases(machine string) []string {
	return h.logicalHistoryPorts.PhysicalAliases(machine)
}

func (h logicalHistoryHost) PhysicalLogicalIndex(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error) {
	return h.logicalHistoryPorts.PhysicalLogicalIndex(index, machine, session)
}

func (h logicalHistoryHost) LogicalCall(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, bool, error) {
	return h.logicalHistoryPorts.LogicalCall(ctx, machine, method, raw)
}

func (h logicalHistoryHost) LogicalCaller(ctx context.Context, machine, session string) (string, string, *db.LogicalConversation, error) {
	return h.logicalHistoryPorts.LogicalCaller(ctx, machine, session)
}

func (h logicalHistoryHost) NodeRequest(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
	return h.logicalHistoryPorts.NodeRequest(ctx, machine, method, params)
}

func (h logicalHistoryHost) NodeAnswer(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
	return h.logicalHistoryPorts.NodeAnswer(ctx, machine, method, params)
}

func (h logicalHistoryHost) NodeEvent(machine, event string, params json.RawMessage) bool {
	return h.logicalHistoryPorts.NodeEvent(machine, event, params)
}

func (h logicalHistoryHost) Tool(ctx context.Context, call assistantwire.ToolCall) proto.ToolResult {
	return h.logicalHistoryPorts.Tool(ctx, call)
}

func (h logicalHistoryHost) ModuleRuntime() *modruntime.Runtime {
	return h.logicalHistoryPorts.ModuleRuntime()
}

func (h logicalHistoryHost) Models() *models.Component { return h.logicalHistoryPorts.Models() }
func (h logicalHistoryHost) WakeSchedule()             { h.logicalHistoryPorts.WakeSchedule() }

func (h logicalHistoryHost) ActiveSupervisor(ctx context.Context, id string) (supervisionstore.Record, bool) {
	return h.logicalHistoryPorts.ActiveSupervisor(ctx, id)
}

func (h logicalHistoryHost) SupervisionRoleOf(ctx context.Context, id string) supervisionrole.Role {
	return h.logicalHistoryPorts.SupervisionRoleOf(ctx, id)
}

func (h logicalHistoryHost) SupervisionRuntimeRefusal(ctx context.Context, machine string) error {
	return h.logicalHistoryPorts.SupervisionRuntimeRefusal(ctx, machine)
}

func (h logicalHistoryHost) ElicitationReachable(ix proto.Interaction) bool {
	return h.logicalHistoryPorts.ElicitationReachable(ix)
}

func (h logicalHistoryHost) PendingInteractions() []proto.Interaction {
	return h.logicalHistoryPorts.PendingInteractions()
}

func (h logicalHistoryHost) SettingsMachineID(ctx context.Context) string {
	return h.logicalHistoryPorts.SettingsMachineID(ctx)
}

func (h logicalHistoryHost) SegmentsEnabled(ctx context.Context) bool {
	return h.logicalHistoryPorts.SegmentsEnabled(ctx)
}

func (h logicalHistoryHost) GuestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	return h.logicalHistoryPorts.GuestOf(ctx, machine, session)
}

func (h logicalHistoryHost) Followed(machine, session string) bool {
	return h.logicalHistoryPorts.Followed(machine, session)
}

func (h logicalHistoryHost) MachinePhysicallyOffline(ctx context.Context, machine string) bool {
	return h.logicalHistoryPorts.MachinePhysicallyOffline(ctx, machine)
}

func (h logicalHistoryHost) ReadNotedSpaces(ctx context.Context, ids []string) (map[string]string, error) {
	return h.logicalHistoryPorts.ReadNotedSpaces(ctx, ids)
}

func (h logicalHistoryHost) TrackStrictness(ctx context.Context, space string) int {
	return h.logicalHistoryPorts.TrackStrictness(ctx, space)
}

func (h logicalHistoryHost) DirectionClearFacts(ctx context.Context, id string) (outside, ended, loaded bool) {
	return h.logicalHistoryPorts.DirectionClearFacts(ctx, id)
}

func (h logicalHistoryHost) LogicalTargetCheck(ctx context.Context, machine, launcher string) (supervisionPolicy bool, engine string, err error) {
	return h.logicalHistoryPorts.LogicalTargetCheck(ctx, machine, launcher)
}

func (h logicalHistoryHost) UnlistedSessionMissing(ctx context.Context, machine, session string, matchPrefix bool) bool {
	return h.logicalHistoryPorts.UnlistedSessionMissing(ctx, machine, session, matchPrefix)
}

func (h logicalHistoryHost) FleetInteraction(id string) (live proto.Interaction, local bool, graceEnded bool, exists bool) {
	return h.logicalHistoryPorts.FleetInteraction(id)
}

func (h logicalHistoryHost) FleetInteractionLive(id string) bool {
	return h.logicalHistoryPorts.FleetInteractionLive(id)
}

func (h logicalHistoryHost) PersistentOwnerProposal(ix proto.Interaction) bool {
	return h.logicalHistoryPorts.PersistentOwnerProposal(ix)
}

func (h logicalHistoryHost) ReservedCardError(ix proto.Interaction) error {
	return h.logicalHistoryPorts.ReservedCardError(ix)
}

func (h logicalHistoryHost) BusError(err error) error { return h.logicalHistoryPorts.BusError(err) }

func (h logicalHistoryHost) ConversationInputHandoff(ctx context.Context, st ports.LogicalSwitchStore, c *db.LogicalConversation, segment string) (json.RawMessage, error) {
	return h.logicalHistoryPorts.ConversationInputHandoff(ctx, st, c, segment)
}

func (h logicalHistoryHost) RelayReleaseUnstartedTurn(id, clientMsgID string) {
	h.logicalHistoryPorts.RelayReleaseUnstartedTurn(id, clientMsgID)
}

func (h logicalHistoryHost) QueuedFor(id string) int { return h.logicalHistoryPorts.QueuedFor(id) }

func (h logicalHistoryHost) DrainIfIdle(ctx context.Context, machine, id string) {
	h.logicalHistoryPorts.DrainIfIdle(ctx, machine, id)
}

func (h logicalHistoryHost) DrainLogicalInput(ctx context.Context, st ports.LogicalSwitchStore, c *db.LogicalConversation) error {
	return h.logicalHistoryPorts.DrainLogicalInput(ctx, st, c)
}

func (h logicalHistoryHost) WakeRelaysFor(machine, sid string) {
	h.logicalHistoryPorts.WakeRelaysFor(machine, sid)
}

func (h logicalHistoryHost) AdoptLogicalSwitchSource(ctx context.Context, st ports.LogicalConversationStore, machine string, id string, row proto.Session, known, offlineSource bool) (*db.LogicalConversation, error) {
	return h.logicalHistoryPorts.AdoptLogicalSwitchSource(ctx, st, machine, id, row, known, offlineSource)
}

func (h logicalHistoryHost) AdvanceLogicalSwitch(ctx context.Context, st ports.LogicalSwitchStore, c *db.LogicalConversation, clear *logicalhistory.DirectionClearIntent) error {
	return h.logicalHistoryPorts.AdvanceLogicalSwitch(ctx, st, c, clear)
}

func (h logicalHistoryHost) AfterLogicalSwitchCancel(ctx context.Context, st ports.LogicalSwitchStore, machine, id string) {
	h.logicalHistoryPorts.AfterLogicalSwitchCancel(ctx, st, machine, id)
}

func (h logicalHistoryHost) ExpireLogicalSwitch(ctx context.Context, st ports.LogicalSwitchStore, c *db.LogicalConversation, now time.Time) bool {
	return h.logicalHistoryPorts.ExpireLogicalSwitch(ctx, st, c, now)
}

func (h logicalHistoryHost) LogicalSwitchTail(ctx context.Context, c *db.LogicalConversation, source logwire.Segment) (int, error) {
	return h.logicalHistoryPorts.LogicalSwitchTail(ctx, c, source)
}

func (h logicalHistoryHost) LogicalSwitchRejectedNotice(ctx context.Context, c *db.LogicalConversation, op *db.ConversationSwitch, reason string) {
	h.logicalHistoryPorts.LogicalSwitchRejectedNotice(ctx, c, op, reason)
}

func (h logicalHistoryHost) HistoryWake() { h.logicalHistoryPorts.HistoryWake() }

func (h logicalHistoryHost) HistorySignal(machine, event string, raw json.RawMessage) {
	h.logicalHistoryPorts.HistorySignal(machine, event, raw)
}

func (h logicalHistoryHost) PublishSoon() { h.logicalHistoryPorts.PublishSoon() }

func (h logicalHistoryHost) AppendFeedItem(ctx context.Context, id string, once bool, conversation, kind, ref string, body any, at time.Time) (assistantwire.FeedItem, bool, error) {
	return h.logicalHistoryPorts.AppendFeedItem(ctx, id, once, conversation, kind, ref, body, at)
}

func (h logicalHistoryHost) SetSessions(machine string, list []proto.Session) {
	h.logicalHistoryPorts.SetSessions(machine, list)
}

func (h logicalHistoryHost) SetSessionsFromNode(machine string, list []proto.Session) {
	if h.logicalHistoryPorts.SetSessionsFromNode != nil {
		h.logicalHistoryPorts.SetSessionsFromNode(machine, list)
		return
	}
	h.logicalHistoryPorts.SetSessions(machine, list)
}

func (h logicalHistoryHost) InOrder(fn func()) { h.logicalHistoryPorts.InOrder(fn) }

func (h logicalHistoryHost) ForgetSearchRefusals() { h.logicalHistoryPorts.ForgetSearchRefusals() }

func (h logicalHistoryHost) PhysicalCall(ctx context.Context, basis logicalhistory.PhysicalBasis, epoch int64, lease *logicalhistory.HeldLease, machine, method string, params any) (json.RawMessage, error) {
	return h.logicalHistoryPorts.PhysicalCall(ctx, basis, epoch, lease, machine, method, params)
}

func (h logicalHistoryHost) Now() time.Time { return h.logicalHistoryPorts.Now() }

// RegisterLogicalHistory registers the branch and context-detail read routes through the kernel.
func RegisterLogicalHistory(reg *seam.Registry, component *logicalhistory.Component) {
	reg.Register(logicalHistoryModule{component: component})
}

type logicalHistoryModule struct{ component *logicalhistory.Component }

func (m logicalHistoryModule) Name() seam.ModuleName { return seam.NewModuleName("logical-history") }

func (m logicalHistoryModule) Register(k seam.Kernel) {
	m.component.RoutesOn(kernelRoutes{k})
}
