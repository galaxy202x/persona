package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = packagedManifest(authorManifest)

type manifestMetadata struct {
	ID      string
	Version string
}

var about = mustManifestMetadata(manifest)

func packagedManifest(raw []byte) []byte {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		panic("invalid embedded persona-extension.json: expected JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			panic(fmt.Errorf("invalid embedded persona-extension.json: %w", err))
		}
		key, ok := token.(string)
		if !ok {
			panic("invalid embedded persona-extension.json: expected field name")
		}
		if _, exists := fields[key]; exists {
			panic(fmt.Errorf("invalid embedded persona-extension.json: duplicate field %q", key))
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			panic(fmt.Errorf("invalid embedded persona-extension.json: %w", err))
		}
		fields[key] = value
	}
	if token, err = decoder.Token(); err != nil || token != json.Delim('}') {
		panic("invalid embedded persona-extension.json: expected object end")
	}
	if _, err := decoder.Token(); err != io.EOF {
		panic("invalid embedded persona-extension.json: trailing JSON data")
	}
	delete(fields, "tags")
	delete(fields, "replaces")
	delete(fields, "icon")
	out, err := json.Marshal(fields)
	if err != nil {
		panic(fmt.Errorf("cannot marshal packaged manifest: %w", err))
	}
	return out
}

func parseManifestMetadata(raw []byte) (manifestMetadata, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return manifestMetadata{}, fmt.Errorf("manifest must be a JSON object")
	}
	rawID, okID := fields["id"]
	rawVersion, okVersion := fields["version"]
	if !okID || !okVersion ||
		bytes.Equal(bytes.TrimSpace(rawID), []byte("null")) ||
		bytes.Equal(bytes.TrimSpace(rawVersion), []byte("null")) {
		return manifestMetadata{}, fmt.Errorf("embedded manifest requires non-empty id and version")
	}
	var id, version string
	if err := json.Unmarshal(rawID, &id); err != nil {
		return manifestMetadata{}, fmt.Errorf("invalid manifest id: %w", err)
	}
	if err := json.Unmarshal(rawVersion, &version); err != nil {
		return manifestMetadata{}, fmt.Errorf("invalid manifest version: %w", err)
	}
	if trimmed := strings.TrimSpace(id); trimmed == "" || trimmed != id {
		return manifestMetadata{}, fmt.Errorf("embedded manifest requires non-empty id")
	}
	if trimmed := strings.TrimSpace(version); trimmed == "" || trimmed != version {
		return manifestMetadata{}, fmt.Errorf("embedded manifest requires non-empty version")
	}
	return manifestMetadata{ID: id, Version: version}, nil
}

func mustManifestMetadata(raw []byte) manifestMetadata {
	meta, err := parseManifestMetadata(raw)
	if err != nil {
		panic(fmt.Errorf("invalid embedded persona-extension.json: %w", err))
	}
	return meta
}
