package pluginkit

import (
	"context"
	"strings"
	"testing"
)

// TestCheckGroupManifestMetaDescriptionRuneBoundary pins the character-count
// limit: exactly MetaDescriptionMost runes pass even when they are multibyte
// and their UTF-8 byte length exceeds the limit, while one more rune fails.
func TestCheckGroupManifestMetaDescriptionRuneBoundary(t *testing.T) {
	appendFn := func(context.Context, GroupAppend) (any, error) { return nil, nil }
	handlers := GroupHandlers{Append: appendFn}
	caps := []string{"inbox", CapGroup, CapMeta}

	runeExact := strings.Repeat("界", MetaDescriptionMost)
	runeOver := strings.Repeat("界", MetaDescriptionMost+1)
	asciiExact := strings.Repeat("a", MetaDescriptionMost)
	asciiOver := strings.Repeat("a", MetaDescriptionMost+1)

	cases := []struct {
		name string
		desc string
		want string // "" means valid
	}{
		{"exact rune count multibyte", runeExact, ""},
		{"one rune over multibyte", runeOver, "longer than"},
		{"exact rune count ascii", asciiExact, ""},
		{"one rune over ascii", asciiOver, "longer than"},
		{"padding spaces trimmed", "  " + runeExact + "\n", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			desc := tc.desc
			err := CheckGroupManifest(groupManifest(caps, &desc), "src", handlers)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("expected valid at %d runes, got %v", len([]rune(strings.TrimSpace(tc.desc))), err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}
