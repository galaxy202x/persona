package mcpserver

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/toolfold"
	"github.com/nwverse/persona/server/internal/wireids"
)

type sotaConnectionKey struct{}

var errSupersededCatalog = errors.New("MCP directory discovery was superseded")

// A connection owns one current directory and expansion. Manager revisions are opaque, so each read
// captures the local generation before dialing. An older read cannot replace a newer directory with a
// different revision. A short read retries; a watch resumes with the accepted cursor.
type sotaConnection struct {
	client   atomic.Pointer[assistantwire.SOTAClientBudget]
	budgets  atomic.Pointer[assistantwire.SOTAToolBudgets]
	declared atomic.Int64
	mu       sync.Mutex
	base     toolSnapshot
	visible  toolSnapshot
	// pinned is the frozen document this connection advertises (opening_list.go); base stays the live catalog.
	pinned       string
	instructions string // what initialize answered
	binding      uint64 // first generation of this resolved session and surface mode
}

func (s *sotaConnection) initializeBudget(name string, budget int) {
	client := assistantwire.CapabilityBudgetUnknown
	switch strings.ToLower(name) {
	case "antigravity", "antigravity-client":
		client = assistantwire.CapabilityBudgetAntigravity
	case "claude-code":
		client = assistantwire.CapabilityBudgetClaudeCode
	case "codex":
		client = assistantwire.CapabilityBudgetCodex
	}
	s.declared.Store(int64(budget))
	s.publishBudget(client)
}

// setBudgets records the manager's saved compact-surface budgets and recomputes the negotiated client budget.
func (s *sotaConnection) setBudgets(budgets *assistantwire.SOTAToolBudgets) {
	if budgets != nil && budgets.StartupBytes == 0 && budgets.DiscoveryBytes == 0 {
		budgets = nil
	}
	s.budgets.Store(budgets)
	client := assistantwire.CapabilityBudgetUnknown
	if current := s.client.Load(); current != nil {
		client = current.Client
	}
	s.publishBudget(client)
}

func (s *sotaConnection) publishBudget(client assistantwire.CapabilityBudgetClient) {
	budget := int(s.declared.Load())
	discovery := 0
	if b := s.budgets.Load(); b != nil {
		discovery = b.DiscoveryBytes
	}
	if budget == 0 && client == assistantwire.CapabilityBudgetClaudeCode {
		budget = 40_000
		if discovery > 0 {
			budget = discovery
		}
	}
	budget = max(0, min(budget, 128_000))
	if discovery > 0 && budget > discovery {
		budget = discovery
	}
	s.client.Store(&assistantwire.SOTAClientBudget{Client: client, BudgetBytes: toolfold.SOTADiscoveryBudget(budget)})
}

// limits are the configured budgets for startup and discovery; zero keeps the shipped defaults.
func (s *sotaConnection) limits() (int, int) {
	if s == nil {
		return 0, 0
	}
	if b := s.budgets.Load(); b != nil {
		return b.StartupBytes, b.DiscoveryBytes
	}
	return 0, 0
}

func (s *sotaConnection) clientBudget() *assistantwire.SOTAClientBudget {
	if s != nil {
		return s.client.Load()
	}
	return nil
}

func (s *sotaConnection) rememberAdvertisement(snapshot toolSnapshot) {
	client := s.client.Load()
	if client == nil {
		return
	}
	next := *client
	next.Advertised = nil
	if snapshot.SOTA != nil && snapshot.Session != "" && snapshot.Revision != "" {
		var used int
		for _, tool := range snapshot.Tools {
			used += definitionSize(tool)
		}
		next.Advertised = &assistantwire.SOTAClientAdvertisement{Session: wireids.SessionID(snapshot.Session), Revision: snapshot.Revision,
			UsedBytes: used}
	}
	s.client.CompareAndSwap(client, &next)
}

func sotaState(ctx context.Context) *sotaConnection {
	s, _ := ctx.Value(sotaConnectionKey{}).(*sotaConnection)
	return s
}

func (s *sotaConnection) budget() int {
	if client := s.clientBudget(); client != nil {
		return client.BudgetBytes
	}
	return 0
}

func (s *sotaConnection) current() toolSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.visible
}

func (s *sotaConnection) beginDiscovery(previous toolSnapshot) (uint64, toolSnapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if previous.Revision != "" && previous.Generation == s.base.Generation {
		previous = s.base
	}
	return s.base.Generation, previous
}

func (s *sotaConnection) accept(generation uint64, next toolSnapshot) (toolSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	same := s.base.Generation != 0 && s.base.Revision == next.Revision && s.base.Session == next.Session &&
		(s.base.SOTA != nil) == (next.SOTA != nil)
	if generation != s.base.Generation {
		return toolSnapshot{}, errSupersededCatalog
	}
	next.Generation = s.base.Generation
	if !same {
		next.Generation++
	}
	if next.Session != s.base.Session || (next.SOTA != nil) != (s.base.SOTA != nil) {
		s.binding = next.Generation
	}
	s.base = next
	s.visible = next
	if s.pinned == "" && keepsOpeningList() {
		s.pinned = next.openingList
	}
	if s.pinned != "" {
		s.visible = next.pinnedTo(s.pinned)
	}
	return s.visible, nil
}
