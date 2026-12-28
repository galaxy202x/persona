package travel

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

const (
	MaxPackingSources   = 6
	MaxPackingEntries   = 600
	MaxPackingSelection = 12
)

var (
	ErrPackingScope    = errors.New("Choose a destination and up to six distinct reference trips from the same travel space.")
	ErrPackingLimit    = errors.New("Select fewer trips or items. A packing review supports 600 entries and up to twelve changes at once.")
	ErrPackingChoice   = errors.New("Choose distinct missing items or an explicit change to an existing destination item.")
	ErrPackingCapacity = errors.New("The space cannot hold all selected packing items.")
)

type PackingQuery struct {
	Sources    []string `json:"source_ids,omitempty"`
	PackedOnly bool     `json:"packed_only,omitempty"`
	MinTrips   int      `json:"min_trips,omitempty"`
}

type PackingCategory struct {
	Kind      string `json:"kind,omitempty"`
	Items     int    `json:"items"`
	Checked   int    `json:"packed"`
	Unchecked int    `json:"unpacked"`
}

type PackingProgress struct {
	Items          int               `json:"items"`
	Checked        int               `json:"packed"`
	Unchecked      int               `json:"unpacked"`
	DuplicateNames int               `json:"repeated_names"`
	Categories     []PackingCategory `json:"categories"`
}

type PackingSource struct {
	ID      string `json:"trip_id"`
	Title   string `json:"title"`
	Items   int    `json:"items"`
	Checked int    `json:"packed"`
}

type PackingItem struct {
	ID       string `json:"item_id"`
	Title    string `json:"title"`
	Kind     string `json:"kind,omitempty"`
	Checked  bool   `json:"packed"`
	SameName int    `json:"same_name_count"`
}

type PackingCandidate struct {
	ID          string   `json:"copy_id"`
	Title       string   `json:"title"`
	Kind        string   `json:"kind,omitempty"`
	Source      string   `json:"source_trip_id"`
	Trips       int      `json:"trips"`
	PackedTrips int      `json:"packed_trips"`
	References  []string `json:"seen_on"`
	Records     int      `json:"source_records"`
	Variants    int      `json:"name_variants"`
	Already     int      `json:"destination_matches"`
	CanCopy     bool     `json:"can_copy"`
}

type PackingReview struct {
	ID             string             `json:"trip_id"`
	Title          string             `json:"title"`
	Revision       string             `json:"revision"`
	Filter         PackingQuery       `json:"scope"`
	Current        PackingProgress    `json:"current"`
	References     []PackingSource    `json:"reference_trips,omitempty"`
	ReferenceItems int                `json:"reference_items"`
	MissingNames   int                `json:"missing_names"`
	PresentNames   int                `json:"present_names"`
	AmbiguousNames int                `json:"names_with_variants"`
	Variants       int                `json:"candidate_count"`
	Items          []PackingItem      `json:"items,omitempty"`
	Candidates     []PackingCandidate `json:"candidates,omitempty"`
}

func (q PackingQuery) prepare(id string) (PackingQuery, error) {
	if len(q.Sources) > MaxPackingSources || q.MinTrips < 0 || q.MinTrips > len(q.Sources) || len(q.Sources) == 0 && q.PackedOnly {
		return PackingQuery{}, ErrPackingScope
	}
	if len(q.Sources) > 0 && q.MinTrips == 0 {
		q.MinTrips = 1
	}
	q.Sources = slices.Clone(q.Sources)
	slices.Sort(q.Sources)
	for i, source := range q.Sources {
		if source == "" || source == id || i > 0 && source == q.Sources[i-1] {
			return PackingQuery{}, ErrPackingScope
		}
	}
	return q, nil
}

// A conservative lookup only prevents duplicate additions. Preserve
// original names and categories separately for every offered choice.
func packingName(title string) string {
	return strings.ToLower(strings.Join(strings.Fields(title), " "))
}

func safePackingLabel(s string) bool {
	return validActivityLabel(s, kernel.MaxTitle) && strings.IndexFunc(s, func(r rune) bool {
		return unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
	}) < 0
}

func progressFor(items []PackingItem) PackingProgress {
	categories := map[string]PackingCategory{}
	names := map[string]int{}
	out := PackingProgress{Items: len(items), Categories: []PackingCategory{}}
	for _, item := range items {
		key := packingName(item.Title)
		names[key]++
		if names[key] == 2 {
			out.DuplicateNames++
		}
		bucket := categories[item.Kind]
		bucket.Kind = item.Kind
		bucket.Items++
		if item.Checked {
			bucket.Checked++
			out.Checked++
		} else {
			bucket.Unchecked++
			out.Unchecked++
		}
		categories[item.Kind] = bucket
	}
	for _, bucket := range categories {
		out.Categories = append(out.Categories, bucket)
	}
	slices.SortFunc(out.Categories, func(a, b PackingCategory) int { return cmp.Compare(a.Kind, b.Kind) })
	return out
}

// Use exact variants to count appearances. A repeated line in one
// historic list can only supply one trip and one checked occurrence.
type packingVariant struct{ title, kind string }
type packingHistory struct {
	choice PackingCandidate
	seen   map[string]bool
}

func (g *packingHistory) add(trip string, entry *kernel.Entity) {
	if g.choice.ID == "" || entry.ID < g.choice.ID {
		g.choice.ID, g.choice.Source = entry.ID, trip
	}
	g.choice.Records++
	g.seen[trip] = g.seen[trip] || entry.Values["packed"] == true
}

func (g *packingHistory) candidate() PackingCandidate {
	out := g.choice
	for trip, packed := range g.seen {
		out.References = append(out.References, trip)
		if packed {
			out.PackedTrips++
		}
	}
	slices.Sort(out.References)
	out.Trips = len(out.References)
	return out
}

func rankPacking(a, b PackingCandidate) int {
	return cmp.Or(cmp.Compare(b.Trips, a.Trips), cmp.Compare(b.PackedTrips, a.PackedTrips), cmp.Compare(a.Title, b.Title),
		cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
}

// Fingerprint only the packing facts used here and each row's update
// stamp. In particular, do not serialize private notes or custom values.
func (t *Trip) packingVersion() string {
	type stamp struct {
		ID, Title, Kind string
		Checked         bool
		Updated         time.Time
	}
	rows := make([]stamp, 0, len(t.bags))
	for _, e := range t.bags {
		rows = append(rows, stamp{e.ID, e.Title, text(e, "kind"), e.Values["packed"] == true, e.Updated})
	}
	slices.SortFunc(rows, func(a, b stamp) int { return cmp.Compare(a.ID, b.ID) })
	return digest(t.record.ID, t.record.Title, rows)
}

// Packing works on the original travel template, including trips with
// no timed itinerary. Only the selected records and packing definition
// contribute to its revision. Separate plans and money remain private.
func (t *Trip) Packing(query PackingQuery) (PackingReview, error) {
	var none PackingReview
	dst, err := Open(t.space, t.record.ID)
	if err != nil {
		return none, err
	}
	q, err := query.prepare(dst.record.ID)
	if err != nil {
		return none, err
	}
	if len(dst.bags) > MaxPackingEntries {
		return none, ErrPackingLimit
	}
	report := PackingReview{ID: dst.record.ID, Title: dst.record.Title, Filter: q}
	if !safePackingLabel(report.Title) {
		return none, ErrPackingScope
	}
	present := map[string]int{}
	for _, e := range dst.bags {
		name := packingName(e.Title)
		kind := text(e, "kind")
		if name == "" || !safePackingLabel(e.Title) || !safePackingLabel(kind) {
			return none, ErrPackingScope
		}
		present[name]++
		report.Items = append(report.Items, PackingItem{ID: e.ID, Title: e.Title, Kind: kind, Checked: e.Values["packed"] == true})
	}
	for i, row := range report.Items {
		report.Items[i].SameName = present[packingName(row.Title)]
	}
	slices.SortFunc(report.Items, func(a, b PackingItem) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Title, b.Title), cmp.Compare(a.ID, b.ID))
	})
	report.Current = progressFor(report.Items)
	// Include the whole reviewed list even when a filter hides individual
	// items. A later check mark can change their eligibility.
	pins := []string{digest(dst.space.ID, dst.types["pack"]), dst.packingVersion()}
	history := map[packingVariant]*packingHistory{}
	for _, id := range q.Sources {
		ref, err := Open(t.space, id)
		if err != nil || !safePackingLabel(ref.record.Title) {
			return none, ErrPackingScope
		}
		report.ReferenceItems += len(ref.bags)
		if report.ReferenceItems+len(dst.bags) > MaxPackingEntries {
			return none, ErrPackingLimit
		}
		pins = append(pins, ref.packingVersion())
		source := PackingSource{ID: id, Title: ref.record.Title, Items: len(ref.bags)}
		for _, e := range ref.bags {
			if e.Values["packed"] == true {
				source.Checked++
			} else if q.PackedOnly {
				continue
			}
			kind := text(e, "kind")
			if packingName(e.Title) == "" || !safePackingLabel(e.Title) || !safePackingLabel(kind) {
				return none, ErrPackingScope
			}
			variant := packingVariant{e.Title, kind}
			group := history[variant]
			if group == nil {
				group = &packingHistory{choice: PackingCandidate{Title: e.Title, Kind: kind}, seen: map[string]bool{}}
				history[variant] = group
			}
			group.add(id, e)
		}
		report.References = append(report.References, source)
	}
	variants := map[string]int{}
	for _, group := range history {
		candidate := group.candidate()
		if candidate.Trips < q.MinTrips {
			continue
		}
		name := packingName(candidate.Title)
		variants[name]++
		candidate.Already = present[name]
		candidate.CanCopy = candidate.Already == 0
		report.Candidates = append(report.Candidates, candidate)
	}
	for name, n := range variants {
		if present[name] > 0 {
			report.PresentNames++
		} else {
			report.MissingNames++
		}
		if n > 1 {
			report.AmbiguousNames++
		}
	}
	for i, row := range report.Candidates {
		report.Candidates[i].Variants = variants[packingName(row.Title)]
	}
	slices.SortFunc(report.Candidates, rankPacking)
	report.Variants = len(report.Candidates)
	if slices.Contains(pins, "") {
		return none, ErrStale
	}
	report.Revision = digest("trip-packing-v1", q, pins)
	if report.Revision == "" {
		return none, ErrStale
	}
	return report, nil
}
