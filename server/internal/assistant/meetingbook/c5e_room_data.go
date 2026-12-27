package meetingbook

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Wave C5e/C7 read-only room data ports. The extension supplies only the raw tool arguments for the recording id
// already pinned by the Manager. Language, to-do state, artifact ownership and cloud-document credentials stay host-side.

const (
	roomArtifactPreviewRunes  = 400
	sensitiveMeetingDocReason = "document is marked sensitive and cannot be opened in a meeting"
)

// RoomMaterialReader is the narrow read-only recording data used by the candidate room tools.
type RoomMaterialReader interface {
	EarlierMaterial(rawID, query string) ([]recordingwire.EarlierMeeting, error)
	Artifacts(rawID string) ([]recordingwire.Artifact, int64, error)
	MeetingRead(rawID string) (recordingwire.Meeting, recordingwire.Recording, error)
}

type kbRoomMaterialReader struct{ e *kb.Engine }

func (r kbRoomMaterialReader) EarlierMaterial(rawID, query string) ([]recordingwire.EarlierMeeting, error) {
	return r.e.EarlierMaterial(rawID, query)
}

func (r kbRoomMaterialReader) Artifacts(rawID string) ([]recordingwire.Artifact, int64, error) {
	return r.e.ArtifactsRead(rawID)
}

func (r kbRoomMaterialReader) MeetingRead(rawID string) (recordingwire.Meeting, recordingwire.Recording, error) {
	return r.e.MeetingRead(rawID)
}

type roomHostPorts struct {
	material   func(*kb.Engine) RoomMaterialReader // nil without the recording extension enabled
	lang       func(context.Context) i18n.Lang
	actionTodo func(context.Context, string) string
	// runtime resolves the current RecordingRuntime at call time. The Assistant builds these ports before it stores
	// the runtime, so capturing the value here would permanently retain a nil receiver.
	runtime func() *RecordingRuntime
	// readDoc is the focused-test override; production uses runtime.
	readDoc func(context.Context, recordingwire.Recording, string, bool) (recordingwire.CaptureDoc, bool, error)
}

// WithRoomHost attaches the Assistant-root capabilities used only by the candidate room's read tools. The recorded
// material comes directly from Core KB read paths, absent when recording is switched off or built out.
func (p *Ports) WithRoomHost(modules moduleswitch.Set, lang func(context.Context) i18n.Lang,
	actionTodo func(context.Context, string) string, runtime func() *RecordingRuntime) *Ports {
	var material func(*kb.Engine) RoomMaterialReader
	if RecordingInBuild(modules) {
		material = func(e *kb.Engine) RoomMaterialReader {
			if e == nil {
				return nil
			}
			return kbRoomMaterialReader{e: e}
		}
	}
	p.room = &roomHostPorts{material: material, lang: lang, actionTodo: actionTodo, runtime: runtime}
	return p
}

// RecordingInBuild reports whether the recording standard extension is compiled into this build and enabled by s.
func RecordingInBuild(s moduleswitch.Set) bool {
	if _, compiled := builtinext.LookupProgram("recording"); !compiled {
		return false
	}
	return !builtinext.ProgramOff(s, "recording")
}

type roomToolDataRequest struct {
	RecordingID string          `json:"recording_id"`
	Args        json.RawMessage `json:"args,omitempty"`
}

// RoomToolDataRequest is one closed read-tool call for an already authorized recording.
type RoomToolDataRequest = roomToolDataRequest

type roomToolDataResult struct {
	Text    string                    `json:"text"`
	Failed  bool                      `json:"failed,omitempty"`
	Sources []recordingwire.AskSource `json:"sources,omitempty"`
}

// RoomToolDataResult is the rendered tool output plus the sources meeting_earlier made visible.
type RoomToolDataResult = roomToolDataResult

func roomToolFailure(text string) RoomToolDataResult {
	return RoomToolDataResult{Text: text, Failed: true}
}

func (b *c5c2Backend) roomMaterial(ctx context.Context) (*kb.Engine, RoomMaterialReader, error) {
	if b == nil || b.ports == nil || b.ports.knowledge == nil || b.ports.room == nil {
		return nil, nil, ErrHostPortUnavailable
	}
	e, err := b.ports.knowledge.Get(ctx)
	if err != nil || e == nil {
		return nil, nil, ErrHostPortUnavailable
	}
	factory := b.ports.room.material
	if factory == nil {
		return nil, nil, ErrHostPortUnavailable
	}
	reader := factory(e)
	if reader == nil {
		return nil, nil, ErrHostPortUnavailable
	}
	return e, reader, nil
}

// EarlierRoomTool serves meeting_earlier with the legacy eligibility, ranking and action-item state.
func (b *c5c2Backend) EarlierRoomTool(ctx context.Context, req RoomToolDataRequest) (RoomToolDataResult, error) {
	_, material, err := b.roomMaterial(ctx)
	if err != nil {
		return RoomToolDataResult{}, err
	}
	var args struct {
		Query string `json:"query"`
	}
	if len(req.Args) > 0 && json.Unmarshal(req.Args, &args) != nil {
		return roomToolFailure("query is required"), nil
	}
	earlier, err := material.EarlierMaterial(req.RecordingID, args.Query)
	if err != nil {
		return roomToolFailure("earlier meetings are not available"), nil
	}
	if b.ports.room.actionTodo == nil {
		return RoomToolDataResult{}, ErrHostPortUnavailable
	}
	items := make([]prompts.MeetingEarlier, 0, len(earlier))
	for _, em := range earlier {
		mm := em.Minutes
		item := prompts.MeetingEarlier{ID: em.ID, Title: textfmt.OneLine(em.Name), When: textfmt.OneLine(em.When)}
		for _, attendee := range mm.Attendees {
			if attendee = textfmt.OneLine(attendee); attendee != "" {
				item.Attendees = append(item.Attendees, attendee)
			}
		}
		for _, point := range mm.Points {
			item.Points = append(item.Points, prompts.MeetingPoint{Text: textfmt.OneLine(point.Text), Who: textfmt.OneLine(point.Who)})
		}
		for _, decision := range mm.Decisions {
			item.Decisions = append(item.Decisions, textfmt.OneLine(decision.Text))
		}
		for _, action := range mm.Actions {
			item.Actions = append(item.Actions, prompts.MeetingAction{
				Who: textfmt.OneLine(action.Who), What: textfmt.OneLine(action.What), By: textfmt.OneLine(action.By),
				DueDate: action.DueDate, Todo: b.ports.room.actionTodo(ctx, action.TodoID),
			})
		}
		for _, open := range mm.Open {
			item.Open = append(item.Open, textfmt.OneLine(open.Text))
		}
		for _, project := range em.Projects {
			item.Projects = append(item.Projects, prompts.MeetingProject{Slug: project.Slug, Name: textfmt.OneLine(project.Name), Status: project.Status})
		}
		items = append(items, item)
	}
	// Sources keep the legacy order: one recording followed by its projects.
	ordered := make([]recordingwire.AskSource, 0, len(earlier))
	for _, em := range earlier {
		ordered = append(ordered, recordingwire.AskSource{Kind: recordingwire.KindRecording, ID: em.ID, Name: em.Name, When: em.When, Start: em.Start, End: em.End})
		for _, project := range em.Projects {
			ordered = append(ordered, recordingwire.AskSource{Kind: recordingwire.KindProject, ID: project.Slug, Name: project.Name})
		}
	}
	raw, err := json.Marshal(map[string]any{"earlier_meetings": items})
	if err != nil {
		return RoomToolDataResult{}, err
	}
	return RoomToolDataResult{Text: string(raw), Sources: ordered}, nil
}

// ArtifactsRoomTool serves the list and full stored views of meeting_artifacts.
func (b *c5c2Backend) ArtifactsRoomTool(ctx context.Context, req RoomToolDataRequest) (RoomToolDataResult, error) {
	_, material, err := b.roomMaterial(ctx)
	if err != nil {
		return RoomToolDataResult{}, err
	}
	if b.ports.room.lang == nil {
		return RoomToolDataResult{}, ErrHostPortUnavailable
	}
	lang := string(b.ports.room.lang(ctx))
	var args struct {
		N *int `json:"n"`
	}
	if len(req.Args) > 0 && json.Unmarshal(req.Args, &args) != nil {
		return roomToolFailure("n must be a positive integer artifact number"), nil
	}
	arts, _, err := material.Artifacts(req.RecordingID)
	if err != nil {
		return roomToolFailure("this meeting's shared artifacts are not available now"), nil
	}
	if len(arts) == 0 {
		return RoomToolDataResult{Text: "(no shared documents, links, or media have been captured in this meeting yet)"}, nil
	}
	if args.N != nil {
		if *args.N < 1 {
			return roomToolFailure("n must be a positive integer artifact number"), nil
		}
		for _, art := range arts {
			if art.N == *args.N {
				return RoomToolDataResult{Text: formatRoomArtifactFull(art, lang)}, nil
			}
		}
		return roomToolFailure(fmt.Sprintf("there is no shared artifact %d in this meeting", *args.N)), nil
	}
	items := make([]prompts.MeetingRoomArtifactListItem, 0, len(arts))
	for _, art := range arts {
		status := roomArtifactListStatus(art)
		var preview string
		var fullRunes int
		if text := strings.TrimSpace(art.Content); text != "" {
			preview = textfmt.Clip(text, roomArtifactPreviewRunes)
			if n := utf8.RuneCountInString(text); n > roomArtifactPreviewRunes {
				fullRunes = n
			}
		}
		items = append(items, prompts.MeetingRoomArtifactListItem{
			N: art.N, Kind: string(art.Kind), Source: string(art.Source), At: roomArtifactClock(art.At), Status: status,
			Sharer: textfmt.OneLine(art.Sharer), Title: textfmt.OneLine(art.Title), URL: strings.TrimSpace(art.URL),
			Caption: textfmt.OneLine(art.Caption), Note: textfmt.OneLine(art.Note),
			UnreadableReason: textfmt.OneLine(art.UnreadableReason), Preview: preview, FullRunes: fullRunes,
		})
	}
	return RoomToolDataResult{Text: prompts.RenderMeetingRoomArtifactList(prompts.MeetingRoomArtifactList{Lang: lang, Items: items})}, nil
}

func roomArtifactListStatus(art recordingwire.Artifact) string {
	status := "shared"
	if art.Source == recordingwire.ArtifactSourceMagicShare {
		if art.EndedAt.IsZero() {
			return "currently shared on screen"
		}
		return "screen share ended"
	}
	return status
}

func roomArtifactFullStatus(art recordingwire.Artifact) string {
	if art.Source != recordingwire.ArtifactSourceMagicShare {
		return ""
	}
	if art.EndedAt.IsZero() {
		return "currently shared on screen"
	}
	return "screen share ended"
}

func formatRoomArtifactFull(art recordingwire.Artifact, lang string) string {
	return prompts.RenderMeetingRoomArtifactFull(prompts.MeetingRoomArtifactFull{
		Lang: lang, N: art.N, Kind: string(art.Kind), Source: string(art.Source), At: roomArtifactClock(art.At),
		Status: roomArtifactFullStatus(art), Sharer: textfmt.OneLine(art.Sharer), Title: textfmt.OneLine(art.Title),
		URL: strings.TrimSpace(art.URL), Caption: textfmt.OneLine(art.Caption), Note: textfmt.OneLine(art.Note),
		UnreadableReason: textfmt.OneLine(art.UnreadableReason), Content: strings.TrimSpace(art.Content),
	})
}

func roomArtifactClock(sec float64) string {
	n := int(max(sec, 0))
	if n >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", n/3600, n/60%60, n%60)
	}
	return fmt.Sprintf("%d:%02d", n/60, n%60)
}

// ReadDocRoomTool serves meeting_read_doc and keeps owner-token fallback tied to this recording's captured artifacts.
func (b *c5c2Backend) ReadDocRoomTool(ctx context.Context, req RoomToolDataRequest) (RoomToolDataResult, error) {
	e, material, err := b.roomMaterial(ctx)
	if err != nil {
		return RoomToolDataResult{}, err
	}
	if b.ports.room.lang == nil || (b.ports.room.readDoc == nil && b.ports.room.runtime == nil) {
		return RoomToolDataResult{}, ErrHostPortUnavailable
	}
	var args struct {
		URL      string `json:"url"`
		Artifact *int   `json:"artifact"`
	}
	if json.Unmarshal(req.Args, &args) != nil {
		return roomToolFailure("provide url (a cloud document link) or artifact (an artifact number)"), nil
	}
	arts, _, artsErr := material.Artifacts(req.RecordingID)
	rawURL := strings.TrimSpace(args.URL)
	allowOwner := false
	if rawURL == "" && args.Artifact != nil {
		if *args.Artifact < 1 {
			return roomToolFailure("artifact must be a positive integer"), nil
		}
		if artsErr != nil {
			return roomToolFailure("this meeting's shared artifacts are not available now"), nil
		}
		for _, art := range arts {
			if art.N == *args.Artifact {
				rawURL = strings.TrimSpace(art.URL)
				allowOwner = rawURL != "" && roomArtifactAllowsOwnerFallback(art)
				break
			}
		}
		if rawURL == "" {
			return roomToolFailure(fmt.Sprintf("shared artifact %d does not have a readable URL", *args.Artifact)), nil
		}
	}
	if rawURL == "" {
		return roomToolFailure("url or artifact is required"), nil
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return roomToolFailure("url must be a valid http or https cloud document link"), nil
	}
	if !allowOwner && artsErr == nil {
		for _, art := range arts {
			if art.URL != "" && recordingwire.SameArtifactURL(art.URL, rawURL) && roomArtifactAllowsOwnerFallback(art) {
				allowOwner = true
				break
			}
		}
	}
	_, rec, _ := material.MeetingRead(req.RecordingID)
	readDoc := b.ports.room.readDoc
	if readDoc == nil {
		runtime := b.ports.room.runtime()
		if runtime == nil {
			return RoomToolDataResult{}, ErrHostPortUnavailable
		}
		readDoc = runtime.ReadCaptureDoc
	}
	doc, ok, err := readDoc(ctx, rec, rawURL, allowOwner)
	if err != nil {
		return roomToolFailure(roomReadDocShortError(err)), nil
	}
	if !ok {
		return roomToolFailure("this URL is not a supported cloud document or wiki link"), nil
	}
	if doc.UsedOwnerToken {
		var sensitive bool
		doc.Content, sensitive = e.FilterMeetingDocument(doc.Content, rawURL, doc.URL)
		if sensitive {
			return roomToolFailure(sensitiveMeetingDocReason), nil
		}
	}
	content := strings.TrimSpace(doc.Content)
	if content != "" {
		content = textfmt.Clip(content, recordingwire.MaxArtifactContent)
	}
	unreadable := ""
	if content == "" {
		unreadable = textfmt.OneLine(doc.UnreadableReason)
	}
	rendered := prompts.RenderMeetingRoomReadDoc(prompts.MeetingRoomReadDoc{
		Lang: string(b.ports.room.lang(ctx)), Title: textfmt.OneLine(doc.Title),
		URL: strings.TrimSpace(cmp.Or(doc.URL, rawURL)), UnreadableReason: unreadable, Content: content,
	})
	return RoomToolDataResult{Text: rendered}, nil
}

func roomArtifactAllowsOwnerFallback(art recordingwire.Artifact) bool {
	return art.Source == recordingwire.ArtifactSourceMagicShare || art.OwnerShared
}

func roomReadDocShortError(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "reading that document timed out"
	case errors.Is(err, recordingwire.ErrArtifactNotFound):
		return "that document was not found"
	default:
		return "could not read that document right now"
	}
}
