package uiplacements

import (
	"math"
	"slices"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
)

// Template is a complete arrangement for one host: its released behavior plus the leaves one built-in sheet sets.
// The zero Template is unset.
type Template struct {
	host            Host
	releasedCatalog ReleasedCatalog
	sheet           Sheet
	key             Key
}

// NewTemplate pairs a host's released behavior with a sheet at that host's own scopes. The entry kept belongs to
// another setting, so a template never covers it.
func NewTemplate(host Host, released ReleasedCatalog, sheet Sheet, kept Key) Template {
	if host == (Host{}) {
		defect.Raise("uiplacements.NewTemplate", "the zero Host")
	}
	kept.known()
	return Template{host: host, releasedCatalog: released, sheet: sheet, key: kept}
}

// unlimited is an explicit limit that never moves an entry. It covers a shared limit where the host releases none.
func unlimited() Limit { return Limit{limit: math.MaxInt32} }

// Dress replaces a host's own choices with the ones that make it show the template, and keeps every shared scope
// and every other host as they are. A shared choice that would show through is covered at the host's scope: the
// entry is bound to no host, which leaves its released place and per-mount behavior, and its released presentation
// waits in the override for the moment somebody accepts the entry again. An entry whose recommended visibility differs
// from the released one is covered too, because accepting it would otherwise show the recommendation instead of what
// the person was looking at. The revision stays the same.
func Dress(layout Layout, recommendation Recommendation, t Template) Layout {
	layout.known()
	recommendation.known()
	own := layout
	layout.baseline = t.withoutHost(layout.baseline)
	layout.overrides = t.withoutHost(layout.overrides)
	seen := make(map[Location]bool)
	for _, region := range t.releasedCatalog.releasedCatalog {
		where := region.releasedTarget.location
		if seen[where] || !t.host.matchesScope(where.scope) {
			continue
		}
		seen[where] = true
		baseline, overrides := t.dressRegion(region, layout, recommendation)
		for _, entry := range own.baseline.at(where).entries {
			if entry.key == t.key {
				baseline = withEntry(baseline, entry)
			}
		}
		for _, entry := range own.overrides.at(where).entries {
			if entry.key == t.key {
				overrides = withEntry(overrides, entry)
			}
		}
		if len(baseline.entries) != 0 {
			layout.baseline = withBucket(layout.baseline, baseline)
		}
		if len(overrides.entries)+len(overrides.order) != 0 || overrides.style != (Style{}) {
			layout.overrides = withBucket(layout.overrides, overrides)
		}
	}
	return layout
}

func (t Template) withoutHost(sheet Sheet) Sheet {
	return Sheet{sheet: slices.DeleteFunc(slices.Clone(sheet.sheet), func(bucket Bucket) bool {
		return t.host.matchesScope(bucket.location.scope)
	})}
}

func (t Template) dressRegion(region ReleasedRegion, shared Layout, recommendation Recommendation) (baseline, overrides Bucket) {
	where := region.releasedTarget.location
	below, offered, chosen := shared.effective(where), combine(where, recommendation.baseline.layers(where)), t.sheet.at(where)
	baseline, overrides = Bucket{location: where}, Bucket{location: where}
	host := ParseLabel(t.host.host)
	order := make([]Key, 0, len(region.entries))
	for _, released := range region.entries {
		order = append(order, released.key)
		recommended := offered.entry(released.key)
		binding := recommended.binding
		covers := slices.ContainsFunc(below.entries, func(entry Entry) bool { return entry.key == released.key }) ||
			region.releasedTarget.mount.IsNone() && recommended.presentation.visibility != released.presentation.visibility
		leaves := chosen.entry(released.key).presentation
		if released.key == t.key || !slices.Contains(bindingOf(binding).hosts, host) || !covers && leaves == (EntryPresentation{}) {
			continue
		}
		if leaves == (EntryPresentation{}) {
			binding = opt.Some(NewBinding(bindingOf(binding).group, nil))
		}
		baseline.entries = append(baseline.entries, NewEntry(released.key, binding, EntryPresentation{}))
		// One accepted value applies to every mount, so an entry whose released value depends on the mount has none.
		if region.releasedTarget.mount.IsNone() || leaves != (EntryPresentation{}) {
			overrides.entries = append(overrides.entries, NewEntry(released.key, opt.None[Binding](), released.presentation.overlay(leaves)))
		}
	}
	if len(below.entries) != 0 {
		overrides.order = order
	}
	overrides.style = chosen.style
	if overrides.style.limit.IsNone() && !below.style.limit.IsNone() {
		overrides.style.limit = opt.Some(opt.Fold(region.style.limit, func(limit Limit) Limit { return limit }, unlimited))
	}
	if overrides.style.variant.IsNone() && !below.style.variant.IsNone() {
		overrides.style.variant = region.style.variant
	}
	if overrides.style.indent == (Indent{}) && below.style.indent != (Indent{}) {
		overrides.style.indent = region.style.indent
	}
	return baseline, overrides
}

// Matches reports whether two resolved views of one host show the same arrangement. Where a value came from does not
// count, and neither does the entry except, which another setting owns.
func (v ResolvedView) Matches(other ResolvedView, except Key) bool {
	return slices.EqualFunc(v.resolvedView, other.resolvedView, func(left, right ResolvedBucket) bool {
		return left.releasedTarget == right.releasedTarget && left.style == right.style &&
			slices.EqualFunc(left.entries, right.entries, func(a, b ResolvedEntry) bool {
				return a.key == b.key && (a.key == except || a.presentation == b.presentation)
			})
	})
}
