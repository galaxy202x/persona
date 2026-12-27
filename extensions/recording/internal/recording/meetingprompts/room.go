package meetingprompts

import (
	"bytes"
	"embed"
	"regexp"
	"strings"
	"text/template"
)

// The messages a meeting's own room conversation gets while the meeting runs: its batches, a question heard in the
// meeting room, a photo and a photo's withdrawal. The templates are server/internal/prompts/meeting's, word for word.

//go:embed feed.md room_heard.md room_photo.md room_photo_withdrawn.md
var roomFiles embed.FS

var contextTag = regexp.MustCompile(`(?i)<(\s*/?\s*(?:jarvis|persona)-context\b)`)

// contextBody keeps words said in the meeting from opening or closing a context block.
func contextBody(s string) string {
	if !strings.ContainsRune(s, '<') {
		return s
	}
	return contextTag.ReplaceAllString(s, "&lt;$1")
}

var roomTmpl = template.Must(template.New("room").Funcs(template.FuncMap{"attr": attr, "ctx": contextBody}).
	Option("missingkey=zero").ParseFS(roomFiles, "*.md"))

func renderRoom(name string, data any) string {
	var b bytes.Buffer
	if err := roomTmpl.ExecuteTemplate(&b, name, data); err != nil {
		return ""
	}
	return strings.TrimRight(b.String(), "\n")
}

type topic struct{ State, Title, At, Note string }

// Topic is one of the meeting's topics so far.
type Topic = topic

type highlight struct{ At, Text string }

// Highlight is one of the meeting's highlights so far.
type Highlight = highlight

type feedData struct {
	Lang, Title, Role string
	From, To          string // when the first and the last line were said, HH:MM; To "" when it is From
	SoFar             bool   // the room's first batch
	LeftOut           int
	Lines             []Line
	Asks              []QA
	Ended             bool
	Lists             bool // shows the topics and highlights so far
	TopicsSoFar       []Topic
	HighlightsSoFar   []Highlight
}

// FeedData is one batch of the meeting for its room (meeting/feed).
type FeedData = feedData

// RenderFeed renders meeting/feed for a room, which has the topics and highlights tools and their rules.
func RenderFeed(d FeedData) string {
	return renderRoom("feed.md", struct {
		feedData
		Room, Topics, Highlights, Lean bool
	}{d, true, true, true, true})
}

type heardData struct {
	Owner, At string
	Lines     []Line
}

// HeardData is a question heard in the meeting room: the lines before the tap at At (meeting/room_heard).
type HeardData = heardData

// RenderHeard renders meeting/room_heard. A question from an online meeting's captions never goes to the room.
func RenderHeard(d HeardData) string {
	return renderRoom("room_heard.md", struct {
		heardData
		Captions bool
		NoAnswer string
	}{heardData: d})
}

// RenderPhoto renders meeting/room_photo.
func RenderPhoto(p Photo) string { return renderRoom("room_photo.md", p) }

// RenderPhotoWithdrawn renders meeting/room_photo_withdrawn.
func RenderPhotoWithdrawn(n int) string {
	return renderRoom("room_photo_withdrawn.md", struct{ N int }{n})
}
