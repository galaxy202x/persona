// Wave 12-3 Codex persistent-queue wire projections and local image loading.
// The node root owns the codexConn wire call, the queue cache and the
// send/edit state machines; this package owns the queue entry shape, its text
// predicates and the bounded image reader.
package assistant

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// CodexQueueImageMax bounds one queued entry image, matching the root's
// assistantCodexQueueImageMax.
const CodexQueueImageMax = 32 << 20

// CodexQueueEntry is one thread/queue/list item with its raw input preserved
// so an edit can re-add the exact submission (images and all).
type CodexQueueEntry struct {
	id                  string
	clientUserMessageID string
	inputs              []json.RawMessage
}

// NewCodexQueueEntry builds a queue entry projection.
func NewCodexQueueEntry(id, clientUserMessageID string, inputs []json.RawMessage) CodexQueueEntry {
	return CodexQueueEntry{id: id, clientUserMessageID: clientUserMessageID, inputs: inputs}
}

// ID returns the queue submission id.
func (e CodexQueueEntry) ID() string { return e.id }

// ClientUserMessageID returns the client-generated message id.
func (e CodexQueueEntry) ClientUserMessageID() string { return e.clientUserMessageID }

// Inputs returns the preserved raw input items.
func (e CodexQueueEntry) Inputs() []json.RawMessage {
	if e.inputs == nil {
		return nil
	}
	out := make([]json.RawMessage, len(e.inputs))
	copy(out, e.inputs)
	return out
}

// HasID reports whether the entry carries an id.
func (e CodexQueueEntry) HasID() bool { return e.id != "" }

// queueInputHead decodes only the type/text fields of one raw input item.
type queueInputHead struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Path string `json:"path"`
}

// Text concatenates every text input item, matching codexqueue.Entry.Text so
// planning against the wire queue behaves like the shared route path.
func (e CodexQueueEntry) Text() string {
	var out []string
	for _, raw := range e.inputs {
		var in queueInputHead
		if json.Unmarshal(raw, &in) != nil || in.Type != "text" || in.Text == "" {
			continue
		}
		out = append(out, in.Text)
	}
	return strings.Join(out, "\n")
}

// TextOnly reports whether the submission carries only text inputs. A queued
// entry with an image/skill cannot be steered text-only without dropping it.
func (e CodexQueueEntry) TextOnly() bool {
	if len(e.inputs) == 0 {
		return false
	}
	for _, raw := range e.inputs {
		var in queueInputHead
		if json.Unmarshal(raw, &in) != nil || in.Type != "text" {
			return false
		}
	}
	return true
}

// steerInputHead reads only the fields validation needs. The raw item itself
// is forwarded verbatim, so no user path is ever opened or re-read here.
type steerInputHead struct {
	Type string `json:"type"`
	Path string `json:"path"`
}

// SteerInputsValid reports whether every preserved input item can be forwarded
// unchanged through turn/steer. The app-server's queue/add and turn/steer share
// the UserInput shape; Persona additionally allows only the item kinds it can
// relay faithfully. Unknown or malformed items keep the whole submission
// queued instead of being dropped or reconstructed as caption text. The reason
// deliberately names neither the raw type nor its content; the hub localizes
// the stable code for the reader.
func (e CodexQueueEntry) SteerInputsValid() *rpc.Error {
	if len(e.inputs) == 0 {
		return steerInputUnsupported()
	}
	for _, raw := range e.inputs {
		var in steerInputHead
		if err := json.Unmarshal(raw, &in); err != nil || strings.TrimSpace(in.Type) == "" {
			return steerInputUnsupported()
		}
		switch in.Type {
		case "text", "image", "skill":
			// Accepted as stored; the raw JSON is steered without rewriting.
		case "localImage":
			if strings.TrimSpace(in.Path) == "" {
				return steerInputUnsupported()
			}
		default:
			return steerInputUnsupported()
		}
	}
	return nil
}

func steerInputUnsupported() *rpc.Error {
	return &rpc.Error{
		Code:    "send_now_input_unsupported",
		Message: "The queued Codex message contains input Send now cannot forward intact, so it stays queued and will be delivered in order.",
	}
}

// CodexQueuePage is one page of the thread/queue/list response.
type CodexQueuePage struct {
	entries    []CodexQueueEntry
	nextCursor string
}

// Entries returns the page's entries.
func (p CodexQueuePage) Entries() []CodexQueueEntry { return p.entries }

// NextCursor returns the cursor for the next page, empty at the end.
func (p CodexQueuePage) NextCursor() string { return p.nextCursor }

type codexQueueWireEntry struct {
	ID                  string            `json:"id"`
	ClientUserMessageID string            `json:"clientUserMessageId"`
	Input               []json.RawMessage `json:"input"`
}

type codexQueueWirePage struct {
	Data       []codexQueueWireEntry `json:"data"`
	NextCursor string                `json:"nextCursor"`
}

// UnmarshalJSON decodes the wire page while keeping input items raw.
func (p *CodexQueuePage) UnmarshalJSON(data []byte) error {
	var wire codexQueueWirePage
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	p.entries = make([]CodexQueueEntry, 0, len(wire.Data))
	for _, e := range wire.Data {
		p.entries = append(p.entries, NewCodexQueueEntry(e.ID, e.ClientUserMessageID, e.Input))
	}
	p.nextCursor = wire.NextCursor
	return nil
}

// CodexQueueImages loads the local images referenced by queued entries for
// the edit answer's composer restore. Missing/unreadable files are skipped.
func CodexQueueImages(entries []CodexQueueEntry) [][]proto.Image {
	var out [][]proto.Image
	found := false
	for _, e := range entries {
		var imgs []proto.Image
		for _, raw := range e.Inputs() {
			var in queueInputHead
			if json.Unmarshal(raw, &in) != nil || in.Type != "localImage" || in.Path == "" {
				continue
			}
			if img := LoadCodexQueueImage(in.Path); img != nil {
				imgs = append(imgs, *img)
				found = true
			}
		}
		out = append(out, imgs)
	}
	if !found {
		return nil
	}
	return out
}

// LoadCodexQueueImage reads one bounded local image and returns it encoded for
// the composer; non-regular, oversized or unreadable files are skipped.
func LoadCodexQueueImage(path string) *proto.Image {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > CodexQueueImageMax {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, CodexQueueImageMax+1))
	if err != nil || len(data) > CodexQueueImageMax {
		return nil
	}
	mime := http.DetectContentType(data)
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		mime = "image/png"
	case ".jpg", ".jpeg":
		mime = "image/jpeg"
	case ".gif":
		mime = "image/gif"
	case ".webp":
		mime = "image/webp"
	case ".heic":
		mime = "image/heic"
	}
	return &proto.Image{Mime: mime, Data: base64.StdEncoding.EncodeToString(data)}
}
