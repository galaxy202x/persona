package extmgr

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/proc"
	"github.com/nwverse/persona/server/internal/extmgr/githubport"
	"github.com/nwverse/persona/server/internal/githubwire"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// A plugin may take over one of the hub's own connectors while it moves out of the hub (connector.MigratableConnectors:
// Feishu through the Lark extension, docs/plans/plan-extensions.md "Step 3"). The id stays (the knowledge base's chats
// lark-<feed>, the inbox's source and mutes, Settings › Connectors all go by it): while the plugin's connector is
// registered the hub's own is out of the registry, and the hub's own loops for it stand down (h.migrated holds it);
// when the plugin is switched off or removed, the hub's comes back.

// yieldOwnConnector takes the hub's own connector id out of the registry for a plugin's (a migratable id only).
func (h *Manager) yieldOwnConnector(id string) {
	if !slices.Contains(connector.MigratableConnectors, id) {
		return
	}
	own := h.connectors.Get(id)
	if own == nil {
		return
	}
	if _, isExtension := own.(*proc.Conn); isExtension {
		return
	}
	h.migrated.Store(id, own)
	if _, builtin := own.(githubwire.Connector); builtin {
		h.connectors.RemoveAndWait(id)
	} else {
		h.connectors.Remove(id)
	}
	h.logf("connector %s: a plugin takes it over", id)
}

// restoreOwnConnector puts the hub's own connector id back (the plugin's is gone, or could not be added).
// The caller holds connectorChange(id).mu.
func (h *Manager) restoreOwnConnector(id string) {
	v, ok := h.migrated.LoadAndDelete(id)
	if h.connectors.Get(id) != nil {
		return
	}
	ctx := context.Background()
	if !ok {
		if id == githubwire.ID {
			// An extension could already own the slot when the GitHub module was enabled.
			h.addGitHubConnectorLocked(ctx, githubport.Factory(h.modules()), h.connectorChange(id))
		}
		return
	}
	own := v.(connector.Connector)
	if _, builtin := own.(githubwire.Connector); builtin && githubport.Factory(h.modules()) == nil {
		return
	}
	if r, ok := own.(interface{ Reload() }); ok {
		r.Reload() // the plugin's may have signed in or out under the same id
	}
	cs, readErr := h.readConnectorSettings(ctx)
	if readErr != nil {
		h.logf("connectors: settings: %v", readErr)
	}
	h.connectors.StartOff(id)
	if err := h.addConnector(own); err != nil {
		h.logf("connector %s: back to the hub's own: %v", id, err)
		return
	}
	// The user's switches and settings as they are now (changed while the plugin's held the id), and GitHub's source.
	if id == githubwire.ID {
		h.restoreGitHubSource(ctx)
	}
	h.restoreConnectorPreferences(own, cs, readErr, h.connectorChange(id))
	h.logf("connector %s: back to the hub's own", id)
}

// removeExtensionConnector takes a plugin's connector out, and gives a migratable id back to the hub.
func (h *Manager) removeExtensionConnector(id string) {
	ch := h.connectorChange(id)
	ch.mu.Lock()
	// The Messages package -> built-in rollback is the reverse of the forward atomic hand-off: the package
	// proc.Conn stays registered and the runtime reconciler (after the process stops) Replace's it with the
	// module Remote in one registry lock. Removing the package connector here first would open a window where
	// concurrent All/Get readers observe zero imessage connectors (#16271, T16271-5 Round-1 finding).
	atomicIMessageRollback := id == imessagewire.ID && h.imessageRollbackRestoresBuiltin()
	h.removeExtensionConnectorLocked(id, atomicIMessageRollback)
	ch.mu.Unlock()
}

// removeExtensionConnectorLocked is the body of removeExtensionConnector; the caller holds connectorChange(id).mu.
// atomicIMessageRollback is true only for the imessage package -> built-in rollback whose module Remote is restored
// atomically by applyIMessage: the incumbent package connector is left in the registry for that Replace instead of
// being removed here.
func (h *Manager) removeExtensionConnectorLocked(id string, atomicIMessageRollback bool) {
	if id == "github" {
		h.clearGitHubExtToken()
	}
	if id == imessagewire.ID {
		ch := h.connectorChange(id) // the caller already holds ch.mu
		if atomicIMessageRollback {
			// The departing package conn is still registered but its runtime owner was deleted from ps.byID, so the
			// regime is Outgoing: derive E=false and force the id off before applyIMessage atomically Replaces it
			// with the module Remote. The built-in branch's deferred reconcile then restores the recorded G.
			h.applyIMessageHoldLocked(context.Background(), ch, nil)
			return
		}
		h.connectors.Remove(id)
		// The id is empty: record regime None so the content gate closes immediately (C fails on the Package
		// record), before restoreOwnConnector / the applyIMessage tail run.
		h.applyIMessageHoldLocked(context.Background(), ch, nil)
		h.restoreOwnConnector(id)
		return
	}
	if atomicIMessageRollback {
		return
	}
	h.connectors.Remove(id)
	h.restoreOwnConnector(id)
}

// hasOwnConnector says whether the hub has a connector of its own with id (running, or set aside for a plugin's).
func (h *Manager) hasOwnConnector(id string) bool {
	// A compiled GitHub module keeps the shared sign-in and preferences across an extension uninstall
	// even when the module is switched off and the registry slot is empty.
	if id == githubwire.ID && githubport.Factory(moduleswitch.Set{}) != nil {
		return true
	}
	if _, ok := h.migrated.Load(id); ok {
		return true
	}
	c := h.connectors.Get(id)
	if c == nil {
		return false
	}
	_, isExtension := c.(*proc.Conn)
	return !isExtension
}
