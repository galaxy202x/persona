package recordingext

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/meetingroom"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/wire"
)

// sessionAgentPort adapts the host's private session UDS to meetingroom's
// AgentPort and JustMeHost contracts. The host owns origins, binding checks,
// just-me marks and idempotent sends; the extension only submits text, images
// and the legacy client message id.
type sessionAgentPort struct {
	app *runtimeApp
}

var _ meetingroom.AgentPort = (*sessionAgentPort)(nil)
var _ meetingroom.JustMeHost = (*sessionAgentPort)(nil)

func (p *sessionAgentPort) client() (*sessionport.Client, error) {
	if p == nil || p.app == nil || p.app.sessions == nil {
		return nil, errHostCapability
	}
	return p.app.sessions, nil
}

func sessionImages(in []meetingroom.Image) []sessionport.Image {
	if len(in) == 0 {
		return nil
	}
	out := make([]sessionport.Image, len(in))
	for i, img := range in {
		out[i] = sessionport.Image{Mime: img.Mime, Data: img.Data}
	}
	return out
}

func (p *sessionAgentPort) StartAgent(ctx context.Context, req meetingroom.StartRequest) (meetingroom.StartResult, error) {
	c, err := p.client()
	if err != nil {
		return meetingroom.StartResult{}, meetingroom.NewDeliveryError("unavailable", true, err)
	}
	mode := req.Mode
	if mode == "" {
		if mode = sessionport.BoundModeMain; !req.Main {
			return meetingroom.StartResult{}, meetingroom.NewDeliveryError("bad_request", true, errors.New("unbound start is not supported"))
		}
	}
	if req.DomainRef == "" {
		return meetingroom.StartResult{}, meetingroom.NewDeliveryError("bad_request", true, errors.New("recording id is required for a bound start"))
	}
	ref, err := c.StartBound(ctx, sessionport.StartBoundRequest{
		DomainRef:       sessionport.DomainRef{RecordingID: req.DomainRef},
		Mode:            mode,
		ClientMessageID: req.ClientMsgID,
		Text:            req.Text,
		Images:          sessionImages(req.Images),
	})
	if err != nil {
		return meetingroom.StartResult{}, meetingDeliveryError(err)
	}
	return meetingroom.StartResult{Machine: ref.MachineID, Session: ref.SessionID}, nil
}

func (p *sessionAgentPort) SendTurn(ctx context.Context, req meetingroom.SendRequest) error {
	c, err := p.client()
	if err != nil {
		return meetingroom.NewDeliveryError("unavailable", true, err)
	}
	if req.DomainRef == "" {
		return meetingroom.NewDeliveryError("bad_request", true, errors.New("recording id is required for a bound send"))
	}
	mode := req.Mode
	if mode == "" {
		mode = sessionport.BoundModeMain
	}
	res, err := c.SendBound(ctx, sessionport.SendBoundRequest{
		DomainRef:       sessionport.DomainRef{RecordingID: req.DomainRef},
		Target:          sessionport.SessionRef{MachineID: req.Machine, SessionID: req.Session},
		Mode:            mode,
		ClientMessageID: req.ClientMsgID,
		Text:            req.Text,
		Images:          sessionImages(req.Images),
	})
	if err != nil {
		return meetingDeliveryError(err)
	}
	switch res.State {
	case sessionport.BoundDeliverySent:
		return nil
	case sessionport.BoundDeliveryNotSent:
		return meetingroom.NewDeliveryError("bad_request", true, errors.New("the host refused the send"))
	default:
		return meetingroom.NewDeliveryError("unknown", false, errors.New("delivery outcome is unknown"))
	}
}

func (p *sessionAgentPort) UserSpoke(string, string) {}

func (p *sessionAgentPort) SendStopFrame(string, string) bool { return false }

// SendStopFrameForRecording asks this process's ready phone audio socket for
// recording id to end itself. It is bound to the process-local recorder stream
// rather than being a generic host agent command.
func (p *sessionAgentPort) SendStopFrameForRecording(id string) bool {
	if p == nil || p.app == nil {
		return false
	}
	p.app.phoneMu.Lock()
	sock := p.app.phones[id]
	p.app.phoneMu.Unlock()
	if sock == nil {
		return false
	}
	return sock.writeJSON(map[string]any{"type": "stop"}) == nil
}

// SendJustMeBound delegates the complete Just-me send to the host's bound main
// session contract, which marks the turn and sends once atomically.
func (p *sessionAgentPort) SendJustMeBound(ctx context.Context, in meetingroom.JustMeInput, text, msgID string) (meetingroom.JustMeResult, bool, error) {
	c, err := p.client()
	if err != nil {
		return meetingroom.JustMeResult{}, true, meetingroom.NewDeliveryError("unavailable", true, err)
	}
	if in.MeetingID == "" {
		return meetingroom.JustMeResult{}, true, meetingroom.NewDeliveryError("bad_request", true, errors.New("recording id is required"))
	}
	ref, err := c.StartBound(ctx, sessionport.StartBoundRequest{
		DomainRef:       sessionport.DomainRef{RecordingID: in.MeetingID},
		Mode:            sessionport.BoundModeMain,
		ClientMessageID: msgID,
		Text:            text,
		Images:          sessionImages(in.Images),
	})
	if err != nil {
		return meetingroom.JustMeResult{}, true, meetingDeliveryError(err)
	}
	return meetingroom.JustMeResult{Machine: ref.MachineID, Session: ref.SessionID, ClientMsgID: msgID}, true, nil
}

// meetingDeliveryError classifies a host session-port failure for the
// meetingroom delivery decision: definite pre-send refusal is safe to roll a
// provisional mark back; transport drops and unknown outcomes are not.
func meetingDeliveryError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return meetingroom.NewDeliveryError("unknown", false, err)
	}
	var se *sessionport.Error
	if errors.As(err, &se) {
		switch se.Code() {
		case "owner_action_required", "owner_action_invalid", "forbidden", "bad_request_invalid", "invalid_request",
			"invalid_mode", "invalid_slot", "model_override_refused", "invalid_prior_todo", "unsupported":
			return meetingroom.NewDeliveryError(se.Code(), true, err)
		}
		switch se.Status() {
		case 400, 401, 403, 404, 409, 422, 503:
			return meetingroom.NewDeliveryError(se.Code(), true, err)
		}
	}
	return meetingroom.NewDeliveryError("unknown", false, err)
}

// sessionSettings reads the owner's policy snapshot for meetingroom's settings
// port. Invalid/absent main chat is not an error: the host starts one.
type sessionSettings struct {
	app *runtimeApp
}

var _ meetingroom.Settings = (*sessionSettings)(nil)

func (s *sessionSettings) snapshot(ctx context.Context) (sessionport.PolicySnapshot, error) {
	read := s.app.policySnapshot
	if read == nil && s.app.sessions != nil {
		read = s.app.sessions.PolicySnapshot
	}
	if read == nil {
		return sessionport.PolicySnapshot{}, errHostCapability
	}
	return read(ctx, "")
}

func (s *sessionSettings) MainChat(ctx context.Context) (meetingroom.MainChat, error) {
	snap, err := s.snapshot(ctx)
	if err != nil {
		return meetingroom.MainChat{}, err
	}
	if snap.Main == nil {
		return meetingroom.MainChat{}, nil
	}
	return meetingroom.MainChat{Machine: snap.Main.MachineID, Session: snap.Main.SessionID}, nil
}

func (s *sessionSettings) GuardPolicy(_ context.Context) meetingroom.GuardPolicy {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	snap, err := s.snapshot(ctx)
	if err != nil {
		return meetingroom.GuardPolicy{}
	}
	keep := s.app.guardKeepOr()
	autoEndWait := s.app.guardAutoEndOr()
	return meetingroom.GuardPolicy{
		Quiet:       time.Duration(snap.Guard.QuietSeconds) * time.Second,
		Limit:       time.Duration(snap.Guard.LimitSeconds) * time.Second,
		AutoEnd:     snap.Guard.AutoEnd,
		Keep:        keep,
		AutoEndWait: autoEndWait,
	}
}

// sessionFollowupFinder adapts host ResolveBound to meetingroom's narrow
// pending-follow-up lookup. found=false with nil error is a confirmed absence;
// unknown or transport errors keep the caller's pending record.
type sessionFollowupFinder struct {
	app *runtimeApp
}

var _ meetingroom.FollowupFinder = (*sessionFollowupFinder)(nil)

func (f *sessionFollowupFinder) FindFollowup(ctx context.Context, recordingID, machine, session string) (meetingroom.FollowupLocation, bool, error) {
	if f == nil || f.app == nil || f.app.sessions == nil {
		return meetingroom.FollowupLocation{}, false, errHostCapability
	}
	req := sessionport.ResolveBoundRequest{DomainRef: sessionport.DomainRef{RecordingID: recordingID}}
	if machine != "" && session != "" {
		req.Expected = &sessionport.SessionRef{MachineID: machine, SessionID: session}
	}
	res, err := f.app.sessions.ResolveBound(ctx, req)
	if err != nil {
		return meetingroom.FollowupLocation{}, false, err
	}
	switch res.State {
	case sessionport.BoundResolveFound:
		if res.Session == nil {
			return meetingroom.FollowupLocation{}, false, errors.New("host returned found without a session")
		}
		return meetingroom.FollowupLocation{Machine: res.Session.MachineID, Session: res.Session.SessionID}, true, nil
	case sessionport.BoundResolveAbsent:
		return meetingroom.FollowupLocation{}, false, nil
	default:
		return meetingroom.FollowupLocation{}, false, errors.New("host could not determine whether the follow-up exists")
	}
}

// sessionMeetingNotifier delivers meetingroom reminders through the host's
// existing notification semantics.
type sessionMeetingNotifier struct {
	app *runtimeApp
}

var _ meetingroom.Notifier = (*sessionMeetingNotifier)(nil)

func (n *sessionMeetingNotifier) Reminder(ctx context.Context, id string, r meetingroom.Reminder) {
	if n == nil || n.app == nil {
		return
	}
	state, _ := n.app.recordingState(ctx, id)
	title, body := n.app.noticeText(ctx).reminder(noticeName(id, state), r.Reason, r.Minutes)
	occurrence := fmt.Sprintf("meeting-reminder:%s:%s", id, r.Reason)
	_, _ = n.app.deliver(ctx, sessionport.DeliverRequest{
		Kind:          sessionport.DeliverGuard,
		OccurrenceKey: occurrence,
		Destinations:  []string{sessionport.DestinationPhone},
		DomainRef:     sessionport.DomainRef{RecordingID: id},
		RecordingID:   id,
		Title:         title,
		Body:          body,
	})
}

func (n *sessionMeetingNotifier) MeetingEvent(ctx context.Context, ev meetingroom.MeetingEvent) {
	if n == nil || n.app == nil {
		return
	}
	n.app.publishLiveEvent(ev.RecordingID, ev.Changed, ev.Revs)
}

// summaryNotifier bridges summarywriter's event callbacks to the host's
// delivery semantics and the candidate's background wake.
type summaryNotifier struct {
	app *runtimeApp
}

// dropAudioAfterMinutes deletes the recording's hub-mode audio once minutes
// from a final transcript have been written or permanently failed.
func (n summaryNotifier) dropAudioAfterMinutes(ctx context.Context, id string) {
	if state, err := n.app.recordingState(ctx, id); err == nil && state != nil {
		n.app.releaseAudio(ctx, id, state)
	}
}

func (n summaryNotifier) OnMinutesWritten(ctx context.Context, ev summarywriter.MinutesWrittenEvent) {
	if n.app == nil {
		return
	}
	id := string(ev.ID)
	n.dropAudioAfterMinutes(ctx, id)
	text := n.app.noticeText(ctx)
	state, _ := n.app.recordingState(ctx, id)
	body := noticeName(id, state) // when the minutes cannot be read back
	if docs := n.app.summaries; docs != nil {
		if doc, err := docs.ReadMinutes(ctx, id); err == nil && doc != nil {
			body = text.say("minutes_ready_body", "{name}", doc.Title,
				"{decisions}", strconv.Itoa(len(doc.Decisions)), "{actions}", strconv.Itoa(len(doc.Actions)))
		}
	}
	occurrence := fmt.Sprintf("minutes_%s_%d", id, ev.Version)
	_, _ = n.app.deliver(ctx, sessionport.DeliverRequest{
		Kind:          sessionport.DeliverMinutes,
		OccurrenceKey: occurrence,
		Destinations: []string{
			sessionport.DestinationPhone, sessionport.DestinationFeishu, sessionport.DestinationChannels,
		},
		DomainRef:   sessionport.DomainRef{RecordingID: id},
		RecordingID: id,
		Link:        recordingLink(id),
		Title:       text.say("minutes_ready_title"),
		Body:        body,
	})
}

// minutesFailedKey names one failure: the host tells each key once.
func minutesFailedKey(ev summarywriter.MinutesFailedEvent) string {
	return fmt.Sprintf("minutes_failed_%s_%d_%d_%s", ev.ID, ev.Revision, ev.Asks, ev.Reason)
}

func (n summaryNotifier) OnMinutesFailed(ctx context.Context, ev summarywriter.MinutesFailedEvent) {
	if n.app == nil {
		return
	}
	id := string(ev.ID)
	n.dropAudioAfterMinutes(ctx, id)
	state, _ := n.app.recordingState(ctx, id)
	text := n.app.noticeText(ctx)
	occurrence := minutesFailedKey(ev)
	_, _ = n.app.deliver(ctx, sessionport.DeliverRequest{
		Kind:          sessionport.DeliverMinutesFailed,
		OccurrenceKey: occurrence,
		Destinations: []string{
			sessionport.DestinationPhone, sessionport.DestinationFeishu, sessionport.DestinationChannels,
		},
		DomainRef:   sessionport.DomainRef{RecordingID: id},
		RecordingID: id,
		Link:        recordingLink(id),
		Title:       text.say("minutes_failed_title"),
		Body:        text.say("minutes_failed_body", "{name}", noticeName(id, state), "{reason}", text.failedReason(ev.Reason)),
	})
}

func (n summaryNotifier) OnDayRecapWritten(ctx context.Context, ev summarywriter.DayRecapWrittenEvent) ([]string, error) {
	if n.app == nil {
		return nil, errHostCapability
	}
	id := string(ev.ID)
	day := n.app.recordingDay(ctx, id)
	destinations := make([]string, 0, len(ev.PendingChannels))
	for _, ch := range ev.PendingChannels {
		switch ch {
		case "app":
			destinations = append(destinations, sessionport.DestinationPhone)
		case "feishu":
			destinations = append(destinations, sessionport.DestinationFeishu)
		case "channels":
			destinations = append(destinations, sessionport.DestinationChannels)
		}
	}
	if len(destinations) == 0 {
		return nil, nil
	}
	text := n.app.noticeText(ctx)
	body := ""
	if day != "" {
		if meetings, actions, err := n.app.dayRecapCounts(ctx, day); err == nil {
			body = text.say("recap_ready_body", "{day}", day, "{meetings}", strconv.Itoa(meetings), "{actions}", strconv.Itoa(actions))
		}
	}
	occurrence := "day_recap_" + cmp.Or(day, id) // one notice a day, whichever part or version it goes with
	res, err := n.app.deliver(ctx, sessionport.DeliverRequest{
		Kind:          sessionport.DeliverDayRecap,
		OccurrenceKey: occurrence,
		Destinations:  destinations,
		DomainRef:     sessionport.DomainRef{RecordingID: id},
		RecordingID:   id,
		Link:          recordingLink(id),
		Title:         text.say("recap_ready_title"),
		Body:          body,
	})
	if err != nil {
		return nil, err
	}
	took := make([]string, 0, len(res.Results))
	unknown := res.Unknown
	var failed error
	for _, r := range res.Results {
		receiptKey := r.Destination
		if receiptKey == sessionport.DestinationPhone {
			receiptKey = "app"
		}
		if strings.HasPrefix(receiptKey, sessionport.DestinationChannels+":") {
			continue
		}
		switch r.State {
		case "sent":
			took = append(took, receiptKey)
		case "held":
			// Held is durably accepted but copies stay gated; try the
			// remainder later without claiming a definite release.
			failed = errors.New("delivery held")
		case "unknown":
			unknown = true
		default:
			failed = fmt.Errorf("delivery %s: %s", r.State, r.Detail)
		}
	}
	if unknown {
		return took, errors.New("delivery outcome unknown")
	}
	if failed != nil {
		return took, failed
	}
	return took, nil
}

// recordingDay is the day recording id is of; "" for any other than an all-day one, or when it cannot be read.
func (a *runtimeApp) recordingDay(ctx context.Context, id string) string {
	docs, ok := a.docs.(interface {
		ReadMeta(context.Context, string) (*docwriter.Meta, error)
	})
	if !ok || docs == nil {
		return ""
	}
	meta, err := docs.ReadMeta(ctx, id)
	if err != nil || meta == nil {
		return ""
	}
	return meta.Day
}

// dayRecapCounts is what the recaps of day hold, whatever part of it they are of: the meetings the hub knows of, each
// once, and the suggested to-dos. A recap that cannot be read is left out, as the notice does not wait for it; when the
// recordings cannot be listed there is nothing to say.
func (a *runtimeApp) dayRecapCounts(ctx context.Context, day string) (meetings, actions int, err error) {
	ids, err := a.listRecordingIDs(ctx)
	if err != nil {
		return 0, 0, err
	}
	known := map[[2]string]bool{}
	for _, id := range ids {
		if a.recordingDay(ctx, id) != day {
			continue
		}
		recap, err := a.summaries.ReadRecap(ctx, id)
		if err != nil {
			continue
		}
		for _, entry := range recap.Timeline {
			if m := entry.Meeting; entry.Kind == "meeting" && m != nil && m.ID != "" {
				known[[2]string{m.Kind, m.ID}] = true
			}
		}
		actions += len(recap.Actions)
	}
	return len(known), actions, nil
}

// runtimeApp accessors -----------------------------------------------------

func (a *runtimeApp) deliver(ctx context.Context, req sessionport.DeliverRequest) (sessionport.DeliverResult, error) {
	if a == nil || a.sessions == nil {
		return sessionport.DeliverResult{}, errHostCapability
	}
	return a.sessions.Deliver(ctx, req)
}

func (a *runtimeApp) ensureSourceTodo(ctx context.Context, req sessionport.EnsureSourceTodoRequest) (sessionport.EnsureSourceTodoResult, error) {
	if a == nil || a.sessions == nil {
		return sessionport.EnsureSourceTodoResult{}, errHostCapability
	}
	return a.sessions.EnsureSourceTodo(ctx, req)
}

func (a *runtimeApp) stopGraceOr() time.Duration {
	if a != nil && a.stopGrace > 0 {
		return a.stopGrace
	}
	return 30 * time.Second
}

func (a *runtimeApp) askHoldOr() time.Duration {
	if a != nil && a.askHold > 0 {
		return a.askHold
	}
	return 20 * time.Second
}

func (a *runtimeApp) askTimeoutOr() time.Duration {
	if a != nil && a.askTimeout > 0 {
		return a.askTimeout
	}
	return 3 * time.Minute
}

func (a *runtimeApp) askLiveWaitOr() time.Duration {
	if a != nil && a.askLiveWait > 0 {
		return a.askLiveWait
	}
	return 15 * time.Second
}

func (a *runtimeApp) askLivePollOr() time.Duration {
	if a != nil && a.askLivePoll > 0 {
		return a.askLivePoll
	}
	return 250 * time.Millisecond
}

func (a *runtimeApp) guardKeepOr() time.Duration {
	if a != nil && a.guardKeep > 0 {
		return a.guardKeep
	}
	return time.Hour
}

func (a *runtimeApp) guardAutoEndOr() time.Duration {
	if a != nil && a.guardAutoEnd > 0 {
		return a.guardAutoEnd
	}
	return 10 * time.Minute
}

// hostModel maps the extension's fixed summary purposes onto the host's
// assigned model slots. The host binds the actual model; candidates and
// overrides are never accepted.
type hostModel struct {
	sessions *sessionport.Client
}

// longModelCallSeconds is how long the minutes and the recap of a recording may take the model: the most the host gives
// one call (model.complete's timeout_seconds). An hour of talk is minutes of writing.
const longModelCallSeconds = 600

// titleCallSeconds is a live title's: the answer is a few words.
const titleCallSeconds = 60

// limitSeconds is limit as model.complete's timeout_seconds, whole seconds from one up.
func limitSeconds(limit time.Duration) int { return max(1, int(math.Ceil(limit.Seconds()))) }

// stopMaxTokens is model.complete's stop_reason of an answer cut off at its length limit.
const stopMaxTokens = "max_tokens"

func (m *hostModel) CompleteJSON(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
	slot, seconds := "", 0
	switch purpose {
	case purposeMeetingMinutes:
		slot, seconds = sessionport.ModelSlotMinutes, longModelCallSeconds
	case purposeKBCompress:
		slot, seconds = sessionport.ModelSlotCompress, longModelCallSeconds
	case purposeMeetingTitle:
		slot, seconds = sessionport.ModelSlotTitle, titleCallSeconds
	case purposeMeetingAnswer:
		slot = sessionport.ModelSlotAnswer
	default:
		return nil, errors.New("unknown recording model purpose")
	}
	if m == nil || m.sessions == nil {
		return nil, summarywriter.ErrModelUnavailable
	}
	res, err := m.sessions.AssignedModel(ctx, slot, sessionport.ModelCompleteInput{
		System:    system,
		Messages:  []sessionport.ModelMessage{{Role: wire.ModelRoleUser, Content: user}},
		MaxTokens: maxTokens, TimeoutSeconds: seconds,
	})
	if err != nil {
		return nil, classifyModelError(err)
	}
	if res.StopReason == stopMaxTokens {
		return nil, fmt.Errorf("%w at %d tokens", summarywriter.ErrModelTruncated, maxTokens)
	}
	if len(res.JSON) > 0 {
		return res.JSON, nil
	}
	return []byte(res.Text), nil
}

// classifyModelError says what a failed call means for the recording (sessionport.ModelFailureOf): the model itself
// failed on this input, there is none to call now, or neither. A database's "connection refused" once counted as the
// model refusing, and three of those failed the minutes for good.
func classifyModelError(err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	class := summarywriter.ErrModelFailed
	switch sessionport.ModelFailureOf(err) {
	case sessionport.ModelNone:
		class = summarywriter.ErrModelUnavailable
	case sessionport.ModelPaused:
		class = summarywriter.ErrModelPaused
	case sessionport.ModelRefused:
		class = summarywriter.ErrModelRefused
	case sessionport.ModelTimedOut:
		class = summarywriter.ErrModelTimeout
	case sessionport.ModelNoJSON:
		class = summarywriter.ErrModelNoObject
	}
	return fmt.Errorf("%w: %w", class, err)
}

// askErrorOf is what the asker is told about a question the model did not answer.
func askErrorOf(ctx context.Context, err error) string {
	failure := sessionport.ModelFailureOf(err)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded), failure == sessionport.ModelTimedOut:
		return meetingroom.AskErrorModelTimeout
	case failure == sessionport.ModelNone, failure == sessionport.ModelPaused:
		return meetingroom.AskErrorModelUnavailable
	}
	return meetingroom.AskErrorModelError
}
