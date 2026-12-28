package assembly

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// DurableHistoryPorts are the conversation availability, fleet, settings and logical-conversation questions durable
// history asks of the root. The exported alias names an unexported constructor record, keeping the composition API
// explicit without adding an exported-field record to the domain ratchet.
type DurableHistoryPorts = durableHistoryPorts

type durableHistoryPorts struct {
	ConversationAvailable func(ctx context.Context, machine, id string) error
	Eligible              func(ctx context.Context, machine, sid string) bool
	ListedSession         func(ctx context.Context, machine, sid string) (proto.Session, bool)
	ListedSessions        func(ctx context.Context, machine string) ([]proto.Session, bool)
	LogicalConversation   func(ctx context.Context, machine, sid string) (*db.LogicalConversation, error)
	ObserveLogical        func(ctx context.Context, machine, sid, previous, history string, end int, revision int64) error
	PhysicalAliases       func(machine string) []string
	SameMachine           func(a, b string) bool
	Shadows               func(ctx context.Context) func(machine, sid string) bool
	AfterHistorySync      func(ctx context.Context, st durablehistory.PageStore, machine string, c proto.Session)
}

// NewDurableHistory constructs durable history on the root's narrow ports. Required host and post-sync ports are
// verified at construction time so none can be silently dropped.
func NewDurableHistory(base platform.Base, routes platform.Routes, p DurableHistoryPorts, opts ...durablehistory.Option) *durablehistory.Component {
	requireDurableHistoryPorts(base, routes, p)
	allOpts := make([]durablehistory.Option, 0, len(opts)+1)
	allOpts = append(allOpts, durablehistory.WithAfterHistorySync(p.AfterHistorySync))
	allOpts = append(allOpts, opts...)
	return durablehistory.New(durableHistoryHost{Base: base, Routes: routes, durableHistoryPorts: p}, allOpts...)
}

func requireDurableHistoryPorts(base platform.Base, routes platform.Routes, p DurableHistoryPorts) {
	requirePorts("NewDurableHistory",
		portCheck{"Base", base != nil},
		portCheck{"Routes", routes != nil},
		portCheck{"ConversationAvailable", p.ConversationAvailable != nil},
		portCheck{"Eligible", p.Eligible != nil},
		portCheck{"ListedSession", p.ListedSession != nil},
		portCheck{"ListedSessions", p.ListedSessions != nil},
		portCheck{"LogicalConversation", p.LogicalConversation != nil},
		portCheck{"ObserveLogical", p.ObserveLogical != nil},
		portCheck{"PhysicalAliases", p.PhysicalAliases != nil},
		portCheck{"SameMachine", p.SameMachine != nil},
		portCheck{"Shadows", p.Shadows != nil},
		portCheck{"AfterHistorySync", p.AfterHistorySync != nil},
	)
}

type durableHistoryHost struct {
	platform.Base
	platform.Routes
	durableHistoryPorts
}

var _ durablehistory.Host = durableHistoryHost{}

func (h durableHistoryHost) ConversationAvailable(ctx context.Context, machine, id string) error {
	return h.durableHistoryPorts.ConversationAvailable(ctx, machine, id)
}

func (h durableHistoryHost) Eligible(ctx context.Context, machine, sid string) bool {
	return h.durableHistoryPorts.Eligible(ctx, machine, sid)
}

func (h durableHistoryHost) ListedSession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	return h.durableHistoryPorts.ListedSession(ctx, machine, sid)
}

func (h durableHistoryHost) ListedSessions(ctx context.Context, machine string) ([]proto.Session, bool) {
	return h.durableHistoryPorts.ListedSessions(ctx, machine)
}

func (h durableHistoryHost) LogicalConversation(ctx context.Context, machine, sid string) (*db.LogicalConversation, error) {
	return h.durableHistoryPorts.LogicalConversation(ctx, machine, sid)
}

func (h durableHistoryHost) ObserveLogical(ctx context.Context, machine, sid, previous, history string, end int, revision int64) error {
	return h.durableHistoryPorts.ObserveLogical(ctx, machine, sid, previous, history, end, revision)
}

func (h durableHistoryHost) PhysicalAliases(machine string) []string {
	return h.durableHistoryPorts.PhysicalAliases(machine)
}

func (h durableHistoryHost) SameMachine(a, b string) bool {
	return h.durableHistoryPorts.SameMachine(a, b)
}

func (h durableHistoryHost) Shadows(ctx context.Context) func(machine, sid string) bool {
	return h.durableHistoryPorts.Shadows(ctx)
}

// HistoryLoopPorts are the other sweeps the durable-history loop drives and the current logical-index question.
type HistoryLoopPorts = historyLoopPorts

type historyLoopPorts struct {
	Store                func() platform.Store
	LogicalSweep         func(ctx context.Context)
	ConvSwitchWake       func()
	MachineFallbackSweep func(ctx context.Context, now time.Time)
	HasLogicalIndex      func(ctx context.Context) bool
}

// RunHistoryLoop does bounded revision-driven pulls, without a session subscription or a connected UI. It also catches
// up after manager/node reconnects and rollback, while keeping logical, conversation-switch and machine-fallback
// sweeps decoupled from slow durable-history sweeps so switches and queued inputs are never head-of-line blocked.
func RunHistoryLoop(ctx context.Context, history *durablehistory.Component, p HistoryLoopPorts) {
	if _, ok := p.Store().(durablehistory.PageStore); !ok {
		return
	}
	histWake := make(chan struct{}, 1)
	histDone := make(chan struct{})
	go func() {
		defer close(histDone)
		for {
			select {
			case <-ctx.Done():
				return
			case <-histWake:
			}
			if ctx.Err() != nil {
				return
			}
			if st := history.DB(ctx); st != nil {
				history.Sweep(ctx, st)
			} else if st, ok := p.Store().(durablehistory.PageStore); ok && p.HasLogicalIndex(ctx) {
				syncCtx := context.WithValue(context.WithValue(ctx, histguard.LogicalSourceKey{}, true), histguard.LogicalHistoryOnlyKey{}, true)
				history.Sweep(syncCtx, st)
			}
		}
	}()
	defer func() { <-histDone }()
	history.Wake()
	wake := history.Wakes()
	for {
		p.LogicalSweep(ctx)
		p.ConvSwitchWake()
		p.MachineFallbackSweep(ctx, time.Now())
		select {
		case histWake <- struct{}{}:
		default:
		}
		timer := time.NewTimer(5 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
		// Multiple revisions in one burst share a pull, and source reads stay bounded.
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
