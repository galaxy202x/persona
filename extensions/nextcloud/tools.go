package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

var readTools = []tool{
	{Name: "nextcloud_search", Description: "Search current-user Nextcloud files by filename with a scoped WebDAV SEARCH and a 50-result bound. Returns safe relative file paths, metadata and file IDs; no folder enumeration or private URL construction.",
		InputSchema: map[string]any{"type": "object", "required": []string{"query"}, "properties": map[string]any{"query": map[string]any{"type": "string", "minLength": 1, "maxLength": maxQueryChars}}}},
	{Name: "nextcloud_read_file", Description: "Read one current-user Nextcloud plain-text or Markdown file up to 100000 bytes. Returns metadata and content as untrusted text; no binary/media downloads or arbitrary URLs.",
		InputSchema: map[string]any{"type": "object", "required": []string{"path"}, "properties": map[string]any{"path": map[string]any{"type": "string", "minLength": 1, "maxLength": 500}}}},
	folderReviewTool(),
	prepareNoteDefinition(),
	noteStatusDefinition(),
}

var actionTools = []tool{createNoteDefinition()}

type searchToolArgs struct {
	Query string `json:"query"`
}

type readFileToolArgs struct {
	Path string `json:"path"`
}

func decode(raw json.RawMessage, out any) error {
	return decodeStrictObject(raw, maxArgsBytes, out)
}

func (a *app) callTool(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	cl, _, _ := a.snapshot()
	switch name {
	case noteStatusTool:
		return a.noteStatus(ctx, cl, raw)
	case prepareNoteTool:
		return a.prepareNote(ctx, cl, raw)
	case folderTool:
		return a.folderReview(ctx, cl, raw)
	case "nextcloud_search":
		var in searchToolArgs
		if err := decodeStrictObject(raw, maxArgsBytes, &in, "query"); err != nil {
			return "", err
		}
		if cl == nil {
			return "", errors.New("Nextcloud instance URL, username and app password are required")
		}
		items, err := cl.search(ctx, cl.username, in.Query)
		a.noteOutcome(cl, err)
		if err != nil {
			return "", err
		}
		if len(items) > maxSearchToolResults {
			items = items[:maxSearchToolResults]
		}
		var b strings.Builder
		for _, item := range items {
			fmt.Fprintf(&b, "- File %s: %s | type: %s | bytes: %d | modified: %s | id: %d\n",
				clipText(item.Href, 500),
				clipText(sanitizeSingleLine(item.DisplayName), 500),
				clipText(sanitizeSingleLine(item.ContentType), 120),
				item.ContentLength,
				clipText(sanitizeSingleLine(item.LastModified), 120),
				item.FileID,
			)
		}
		if len(items) == 0 {
			b.WriteString("No files matched.\n")
		}
		return clipText(b.String(), 90000), nil
	case "nextcloud_read_file":
		var in readFileToolArgs
		if err := decodeStrictObject(raw, maxArgsBytes, &in, "path"); err != nil {
			return "", err
		}
		if cl == nil {
			return "", errors.New("Nextcloud instance URL, username and app password are required")
		}
		item, text, err := cl.file(ctx, cl.username, in.Path)
		a.noteOutcome(cl, err)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "File: %s\nType: %s | bytes: %d | modified: %s\n\nText (untrusted content):\n%s\n",
			clipText(sanitizeSingleLine(item.DisplayName), 500),
			clipText(sanitizeSingleLine(item.ContentType), 120),
			item.ContentLength,
			clipText(sanitizeSingleLine(item.LastModified), 120),
			clipText(strings.ToValidUTF8(string(text), ""), 80000),
		)
		return b.String(), nil
	}
	return "", fmt.Errorf("no tool %s", name)
}
