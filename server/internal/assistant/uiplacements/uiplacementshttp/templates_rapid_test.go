package uiplacementshttp

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementscatalog"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

// These tests drive the production catalog through random histories and check the promises the Web templates make:
// switching never loses the custom arrangement, the first edit starts from what was on screen, its undo restores the
// whole row, and nothing outside the two Web scopes ever changes.

var templateOwner = w.UIPlacementOwnerRef{Kind: w.UIPlacementOwnerKindHubPublic, HubScope: "example-hub", ManagerID: "carrier"}

var templateTestView = sync.OnceValue(presentationPlacementView)

// layoutModel is one stored row and the few things a client does to it.
type layoutModel struct {
	t    rapid.TB
	view placementView
	raw  json.RawMessage
	next int
	host w.UIPlacementHost // the native client this run watches
}

func newLayoutModel(t rapid.TB) *layoutModel {
	t.Helper()
	row, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, templateOwner, "r0", UpgradeBaseline())
	if err != nil {
		t.Fatal(err)
	}
	return &layoutModel{t: t, view: templateTestView(), raw: row.Stored}
}

func (m *layoutModel) state(host w.UIPlacementHost) w.UIPlacementState {
	m.t.Helper()
	state, err := uiplacementsadapt.ReadResolved(m.view.record(m.raw), m.view.recommendation, host, uiplacementscatalog.DefaultReleasedSource())
	if err != nil {
		m.t.Fatalf("read %s: %v", host, err)
	}
	return state
}

func (m *layoutModel) templates() w.UIPlacementTemplateState {
	m.t.Helper()
	state, err := uiplacementsadapt.ReadTemplates(m.view.record(m.raw), m.view.recommendation, false)
	if err != nil {
		m.t.Fatalf("read templates: %v", err)
	}
	return *state
}

func (m *layoutModel) revision() w.UIPlacementRevision {
	var row struct {
		Revision w.UIPlacementRevision `json:"revision"`
	}
	if err := json.Unmarshal(m.raw, &row); err != nil {
		m.t.Fatal(err)
	}
	return row.Revision
}

func (m *layoutModel) member(name string) json.RawMessage {
	var row map[string]json.RawMessage
	if err := json.Unmarshal(m.raw, &row); err != nil {
		m.t.Fatal(err)
	}
	return row[name]
}

// send commits a batch in the given view and returns the rejection, if any.
func (m *layoutModel) send(view placementView, ops ...w.UIPlacementOp) (uiplacementsadapt.Record, *w.UIPlacementRejection) {
	m.t.Helper()
	m.next++
	record, err := uiplacementsadapt.Patch(view.record(m.raw), view.recommendation,
		w.UIPlacementPatch{Owner: templateOwner, Revision: m.revision(), Operations: ops}, w.UIPlacementRevision(fmt.Sprintf("r%d", m.next)))
	if err != nil {
		m.t.Fatalf("patch %+v: %v", ops, err)
	}
	if record.Rejection == nil {
		m.raw = record.Stored
	}
	return record, record.Rejection
}

func (m *layoutModel) mustSend(ops ...w.UIPlacementOp) uiplacementsadapt.Record {
	m.t.Helper()
	record, rejection := m.send(m.view, ops...)
	if rejection != nil {
		m.t.Fatalf("%+v rejected: %+v", ops, rejection)
	}
	return record
}

func (m *layoutModel) switchTo(template w.UIPlacementTemplate) *w.UIPlacementRejection {
	m.t.Helper()
	_, rejection := m.send(m.view, w.UIPlacementOp{Op: w.UIPlacementOpSwitchTemplate, Revision: m.revision(), Template: template})
	return rejection
}

// shownLeaf is one visible value of an arrangement. The place counts entries before it in the same bucket.
type shownLeaf struct {
	Visibility w.UIPlacementVisibility
	Slot       w.UIPlacementSlotID
	Variant    w.UIPlacementEntryVariantID
}

// arrangement flattens a resolved answer to what a client draws, without the source and without the fold entry that
// belongs to the background activity setting.
func arrangement(buckets []w.UIPlacementResolvedBucket) map[string]any {
	out := map[string]any{}
	for _, bucket := range buckets {
		at := bucket.Scope.String() + " " + bucket.RegionID.String() + " " + bucket.Mount.String()
		out[at+" limit"] = "none"
		if bucket.Limit != nil {
			out[at+" limit"] = *bucket.Limit
		}
		out[at+" variant"] = bucket.Variant
		if bucket.Indent != nil {
			out[at+" indent"] = fmt.Sprint(*bucket.Indent.HeadingUnits, *bucket.Indent.RowUnits, bucket.Indent.Anchor)
		}
		order := make([]string, 0, len(bucket.Entries))
		for _, entry := range bucket.Entries {
			order = append(order, entry.ID.String())
			if entry.ID != messageBackgroundActivity {
				out[at+" "+entry.ID.String()] = shownLeaf{entry.Visibility, entry.Slot, entry.Variant}
			}
		}
		out[at+" order"] = strings.Join(order, " ")
	}
	return out
}

func difference(got, want map[string]any) string {
	var lines []string
	for key, value := range want {
		if !reflect.DeepEqual(got[key], value) {
			lines = append(lines, fmt.Sprintf("%s = %v, want %v", key, got[key], value))
		}
	}
	for key, value := range got {
		if _, ok := want[key]; !ok {
			lines = append(lines, fmt.Sprintf("%s = %v is new", key, value))
		}
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// templateArrangement works out what a template shows straight from the catalog, without the code under test.
func templateArrangement(template w.UIPlacementTemplate) map[string]any {
	buckets := uiplacementscatalog.ReleasedForHost(w.UIPlacementHostWeb)
	for _, sheet := range uiplacementscatalog.DefaultReleasedSource().WebTemplate(template) {
		for i := range buckets {
			bucket := &buckets[i]
			if bucket.Scope != sheet.Scope || bucket.RegionID != sheet.RegionID {
				continue
			}
			if sheet.Limit != nil {
				bucket.Limit = sheet.Limit
			}
			if sheet.Variant != "" {
				bucket.Variant = sheet.Variant
			}
			for _, leaf := range sheet.Entries {
				for j := range bucket.Entries {
					if entry := &bucket.Entries[j]; entry.ID == leaf.ID {
						if leaf.Visibility != "" {
							entry.Visibility = leaf.Visibility
						}
						if leaf.Variant != "" {
							entry.Variant = leaf.Variant
						}
					}
				}
			}
		}
	}
	return arrangement(buckets)
}

var nativeHosts = []w.UIPlacementHost{w.UIPlacementHostIos, w.UIPlacementHostMacos, w.UIPlacementHostAndroid, w.UIPlacementHostHarmony}

// native is everything one native client is told: its resolved layout and every bucket outside the Web scopes.
func (m *layoutModel) native() map[string]any {
	state := m.state(m.host)
	out := map[string]any{"resolved": state.Resolved}
	for _, sheet := range [][]w.UIPlacementBucket{state.Effective, state.Layout.Baseline, state.Layout.Overrides} {
		for _, bucket := range sheet {
			if !strings.HasPrefix(bucket.Scope.String(), "web:") {
				out[fmt.Sprint(len(out), bucket.Scope, bucket.RegionID)] = bucket
			}
		}
	}
	return out
}

// offered lists every entry the public recommendation offers at scope, by region.
func offeredAt(rec w.UIPlacementRecommendation, scope w.UIPlacementScope) []w.UIPlacementTarget {
	host, _, specific := strings.Cut(scope.String(), ":")
	seen := map[w.UIPlacementTarget]bool{}
	var out []w.UIPlacementTarget
	for _, bucket := range rec.Baseline {
		if bucket.Scope != "global" {
			continue
		}
		for _, entry := range bucket.Entries {
			target := w.UIPlacementTarget{Scope: scope, RegionID: bucket.RegionID, ID: entry.ID}
			if entry.Binding == nil || specific && !slices.Contains(entry.Binding.Hosts, host) || entry.ID == messageBackgroundActivity || seen[target] {
				continue
			}
			seen[target] = true
			out = append(out, target)
		}
	}
	return out
}

func adoptOp(m *layoutModel, target w.UIPlacementTarget, leaves ...w.UIPlacementLeaf) w.UIPlacementOp {
	op := w.UIPlacementOp{Op: w.UIPlacementOpAdoptRecommendation, Revision: m.revision(), RecommendationDigest: m.view.recommendation.Digest}
	for _, leaf := range leaves {
		op.Confirmed = append(op.Confirmed, w.UIPlacementConfirmation{Target: target, Leaf: leaf})
	}
	return op
}

func choiceOf(rec w.UIPlacementRecommendation, target w.UIPlacementTarget) (choice w.UIPlacementEntryChoices) {
	for _, item := range rec.EntryChoices {
		if item.Scope == target.Scope && item.RegionID == target.RegionID && item.ID == target.ID {
			return item
		}
	}
	return choice
}

// live tells whether a Web client treats the entry as already accepted: the effective answer binds it to this host.
func (m *layoutModel) live(target w.UIPlacementTarget) bool {
	host, _, _ := strings.Cut(target.Scope.String(), ":")
	for _, bucket := range m.state(w.UIPlacementHostWeb).Effective {
		if bucket.Scope != target.Scope || bucket.RegionID != target.RegionID {
			continue
		}
		for _, entry := range bucket.Entries {
			if entry.ID == target.ID {
				return entry.Visibility != "" && entry.Binding != nil && slices.Contains(entry.Binding.Hosts, host)
			}
		}
	}
	return false
}

// setAsWebClient sends one edit the way the released Web client does: accept the entry first when the answer does not
// show it as accepted, then write the one leaf.
func (m *layoutModel) setAsWebClient(op w.UIPlacementOp) uiplacementsadapt.Record {
	m.t.Helper()
	if m.live(*op.Target) {
		return m.mustSend(op)
	}
	return m.mustSend(adoptOp(m, *op.Target, w.UIPlacementLeafBinding), op)
}

// history writes random choices in every layer a person or an older client can have written.
func (m *layoutModel) history(rt *rapid.T, label string, scopes []w.UIPlacementScope) {
	steps := rapid.IntRange(0, 8).Draw(rt, label+" steps")
	for i := range steps {
		scope := rapid.SampledFrom(scopes).Draw(rt, fmt.Sprintf("%s scope %d", label, i))
		targets := offeredAt(m.view.recommendation, scope)
		target := rapid.SampledFrom(targets).Draw(rt, fmt.Sprintf("%s target %d", label, i))
		leaves := []w.UIPlacementLeaf{w.UIPlacementLeafBinding}
		choice := choiceOf(m.view.recommendation, target)
		if choice.Slots != nil {
			leaves = append(leaves, w.UIPlacementLeafSlot)
		}
		if len(choice.Variants) != 0 {
			leaves = append(leaves, w.UIPlacementLeafEntryVariant)
		}
		visibility := rapid.SampledFrom(w.UIPlacementVisibilities).Draw(rt, fmt.Sprintf("%s visibility %d", label, i))
		regionOnly := target
		regionOnly.ID = ""
		// A rejected step changes nothing, which is as good a history as any.
		switch rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("%s kind %d", label, i)) {
		case 0:
			m.send(m.view, adoptOp(m, target, leaves...))
		case 1, 2:
			m.send(m.view, adoptOp(m, target, w.UIPlacementLeafBinding), w.UIPlacementOp{Op: w.UIPlacementOpSetVisibility, Target: &target, Visibility: visibility})
		case 3:
			limit := rapid.IntRange(0, 6).Draw(rt, fmt.Sprintf("%s limit %d", label, i))
			m.send(m.view, w.UIPlacementOp{Op: w.UIPlacementOpSetLimit, Target: &regionOnly, Limit: &limit})
		case 4:
			siblings := slices.DeleteFunc(slices.Clone(targets), func(t w.UIPlacementTarget) bool {
				return t.RegionID != target.RegionID || t.ID == target.ID
			})
			if len(siblings) == 0 {
				continue
			}
			before := rapid.SampledFrom(siblings).Draw(rt, fmt.Sprintf("%s before %d", label, i))
			m.send(m.view, adoptOp(m, target, w.UIPlacementLeafBinding), adoptOp(m, before, w.UIPlacementLeafBinding),
				w.UIPlacementOp{Op: w.UIPlacementOpMoveBefore, Target: &target, BeforeID: before.ID})
		case 5:
			if len(choice.Slots) != 0 {
				slot := rapid.SampledFrom(choice.Slots).Draw(rt, fmt.Sprintf("%s slot %d", label, i))
				m.send(m.view, adoptOp(m, target, leaves...), w.UIPlacementOp{Op: w.UIPlacementOpSetSlot, Target: &target, Slot: slot})
			}
		}
	}
}

var (
	webWidths    = []w.UIPlacementScope{"web:regular", "web:compact"}
	sharedScopes = []w.UIPlacementScope{"global", "regular", "compact"}
	nativeScopes = []w.UIPlacementScope{"ios:compact", "ios:regular", "macos:regular", "android:compact", "android:regular", "harmony:compact", "harmony:regular"}
	builtIn      = []w.UIPlacementTemplate{w.UIPlacementTemplateStandard, w.UIPlacementTemplateCompact}
)

func randomHistory(rt *rapid.T) *layoutModel {
	m := newLayoutModel(rt)
	m.host = rapid.SampledFrom(nativeHosts).Draw(rt, "native host")
	m.history(rt, "shared", sharedScopes)
	m.history(rt, "web", webWidths)
	m.history(rt, "native", nativeScopes)
	return m
}

func TestSwitchingShowsTheTemplateAndKeepsEverythingElse(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		m := randomHistory(rt)
		custom, native := arrangement(m.state(w.UIPlacementHostWeb).Resolved), m.native()
		baseline, overrides := m.member("baseline"), m.member("overrides")
		had := m.templates()
		for i, template := range rapid.SliceOfN(rapid.SampledFrom(builtIn), 1, 3).Draw(rt, "templates") {
			if rejection := m.switchTo(template); rejection != nil {
				rt.Fatalf("switch %d to %s rejected: %+v", i, template, rejection)
			}
			if diff := difference(arrangement(m.state(w.UIPlacementHostWeb).Resolved), templateArrangement(template)); diff != "" {
				rt.Fatalf("%s does not show the template:\n%s", template, diff)
			}
			if string(m.member("baseline")) != string(baseline) || string(m.member("overrides")) != string(overrides) {
				rt.Fatalf("switching to %s rewrote stored choices", template)
			}
		}
		if got := m.templates(); got.HasCustom != had.HasCustom {
			rt.Fatalf("on a template: %+v, before: %+v", got, had)
		}
		if !reflect.DeepEqual(m.native(), native) {
			rt.Fatal("switching changed a native layout")
		}
		rejection := m.switchTo(w.UIPlacementTemplateCustom)
		if !had.HasCustom {
			if rejection == nil || rejection.Code != w.UIPlacementRejectCodeInvalidOperation {
				rt.Fatalf("custom without a custom arrangement: %+v", rejection)
			}
			return
		}
		if rejection != nil {
			rt.Fatalf("back to custom rejected: %+v", rejection)
		}
		if diff := difference(arrangement(m.state(w.UIPlacementHostWeb).Resolved), custom); diff != "" {
			rt.Fatalf("the custom arrangement changed:\n%s", diff)
		}
	})
}

// The edit an older Web client builds from the answer it sees must change that one leaf and nothing else.
func TestFirstEditStartsFromTheTemplateAndUndoRestoresTheRow(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		m := randomHistory(rt)
		template := rapid.SampledFrom(builtIn).Draw(rt, "template")
		if rejection := m.switchTo(template); rejection != nil {
			rt.Fatalf("switch rejected: %+v", rejection)
		}
		image, native := m.raw, m.native()
		seen := m.state(w.UIPlacementHostWeb)
		want := arrangement(seen.Resolved)
		target := rapid.SampledFrom(offeredAt(m.view.recommendation, rapid.SampledFrom(webWidths).Draw(rt, "width"))).Draw(rt, "target")
		choice := choiceOf(m.view.recommendation, target)
		op := w.UIPlacementOp{Op: w.UIPlacementOpSetVisibility, Target: &target}
		if len(choice.Visibilities) != 0 {
			op.Visibility = rapid.SampledFrom(choice.Visibilities).Draw(rt, "visibility")
		} else {
			op.Visibility = rapid.SampledFrom(w.UIPlacementVisibilities).Draw(rt, "visibility")
		}
		if len(choice.Variants) != 0 && rapid.Bool().Draw(rt, "edit variant") {
			variant := rapid.SampledFrom(choice.Variants).Draw(rt, "variant")
			op = w.UIPlacementOp{Op: w.UIPlacementOpSetEntryVariant, Target: &target, EntryVariant: &variant}
		} else if len(choice.Slots) != 0 && rapid.Bool().Draw(rt, "edit slot") {
			op = w.UIPlacementOp{Op: w.UIPlacementOpSetSlot, Target: &target, Slot: rapid.SampledFrom(choice.Slots).Draw(rt, "slot")}
		}
		record := m.setAsWebClient(op)
		if len(m.member("web_template")) != 0 {
			rt.Fatal("the edit left the template on")
		}
		for _, scope := range webWidths {
			if !slices.Contains(record.Scopes, scope) {
				rt.Fatalf("scopes %v do not invalidate %s", record.Scopes, scope)
			}
		}
		if diff := difference(leavesOf(arrangement(m.state(w.UIPlacementHostWeb).Resolved)), leavesOf(edited(want, seen.Resolved, op))); diff != "" {
			rt.Fatalf("%+v on %s:\n%s", op, template, diff)
		}
		if !reflect.DeepEqual(m.native(), native) {
			rt.Fatal("a Web edit changed a native layout")
		}
		if record.Receipt.ProtectedUndo == nil {
			rt.Fatal("the edit has no undo")
		}
		undo := m.mustSend(w.UIPlacementOp{Op: w.UIPlacementOpUndoGroupedAdoption, Revision: m.revision()})
		if !reflect.DeepEqual(withoutRevision(rt, m.raw), withoutRevision(rt, image)) {
			rt.Fatalf("undo restored\n%s\nwant\n%s", m.raw, image)
		}
		if !reflect.DeepEqual(undo.Receipt.Layout.Overrides, m.state(w.UIPlacementHostWeb).Layout.Overrides) {
			rt.Fatal("the undo receipt differs from the next read")
		}
	})
}

// edited applies one leaf to a flattened arrangement. An accepted value applies to every mount of its region.
func edited(shown map[string]any, buckets []w.UIPlacementResolvedBucket, op w.UIPlacementOp) map[string]any {
	out := map[string]any{}
	for key, value := range shown {
		out[key] = value
	}
	for _, bucket := range buckets {
		if bucket.Scope != op.Target.Scope {
			continue
		}
		key := bucket.Scope.String() + " " + bucket.RegionID.String() + " " + bucket.Mount.String() + " " + op.Target.ID.String()
		leaf, ok := out[key].(shownLeaf)
		if !ok {
			continue
		}
		switch op.Op {
		case w.UIPlacementOpSetVisibility:
			leaf.Visibility = op.Visibility
		case w.UIPlacementOpSetSlot:
			leaf.Slot = op.Slot
		case w.UIPlacementOpSetEntryVariant:
			leaf.Variant = *op.EntryVariant
		}
		out[key] = leaf
	}
	return out
}

// leavesOf keys the values by entry and mount alone. Accepting the first composer status entry folds the status bar
// into the composer region, as it always has, which moves values between two buckets without changing any.
func leavesOf(shown map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range shown {
		if strings.HasSuffix(key, " order") {
			continue
		}
		if strings.Contains(key, " core/composer.status-bar ") {
			if _, entry := value.(shownLeaf); !entry {
				continue
			}
			key = strings.Replace(key, " core/composer.status-bar ", " core/composer.actions ", 1)
		}
		out[key] = value
	}
	return out
}

func withoutRevision(t rapid.TB, raw json.RawMessage) map[string]json.RawMessage {
	var row map[string]json.RawMessage
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	delete(row, "revision")
	return row
}

func TestMovingAnEntryOnATemplateKeepsTheOtherOrders(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		m := randomHistory(rt)
		if rejection := m.switchTo(rapid.SampledFrom(builtIn).Draw(rt, "template")); rejection != nil {
			rt.Fatalf("switch rejected: %+v", rejection)
		}
		before := arrangement(m.state(w.UIPlacementHostWeb).Resolved)
		width := rapid.SampledFrom(webWidths).Draw(rt, "width")
		target := w.UIPlacementTarget{Scope: width, RegionID: messageFooter, ID: messageCopy}
		anchor := target
		anchor.ID = "core/message.star"
		m.mustSend(adoptOp(m, target, w.UIPlacementLeafBinding), adoptOp(m, anchor, w.UIPlacementLeafBinding),
			w.UIPlacementOp{Op: w.UIPlacementOpMoveBefore, Target: &target, BeforeID: anchor.ID})
		after := arrangement(m.state(w.UIPlacementHostWeb).Resolved)
		key := width.String() + " " + messageFooter.String() + "  order"
		order := strings.Fields(after[key].(string))
		if from, to := slices.Index(order, string(messageCopy)), slices.Index(order, "core/message.star"); from > to {
			rt.Fatalf("copy was not moved before star: %v", order)
		}
		delete(before, key)
		delete(after, key)
		if diff := difference(after, before); diff != "" {
			rt.Fatalf("the move changed something else:\n%s", diff)
		}
	})
}

// Writes that do not name a Web scope leave the template on, and the custom arrangement behind it still follows the
// shared scopes the way it always did.
func TestSharedAndNativeWritesKeepTheTemplate(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		m := randomHistory(rt)
		plain := *m
		template := rapid.SampledFrom(builtIn).Draw(rt, "template")
		if rejection := m.switchTo(template); rejection != nil {
			rt.Fatalf("switch rejected: %+v", rejection)
		}
		scope := rapid.SampledFrom(slices.Concat(sharedScopes, nativeScopes)).Draw(rt, "scope")
		target := rapid.SampledFrom(offeredAt(m.view.recommendation, scope)).Draw(rt, "target")
		visibility := rapid.SampledFrom(w.UIPlacementVisibilities).Draw(rt, "visibility")
		for _, model := range []*layoutModel{m, &plain} {
			model.mustSend(adoptOp(model, target, w.UIPlacementLeafBinding), w.UIPlacementOp{Op: w.UIPlacementOpSetVisibility, Target: &target, Visibility: visibility})
		}
		if got := m.templates(); got.Mode != template {
			rt.Fatalf("a write to %s changed the mode to %s", scope, got.Mode)
		}
		if diff := difference(arrangement(m.state(w.UIPlacementHostWeb).Resolved), templateArrangement(template)); diff != "" {
			rt.Fatalf("a write to %s shows through %s:\n%s", scope, template, diff)
		}
		if !reflect.DeepEqual(m.native(), plain.native()) {
			rt.Fatal("native layouts depend on the Web template")
		}
		if string(m.member("overrides")) != string(plain.member("overrides")) || string(m.member("baseline")) != string(plain.member("baseline")) {
			rt.Fatal("the stored choices depend on the Web template")
		}
	})
}

// The released Web client restores an area by clearing every override it finds there, including the covered ones.
func TestEveryCoveredLeafCanBeCleared(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		m := randomHistory(rt)
		if rejection := m.switchTo(rapid.SampledFrom(builtIn).Draw(rt, "template")); rejection != nil {
			rt.Fatalf("switch rejected: %+v", rejection)
		}
		var ops []w.UIPlacementOp
		clear := func(target w.UIPlacementTarget, leaf w.UIPlacementLeaf) {
			ops = append(ops, w.UIPlacementOp{Op: w.UIPlacementOpClearOverride, Target: &target, Leaf: leaf})
		}
		for _, bucket := range m.state(w.UIPlacementHostWeb).Layout.Overrides {
			if !strings.HasPrefix(bucket.Scope.String(), "web:") {
				continue
			}
			for _, entry := range bucket.Entries {
				target := w.UIPlacementTarget{Scope: bucket.Scope, RegionID: bucket.RegionID, ID: entry.ID}
				if entry.ID == messageBackgroundActivity {
					continue
				}
				clear(target, w.UIPlacementLeafVisibility)
				if entry.Slot != "" {
					clear(target, w.UIPlacementLeafSlot)
				}
				if entry.Variant != "" {
					clear(target, w.UIPlacementLeafEntryVariant)
				}
			}
			if bucket.Limit != nil {
				clear(w.UIPlacementTarget{Scope: bucket.Scope, RegionID: bucket.RegionID}, w.UIPlacementLeafLimit)
			}
		}
		if len(ops) != 0 {
			m.mustSend(ops...)
		}
	})
}
