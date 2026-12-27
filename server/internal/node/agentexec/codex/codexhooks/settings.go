package codexhooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var utf8BOM = []byte{0xef, 0xbb, 0xbf}

// SameGroups says whether two lists of groups are the same JSON, whatever their whitespace.
func SameGroups(a, b []json.RawMessage) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		var x, y bytes.Buffer
		if json.Compact(&x, a[i]) != nil || json.Compact(&y, b[i]) != nil || !bytes.Equal(x.Bytes(), y.Bytes()) {
			return false
		}
	}
	return true
}

// EditSettings reads the settings file at path, lets edit change its top-level object, and writes it back when edit
// says it changed something: a copy of the old file first, then a temporary file in the same directory renamed over
// it. path is the real file (settingsFile follows a symlink, as dotfile managers make). create: a missing file is started as {}.
func EditSettings(path string, create bool, edit func(top *JSONObject) (bool, error)) (bool, error) {
	orig, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if !create {
			return false, nil
		}
		orig = nil
	case err != nil:
		return false, err
	}
	trimmed := bytes.TrimPrefix(orig, utf8BOM)
	var top JSONObject
	if len(bytes.TrimSpace(trimmed)) > 0 {
		if err := json.Unmarshal(trimmed, &top); err != nil {
			return false, fmt.Errorf("not a JSON object, left alone: %w", err)
		}
	}
	changed, err := edit(&top)
	if err != nil || !changed {
		return false, err
	}
	body, err := MarshalPlain(top)
	if err != nil {
		return false, err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, body, "", IndentOf(trimmed)); err != nil {
		return false, err
	}
	if len(trimmed) == 0 || bytes.HasSuffix(trimmed, []byte("\n")) {
		out.WriteByte('\n')
	}
	final := out.Bytes()
	if bytes.Contains(trimmed, []byte("\r\n")) {
		final = bytes.ReplaceAll(final, []byte("\n"), []byte("\r\n"))
	}
	// An edit callback can report a change after normalising a value without changing
	// the document that will actually be written. Avoid a backup and atomic rename in
	// that case too: readers watch the file's identity and replacement is a change even
	// when its bytes are identical.
	if bytes.Equal(final, orig) {
		return false, nil
	}
	mode := os.FileMode(0o600)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	if len(orig) > 0 {
		bak := path + ".persona-bak-" + time.Now().UTC().Format("20060102T150405Z")
		if err := os.WriteFile(bak, orig, mode); err != nil {
			return false, fmt.Errorf("backup: %w", err)
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".settings-persona-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(final); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	return true, os.Rename(tmp.Name(), path)
}

// IndentOf is the file's own indent unit (its first indented line), two spaces when it has none.
func IndentOf(b []byte) string {
	b = bytes.TrimPrefix(b, utf8BOM)
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSuffix(line, "\r")
		trimmed := strings.TrimLeft(line, " \t")
		if trimmed != "" && len(trimmed) < len(line) {
			return line[:len(line)-len(trimmed)]
		}
	}
	return "  "
}

// MarshalPlain encodes v without escaping <, > and & (commands have && and redirects), as Claude Code writes them.
func MarshalPlain(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// JSONObject is a JSON object that keeps its members in the order the file had them (a Go map would sort them).
type JSONObject []Member

// Member is one key/value pair of a JSONObject, in file order.
type Member = member

type member struct {
	Key string
	Val json.RawMessage
}

func (o *JSONObject) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil {
		return err
	} else if d, ok := t.(json.Delim); !ok || d != '{' {
		return errors.New("not an object")
	}
	*o = (*o)[:0]
	index := map[string]int{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := kt.(string)
		if !ok {
			return errors.New("object key is not a string")
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return err
		}
		if idx, dup := index[key]; dup {
			(*o)[idx].Val = v
		} else {
			index[key] = len(*o)
			*o = append(*o, Member{Key: key, Val: v})
		}
	}
	if t, err := dec.Token(); err != nil {
		return err
	} else if d, ok := t.(json.Delim); !ok || d != '}' {
		return errors.New("unclosed object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing data after object")
	}
	return nil
}

func (o JSONObject) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, err := MarshalPlain(m.Key)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		if len(bytes.TrimSpace(m.Val)) == 0 {
			b.WriteString("null")
		} else {
			b.Write(m.Val)
		}
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// Get returns the raw value of key (last-wins if a caller built duplicate members).
func (o JSONObject) Get(key string) (json.RawMessage, bool) {
	for i := len(o) - 1; i >= 0; i-- {
		if o[i].Key == key {
			return o[i].Val, true
		}
	}
	return nil, false
}

// Set replaces the member in place (collapsing any duplicate keys), or appends it.
func (o *JSONObject) Set(key string, val any) {
	var raw json.RawMessage
	switch v := val.(type) {
	case json.RawMessage:
		if len(bytes.TrimSpace(v)) == 0 {
			raw = json.RawMessage("null")
		} else {
			raw = v
		}
	default:
		b, err := MarshalPlain(val)
		if err != nil {
			return
		}
		raw = b
	}
	first := -1
	out := (*o)[:0]
	for _, m := range *o {
		if m.Key == key {
			if first < 0 {
				first = len(out)
				out = append(out, Member{Key: key, Val: raw})
			}
			continue
		}
		out = append(out, m)
	}
	if first < 0 {
		out = append(out, Member{Key: key, Val: raw})
	}
	*o = out
}

// Remove drops the member with key.
func (o *JSONObject) Remove(key string) {
	out := (*o)[:0]
	for _, m := range *o {
		if m.Key != key {
			out = append(out, m)
		}
	}
	*o = out
}

// Groups is the list of matcher groups of one event; none when the event is not there.
func (o JSONObject) Groups(event string) ([]json.RawMessage, error) {
	raw, ok := o.Get(event)
	if !ok {
		return nil, nil
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("hooks.%s is not a list, left alone", event)
	}
	return list, nil
}

// HooksMember is the settings' "hooks" object; nil (and no error) when it is not there and create is false.
func HooksMember(top *JSONObject, create bool) (*JSONObject, error) {
	raw, ok := top.Get("hooks")
	if !ok || string(bytes.TrimSpace(raw)) == "null" {
		if !create {
			return nil, nil
		}
		return &JSONObject{}, nil
	}
	var hooks JSONObject
	if err := json.Unmarshal(raw, &hooks); err != nil {
		return nil, fmt.Errorf(`"hooks" is not an object, left alone: %w`, err)
	}
	return &hooks, nil
}
