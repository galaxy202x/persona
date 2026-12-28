package settings

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
)

// ModelLedRetirementOperation names the one-time startup move of a stored model_led to guided in the decision history.
const ModelLedRetirementOperation = "migration.retire_model_led"

// ModelLedRetirementSummary is the decision-history summary of that move.
const ModelLedRetirementSummary = OrchestrationPolicyKey + ": the retired model_led tier was moved to guided on startup"

// SettingsStore reads and writes one stored setting as JSON.
type SettingsStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// RetireStoredModelLed is the one-time move of the assistant settings stored under key from model_led (any case or
// spacing) to guided: RetireModelLedPolicy, so only orchestration_policy changes. When st keeps the decision history
// the move is recorded there first (operation ModelLedRetirementOperation, interaction id newID()), as the owner's own
// audited settings changes are; if that record cannot be written nothing is saved, and the next start tries again.
// It reports whether the stored value moved. The caller holds the settings write lock.
func RetireStoredModelLed(ctx context.Context, st SettingsStore, key string, newID func() string, logf func(string, ...any)) (bool, error) {
	var stored map[string]json.RawMessage
	if found, err := st.Setting(ctx, key, &stored); err != nil || !found {
		return false, err
	}
	before := stored["orchestration_policy"]
	if !RetireModelLedPolicy(stored) {
		return false, nil
	}
	save := func(ctx context.Context) error { return st.PutSetting(ctx, key, stored) }
	writer, ok := st.(decisionHistory)
	if !ok {
		return true, save(ctx)
	}
	after := json.RawMessage(`"` + OrchestrationGuided + `"`)
	restore, _ := json.Marshal(map[string]any{"action": "set", "key": OrchestrationPolicyKey, "value": after})
	audit := NewReversibleAudit(ModelLedRetirementOperation, ToolName, ModelLedRetirementOperation, OrchestrationPolicyKey,
		before, after, ToolName, restore, "")
	err := ApplyReversibleWith(ctx, writer, proto.Interaction{ID: newID(), Summary: ModelLedRetirementSummary}, audit, logf, save)
	return err == nil, err
}
