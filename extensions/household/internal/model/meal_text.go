package model

import (
	"embed"
	"encoding/json"
	"strings"
)

//go:embed meal_messages/*.json
var mealFiles embed.FS

var mealCatalog = func() map[string]map[string]string {
	byLocale := map[string]map[string]string{}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		raw, err := mealFiles.ReadFile("meal_messages/" + lang + ".json")
		var entries map[string]string
		if err != nil || json.Unmarshal(raw, &entries) != nil {
			panic("invalid meal message catalog")
		}
		byLocale[lang] = entries
	}
	return byLocale
}()

// MealProblem preserves a stable reason through the domain error wrapper
// until the extension can choose the owner's language.
type MealProblem string

func (p MealProblem) Error() string { return MealText("en", string(p)) }

func MealText(locale, key string, pairs ...string) string {
	lang := "en"
	switch strings.ToLower(strings.Split(strings.ReplaceAll(locale, "_", "-"), "-")[0]) {
	case "", "zh":
		lang = "zh-Hans"
	case "ja":
		lang = "ja"
	}
	text := mealCatalog[lang][key]
	if text == "" {
		text = mealCatalog[lang]["unavailable"]
	}
	if len(pairs) == 0 {
		return text
	}
	// Apply replacements in one pass. A placeholder inside an item name
	// must remain part of that name.
	return strings.NewReplacer(pairs...).Replace(text)
}
