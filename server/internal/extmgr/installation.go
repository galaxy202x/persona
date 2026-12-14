package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
)

type Installation struct {
	host     *Manager
	provider *extension.Extension
	epoch    uint64
}

type installationHTTP struct{}

// ErrNoProvider keeps a failed bootstrap distinct from a missing contribution.
var ErrNoProvider = fmt.Errorf("no verified provider: %w", extension.ErrIdentity)

func (manager *Manager) BuiltinInstallation(ctx context.Context, id string) (Installation, error) {
	if !manager.ready(ctx) || manager.extensions == nil {
		return Installation{}, storage.ErrUnavailable
	}
	slot, reason := manager.snapshotBuiltinInstallation(ctx, id)
	if reason == assistantwire.CapabilityReasonCodeModuleLoadFailed {
		return Installation{}, extension.ErrIdentity
	}
	if reason != "" {
		return Installation{}, ErrNoProvider
	}
	return slot, nil
}

// The caller checks manager availability. Keep the reason tied to the same
// snapshot as the switch, without exposing a raw bootstrap error to clients.
func (manager *Manager) snapshotBuiltinInstallation(ctx context.Context, id string) (Installation, assistantwire.CapabilityReasonCode) {
	provider, epoch := manager.extensions.reg.SnapshotExactWithSettingsEpoch(id)
	switch {
	case epoch%2 != 0 || provider == nil:
		return Installation{}, assistantwire.CapabilityReasonCodeReadFailed
	case provider.Problem != "":
		return Installation{}, assistantwire.CapabilityReasonCodeModuleLoadFailed
	case !manager.extensions.reg.ContributionProvider(ctx, provider):
		return Installation{}, assistantwire.CapabilityReasonCodeOwnerUnverified
	}
	return Installation{host: manager, provider: provider, epoch: epoch}, ""
}

// FreshOfficial distinguishes a verified independent package from the
// built-in or its verified successor. The zero Installation is neither.
func (slot Installation) FreshOfficial() bool {
	return slot.InstalledPackage() && !slot.provider.Record.BuiltinPredecessor
}

// InstalledPackage includes verified handoffs as well as independent installations.
func (slot Installation) InstalledPackage() bool {
	return slot.provider != nil && slot.provider.Record.Source == extension.SourceInstalled
}

// ArchiveGeneration fences dormant reads to the verified installation.
// Without a provider the host can still find an unbundled built-in.
func (slot Installation) ArchiveGeneration() *time.Time {
	if slot.provider == nil {
		return nil
	}
	installed := slot.provider.Record.InstalledAt
	return &installed
}

func (slot Installation) Enabled() bool { return slot.provider != nil && slot.provider.Record.Enabled }

func (manager *Manager) SwitchModuleAlias(ctx context.Context, change assistantwire.ModuleSwitchUpdate, actor string) error {
	if manager == nil || !slices.Contains(manager.opts.BuiltinModuleAliases, change.Module) || !change.State.Valid() {
		return extension.ErrIdentity
	}
	slot, err := manager.BuiltinInstallation(ctx, change.Module)
	if err != nil {
		return err
	}
	return slot.SetEnabled(ctx, change.State == assistantwire.ModuleSwitchStateEnabled, actor)
}

func (manager *Manager) ReplaceModuleAliases(ctx context.Context, approved extension.BuiltinSwitches, changes map[string]bool, actor string, commit extension.BuiltinSwitchCommit) error {
	if !manager.Available() || manager.extensions == nil || manager.extensions.loadFailed.Load() {
		return errAssistantOffline
	}
	for id := range changes {
		if !slices.Contains(manager.opts.BuiltinModuleAliases, id) {
			return extension.ErrIdentity
		}
	}
	if err := manager.extensions.reg.ReplaceBuiltinSwitches(ctx, approved, changes, actor, commit); err != nil {
		return err
	}
	for _, id := range manager.opts.BuiltinModuleAliases {
		if changes[id] {
			manager.aliasEnabled(ctx, id)
		}
	}
	return nil
}

// BindAPI scopes work using an active API contribution to its current process.
// The manifest here is the effective one, after the owner's switches.
func (slot Installation) BindAPI(ctx context.Context, id string) (context.Context, context.CancelFunc, bool) {
	p := slot.provider
	if p == nil || p.Manifest == nil || !slices.Contains(p.Manifest.Items("api"), id) || slot.host.extensions.reg.SettingsMoved(p.Record.ID, slot.epoch) {
		return nil, nil, false
	}
	runtime := slot.host.aliasRuntime(p.Record)
	if runtime == nil {
		return nil, nil, false
	}
	return runtime.proc.BindRun(ctx)
}

func (slot Installation) SetEnabled(ctx context.Context, enabled bool, actor string) error {
	programs := slot.host.extensions
	if err := programs.reg.SetBuiltinEnabled(ctx, slot.provider.Record, enabled, actor); err != nil || !enabled {
		return err
	}
	slot.host.aliasEnabled(ctx, slot.provider.Record.ID)
	return nil
}

func (manager *Manager) aliasEnabled(ctx context.Context, id string) {
	if manager.waitForAlias(ctx, id) && manager.opts.ModuleAliasesChanged != nil {
		manager.opts.ModuleAliasesChanged()
	}
}

func (manager *Manager) waitForAlias(ctx context.Context, id string) bool {
	runtime := manager.extensions.runtimeAt(id)
	if runtime == nil || runtime.proc == nil || !runtime.proc.Spec().Startup {
		return false
	}
	ready, cancel := context.WithTimeout(ctx, host.ReadyWithin)
	defer cancel()
	return runtime.proc.Wait(ready) == nil
}

func (slot Installation) Archive(ctx context.Context, key string, reference func([]byte) (string, int, error)) ([]byte, error) {
	row := slot.provider.Record
	backend, ok := slot.host.store.(interface {
		DormantBuiltinStorage(context.Context, extension.Record) (json.RawMessage, error)
	})
	if !ok || !row.TrustedBuiltin() || row.Enabled || !row.Granted.Storage.Allows(key) || slot.host.extensions.reg.SettingsMoved(row.ID, slot.epoch) {
		return nil, storage.ErrDenied
	}
	raw, err := backend.DormantBuiltinStorage(ctx, row)
	if err != nil || raw == nil {
		return nil, err
	}
	state, err := loadBusinessStorage(raw)
	if err != nil {
		return nil, err
	}
	return state.ReadArchive(row.Granted.Storage, key, reference)
}

func (slot Installation) Dispatch(out http.ResponseWriter, req *http.Request, path string) error {
	forward, err := slot.host.installationRequest(req, path)
	if err != nil {
		return err
	}
	row, programs := slot.provider.Record, slot.host.extensions
	unlock := programs.lockRuntime(row.ID)
	runtime := programs.runtimeAt(row.ID)
	if !row.Enabled || runtime == nil || runtime.proc == nil || runtime.proxy == nil ||
		!runtime.recallNotBefore.Equal(row.InstalledAt) || !runtime.recordUpdatedAt.Equal(row.UpdatedAt) ||
		runtime.settingsEpoch != nil && *runtime.settingsEpoch != slot.epoch ||
		programs.reg.SettingsMoved(row.ID, slot.epoch) {
		unlock()
		return storage.ErrStale
	}
	lazy := runtime.proc.Spec().OnHTTP
	if lazy {
		unlock()
	}
	endHTTP, err := runtime.proc.BeginHTTP(forward.Context())
	if !lazy {
		unlock()
	}
	if err != nil {
		return err
	}
	defer endHTTP()
	ctx, cancel := context.WithTimeout(forward.Context(), host.ReadyWithin)
	defer cancel()
	if err := runtime.proc.Wait(ctx); err != nil {
		return err
	}
	if programs.runtimeAt(row.ID) != runtime || programs.reg.SettingsMoved(row.ID, slot.epoch) {
		return storage.ErrStale
	}
	slot.host.setCallerHeaders(forward)
	runtime.serveExtensionHTTP(out, forward)
	return nil
}

func (manager *Manager) installationRequest(req *http.Request, path string) (*http.Request, error) {
	caller, trusted := req.Context().Value(principalKey{}).(principal)
	if !trusted {
		caller = principalFrom(req)
		caller.ID = req.Header.Get(assistantwire.DeviceIDHeader)
	}
	if caller.Role != roleFull && caller.Role != roleAnswer && caller.Role != roleExtension {
		return nil, extension.ErrIdentity
	}
	if caller.Extension != "" {
		caller.Role = roleExtension
	}
	if caller.Role != roleExtension && strings.HasPrefix(caller.ID, "extension:") {
		return nil, extension.ErrIdentity
	}
	if caller.Role != roleFull && req.Method != http.MethodGet && req.Method != http.MethodHead {
		return nil, extension.ErrIdentity
	}
	ctx := context.WithValue(withPrincipal(req.Context(), caller), installationHTTP{}, true)
	forward := req.Clone(ctx)
	forward.URL = &url.URL{Path: path}
	forward.RequestURI = path
	lang := manager.requestLang(forward)
	forward.Header = make(http.Header)
	forward.Header.Set("Content-Type", "application/json")
	forward.Header.Set("Accept-Language", string(lang))
	if condition := req.Header.Get("If-Match"); condition != "" {
		forward.Header.Set("If-Match", condition)
	}
	forward.Trailer = nil
	return forward, nil
}

func (slot Installation) CallJSON(ctx context.Context, method, path string, data json.RawMessage, condition string, result any) (string, error) {
	// Only this host-created request may originate without a relayed role.
	// Keep an existing manager principal, including its restrictions.
	if _, ok := ctx.Value(principalKey{}).(principal); !ok {
		ctx = withPrincipal(ctx, principal{Role: roleFull})
	}
	req, err := http.NewRequestWithContext(ctx, method, path, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("If-Match", condition)
	answer := &bufferedAnswer{header: make(http.Header)}
	if err := slot.Dispatch(answer, req, path); err != nil {
		return "", err
	}
	if answer.status == http.StatusConflict {
		return "", extension.ErrSettingsMoved
	}
	if answer.status != http.StatusOK || answer.over {
		return "", fmt.Errorf("extension request failed: %d", answer.status)
	}
	return answer.header.Get("ETag"), json.Unmarshal(answer.body.Bytes(), result)
}
