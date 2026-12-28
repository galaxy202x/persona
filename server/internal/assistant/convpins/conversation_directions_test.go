package convpins

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

type memSettingsStore struct {
	data map[string]json.RawMessage
}

func (m *memSettingsStore) Setting(_ context.Context, key string, out any) (bool, error) {
	raw, ok := m.data[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (m *memSettingsStore) PutSetting(_ context.Context, key string, value any) error {
	if m.data == nil {
		m.data = map[string]json.RawMessage{}
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	m.data[key] = raw
	return nil
}

func (m *memSettingsStore) PutSettings(ctx context.Context, values map[string]any) error {
	for k, v := range values {
		if err := m.PutSetting(ctx, k, v); err != nil {
			return err
		}
	}
	return nil
}

type sampleDir struct {
	Notes            string                                `json:"notes,omitempty"`
	AutoReviewPolicy assistantwire.AutoReviewPolicy        `json:"auto_review_policy,omitempty"`
	Progress         *assistantwire.LeaderProgressSnapshot `json:"progress,omitempty"`
	EndedAt          *time.Time                            `json:"ended_at,omitempty"`
	ConversationOnly bool                                  `json:"conversation_only,omitempty"`
}

func TestConversationDirectionBookRollbackSafetyAndPromotion(t *testing.T) {
	ctx := context.Background()
	st := &memSettingsStore{}
	now := time.Now().UTC()

	// Save both a legacy leader record and a conversation-only record.
	all := map[string]*sampleDir{
		"lead-1": {Notes: "Leader rules"},
		"side-1": {Notes: "Side rules", AutoReviewPolicy: assistantwire.AutoReviewPolicyBeforeLeader, Progress: &assistantwire.LeaderProgressSnapshot{Reached: "Step 1", At: now}, ConversationOnly: true},
	}
	if err := SaveDirectionBooks(ctx, st, all, func(d *sampleDir) bool { return d.ConversationOnly }); err != nil {
		t.Fatalf("SaveDirectionBooks: %v", err)
	}

	// Verify physical isolation: legacy assistant.directions contains only lead-1, never side-1.
	var legacyOnly map[string]*sampleDir
	if _, err := st.Setting(ctx, settings.DirectionsKey, &legacyOnly); err != nil {
		t.Fatal(err)
	}
	if _, ok := legacyOnly["side-1"]; ok {
		t.Fatalf("side-1 must not be written into legacy %s", settings.DirectionsKey)
	}
	if legacyOnly["lead-1"] == nil || legacyOnly["lead-1"].Notes != "Leader rules" {
		t.Fatalf("lead-1 missing from legacy book: %+v", legacyOnly)
	}

	// Simulate rolling back to an older manager that rewrites assistant.directions without knowing
	// about assistant.conversation_directions (and drops any unknown fields in assistant.directions).
	if err := st.PutSetting(ctx, settings.DirectionsKey, map[string]any{
		"lead-1": map[string]any{"notes": "Leader rules updated by old manager"},
	}); err != nil {
		t.Fatal(err)
	}

	// Roll forward: LoadDirectionBooks restores both the updated legacy leader and intact side-1.
	inherit := func(dst, src *sampleDir) {
		if dst.Notes == "" {
			dst.Notes = src.Notes
		}
		if dst.AutoReviewPolicy == "" {
			dst.AutoReviewPolicy = src.AutoReviewPolicy
		}
		if dst.Progress == nil {
			dst.Progress = src.Progress
		}
	}
	loaded, err := LoadDirectionBooks(ctx, st, func(d *sampleDir) { d.ConversationOnly = true }, inherit)
	if err != nil {
		t.Fatalf("LoadDirectionBooks: %v", err)
	}
	if loaded["lead-1"] == nil || loaded["lead-1"].Notes != "Leader rules updated by old manager" || loaded["lead-1"].ConversationOnly {
		t.Fatalf("legacy leader mismatch after rollback/rollforward: %+v", loaded["lead-1"])
	}
	if side := loaded["side-1"]; side == nil || !side.ConversationOnly || side.EndedAt != nil ||
		side.Notes != "Side rules" || side.AutoReviewPolicy != assistantwire.AutoReviewPolicyBeforeLeader ||
		side.Progress == nil || side.Progress.Reached != "Step 1" {
		t.Fatalf("side-1 damaged across rollback/rollforward: %+v", side)
	}

	// Simulate an older client/manager promoting side-1 into legacy assistant.directions without notes/policy/progress:
	// merging inherits side-1's notes/policy/progress onto the legacy record seamlessly.
	if err := st.PutSetting(ctx, settings.DirectionsKey, map[string]any{
		"lead-1": map[string]any{"notes": "Leader rules"},
		"side-1": map[string]any{},
	}); err != nil {
		t.Fatal(err)
	}
	promoted, err := LoadDirectionBooks(ctx, st, func(d *sampleDir) { d.ConversationOnly = true }, inherit)
	if err != nil {
		t.Fatalf("LoadDirectionBooks after promotion: %v", err)
	}
	if p := promoted["side-1"]; p == nil || p.ConversationOnly || p.Notes != "Side rules" ||
		p.AutoReviewPolicy != assistantwire.AutoReviewPolicyBeforeLeader || p.Progress == nil || p.Progress.Reached != "Step 1" {
		t.Fatalf("promoted side-1 did not inherit conversation metadata: %+v", p)
	}
}

func TestResolveCompactRoleAndTrackedCompactSessions(t *testing.T) {
	pins := []assistantwire.ConversationPin{
		{ConversationID: wireids.ConversationID("pin-1"), MachineID: wireids.MachineID("mac")},
		{ConversationID: wireids.ConversationID("pin-remote"), MachineID: wireids.MachineID("other")},
	}
	if got := ResolveCompactRole("mac", "main", "main", "bg", true, false, false, true, false); got != "main" {
		t.Fatalf("main role = %q", got)
	}
	if got := ResolveCompactRole("mac", "lead-1", "main", "bg", false, true, false, true, false); got != "leader" {
		t.Fatalf("leader role = %q", got)
	}
	if got := ResolveCompactRole("mac", "pin-1", "main", "bg", false, false, true, true, false); got != "leader" {
		t.Fatalf("pinned local role = %q, want leader", got)
	}
	if got := ResolveCompactRole("mac", "pin-remote", "main", "bg", false, false, true, false, false); got != "" {
		t.Fatalf("pinned remote role = %q, want empty", got)
	}
	if got := ResolveCompactRole("mac", "side-unpinned", "main", "bg", false, false, false, true, false); got != "" {
		t.Fatalf("unpinned side role = %q, want empty", got)
	}
	if got := ResolveCompactRole("mac", "bg", "main", "bg", false, false, true, true, false); got != "" {
		t.Fatalf("background role = %q, want empty", got)
	}
	if got := ResolveCompactRole("mac", "space-1", "main", "bg", false, false, false, false, true); got != "space" {
		t.Fatalf("space role = %q, want space", got)
	}

	tracked := TrackedCompactSessions("mac", "main", "bg", true, []string{"lead-1"}, pins, []string{"space-1"}, func(id string) bool {
		return id != "pin-remote"
	})
	want := []string{"space-1", "main", "lead-1", "pin-1"}
	if !slices.Equal(tracked, want) {
		t.Fatalf("TrackedCompactSessions = %v, want %v", tracked, want)
	}
}

func TestActiveConversationIDsAndSnapshotProgressHint(t *testing.T) {
	pins := []assistantwire.ConversationPin{
		{ConversationID: wireids.ConversationID("pin-1"), MachineID: wireids.MachineID("mac")},
		{ConversationID: wireids.ConversationID("lead-1"), MachineID: wireids.MachineID("mac")},
		{ConversationID: wireids.ConversationID("hidden-pin"), MachineID: wireids.MachineID("mac")},
		{ConversationID: wireids.ConversationID("arch-pin"), MachineID: wireids.MachineID("mac")},
	}
	taskSups := []string{"active-b", "active-a", "mac/worker-lead", "bg", "main", "pin-1", "hidden-task"}
	hidden := map[string]bool{"hidden-pin": true, "hidden-task": true}
	ids := ActiveConversationIDs("main", "bg", []string{"lead-1"}, pins, taskSups, hidden, func(id string) bool {
		return id != "arch-pin"
	}, 2)
	// base lead-1 + maxExtra=2 => pin-1 and active-a (active-b capped out; hidden/archived/leader-ref excluded)
	want := []string{"lead-1", "pin-1", "active-a"}
	if !slices.Equal(ids, want) {
		t.Fatalf("ActiveConversationIDs = %v, want %v", ids, want)
	}

	now := time.Now().UTC()
	fresh := &assistantwire.LeaderProgressSnapshot{Doing: "Rolling out phase 2", NeedsYou: "Approve PR", At: now.Add(-2 * time.Hour)}
	if got := FormatDirectionSnapshotName("Release", fresh, now); !strings.Contains(got, "doing=Rolling out phase 2") || !strings.Contains(got, "needs_you=Approve PR") {
		t.Fatalf("fresh progress hint = %q", got)
	}
	stale := &assistantwire.LeaderProgressSnapshot{Doing: "Old work", At: now.Add(-30 * time.Hour)}
	if got := FormatDirectionSnapshotName("Release", stale, now); got != "Release" {
		t.Fatalf("stale progress hint should be omitted, got %q", got)
	}

	// Base resident leaders above SnapshotActiveConversationCap are capped so main-chat snapshots stay bounded.
	many := make([]string, SnapshotActiveConversationCap+10)
	for i := range many {
		many[i] = "lead-" + string(rune('a'+(i%26))) + "-" + string(rune('0'+(i/26)))
	}
	capped := ActiveConversationIDs("main", "bg", many, nil, nil, nil, nil, SnapshotActiveConversationCap)
	if len(capped) != SnapshotActiveConversationCap {
		t.Fatalf("ActiveConversationIDs len = %d, want %d", len(capped), SnapshotActiveConversationCap)
	}
}

func TestOutsideDirectionWriteValuesOmitsEmptyConversationKey(t *testing.T) {
	legacyOnly := map[string]*sampleDir{"lead-1": {Notes: "Leader"}}
	got := OutsideDirectionWriteValues("prof", legacyOnly, func(d *sampleDir) bool { return d.ConversationOnly })
	if _, hasConv := got[ConversationDirectionsKey]; hasConv {
		t.Fatalf("empty conversation records must not add %s to CAS write set: %+v", ConversationDirectionsKey, got)
	}
	if _, hasDir := got[settings.DirectionsKey]; !hasDir || got[settings.ProfileKey] != "prof" {
		t.Fatalf("missing profile or legacy directions key: %+v", got)
	}

	mixed := map[string]*sampleDir{
		"lead-1": {Notes: "Leader"},
		"side-1": {Notes: "Side", ConversationOnly: true},
	}
	gotMixed := OutsideDirectionWriteValues("prof", mixed, func(d *sampleDir) bool { return d.ConversationOnly })
	if _, hasConv := gotMixed[ConversationDirectionsKey]; !hasConv {
		t.Fatalf("non-empty conversation records must include %s: %+v", ConversationDirectionsKey, gotMixed)
	}
}
