package recordingext

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/audioport"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/capturelive"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/kbport"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/livealgo"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/meetingroom"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/transcribeport"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	purposeMeetingMinutes = "meeting.minutes"
	purposeKBCompress     = "kb.compress"
	purposeMeetingTitle   = "meeting.title"
	purposeMeetingAnswer  = "meeting.answer"
	purposeMeetingRoom    = "meeting.room"
	hostEventWait         = 5 * time.Second
)

var errHostCapability = errors.New("recording host capability is unavailable")

// runtimeApp is the fully initialized dependency graph. The HTTP gateway does
// not publish its handler until this value is complete.
type runtimeApp struct {
	kb             *kbport.Client
	store          kbport.Store
	sessions       *sessionport.Client
	roomData       c5dRoomDataPort
	audio          *audioport.Client
	transcribe     *transcribeport.Client
	docs           recordingDocs
	summaries      *summarywriter.Service
	rooms          *meetingroom.Service
	capture        *capturelive.Service
	background     *backgroundRunner
	final          *finalCoordinator
	maintenance    *maintenanceLoop
	hub            *ext.Hub
	apiBroadcast   func(context.Context, string, any) error
	finalKick      func(context.Context, string)
	policySnapshot func(context.Context, string) (sessionport.PolicySnapshot, error)
	phoneMu        sync.Mutex
	phones         map[string]*phoneAudioSocket
	phoneLockMu    sync.Mutex
	phoneLocks     map[string]*phoneIDLock
	api            http.Handler

	owner ownerSettings

	gate admissionGate
	c5d  c5dRuntimeState

	// Ask bookkeeping: in-flight answer channels by recording/ask.
	askMu      sync.Mutex
	askRunning map[askRunKey]chan struct{}

	// Pipeline A (real-time auto-explainer): strictly isolated lock and timers.
	explainerMu sync.Mutex
	explainers  map[string]*explainerRunState

	// Pipeline B (direct private ask): strictly isolated lock and in-flight map.
	privateAskMu      sync.Mutex
	privateAskRunning map[privateAskRunKey]chan struct{}

	// The recordings the reminders look at (maintenance.go): the ones an upload left recording, and after a start or a
	// resume, until guardScanned, every stored one once.
	guardMu      sync.Mutex
	guardIDs     map[string]struct{}
	guardScanned bool

	// The meetings a bot had open when this process started (openCaptures), nil until they were looked for.
	capturesMu   sync.Mutex
	captureIDs   []string
	captureFound bool

	looks   roomLooks
	roomNow func() time.Time // nil: the real clock

	// Tunables (zero uses the production defaults; tests may shorten them).
	zone              *time.Location
	stopGrace         time.Duration
	askHold           time.Duration
	askTimeout        time.Duration
	askLiveWait       time.Duration
	askLivePoll       time.Duration
	guardKeep         time.Duration
	guardAutoEnd      time.Duration
	guardEvery        time.Duration
	explainerInterval time.Duration
	explainerMinChars int
	explainerTimeout  time.Duration
	explainerMaxItems int
	privateAskHold    time.Duration
	privateAskTimeout time.Duration
}

// phoneIDLock is a reference-counted per-recording mutex serializing phone
// audio writes with stop-driven closure.
type phoneIDLock struct {
	mu   sync.Mutex
	refs int
}

func (a *runtimeApp) lockPhoneID(id string) func() {
	a.phoneLockMu.Lock()
	if a.phoneLocks == nil {
		a.phoneLocks = map[string]*phoneIDLock{}
	}
	l := a.phoneLocks[id]
	if l == nil {
		l = &phoneIDLock{}
		a.phoneLocks[id] = l
	}
	l.refs++
	a.phoneLockMu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		a.phoneLockMu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(a.phoneLocks, id)
		}
		a.phoneLockMu.Unlock()
	}
}

// kickFinal wakes the final-pass coordinator for id (set by C5c2 PR C). The
// hook is optional so media routes can run in isolation.
func (a *runtimeApp) kickFinal(ctx context.Context, id string) {
	if a != nil && a.finalKick != nil {
		a.finalKick(ctx, id)
	}
}

func newRuntimeApp(hub *ext.Hub, token string) (*runtimeApp, error) {
	kb, err := kbport.FromEnv()
	if err != nil {
		return nil, err
	}
	sessions, err := sessionport.FromEnv()
	if err != nil {
		return nil, err
	}
	audio, err := audioport.FromEnv()
	if err != nil {
		return nil, err
	}
	transcribe, err := transcribeport.FromEnv()
	if err != nil {
		return nil, err
	}

	app := &runtimeApp{
		kb: kb, store: kb, sessions: sessions, roomData: sessions, audio: audio, transcribe: transcribe,
		hub: hub,
		apiBroadcast: func(ctx context.Context, event string, payload any) error {
			return hub.APIBroadcast(ctx, event, payload)
		},
		policySnapshot: sessions.PolicySnapshot,
	}
	notifier := summaryNotifier{app: app}
	docs, summaries := summarywriter.NewWithDocs(kb, &hostModel{sessions: sessions}, app.uploadRules(),
		summarywriter.WithNotifier(summarywriter.Notifier{
			OnMinutesWritten:  notifier.OnMinutesWritten,
			OnMinutesFailed:   notifier.OnMinutesFailed,
			OnDayRecapWritten: notifier.OnDayRecapWritten,
		}),
		summarywriter.WithOwnerFrom(app.owner.get),
		summarywriter.WithPushChannels("app", "feishu", "channels"),
	)
	app.docs, app.summaries = docs, summaries
	agent := &sessionAgentPort{app: app}
	settings := &sessionSettings{app: app}
	finder := &sessionFollowupFinder{app: app}
	rooms := meetingroom.New(
		meetingroom.WithSessions(sessions),
		meetingroom.WithDocs(docs),
		meetingroom.WithSummaries(summaries),
		meetingroom.WithTitles(summaries),
		meetingroom.WithAgents(agent),
		meetingroom.WithSettings(settings),
		meetingroom.WithFollowupFinder(finder),
		meetingroom.WithNotifier(&sessionMeetingNotifier{app: app}),
		meetingroom.WithEventSink(publishMeetingEvent(hub)),
	)
	app.rooms = rooms
	capture, err := capturelive.New(
		capturelive.WithToken(token),
		capturelive.WithAudioClient(audio),
		capturelive.WithTranscriptionClient(transcribe),
		capturelive.WithDocWriter(captureDocs{docs, app}),
		capturelive.WithOwnerAskedHandler(docs.MarkCaptureOwnerAsked),
		capturelive.WithCaptionAskHandler(app.captionAsk),
		capturelive.WithLiveEventSink(publishFeedEvent(hub)),
		capturelive.WithLiveHints(app.liveHints),
		capturelive.WithOpenCaptures(app.openCaptures),
		capturelive.WithHubSegments(func(ctx context.Context, id string) ([]livealgo.TranscriptSegment, livealgo.TranscriptTiming, error) {
			h, err := docs.ReadHubTranscript(ctx, id)
			return algoSegments(h.Segments), livealgo.TranscriptTiming(h.Timing), err
		}),
	)
	if err != nil {
		return nil, err
	}
	app.capture = capture
	ticker := time.NewTicker(backgroundPoll)
	app.background = newBackgroundRunner(summaries, ticker.C)
	app.background.before = app.readOwner
	finalTicker := time.NewTicker(finalEveryDefault)
	app.final = newFinalCoordinator(app, finalTicker.C)
	app.finalKick = func(context.Context, string) { app.final.kick() }
	maintenanceTicker := time.NewTicker(app.guardEveryOr())
	app.maintenance = newMaintenanceLoop(app, maintenanceTicker.C)
	app.api = newRecordingAPI(app)
	return app, nil
}

// What a live job's start carries as its glossary at most.
const (
	glossaryMost     = 256
	glossaryTermMost = 80
)

// liveHints is what recording id's live job starts with: the recording's
// language, and as spellings its title, its calendar title and attendees, then
// the owner's glossary. What cannot be read is left out: the job runs without it.
func (a *runtimeApp) liveHints(ctx context.Context, id string) (language string, glossary []string) {
	var terms []string
	if state, err := a.recordingState(ctx, id); err == nil && state.Meta != nil {
		language = strings.TrimSpace(state.Meta.Language)
		terms = append(terms, state.Meta.Title)
		if c := state.Meta.Calendar; c != nil {
			terms = append(append(terms, c.Title), c.Attendees...)
		}
	}
	if a.policySnapshot != nil {
		if policy, err := a.policySnapshot(ctx, id); err == nil {
			terms = append(terms, policy.Glossary...)
		}
	}
	return language, glossaryTerms(terms)
}

// glossaryTerms puts each term on one line and drops blanks, repeats (whatever
// their case), terms that are too long and what is past the limit.
func glossaryTerms(terms []string) []string {
	var out []string
	for _, t := range terms {
		t = strings.Join(strings.Fields(t), " ")
		if t == "" || utf8.RuneCountInString(t) > glossaryTermMost ||
			slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, t) }) {
			continue
		}
		if out = append(out, t); len(out) == glossaryMost {
			break
		}
	}
	return out
}

func (a *runtimeApp) drainStatus() wire.DrainResult {
	captureQuiescing, captureActive := true, 0
	if a.capture != nil {
		st := a.capture.Status()
		captureQuiescing, captureActive = st.Quiescing, st.Active
	}
	bgPaused, bgActive := true, 0
	if a.background != nil {
		bgPaused, bgActive = a.background.status()
	}
	finPaused, finActive := a.final.status()
	maintPaused, maintActive := a.maintenance.status()
	gateQuiescing, gateActive := a.gate.status()
	captureStatus := struct {
		Quiescing bool
		Active    int
	}{captureQuiescing, captureActive}
	totalActive := captureStatus.Active + bgActive + finActive + maintActive + gateActive
	quiescent := captureStatus.Quiescing && bgPaused && finPaused && maintPaused && gateQuiescing
	drained := quiescent && totalActive == 0
	committing := totalActive > 0
	phones := 0
	phoneIDs := []string{}
	if a.phones != nil {
		a.phoneMu.Lock()
		phones = len(a.phones)
		for id := range a.phones {
			phoneIDs = append(phoneIDs, id)
		}
		a.phoneMu.Unlock()
	}
	captureIDs := []string{}
	if a.capture != nil {
		captureIDs = a.capture.SnapshotActive("")
	}
	detailValue := c5dDrainDetail{
		ActivationPending: a.c5dActivationPending(),
		ActiveCaptures:    captureStatus.Active,
		PhoneStreams:      phones,
		OpenFeeds:         captureStatus.Active,
		InFlight:          gateActive,
		Deliveries:        bgActive + finActive + maintActive,
		PhoneIDs:          phoneIDs,
		CaptureIDs:        captureIDs,
	}
	rawDetail, _ := json.Marshal(detailValue)
	return wire.DrainResult{
		Drained:       drained,
		SafeToCutover: drained,
		Committing:    committing,
		Detail:        string(rawDetail),
	}
}

// resumeAdmission reopens every admission gate after a canceled or timed-out
// drain and coalesces a rescan so retained work is picked up on the same
// instance.
func (a *runtimeApp) resumeAdmission() {
	if a.c5dActivationPending() {
		return
	}
	if a.capture != nil {
		a.capture.Resume()
	}
	if a.background != nil {
		a.background.resume()
	}
	a.final.resume()
	a.maintenance.resume()
	a.gate.resume()
}

type liveAPIEvent struct {
	RecordingID string           `json:"recording_id"`
	Changed     []string         `json:"changed,omitempty"`
	Revs        map[string]int64 `json:"revs,omitempty"`
}

func publishMeetingEvent(hub *ext.Hub) meetingroom.EventSink {
	return func(ev meetingroom.MeetingEvent) {
		ctx, cancel := context.WithTimeout(context.Background(), hostEventWait)
		defer cancel()
		_ = hub.APIBroadcast(ctx, "meeting_live", liveAPIEvent{
			RecordingID: ev.RecordingID, Changed: ev.Changed, Revs: ev.Revs,
		})
	}
}

type feedAPIEvent struct {
	RecordingID string `json:"recording_id"`
	capturelive.FeedEvent
}

func publishFeedEvent(hub *ext.Hub) func(string, capturelive.FeedEvent) {
	return func(id string, ev capturelive.FeedEvent) {
		ctx, cancel := context.WithTimeout(context.Background(), hostEventWait)
		defer cancel()
		_ = hub.APIBroadcast(ctx, "meeting_live", feedAPIEvent{RecordingID: id, FeedEvent: ev})
	}
}

// publishLiveEvent announces that recording id's live-view parts changed with
// their current revisions. It runs after the durable write it describes.
func (a *runtimeApp) publishLiveEvent(id string, changed []string, revs map[string]int64) {
	if a == nil || len(changed) == 0 {
		return
	}
	broadcast := a.apiBroadcast
	if broadcast == nil && a.hub != nil {
		broadcast = a.hub.APIBroadcast
	}
	if broadcast == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), hostEventWait)
	defer cancel()
	_ = broadcast(ctx, "meeting_live", liveAPIEvent{
		RecordingID: id, Changed: changed, Revs: revs,
	})
}
