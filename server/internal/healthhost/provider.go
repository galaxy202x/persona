package healthhost

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

// ProviderIdentity keeps the four Health identities separate. See modapi.InstallationIdentity for the ownership of
// each value; the stable data refs never carry the installation generation or a manager path.
type ProviderIdentity = modapi.InstallationIdentity

// Provider is one exact, claimed local Health installation; its storage metadata never reaches a device.
type Provider = modapi.InstallationProvider

// ProviderStatus is the authority and current selection snapshot. Matched covers provenance, stable space,
// generation, grants and required contributions; Enabled covers the owner's switches; Active is process readiness.
type ProviderStatus = modapi.InstallationProviderStatus

// ProviderSource is the Manager's generic module-installation status seam.
type ProviderSource = modapi.InstallationProviderSource

// Projection is the Manager's single Health visibility and old-module admission decision.
type Projection = modapi.ModuleProjection

// ProjectProvider applies the compatibility rules without inferring ownership from a process being alive. LEGACY
// preserves the old module exactly; FROZEN and an unknown authority stop both writers; CLAIMED never restores the
// legacy module. A claimed but restarting provider keeps its feature visibility while Writes is false.
func ProjectProvider(status ProviderStatus, legacy bool) Projection {
	out := Projection{Authority: status.Authority, Epoch: status.Epoch}
	switch status.Authority {
	case AuthorityLegacy:
		out.Feature, out.Legacy, out.Writes = legacy, legacy, legacy
	case AuthorityClaimed:
		out.Feature = status.Matched && status.Enabled
		out.Writes = out.Feature && status.Active
	}
	return out
}

// ProjectModuleFeatures replaces any compiled module.health flag with the authority-derived one. Other module flags
// are untouched, which keeps LEGACY and unrelated consumers such as Captures unchanged.
func ProjectModuleFeatures(features []string, projection Projection) []string {
	features = slices.DeleteFunc(features, func(feature string) bool { return feature == "module."+ModuleID })
	if projection.Feature {
		features = append(features, "module."+ModuleID)
	}
	return features
}

// LegacyToolAvailable denies only the compiled Health tools while ownership is not LEGACY.
func LegacyToolAvailable(name string, legacy bool) bool {
	return name != Tool && name != StrengthTool || legacy
}

// Projector caches the authority read only briefly so per-request Health gates do not query PostgreSQL each time.
// A failed read becomes an unknown authority and therefore denies writes until the next successful read.
type Projector struct {
	mu      sync.Mutex
	fetched time.Time
	status  ProviderStatus
}

const healthProjectionTTL = time.Second

// Claimed reports whether the official provider owns Health writes.
func Claimed(p Projection) bool { return p.Authority == AuthorityClaimed }

// WorkoutsBlocked fails closed while authority is frozen or unknown; LEGACY and CLAIMED use their own durable paths.
func WorkoutsBlocked(p Projection) bool {
	return p.Authority != AuthorityLegacy && p.Authority != AuthorityClaimed
}

// Project returns the current projection. Installations without an authority store or provider source are older
// test/embedder setups and retain the legacy behavior; a present authority store that errors fails closed without
// caching the failed read across unrelated healthy callers.
func (p *Projector) Project(ctx context.Context, legacy bool, source ProviderSource, authority Authority, force bool) Projection {
	if source == nil && authority == nil {
		return ProjectProvider(ProviderStatus{Authority: AuthorityLegacy}, legacy)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if force || p.fetched.IsZero() || time.Since(p.fetched) >= healthProjectionTTL {
		status, err := readProviderStatus(ctx, source, authority)
		if err != nil {
			p.status = ProviderStatus{}
			p.fetched = time.Time{}
			return ProjectProvider(ProviderStatus{}, legacy)
		}
		p.status = status
		p.fetched = time.Now()
	}
	return ProjectProvider(p.status, legacy)
}

// Invalidate forces the next projection to reread authority and installation state.
func (p *Projector) Invalidate() {
	p.mu.Lock()
	p.fetched = time.Time{}
	p.mu.Unlock()
}

func readProviderStatus(ctx context.Context, source ProviderSource, authority Authority) (ProviderStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	call, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := call.Err(); err != nil {
		return ProviderStatus{}, err
	}
	if source != nil {
		status, err := source.ModuleProviderStatus(call)
		if err != nil {
			return ProviderStatus{}, err
		}
		return status, nil
	}
	state, epoch, err := authority.HealthAuthorityState(call)
	if err != nil {
		return ProviderStatus{}, err
	}
	return ProviderStatus{Authority: state, Epoch: epoch}, nil
}
