package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
)

type templateResultWire struct {
	Key    string `json:"key"`
	Action string `json:"action"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Text   string `json:"text"`
	Error  string `json:"error"`
}

func callTemplateSettings(t *testing.T, s *assistant.Service, body, role string) (int, []templateResultWire) {
	t.Helper()
	rec := assistantHTTPRequest(t, s, http.MethodPost, "/api/v1/templates/settings", "assistant", role, body)
	var out struct {
		Results []templateResultWire `json:"results"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out.Results
}

// A template's settings part (#16772): a dry run says what each item would do and writes nothing; applying writes each
// changed item through its persona_settings setter and says so; applying again finds nothing left to change.
func TestTemplateSettingsDryRunThenApply(t *testing.T) {
	hub := newBatchTestHub("en", false)
	store := &platformtest.MemStore{}
	s := newBatchService(t, hub, store)

	readMainTasksQuiet := func() bool {
		t.Helper()
		rec := assistantHTTPRequest(t, s, http.MethodGet, "/api/v1/assistant", "assistant", "full", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/assistant: %d %s", rec.Code, rec.Body.String())
		}
		var view struct {
			MainTasksQuiet bool `json:"main_tasks_quiet"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		return view.MainTasksQuiet
	}

	if !readMainTasksQuiet() {
		t.Fatal("main_tasks_quiet should start on")
	}
	items := `[{"key":"assistant.main_tasks_quiet","value":false},{"key":"assistant.recent_task_chats","action":"set","value":false}]`

	code, got := callTemplateSettings(t, s, `{"dry_run":true,"settings":`+items+`}`, "full")
	if code != http.StatusOK || len(got) != 2 {
		t.Fatalf("dry run: %d %+v", code, got)
	}
	if got[0].Status != settings.TemplateStatusChange || got[0].Text == "" || got[0].Title == "" || got[0].Action != "set" {
		t.Fatalf("dry run of a change: %+v", got[0])
	}
	if got[1].Status != settings.TemplateStatusUnchanged {
		t.Fatalf("dry run of a setting already at the value: %+v", got[1])
	}
	if !readMainTasksQuiet() {
		t.Fatal("a dry run wrote the setting")
	}

	code, got = callTemplateSettings(t, s, `{"settings":`+items+`}`, "full")
	if code != http.StatusOK || got[0].Status != settings.TemplateStatusApplied || got[1].Status != settings.TemplateStatusUnchanged {
		t.Fatalf("apply: %d %+v", code, got)
	}
	if readMainTasksQuiet() {
		t.Fatal("apply did not write the setting")
	}
	if _, got = callTemplateSettings(t, s, `{"settings":`+items+`}`, "full"); got[0].Status != settings.TemplateStatusUnchanged {
		t.Fatalf("applying again: %+v", got[0])
	}
}

// Items a template may not change are answered one by one and the rest still run: a key this manager does not write,
// a setting that grants permissions or speaks for the owner (standing authorizations, outbound identity, tasks.trust,
// direction prompts), or a value or action its setter refuses.
func TestTemplateSettingsStatuses(t *testing.T) {
	hub := newBatchTestHub("en", false)
	store := &platformtest.MemStore{}
	s := newBatchService(t, hub, store)

	body := `{"dry_run":true,"settings":[
		{"key":"no.such.setting","value":1},
		{"key":"assistant.standing_authorizations","value":{}},
		{"key":"assistant.outbound_identity","value":"user"},
		{"key":"tasks.trust","action":"add","value":{"machine":"server","directory":"/tmp/project"}},
		{"key":"direction.demo.prompt","value":"override"},
		{"key":"assistant.main_tasks_quiet","value":"loud"},
		{"key":"assistant.main_tasks_quiet","action":"drop","value":true},
		{"key":"assistant.main_tasks_quiet","value":false}
	]}`
	code, got := callTemplateSettings(t, s, body, "full")
	want := []string{
		settings.TemplateStatusUnsupported,
		settings.TemplateStatusNotAllowed,
		settings.TemplateStatusNotAllowed,
		settings.TemplateStatusNotAllowed,
		settings.TemplateStatusNotAllowed,
		settings.TemplateStatusInvalid,
		settings.TemplateStatusInvalid,
		settings.TemplateStatusChange,
	}
	if code != http.StatusOK || len(got) != len(want) {
		t.Fatalf("%d %+v", code, got)
	}
	for i, status := range want {
		if got[i].Status != status {
			t.Errorf("item %d (%s): %s, want %s (%+v)", i, got[i].Key, got[i].Status, status, got[i])
		}
	}
	if got[5].Error == "" || got[6].Error == "" {
		t.Errorf("refused items say why: %+v %+v", got[5], got[6])
	}
}

// Only a device with full access applies a template; a body without settings or with too many is refused whole.
func TestTemplateSettingsRefusals(t *testing.T) {
	hub := newBatchTestHub("en", false)
	store := &platformtest.MemStore{}
	s := newBatchService(t, hub, store)

	if code, _ := callTemplateSettings(t, s, `{"settings":[{"key":"assistant.main_tasks_quiet","value":false}]}`, "answer"); code != http.StatusForbidden {
		t.Fatalf("an answer-only device: %d, want 403", code)
	}
	rec := assistantHTTPRequest(t, s, http.MethodGet, "/api/v1/assistant", "assistant", "full", "")
	var view struct {
		MainTasksQuiet bool `json:"main_tasks_quiet"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &view)
	if !view.MainTasksQuiet {
		t.Fatal("a refused request wrote the setting")
	}

	many := "[" + strings.TrimSuffix(strings.Repeat(`{"key":"assistant.main_tasks_quiet","value":true},`, settings.MaxTemplateSettings+1), ",") + "]"
	for _, bad := range []string{`{}`, `{"settings":null}`, `nope`, `{"settings":` + many + `}`} {
		if code, _ := callTemplateSettings(t, s, bad, "full"); code != http.StatusBadRequest {
			t.Fatalf("%.40s…: %d, want 400", bad, code)
		}
	}
}
