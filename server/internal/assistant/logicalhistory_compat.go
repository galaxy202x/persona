package assistant

import (
	"context"
	"encoding/json"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/searchindex"
	"github.com/nwverse/persona/server/internal/proto"
)

// History name-compatibility surface for the logical and durable history cores converged into
// internal/assistant/logicalhistory and internal/assistant/durablehistory (#34788). The root's white-box suite and
// the not-yet-moved call, switch and task lanes keep the old short names; these aliases and forwarders are the single
// seam the later cut removes. They add no behavior: each is one identity alias or one delegation to a component.

type (
	logicalConversationStore   = logicalhistory.LogicalConversationStore
	logicalSwitchStore         = logicalhistory.LogicalSwitchStore
	logicalDeliveryStore       = logicalhistory.LogicalDeliveryStore
	logicalInteractionStore    = logicalhistory.LogicalInteractionStore
	logicalSegmentInputStore   = logicalhistory.LogicalSegmentInputStore
	logicalDevices             = logicalhistory.LogicalDevices
	logicalAuthenticated       = logicalhistory.LogicalAuthenticated
	logicalAuthenticatedKey    = logicalhistory.LogicalAuthenticatedKey
	logicalQueuedReply         = logicalhistory.LogicalQueuedReply
	logicalOwnerActionReply    = logicalhistory.LogicalOwnerActionReply
	directionClearIntent       = logicalhistory.DirectionClearIntent
	directionClearOperation    = logicalhistory.DirectionClearOperation
	directionClearFirstTurnKey = logicalhistory.DirectionClearFirstTurnKey
)

const (
	physicalSessionProbeBudget = logicalhistory.PhysicalSessionProbeBudget
	logicalDeliveredLater      = logicalhistory.LogicalDeliveredLater
	clearNotLoggedIn           = logicalhistory.ClearNotLoggedIn
)

func logicalDeliveryState(row proto.Session) string { return logicalhistory.LogicalDeliveryState(row) }

func (s *Service) logicalChanged() { s.logicalHistory().LogicalChanged() }

// durableHistoryRef is the Service field that holds the durable-history component (Service.history), made on first
// use.
type durableHistoryRef = atomic.Pointer[durablehistory.Component]

// durableHistory is the Service's durable history component. A Service gets it at its first use, a Service a test
// builds as a literal too, with the empty book the Service's own field had before the move.
func (s *Service) durableHistory() *durablehistory.Component {
	if c := s.history.Load(); c != nil {
		return c
	}
	s.history.CompareAndSwap(nil, assembly.NewDurableHistory(s, s, assembly.DurableHistoryPorts{
		ConversationAvailable: s.conversationAvailable,
		Eligible:              s.historyEligible,
		ListedSession:         s.historySession,
		ListedSessions: func(ctx context.Context, machine string) ([]proto.Session, bool) {
			if physical := s.logicalHistory().PhysicalDevices(); physical != nil {
				list, known := physical.Sessions(machine)
				if !known {
					return nil, false
				}
				if m, ok := s.fleetMachine(machine); ok {
					for i := range list {
						list[i].Assistant = m.isAssistant(list[i])
					}
				}
				return list, true
			}
			list, err := s.sessions(ctx, machine)
			return list, err == nil
		},
		LogicalConversation: s.historyLogicalConversation,
		ObserveLogical: func(ctx context.Context, machine, sid, previous, history string, end int, revision int64) error {
			logical, ok := s.store().(logicalhistory.LogicalConversationStore)
			if !ok {
				return nil
			}
			if err := histguard.ObserveLogicalSource(ctx, previous, history, end,
				func(cctx context.Context) (histguard.ActiveLogicalState, bool) {
					return s.logicalHistory().ActiveLogicalState(cctx, logical, machine, sid)
				},
				func(cctx context.Context) error {
					return logical.ObserveConversationSource(cctx, machine, sid, history)
				},
				s.logicalHistory().LogicalChanged, func(m string, payload map[string]any) {
					s.logicalHistory().LogicalEmit(m, "session.items", payload)
				}); err != nil {
				return err
			}
			if err := logical.ObserveConversationRevision(ctx, machine, sid, revision); err != nil {
				return err
			}
			// A revision-only sweep keeps the source revision immediately visible; the TTL refreshes the root revision and activity.
			s.logicalHistory().ApplyIndexRevisions(machine, map[string]int64{sid: revision})
			return nil
		},
		PhysicalAliases: s.physicalAliases,
		SameMachine:     s.physicalSameMachine,
		Shadows: func(ctx context.Context) func(machine, sid string) bool {
			cfg := s.settings(ctx)
			return func(machine, sid string) bool { return s.isShadowedAssistant(cfg, machine, sid) }
		},
		// AfterHistorySync is the production Sweep/Sync retry for a Space conversation whose first durable page did
		// not exist when it was registered. The optional hook calls this after a successful page write.
		AfterHistorySync: func(ctx context.Context, st durablehistory.PageStore, machine string, c proto.Session) {
			s.adoptSyncedSpaceConversation(ctx, st, machine, c)
		},
	}, durablehistory.WithPendingInteractions(s.pendingInteractionsForSession), durablehistory.WithOpenPlanIDs(s.openPlanIDsForSession), durablehistory.WithReconnectGrace(s.logicalHistory().ReconnectGrace)))
	return s.history.Load()
}

// The names the rest of the package reads durable history by, each forwarding to the component so its callers compile
// unchanged. The to-do, task and supervision lane (#19908) still reads several of them; those stay with their original
// signatures until that lane can name the component.
type (
	conversationHistoryStore = durablehistory.PageStore
	historyPage              = durablehistory.Page
	historyParams            = durablehistory.Params
)

func (s *Service) historyDB(ctx context.Context) conversationHistoryStore {
	return s.durableHistory().DB(ctx)
}

// searchKey is one conversation by computer and id. Durable history's dirty mark and the root's test fakes key their
// books by it; the search component has its own unexported key.
type searchKey struct{ machine, session string }

func (s *Service) historyDirty(k searchKey) bool {
	return s.durableHistory().Dirty(k.machine, k.session)
}

func (s *Service) historyDurableRead(ctx context.Context) (context.Context, context.CancelFunc) {
	return s.durableHistory().DurableRead(ctx)
}

func (s *Service) historyMachineOffline(ctx context.Context, machine string) bool {
	return s.durableHistory().MachineOffline(ctx, machine)
}

const (
	conversationHistoryKey = durablehistory.SettingKey
	historyProbeInterval   = durablehistory.ProbeInterval
)

var isConversationDeletedErr = durablehistory.IsConversationDeleted

func (s *Service) historyCall(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, bool, error) {
	if !searchindex.IsBackgroundCall(ctx) {
		done := s.searchIndex().ForegroundRead()
		defer done()
	}
	return s.durableHistory().Answer(ctx, machine, method, raw)
}

func (s *Service) historyKnown(ctx context.Context, machine, sid string) bool {
	return s.durableHistory().Known(ctx, machine, sid)
}

func (s *Service) historySharedRead(ctx context.Context, machine string, params map[string]any) (historyPage, error) {
	return s.durableHistory().SharedRead(ctx, machine, params)
}

func (s *Service) historySignal(machine, event string, raw json.RawMessage) {
	s.durableHistory().Signal(machine, event, raw)
}

func (s *Service) historySource(ctx context.Context, machine, method string, params, out any) error {
	return s.durableHistory().Source(ctx, machine, method, params, out)
}

func (s *Service) historySweep(ctx context.Context, st conversationHistoryStore) {
	s.durableHistory().Sweep(ctx, st)
}

func (s *Service) historySync(ctx context.Context, st conversationHistoryStore, machine string, c proto.Session) error {
	if err := s.durableHistory().Sync(ctx, st, machine, c); err != nil {
		return err
	}
	s.adoptSyncedSpaceConversation(ctx, st, machine, c)
	return nil
}

func (s *Service) historyWake()                       { s.durableHistory().Wake() }
func (s *Service) historyChanged(machine, sid string) { s.durableHistory().MarkChanged(machine, sid) }

// The read marks durable history shares with the logical layer (histguard): a synchronization read of the source, a
// call routed to one physical source of a logical conversation, a sweep that keeps only logical conversations' sources.
type historySourceKey = histguard.SourceKey
type logicalSourceKey = histguard.LogicalSourceKey

// withLiveHistoryRead and withFrozenSegmentRead delegate to histguard so internal/assistant stays thin.
func withLiveHistoryRead(ctx context.Context) context.Context { return histguard.WithLiveRead(ctx) }
func withFrozenSegmentRead(ctx context.Context, history string, end int) context.Context {
	return histguard.WithFrozenSegment(ctx, history, end)
}

// historyPageMeta separates coverage/staleness partiality from per-item payload
// truncation on internal durable history reads without changing the wire semantics
// of historyPage.Partial.
type historyPageMeta struct {
	observed          bool
	coveragePartial   bool
	payloadIncomplete bool
}

func withHistoryPageMeta(ctx context.Context, meta *historyPageMeta) context.Context {
	return histguard.WithPageMeta(ctx, func(coveragePartial, payloadIncomplete bool) {
		if meta != nil {
			meta.observed, meta.coveragePartial, meta.payloadIncomplete = true, coveragePartial, payloadIncomplete
		}
	})
}

func intValue(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}
