package assistant

import "testing"

func TestCategoriesHelpers(t *testing.T) {
	if val, ok := CategoriesValue(nil); !ok || val != "" {
		t.Fatalf("empty = (%q, %v), want (\"\", true)", val, ok)
	}
	if val, ok := CategoriesValue([]string{"finance", "health", "finance"}); !ok || val != "finance,health" {
		t.Fatalf("normalized = (%q, %v), want (\"finance,health\", true)", val, ok)
	}
	if _, ok := CategoriesValue([]string{"BAD"}); ok {
		t.Fatal("invalid token accepted")
	}
	if val, ok := CategoriesFromEnv([]string{"A=1", "PERSONA_CATEGORIES=health"}); !ok || val != "health" {
		t.Fatalf("from env = (%q, %v), want (\"health\", true)", val, ok)
	}
	if _, ok := CategoriesFromEnv([]string{"A=1"}); ok {
		t.Fatal("absent PERSONA_CATEGORIES reported known")
	}
	if CategoriesStricter("", false, "health", true) {
		t.Fatal("unknown -> health must not be stricter (fail-closed)")
	}
	if !CategoriesStricter("", true, "health", true) {
		t.Fatal("general -> health must be stricter")
	}
	if CategoriesStricter("health", true, "health", true) {
		t.Fatal("health -> health must not be stricter")
	}
}
