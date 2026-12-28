//persona:layer library
package main

import (
	_ "embed"
	"encoding/json"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = packagedManifest(authorManifest)

// version is read from the embedded manifest so release tooling only bumps one file.
var version = func() string {
	var m struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		panic("hub-backup: invalid embedded persona-extension.json")
	}
	return m.Version
}()

func packagedManifest(raw []byte) []byte {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		panic("hub-backup: invalid embedded persona-extension.json")
	}
	delete(fields, "tags")
	delete(fields, "replaces")
	delete(fields, "icon")
	out, err := json.Marshal(fields)
	if err != nil {
		panic("hub-backup: cannot marshal packaged manifest")
	}
	return out
}
