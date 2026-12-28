package integration_test

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// drillRegisteredSettingKey is the setting the drill module registers. It is deliberately unique so no central file
// names it: the whole path (list, default, approval, store row, restart) is driven by the module's AddSetting.
const drillRegisteredSettingKey = "module.drill_registered.answer"

// drillRegisteredModule is a test module that self-describes one setting. It stores an integer answer with a default
// of 42 and accepts whole numbers 1..100; null restores the default.
type drillRegisteredModule struct{}

func (drillRegisteredModule) Info() modapi.Info {
	return modapi.Info{ID: "drill-registered-setting", API: modapi.API, Origin: modapi.OriginBuiltin,
		Settings: []string{drillRegisteredSettingKey}}
}

func (drillRegisteredModule) Register(h modapi.Host) error {
	check := func(proposed json.RawMessage) (json.RawMessage, error) {
		trimmed := strings.TrimSpace(string(proposed))
		if trimmed == "null" {
			return nil, nil
		}
		var n int
		if err := json.Unmarshal(proposed, &n); err != nil || n < 1 || n > 100 {
			return nil, errors.New("answer must be a whole number from 1 to 100, or null to restore the default (42)")
		}
		return json.RawMessage(trimmed), nil
	}
	return h.AddSetting(modapi.Setting{
		Key: drillRegisteredSettingKey,
		Value: func(stored json.RawMessage) json.RawMessage {
			n := 42
			if len(stored) > 0 && string(stored) != "null" {
				_ = json.Unmarshal(stored, &n)
			}
			return json.RawMessage(itoa(n))
		},
		Check:    check,
		Describe: func(value json.RawMessage, _ string) string { return string(value) },
		Meta: &modapi.SettingMeta{
			Title: "Drill answer",
			CardTitle: func(lang string) string {
				if lang == "zh-Hans" {
					return "演练答案"
				}
				if lang == "ja" {
					return "ドリル回答"
				}
				return "Drill answer"
			},
			About:    "A test module setting that exercises module-registered storage.",
			Value:    "a whole number from 1 to 100 (default 42)",
			Default:  "int:42",
			Scope:    assistantwire.SettingScopeAccount,
			Exposure: assistantwire.SettingExposureAdvanced,
			Risk:     assistantwire.SettingRiskLow,
		},
	})
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}

func newDrillService(t *testing.T, store assistant.Store, off ...string) (*assistant.Service, *batchTestHub) {
	t.Helper()
	return newDrillServiceLocale(t, store, "en", off...)
}

func newDrillServiceLocale(t *testing.T, store assistant.Store, locale string, off ...string) (*assistant.Service, *batchTestHub) {
	t.Helper()
	hub := newBatchTestHub(locale, false, assistant.Device{ID: "server", Online: true})
	s := assistant.New(assistant.Options{
		Hub:        hub,
		Store:      func() assistant.Store { return store },
		Modules:    []modapi.Module{drillRegisteredModule{}},
		ModulesOff: off,
		Logf:       safeBatchLogf(t),
	})
	return s, hub
}

// TestRegisteredModuleSettingFullPath is the acceptance drill: a module-registered setting is listed with its Meta
// title, reads its default, is changed through the owner card, read back, and is stored as exactly one settings-table
// row (never in the assistant profile).
func TestRegisteredModuleSettingFullPath(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	s, hub := newDrillService(t, store)

	list := callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "list", "query": "drill"})
	listText := toolText(list)
	if list.IsError || !strings.Contains(listText, drillRegisteredSettingKey) || !strings.Contains(listText, "Drill answer") {
		t.Fatalf("list did not advertise the registered setting with its title: %+v\n%s", list, listText)
	}

	get := callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "get", "key": drillRegisteredSettingKey})
	if got := strings.TrimSpace(toolText(get)); get.IsError || got != "42" {
		t.Fatalf("default get = %q err=%v, want 42", got, get.IsError)
	}

	run := make(chan proto.ToolResult, 1)
	go func() {
		run <- callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "set", "key": drillRegisteredSettingKey, "value": 7})
	}()
	card := awaitBatchCard(t, hub)
	if card.Kind != proto.IxPermission || !strings.Contains(card.Summary, "Drill answer") {
		t.Fatalf("card kind=%q summary=%q, want a titled permission card", card.Kind, card.Summary)
	}
	answerCard(t, ctx, s, card.ID, true)
	res := <-run
	if res.IsError {
		t.Fatalf("approved set errored: %s", toolText(res))
	}

	get = callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "get", "key": drillRegisteredSettingKey})
	if got := strings.TrimSpace(toolText(get)); get.IsError || got != "7" {
		t.Fatalf("post-approval get = %q err=%v, want 7", got, get.IsError)
	}

	// Exactly one settings-table row holds the raw value; the profile has no field for it.
	raw, found := store.Raw(drillRegisteredSettingKey)
	if !found || strings.TrimSpace(string(raw)) != "7" {
		t.Fatalf("settings row raw = %q found=%v, want 7", raw, found)
	}
	var profile map[string]json.RawMessage
	if found, _ := store.Setting(ctx, "assistant", &profile); found {
		if _, ok := profile[drillRegisteredSettingKey]; ok {
			t.Fatal("registered key leaked into the assistant profile")
		}
	}
}

// TestRegisteredModuleSettingInvalidValueRejected covers the illegal-value case: the module Check rejects it before a
// card and nothing is stored.
func TestRegisteredModuleSettingInvalidValueRejected(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	s, _ := newDrillService(t, store)

	for _, bad := range []string{`0`, `101`, `"seven"`, `true`} {
		res := callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "set", "key": drillRegisteredSettingKey, "value": json.RawMessage(bad)})
		if !res.IsError || !strings.Contains(toolText(res), "whole number") {
			t.Fatalf("value %s accepted or wrong error: %+v", bad, res)
		}
	}
	if _, found := store.Raw(drillRegisteredSettingKey); found {
		t.Fatal("invalid values wrote a settings row")
	}
}

// TestRegisteredModuleSettingCardDeclined covers the declined-card case: the answer changes nothing.
func TestRegisteredModuleSettingCardDeclined(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	s, hub := newDrillService(t, store)

	run := make(chan proto.ToolResult, 1)
	go func() {
		run <- callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "set", "key": drillRegisteredSettingKey, "value": 9})
	}()
	card := awaitBatchCard(t, hub)
	answerCard(t, ctx, s, card.ID, false)
	res := <-run
	if res.IsError {
		t.Fatalf("declined set reported error: %s", toolText(res))
	}
	if got := strings.TrimSpace(toolText(callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "get", "key": drillRegisteredSettingKey}))); got != "42" {
		t.Fatalf("after decline get = %q, want default 42", got)
	}
	if _, found := store.Raw(drillRegisteredSettingKey); found {
		t.Fatal("a declined card wrote a settings row")
	}
}

// TestRegisteredModuleSettingSaveFailureLeavesValue covers a failed save: the approval applies but PutSetting fails, so
// the tool returns the error and the stored value is unchanged.
func TestRegisteredModuleSettingSaveFailureLeavesValue(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	store.FailPuts(errors.New("disk full"))
	s, hub := newDrillService(t, store)

	run := make(chan proto.ToolResult, 1)
	go func() {
		run <- callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "set", "key": drillRegisteredSettingKey, "value": 11})
	}()
	card := awaitBatchCard(t, hub)
	answerCard(t, ctx, s, card.ID, true)
	res := <-run
	if !res.IsError || !strings.Contains(toolText(res), "disk full") {
		t.Fatalf("save failure result = %+v, want the store error", res)
	}
	if _, found := store.Raw(drillRegisteredSettingKey); found {
		t.Fatal("a failed PutSetting left a row")
	}
}

// TestRegisteredModuleSettingModuleOffHidesAndKeepsValue covers the module-off case: the key is hidden from list and
// answered unavailable, while the stored row survives and reappears when the module is enabled again.
func TestRegisteredModuleSettingModuleOffHidesAndKeepsValue(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	s, hub := newDrillService(t, store)

	// Save a value while the module is on.
	run := make(chan proto.ToolResult, 1)
	go func() {
		run <- callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "set", "key": drillRegisteredSettingKey, "value": 23})
	}()
	card := awaitBatchCard(t, hub)
	answerCard(t, ctx, s, card.ID, true)
	if res := <-run; res.IsError {
		t.Fatalf("seed set errored: %s", toolText(res))
	}

	offS, offHub := newDrillService(t, store, "drill-registered-setting")
	list := callSettingsTool(ctx, offS, "main-sess", map[string]any{"action": "list", "query": "drill"})
	if strings.Contains(toolText(list), drillRegisteredSettingKey) {
		t.Fatalf("module-off list advertised the key: %s", toolText(list))
	}
	get := callSettingsTool(ctx, offS, "main-sess", map[string]any{"action": "get", "key": drillRegisteredSettingKey})
	if !get.IsError || !strings.Contains(toolText(get), "module is off") {
		t.Fatalf("module-off get = %+v, want unavailable", get)
	}
	set := callSettingsTool(ctx, offS, "main-sess", map[string]any{"action": "set", "key": drillRegisteredSettingKey, "value": 24})
	if !set.IsError || !strings.Contains(toolText(set), "module is off") {
		t.Fatalf("module-off set = %+v, want unavailable before any card", set)
	}
	_ = offHub

	// The stored row is untouched.
	if raw, found := store.Raw(drillRegisteredSettingKey); !found || strings.TrimSpace(string(raw)) != "23" {
		t.Fatalf("module-off changed stored value: %q found=%v", raw, found)
	}

	// Re-enable: the value is still there.
	onS, _ := newDrillService(t, store)
	got := strings.TrimSpace(toolText(callSettingsTool(ctx, onS, "main-sess", map[string]any{"action": "get", "key": drillRegisteredSettingKey})))
	if got != "23" {
		t.Fatalf("after re-enable get = %q, want 23", got)
	}
}

// TestRegisteredModuleSettingStaleCardDoesNotOverwrite covers the stale-write rule: after the card is prepared, another
// writer changes the value; approving the old card must be rejected as stale and must not clobber the newer value.
func TestRegisteredModuleSettingStaleCardDoesNotOverwrite(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	s, hub := newDrillService(t, store)

	run := make(chan proto.ToolResult, 1)
	go func() {
		run <- callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "set", "key": drillRegisteredSettingKey, "value": 30})
	}()
	card := awaitBatchCard(t, hub)

	// A concurrent writer changes the stored value before the card is answered.
	if err := store.PutSetting(ctx, drillRegisteredSettingKey, 31); err != nil {
		t.Fatal(err)
	}
	if err := tryAnswerCard(ctx, s, card.ID, true); err == nil {
		t.Fatal("answering a stale card succeeded; want a stale conflict")
	}
	res := <-run
	if text := strings.ToLower(toolText(res)); !strings.Contains(text, "stale") {
		t.Fatalf("stale approval result = %+v, want a stale conflict", res)
	}
	if raw, _ := store.Raw(drillRegisteredSettingKey); strings.TrimSpace(string(raw)) != "31" {
		t.Fatalf("stale card overwrote the concurrent value: raw=%q want 31", raw)
	}
}

// TestRegisteredModuleSettingPersistsAcrossManagers is the Postgres restart check: a second Service on the same
// database reads the saved row. It skips without a test database.
func TestRegisteredModuleSettingPersistsAcrossManagers(t *testing.T) {
	if os.Getenv(dbtest.Env) == "" {
		t.Skip("requires a test database")
	}
	ctx := t.Context()
	database, err := db.Open(ctx, os.Getenv(dbtest.Env), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	lease, err := database.AcquireManagerWriterLease(ctx, "registered-settings-test", time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("writer lease: %v", err)
	}
	database.SetWriterLease(lease)

	s1, hub1 := newDrillService(t, database)
	run := make(chan proto.ToolResult, 1)
	go func() {
		run <- callSettingsTool(ctx, s1, "main-sess", map[string]any{"action": "set", "key": drillRegisteredSettingKey, "value": 55})
	}()
	card := awaitBatchCard(t, hub1)
	answerCard(t, ctx, s1, card.ID, true)
	if res := <-run; res.IsError {
		t.Fatalf("first manager set errored: %s", toolText(res))
	}

	// A brand-new manager (new Service, same database) reads the value without any in-memory state.
	s2, _ := newDrillService(t, database)
	get := callSettingsTool(ctx, s2, "main-sess", map[string]any{"action": "get", "key": drillRegisteredSettingKey})
	if got := strings.TrimSpace(toolText(get)); get.IsError || got != "55" {
		t.Fatalf("second manager get = %q err=%v, want 55", got, get.IsError)
	}
	var raw json.RawMessage
	if found, err := database.Setting(ctx, drillRegisteredSettingKey, &raw); err != nil || !found || strings.TrimSpace(string(raw)) != "55" {
		t.Fatalf("database row = %q found=%v err=%v", raw, found, err)
	}
}

// TestRegisteredModuleSettingNullRestoresDefault verifies JSON null is stored and read back as the module default.
func TestRegisteredModuleSettingNullRestoresDefault(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	s, hub := newDrillService(t, store)

	set := func(value json.RawMessage) proto.ToolResult {
		run := make(chan proto.ToolResult, 1)
		go func() {
			run <- callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "set", "key": drillRegisteredSettingKey, "value": value})
		}()
		card := awaitBatchCard(t, hub)
		answerCard(t, ctx, s, card.ID, true)
		return <-run
	}
	if res := set(json.RawMessage(`77`)); res.IsError {
		t.Fatalf("set 77: %s", toolText(res))
	}
	if res := set(json.RawMessage(`null`)); res.IsError {
		t.Fatalf("reset null: %s", toolText(res))
	}
	get := callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "get", "key": drillRegisteredSettingKey})
	if got := strings.TrimSpace(toolText(get)); get.IsError || got != "42" {
		t.Fatalf("after null get = %q, want default 42", got)
	}
	// Null is persisted as JSON null so the default is derived on read.
	if raw, found := store.Raw(drillRegisteredSettingKey); !found || strings.TrimSpace(string(raw)) != "null" {
		t.Fatalf("reset row = %q found=%v, want null", raw, found)
	}
}

// TestRegisteredModuleSettingCardTitleLocalized proves the approval-card title and body follow the card language:
// the module's Meta.CardTitle supplies the localized title (like Describe), while Meta.Title stays the English
// catalog title the model sees.
func TestRegisteredModuleSettingCardTitleLocalized(t *testing.T) {
	for _, tc := range []struct {
		locale, wantTitle string
	}{
		{"en", "Drill answer"},
		{"zh-Hans", "演练答案"},
		{"ja", "ドリル回答"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			ctx := t.Context()
			store := newDurableBatchMemStore()
			s, hub := newDrillServiceLocale(t, store, tc.locale)

			// The catalog/list title stays English regardless of the card language.
			list := callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "list", "query": "drill"})
			if text := toolText(list); !strings.Contains(text, "Drill answer") {
				t.Fatalf("catalog title must stay English: %s", text)
			}

			run := make(chan proto.ToolResult, 1)
			go func() {
				run <- callSettingsTool(ctx, s, "main-sess", map[string]any{"action": "set", "key": drillRegisteredSettingKey, "value": 5})
			}()
			card := awaitBatchCard(t, hub)
			if !strings.Contains(card.Summary, tc.wantTitle) {
				t.Fatalf("%s card body %q does not contain localized title %q", tc.locale, card.Summary, tc.wantTitle)
			}
			var input struct {
				Setting string `json:"setting"`
			}
			if err := json.Unmarshal(card.ToolInput, &input); err != nil {
				t.Fatalf("decode card tool input: %v", err)
			}
			if input.Setting != tc.wantTitle {
				t.Fatalf("%s card title = %q, want %q (tool input %s)", tc.locale, input.Setting, tc.wantTitle, card.ToolInput)
			}
			answerCard(t, ctx, s, card.ID, false)
			<-run
		})
	}
}
