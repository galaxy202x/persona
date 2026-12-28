package transcript

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestActivityKeyKnownMaps(t *testing.T) {
	if len(activityPhrases) < 20 || len(activityVerbs) < 10 {
		t.Fatalf("unexpectedly small activity maps: phrases=%d verbs=%d", len(activityPhrases), len(activityVerbs))
	}
	seenKeys := map[string]bool{}
	seenValues := map[string]bool{}
	checked := 0
	for phrase, wantKey := range activityPhrases {
		checked++
		if wantKey == "" || seenValues[wantKey] {
			t.Errorf("activityPhrases[%q] key %q empty or duplicated", phrase, wantKey)
		}
		seenKeys[phrase] = true
		seenValues[wantKey] = true
		key, verb := ActivityKey(phrase)
		if key != wantKey || verb {
			t.Errorf("ActivityKey(%q) = (%q, %v), want (%q, false)", phrase, key, verb, wantKey)
		}
	}
	for phrase, wantKey := range activityVerbs {
		checked++
		if wantKey == "" || seenValues[wantKey] {
			t.Errorf("activityVerbs[%q] key %q empty or duplicated", phrase, wantKey)
		}
		if seenKeys[phrase] {
			t.Errorf("activity phrase %q is both a phrase and a verb", phrase)
		}
		seenKeys[phrase] = true
		seenValues[wantKey] = true
		key, verb := ActivityKey(phrase)
		if key != wantKey || !verb {
			t.Errorf("ActivityKey(%q) = (%q, %v), want (%q, true)", phrase, key, verb, wantKey)
		}
	}
	if checked != len(activityPhrases)+len(activityVerbs) || checked == 0 {
		t.Fatalf("checked %d activity entries", checked)
	}
	if len(seenKeys) != checked || len(seenValues) != checked {
		t.Fatalf("activity entries not unique: checked=%d keys=%d values=%d", checked, len(seenKeys), len(seenValues))
	}
	for _, unknown := range []string{"", " ", "在跑测试 ", "在跑测试\n", " 在跑测试", "act_test", "unknown", "在跑测试中"} {
		if key, verb := ActivityKey(unknown); key != "" || verb {
			t.Errorf("ActivityKey(%q) = (%q, %v), want empty", unknown, key, verb)
		}
	}
}

func TestActivityKeysExistInLocaleCatalogs(t *testing.T) {
	langs := []string{"en", "zh-Hans", "ja"}
	checked := 0
	for _, lang := range langs {
		path := filepath.Join("..", "i18n", "locales", lang, "hub-transcript_text.json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		var catalog map[string]string
		if err := json.Unmarshal(raw, &catalog); err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, key := range activityPhrases {
			if catalog[key] == "" {
				t.Errorf("%s catalog missing phrase key %q", lang, key)
				continue
			}
			checked++
		}
		for _, key := range activityVerbs {
			if catalog[key] == "" {
				t.Errorf("%s catalog missing verb key %q", lang, key)
			} else {
				checked++
			}
			if catalog[key+"_what"] == "" {
				t.Errorf("%s catalog missing verb what key %q", lang, key+"_what")
			} else {
				checked++
			}
		}
	}
	want := len(langs) * (len(activityPhrases) + 2*len(activityVerbs))
	if checked != want || checked == 0 {
		t.Fatalf("checked %d catalog keys, want %d", checked, want)
	}
}
