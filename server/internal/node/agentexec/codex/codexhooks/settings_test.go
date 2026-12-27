package codexhooks

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestEditSettingsSkipsIdenticalSerialization(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hooks.json")
	original := []byte("{\n  \"hooks\": {\n    \"SessionStart\": []\n  }\n}\n")
	if err := os.WriteFile(path, original, 0o640); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := EditSettings(path, true, func(top *JSONObject) (bool, error) {
		// Simulate a callback that marks its work done even though the ordered
		// document and every raw JSON value are unchanged.
		return true, nil
	})
	if err != nil || changed {
		t.Fatalf("EditSettings = %v, %v; want false, nil", changed, err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !before.ModTime().Equal(after.ModTime()) || !os.SameFile(before, after) {
		t.Fatalf("identical output replaced the file: before=%v after=%v same_file=%v",
			before.ModTime(), after.ModTime(), os.SameFile(before, after))
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, original) {
		t.Fatal("original bytes changed")
	}
	backups, err := filepath.Glob(path + ".persona-bak-*")
	if err != nil {
		t.Fatal(err)
	}
	if len(backups) != 0 {
		t.Fatalf("backups created for identical output: %v", backups)
	}
}

func TestJSONObjectDuplicateKeysLastWinsAndNoShadowing(t *testing.T) {
	t.Parallel()

	raw := []byte(`{"hooks": {}, "theme": "dark", "hooks": {"Stop": [{"hooks": []}]}}`)
	var obj JSONObject
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if len(obj) != 2 {
		t.Fatalf("expected 2 deduplicated members, got %d: %+v", len(obj), obj)
	}
	got, ok := obj.Get("hooks")
	if !ok || !bytes.Contains(got, []byte(`"Stop"`)) {
		t.Fatalf("Get(hooks) = %s (ok=%v), want last value containing Stop", string(got), ok)
	}

	obj.Set("hooks", json.RawMessage(`{"SessionStart":[]}`))
	out, err := MarshalPlain(obj)
	if err != nil {
		t.Fatalf("MarshalPlain: %v", err)
	}
	if count := bytes.Count(out, []byte(`"hooks"`)); count != 1 {
		t.Fatalf("expected single hooks key after Set, got %d in %s", count, string(out))
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("output invalid JSON: %v", err)
	}
	if !bytes.Contains(decoded["hooks"], []byte(`"SessionStart"`)) {
		t.Fatalf("decoded hooks = %s, want SessionStart", string(decoded["hooks"]))
	}

	// Manually constructed duplicate members must also resolve last-wins in Get and collapse in Set.
	manual := JSONObject{
		{Key: "a", Val: json.RawMessage(`1`)},
		{Key: "b", Val: json.RawMessage(`2`)},
		{Key: "a", Val: json.RawMessage(`3`)},
	}
	if v, ok := manual.Get("a"); !ok || string(v) != "3" {
		t.Fatalf("manual Get(a) = %s (ok=%v), want 3", string(v), ok)
	}
	manual.Set("a", 4)
	if len(manual) != 2 {
		t.Fatalf("manual Set left duplicate entries: %+v", manual)
	}
	if v, ok := manual.Get("a"); !ok || string(v) != "4" {
		t.Fatalf("manual Get(a) after Set = %s (ok=%v), want 4", string(v), ok)
	}
}

func TestJSONObjectDirectUnmarshalRejectsMalformedAndTrailing(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		in   string
	}{
		{"unclosed empty object", `{`},
		{"unclosed object", `{"a":1`},
		{"trailing token", `{"a":1} {"b":2}`},
		{"trailing garbage", `{"a":1} garbage`},
		{"not an object", `[1,2]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var obj JSONObject
			if err := obj.UnmarshalJSON([]byte(tc.in)); err == nil {
				t.Fatalf("UnmarshalJSON(%q) succeeded, want error", tc.in)
			}
		})
	}
}

func TestIndentOfCRLFBlankLines(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want string
	}{
		{"indented blank CRLF line before 4-space member", "{\r\n  \r\n    \"hooks\": {}\r\n}\r\n", "    "},
		{"indented blank CRLF line before tab member", "{\r\n  \r\n\t\"hooks\": {}\r\n}\r\n", "\t"},
		{"LF blank line before 4-space member", "{\n  \n    \"hooks\": {}\n}\n", "    "},
		{"single-line compact object defaults to two spaces", `{"hooks":{}}`, "  "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IndentOf([]byte(tc.in)); got != tc.want {
				t.Fatalf("IndentOf(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRapidJSONObjectMatchesMapSemantics(t *testing.T) {
	t.Parallel()

	keys := []string{"hooks", "theme", "model", "extra"}
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 8).Draw(rt, "n")
		var buf bytes.Buffer
		buf.WriteByte('{')
		want := map[string]int{}
		for i := 0; i < n; i++ {
			if i > 0 {
				buf.WriteByte(',')
			}
			k := rapid.SampledFrom(keys).Draw(rt, "k")
			v := rapid.IntRange(0, 100).Draw(rt, "v")
			want[k] = v
			kb, _ := json.Marshal(k)
			vb, _ := json.Marshal(v)
			buf.Write(kb)
			buf.WriteByte(':')
			buf.Write(vb)
		}
		buf.WriteByte('}')

		var obj JSONObject
		if err := json.Unmarshal(buf.Bytes(), &obj); err != nil {
			rt.Fatalf("Unmarshal(%s): %v", buf.String(), err)
		}
		if len(obj) != len(want) {
			rt.Fatalf("len(obj)=%d, want %d for %s", len(obj), len(want), buf.String())
		}
		for k, wv := range want {
			raw, ok := obj.Get(k)
			if !ok {
				rt.Fatalf("missing key %q in %+v", k, obj)
			}
			var got int
			if err := json.Unmarshal(raw, &got); err != nil || got != wv {
				rt.Fatalf("Get(%q)=%s, want %d", k, string(raw), wv)
			}
		}
		// Updating a key must produce a single occurrence matching map semantics.
		setKey := rapid.SampledFrom(keys).Draw(rt, "setKey")
		setVal := rapid.IntRange(101, 200).Draw(rt, "setVal")
		obj.Set(setKey, setVal)
		want[setKey] = setVal
		out, err := MarshalPlain(obj)
		if err != nil {
			rt.Fatalf("MarshalPlain: %v", err)
		}
		if strings.Count(string(out), `"`+setKey+`":`) != 1 {
			rt.Fatalf("expected 1 occurrence of %q in %s", setKey, string(out))
		}
		var roundTrip map[string]int
		if err := json.Unmarshal(out, &roundTrip); err != nil {
			rt.Fatalf("round-trip unmarshal: %v", err)
		}
		if len(roundTrip) != len(want) {
			rt.Fatalf("roundTrip len=%d, want %d", len(roundTrip), len(want))
		}
		for k, wv := range want {
			if roundTrip[k] != wv {
				rt.Fatalf("roundTrip[%q]=%d, want %d", k, roundTrip[k], wv)
			}
		}
	})
}

func TestEditSettingsPreservesCRLFAndSkipsIdenticalCRLFRewrite(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "hooks.json")
	original := []byte("{\r\n  \"hooks\": {\r\n    \"SessionStart\": []\r\n  }\r\n}\r\n")
	if err := os.WriteFile(path, original, 0o640); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	// No-op edit claiming changed=true must not rewrite or create a backup for CRLF files.
	changed, err := EditSettings(path, true, func(top *JSONObject) (bool, error) {
		return true, nil
	})
	if err != nil || changed {
		t.Fatalf("no-op CRLF EditSettings = %v, %v; want false, nil", changed, err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatalf("no-op CRLF edit replaced the file")
	}
	if backups, err := filepath.Glob(path + ".persona-bak-*"); err != nil || len(backups) != 0 {
		t.Fatalf("unexpected backups for no-op CRLF edit: %v (err=%v)", backups, err)
	}

	// Real edit must preserve CRLF endings and indentation.
	changed, err = EditSettings(path, true, func(top *JSONObject) (bool, error) {
		top.Set("theme", "dark")
		return true, nil
	})
	if err != nil || !changed {
		t.Fatalf("CRLF EditSettings = %v, %v; want true, nil", changed, err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "{\r\n  \"hooks\": {\r\n    \"SessionStart\": []\r\n  },\r\n  \"theme\": \"dark\"\r\n}\r\n"
	if string(got) != want {
		t.Fatalf("CRLF EditSettings wrote %q, want %q", string(got), want)
	}
}

func TestEditSettingsHandlesUTF8BOM(t *testing.T) {
	t.Parallel()

	t.Run("object with BOM and CRLF", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "settings.json")
		original := append([]byte{0xef, 0xbb, 0xbf}, []byte("{\r\n    \"theme\": \"dark\"\r\n}\r\n")...)
		if err := os.WriteFile(path, original, 0o640); err != nil {
			t.Fatal(err)
		}
		changed, err := EditSettings(path, true, func(top *JSONObject) (bool, error) {
			top.Set("hooks", map[string]any{})
			return true, nil
		})
		if err != nil || !changed {
			t.Fatalf("BOM EditSettings = %v, %v; want true, nil", changed, err)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.HasPrefix(got, []byte{0xef, 0xbb, 0xbf}) {
			t.Fatalf("output retained UTF-8 BOM: %q", string(got))
		}
		want := "{\r\n    \"theme\": \"dark\",\r\n    \"hooks\": {}\r\n}\r\n"
		if string(got) != want {
			t.Fatalf("BOM EditSettings wrote %q, want %q", string(got), want)
		}
		var parsed map[string]any
		if err := json.Unmarshal(got, &parsed); err != nil {
			t.Fatalf("written JSON failed json.Unmarshal: %v", err)
		}
	})

	t.Run("BOM-only empty file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "hooks.json")
		if err := os.WriteFile(path, []byte{0xef, 0xbb, 0xbf}, 0o640); err != nil {
			t.Fatal(err)
		}
		changed, err := EditSettings(path, true, func(top *JSONObject) (bool, error) {
			top.Set("hooks", map[string]any{})
			return true, nil
		})
		if err != nil || !changed {
			t.Fatalf("BOM-only EditSettings = %v, %v; want true, nil", changed, err)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		want := "{\n  \"hooks\": {}\n}\n"
		if string(got) != want {
			t.Fatalf("BOM-only EditSettings wrote %q, want %q", string(got), want)
		}
	})

	t.Run("IndentOf strips BOM before inspecting first indented line", func(t *testing.T) {
		in := append([]byte{0xef, 0xbb, 0xbf}, []byte("\t{\"hooks\": {}}\n")...)
		if got := IndentOf(in); got != "\t" {
			t.Fatalf("IndentOf(BOM+tab) = %q, want %q", got, "\t")
		}
	})
}

func TestJSONObjectEmptyRawMessageNormalizesToNull(t *testing.T) {
	t.Parallel()

	var obj JSONObject
	obj.Set("nilRaw", json.RawMessage(nil))
	obj.Set("emptyRaw", json.RawMessage{})
	obj.Set("spaceRaw", json.RawMessage(" \t\n "))
	obj = append(obj, Member{Key: "directEmpty"})

	for _, k := range []string{"nilRaw", "emptyRaw", "spaceRaw"} {
		v, ok := obj.Get(k)
		if !ok || string(v) != "null" {
			t.Fatalf("Get(%q) = %q (ok=%v), want null", k, string(v), ok)
		}
	}

	out, err := MarshalPlain(obj)
	if err != nil {
		t.Fatalf("MarshalPlain: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("MarshalPlain emitted invalid JSON %q: %v", string(out), err)
	}
	for _, k := range []string{"nilRaw", "emptyRaw", "spaceRaw", "directEmpty"} {
		if val, exists := decoded[k]; !exists || val != nil {
			t.Fatalf("decoded[%q] = %#v (exists=%v), want nil", k, val, exists)
		}
	}
}

func TestRapidEditSettingsLineEndingsAndBOM(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		useBOM := rapid.Bool().Draw(rt, "useBOM")
		useCRLF := rapid.Bool().Draw(rt, "useCRLF")
		trailingNL := rapid.Bool().Draw(rt, "trailingNL")
		indent := rapid.SampledFrom([]string{"  ", "    ", "\t"}).Draw(rt, "indent")
		val := rapid.StringMatching(`[a-z0-9_-]{1,12}`).Draw(rt, "val")

		eol := "\n"
		if useCRLF {
			eol = "\r\n"
		}
		raw := "{" + eol + indent + `"existing": "keep"` + eol + "}"
		if trailingNL {
			raw += eol
		}
		var orig []byte
		if useBOM {
			orig = append(orig, 0xef, 0xbb, 0xbf)
		}
		orig = append(orig, raw...)

		path := filepath.Join(t.TempDir(), "hooks.json")
		if err := os.WriteFile(path, orig, 0o600); err != nil {
			rt.Fatal(err)
		}

		// When there is no BOM, a no-op edit must leave the file untouched.
		if !useBOM {
			changed, err := EditSettings(path, true, func(top *JSONObject) (bool, error) {
				return true, nil
			})
			if err != nil || changed {
				rt.Fatalf("no-op edit (crlf=%v trailing=%v) = %v, %v; want false, nil", useCRLF, trailingNL, changed, err)
			}
		}

		changed, err := EditSettings(path, true, func(top *JSONObject) (bool, error) {
			top.Set("added", val)
			return true, nil
		})
		if err != nil || !changed {
			rt.Fatalf("EditSettings(bom=%v crlf=%v) = %v, %v; want true, nil", useBOM, useCRLF, changed, err)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			rt.Fatal(err)
		}
		if bytes.HasPrefix(got, []byte{0xef, 0xbb, 0xbf}) {
			rt.Fatalf("output retained BOM")
		}
		var decoded map[string]string
		if err := json.Unmarshal(got, &decoded); err != nil {
			rt.Fatalf("invalid output JSON %q: %v", string(got), err)
		}
		if decoded["existing"] != "keep" || decoded["added"] != val {
			rt.Fatalf("decoded = %+v, want existing=keep added=%q", decoded, val)
		}
		if useCRLF {
			// Every LF must be preceded by CR, and no doubled CR.
			withoutCRLF := bytes.ReplaceAll(got, []byte("\r\n"), nil)
			if bytes.ContainsAny(withoutCRLF, "\r\n") {
				rt.Fatalf("mixed line endings in CRLF output: %q", string(got))
			}
		} else if bytes.Contains(got, []byte("\r")) {
			rt.Fatalf("unexpected CR in LF output: %q", string(got))
		}
		if trailingNL != bytes.HasSuffix(got, []byte(eol)) {
			rt.Fatalf("trailing newline mismatch: trailingNL=%v got=%q", trailingNL, string(got))
		}
	})
}
