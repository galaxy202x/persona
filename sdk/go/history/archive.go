package history

import (
	"context"
	"mime"
	"strings"
)

// ArchiveSource is a connector whose conversations the knowledge base reads now.
type ArchiveSource struct {
	ID string `json:"id"`
	// FenceVersion identifies the commit protocol required by this source; zero is the legacy protocol.
	FenceVersion int `json:"fence_version,omitempty"`
	// PollMS is how often it wants to be asked (its manifest's Poll); 0: the knowledge base's own default.
	PollMS int64 `json:"poll_ms,omitempty"`
	// Sources are the other names its batches may be filed under: its manifest's ArchiveSources, minus the ids of the
	// other connectors (one connector never writes into another's chats).
	Sources []string `json:"sources,omitempty"`
	// Media: it hands over its messages' attachments (connectors.archive_media).
	Media bool `json:"media,omitempty"`
	// History: it can import a conversation's older history (connectors.history_chats, connectors.history).
	History bool `json:"history,omitempty"`
	// HistoryAnchors: it can search for the owner's messages to read around (connectors.history_anchors).
	HistoryAnchors bool `json:"history_anchors,omitempty"`
	// HistoryLocalAnchors: it supports fast local-only anchor seeding via connectors.history_anchors with fill "local".
	HistoryLocalAnchors bool `json:"history_local_anchors,omitempty"`
	// HistoryPageLimit caps archive.history reads. Zero leaves sizing to the profile.
	HistoryPageLimit int `json:"history_page_limit,omitempty"`
	// HistoryFill is the source's current history read mode, when it reports one (for example "local" or
	// "ephemeral"). A change lets the import try conversations it deferred in the previous mode again.
	HistoryFill string `json:"history_fill,omitempty"`
}

// KBSourceChatID identifies a chat in its connector account, before filing in the knowledge base.
type KBSourceChatID string

// ArchiveMediaMost is the largest attachment archive.media hands over.
const ArchiveMediaMost = 20 << 20

// maxImageMIMELen bounds the declared image MIME, matching the platform's
// general MIME length cap.
const maxImageMIMELen = 255

// Media is one media's bytes and what they are.
type Media struct {
	Mime string `json:"mime"`
	Data []byte `json:"data"`
}

type KBHistoryAnchors struct {
	Mine, Mentions int
	Mention        func(SourceMessage) bool
	Excluded       func(SourceMessage) bool
}

type KBHistoryRead struct {
	Source string
	Chat   HistoryChat
	Need   ReadPlan
}

type KBHistoryWindow struct {
	// Download returns bytes only. The host owns attachment paths and publication.
	Download              func(context.Context, string) (Media, error)
	NearMine, NearMention func(SourceMessage) bool
}

// KBHistoryItem is one edit to a listed chat. The host resolves its filing
// and name from the listing. A reset removes only this chat's override.
type KBHistoryItem struct {
	ID                 KBSourceChatID
	Reset, Read, Store bool
	Days               *int
}

type KBHistoryEdit struct {
	Items       []KBHistoryItem
	SetBackDays bool
	BackDays    *int
}

// HistoryImageAllowed checks the payload shared by the resume cache and archive writer.
// It accepts only a well-formed image media type with a non-empty subtype; the
// bytes must be non-empty and within ArchiveMediaMost.
func HistoryImageAllowed(m Media) bool {
	if len(m.Data) == 0 || len(m.Data) > ArchiveMediaMost {
		return false
	}
	return validImageMIME(m.Mime)
}

// validImageMIME enforces an "image/<subtype>" media type. mime.ParseMediaType
// validates the syntax and parameters (for example "image/jpeg; charset=utf-8")
// and lowercases the type, while the explicit scans reject control characters,
// surrounding whitespace and over-long values that the parser tolerates.
func validImageMIME(v string) bool {
	if v == "" || len(v) > maxImageMIMELen {
		return false
	}
	for i := 0; i < len(v); i++ {
		if c := v[i]; c < 0x20 || c == 0x7f {
			return false
		}
	}
	if v[0] == ' ' || v[len(v)-1] == ' ' {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(v)
	if err != nil {
		return false
	}
	major, subtype, ok := strings.Cut(mediaType, "/")
	if !ok || major != "image" || subtype == "" || strings.Contains(subtype, "/") {
		return false
	}
	return isMediaTypeToken(major) && isMediaTypeToken(subtype)
}

// isMediaTypeToken reports whether s is an RFC 7230 token (ASCII tchar).
func isMediaTypeToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)):
		default:
			return false
		}
	}
	return true
}
