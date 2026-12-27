package meetingbook

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestBoundRequestsRefuseWhatIsMalformed(t *testing.T) {
	ref, at := DomainRef{RecordingID: "r"}, SessionRef{MachineID: "m", SessionID: "s"}
	for name, tc := range map[string]struct {
		start StartBoundRequest
		code  string
	}{
		"a follow-up":            {StartBoundRequest{ref, BoundModeFollowup, "c", "x", nil, ""}, ""},
		"an agent":               {StartBoundRequest{ref, BoundModeAgent, "c", "x", nil, "opaque"}, ""},
		"only an image":          {StartBoundRequest{ref, BoundModeMain, "c", "", []proto.Image{{}}, ""}, ""},
		"no recording":           {StartBoundRequest{DomainRef{}, BoundModeMain, "c", "x", nil, ""}, "invalid_request"},
		"unknown mode":           {StartBoundRequest{ref, "shell", "c", "x", nil, ""}, "invalid_mode"},
		"an agent without a ref": {StartBoundRequest{ref, BoundModeAgent, "c", "x", nil, ""}, "invalid_mode"},
		"a room":                 {StartBoundRequest{ref, BoundModeRoom, "c", "x", nil, ""}, "invalid_mode"},
		"a room with a ref":      {StartBoundRequest{ref, BoundModeRoom, "c", "x", nil, "opaque"}, "invalid_mode"},
		"no message id":          {StartBoundRequest{ref, BoundModeMain, "", "x", nil, ""}, "invalid_request"},
		"nothing said":           {StartBoundRequest{ref, BoundModeMain, "c", " ", nil, ""}, "invalid_request"},
		"too many images":        {StartBoundRequest{ref, BoundModeMain, "c", "x", make([]proto.Image, 9), ""}, "invalid_request"},
	} {
		if code, _ := tc.start.Refused(); code != tc.code {
			t.Errorf("start %s: %q, want %q", name, code, tc.code)
		}
	}
	for name, tc := range map[string]struct {
		send SendBoundRequest
		code string
	}{
		"the owner's words to a room":          {SendBoundRequest{ref, at, BoundModeRoom, "", "c", "x", nil, ""}, ""},
		"the meeting's words to its room":      {SendBoundRequest{ref, at, BoundModeRoom, BoundSourceMeeting, "c", "x", nil, ""}, ""},
		"the meeting's words to the main chat": {SendBoundRequest{ref, at, BoundModeMain, BoundSourceMeeting, "c", "x", nil, ""}, "invalid_request"},
		"the meeting's words to an agent":      {SendBoundRequest{ref, at, BoundModeAgent, BoundSourceMeeting, "c", "x", nil, "opaque"}, "invalid_request"},
		"an unknown source":                    {SendBoundRequest{ref, at, BoundModeRoom, "voice", "c", "x", nil, ""}, "invalid_request"},
		"no session":                           {SendBoundRequest{ref, SessionRef{MachineID: "m"}, BoundModeFollowup, "", "c", "x", nil, ""}, "invalid_request"},
	} {
		if code, _ := tc.send.Refused(); code != tc.code {
			t.Errorf("send %s: %q, want %q", name, code, tc.code)
		}
	}
}

// The largest batch, 12,000 characters of four bytes each in lines of a sentence's length, goes into a room; a longer
// text does not, and other messages keep their limit.
func TestARoomTakesTheLargestBatch(t *testing.T) {
	const batch, line = 12000, 40
	feed := prompts.MeetingFeed{Lang: "en", Title: strings.Repeat("𠮷", 100), Role: "participant", Room: true, SoFar: true, Topics: true, Highlights: true}
	for range batch / line {
		feed.Lines = append(feed.Lines, prompts.MeetingFeedLine{At: "10:00", Text: strings.Repeat("𠮷", line)})
	}
	text := prompts.RenderMeetingFeed(feed)
	if len(text) <= 4*batch {
		t.Fatalf("the batch is %d bytes, want more than its lines", len(text))
	}
	refused := func(mode, text string) bool {
		code, _ := SendBoundRequest{DomainRef: DomainRef{RecordingID: "r"}, Target: SessionRef{MachineID: "m", SessionID: "s"},
			Mode: mode, ClientMessageID: "b1", Text: text}.Refused()
		return code != ""
	}
	if refused(BoundModeRoom, text) {
		t.Errorf("the largest batch (%d bytes) is refused", len(text))
	}
	if !refused(BoundModeRoom, strings.Repeat("a", 2*4*batch+1)) || !refused(BoundModeMain, strings.Repeat("a", 32<<10+1)) {
		t.Error("a text over its limit goes")
	}
}
