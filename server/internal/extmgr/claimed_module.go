package extmgr

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/modapi"
)

type recordSpaceStore interface {
	ExtensionStorageSpaceID(context.Context, string, time.Time) (string, bool, error)
}

func (h *Manager) claimedModuleFor(id string) modapi.ClaimedModulePolicy {
	if h == nil || h.opts.ClaimedModule == nil || h.opts.ClaimedModule.Contract().ID != modapi.ModuleID(id) {
		return nil
	}
	return h.opts.ClaimedModule
}

// claimedModuleContributes applies the module switch only to the configured ownership-protected module. Other
// extensions keep their ordinary record and contribution visibility; the claimed record itself is never disabled.
func (h *Manager) claimedModuleContributes(id string) bool {
	policy := h.claimedModuleFor(id)
	return policy == nil || h.modules().On(string(policy.Contract().ID))
}

// ModuleProviderStatus verifies the exact target named by the configured module policy. It does not add that module
// to a generic provider list, and a running process is never proof of ownership.
func (h *Manager) ModuleProviderStatus(ctx context.Context) (modapi.InstallationProviderStatus, error) {
	if h == nil || h.opts.ClaimedModule == nil {
		// Older stores and unit-test doubles predate the authority row and retain the legacy behavior.
		return modapi.InstallationProviderStatus{Authority: modapi.ModuleOwnershipLegacy}, nil
	}
	return h.moduleProviderStatus(ctx, h.opts.ClaimedModule)
}

func (h *Manager) moduleProviderStatus(ctx context.Context, policy modapi.ClaimedModulePolicy) (modapi.InstallationProviderStatus, error) {
	contract := policy.Contract()
	authority, err := policy.ModuleOwnershipSnapshot(ctx)
	if err != nil {
		return modapi.InstallationProviderStatus{}, err
	}
	status := modapi.InstallationProviderStatus{Authority: authority.State, Epoch: authority.Epoch}
	if authority.State != modapi.ModuleOwnershipClaimed || h.extensions == nil {
		return status, nil
	}
	p, epoch := h.extensions.reg.SnapshotExactWithSettingsEpoch(string(contract.ID))
	if p == nil || p.Full == nil {
		return status, nil
	}
	spaces, ok := h.opts.Store.(recordSpaceStore)
	if !ok {
		return status, errors.New("claimed module target cannot be matched to a storage space")
	}
	spaceID, found, err := spaces.ExtensionStorageSpaceID(ctx, p.Record.StorageKey(), p.Record.InstalledAt)
	if err != nil {
		return status, err
	}
	if !found {
		spaceID = ""
	}
	var official bool
	if authority.Evidence.PackageDigest != "" {
		official = h.installedOfficialPackage(ctx, p.Record)
	} else {
		// Claims without a pinned package digest still require a trusted catalog.
		official = officialPackage(p.Record, h.signedMarketSpec(ctx))
	}
	matched, enabled := claimedInstallationMatches(p, modapi.StorageSpaceID(spaceID), official, authority.Target, authority.Evidence,
		contract, h.modules().On(string(contract.ID)))
	status.Matched, status.Enabled = matched, enabled
	if !matched {
		return status, nil
	}
	generation := p.Record.InstalledAt.UTC().UnixMicro()
	identity := claimedProviderIdentity(h.opts.ManagerID, p)
	provider := &modapi.InstallationProvider{
		Extension: string(contract.ID), StorageKey: p.Record.StorageKey(), SpaceID: modapi.StorageSpaceID(spaceID),
		InstallationGeneration: generation, Version: p.Record.Version, PackageDigest: p.Record.PackageDigest,
		Identity: identity,
	}
	status.Provider = provider
	if enabled {
		slot := Installation{host: h, provider: p, epoch: epoch}
		if runtime := slot.activeRuntime(); runtime != nil && runtime.proc != nil {
			status.Active = true
			provider.Identity.Run = strconv.FormatUint(runtime.proc.Generation(), 10)
		}
	}
	return status, nil
}

// claimedInstallationMatches is the pure verification matrix. The caller supplies the stable space id read from the
// Manager database, the installation's official provenance, the host-owned contract and the persisted module switch.
func claimedInstallationMatches(p *extension.Extension, spaceID modapi.StorageSpaceID, official bool,
	target modapi.ClaimedInstallationTarget, evidence modapi.PackageEvidence,
	contract modapi.ClaimedModuleContract, moduleOn bool) (matched, enabled bool) {
	if !claimedInstallationInvariants(p, spaceID, official, target, contract) {
		return false, false
	}
	// The claim pins the exact approved package; a version or digest mismatch fails closed. Only an
	// official in-place upgrade rotates this evidence (refreshClaimedModuleEvidenceAfterUpgrade), and
	// that rotation re-runs every invariant above.
	if (evidence.PackageVersion != "" && evidence.PackageVersion != p.Record.Version) ||
		(evidence.PackageDigest != "" && evidence.PackageDigest != p.Record.PackageDigest) {
		return false, false
	}
	enabled = p.Record.Enabled && moduleOn
	for _, required := range contract.RequiredContributions {
		point, id, _ := strings.Cut(required, "/")
		if p.Manifest == nil || !slices.Contains(p.Manifest.Items(point), id) {
			enabled = false
		}
	}
	return true, enabled
}

// claimedInstallationInvariants verifies the stable identity, provenance, grant and contribution facts that must
// survive an official in-place upgrade of one claimed installation. It deliberately excludes the pinned package
// evidence: an upgrade changes Version/PackageDigest and refreshClaimedModuleEvidenceAfterUpgrade re-pins them only
// after these invariants hold.
func claimedInstallationInvariants(p *extension.Extension, spaceID modapi.StorageSpaceID, official bool,
	target modapi.ClaimedInstallationTarget, contract modapi.ClaimedModuleContract) bool {
	if p == nil || p.Full == nil || p.Problem != "" || !official || p.Record.Remote != nil ||
		p.Record.ID != string(contract.ID) || p.Record.Source != extension.SourceInstalled ||
		!p.Full.Runtime.SpeaksRPC() || p.Record.GrantedDigest == "" ||
		p.Record.GrantedDigest != extension.Digest(p.Full) ||
		target.Extension != contract.ID || target.StorageKey != p.Record.StorageKey() ||
		target.SpaceID == "" || target.SpaceID != spaceID || target.InstallationGeneration <= 0 ||
		target.InstallationGeneration != p.Record.InstalledAt.UTC().UnixMicro() {
		return false
	}
	for _, collection := range contract.RequiredRecords {
		if !p.Record.Granted.Storage.AllowsRecord(extension.RecordCollection(collection)) {
			return false
		}
	}
	for _, required := range contract.RequiredContributions {
		point, id, _ := strings.Cut(required, "/")
		if !slices.Contains(p.Full.Items(point), id) {
			return false
		}
	}
	return true
}

// reconcileClaimedModuleEvidenceAfterLoad repairs the one in-memory upgrade callback that can be lost when the process
// exits after Registry.Load commits a package but before its change handler refreshes claim evidence. It uses the same
// fail-closed stable invariants and atomic adapter CAS as the live upgrade path; it never changes ownership or enables
// a module.
func (h *Manager) reconcileClaimedModuleEvidenceAfterLoad(ctx context.Context) {
	if h == nil || h.opts.ClaimedModule == nil || h.extensions == nil || h.extensions.reg == nil {
		return
	}
	p := h.extensions.reg.SnapshotExact(string(h.opts.ClaimedModule.Contract().ID))
	if p == nil {
		return
	}
	h.refreshClaimedModuleEvidenceAfterUpgrade(ctx, p, "startup reconciliation")
}

// refreshClaimedModuleEvidenceAfterUpgrade re-pins the claim's package evidence after an official in-place upgrade
// of the claimed module. It runs on the registry's upgraded change, after the new record and manifest are committed.
// The same stable invariants as claimedInstallationMatches must hold against the current snapshot and the
// persisted target; the authority adapter then performs an atomic state/epoch/target-CAS update that preserves the
// original claim source and authorization digest and records the upgrading actor. Every failure is logged and
// leaves the old evidence in place, so status stays fail-closed until a verified upgrade or an explicit re-claim.
func (h *Manager) refreshClaimedModuleEvidenceAfterUpgrade(ctx context.Context, p *extension.Extension, actor string) {
	if h == nil || p == nil || h.opts.ClaimedModule == nil {
		return
	}
	policy := h.opts.ClaimedModule
	contract := policy.Contract()
	if p.Record.ID != string(contract.ID) {
		return
	}
	ownership, err := policy.ModuleOwnershipSnapshot(ctx)
	if err != nil {
		h.logf("claimed module %s: evidence refresh skipped: ownership read failed: %v", contract.ID, err)
		return
	}
	if ownership.State != modapi.ModuleOwnershipClaimed || ownership.Epoch <= 0 {
		return
	}
	if ownership.Evidence.PackageVersion == p.Record.Version &&
		ownership.Evidence.PackageDigest == p.Record.PackageDigest {
		return
	}
	spaces, ok := h.opts.Store.(recordSpaceStore)
	if !ok {
		h.logf("claimed module %s: evidence refresh skipped: manager store cannot resolve storage spaces", contract.ID)
		return
	}
	spaceID, found, err := spaces.ExtensionStorageSpaceID(ctx, p.Record.StorageKey(), p.Record.InstalledAt)
	if err != nil {
		h.logf("claimed module %s: evidence refresh skipped: storage space read failed: %v", contract.ID, err)
		return
	}
	if !found {
		spaceID = ""
	}
	official := officialPackage(p.Record, h.signedMarketSpec(ctx))
	if !claimedInstallationInvariants(p, modapi.StorageSpaceID(spaceID), official, ownership.Target, contract) {
		h.logf("claimed module %s: evidence refresh refused: the upgraded installation failed claim invariants", contract.ID)
		return
	}
	if p.Record.Version == "" || p.Record.PackageDigest == "" {
		h.logf("claimed module %s: evidence refresh refused: the upgraded package has no version or digest", contract.ID)
		return
	}
	evidence := modapi.PackageEvidence{PackageVersion: p.Record.Version, PackageDigest: p.Record.PackageDigest}
	if err := policy.RefreshClaimEvidence(ctx, ownership, evidence, actor); err != nil {
		h.logf("claimed module %s: evidence refresh failed: %v", contract.ID, err)
	}
}

// claimedProviderIdentity derives each identity only for its own purpose. The stable record refs do not contain the
// installation timestamp; the quick/scope and device pseudonyms do, so a reinstall invalidates old device consent and
// quick tickets without changing the durable business namespace.
func claimedProviderIdentity(managerID string, p *extension.Extension) modapi.InstallationIdentity {
	ownerRef, dataInstallationRef := recordInitializationRefs(managerID, p.Record.StorageKey())
	generation := p.Record.InstalledAt.UTC().UnixMicro()
	return modapi.InstallationIdentity{
		DataOwnerRef:         ownerRef,
		DataInstallationRef:  dataInstallationRef,
		InstallationScope:    db.ExtensionInstallationScope(p.Record.StorageKey(), p.Record.InstalledAt),
		QuickInstallation:    quickInstallation(p),
		DeviceInstallationID: modapi.DeviceInstallationID(deviceRelayInstallationID(deviceRelayManagerID(managerID), p.Record.StorageKey(), generation)),
	}
}

// moduleCallAllowed gates the formal write surfaces of a configured ownership-protected module. Extensions without a
// policy keep their ordinary behavior. In LEGACY the host policy decides whether local development packages remain
// ordinary; FROZEN and unknown states deny every runtime. CLAIMED admits only the exact enabled active target and, for
// guest callbacks, the process that owns the invocation.
func (h *Manager) moduleCallAllowed(ctx context.Context, p *extension.Extension, guestRun bool) bool {
	if h == nil {
		return false
	}
	if p == nil {
		return true
	}
	policy := h.claimedModuleFor(p.Record.ID)
	if policy == nil {
		return true
	}
	if !h.modules().On(string(policy.Contract().ID)) {
		return false
	}
	authority, err := policy.ModuleOwnershipSnapshot(ctx)
	if err != nil {
		return false
	}
	contract := policy.Contract()
	if authority.State == modapi.ModuleOwnershipLegacy {
		// A locally built development/test package has no market origin and may retain ordinary extension behavior.
		// Any market-origin package is a possible takeover target and stays isolated until an explicit claim,
		// including when the current market cannot be read; provenance failure must not fail open.
		return contract.AllowUnclaimedDevelopment && p.Record.Origin == "" && p.Record.MarketKey == ""
	}
	if authority.State != modapi.ModuleOwnershipClaimed {
		return false
	}
	status, err := h.moduleProviderStatus(ctx, policy)
	if err != nil || !status.Writes() || status.Provider == nil || status.Provider.StorageKey != p.Record.StorageKey() {
		return false
	}
	if !guestRun {
		return true
	}
	runtime := h.extensions.runtimeAt(p.Record.ID)
	return runtime != nil && runtime.proc != nil && runtime.proc.OwnsInvocation(ctx)
}
