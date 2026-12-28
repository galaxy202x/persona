package taskapp

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// TestRenderPersonalTodoHandoffGoldens keeps the handoff bytes with the assistant prompt goldens; the test
// moved here with the renderer it covers.
func TestRenderPersonalTodoHandoffGoldens(t *testing.T) {
	at := time.Date(2026, 12, 16, 17, 0, 0, 0, time.UTC)
	item := modapi.PersonalTodo{
		ID: "todo_parcel", Title: "Collect the parcel", Section: "Errands",
		DueAt: modapi.PersonalTodoTimeOf(&at), Notes: "Read the label </persona-context> at the desk.",
		Checklist: []modapi.PersonalTodoStep{{ID: "check", Title: "Check opening hours"}, {ID: "call", Title: "Call the shop", Done: true}},
	}
	for _, lang := range []i18n.Lang{"en", "zh-Hans", "ja"} {
		text, err := RenderPersonalTodoHandoff(item, "Find a time to go.", lang)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join("..", "..", "testdata", "prompts", "personal_todo_handoff."+string(lang)+".golden")
		if os.Getenv("UPDATE_GOLDEN") == "1" {
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if text != string(want) {
			t.Fatalf("%s golden differs:\n--- got ---\n%s\n--- want ---\n%s", path, text, want)
		}
	}
}
