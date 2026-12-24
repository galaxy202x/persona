package phonetools

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// recentFor is how old the kept list may be for the check before an idle send (#40169). It outlasts the 30-second
// heartbeat of a conversation's tool watch, which lists again and so keeps the list recent.
const recentFor = 45 * time.Second

type recentKey struct{}

// ForQuery is ctx for answering q. A node's check before an idle send (IdleSendCheck) only asks whether the catalog
// changed, so its List may be the one the hub gave moments ago; every other query's is the hub's answer now.
func ForQuery(ctx context.Context, q assistantwire.MCPToolsQuery) context.Context {
	if !q.IdleSendCheck || !q.CatalogOnly || q.Revision != "" {
		return ctx
	}
	return context.WithValue(ctx, recentKey{}, true)
}

// Cache is the phone's tools as the hub last listed them. Its zero value has none yet.
type Cache struct {
	mu    sync.Mutex
	tools []proto.Tool
	asked uint64 // the requests sent to the hub so far
	kept  uint64 // the request that listed tools; 0: the hub has not answered since the manager started
	old   uint64 // the last request sent before the current hub connection
	// When the kept request was sent, by the monotonic clock, which stands still while the computer sleeps, and by the
	// wall clock, which can be set back.
	at, wall time.Time
}

// Reconnected notes that a new hub connection begins. The kept list stays for when the hub can't answer, but it is no
// longer recent.
func (k *Cache) Reconnected() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.old = k.asked
}

// recent returns the kept list if its request was sent on this hub connection, at most recentFor ago.
func (k *Cache) recent() ([]proto.Tool, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.kept <= k.old || max(time.Since(k.at), time.Since(k.wall)) > recentFor {
		return nil, false
	}
	return slices.Clone(k.tools), true
}

// ask numbers a request that is about to be sent and notes the time.
func (k *Cache) ask() (request uint64, at time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.asked++
	return k.asked, time.Now()
}

// keep keeps what a request listed, unless a later one was answered before it.
func (k *Cache) keep(request uint64, at time.Time, tools []proto.Tool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if request > k.kept {
		k.tools, k.kept, k.at, k.wall = slices.Clone(tools), request, at, at.Round(0)
	}
}

func (k *Cache) Recognizes(name string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.ContainsFunc(k.tools, func(tool proto.Tool) bool { return tool.Name == name })
}

// List returns the phone's tools for a tool list, as the hub lists them now. Tool refresh is driven by task links,
// not phone connectivity, and older MCP clients list only once. A list made while the hub can't answer (restarting,
// its link coming back) must not leave the model thinking the phone has no tools (#6422):
// the hub is asked again briefly, then the list it last gave is used. A call is still the phone's to refuse (a source
// turned off since). Only a manager the hub never answered lists none, as before.
// The check before an idle send (ForQuery) takes a recent list without asking.
func (k *Cache) List(ctx context.Context, tries int, retry time.Duration, fetch func(context.Context, any) error, augment func([]proto.Tool) []proto.Tool, logf func(string, ...any)) []proto.Tool {
	if ctx.Value(recentKey{}) != nil {
		if tools, ok := k.recent(); ok {
			return tools
		}
	}
	var err error
	for try := 1; ; try++ {
		var phone struct {
			Tools []proto.Tool `json:"tools"`
		}
		request, at := k.ask()
		if err = fetch(ctx, &phone); err == nil {
			tools := augment(phone.Tools)
			k.keep(request, at, tools)
			return tools
		}
		if try >= tries || ctx.Err() != nil {
			break
		}
		t := time.NewTimer(retry)
		select {
		case <-ctx.Done():
			t.Stop()
		case <-t.C:
		}
		if ctx.Err() != nil {
			break
		}
	}

	k.mu.Lock()
	tools, ok := slices.Clone(k.tools), k.kept > 0
	k.mu.Unlock()
	if !ok {
		logf("mcp tools: the phone's: %v; none listed yet, so none", err)
		return nil
	}
	logf("mcp tools: the phone's: %v; the %d the hub last listed", err, len(tools))
	return tools
}
