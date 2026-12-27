package jsoncut

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// stringBySwitch is String as it read every byte through one switch: what the table must not change.
func stringBySwitch(b []byte, i int) (end int, escaped, encodes bool) {
	for i++; i < len(b); i++ {
		switch b[i] {
		case '\\':
			escaped = true
			i++
		case '"':
			return i + 1, escaped, encodes
		case '<', '>', '&':
			encodes = true
		case 0xe2:
			if i+2 < len(b) && b[i+1] == 0x80 && b[i+2]&^1 == 0xa8 {
				encodes = true
			}
		}
	}
	return i, escaped, encodes
}

// A string is passed to the same end with the same findings whatever its bytes: escapes, what encoding/json escapes,
// U+2028 and U+2029 and their near misses, and a string its bytes do not close (a cut answer).
func TestStringPassesEveryByteAsTheSwitchDid(t *testing.T) {
	parts := []string{`"`, `\`, `\"`, `\\`, "<", ">", "&", "\u2028", "\u2029", "\u2027", "\xe2", "\xe2\x80", "\xe2\x81\xa8", "é", "漢", "a", " ", "\n"}
	rapid.Check(t, func(t *rapid.T) {
		body := strings.Join(rapid.SliceOfN(rapid.OneOf(rapid.SampledFrom(parts), rapid.StringN(0, 4, 12)), 0, 12).Draw(t, "parts"), "")
		b := []byte(`"` + body)
		if rapid.Bool().Draw(t, "closed") {
			b = append(b, '"', ',')
		}
		end, escaped, encodes := String(b, 0)
		wantEnd, wantEscaped, wantEncodes := stringBySwitch(b, 0)
		if end != wantEnd || escaped != wantEscaped || encodes != wantEncodes {
			t.Fatalf("String(%q) = %d %v %v, want %d %v %v", b, end, escaped, encodes, wantEnd, wantEscaped, wantEncodes)
		}
	})
}

// Every byte value stops String exactly when the switch had a case for it.
func TestStringStopsAreTheSwitchCases(t *testing.T) {
	for c := range 256 {
		want := c == '\\' || c == '"' || c == '<' || c == '>' || c == '&' || c == 0xe2
		if stringStops[c] != want {
			t.Errorf("stringStops[%#x] = %v, want %v", c, stringStops[c], want)
		}
	}
}

// Value ends where the value does, and says "as it is" exactly when encoding/json writes the same bytes again: never
// for bytes it would change, and always for the ones it would not (else every value went the slow way unnoticed).
func TestValueEndsAndSaysWhatEncodingWrites(t *testing.T) {
	var value *rapid.Generator[any]
	leaf := rapid.OneOf(
		rapid.Just[any](nil), rapid.Map(rapid.Bool(), func(b bool) any { return b }),
		rapid.Map(rapid.IntRange(-1000, 1000), func(n int) any { return n }),
		rapid.Map(rapid.SampledFrom([]string{"", "a", "a<b", "x&y", "q\"q", "back\\slash", "\u2028", "漢字", "é", " ", "]", "}"}), func(s string) any { return s }),
	)
	value = rapid.Deferred(func() *rapid.Generator[any] {
		return rapid.OneOf(leaf, leaf,
			rapid.Map(rapid.SliceOfN(value, 0, 3), func(v []any) any { return v }),
			rapid.Map(rapid.MapOfN(rapid.SampledFrom([]string{"id", "k<", "n", "名"}), value, 0, 3), func(m map[string]any) any { return m }))
	})
	rapid.Check(t, func(t *rapid.T) {
		raw, err := json.Marshal(value.Draw(t, "value"))
		if err != nil {
			t.Fatal(err)
		}
		written := raw
		if rapid.Bool().Draw(t, "spaced") {
			var spaced bytes.Buffer
			if err := json.Indent(&spaced, raw, "", " "); err != nil {
				t.Fatal(err)
			}
			written = spaced.Bytes()
		}
		if rapid.Bool().Draw(t, "unescaped") { // as a peer that does not escape HTML writes it
			written = []byte(strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\u0026`, "&").Replace(string(written)))
		}
		for _, after := range []string{",", "}", "]", " ,"} {
			b := append(append([]byte("  "), written...), after...)
			start := WS(b, 0)
			end, asIs := Value(b, start)
			if end != start+len(written) {
				t.Fatalf("Value(%q) ends at %d, want %d", b, end, start+len(written))
			}
			again, err := json.Marshal(json.RawMessage(written))
			if err != nil {
				t.Fatal(err)
			}
			if asIs != bytes.Equal(again, written) {
				t.Fatalf("Value(%q) as it is = %v, encoding/json writes %q", written, asIs, again)
			}
		}
	})
}

func TestTopLevelValueOfABodyCutShort(t *testing.T) {
	// A body cut short (the default's answer passed on as it is) has no as_of to leave out: it is hashed whole.
	for _, body := range []string{`{"`, `{"as_of`, `{"as_of"`, `{"as_of" }`, `{"as_of":`, `{"as_of":"1`, `{"a":1,"`, `{"items":`, `{"a"`, `{"\`} {
		if from, to, ok := TopLevelValue([]byte(body), "as_of"); ok {
			t.Errorf("%s: as_of at %d:%d", body, from, to)
		}
	}
}
