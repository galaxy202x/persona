package app

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The "Fleet" Live Activity (docs/apple/live-activity.md): one activity per phone, on the lock screen and in the Dynamic
// Island, summing up every agent that needs you, is working, or finished unseen. The hub computes the state
// (FleetState, the activity's ContentState) from what it already knows and pushes it over APNs (push type
// liveactivity) to each device's activity token; push-to-start opens one when the app is not running.
//
// Budget: Apple throttles activity updates (numbers unpublished), and each one redraws the island and the lock screen
// on the phone. So what needs the user (a request arriving, or answered) goes out at once; anything else is merged
// for FleetCoalesce and reaches a device at most every FleetMinGap; the timer (working since…) runs on the phone; a
// phone whose app is open draws the activity itself from the fleet events and gets no push; and nothing is sent
// while nothing changes except a refresh before the content goes stale (docs/apple/live-activity.md "Push cadence").

const (
	FleetCoalesce = 2500 * time.Millisecond
	// FleetMinGap: an ordinary change (counts, titles, the assistant, an agent done) reaches a device at most this
	// often, so a device's activity is at most FleetMinGap + FleetCoalesce behind the hub (TestFleetPacingBound).
	FleetMinGap  = 30 * time.Second
	FleetRefresh = 10 * time.Minute // resend unchanged content to a device this long after its last push
	// FleetOpenFresh: how long after the last fleet event an app that went to the background is sure its activity is
	// not stale. An open app only updates its activity when what it shows changes or it is within 5 minutes of its
	// stale-date (LiveActivityController.worthUpdating), so 5 minutes is all it is sure of; a minute less for the
	// tick and the push to arrive.
	FleetOpenFresh  = 4 * time.Minute
	FleetEndAfter   = time.Minute     // empty this long: end the activity
	FleetDoneLinger = 5 * time.Minute // only finished agents left: keep showing them this long
	FleetMaxAge     = 8 * time.Hour   // the system ends an activity after about this long; past it, start a new one
	// FleetRetireBefore: an activity this close to FleetMaxAge is ended by the hub, while its token still reaches it, so the
	// one that replaces it never sits beside a card iOS ended but left on the Lock Screen (#12982).
	FleetRetireBefore = 20 * time.Minute

	// WidgetGap and WidgetHeartbeat pace silent background widget wakes (#5664, #5721).
	WidgetGap       = 15 * time.Minute
	WidgetHeartbeat = 55 * time.Minute

	defaultLiveStoreTimeout    = 5 * time.Second
	defaultLiveMetricsInterval = 60 * time.Second
	defaultLiveAnswerLimit     = 1024

	deviceKindMac   = "mac"
	deviceKindWatch = "watch"
)

// StartResult reports what came of a push-to-start attempt once its retries finish.
// Exported alias to int keeps app-named-primitive at zero.
type StartResult = int

const (
	StartAccepted StartResult = iota // APNs or relay accepted the start push
	StartRefused                     // never sent, or APNs/relay answered non-200 (410 included)
	StartUnknown                     // no answer (network error/timeout): may still be on the phone
)

// LiveActivityStore is the narrow persistence port used by LiveActivities.
type LiveActivityStore interface {
	LiveActivities(ctx context.Context) ([]db.LiveActivity, error)
	SaveLiveActivity(ctx context.Context, v db.LiveActivity) error
	ClaimLiveActivityStart(ctx context.Context, device, startToken string, at time.Time, cooldown, maxAge time.Duration) (time.Time, bool, error)
	HoldLiveActivityStart(ctx context.Context, device string, asOf time.Time, hold time.Duration) (bool, error)
}

// LiveActivityConfig wires LiveActivities to its hub ports without depending on *Hub.
// Exported alias over an unexported struct keeps app-exported-record at zero.
type LiveActivityConfig = liveActivityConfig

type liveActivityConfig struct {
	Store                func() LiveActivityStore
	WriteGate            func() WriteGate
	SpawnWorker          func(func())
	FleetLive            func() (assistantwire.FleetState, assistantwire.FleetStats, string)
	BroadcastFleet       func(assistantwire.FleetState)
	MetricsInterval      func() time.Duration
	UserLang             func() i18n.Lang
	IsMember             func() bool
	DRQuarantined        func() bool
	PhoneOpen            func(device string) bool
	DesktopOnline        func() bool
	PrivateOnly          func() bool
	Device               func(id string) (db.Device, bool)
	ListDevices          func() []db.Device
	Reachable            func(d db.Device) bool
	DevicePrefs          func(raw json.RawMessage) LiveActivityPrefs
	InQuiet              func(raw json.RawMessage) bool
	IsRevoked            func(credential string) bool
	PrincipalID          func(ctx context.Context) string
	DeviceRegSnapshot    func(id string) (RegSnapshot, bool)
	RegistrationStale    func(device string, snap RegSnapshot) bool
	DevicesForCredential func(credential string) (owned map[string]db.Device, snaps map[string]RegSnapshot, active map[string]struct{})
	SendLiveActivity     func(d db.Device, token string, payload map[string]any, priority string, gone func()) <-chan struct{}
	SendStart            func(d db.Device, token string, payload map[string]any, gone func(), outcome func(StartResult)) <-chan struct{}
	WidgetDevices        func() []string
	WakeWidgets          func(ids map[string]bool)
	Logf                 func(format string, args ...any)
	IdentityLabel        func(device string) string
	Now                  func() time.Time
	MinGap               time.Duration
	StoreTimeout         time.Duration
	AnswerLimit          int
}

// WidgetCounts combines fleet counts with an intake revision. The revision belongs only to widgets,
// so recording a drink never changes the fleet or causes a Live Activity update.
type WidgetCounts = widgetCounts

type widgetCounts struct {
	NeedsYou, Working, Unread int
	Intake                    uint64
}

// WidgetCountsOf extracts fleet widget counts from st with a zero intake revision.
func WidgetCountsOf(st assistantwire.FleetState) WidgetCounts {
	return WidgetCounts{NeedsYou: st.NeedsYou, Working: st.Working, Unread: st.Unread}
}

// WidgetWaker remembers, per device, the counts its Home Screen widgets were last
// brought up to date with and when (#5664, #5721). All fields are unexported.
type WidgetWaker struct {
	intake atomic.Uint64
	mu     sync.Mutex
	told   map[string]WidgetCounts
	at     map[string]time.Time
}

// IntakeRevision returns the current monotonic intake revision.
func (w *WidgetWaker) IntakeRevision() uint64 { return w.intake.Load() }

// NextIntake advances the monotonic intake revision and returns the new value.
func (w *WidgetWaker) NextIntake() uint64 { return w.intake.Add(1) }

// Due reports whether device's widgets need a wake at now for counts c.
func (w *WidgetWaker) Due(device string, c WidgetCounts, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	told, ok := w.told[device]
	if !ok {
		return true // since the hub started nothing is known of what it shows: once, to be sure
	}
	since := now.Sub(w.at[device])
	switch {
	case c.NeedsYou != told.NeedsYou:
		return true
	case c != told:
		return since >= WidgetGap
	default:
		return since >= WidgetHeartbeat
	}
}

// Wrote records that device's app wrote its widgets with counts c at now.
func (w *WidgetWaker) Wrote(device string, c WidgetCounts, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.told == nil {
		w.told, w.at = map[string]WidgetCounts{}, map[string]time.Time{}
	}
	w.told[device], w.at[device] = c, now
}

// Forget drops a device that no longer has widgets or was signed out.
func (w *WidgetWaker) Forget(device string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.told, device)
	delete(w.at, device)
}

type liveActivitySave struct {
	row db.LiveActivity
	reg RegSnapshot
}

type liveStartAttempt struct {
	claimedAt, cooldownUntil time.Time
	refused                  bool
}

// phoneAnswer is one register_phone: the push id it named, its connection's credential, and when it arrived.
type phoneAnswer struct {
	pushID, credential string
	at                 time.Time
}

// LiveActivities owns the stateful Fleet Live Activity and Home Screen widget
// wake delivery runtime.
//
// Lock boundaries are strictly independent of Pusher and WebPusher:
//   - mu guards in-memory activity rows, registration snapshots, pacing/dedup
//     maps, fleet episode timers, and repair/resend flags.
//   - answerMu guards the asynchronous register_phone hold-lift queue.
//   - holds (DeferredHolds) owns start-hold pause/resume FIFO ordering and
//     revocation invalidation.
//   - saves (DeviceSaves) owns per-device serialized persistence with
//     registration-fenced revocation invalidation (caller order: mu -> saves.mu).
//   - widgets (WidgetWaker) owns independent widget wake pacing state.
//
// Host callbacks that inspect Pusher (Device, ListDevices, DeviceRegSnapshot,
// DevicesForCredential) are always invoked outside mu so p.mu is released
// before mu is acquired.
type LiveActivities struct {
	cfg    liveActivityConfig
	signal chan struct{}

	mu        sync.Mutex
	rows      map[string]db.LiveActivity // device -> its activity
	rowRegs   map[string]RegSnapshot     // device -> registration snapshot owning rows[device]
	coal      FleetCoalescer
	shown     []byte          // last state broadcast to the open apps
	resend    map[string]bool // only devices whose activity settings changed
	last      assistantwire.FleetState
	emptyAt   time.Time // since when the fleet has been over (empty, or only finished agents for a while)
	doneSince time.Time
	// answeredAt: when the assistant stopped answering last (zero: not since the fleet started over). An activity that
	// shows it stays FleetEndAfter after that, as one does after the fleet empties (#4398).
	answeredAt time.Time
	episode    int                  // bumps each time the fleet becomes active after being over
	started    map[string]int       // device -> episode it was push-started in (once per episode)
	sent       map[string][]byte    // device -> the content-state it last got
	sentAt     map[string]time.Time // device -> when
	stats      []byte               // last numbers broadcast to the open apps

	deferred      map[string]time.Time        // device -> last logged start deadline from the store
	startAttempts map[string]liveStartAttempt // device -> rolling cooldown and last confirmed outcome of local starts
	// The last fleet broadcast to the open apps, and when: what an app that closed its connection cleanly (gone to
	// the background) left its activity showing (PhoneLeft).
	shownState    assistantwire.FleetState
	shownStats    assistantwire.FleetStats
	shownAt       time.Time
	shownIntake   uint64        // the last intake revision the open apps were sent (IntakeSent)
	repair        bool          // a device's activity shows something unknown: flush without waiting for a change
	widgets       WidgetWaker   // which phones' Home Screen widgets to wake, and when
	widgetChanges chan struct{} // intake revisions wake widgets without offering Live Activity content
	// wake: when the run loop's timer goes off next (zero: not set), for a merge or a device's turn after FleetMinGap.
	wake         time.Time
	now          func() time.Time
	minGap       time.Duration // FleetMinGap (0 in replay tests)
	storeTimeout time.Duration // bounds each token write; tests shorten it
	answerLimit  int
	// answers: the phones whose apps registered (register_phone), waiting for their holds to be lifted off the app's
	// read loop (PhoneConnectedLater); answering while a goroutine drains them.
	answerMu  sync.Mutex
	answers   []phoneAnswer
	answering bool
	// holds and saves own Live Activity pause/resume ordering and per-device
	// serialized persistence with registration-fenced revocation invalidation.
	holds DeferredHolds
	saves DeviceSaves[liveActivitySave]
}

// NewLiveActivities constructs a LiveActivities runtime wired to cfg.
func NewLiveActivities(cfg LiveActivityConfig) *LiveActivities {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	minGap := cfg.MinGap
	if minGap <= 0 {
		minGap = FleetMinGap
	}
	storeTimeout := cfg.StoreTimeout
	if storeTimeout <= 0 {
		storeTimeout = defaultLiveStoreTimeout
	}
	answerLimit := cfg.AnswerLimit
	if answerLimit <= 0 {
		answerLimit = defaultLiveAnswerLimit
	}
	return &LiveActivities{
		cfg:           cfg,
		signal:        make(chan struct{}, 1),
		widgetChanges: make(chan struct{}, 1),
		rows:          map[string]db.LiveActivity{},
		rowRegs:       map[string]RegSnapshot{},
		started:       map[string]int{},
		deferred:      map[string]time.Time{},
		startAttempts: map[string]liveStartAttempt{},
		sent:          map[string][]byte{},
		sentAt:        map[string]time.Time{},
		now:           now,
		minGap:        minGap,
		storeTimeout:  storeTimeout,
		answerLimit:   answerLimit,
	}
}

func (la *LiveActivities) currentStore() LiveActivityStore {
	if la == nil || la.cfg.Store == nil {
		return nil
	}
	return la.cfg.Store()
}

func (la *LiveActivities) writeGate() WriteGate {
	if la == nil || la.cfg.WriteGate == nil {
		return WriteGate{}
	}
	return la.cfg.WriteGate()
}

func (la *LiveActivities) logf(format string, args ...any) {
	if la != nil && la.cfg.Logf != nil {
		la.cfg.Logf(format, args...)
	}
}

func (la *LiveActivities) identityLabel(device string) string {
	if la != nil && la.cfg.IdentityLabel != nil {
		return la.cfg.IdentityLabel(device)
	}
	return device
}

func (la *LiveActivities) nowTime() time.Time {
	if la == nil {
		return time.Now()
	}
	la.mu.Lock()
	fn := la.now
	la.mu.Unlock()
	if fn == nil {
		return time.Now()
	}
	return fn()
}

// Now returns the runtime's current clock reading.
func (la *LiveActivities) Now() time.Time { return la.nowTime() }

// SetClock overrides the clock used by the runtime.
func (la *LiveActivities) SetClock(now func() time.Time) {
	if la == nil {
		return
	}
	if now == nil {
		now = time.Now
	}
	la.mu.Lock()
	la.now = now
	la.mu.Unlock()
}

func (la *LiveActivities) minGapDuration() time.Duration {
	la.mu.Lock()
	d := la.minGap
	la.mu.Unlock()
	return d
}

// SetMinGap overrides the minimum per-device gap for ordinary updates (0 disables the gap).
func (la *LiveActivities) SetMinGap(d time.Duration) {
	if la == nil {
		return
	}
	la.mu.Lock()
	la.minGap = d
	la.mu.Unlock()
}

func (la *LiveActivities) storeTimeoutDuration() time.Duration {
	la.mu.Lock()
	d := la.storeTimeout
	la.mu.Unlock()
	return d
}

// SetStoreTimeout overrides the per-write storage timeout.
func (la *LiveActivities) SetStoreTimeout(d time.Duration) {
	if la == nil || d <= 0 {
		return
	}
	la.mu.Lock()
	la.storeTimeout = d
	la.mu.Unlock()
}

func (la *LiveActivities) isMember() bool {
	return la != nil && la.cfg.IsMember != nil && la.cfg.IsMember()
}

func (la *LiveActivities) isDRQuarantined() bool {
	return la != nil && la.cfg.DRQuarantined != nil && la.cfg.DRQuarantined()
}

func (la *LiveActivities) phoneOpen(device string) bool {
	return la != nil && la.cfg.PhoneOpen != nil && la.cfg.PhoneOpen(device)
}

func (la *LiveActivities) desktopOnline() bool {
	return la != nil && la.cfg.DesktopOnline != nil && la.cfg.DesktopOnline()
}

func (la *LiveActivities) privateOnly() bool {
	return la != nil && la.cfg.PrivateOnly != nil && la.cfg.PrivateOnly()
}

func (la *LiveActivities) device(id string) (db.Device, bool) {
	if la == nil || la.cfg.Device == nil {
		return db.Device{}, false
	}
	return la.cfg.Device(id)
}

func (la *LiveActivities) listDevices() []db.Device {
	if la == nil || la.cfg.ListDevices == nil {
		return nil
	}
	return la.cfg.ListDevices()
}

func (la *LiveActivities) reachable(d db.Device) bool {
	if la == nil || la.cfg.Reachable == nil {
		return true
	}
	return la.cfg.Reachable(d)
}

func (la *LiveActivities) devicePrefs(raw json.RawMessage) LiveActivityPrefs {
	if la != nil && la.cfg.DevicePrefs != nil {
		return la.cfg.DevicePrefs(raw)
	}
	return LiveActivityPrefs{LiveActivity: true, IslandLeft: IslandSlotStatus, IslandRight: IslandSlotStatus}
}

func (la *LiveActivities) inQuiet(raw json.RawMessage) bool {
	return la != nil && la.cfg.InQuiet != nil && la.cfg.InQuiet(raw)
}

func (la *LiveActivities) isRevoked(credential string) bool {
	return la != nil && credential != "" && la.cfg.IsRevoked != nil && la.cfg.IsRevoked(credential)
}

func (la *LiveActivities) principalID(ctx context.Context) string {
	if la == nil || ctx == nil || la.cfg.PrincipalID == nil {
		return ""
	}
	return la.cfg.PrincipalID(ctx)
}

func (la *LiveActivities) deviceRegSnapshot(id string) (RegSnapshot, bool) {
	if la == nil || la.cfg.DeviceRegSnapshot == nil {
		return RegSnapshot{}, false
	}
	return la.cfg.DeviceRegSnapshot(id)
}

func (la *LiveActivities) isSaveStale(s liveActivitySave) bool {
	if la == nil || la.cfg.RegistrationStale == nil {
		return false
	}
	return la.cfg.RegistrationStale(s.row.DeviceID, s.reg)
}

func (la *LiveActivities) metricsInterval() time.Duration {
	if la != nil && la.cfg.MetricsInterval != nil {
		if d := la.cfg.MetricsInterval(); d > 0 {
			return d
		}
	}
	return defaultLiveMetricsInterval
}

func (la *LiveActivities) userLang() i18n.Lang {
	if la != nil && la.cfg.UserLang != nil {
		return la.cfg.UserLang()
	}
	return i18n.Default
}

func (la *LiveActivities) fleetLiveOf() (assistantwire.FleetState, assistantwire.FleetStats, string) {
	if la == nil || la.cfg.FleetLive == nil {
		return assistantwire.FleetState{}, assistantwire.FleetStats{}, ""
	}
	return la.cfg.FleetLive()
}

func (la *LiveActivities) persistRow(ctx context.Context, s liveActivitySave) error {
	store := la.currentStore()
	if store == nil {
		return nil
	}
	sctx, cancel := context.WithTimeout(ctx, la.storeTimeoutDuration())
	defer cancel()
	err := store.SaveLiveActivity(sctx, s.row)
	if err != nil {
		la.logf("save live activity: %v", err)
	}
	return err
}

// Load populates the in-memory activity table from durable storage.
func (la *LiveActivities) Load(ctx context.Context) {
	store := la.currentStore()
	if store == nil {
		return
	}
	list, err := store.LiveActivities(ctx)
	if err != nil {
		la.logf("load live activities: %v", err)
		return
	}
	la.mu.Lock()
	for _, v := range list {
		la.rows[v.DeviceID] = v
	}
	la.mu.Unlock()
}

// Changed wakes the run loop after a fleet or activity change. Safe to call under outer locks; never blocks.
func (la *LiveActivities) Changed() {
	if la == nil {
		return
	}
	select {
	case la.signal <- struct{}{}:
	default:
	}
}

// Signal exposes the read-only wake channel for tests observing Changed signals.
func (la *LiveActivities) Signal() <-chan struct{} {
	if la == nil {
		return nil
	}
	return la.signal
}

// WidgetChanges exposes the read-only intake wake channel for tests.
func (la *LiveActivities) WidgetChanges() <-chan struct{} {
	if la == nil {
		return nil
	}
	return la.widgetChanges
}

// SettingsChanged refreshes only what this device's activity actually displays.
// Notification and translation choices, and identical retries, need no activity push.
func (la *LiveActivities) SettingsChanged(device string, before, after LiveActivityPrefs) {
	if la == nil {
		return
	}
	st, stats, _ := la.fleetLiveOf()
	old, _ := json.Marshal(ForDevice(st, before, stats))
	next, _ := json.Marshal(ForDevice(st, after, stats))
	if before.LiveActivity == after.LiveActivity && bytes.Equal(old, next) {
		return
	}
	la.mu.Lock()
	if la.resend == nil {
		la.resend = map[string]bool{}
	}
	la.resend[device] = true
	if !before.LiveActivity && after.LiveActivity {
		// Re-enabled: its previous activity may have ended while pushes were off.
		delete(la.sent, device)
		delete(la.sentAt, device)
		delete(la.started, device)
	}
	la.mu.Unlock()
	la.Changed()
}

// Snapshot returns the current fleet state reported by the host.
func (la *LiveActivities) Snapshot() assistantwire.FleetState {
	st, _, _ := la.fleetLiveOf()
	return st
}

// FleetStats returns the current island stats reported by the host.
func (la *LiveActivities) FleetStats() assistantwire.FleetStats {
	_, stats, _ := la.fleetLiveOf()
	return stats
}

// OfferState offers st to the coalescer (exposed for replay and pacing tests).
func (la *LiveActivities) OfferState(st assistantwire.FleetState) (now, schedule bool) {
	return la.coal.Offer(st)
}

// Run executes the Live Activity and widget wake loop until ctx is canceled.
func (la *LiveActivities) Run(ctx context.Context) {
	la.Load(ctx)
	la.Changed() // restart reconstructs any deferred start from the current fleet, not an old payload
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	timer.Stop()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-la.widgetChanges:
			la.WakeWidgets(la.Snapshot())
		case <-la.signal:
			la.mu.Lock()
			resend, repair := la.resend, la.repair
			la.resend, la.repair = nil, false
			la.mu.Unlock()
			st := la.Snapshot()
			if b, _ := json.Marshal(st); !bytes.Equal(b, la.shown) { // the open app updates its activity itself
				la.shown = b
				la.Broadcast(st)
			}
			la.WakeWidgets(st)
			now, schedule := la.coal.Offer(st)
			switch {
			case now:
				la.wakeAt(timer, la.Flush(st, true, false))
			case schedule:
				la.wakeAt(timer, la.nowTime().Add(FleetCoalesce))
			case repair:
				la.wakeAt(timer, la.Flush(st, false, false))
			}
			if len(resend) > 0 {
				// Ordinary and urgent fleet changes keep their own delivery above.
				// A settings refresh bypasses the gap only for these devices; the
				// existing timer still flushes anything other devices have pending.
				la.wakeAt(timer, la.Flush(st, false, false, slices.Sorted(maps.Keys(resend))...))
			}
		case <-timer.C:
			la.wake = time.Time{}
			la.wakeAt(timer, la.Flush(la.Snapshot(), false, false))
		case <-tick.C:
			la.Tick()
		}
	}
}

// wakeAt sets the run loop's timer for t, unless it goes off sooner already (zero t: nothing to do).
func (la *LiveActivities) wakeAt(timer *time.Timer, t time.Time) {
	if t.IsZero() || (!la.wake.IsZero() && !t.Before(la.wake)) {
		return
	}
	la.wake = t
	timer.Reset(max(t.Sub(la.nowTime()), time.Millisecond))
}

// Broadcast sends the open apps the fleet with every number (each app picks what its own settings show).
func (la *LiveActivities) Broadcast(st assistantwire.FleetState) {
	stats := la.FleetStats()
	now := la.nowTime()
	la.mu.Lock()
	la.shownState, la.shownStats, la.shownAt = st, stats, now
	la.mu.Unlock()
	st.Stats = &stats
	la.stats, _ = json.Marshal(stats)
	if la.cfg.BroadcastFleet != nil {
		la.cfg.BroadcastFleet(st)
	}
}

// Tick ends activities that have been over for a while, retires aging ones,
// refreshes activities about to go stale, and updates island metrics.
func (la *LiveActivities) Tick() {
	if la.isMember() || la.isDRQuarantined() { // the center's Live Activity is the group's (mesh_group.go)
		return
	}
	la.WakeWidgets(la.Snapshot()) // a change held back for WidgetGap, the heartbeat
	now := la.nowTime()
	la.Retire(now)
	la.mu.Lock()
	over := !la.emptyAt.IsZero() && now.Sub(la.emptyAt) >= FleetEndAfter
	doneLong := la.last.Phase == "done" && !la.doneSince.IsZero() && now.Sub(la.doneSince) >= FleetDoneLinger
	// The assistant answering, or done less than FleetEndAfter ago, holds the activities that show it (#4398).
	answering := la.last.Assistant || (!la.answeredAt.IsZero() && now.Sub(la.answeredAt) < FleetEndAfter)
	last := la.last
	la.mu.Unlock()
	switch {
	case (over || doneLong) && !answering:
		la.end(nil)
		return
	case over || doneLong:
		la.end(ShowsAssistant) // the others have nothing left to show
	}
	if !FleetEmpty(last) || last.Assistant {
		if !la.coal.Pending() { // a change is being merged: its flush refreshes too, next tick otherwise
			la.refresh(last, now)
		}
		la.Metrics(last, now)
	}
}

// refresh resends last (the state the last flush went with) to each device whose activity has had no push for
// FleetRefresh, before it goes stale (FleetStaleIn) and shows "waiting for the hub" without its buttons. Counted per
// device: a flush that pushed nothing to it (the change was one its island does not show, or went to another device)
// does not put it off (#4154). Not the snapshot: a request arriving that the run loop has not flushed yet goes out
// with its own urgent push, which a low priority refresh carrying it first would make look already sent.
func (la *LiveActivities) refresh(last assistantwire.FleetState, now time.Time) {
	la.mu.Lock()
	rows := make([]db.LiveActivity, 0, len(la.rows))
	for _, r := range la.rows {
		if r.PushToken != "" && now.Sub(r.StartedAt) < FleetMaxAge && now.Sub(la.sentAt[r.DeviceID]) >= FleetRefresh {
			rows = append(rows, r)
		}
	}
	la.mu.Unlock()
	if len(rows) == 0 {
		return
	}
	stats := la.FleetStats()
	for _, r := range rows {
		d, ok := la.device(r.DeviceID)
		prefs := la.devicePrefs(d.Prefs)
		if !ok || !prefs.LiveActivity || la.phoneOpen(r.DeviceID) {
			continue // an open app keeps its activity fresh itself
		}
		dst := ForDevice(last, prefs, stats)
		if ShowsNothing(dst) {
			continue // only the assistant answering, not on this island: the activity ends with the fleet
		}
		la.MarkSent(r.DeviceID, dst, now, true)
		la.send(d, r, LiveActivityPayload("update", dst, now), false)
	}
}

// Metrics pushes the numbers alone: low priority, at most every live_metrics_seconds per device, and only to devices
// whose shown (rounded) numbers changed.
func (la *LiveActivities) Metrics(last assistantwire.FleetState, now time.Time) {
	stats := la.FleetStats()
	if b, _ := json.Marshal(stats); !bytes.Equal(b, la.stats) {
		// The open app already saw the latest snapshot, even while its APNs
		// update is being coalesced. Metrics must not broadcast the older last.
		la.Broadcast(la.Snapshot())
	}
	every := la.metricsInterval()
	la.mu.Lock()
	rows := make([]db.LiveActivity, 0, len(la.rows))
	for _, r := range la.rows {
		if r.PushToken != "" && now.Sub(r.StartedAt) < FleetMaxAge && now.Sub(la.sentAt[r.DeviceID]) >= every {
			rows = append(rows, r)
		}
	}
	la.mu.Unlock()
	for _, r := range rows {
		d, ok := la.device(r.DeviceID)
		prefs := la.devicePrefs(d.Prefs)
		if !ok || !prefs.LiveActivity || la.phoneOpen(r.DeviceID) {
			continue // an open app has every number from the fleet event
		}
		dst := ForDevice(last, prefs, stats)
		if ShowsNothing(dst) {
			continue
		}
		if la.MarkSent(r.DeviceID, dst, now, false) {
			la.send(d, r, LiveActivityPayload("update", dst, now), false)
		}
	}
}

// notYet says whether dst, a change for device, waits for its turn (FleetMinGap after its last push), and until when.
// What needs the user, a forced resend, and a device whose activity shows something unknown go now.
func (la *LiveActivities) notYet(device string, dst assistantwire.FleetState, now time.Time, urgent bool) (due time.Time, wait bool) {
	if urgent {
		return time.Time{}, false
	}
	b, _ := json.Marshal(dst)
	la.mu.Lock()
	defer la.mu.Unlock()
	at, ok := la.sentAt[device]
	if !ok || bytes.Equal(b, la.sent[device]) {
		return time.Time{}, false
	}
	due = at.Add(la.minGap)
	return due, now.Before(due)
}

// PhoneLeft handles a phone closing its WebSocket connection. Gone to the background (a clean close), its activity
// shows the last fleet it was sent, sure only for FleetOpenFresh after that fleet (#4294). Otherwise what it shows
// is unknown and a repair flush runs at once without waiting for FleetMinGap.
func (la *LiveActivities) PhoneLeft(device string, clean bool) {
	if la == nil || device == "" {
		return
	}
	d, ok := la.device(device)
	now := la.nowTime()
	// The app wrote its widgets as it went: they show what it showed, the intake revision it was
	// last sent included, not one that moved after.
	la.mu.Lock()
	shown := WidgetCountsOf(la.shownState)
	shown.Intake = la.shownIntake
	la.mu.Unlock()
	la.widgets.Wrote(device, shown, now)
	var prefs LiveActivityPrefs
	if ok {
		prefs = la.devicePrefs(d.Prefs)
	}
	la.mu.Lock()
	r := la.rows[device]
	needsStart := r.PushToStartToken != "" && (r.PushToken == "" || now.Sub(r.StartedAt) >= FleetMaxAge)
	if clean && ok && !needsStart && !la.shownAt.IsZero() && now.Sub(la.shownAt) < FleetOpenFresh {
		b, _ := json.Marshal(ForDevice(la.shownState, prefs, la.shownStats))
		la.sent[device], la.sentAt[device] = b, la.shownAt.Add(FleetOpenFresh-FleetRefresh)
	} else {
		delete(la.sent, device)
		delete(la.sentAt, device)
		la.repair = true
	}
	la.mu.Unlock()
	la.Changed()
}

// MarkSent records dst as device's content-state and reports whether it is new (always when force is true).
func (la *LiveActivities) MarkSent(device string, dst assistantwire.FleetState, now time.Time, force bool) bool {
	b, _ := json.Marshal(dst)
	la.mu.Lock()
	defer la.mu.Unlock()
	if !force && bytes.Equal(b, la.sent[device]) {
		return false
	}
	la.sent[device], la.sentAt[device] = b, now
	return true
}

// Flush pushes st to every device that wants the activity: update a running one, or start one (once per episode,
// and at most once per FleetRefresh rolling window, atomically persisted across hub restarts and overlapping slots).
// A start the phone has not answered holds the next one for FleetMaxAge (HoldStart): the hub has no token to update
// or end that activity with, so another start would only put a second card beside it (#7641). A confirmed refusal
// returns to the rolling cooldown (startResult). A hold and its lift name one start by its claim time (HoldStart).
// Beyond the rolling cooldown of a local claim, the store decides eligibility. Either blue-green slot may lift a hold.
// A device whose own version did not change (the change was something it does not show) is skipped unless forced; one
// whose app is open is not pushed (it draws the activity itself); one pushed less than FleetMinGap ago gets an ordinary
// change later: next is when the first of those is due (zero: none). A settings refresh
// names only its devices and bypasses their gap, not their content deduplication.
func (la *LiveActivities) Flush(st assistantwire.FleetState, urgent, force bool, settingsDevices ...string) (next time.Time) {
	if la.isMember() || la.isDRQuarantined() { // the center pushes the group's Live Activity; a member's devices are the center's now
		return time.Time{}
	}
	la.coal.SentState(st)
	now := la.nowTime()
	la.mu.Lock()
	wasOver := FleetEmpty(la.last) || la.last.Phase == "done"
	if FleetEmpty(st) {
		if la.emptyAt.IsZero() {
			la.emptyAt = now
		}
	} else {
		la.emptyAt = time.Time{}
		if wasOver && st.Phase != "done" {
			la.episode++
		}
	}
	if st.Phase == "done" {
		if la.doneSince.IsZero() {
			la.doneSince = now
		}
	} else {
		la.doneSince = time.Time{}
	}
	if la.last.Assistant && !st.Assistant {
		la.answeredAt = now
	}
	la.last = st
	episode := la.episode
	rows := make([]db.LiveActivity, 0, len(la.rows))
	for _, r := range la.rows {
		rows = append(rows, r)
	}
	la.mu.Unlock()
	// Nothing left to show ends by Tick after FleetEndAfter, unless something comes back first. When what went was the
	// last thing needing the user (answered, here or on a computer, or gone: urgent), the running activities are cleared
	// at once all the same, or their request and its buttons stay up for that minute. Not ended early: a push-start is
	// rationed (FleetRefresh), and the next request arriving soon after would find no activity to open.
	if FleetEmpty(st) && !st.Assistant && !urgent {
		return time.Time{}
	}
	// whose agents the activity counts (one manager's: fleetLiveOf): a device that muted it gets no start alert
	_, stats, from := la.fleetLiveOf()
	for _, r := range rows {
		if len(settingsDevices) > 0 && !slices.Contains(settingsDevices, r.DeviceID) {
			continue
		}
		d, ok := la.device(r.DeviceID)
		if !ok {
			continue
		}
		prefs := la.devicePrefs(d.Prefs)
		if !prefs.LiveActivity {
			continue
		}
		dst := ForDevice(st, prefs, stats)
		// Nothing for this device to show (an empty fleet, or only the assistant answering where its island does not
		// show it): ended by Tick like an empty fleet, and only an activity already running is cleared, when the last
		// request went.
		cleared := ShowsNothing(dst)
		if cleared && !urgent {
			continue
		}
		if la.phoneOpen(r.DeviceID) {
			if r.PushToken != "" && now.Sub(r.StartedAt) < FleetMaxAge {
				la.MarkSent(r.DeviceID, dst, now, false) // what its app just drew from the fleet event
			}
			// No update token yet: the foreground app starts its own activity.
			// Do not consume this episode's push-start opportunity until it leaves.
			continue
		}
		switch {
		case r.PushToken != "" && now.Sub(r.StartedAt) < FleetMaxAge:
			if due, wait := la.notYet(r.DeviceID, dst, now, urgent || force || len(settingsDevices) > 0); wait {
				if next.IsZero() || due.Before(next) {
					next = due
				}
				continue
			}
			if la.MarkSent(r.DeviceID, dst, now, force) {
				la.send(d, r, LiveActivityPayload("update", dst, now), urgent)
			}
		// Only the assistant answering starts none: whether it should is a product decision not made yet (#4398).
		case r.PushToStartToken != "" && !FleetEmpty(st) && st.Phase != "done":
			la.mu.Lock()
			already := la.started[r.DeviceID] == episode
			la.mu.Unlock()
			if already || la.privateOnly() || !la.reachable(d) {
				continue
			}
			observed, _ := json.Marshal(la.Snapshot())
			due, claimed := la.ClaimStart(r, now)
			if !claimed {
				if !due.IsZero() && (next.IsZero() || due.Before(next)) {
					next = due
				}
				continue
			}
			// Token registration or foreground entry during the database call wins.
			// The spent budget is deliberately not refunded: a crash or ambiguous
			// delivery must not let the other blue-green process start again.
			unchanged := func() bool {
				la.mu.Lock()
				current := la.rows[r.DeviceID]
				la.mu.Unlock()
				latest, _ := json.Marshal(la.Snapshot())
				currentDevice, present := la.device(r.DeviceID)
				return current == r && bytes.Equal(observed, latest) && present && bytes.Equal(currentDevice.Prefs, d.Prefs) &&
					!la.phoneOpen(r.DeviceID)
			}
			suppressed := func() {
				la.logf("live activity start suppressed: reason=state_changed device=%s due=%s", la.identityLabel(r.DeviceID), due.UTC().Format(time.RFC3339))
				if next.IsZero() || due.Before(next) {
					next = due
				}
			}
			if !unchanged() {
				suppressed()
				continue
			}
			// Held before it is sent, so the phone's answer, which may follow at once, is what lifts it. So does a
			// confirmed refusal (startResult). One nobody answered at all may be on the phone and stays held.
			la.HoldStart(context.Background(), r.DeviceID, now, FleetMaxAge)
			// The hold write can take up to storeTimeout: the app may have come to the foreground or reported an
			// update token meanwhile, and its answer's lift may have reached the store before this hold and been
			// overwritten by it. Nothing is sent then, and the hold goes back to the claim's cooldown (#7641 review).
			if !unchanged() {
				la.liftHold(context.Background(), r.DeviceID, now)
				suppressed()
				continue
			}
			la.mu.Lock()
			la.started[r.DeviceID] = episode
			la.mu.Unlock()
			la.MarkSent(r.DeviceID, dst, now, true)
			// "Phone Muted" while a desktop is online, the device's quiet hours, or the device turned off
			// the pushes of the manager whose agents it counts: the activity still starts, without its alert.
			quiet := prefs.MuteWhileDesktop && la.desktopOnline() ||
				la.inQuiet(d.Prefs) || prefs.Mutes(from)
			la.sendStart(d, r, now, StartPayloadIn(la.userLang(), dst, now, quiet))
		}
	}
	return next
}

// ClaimStart authorizes only push-to-start, never ordinary alerts or activity updates.
// Persist before sending; without storage (or on any error) fail closed and retry
// with the latest snapshot. A timer carries no payload or token across episodes.
func (la *LiveActivities) ClaimStart(r db.LiveActivity, now time.Time) (time.Time, bool) {
	la.mu.Lock()
	cooldown := la.startAttempts[r.DeviceID].cooldownUntil
	la.mu.Unlock()
	if now.Before(cooldown) {
		return cooldown, false
	}

	retry := now.Add(FleetMinGap)
	store := la.currentStore()
	if store == nil {
		la.logf("live activity start deferred: reason=store_unavailable device=%s due=%s", la.identityLabel(r.DeviceID), retry.UTC().Format(time.RFC3339))
		return retry, false
	}
	var (
		due     time.Time
		claimed bool
		err     error
	)
	if !la.holds.RunClaim(la.writeGate(), la.applyHold, func() {
		ctx, cancel := context.WithTimeout(context.Background(), la.storeTimeoutDuration())
		defer cancel()
		due, claimed, err = store.ClaimLiveActivityStart(ctx, r.DeviceID, r.PushToStartToken, now, FleetRefresh, FleetMaxAge)
	}) {
		return retry, false
	}
	if err != nil {
		la.logf("live activity start deferred: reason=claim_failed device=%s due=%s error=%v", la.identityLabel(r.DeviceID), retry.UTC().Format(time.RFC3339), err)
		return retry, false
	}
	la.mu.Lock()
	logged, repeat := la.deferred[r.DeviceID]
	repeat = repeat && !claimed && logged.Equal(due)
	if claimed {
		delete(la.deferred, r.DeviceID)
		if la.rows[r.DeviceID] == r {
			attempt := la.startAttempts[r.DeviceID]
			attempt.claimedAt, attempt.cooldownUntil = now, due
			la.startAttempts[r.DeviceID] = attempt
		}
	} else {
		la.deferred[r.DeviceID] = due
	}
	la.mu.Unlock()
	if !claimed && !repeat { // the same answer as last round is not said again: a hold lasts hours of rounds
		reason := "token_changed"
		switch {
		case due.Sub(now) > FleetRefresh:
			reason = "unanswered_start"
		case !due.IsZero():
			reason = "rolling_cooldown"
		}
		la.logf("live activity start deferred: reason=%s device=%s due=%s", reason, la.identityLabel(r.DeviceID), due.UTC().Format(time.RFC3339))
	}
	return due, claimed
}

func (la *LiveActivities) applyHold(ctx context.Context, device string, asOf time.Time, hold time.Duration) {
	store := la.currentStore()
	if store == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sctx, cancel := context.WithTimeout(ctx, la.storeTimeoutDuration())
	defer cancel()
	if _, err := store.HoldLiveActivityStart(sctx, device, asOf, hold); err != nil {
		la.logf("live activity start hold: device=%s hold=%s error=%v", la.identityLabel(device), hold, err)
	}
}

// HoldStart keeps device's next push-start back until hold after its last start (asOf).
func (la *LiveActivities) HoldStart(ctx context.Context, device string, asOf time.Time, hold time.Duration) {
	if la.currentStore() == nil {
		return
	}
	la.holds.ApplyOrDefer(ctx, la.writeGate(), device, asOf, hold, la.applyHold)
}

// PhoneAnswered lifts the unanswered start hold for device as of now.
func (la *LiveActivities) PhoneAnswered(ctx context.Context, device string) {
	if la == nil || device == "" {
		return
	}
	la.liftHold(ctx, device, la.nowTime())
}

// PhoneConnectedLater queues PhoneConnected off the app's read loop (#6889): one goroutine drains
// queued answers in order, each stamped when it arrived.
func (la *LiveActivities) PhoneConnectedLater(pushID, credential string) {
	if la == nil {
		return
	}
	a := phoneAnswer{pushID: pushID, credential: credential, at: la.nowTime()}
	la.answerMu.Lock()
	defer la.answerMu.Unlock()
	if i := slices.IndexFunc(la.answers, func(q phoneAnswer) bool { return q.pushID == pushID && q.credential == credential }); i >= 0 {
		la.answers[i].at = a.at
	} else if len(la.answers) >= la.answerLimit {
		la.logf("live activity start hold: answer dropped, %d waiting", len(la.answers))
		return
	} else {
		la.answers = append(la.answers, a)
	}
	if !la.answering {
		la.answering = true
		go la.liftAnswers()
	}
}

func (la *LiveActivities) liftAnswers() {
	for {
		la.answerMu.Lock()
		if len(la.answers) == 0 {
			la.answering = false
			la.answerMu.Unlock()
			return
		}
		a := la.answers[0]
		la.answers = la.answers[1:]
		la.answerMu.Unlock()
		la.PhoneConnected(context.Background(), a.pushID, a.credential, a.at)
	}
}

// PhoneConnected lifts unanswered start holds for the phone that registered over its connection.
func (la *LiveActivities) PhoneConnected(ctx context.Context, pushID, credential string, at time.Time) {
	if la == nil {
		return
	}
	if pushID != "" {
		la.liftHold(ctx, pushID, at)
		return
	}
	for _, d := range la.listDevices() {
		its := d.CredentialID == credential || d.Credential == credential
		if credential == "" {
			its = d.CredentialID == "" && d.Credential == ""
		}
		if its && d.Kind != deviceKindMac && d.Kind != deviceKindWatch {
			la.liftHold(ctx, d.DeviceID, at)
		}
	}
}

// startResult logs the first confirmed refusal until a start succeeds. An unanswered push keeps its hold because
// APNs may have accepted it. The store applies any refusal's lift against that start's claim time.
func (la *LiveActivities) startResult(device string, claimed time.Time, outcome StartResult) {
	if outcome == StartUnknown {
		return
	}
	refused := outcome == StartRefused
	la.mu.Lock()
	attempt, ok := la.startAttempts[device]
	current := ok && attempt.claimedAt.Equal(claimed)
	logRefusal := current && refused && !attempt.refused
	if current {
		attempt.refused = refused
		la.startAttempts[device] = attempt
	}
	la.mu.Unlock()
	if !refused {
		return
	}
	if logRefusal {
		la.logf("live activity start refused: device=%s, next start after the rolling cooldown", la.identityLabel(device))
	}
	la.liftHold(context.Background(), device, claimed)
	if current {
		// A later episode may already be waiting on the longer unanswered hold.
		la.mu.Lock()
		la.repair = true
		la.mu.Unlock()
		la.Changed()
	}
}

func (la *LiveActivities) liftHold(ctx context.Context, device string, asOf time.Time) {
	la.HoldStart(ctx, device, asOf, FleetRefresh)
}

// EndCredential withdraws only this credential's activities before signedOut forgets their push routes,
// invalidating deferred holds/saves owned by this credential without touching active transferred devices.
func (la *LiveActivities) EndCredential(credential string) {
	if la == nil || la.cfg.DevicesForCredential == nil || credential == "" {
		return
	}
	byDevice, ownedSnaps, active := la.cfg.DevicesForCredential(credential)
	type endPush struct {
		device db.Device
		token  string
	}
	var (
		ends        []endPush
		devMus      []*sync.Mutex
		invalidated []string
	)
	la.mu.Lock()
	targets := slices.Collect(maps.Keys(byDevice))
	for id, reg := range la.rowRegs {
		if _, isActive := active[id]; !isActive && reg.MatchesCredential(credential) {
			targets = append(targets, id)
		}
	}
	for _, id := range targets {
		if reg, ok := la.rowRegs[id]; ok && reg.Present() && !reg.MatchesCredential(credential) {
			if owned, isOwned := ownedSnaps[id]; !isOwned || !reg.OlderThan(owned) {
				continue
			}
		}
		r := la.rows[id]
		delete(la.rows, id)
		delete(la.rowRegs, id)
		delete(la.sent, id)
		delete(la.sentAt, id)
		delete(la.started, id)
		delete(la.deferred, id)
		delete(la.startAttempts, id)
		delete(la.resend, id)
		if m := la.saves.Invalidate(id); m != nil {
			devMus = append(devMus, m)
		}
		invalidated = append(invalidated, id)
		if d, ok := byDevice[id]; ok && r.PushToken != "" {
			ends = append(ends, endPush{device: d, token: r.PushToken})
		}
	}
	la.mu.Unlock()
	for _, id := range invalidated {
		la.holds.Invalidate(id)
	}
	pending := make([]<-chan struct{}, 0, len(ends))
	if la.cfg.SendLiveActivity != nil {
		now := la.nowTime()
		for _, e := range ends {
			// No agent details in the final state, even if dismissal is delayed by the phone.
			if done := la.cfg.SendLiveActivity(e.device, e.token,
				LiveActivityPayload("end", assistantwire.FleetState{}, now), "10", func() {}); done != nil {
				pending = append(pending, done)
			}
		}
	}
	for _, done := range pending {
		<-done
	}
	for _, m := range devMus {
		m.Lock()
		m.Unlock()
	}
}

// end ends the running activities: all of them (keep nil, the fleet has been over for a while), or those of the
// devices whose settings keep does not hold on to.
func (la *LiveActivities) end(keep func(LiveActivityPrefs) bool) {
	now := la.nowTime()
	la.mu.Lock()
	rows := make([]db.LiveActivity, 0, len(la.rows))
	for _, r := range la.rows {
		if r.PushToken != "" {
			rows = append(rows, r)
		}
	}
	last := la.last
	if keep == nil {
		la.emptyAt, la.doneSince, la.answeredAt = time.Time{}, time.Time{}, time.Time{}
		la.last = assistantwire.FleetState{}
		la.sent, la.sentAt = map[string][]byte{}, map[string]time.Time{}
	}
	la.mu.Unlock()
	for _, r := range rows {
		d, ok := la.device(r.DeviceID)
		if ok && keep != nil && keep(la.devicePrefs(d.Prefs)) {
			continue
		}
		if ok {
			la.send(d, r, LiveActivityPayload("end", last, now), false)
		}
		la.mu.Lock()
		delete(la.sent, r.DeviceID)
		delete(la.sentAt, r.DeviceID)
		la.mu.Unlock()
		la.clearToken(r.DeviceID, r.PushToken)
	}
}

// Retire ends each activity about to reach FleetMaxAge while its token still reaches it, and forgets that it was
// started this episode, so the next flush may start a fresh one instead of leaving a card iOS ended (and keeps on the
// Lock Screen for hours, stale) beside the new one (#12982). An open app's activity is the app's to replace.
func (la *LiveActivities) Retire(now time.Time) {
	la.mu.Lock()
	var old []db.LiveActivity
	for _, r := range la.rows {
		if r.PushToken != "" && !r.StartedAt.IsZero() && now.Sub(r.StartedAt) >= FleetMaxAge-FleetRetireBefore {
			old = append(old, r)
		}
	}
	la.mu.Unlock()
	for _, r := range old {
		if la.phoneOpen(r.DeviceID) {
			continue
		}
		la.EndToken(r.DeviceID, r.PushToken, now)
		la.mu.Lock()
		delete(la.sent, r.DeviceID)
		delete(la.sentAt, r.DeviceID)
		delete(la.started, r.DeviceID)
		la.mu.Unlock()
		la.clearToken(r.DeviceID, r.PushToken)
	}
}

func (la *LiveActivities) clearToken(device, token string) {
	la.UpdateIfPresent(device, func(v *db.LiveActivity) bool {
		if v.PushToken != token {
			return false
		}
		v.PushToken, v.ActivityID = "", ""
		return true
	})
}

// EndToken ends (and takes off the Lock Screen at once) the activity behind token on device: one being retired, or one
// another activity of the same phone replaced (#12982).
func (la *LiveActivities) EndToken(device, token string, now time.Time) {
	if la == nil || token == "" || la.cfg.SendLiveActivity == nil {
		return
	}
	d, ok := la.device(device)
	if !ok {
		return
	}
	la.mu.Lock()
	last := la.last
	la.mu.Unlock()
	la.logf("live activity: ending a replaced or retiring activity on %s", d.Name)
	la.cfg.SendLiveActivity(d, token, LiveActivityPayload("end", last, now), "10", func() {})
}

func (la *LiveActivities) send(d db.Device, r db.LiveActivity, payload map[string]any, urgent bool) {
	if la.cfg.SendLiveActivity == nil {
		return
	}
	prio := "5"
	if urgent {
		prio = "10"
	}
	la.cfg.SendLiveActivity(d, r.PushToken, payload, prio, func() { la.clearToken(r.DeviceID, r.PushToken) })
}

func (la *LiveActivities) sendStart(d db.Device, r db.LiveActivity, claimed time.Time, payload map[string]any) {
	if la.cfg.SendStart == nil {
		return
	}
	la.logf("live activity: push-start on %s", d.Name)
	la.cfg.SendStart(d, r.PushToStartToken, payload, func() {
		la.UpdateIfPresent(r.DeviceID, func(v *db.LiveActivity) bool {
			if v.PushToStartToken != r.PushToStartToken {
				return false
			}
			v.PushToStartToken = ""
			return true
		})
	}, func(o StartResult) {
		la.startResult(r.DeviceID, claimed, o)
	})
}

// Update keeps background token cleanup running even if persistence fails; UpdateContext logs and returns errors.
func (la *LiveActivities) Update(device string, fn func(*db.LiveActivity)) {
	_ = la.UpdateContext(context.Background(), device, fn)
}

func (la *LiveActivities) updateRow(ctx context.Context, device string, requirePresent bool, fn func(*db.LiveActivity) bool) error {
	if ctx != nil && la.isRevoked(la.principalID(ctx)) {
		return nil
	}
	snap, revoked := la.deviceRegSnapshot(device)
	if revoked {
		return nil
	}
	hasStore := la.currentStore() != nil
	la.mu.Lock()
	v, ok := la.rows[device]
	if requirePresent && !ok {
		la.mu.Unlock()
		return nil
	}
	if curReg, hasReg := la.rowRegs[device]; hasReg && snap.OlderThan(curReg) {
		la.mu.Unlock()
		return nil
	}
	was := v.PushToken
	v.DeviceID = device
	if !fn(&v) {
		la.mu.Unlock()
		return nil
	}
	la.rows[device] = v
	if la.rowRegs == nil {
		la.rowRegs = map[string]RegSnapshot{}
	}
	la.rowRegs[device] = snap
	var ticket SaveTicket
	if hasStore {
		ticket = la.saves.Enqueue(device, liveActivitySave{row: v, reg: snap})
	}
	la.mu.Unlock()
	defer la.Changed()
	if !requirePresent && v.PushToken != "" && v.PushToken != was {
		la.PhoneAnswered(ctx, device)
	}
	if hasStore {
		return la.saves.Flush(ctx, la.writeGate(), ticket, la.isSaveStale, la.persistRow)
	}
	return nil
}

// UpdateIfPresent mutates device's row only when it is still present and fn reports a change.
func (la *LiveActivities) UpdateIfPresent(device string, fn func(*db.LiveActivity) bool) {
	_ = la.updateRow(context.Background(), device, true, fn)
}

// UpdateContext changes one device's row and bounds persistence by the caller's context and the store timeout.
func (la *LiveActivities) UpdateContext(ctx context.Context, device string, fn func(*db.LiveActivity)) error {
	return la.updateRow(ctx, device, false, func(v *db.LiveActivity) bool {
		fn(v)
		return true
	})
}

// ResumeWrites flushes Live Activity holds, saves and start claims deferred
// while a development snapshot paused hub writers. Deferred holds are persisted
// before the repair flush is signaled so a resumed start claim cannot read a
// stale start budget.
func (la *LiveActivities) ResumeWrites() {
	if la == nil {
		return
	}
	saves := la.saves.Pending()
	signalRepair := func() {
		la.mu.Lock()
		la.repair = true
		la.mu.Unlock()
		select {
		case la.signal <- struct{}{}:
		default:
		}
	}
	var holdsWork func()
	la.holds.Resume(la.writeGate(), la.applyHold, signalRepair, func(work func()) {
		holdsWork = work
	})
	if holdsWork == nil && len(saves) == 0 {
		return
	}
	work := func() {
		if holdsWork != nil {
			holdsWork()
		}
		if la.currentStore() == nil {
			return
		}
		gate := la.writeGate()
		for _, ticket := range saves {
			_ = la.saves.Flush(nil, gate, ticket, la.isSaveStale, la.persistRow)
		}
	}
	if la.cfg.SpawnWorker != nil {
		la.cfg.SpawnWorker(work)
	} else {
		go work()
	}
}

// ---- Home Screen widgets ----

// WidgetCounts combines st's fleet counts with the current intake revision.
func (la *LiveActivities) WidgetCounts(st assistantwire.FleetState) WidgetCounts {
	c := WidgetCountsOf(st)
	c.Intake = la.widgets.IntakeRevision()
	return c
}

// IntakeChanged moves the intake revision and wakes only the widget loop, returning the new revision.
func (la *LiveActivities) IntakeChanged() uint64 {
	if la == nil {
		return 0
	}
	rev := la.widgets.NextIntake()
	select {
	case la.widgetChanges <- struct{}{}:
	default:
	}
	return rev
}

// IntakeSent records that open apps were sent the health_intake event for revision rev.
func (la *LiveActivities) IntakeSent(rev uint64) {
	if la == nil {
		return
	}
	la.mu.Lock()
	la.shownIntake = max(la.shownIntake, rev)
	la.mu.Unlock()
}

// WakeWidgets wakes the apps whose widgets show other counts than st's, at the widget pace.
func (la *LiveActivities) WakeWidgets(st assistantwire.FleetState) {
	if la == nil || la.isMember() || la.isDRQuarantined() || la.cfg.WidgetDevices == nil || la.cfg.WakeWidgets == nil {
		return
	}
	now, c := la.nowTime(), la.WidgetCounts(st)
	ids := map[string]bool{}
	for _, device := range la.cfg.WidgetDevices() {
		if la.phoneOpen(device) || !la.widgets.Due(device, c, now) {
			continue
		}
		ids[device] = true
		la.widgets.Wrote(device, c, now)
	}
	if len(ids) > 0 {
		la.cfg.WakeWidgets(ids)
	}
}

// ---- Race-safe inspection helpers ----

// Row returns device's in-memory Live Activity row if present.
func (la *LiveActivities) Row(device string) (db.LiveActivity, bool) {
	if la == nil {
		return db.LiveActivity{}, false
	}
	la.mu.Lock()
	defer la.mu.Unlock()
	r, ok := la.rows[device]
	return r, ok
}

// RowCount reports how many devices currently hold an in-memory Live Activity row.
func (la *LiveActivities) RowCount() int {
	if la == nil {
		return 0
	}
	la.mu.Lock()
	defer la.mu.Unlock()
	return len(la.rows)
}

// HasRowReg reports whether device has a recorded registration snapshot.
func (la *LiveActivities) HasRowReg(device string) bool {
	if la == nil {
		return false
	}
	la.mu.Lock()
	defer la.mu.Unlock()
	_, ok := la.rowRegs[device]
	return ok
}

// SentState returns the last serialized content-state and timestamp pushed to device.
func (la *LiveActivities) SentState(device string) ([]byte, time.Time, bool) {
	if la == nil {
		return nil, time.Time{}, false
	}
	la.mu.Lock()
	defer la.mu.Unlock()
	at, ok := la.sentAt[device]
	return slices.Clone(la.sent[device]), at, ok
}

// SentCount reports how many devices have a recorded sent state.
func (la *LiveActivities) SentCount() int {
	if la == nil {
		return 0
	}
	la.mu.Lock()
	defer la.mu.Unlock()
	return len(la.sent)
}

// SentAtCount reports how many devices have a recorded sent timestamp.
func (la *LiveActivities) SentAtCount() int {
	if la == nil {
		return 0
	}
	la.mu.Lock()
	defer la.mu.Unlock()
	return len(la.sentAt)
}

// DeliveryCounts reports the current counts of rows, sent payloads, sent timestamps, and started episodes.
func (la *LiveActivities) DeliveryCounts() (rows, sent, sentAt, started int) {
	if la == nil {
		return 0, 0, 0, 0
	}
	la.mu.Lock()
	defer la.mu.Unlock()
	return len(la.rows), len(la.sent), len(la.sentAt), len(la.started)
}

// SeedSharedStateForTest seeds shared fleet episode and timer state for deterministic tests.
func (la *LiveActivities) SeedSharedStateForTest(last assistantwire.FleetState, episode int, emptyAt, doneSince, answeredAt time.Time) {
	if la == nil {
		return
	}
	la.mu.Lock()
	la.last = last
	la.episode = episode
	la.emptyAt = emptyAt
	la.doneSince = doneSince
	la.answeredAt = answeredAt
	la.mu.Unlock()
}

// SeedDeviceDeliveryForTest seeds per-device sent, sentAt, and started entries for deterministic tests.
func (la *LiveActivities) SeedDeviceDeliveryForTest(device string, sent []byte, sentAt time.Time, startedEpisode int) {
	if la == nil {
		return
	}
	la.mu.Lock()
	if la.sent == nil {
		la.sent = map[string][]byte{}
	}
	if la.sentAt == nil {
		la.sentAt = map[string]time.Time{}
	}
	if la.started == nil {
		la.started = map[string]int{}
	}
	la.sent[device] = slices.Clone(sent)
	la.sentAt[device] = sentAt
	la.started[device] = startedEpisode
	la.mu.Unlock()
}

// StartedEpisode reports the episode in which device was push-started, if any.
func (la *LiveActivities) StartedEpisode(device string) (int, bool) {
	if la == nil {
		return 0, false
	}
	la.mu.Lock()
	defer la.mu.Unlock()
	ep, ok := la.started[device]
	return ep, ok
}

// StartedCount reports how many devices have a recorded push-start episode.
func (la *LiveActivities) StartedCount() int {
	if la == nil {
		return 0
	}
	la.mu.Lock()
	defer la.mu.Unlock()
	return len(la.started)
}

// RepairPending reports whether a repair flush is currently armed.
func (la *LiveActivities) RepairPending() bool {
	if la == nil {
		return false
	}
	la.mu.Lock()
	defer la.mu.Unlock()
	return la.repair
}

// ResendPending reports whether device has a settings-driven resend pending.
func (la *LiveActivities) ResendPending(device string) bool {
	if la == nil {
		return false
	}
	la.mu.Lock()
	defer la.mu.Unlock()
	return la.resend[device]
}

// ShownState returns the last fleet state broadcast to open apps.
func (la *LiveActivities) ShownState() assistantwire.FleetState {
	if la == nil {
		return assistantwire.FleetState{}
	}
	la.mu.Lock()
	defer la.mu.Unlock()
	return la.shownState
}

// ShownIntake returns the last intake revision confirmed broadcast to open apps.
func (la *LiveActivities) ShownIntake() uint64 {
	if la == nil {
		return 0
	}
	la.mu.Lock()
	defer la.mu.Unlock()
	return la.shownIntake
}

// IntakeRevision returns the current widget intake revision.
func (la *LiveActivities) IntakeRevision() uint64 {
	if la == nil {
		return 0
	}
	return la.widgets.IntakeRevision()
}

// WidgetDue reports whether device's widgets are due for a wake at now for counts c.
func (la *LiveActivities) WidgetDue(device string, c WidgetCounts, now time.Time) bool {
	if la == nil {
		return false
	}
	return la.widgets.Due(device, c, now)
}

// SharedState returns a snapshot of the shared fleet-level episode and timer state.
func (la *LiveActivities) SharedState() (last assistantwire.FleetState, episode int, emptyAt, doneSince, answeredAt time.Time) {
	if la == nil {
		return assistantwire.FleetState{}, 0, time.Time{}, time.Time{}, time.Time{}
	}
	la.mu.Lock()
	defer la.mu.Unlock()
	return la.last, la.episode, la.emptyAt, la.doneSince, la.answeredAt
}

// SaveDeviceLock returns device's per-device persistence mutex.
func (la *LiveActivities) SaveDeviceLock(device string) *sync.Mutex {
	return la.saves.DeviceLock(device)
}

// SaveGeneration returns device's current persistence generation.
func (la *LiveActivities) SaveGeneration(device string) uint64 {
	return la.saves.Generation(device)
}
