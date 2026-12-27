package assistantwire

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestUIPlacementWireRoundTrip(t *testing.T) {
	for _, file := range []string{"wire", "entry-presentation"} {
		data, err := os.ReadFile("../../../spec/fixtures/ui-placements/" + file + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var fixture struct {
			Cases []struct {
				Name  string
				Input json.RawMessage
			}
		}
		if err := json.Unmarshal(data, &fixture); err != nil {
			t.Fatal(err)
		}
		for _, sample := range fixture.Cases {
			t.Run(sample.Name, func(t *testing.T) {
				var input struct {
					Layout         *UIPlacementLayout        `json:"layout,omitempty"`
					Recommendation UIPlacementRecommendation `json:"recommendation"`
					Patch          UIPlacementPatch          `json:"patch"`
				}
				if err := json.Unmarshal(sample.Input, &input); err != nil {
					t.Fatal(err)
				}
				for _, operation := range input.Patch.Operations {
					switch operation.Op {
					case UIPlacementOpSetVariant:
						if operation.Variant == "" || operation.EntryVariant != nil {
							t.Fatalf("expected only a region variant: %+v", operation)
						}
					case UIPlacementOpSetEntryVariant:
						if operation.EntryVariant == nil || operation.Variant != "" {
							t.Fatalf("expected only an entry variant: %+v", operation)
						}
					}
				}
				encoded, err := json.Marshal(input)
				if err != nil {
					t.Fatal(err)
				}
				var want, got any
				if err := json.Unmarshal(sample.Input, &want); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(encoded, &got); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(want, got) {
					t.Fatalf("round trip changed the wire input\nwant %s\ngot %s", sample.Input, encoded)
				}
			})
		}
	}
}

func TestUIPlacementConvergenceFixturesRoundTrip(t *testing.T) {
	roundTrip := func(t *testing.T, raw json.RawMessage, value any) {
		t.Helper()
		if err := json.Unmarshal(raw, value); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var want, got any
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(encoded, &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(want, got) {
			t.Fatalf("round trip changed the wire value\nwant %s\ngot %s", raw, encoded)
		}
	}

	t.Run("resolve", func(t *testing.T) {
		data, err := os.ReadFile("../../../spec/fixtures/ui-placements/resolve.json")
		if err != nil {
			t.Fatal(err)
		}
		var fixture struct {
			Cases []struct {
				Name  string
				Input struct {
					Host UIPlacementHost `json:"host"`
				}
				Expected json.RawMessage
			}
		}
		if err := json.Unmarshal(data, &fixture); err != nil {
			t.Fatal(err)
		}
		for _, sample := range fixture.Cases {
			t.Run(sample.Name, func(t *testing.T) {
				if !sample.Input.Host.Valid() {
					t.Fatalf("invalid host %q", sample.Input.Host)
				}
				var expected struct {
					Resolved []UIPlacementResolvedBucket `json:"resolved"`
				}
				roundTrip(t, sample.Expected, &expected)
			})
		}
	})

	t.Run("plan", func(t *testing.T) {
		data, err := os.ReadFile("../../../spec/fixtures/ui-placements/plan.json")
		if err != nil {
			t.Fatal(err)
		}
		var fixture struct {
			Cases []struct {
				Name     string
				Input    json.RawMessage
				Expected json.RawMessage
			}
		}
		if err := json.Unmarshal(data, &fixture); err != nil {
			t.Fatal(err)
		}
		for _, sample := range fixture.Cases {
			t.Run(sample.Name, func(t *testing.T) {
				var input struct {
					Patch UIPlacementPatch `json:"patch"`
				}
				roundTrip(t, sample.Input, &input)
				if op := input.Patch.Operations[0]; op.Op != UIPlacementOpApplyPlan || op.Source == nil || !op.Source.Kind.Valid() {
					t.Fatalf("unexpected apply_plan op: %+v", op)
				}
				var expected struct {
					Plan      UIPlacementPlan      `json:"plan"`
					Rejection UIPlacementRejection `json:"rejection"`
				}
				roundTrip(t, sample.Expected, &expected)
				keys := map[string]struct{}{}
				for _, change := range expected.Plan.Changes {
					if !change.Leaf.Valid() {
						t.Fatalf("invalid plan change leaf %q", change.Leaf)
					}
					if _, dup := keys[change.Key]; dup {
						t.Fatalf("duplicate plan key %q", change.Key)
					}
					keys[change.Key] = struct{}{}
					switch change.Leaf {
					case UIPlacementLeafVariant:
						if change.Target.Variant == "" || change.Target.EntryVariant != "" {
							t.Fatalf("region variant change must use typed Variant only: %+v", change.Target)
						}
					case UIPlacementLeafEntryVariant:
						if change.Target.EntryVariant == "" || change.Target.Variant != "" {
							t.Fatalf("entry variant change must use typed EntryVariant only: %+v", change.Target)
						}
					}
				}
				for _, change := range expected.Plan.TimelineChanges {
					if !change.ClassID.Valid() || !change.Target.Valid() || !change.State.Valid() {
						t.Fatalf("invalid timeline plan change: %+v", change)
					}
					if change.Current != "" && !change.Current.Valid() {
						t.Fatalf("invalid timeline plan current position: %+v", change)
					}
					if _, dup := keys[change.Key]; dup {
						t.Fatalf("duplicate timeline plan key %q", change.Key)
					}
					keys[change.Key] = struct{}{}
				}
				if expected.Rejection.Code != UIPlacementRejectCodePlanConflict || !expected.Rejection.Reread {
					t.Fatalf("unexpected plan rejection: %+v", expected.Rejection)
				}
			})
		}
	})

	t.Run("timeline-compat", func(t *testing.T) {
		data, err := os.ReadFile("../../../spec/fixtures/ui-placements/timeline-compat.json")
		if err != nil {
			t.Fatal(err)
		}
		var fixture struct {
			Cases []struct {
				Name     string
				Input    json.RawMessage
				Expected struct {
					AlreadyAdoptedRejection json.RawMessage `json:"already_adopted_rejection"`
				}
			}
		}
		if err := json.Unmarshal(data, &fixture); err != nil {
			t.Fatal(err)
		}
		for _, sample := range fixture.Cases {
			t.Run(sample.Name, func(t *testing.T) {
				var input struct {
					Layout UIPlacementLayout `json:"layout"`
					Patch  UIPlacementPatch  `json:"patch"`
				}
				roundTrip(t, sample.Input, &input)
				if op := input.Patch.Operations[0]; op.Op != UIPlacementOpTakeOverTimeline {
					t.Fatalf("expected take_over_timeline first: %+v", op)
				}
				var rejection UIPlacementRejection
				roundTrip(t, sample.Expected.AlreadyAdoptedRejection, &rejection)
			})
		}
	})

	t.Run("templates", func(t *testing.T) {
		data, err := os.ReadFile("../../../spec/fixtures/ui-placements/templates.json")
		if err != nil {
			t.Fatal(err)
		}
		var fixture struct {
			Cases []struct {
				Name  string
				Input struct {
					Patch json.RawMessage `json:"patch"`
				}
				Expected struct {
					WebTemplate json.RawMessage `json:"web_template"`
					Rejection   json.RawMessage `json:"rejection"`
				}
			}
		}
		if err := json.Unmarshal(data, &fixture); err != nil {
			t.Fatal(err)
		}
		for _, sample := range fixture.Cases {
			t.Run(sample.Name, func(t *testing.T) {
				var patch UIPlacementPatch
				roundTrip(t, sample.Input.Patch, &patch)
				if len(patch.Operations) != 1 || patch.Operations[0].Op != UIPlacementOpSwitchTemplate || !patch.Operations[0].Template.Valid() {
					t.Fatalf("expected one switch_template: %+v", patch.Operations)
				}
				var state UIPlacementTemplateState
				roundTrip(t, sample.Expected.WebTemplate, &state)
				if !state.Mode.Valid() {
					t.Fatalf("invalid mode %q", state.Mode)
				}
				var rejection UIPlacementRejection
				roundTrip(t, sample.Expected.Rejection, &rejection)
			})
		}
	})
}
