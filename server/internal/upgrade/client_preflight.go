package upgrade

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ClientAppsSetting is the Hub setting that holds the last client_hello inventory (hub.client_apps). It is the same
// key the running Hub writes; the source-deploy read-only check reads it without loading the Hub.
const ClientAppsSetting = "hub.client_apps"

// ClientAppsMaxAge is how long a stored client report stays relevant. It mirrors the Hub's 180-day pruning
// (hub.clientAppsMaxAge); the read-only check applies the same cutoff in memory and never rewrites the setting.
const ClientAppsMaxAge = 180 * 24 * time.Hour

// ClientStore is the read surface ClientPreflight needs from the open Hub database handle. *db.DB satisfies it.
type ClientStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	DeviceTokens(ctx context.Context) ([]db.DeviceToken, error)
}

// UnobservedSurface names a compatibility surface the native-device inventory cannot see. The report must name these
// explicitly: an absent observation is unknown, never proof that the surface is compatible. It carries no exported
// fields so the application package adds no exported-field record; Code reads the stable surface identifier.
type UnobservedSurface struct{ code string }

// Code returns the stable surface identifier used to select its localized wording.
func (s UnobservedSurface) Code() string { return s.code }

// ImpactCoverage is the explicit coverage accounting behind a forced-upgrade impact report. It keeps the known
// affected devices, the behind-but-recoverable / already-incompatible split, the unobserved scope and the
// last-manageable-entry lockout verdict in one read-only value shared by the source-deploy and online preflight paths.
// Only ClientAssessor builds it.
type ImpactCoverage struct {
	knownAffected        int
	recoverable          int
	serverMismatch       int
	newlyAffected        int
	alreadyIncompatible  int
	manageableObserved   int
	manageableRejected   int
	unobservedManageable int
	lastEntryLockout     bool
	surfaces             []UnobservedSurface
}

// KnownAffected is the number of observed clients the candidate floor rejects.
func (c ImpactCoverage) KnownAffected() int { return c.knownAffected }

// Recoverable is the subset an app update can bring back into compatibility.
func (c ImpactCoverage) Recoverable() int { return c.recoverable }

// ServerMismatch is the subset whose client requires a newer Hub protocol than this candidate provides.
func (c ImpactCoverage) ServerMismatch() int { return c.serverMismatch }

// NewlyAffected is the subset the candidate floor rejects that the baseline/current floor accepted.
func (c ImpactCoverage) NewlyAffected() int { return c.newlyAffected }

// AlreadyIncompatible is the subset the baseline/current floor already rejected.
func (c ImpactCoverage) AlreadyIncompatible() int { return c.alreadyIncompatible }

// ManageableObserved is the number of valid registered credentials with a fresh, evaluable report.
func (c ImpactCoverage) ManageableObserved() int { return c.manageableObserved }

// ManageableRejected is how many of those the candidate rejects.
func (c ImpactCoverage) ManageableRejected() int { return c.manageableRejected }

// UnobservedManageable is the number of valid registered credentials without a fresh report.
func (c ImpactCoverage) UnobservedManageable() int { return c.unobservedManageable }

// LastEntryLockout reports whether every observed manageable entry is rejected.
func (c ImpactCoverage) LastEntryLockout() bool { return c.lastEntryLockout }

// Surfaces are the inventory's blind spots (history window, Web, CLI, HTTP, extensions, ...).
func (c ImpactCoverage) Surfaces() []UnobservedSurface { return c.surfaces }

// ClientPreflight is the incompatible-client inventory for a source-deploy upgrade check.
type ClientPreflight struct {
	findings []ClientVerdict
	coverage ImpactCoverage
}

// Blocking reports whether at least one client must be updated before the candidate can start.
func (p *ClientPreflight) Blocking() bool { return p != nil && len(p.findings) > 0 }

// Coverage returns the explicit impact coverage accounting for the report.
func (p *ClientPreflight) Coverage() ImpactCoverage {
	if p == nil {
		return ImpactCoverage{}
	}
	return p.coverage
}

// LastEntryLockout reports whether every observed manageable device is rejected by the candidate floor.
func (p *ClientPreflight) LastEntryLockout() bool { return p != nil && p.coverage.lastEntryLockout }

// DefaultUnobservedSurfaces lists the compatibility surfaces the persisted native inventory does not observe. It is
// the single wording/scope source for both the terminal and online impact reports.
func DefaultUnobservedSurfaces() []UnobservedSurface {
	return []UnobservedSurface{
		{code: "history"},
		{code: "native_only"},
		{code: "web"},
		{code: "cli"},
		{code: "http"},
		{code: "extensions"},
	}
}

// CollectClientPreflight reads the persisted client inventory and registered device names from the open Hub database,
// applies the same expiry/revocation/registration filter as the online preflight, and evaluates every client against
// policy. A missing client inventory (fresh install or the setting never written) yields an empty result. A missing
// settings/device table (an unprovisioned database) is likewise empty; a corrupt inventory is returned as an error so
// the caller fails closed instead of silently allowing a start.
func CollectClientPreflight(ctx context.Context, store ClientStore, policy HubPolicy, hubProtocol int, now time.Time) (*ClientPreflight, error) {
	if now.IsZero() {
		now = time.Now()
	}
	tokens, err := store.DeviceTokens(ctx)
	if err != nil {
		if missingTable(err) {
			return &ClientPreflight{}, nil
		}
		return nil, err
	}
	var apps map[string]assistantwire.ClientApp
	if _, err := store.Setting(ctx, ClientAppsSetting, &apps); err != nil {
		if missingTable(err) {
			return &ClientPreflight{}, nil
		}
		return nil, err
	}
	// The program this binary would replace is not running here, so there is no baseline: every refusal counts.
	assessor := NewClientAssessor(policy, hubProtocol, RegisteredDevices(tokens, now))
	for id, app := range apps {
		if now.Sub(app.SeenAt) <= ClientAppsMaxAge {
			assessor.Assess(id, app, false)
		}
	}
	findings := assessor.Affected()
	// Recent activity first, then a stable name, so the operator sees the devices that matter most.
	sort.SliceStable(findings, func(i, j int) bool {
		if !findings[i].app.SeenAt.Equal(findings[j].app.SeenAt) {
			return findings[i].app.SeenAt.After(findings[j].app.SeenAt)
		}
		return findings[i].name < findings[j].name
	})
	return &ClientPreflight{findings: findings, coverage: assessor.Coverage()}, nil
}

// missingTable reports an undefined-table error (42P01): a database that has not provisioned the Hub schema yet.
func missingTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}

// Render prints the human-readable device summary and the explicit override guidance. It returns "" for an empty
// inventory. The caller prints it after the verdict line; every label is localized for the terminal language.
func (p *ClientPreflight) Render(lang i18n.Lang) string {
	if !p.Blocking() {
		return ""
	}
	var b strings.Builder
	// i18n.T resolves client_compat_title_one/_other from the numeric count.
	b.WriteString(i18n.T(lang, "upgrade-recovery.client_compat_title", i18n.Args{"count": len(p.findings)}))
	b.WriteByte('\n')
	for _, f := range p.findings {
		b.WriteString("  - ")
		b.WriteString(renderFinding(lang, f))
		b.WriteByte('\n')
	}
	if c := p.coverage; c.knownAffected > 0 {
		if c.recoverable > 0 {
			b.WriteString(i18n.T(lang, "upgrade-recovery.client_coverage_recoverable", i18n.Args{"count": c.recoverable}))
			b.WriteByte('\n')
		}
		if c.serverMismatch > 0 {
			b.WriteString(i18n.T(lang, "upgrade-recovery.client_coverage_server_mismatch", i18n.Args{"count": c.serverMismatch}))
			b.WriteByte('\n')
		}
		if c.unobservedManageable > 0 {
			b.WriteString(i18n.T(lang, "upgrade-recovery.client_coverage_unobserved_devices",
				i18n.Args{"count": c.unobservedManageable}))
			b.WriteByte('\n')
		}
	}
	if surfaces := p.coverage.surfaces; len(surfaces) > 0 {
		b.WriteString(i18n.T(lang, "upgrade-recovery.client_coverage_unobserved_title"))
		b.WriteByte('\n')
		for _, surface := range surfaces {
			b.WriteString("  • ")
			b.WriteString(i18n.T(lang, "upgrade-recovery.client_coverage_surface_"+surface.code,
				i18n.Args{"days": int(ClientAppsMaxAge / (24 * time.Hour))}))
			b.WriteByte('\n')
		}
	}
	if p.coverage.lastEntryLockout {
		b.WriteString(i18n.T(lang, "upgrade-recovery.client_coverage_lockout_title"))
		b.WriteByte('\n')
		b.WriteString(i18n.T(lang, "upgrade-recovery.client_coverage_lockout_body"))
		b.WriteByte('\n')
		for _, key := range []string{"web", "local", "restore"} {
			b.WriteString("  • ")
			b.WriteString(i18n.T(lang, "upgrade-recovery.client_coverage_lockout_"+key))
			b.WriteByte('\n')
		}
	}
	b.WriteString(i18n.T(lang, "upgrade-recovery.client_compat_next_step"))
	b.WriteByte('\n')
	return b.String()
}

func renderFinding(lang i18n.Lang, f ClientVerdict) string {
	// Device names and app-reported platform/version/build are untrusted terminal text: escape control sequences
	// (ESC, CR/LF, tabs) before they reach the operator's terminal. Inert keeps CJK/emoji and readable layout.
	name := clitext.Inert(strings.TrimSpace(f.name))
	if name == "" {
		name = i18n.T(lang, "upgrade-recovery.client_compat_unnamed")
	}
	seen := i18n.T(lang, "upgrade-recovery.client_compat_never")
	if !f.app.SeenAt.IsZero() {
		seen = f.app.SeenAt.UTC().Format("2006-01-02 15:04 MST")
	}
	build := clitext.Inert(strings.TrimSpace(f.app.Build))
	if build == "" {
		build = "-"
	}
	reason := i18n.T(lang, "upgrade-recovery.client_compat_reason_app")
	if f.reason == HubTooOld() {
		reason = i18n.T(lang, "upgrade-recovery.client_compat_reason_hub")
	}
	fields := []string{
		i18n.T(lang, "upgrade-recovery.client_compat_field_name") + ": " + name,
		i18n.T(lang, "upgrade-recovery.client_compat_field_platform") + ": " + inertOrDash(f.app.Platform),
		i18n.T(lang, "upgrade-recovery.client_compat_field_version") + ": " + inertOrDash(f.app.Version),
		i18n.T(lang, "upgrade-recovery.client_compat_field_build") + ": " + build,
		i18n.T(lang, "upgrade-recovery.client_compat_field_protocol") + ": " + strconv.Itoa(f.app.ClientProtocol),
		i18n.T(lang, "upgrade-recovery.client_compat_field_seen") + ": " + seen,
		i18n.T(lang, "upgrade-recovery.client_compat_field_reason") + ": " + reason,
	}
	return strings.Join(fields, "; ")
}

func inertOrDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "-"
	}
	return clitext.Inert(v)
}
