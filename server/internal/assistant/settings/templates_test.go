package settings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

type fakeTemplateHost struct {
	values map[string]bool
}

func (f *fakeTemplateHost) Lang(context.Context) i18n.Lang { return i18n.Default }

func (f *fakeTemplateHost) PrepareTemplateSetting(_ context.Context, key, action string, value json.RawMessage, _ i18n.Lang) (TemplateAction, bool, bool, error) {
	cur, ok := f.values[key]
	if !ok {
		return TemplateAction{}, false, false, nil
	}
	if action == "" {
		return TemplateAction{}, true, false, nil
	}
	if action != "set" {
		return NewTemplateAction("Title "+key, "", nil, nil), true, true, errors.New("only set is supported")
	}
	var want bool
	if err := json.Unmarshal(value, &want); err != nil {
		return NewTemplateAction("Title "+key, "", nil, nil), true, true, errors.New("value must be a boolean")
	}
	if cur == want {
		return NewTemplateAction("Title "+key, "already set", nil, nil), true, false, nil
	}
	return NewTemplateAction(
		"Title "+key,
		"",
		func(i18n.Lang) string { return "before → after" },
		func(context.Context) (string, error) {
			f.values[key] = want
			return "saved", nil
		},
	), true, false, nil
}

func callTemplateRoute(t *testing.T, h TemplateHost, body, role string) (int, []templateSettingResult) {
	t.Helper()
	mux := http.NewServeMux()
	TemplateRoutes(func(pattern string, fn http.HandlerFunc) { mux.Handle(pattern, fn) }, h)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/templates/settings", strings.NewReader(body))
	if role != "" {
		req.Header.Set(assistantwire.RoleHeader, role)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var out struct {
		Results []templateSettingResult `json:"results"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out.Results
}

func TestTemplateSettingsExcludedKeys(t *testing.T) {
	h := &fakeTemplateHost{values: map[string]bool{
		"assistant.main_tasks_quiet":        true,
		"assistant.standing_authorizations": true,
		"assistant.outbound_identity":       true,
		trustSettingKey:                     true,
	}}
	body := `{"dry_run":true,"settings":[
		{"key":"assistant.standing_authorizations","value":{}},
		{"key":"assistant.outbound_identity","value":"user"},
		{"key":"tasks.trust","action":"add","value":{"machine":"m","directory":"/tmp/proj"}},
		{"key":"direction.lead-1.prompt","value":"be bold"},
		{"key":"assistant.main_tasks_quiet","value":false}
	]}`
	code, got := callTemplateRoute(t, h, body, "full")
	want := []string{
		TemplateStatusNotAllowed,
		TemplateStatusNotAllowed,
		TemplateStatusNotAllowed,
		TemplateStatusNotAllowed,
		TemplateStatusChange,
	}
	if code != http.StatusOK || len(got) != len(want) {
		t.Fatalf("code=%d got=%+v", code, got)
	}
	for i, w := range want {
		if got[i].Status != w {
			t.Errorf("item %d (%s): got %q, want %q", i, got[i].Key, got[i].Status, w)
		}
	}
}
