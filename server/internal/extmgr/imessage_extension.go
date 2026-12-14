package extmgr

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/imessageport"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/imessagewire"
)

// The built-in extension Messages (#1830 step 6, docs/plans/plan-extensions.md "How iMessage uses it"): which Mac's Messages
// the connector imessage reads, picked in Settings › Extensions › Messages instead of manager.json's imessage.machine. The
// connector is the one it always was (its id, inbox, knowledge base, "Hand to Persona", "Delete data"); only where its
// Mac comes from changed:
//
//   - the extension on with a Mac picked: that Mac;
//   - else manager.json's imessage.machine until it is migrated;
//   - else no connector.
//
// hub.json's value moves into the extension once (migrateIMessage), marked so a Mac the user turns off later is not
// put back. A move that cannot be made is logged and the connector goes on with hub.json's: iMessage is never cut off.
// The Mac's node answers over plugin.node.call {id: imessage} when it says it has the built-in program, by the old
// connector.* names when it does not (Machine.callBuiltinProgram).

const imessageExtensionID = imessagewire.ID

// imessageMigratedKey marks manager.json's imessage.machine moved into the extension (or found nothing to move).
const imessageMigratedKey = "imessage.migrated_to_extension"

// imessageConfigSchema is the settings form's canonical (English) schema; imessageTranslations supplies the
// zh-Hans/ja field titles and descriptions through the extension L10n mechanism.
func imessageConfigSchema() json.RawMessage {
	ct := func(key string) string { return i18n.T(i18n.En, "hub-imessage_extension.cfg_"+key) }
	return json.RawMessage(`{"type":"object","properties":{"machines":{"type":"array","title":` + jsonString(ct("machines_title")) +
		`,"description":` + jsonString(ct("machines_description")) +
		`,"items":{"type":"string","format":"machine","x-os":["darwin"]},"uniqueItems":true,"maxItems":1}}}`)
}

// imessageManifest is the built-in Messages extension's manifest in English; imessageTranslations carries its name,
// description and settings-form text in the other languages. It is nil in a build without the iMessage module, which
// has no such extension.
func imessageManifest(h *Manager) *extension.Manifest {
	newRemote := imessageport.Factory(h.modules())
	if newRemote == nil {
		return nil
	}
	connector, _ := json.Marshal([]extension.ConnectorItem{{ID: imessagewire.ID, Name: newRemote(imessagewire.Config{}, "", nil).Name(),
		Capabilities: []string{"status", "tools", "events", "inbox", "archive", "machines"}}})
	return &extension.Manifest{ManifestVersion: extension.ManifestVersion, ID: imessageExtensionID,
		Name:        i18n.T(i18n.En, "hub-imessage_extension.manifest_name"),
		Version:     h.version,
		Description: i18n.T(i18n.En, "hub-imessage_extension.manifest_description"),
		Contributes: map[string]json.RawMessage{"connectors": connector}, Configuration: imessageConfigSchema(), Node: builtinNode("machines")}
}

// imessageTranslations are the manifest's name, description and settings-form text in every language but English.
func imessageTranslations() extension.Translations {
	out := extension.Translations{}
	for _, l := range []i18n.Lang{i18n.ZhHans, i18n.Ja} {
		t := func(key string) string { return i18n.T(l, "hub-imessage_extension."+key) }
		ct := func(key string) string { return i18n.T(l, "hub-imessage_extension.cfg_"+key) }
		out[l] = &extension.Translation{
			Name:        t("manifest_name"),
			Description: t("manifest_description"),
			Configuration: map[string]*extension.FieldText{
				"machines": {Title: ct("machines_title"), Description: ct("machines_description")},
			},
		}
	}
	return out
}

func imessageRowPickedMac(row *extension.Extension) string {
	if row == nil {
		return ""
	}
	var cfg struct {
		Machines []string `json:"machines"`
	}
	if json.Unmarshal(row.Record.Config, &cfg) != nil || len(cfg.Machines) != 1 {
		return ""
	}
	return cfg.Machines[0]
}

func (h *Manager) imessageRow() *extension.Extension {
	if h.extensions == nil || h.extensions.reg == nil {
		return nil
	}
	return h.extensions.reg.SnapshotExact(imessageExtensionID)
}

func (h *Manager) imessageMachine(row *extension.Extension) string {
	machine, _ := h.imessageSelection(row)
	return machine
}

func (h *Manager) imessageSelection(row *extension.Extension) (machine string, legacy bool) {
	if row != nil && row.Record.Enabled {
		if machine := imessageRowPickedMac(row); machine != "" {
			return machine, false
		}
	}
	if row != nil && row.Record.Source != extension.SourceBuiltin || !h.cfg.IMessage.Configured() {
		return "", false
	}
	if h.store != nil {
		var migrated bool
		if _, err := h.store.Setting(context.Background(), imessageMigratedKey, &migrated); err != nil {
			return "", true
		}
		if migrated {
			return "", false
		}
	}
	return h.cfg.IMessage.Machine, true
}

// migrateIMessage moves manager.json's imessage.machine into the extension, once: the Mac's id in its settings, the
// extension on. Nothing is moved when the extension already has a Mac. A name that matches no machine, or a write
// that fails, is logged and tried again at the next start; meanwhile the connector reads hub.json's.
func (h *Manager) migrateIMessage(ctx context.Context) {
	im := h.cfg.IMessage
	if !im.Configured() || h.store == nil || h.extensions == nil || h.extensions.reg == nil {
		return
	}
	var done bool
	if ok, err := h.store.Setting(ctx, imessageMigratedKey, &done); err == nil && ok && done {
		return
	}
	reg := h.extensions.reg
	p := h.imessageRow()
	if p == nil || p.Record.Source != extension.SourceBuiltin {
		return
	}
	_, revision := reg.ConfigSnapshot(p)
	if imessageRowPickedMac(p) != "" {
		_ = h.store.PutSetting(ctx, imessageMigratedKey, true) // the user picked one already: theirs stands
		return
	}
	id := h.machineIDFor(im.Machine)
	if id == "" {
		h.logf("imessage: manager.json's imessage.machine names no machine of this hub; 信息 reads it from manager.json")
		return
	}
	raw, _ := json.Marshal(map[string]any{"machines": []string{id}})
	if _, err := reg.SaveConfig(ctx, imessageExtensionID, raw, "hub", false, revision); err != nil {
		h.logf("imessage: moving manager.json's machine into 设置 › 扩展 › 信息: %v; 信息 reads it from manager.json", err)
		return
	}
	if err := reg.SetEnabled(ctx, imessageExtensionID, true, "hub"); err != nil {
		h.logf("imessage: turning on 设置 › 扩展 › 信息: %v; 信息 reads it from manager.json", err)
		return
	}
	if err := h.store.PutSetting(ctx, imessageMigratedKey, true); err != nil {
		h.logf("imessage: marking the move done: %v", err)
	}
	h.logf("imessage: manager.json's imessage.machine moved to 设置 › 扩展 › 信息 (manager.json's is read-only now)")
}

// retireIMessage runs under the runtime and settings locks. Keep the old slot
// visible for Registry.Replace, but stop its workers and join outstanding reads
// before switching the package, the Mac or the archive writer.
func (h *Manager) retireIMessage(ctx context.Context) error {
	const id = imessageExtensionID
	previous := h.imessageProvider.Load()
	if previous == nil && h.connectors.Get(id) == nil {
		return nil
	}
	h.imessageArchive.revoke()
	h.imessageEpoch.Add(1)
	if r := h.imessage(); r != nil {
		r.SetAI(false)
	}
	h.replaceIMessageProviderLocked(nil)
	ch := h.connectorChange(id)
	ch.mu.Lock()
	h.imessageMarkHostOffLocked()
	h.connectors.StartOffAndWait(id)
	ch.mu.Unlock()
	h.imessageReads.Lock()
	h.imessageReads.Unlock()
	if previous != nil {
		h.stopIMessageNode(ctx, previous.machineID)
	}
	return h.imessageArchive.disable(ctx)
}

// Serialize withdrawal with a start already on the wire. A disconnected
// node cannot read on its own: the reader serves requests only, and the
// withdrawn lease is no longer renewed.
func (h *Manager) stopIMessageNode(ctx context.Context, machine string) {
	ps := h.extensions
	lock := ps.nodes.lock(machine)
	lock.Lock()
	defer lock.Unlock()
	ps.forgetNodeState(imessageExtensionID, machine)
	m := h.machineByID(machine)
	if m == nil || !m.isOnline() || !m.handsOff(imessageExtensionID) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := m.call(ctx, "plugin.node.stop", map[string]string{"id": imessageExtensionID}, nil); err != nil {
		h.logf("imessage: stopping node reader: %v", err)
	}
}

// applyIMessage reconciles the selected Mac after startup or a runtime change.
// A rollback replaces the stopped package atomically, after its process exits.
func (h *Manager) applyIMessage() {
	_ = h.imessageSettingsMu.lock(context.Background())
	defer h.imessageSettingsMu.unlock()
	h.applyIMessageLocked(false)
}

func (h *Manager) applyIMessageLocked(replace bool) {
	defer h.applyIMessageHold(context.Background())
	row := h.imessageRow()
	want := h.imessageMachine(row)
	if want == "" && row != nil && (row.Record.Source == extension.SourceBuiltin || h.approvedIMessageReader(row.Record, row.Manifest)) {
		h.rememberIMessageMac(imessageRowPickedMac(row))
	}
	if row != nil && row.Record.Source != extension.SourceBuiltin {
		if !approvedIMessageProvider(row.Record, h.marketSpec) {
			want = ""
		}
		h.applyIMessageProvider(want, row.Record.UpdatedAt)
		return
	}
	h.replaceIMessageProviderLocked(nil)
	if cur := h.imessage(); !replace && cur != nil && cur.Machine() == want {
		return
	}
	h.imessageArchive.revoke()
	if want == "" {
		// No Mac to read (the built-in row is off or has no picked Mac and manager.json has no fallback): the
		// built-in must not hold a Messages connector. Remove any incumbent (for example a Remote for a Mac that was
		// just cleared); the id's steady state is empty.
		if h.connectors.Get(imessagewire.ID) != nil {
			h.connectors.Remove(imessagewire.ID)
		}
		return
	}
	remote, err := h.newIMessageRemote(imessagewire.Config{Machine: want})
	if err != nil {
		h.logf("imessage connector: %v", err)
		return
	}
	// Atomic proc.Conn -> Remote (or a stale Remote -> a fresh Remote for a changed Mac) hand-off. The hub-tool
	// shadow check and Registry.Replace's validation run before the incumbent is dropped; the swap itself is one
	// registry lock, so readers never see the id missing or duplicated, and a rejected replacement leaves the
	// incumbent serving. Registry.Replace inherits the id's persisted off state; the deferred hold re-applies the
	// stored generic switch (the built-in enforces Hand to Persona inside its own Remote with the stored AI flag).
	if err := h.replaceConnector(remote); err != nil {
		h.logf("imessage connector: %v", err)
		return
	}
}

// imessageRollbackRestoresBuiltin reports whether removing the current imessage package connector is the
// package -> built-in rollback whose replacement is the module Remote: this build includes the iMessage module, the
// registry's imessage row is the compiled-in built-in (or absent), and a Mac is configured for the built-in path.
// removeExtensionConnector uses it to skip the ordinary Registry.Remove for that one transition, leaving the package
// connector in place until applyIMessage atomically Replace's it with the Remote. Every other imessage removal (an
// installed row still owns the id during a package restart, a build without the module, or no Mac configured) takes
// the normal remove path.
func (h *Manager) imessageRollbackRestoresBuiltin() bool {
	if imessageport.Factory(h.modules()) == nil {
		return false
	}
	row := h.imessageRow()
	return (row == nil || row.Record.Source == extension.SourceBuiltin) && h.imessageMachine(row) != ""
}

// An enabled extension without a Mac is not running yet: its form is the next step, and the connector appears once
// one is picked. Do not turn hub.json's configured fallback into a setup failure. For an installed provider row the
// manager.json fallback does not count (imessageMachine gates it on the built-in row): the package's own settings
// own its Mac.
func (ps *extensions) imessageView(ctx context.Context, p *extension.Extension, v *ExtensionView) {
	if p.Record.ID != imessageExtensionID || !p.Record.Enabled || v.Status == extensionIncompatible || v.Status == host.StateError {
		return
	}
	if ps.h.imessageMachine(p) != "" {
		return
	}
	v.Status, v.NeedsSetup = extensionNeedsSetup, append(v.NeedsSetup, i18n.T(ps.h.contextLang(ctx), "hub-imessage_extension.no_mac"))
}

// imessageOneMac refuses a second Mac for Messages with the one already on named: one Mac only (the same Apple ID's Macs
// hold the same messages, read twice they would come twice).
func (h *Manager) imessageOneMac(raw json.RawMessage) *extension.FieldError {
	var next struct {
		Machines []string `json:"machines"`
	}
	if json.Unmarshal(raw, &next) != nil || len(next.Machines) <= 1 {
		return nil
	}
	cur := imessageRowPickedMac(h.imessageRow())
	other := next.Machines[0]
	if cur != "" && slices.Contains(next.Machines, cur) {
		other = cur
	}
	return &extension.FieldError{Path: "machines", Message: i18n.T(h.userLang(), "hub-imessage_extension.one_mac", i18n.Args{"name": h.machineName(other)})}
}

var errNoIMessageMac = i18n.Err("hub-imessage_extension.no_mac")
