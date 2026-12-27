package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/infotag"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

type modelCategoriesStore struct {
	*platformtest.MemStore
	mu      sync.Mutex
	rows    map[string][]db.InfoCategory
	readErr error
}

var _ infotag.CategoryStore = (*modelCategoriesStore)(nil)

func (m *modelCategoriesStore) AddInfoCategories(_ context.Context, kind, ref string, cats []string, by, model string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[string][]db.InfoCategory{}
	}
	key := kind + "/" + ref
	for _, c := range cats {
		m.rows[key] = append(m.rows[key], db.InfoCategory{Ref: ref, Category: c, By: by, Model: model})
	}
	return nil
}

func (m *modelCategoriesStore) RemoveInfoCategories(_ context.Context, kind, ref string, cats []string) error {
	return nil
}

func (m *modelCategoriesStore) InfoCategories(_ context.Context, kind string, refs []string) (map[string][]db.InfoCategory, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readErr != nil {
		return nil, m.readErr
	}
	out := make(map[string][]db.InfoCategory, len(refs))
	for _, ref := range refs {
		if list := m.rows[kind+"/"+ref]; len(list) > 0 {
			out[ref] = slices.Clone(list)
		}
	}
	return out, nil
}

// TestAssistantModelAttestsConversationCategories verifies that server-side assistant.model returns
// attested categories or categories_unknown via SendParams for authorized callers, and empty {} for
// unauthorized machines.
func TestAssistantModelAttestsConversationCategories(t *testing.T) {
	ctx := t.Context()
	st := &modelCategoriesStore{MemStore: &platformtest.MemStore{}}
	if err := st.PutSetting(ctx, "assistant", assistant.Settings{MachineID: "server"}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddInfoCategories(ctx, db.InfoCategoryConversation, "conv-health", []string{"health"}, infotag.ByModel, ""); err != nil {
		t.Fatal(err)
	}
	node := grouptest.Inventory("server", "conv-health")
	svc := assistant.New(assistant.Options{
		Hub:     node,
		Devices: node.Fleet(),
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
	})

	raw := json.RawMessage(`{"session_id":"conv-health"}`)
	out, handled, err := svc.NodeAnswer(ctx, "server", "assistant.model", raw)
	if !handled || err != nil {
		t.Fatalf("assistant.model authorized: handled=%v err=%v", handled, err)
	}
	modelMap, _ := out.(map[string]any)
	if cats, ok := modelMap["categories"].([]string); !ok || !slices.Equal(cats, []string{"health"}) || modelMap["categories_unknown"] != nil {
		t.Fatalf("assistant.model categories = %#v, want [health] without categories_unknown", modelMap)
	}

	// Unreadable category store surfaces categories_unknown: true through assistant.model.
	st.mu.Lock()
	st.readErr = errors.New("store unreadable")
	st.mu.Unlock()
	outUnknown, handled, err := svc.NodeAnswer(ctx, "server", "assistant.model", raw)
	st.mu.Lock()
	st.readErr = nil
	st.mu.Unlock()
	if !handled || err != nil {
		t.Fatalf("assistant.model categories_unknown: handled=%v err=%v", handled, err)
	}
	if unkMap, _ := outUnknown.(map[string]any); unkMap["categories"] != nil || unkMap["categories_unknown"] != true {
		t.Fatalf("assistant.model categories_unknown = %#v, want categories_unknown=true", unkMap)
	}

	// Unauthorized machine gets an empty {} reply with no categories.
	outUnauth, handled, err := svc.NodeAnswer(ctx, "other-machine", "assistant.model", raw)
	if !handled || err != nil {
		t.Fatalf("assistant.model unauthorized: handled=%v err=%v", handled, err)
	}
	if unauthMap, _ := outUnauth.(map[string]any); len(unauthMap) != 0 {
		t.Fatalf("assistant.model unauthorized = %#v, want empty map", unauthMap)
	}
}
