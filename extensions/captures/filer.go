package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// maxFileAttempts is how often one capture is offered to the knowledge base; after that it stays in the list.
	maxFileAttempts = 5
	fileWait        = 30 * time.Second

	scopeKBWrite = "kb.write"
)

// errFilerUnavailable means no document can be written now: the knowledge base is away, read-only or switched off, or the
// owner took the permission back. The capture stays sorted and no try is counted.
var errFilerUnavailable = errors.New("the knowledge base cannot be written now")

// Filer keeps a sorted capture outside the inbox and answers where. It may be asked again for the same capture after a
// lost reply, so an implementation must neither make a second copy nor undo what the owner did to the first.
type Filer interface {
	File(ctx context.Context, capture Capture) (ref string, err error)
}

type docWriter interface {
	KBPutDoc(context.Context, wire.KBPutDocParams) (wire.KBPutDocResult, error)
}

// kbFiler files a capture as this extension's own knowledge base document. locale is the owner's, for the one label the
// document may need.
type kbFiler struct {
	kb     docWriter
	locale string
}

func (f *kbFiler) File(ctx context.Context, capture Capture) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, fileWait)
	defer cancel()
	doc := captureDocument(capture, f.locale)
	_, err := f.kb.KBPutDoc(ctx, doc)
	var failure *ext.Error
	switch {
	case err == nil:
	case errors.As(err, &failure) && failure.Code == wire.KBErrorCodeConflict:
		// The write asks for a new document, so a conflict means an earlier one arrived and only its reply was lost. What
		// the owner may have changed in it since stays.
	case filerUnavailable(err):
		return "", fmt.Errorf("%w: %w", errFilerUnavailable, err)
	default:
		return "", err
	}
	return "docs/" + string(doc.ID), nil
}

// captureDocument keeps the owner's words as they are. The ID belongs to the capture, so every try means the same document.
func captureDocument(capture Capture, locale string) wire.KBPutDocParams {
	var body []string
	for _, part := range []string{capture.Text, capture.URL} {
		if part != "" {
			body = append(body, part)
		}
	}
	if capture.SpaceHint != "" {
		body = append(body, wordsFor(locale).format("doc_space", "{space}", capture.SpaceHint))
	}
	title := capture.title()
	if title == "" {
		title = wordsFor(locale).text("title")
	}
	docBody := strings.Join(body, "\n\n")
	if strings.TrimSpace(docBody) == "" {
		docBody = title
	}
	create := int64(0)
	doc := wire.KBPutDocParams{
		ID:               wire.KBDocID("captures-" + string(capture.ID)),
		Title:            title,
		Body:             docBody,
		Sensitive:        capture.Sensitive(),
		At:               capture.CreatedAt,
		ExpectedRevision: &create,
	}
	// A document has one category, and a reader allowed that category may read it. With several, naming one would hide the
	// others, so the document is only marked sensitive. Only valid KB category slugs are passed; invalid names stay
	// protected by Sensitive=true without failing kb.put_doc validation.
	if categories := capture.VisibleCategories(); len(categories) == 1 {
		if cat, ok := normalizeKBCategory(categories[0].Name); ok {
			doc.Category = cat
		}
	}
	return doc
}

func normalizeKBCategory(raw string) (string, bool) {
	c := strings.TrimSpace(strings.ToLower(raw))
	if c == "" || len(c) > 40 {
		return "", false
	}
	for i := 0; i < len(c); i++ {
		b := c[i]
		alnum := b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
		sep := b == '_' || b == '-'
		if !alnum && !sep {
			return "", false
		}
		if (i == 0 || i == len(c)-1) && !alnum {
			return "", false
		}
	}
	return c, true
}

func filerUnavailable(err error) bool {
	if errors.Is(err, ext.ErrClosed) {
		return true
	}
	var failure *ext.Error
	if !errors.As(err, &failure) {
		return false
	}
	switch failure.Code {
	case wire.KBErrorCodeAssistantOffline, wire.KBErrorCodeKbUnavailable, "kb_read_only", "kb_disabled":
		return true
	case wire.ErrorCodePermissionDenied:
		// A missing permission names its scope; without one, the document belongs to another writer.
		var data struct {
			Scope string `json:"scope"`
		}
		return json.Unmarshal(failure.Data, &data) == nil && data.Scope != ""
	}
	return false
}
