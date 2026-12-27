package model

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestMealLocalesCoverEveryPlaceholderAndReason(t *testing.T) {
	keys := regexp.MustCompile(`\{[a-z]+\}`)
	english := mealCatalog["en"]
	if len(english) < 20 {
		t.Fatal("missing English meal messages")
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		if len(mealCatalog[lang]) != len(english) {
			t.Fatal(lang, len(mealCatalog[lang]))
		}
		for key, source := range english {
			translated := mealCatalog[lang][key]
			fields := keys.FindAllString(source, -1)
			other := keys.FindAllString(translated, -1)
			slices.Sort(fields)
			slices.Sort(other)
			if strings.TrimSpace(translated) == "" || !slices.Equal(fields, other) {
				t.Fatal(lang, key, fields, other)
			}
			if MealText(lang, key) != translated {
				t.Fatal(lang, key)
			}
		}
	}
	if MealText("", "stale_plan") != MealText("zh-Hans", "stale_plan") || MealText("en-GB", "stale_plan") != MealText("en", "stale_plan") {
		t.Fatal("host locale defaults")
	}
}
