package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
)

type createArgs struct {
	Text      string `json:"text"`
	Title     string `json:"title"`
	Author    string `json:"author,omitempty"`
	Note      string `json:"note,omitempty"`
	SourceURL string `json:"source_url,omitempty"`
}

type noteArgs struct {
	HighlightID int64  `json:"highlight_id"`
	Note        string `json:"note"`
}

type tagArgs struct {
	BookID int64  `json:"book_id"`
	Name   string `json:"name"`
}

// The longest title, author and tag name Readwise documents. The validation, the tool schemas and the page state check
// use them; a book is opened under its title, so its name is checked against maxTitleChars.
const (
	maxHighlightChars = 8191
	maxTitleChars     = 511
	maxAuthorChars    = 1024
	maxTagNameChars   = 127
)

func validText(value string, limit int, multiline bool) error {
	if len([]rune(value)) > limit {
		return errors.New("text exceeds the documented Readwise limit")
	}
	for _, r := range value {
		if r == 0 || unicode.IsControl(r) && (!multiline || r != '\n' && r != '\t') {
			return errors.New("text contains unsupported control characters")
		}
	}
	return nil
}

func (in createArgs) validate() error {
	if strings.TrimSpace(in.Text) == "" || validText(in.Text, maxHighlightChars, true) != nil {
		return errors.New("highlight text must be nonempty and at most 8191 characters")
	}
	if strings.TrimSpace(in.Title) == "" || validText(in.Title, maxTitleChars, false) != nil || validText(in.Author, maxAuthorChars, false) != nil || validText(in.Note, maxHighlightChars, true) != nil {
		return errors.New("highlight title, author or note is invalid")
	}
	if in.SourceURL != "" {
		u, err := url.Parse(in.SourceURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || len(in.SourceURL) > 2047 {
			return errors.New("source URL must be a valid HTTPS URL without credentials")
		}
	}
	return nil
}

func describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	var summary string
	switch name {
	case "readwise_library_create_highlight":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		summary = "Create a Readwise Library highlight\nSource: " + in.Title + "\nText: " + in.Text
		if in.Note != "" {
			summary += "\nNote: " + in.Note
		}
	case "readwise_library_update_note":
		var in noteArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := validID(in.HighlightID); err != nil {
			return nil, err
		}
		if err := validText(in.Note, maxHighlightChars, true); err != nil {
			return nil, err
		}
		summary = fmt.Sprintf("Replace the note on Readwise highlight #%d\n\n%s", in.HighlightID, in.Note)
	case "readwise_library_add_book_tag":
		var in tagArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := validID(in.BookID); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Name) == "" || validText(in.Name, maxTagNameChars, false) != nil {
			return nil, errors.New("tag name must be nonempty, one line and at most 127 characters")
		}
		summary = fmt.Sprintf("Add tag %q to Readwise book #%d", in.Name, in.BookID)
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	if err := validRequestID(requestID); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	client, receipts := a.snapshot()
	var fn func() (string, error)
	var keyArgs any
	switch name {
	case "readwise_library_create_highlight":
		var in createArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := in.validate(); err != nil {
			return nil, err
		}
		keyArgs = in
		fn = func() (string, error) {
			if client == nil || client.token == "" {
				return "", asPreWriteErr(errors.New("Readwise API token is not configured"))
			}
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if err := client.createHighlight(writeCtx, in.Text, in.Title, in.Author, in.Note, in.SourceURL); err != nil {
				return "", err
			}
			a.record(nil)
			a.invalidatePage()
			return "Created Readwise Library highlight: " + in.Title, nil
		}
	case "readwise_library_update_note":
		var in noteArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := validID(in.HighlightID); err != nil {
			return nil, err
		}
		if err := validText(in.Note, maxHighlightChars, true); err != nil {
			return nil, err
		}
		keyArgs = in
		fn = func() (string, error) {
			if client == nil || client.token == "" {
				return "", asPreWriteErr(errors.New("Readwise API token is not configured"))
			}
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if _, err := client.updateNote(writeCtx, in.HighlightID, in.Note); err != nil {
				return "", err
			}
			a.record(nil)
			a.invalidatePage()
			return fmt.Sprintf("Updated note on Readwise highlight #%d", in.HighlightID), nil
		}
	case "readwise_library_add_book_tag":
		var in tagArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := validID(in.BookID); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Name) == "" || validText(in.Name, maxTagNameChars, false) != nil {
			return nil, errors.New("tag name must be nonempty, one line and at most 127 characters")
		}
		keyArgs = in
		fn = func() (string, error) {
			if client == nil || client.token == "" {
				return "", asPreWriteErr(errors.New("Readwise API token is not configured"))
			}
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if _, err := client.book(writeCtx, in.BookID); err != nil {
				return "", asPreWriteErr(err)
			}
			item, err := client.addBookTag(writeCtx, in.BookID, in.Name)
			if err != nil {
				return "", err
			}
			a.record(nil)
			a.invalidatePage()
			return fmt.Sprintf("Added tag %q to Readwise book #%d", item.Name, in.BookID), nil
		}
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	keyData, _ := json.Marshal(keyArgs)
	text, err := receipts.commit(ctx, requestID, name+":"+string(keyData), fn)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text}, nil
}
