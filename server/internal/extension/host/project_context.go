package host

import (
	"context"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// WorkspacePublications reads a single trusted, enabled project projection
// contribution. The experimental host call sends no KB or caller data. Older
// programs can reject the method without changing their bearer-only MCP tool.
func WorkspacePublications(ctx context.Context, reg *extension.Registry, allowed func(*extension.Extension) bool,
	resolve func(*extension.Extension) *Proc) ([]kbwire.WorkspacePublication, error) {
	if reg == nil {
		return nil, nil
	}
	var provider *extension.Extension
	var name string
	for p, items := range reg.MCPToolOffers() {
		for _, item := range items {
			if string(item.ID) != extension.MCPToolPrefix(p.Record.ID)+"project_projection" ||
				item.Access != wire.MCPToolAccessRead || item.ExternalData || p.Record.Remote != nil ||
				!allowed(p) {
				continue
			}
			if provider != nil {
				return nil, nil
			}
			provider, name = p, string(item.ID)
		}
	}
	if provider == nil {
		return nil, nil
	}
	proc := resolve(provider)
	if proc == nil {
		return nil, nil
	}
	if proc.Spec().OnCall {
		release := proc.Hold()
		defer release()
		if err := proc.Wait(ctx); err != nil {
			return nil, err
		}
	}
	generation := proc.Generation()
	var rows []kbwire.WorkspacePublication
	if err := proc.CallInRun(ctx, generation, "mcp_tools.experimental_project_context", map[string]string{"contribution": name}, &rows); err != nil {
		return nil, err
	}
	current := reg.SnapshotExact(provider.Record.ID)
	if current == nil || !current.Record.Enabled || current.Problem != "" || !allowed(current) || resolve(current) != proc || proc.Generation() != generation {
		return nil, nil
	}
	return rows, nil
}
