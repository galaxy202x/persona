package main

import (
	"bytes"
	"encoding/json"
)

// packagedManifest removes source-only metadata that older hubs reject.
func packagedManifest(raw []byte) []byte {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		panic(err)
	}
	delete(fields, "tags")
	delete(fields, "replaces")
	delete(fields, "icon")
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	if err := enc.Encode(fields); err != nil {
		panic(err)
	}
	return buf.Bytes()
}
