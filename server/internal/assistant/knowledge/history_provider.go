package knowledge

import (
	"context"

	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
)

// HistoryProvider resolves the verified installation serving this manager.
type HistoryProvider interface {
	BuiltinInstallation(context.Context, string) (extmgr.Installation, error)
}

// BindHistory supplies one process-bound lease per user request or import.
// The archive and checkpoint readers do not need an installation.
func (c *Component) BindHistory(bind func(context.Context) (context.Context, context.CancelFunc, extmgr.Installation, bool)) {
	c.historyHost = bind
}

func (c *Component) bindImporter(h HistoryProvider) {
	if h == nil || c.controls == nil {
		c.historyHost = nil
		return
	}
	c.BindHistory(func(ctx context.Context) (context.Context, context.CancelFunc, extmgr.Installation, bool) {
		const id = knowledgeuihost.ModuleID
		slot, ok := extmgr.BindInstallation(ctx, h, id)
		if !ok {
			return nil, nil, extmgr.Installation{}, false
		}
		work, done, ok := slot.BindAPI(ctx, id)
		return work, done, slot, ok
	})
}

func (c *Component) HistoryAvailable(ctx context.Context) bool {
	_, done, _, ok := c.historyRun(ctx)
	if ok {
		done()
	}
	return ok
}

func (c *Component) historyRun(ctx context.Context) (context.Context, context.CancelFunc, extmgr.Installation, bool) {
	if c.historyHost == nil || ctx.Err() != nil {
		return nil, nil, extmgr.Installation{}, false
	}
	return c.historyHost(ctx)
}
