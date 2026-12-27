package extmgr

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Per-extension write-tool approval skip (docs/extensions/extensions.md "Serving the write tools"):
// an extension cannot declare itself auto-approved in its manifest. Only the owner (a full-access device) may opt in
// per extension to skip per-call approval cards for its non-outward write tools (contributes.mcp_tools items with
// access: write or mixed and audience != human_external). Outward write tools (audience: human_external, mcpOutward)
// always remain owner-gated regardless of this switch. Uninstalling an extension forgets its choice so reinstalling
// the same ID starts with approval required by default.

const (
	extensionWriteApprovalKey            = "extensions.write_approval"
	extensionWriteApprovalGenerationsKey = "extensions.write_approval_generations"
	auditExtensionWriteApproval          = "write_approval"
)

type writeApprovalSettings struct {
	// Skip records the extensions (keyed by Record.StorageKey()) whose non-outward mcp_tools writes skip per-call
	// approval cards. Absent or false means approval is required on every call.
	Skip map[string]bool `json:"skip,omitempty"`
	// LegacyInlineGenerations reads any inline skip_generations written before pins moved to
	// extensionWriteApprovalGenerationsKey. New writes keep Skip-only in extensionWriteApprovalKey so N-1 managers
	// rewriting extensions.write_approval cannot drop generation pins.
	LegacyInlineGenerations map[string]string `json:"skip_generations,omitempty"`
}

type writeApprovalGenerations struct {
	// Pins binds each opted-in StorageKey to the JSONB-safe installation generation token
	// (writeApprovalInstallToken) that received consent. Stored under extensionWriteApprovalGenerationsKey so an
	// N-1 manager writing extensions.write_approval never strips generation pins during rolling upgrades.
	Pins map[string]string `json:"pins,omitempty"`
}

type extensionWriteApprovals struct {
	mu          sync.Mutex
	save        sync.Mutex // serializes store writes of the latest snapshot
	loaded      bool
	settings    writeApprovalSettings
	generations writeApprovalGenerations
	beforeSave  func() // test hook invoked inside save.Lock just before PutSetting
}

func (s writeApprovalSettings) clone() writeApprovalSettings {
	s.Skip = maps.Clone(s.Skip)
	s.LegacyInlineGenerations = nil
	return s
}

func (g writeApprovalGenerations) clone() writeApprovalGenerations {
	g.Pins = maps.Clone(g.Pins)
	return g
}

// canonicalStoredTime normalizes t to UTC microsecond precision, matching Postgres timestamptz columns
// (plugins.installed_at / plugins.updated_at). A zero timestamp stays "".
func canonicalStoredTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
}

// writeApprovalInstallToken identifies the installation slot of p (persisted in extensionWriteApprovalGenerationsKey).
// Uses printable JSONB-safe separator "|" (never NUL, which Postgres JSONB sanitization strips). It survives in-place
// upgrades and config updates (which preserve InstalledAt) while changing on uninstall + reinstall.
func writeApprovalInstallToken(p *extension.Extension) string {
	if p == nil {
		return ""
	}
	return strings.Join([]string{
		p.Record.StorageKey(),
		canonicalStoredTime(p.Record.InstalledAt),
	}, "|")
}

// writeApprovalInstallGeneration identifies one concrete persisted package generation of p for persona_settings
// approval-card staleness checks, using database-stored microsecond timestamp precision and printable separators so
// durable cards remain valid across a manager restart and Postgres reload while rejecting uninstall/reinstall,
// upgrade/rollback, or revision changes.
func writeApprovalInstallGeneration(p *extension.Extension) string {
	if p == nil {
		return ""
	}
	return strings.Join([]string{
		p.Record.StorageKey(),
		p.Record.Source,
		p.Record.Version,
		canonicalStoredTime(p.Record.InstalledAt),
		canonicalStoredTime(p.Record.UpdatedAt),
	}, "|")
}

func skipApprovalEnabledFor(s writeApprovalSettings, g writeApprovalGenerations, p *extension.Extension) bool {
	if p == nil {
		return false
	}
	key := p.Record.StorageKey()
	if !s.Skip[key] {
		return false
	}
	if pinned, ok := g.Pins[key]; ok && pinned != "" && pinned != writeApprovalInstallToken(p) {
		return false
	}
	return true
}

// hasSkippableWriteTools reports whether p's full manifest declares at least one mcp_tools item that is write-capable
// (access write or mixed) and not an outward write (audience != human_external). Extensions without any eligible tool
// expose no skip_write_approval switch in the API or UI.
func hasSkippableWriteTools(p *extension.Extension) bool {
	if p == nil || p.Full == nil {
		return false
	}
	for _, item := range p.Full.MCPTools() {
		if item.Access != wire.MCPToolAccessRead && !mcpOutward(item) {
			return true
		}
	}
	return false
}

func (ps *extensions) loadWriteApprovals(ctx context.Context) error {
	if ps == nil {
		return nil
	}
	wa := &ps.writeApprovals
	wa.mu.Lock()
	if wa.loaded {
		wa.mu.Unlock()
		return nil
	}
	wa.mu.Unlock()

	wa.save.Lock()
	defer wa.save.Unlock()
	return ps.loadWriteApprovalsSaveLocked(ctx)
}

func (ps *extensions) loadWriteApprovalsSaveLocked(ctx context.Context) error {
	wa := &ps.writeApprovals
	wa.mu.Lock()
	if wa.loaded {
		wa.mu.Unlock()
		return nil
	}
	wa.mu.Unlock()

	var s writeApprovalSettings
	var g writeApprovalGenerations
	if ps.h != nil && ps.h.store != nil {
		if _, err := ps.h.store.Setting(ctx, extensionWriteApprovalKey, &s); err != nil {
			return err
		}
		if _, err := ps.h.store.Setting(ctx, extensionWriteApprovalGenerationsKey, &g); err != nil {
			return err
		}
		// Migrate any legacy inline pin from #42550 into the dedicated key immediately and durably,
		// so an N-1 manager rewriting extensions.write_approval before the next toggle cannot erase the pin.
		migrated := false
		for k, legacyPin := range s.LegacyInlineGenerations {
			if legacyPin == "" || strings.ContainsRune(legacyPin, '\x00') {
				continue
			}
			if _, exists := g.Pins[k]; !exists {
				if g.Pins == nil {
					g.Pins = map[string]string{}
				}
				g.Pins[k] = legacyPin
				migrated = true
			}
		}
		if migrated {
			if err := ps.h.store.PutSetting(ctx, extensionWriteApprovalGenerationsKey, g.clone()); err != nil {
				return err
			}
		}
		s.LegacyInlineGenerations = nil
	}
	wa.mu.Lock()
	wa.settings = s
	wa.generations = g
	wa.loaded = true
	wa.mu.Unlock()
	return nil
}

// skipWriteApproval reports whether the owner opted in to skipping per-call approval cards for p's non-outward
// mcp_tools writes. Errors loading settings fail closed (false: still ask for approval).
func (ps *extensions) skipWriteApproval(ctx context.Context, p *extension.Extension) bool {
	if ps == nil || p == nil {
		return false
	}
	if err := ps.loadWriteApprovals(ctx); err != nil {
		ps.logf("extensions: loading write-approval settings: %v", err)
		return false
	}
	wa := &ps.writeApprovals
	wa.mu.Lock()
	defer wa.mu.Unlock()
	return skipApprovalEnabledFor(wa.settings, wa.generations, p)
}

// setWriteApproval persists the owner's skip choice for p and records an extension audit entry.
func (ps *extensions) setWriteApproval(ctx context.Context, p *extension.Extension, skip bool, who string) error {
	return ps.setWriteApprovalGuarded(ctx, p, skip, who, "", false, false)
}

// setWriteApprovalForGeneration atomically verifies under the registry operation fence and write-approval save lock
// that the extension identified by id still matches expectedGeneration and expectedBefore before persisting skip bound
// to that installation generation. Because the registry fence is held across the check and persistence, neither an
// uninstall/reinstall nor an in-place upgrade can commit between verification and save.
func (ps *extensions) setWriteApprovalForGeneration(
	ctx context.Context,
	id string,
	expectedGeneration string,
	expectedBefore bool,
	skip bool,
	who string,
	settingKey string,
) error {
	if ps == nil || ps.reg == nil {
		return fmt.Errorf("%s changed since the card was shown; nothing saved: get it again (%w)", settingKey, approval.ErrStale)
	}
	return ps.setWriteApprovalGuarded(ctx, nil, skip, who, id, true, expectedBefore, expectedGeneration, settingKey)
}

func (ps *extensions) setWriteApprovalGuarded(
	ctx context.Context,
	p *extension.Extension,
	skip bool,
	who string,
	guardID string,
	guarded bool,
	expectedBefore bool,
	guardArgs ...string,
) error {
	if err := ps.loadWriteApprovals(ctx); err != nil {
		return err
	}
	var expectedGeneration, settingKey string
	if guarded && len(guardArgs) >= 2 {
		expectedGeneration, settingKey = guardArgs[0], guardArgs[1]
	}

	var target *extension.Extension
	commit := func() error {
		wa := &ps.writeApprovals
		wa.save.Lock()
		defer wa.save.Unlock()
		if err := ps.loadWriteApprovalsSaveLocked(ctx); err != nil {
			return err
		}

		cur := p
		if guarded {
			live := ps.reg.Snapshot(guardID)
			if live == nil || live.ReadOnly() || live.Record.Source == extension.SourceDev || !hasSkippableWriteTools(live) || writeApprovalInstallGeneration(live) != expectedGeneration {
				return fmt.Errorf("%s changed since the card was shown; nothing saved: get it again (%w)", settingKey, approval.ErrStale)
			}
			cur = live
		}
		target = cur
		key := cur.Record.StorageKey()
		token := writeApprovalInstallToken(cur)

		wa.mu.Lock()
		if guarded && skipApprovalEnabledFor(wa.settings, wa.generations, cur) != expectedBefore {
			wa.mu.Unlock()
			return fmt.Errorf("%s changed since the card was shown; nothing saved: get it again (%w)", settingKey, approval.ErrStale)
		}
		candidateSettings := wa.settings.clone()
		candidateGens := wa.generations.clone()
		if skip {
			if candidateSettings.Skip == nil {
				candidateSettings.Skip = map[string]bool{}
			}
			candidateSettings.Skip[key] = true
			if candidateGens.Pins == nil {
				candidateGens.Pins = map[string]string{}
			}
			candidateGens.Pins[key] = token
		} else {
			delete(candidateSettings.Skip, key)
			delete(candidateGens.Pins, key)
		}
		outSettings := candidateSettings.clone()
		outGens := candidateGens.clone()
		beforeSave := wa.beforeSave
		wa.mu.Unlock()

		if beforeSave != nil {
			beforeSave()
		}
		if ps.h != nil && ps.h.store != nil {
			// Order the two writes so every partial failure or crash leaves persisted state fail-closed:
			//   - enable (skip == true): write the generation pin first, then Skip[key]=true
			//     (failure on the second write leaves Skip=false with a pin).
			//   - disable (skip == false): clear Skip[key] first, then delete the generation pin
			//     (failure on the second write leaves Skip=false with the old pin still intact,
			//      never an unpinned Skip=true).
			if skip {
				if err := ps.h.store.PutSetting(ctx, extensionWriteApprovalGenerationsKey, outGens); err != nil {
					return err
				}
				if err := ps.h.store.PutSetting(ctx, extensionWriteApprovalKey, outSettings); err != nil {
					wa.mu.Lock()
					wa.generations = candidateGens
					wa.mu.Unlock()
					return err
				}
			} else {
				if err := ps.h.store.PutSetting(ctx, extensionWriteApprovalKey, outSettings); err != nil {
					return err
				}
				if err := ps.h.store.PutSetting(ctx, extensionWriteApprovalGenerationsKey, outGens); err != nil {
					wa.mu.Lock()
					wa.settings = candidateSettings
					wa.mu.Unlock()
					return err
				}
			}
		}
		wa.mu.Lock()
		wa.settings = candidateSettings
		wa.generations = candidateGens
		wa.mu.Unlock()
		return nil
	}

	var err error
	if guarded {
		err = ps.reg.WithOperationFence(commit)
	} else {
		err = commit()
	}
	if err != nil {
		return err
	}
	if ps.h != nil {
		ps.h.audit(ctx, target.Record.ID, auditExtensionWriteApproval, who, map[string]any{"skip": skip})
	}
	ps.logf("extension %s: skip_write_approval=%v (by %s)", target.Record.ID, skip, who)
	return nil
}

// forgetWriteApproval drops the saved write-approval preference when an extension is uninstalled so reinstalling the
// same ID starts with approval required by default.
func (ps *extensions) forgetWriteApproval(ctx context.Context, key string) {
	if ps == nil || key == "" {
		return
	}
	if err := ps.loadWriteApprovals(ctx); err != nil {
		ps.logf("plugin %s: forgetting write-approval preference: %v", key, err)
		return
	}
	wa := &ps.writeApprovals
	wa.save.Lock()
	defer wa.save.Unlock()
	wa.mu.Lock()
	_, okSkip := wa.settings.Skip[key]
	_, okGen := wa.generations.Pins[key]
	if !okSkip && !okGen {
		wa.mu.Unlock()
		return
	}
	candidateSettings := wa.settings.clone()
	candidateGens := wa.generations.clone()
	delete(candidateSettings.Skip, key)
	delete(candidateGens.Pins, key)
	outSettings := candidateSettings.clone()
	outGens := candidateGens.clone()
	wa.mu.Unlock()
	if ps.h != nil && ps.h.store != nil {
		if err := ps.h.store.PutSetting(ctx, extensionWriteApprovalKey, outSettings); err != nil {
			ps.logf("plugin %s: forgetting write-approval preference: %v", key, err)
			return
		}
		if err := ps.h.store.PutSetting(ctx, extensionWriteApprovalGenerationsKey, outGens); err != nil {
			wa.mu.Lock()
			wa.settings = candidateSettings
			wa.mu.Unlock()
			ps.logf("plugin %s: forgetting write-approval generation pin: %v", key, err)
			return
		}
	}
	wa.mu.Lock()
	wa.settings = candidateSettings
	wa.generations = candidateGens
	wa.mu.Unlock()
}

// decorateWriteApproval populates ExtensionView.SkipWriteApproval only when p declares at least one eligible
// non-outward write tool.
func (ps *extensions) decorateWriteApproval(ctx context.Context, v *ExtensionView, p *extension.Extension) {
	if !hasSkippableWriteTools(p) {
		return
	}
	skip := ps.skipWriteApproval(ctx, p)
	v.SkipWriteApproval = &skip
}

// writeApprovalRoutes registers PUT /api/v1/extensions/{id}/-/write-approval for full-access user devices (never
// an extension token).
func (h *Manager) writeApprovalRoutes(api *http.ServeMux, full func(f func(w http.ResponseWriter, r *http.Request, p *extension.Extension)) http.HandlerFunc) {
	api.HandleFunc("PUT /api/v1/extensions/{id}/-/write-approval", full(func(w http.ResponseWriter, r *http.Request, p *extension.Extension) {
		if principalOf(r.Context()).Extension != "" {
			writeExtensionResponseErr(w, r, http.StatusForbidden, i18n.ErrEnglish("extension-status.read_only_device"))
			return
		}
		var in struct {
			Skip *bool `json:"skip"`
		}
		if !readExtensionJSON(w, r, &in) {
			return
		}
		if in.Skip == nil {
			writeExtensionResponseError(w, r, http.StatusBadRequest, "bad_request", errors.New("skip: true or false"))
			return
		}
		if !hasSkippableWriteTools(p) {
			writeExtensionResponseError(w, r, http.StatusBadRequest, "no_write_tools", i18n.Err("hub-extension_routes.no_write_tools"))
			return
		}
		if err := h.extensions.setWriteApproval(r.Context(), p, *in.Skip, actor(r)); err != nil {
			writeExtensionResponseError(w, r, http.StatusInternalServerError, "internal", err)
			return
		}
		d, ok := h.extensions.detailSnapshot(r.Context(), p.Record.ID)
		if !ok {
			writeExtensionResponseError(w, r, http.StatusNotFound, "not_found", errNoExtension)
			return
		}
		writeExtensionJSON(w, r, detailOut(r, d))
	}))
}
