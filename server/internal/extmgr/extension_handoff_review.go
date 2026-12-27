package extmgr

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

// handoffReviewLine is one built-in in use that moves to its official marketplace package only once the owner confirms it
// (upgradesView.HandoffReview). Building it reads what the hub already has: nothing is downloaded, installed, granted
// or saved. The owner confirms through the marketplace's own preview and upgrade routes.
type handoffReviewLine struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Reason is the ExtensionView.MarketHandoff it waits with: not_saved or needs_permission.
	Reason string `json:"reason"`
	// Ready: its package can be confirmed now. Otherwise Detail says why not, and the built-in keeps running.
	Ready  bool   `json:"ready"`
	Detail string `json:"detail,omitempty"`
	// What the owner confirms: the package in Market, and the digest its preview must still have.
	Market           string                     `json:"market,omitempty"`
	Version          string                     `json:"version,omitempty"`
	Digest           string                     `json:"permissions_digest,omitempty"`
	Permissions      []extension.PermissionLine `json:"permissions,omitempty"`
	AddedPermissions []extension.PermissionLine `json:"added_permissions,omitempty"`
}

// pausedBuiltin is a built-in in use that a newer Persona no longer carries (upgradesView.Pauses).
type pausedBuiltin struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// handoffReview is p's line of the owner's list. It is false when p is switched off, or when its confirmation would
// not settle handoff (its market_handoff).
func (h *Manager) handoffReview(ctx context.Context, l i18n.Lang, p *extension.Extension, handoff string) (handoffReviewLine, bool) {
	if !p.Record.Enabled || handoff != handoffNotSaved && handoff != upgradeNeedsConsent {
		return handoffReviewLine{}, false
	}
	line := handoffReviewLine{ID: p.Record.ID, Name: p.L10n.Name(l, p.Full.Name), Reason: handoff}
	states := h.marketStates()
	official := slices.IndexFunc(states, func(s *marketState) bool { return extension.IsOfficialMarket(s.rec.Spec) })
	if official < 0 || states[official].index == nil || !marketVerified(states[official].rec) {
		line.Detail = i18n.T(l, "hub-extension_autoupgrade.review_market_unavailable")
		return line, true
	}
	s := states[official]
	line.Market = s.rec.ID
	entry := slices.IndexFunc(s.index.Extensions, func(e extension.MarketEntry) bool { return e.Parsed.ID == p.Record.ID })
	if entry < 0 {
		line.Detail = i18n.T(l, "hub-extension_autoupgrade.review_not_offered")
		return line, true
	}
	e := &s.index.Extensions[entry]
	item := h.catalogItem(l, s, e, e.Translations()) // the same answer as the catalog's own Upgrade button
	switch {
	case item.Problem != "":
		line.Detail = item.Problem
	case !item.Upgradable:
		line.Detail = i18n.T(l, "hub-extension_autoupgrade.review_cannot_replace")
	case !h.planBundle(ctx, e.Parsed, s.rec.ID).alone(): // the confirmation installs one package at a time
		line.Detail = i18n.T(l, "hub-extension_autoupgrade.review_brings_others")
	default:
		line.Ready, line.Version, line.Digest, line.Permissions = true, item.Version, extension.Digest(e.Parsed), item.Permissions
		line.AddedPermissions = extension.AddedWith(l, p.Full, e.Parsed, h.extensions.reg.SavedConfig(p))
	}
	return line, true
}

// saveConfirmedBuiltin saves built-in id as it stands before the package the owner confirmed (preview and its digest)
// takes its place. One that was never saved has no row to continue: its package would start as a new installation and
// leave behind what the built-in owns, such as the mail accounts from before installations had data of their own
// (mailLegacyHistory). A confirmation that does not match its preview saves nothing; the install then refuses it.
func (h *Manager) saveConfirmedBuiltin(ctx context.Context, id, preview, digest, actor string) error {
	reg := h.extensions.reg
	p, pv := reg.SnapshotExact(id), reg.PreviewOf(preview)
	if p == nil || !p.Record.MemoryOnlyBuiltin() || pv == nil || !pv.Upgrade || pv.UpgradeID() != id || digest == "" || pv.Digest != digest {
		return nil
	}
	return reg.SetEnabled(ctx, id, p.Record.Enabled, actor)
}

// pausedBuiltins are the built-ins in use that are not among carried, the ones a newer Persona has (the release
// manifest's builtin_extensions). Only the ones that move to the marketplace are compared: a release names no others.
func (h *Manager) pausedBuiltins(l i18n.Lang, carried []string) []pausedBuiltin {
	paused := []pausedBuiltin{}
	for _, p := range h.extensions.reg.Snapshots() {
		id := p.Record.ID
		if p.Record.Source == extension.SourceBuiltin && h.extensions.reg.AutoBuiltinHandoffOptedIn(id) && p.Record.Enabled && !slices.Contains(carried, id) {
			paused = append(paused, pausedBuiltin{ID: id, Name: p.L10n.Name(l, p.Full.Name)})
		}
	}
	return paused
}
