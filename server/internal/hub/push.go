package hub

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apns"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/push"
	pushapp "github.com/nwverse/persona/server/internal/hub/push/app"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Device is an iPhone, a Mac or a Watch that wants push notifications.
type Device = db.Device

// kindMac is a Mac app's device (PushRegistrar on macOS): it gets alerts, not the phone's wake pushes.
const kindMac = "mac"

// apnsConfig lives in ~/.persona/apns.json; without it the hub pushes through the relay each phone registered with
// (docs/operations/push-relay.md), and with neither push is off.
type apnsConfig = apns.Config

type Pusher struct {
	dir     string
	store   Store
	quiesce *writeQuiescer
	logf    func(string, ...any)
	traffic func(trafficKey, int64, time.Duration)
	// direct is the hub's APNs key for its configured topic.
	direct *apns.Client
	// relay posts to the devices' relays over connections kept between pushes (apns.NewTransport, #4800).
	relay *http.Client
	// privateOnly is office network mode (private_network.go): no relay is ever posted to, the hub's own key pushes only
	// sealed payloads with the relay's content-free envelope (sealedDirect), and Live Activities, which iOS reads in the
	// clear, are not pushed.
	privateOnly bool
	// retryWaits: how long a non-P0 push the relay or APNs did not take for a reason that may pass waits before each
	// further try (sendDirect, postRelayRetrying); tests shorten them.
	retryWaits []time.Duration
	// p0RetryWaits overrides the extended P0 retry waits (tests); nil uses defaultP0RetryWaits whenever retryWaits
	// has not been overridden from defaultRetryWaits. p0RetryBudget caps total elapsed retry duration for P0 pushes.
	p0RetryWaits  []time.Duration
	p0RetryBudget time.Duration
	sleep         func(time.Duration) // defaults to time.Sleep; tests override to avoid wall-clock waits
	now           func() time.Time
	// desktopOnline: a desktop app is connected (Hub.desktopOnline), for "Phone Muted".
	desktopOnline func() bool
	// hubID is this hub's hub_id: every push says which hub sent it, so the app knows the group (plan 2.6 "Pushes").
	hubID func() string
	// userLang is the user's language (Hub.userLang): pushes to a device that registered without one read in it.
	userLang func() i18n.Lang
	// userLoc is the user's time zone (Hub.userLocation): quiet hours without a zone of their own read in it (quiethours.go).
	userLoc func() *time.Location
	// attention is the attention mode the assistant last reported (Hub.attentionMode, push_attention.go); nil: normal.
	attention func() *assistantwire.Attention
	// desktopOpen: the desktop app with this push device id is connected (Hub.desktopOpen); it posts its own
	// notifications for agents then (the Mac's MacAttentionWatcher).
	desktopOpen func(device string) bool
	// web pushes to the browsers that turned Web Push on (webpush.go, #7459).
	web *webPusher
	// devicesChanged runs after a device was registered, forgotten or reloaded, or its settings changed (Hub:
	// fleet.clients, whether a phone would be pushed an MCP form). It may run under the Pusher's locks: it must not block.
	devicesChanged func()
	// revoked reports whether a device credential has been revoked (Hub.isDeviceRevoked).
	// Must acquire only leaf locks (h.devtok.mu) because callers may hold saveMu or mu.
	revoked func(credential string) bool
	// onZeroAccepted runs asynchronously when an alert push targeted at least one APNs/relay device, finished with
	// zero devices accepting, and no live WebSocket or Web Push delivery took it.
	onZeroAccepted func(manager string, ev assistantwire.PushDeliveryFailed)
	drQuarantined  func() bool

	// sends counts the APNs and relay posts still on their way (sendBuiltWith, sendLiveActivity): each runs in its own
	// goroutine and logs when it ends, so whoever closes what they post to (a test's fake APNs) waits for them first.
	sends sync.WaitGroup

	mu sync.Mutex
	// sendMu lets maintenance skip an active transport instead of retiring a
	// target whose acceptance is still in flight. Reads remain concurrent.
	sendMu  sync.RWMutex
	devices map[string]Device
	// replaced: per device, the grant the hub renewed away from (renewGrant). The app keeps reporting the one it
	// cached; that one must not undo the renewal.
	replaced map[string]string
	// failed: per device, the last push that did not go (routeOf); cleared by the next that does.
	failed map[string]pushFailure
	// acceptedDirty is flushed by maintenance, not once per push. Accepted means
	// APNs/relay acceptance, never proof of OS delivery or a client wake.
	acceptedDirty map[string]bool
	// withdrawals: where each card's push went, to take it back when the card is over (push_withdraw.go).
	withdrawals withdrawals
	// todoPushes: when each to-do's push to the owner about one reason last rang (push_todo_dedup.go).
	todoPushes todoPushBook
	// notifyCooldowns: atomic keyless notify_user reservations and delivered ten-minute cooldowns
	// (push_todo_dedup.go), bounded independently of the twelve-hour structured-key rule.
	notifyCooldowns pushburst.CooldownBook
	// burst bounds bursts of distinct ordinary alert pushes and repeated pushes for one pending card.
	burst  pushburst.Limiter
	saveMu sync.Mutex // one device row write at a time, always the latest state (register, setPrefsBy, renewal, forget, maintenance)
	// storeTimeout bounds each device row write, which never runs under mu; tests shorten it.
	storeTimeout time.Duration
	// prefsEdit holds one change of a device's settings from its read to its write (editPrefs); taken before saveMu
	// and mu, never by a push.
	prefsEdit sync.Mutex

	// gradingMu guards the low-distraction mode state that remains in the root:
	// per-manager push times for repeat suppression, the held-push list and the
	// delivered-push counts. The owner switch cache, refresh generation and
	// serialized switch writes belong to gradingSwitch (hub/push/app).
	gradingMu        sync.Mutex
	gradingLastAlert map[string]map[string]time.Time
	intercepts       []heldPushRecord
	sent             []pushSent
	heldDirty        bool // the held-push list changed since the last save
	// sentPending are the delivered pushes not yet appended to the store's record (pushSentStore); sentOutcomePending
	// are aggregated transport delivery outcomes queued to update existing hub_push_sent rows; sentPrunedAt is when
	// its last sweep ran.
	sentPending        []pushSent
	sentOutcomePending []db.PushSentOutcome
	sentPrunedAt       time.Time
	// The hub.push_sent setting a build from before the table reads (mirrorSent): sentMirrorable once this hub read
	// both at start, sentMirrorDue while it holds pushes the setting lacks, sentMirroredAt its last write.
	sentMirrorable bool
	sentMirrorDue  bool
	sentMirroredAt time.Time
	sentMirrorMu   sync.Mutex
	gradingWriting bool // the one saver goroutine is running

	// gradingSwitch owns the owner's push grading switch: cached value, TTL
	// refresh, stale-read generation and serialized writes. gradingEffective is
	// the versioned base/layer snapshot cache that a successful switch write
	// invalidates through the same app Cache pointer.
	gradingSwitch    *pushapp.Switch
	gradingEffective *pushGradingEffectiveCache

	maintenanceWake     chan struct{}
	maintenanceDeferred bool
	regEpochs           pushapp.EpochFence
	pendingForgets      pushapp.PendingForgets[Device]
}

func (p *Pusher) writeGate() pushapp.WriteGate {
	if p == nil {
		return pushapp.WriteGate{}
	}
	return p.quiesce.writeGate()
}

// settleDelivery finalizes transport outcome tracking and burst-cap settlement together.
func (p *Pusher) settleDelivery(tracker *pushDeliveryTracker, burstRes pushburst.Reservation, liveDelivered, delivered bool) {
	tracker.setLiveDelivered(liveDelivered)
	p.settleBurst(burstRes, delivered)
}

// deviceStoreTimeout: how long a device row write may take before it gives up (the pool has no statement_timeout).
const deviceStoreTimeout = 5 * time.Second

var (
	// defaultRetryWaits keeps non-P0 push retries unchanged (1s, 4s).
	defaultRetryWaits = []time.Duration{time.Second, 4 * time.Second}
	// defaultP0RetryWaits extends P0 alert retries with exponential backoff within ~60s total (1+2+4+8+15+25 = 55s).
	defaultP0RetryWaits = []time.Duration{
		time.Second,
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		15 * time.Second,
		25 * time.Second,
	}
	// defaultP0RetryBudget caps total wall-clock elapsed time for P0 retry loops so slow timeouts stay within ~60s.
	defaultP0RetryBudget = 60 * time.Second
)

func (p *Pusher) sleepFor(d time.Duration) {
	if d <= 0 {
		return
	}
	if p != nil && p.sleep != nil {
		p.sleep(d)
		return
	}
	time.Sleep(d)
}

func (p *Pusher) retryScheduleFor(level string) ([]time.Duration, time.Duration) {
	if level == assistantwire.LevelP0 {
		if p.p0RetryWaits != nil {
			return p.p0RetryWaits, p.p0RetryBudget
		}
		if slices.Equal(p.retryWaits, defaultRetryWaits) {
			return defaultP0RetryWaits, p.p0RetryBudget
		}
	}
	return p.retryWaits, 0
}

func newPusher(dir string, store Store, logf func(string, ...any)) *Pusher {
	p := &Pusher{dir: dir, store: store, logf: logf, devices: map[string]Device{}, replaced: map[string]string{}, failed: map[string]pushFailure{}, withdrawals: newWithdrawals(), relay: &http.Client{Timeout: 20 * time.Second, Transport: apns.NewTransport()},
		retryWaits: slices.Clone(defaultRetryWaits), p0RetryBudget: defaultP0RetryBudget, sleep: time.Sleep, now: time.Now, storeTimeout: deviceStoreTimeout,
		// Web Push in memory here; the hub gives it the store when it starts (hub.go): a test's store may have no settings.
		web: newWebPusher(nil, logf)}
	p.gradingRuntimes() // wire the switch owner and effective-config cache before startup reads
	if store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), deviceStoreTimeout)
		if _, err := store.ReconcilePushDevices(ctx, p.now().UTC(), pushDeviceMaxIdle); err != nil {
			logf("push registration startup reconciliation: %v", err)
		}
		if list, err := store.Devices(ctx); err == nil {
			for _, d := range list {
				p.devices[d.DeviceID] = d
			}
		} else {
			logf("load devices: %v", err)
		}
		cancel()
	}
	p.loadPushGradingState() // the grading switch and held pushes survive restarts (hub_settings), whether or not APNs is configured
	b, err := os.ReadFile(filepath.Join(dir, "apns.json"))
	if err != nil {
		logf("push: no %s, pushing through each phone's relay (docs/operations/push-relay.md)", filepath.Join(dir, "apns.json"))
		return p
	}
	var cfg apnsConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		logf("push: apns.json: %v; pushing through the relay", err)
		return p
	}
	c, err := apns.New(cfg)
	if err != nil {
		logf("push: apns key: %v; pushing through the relay", err)
		return p
	}
	p.direct = c
	logf("push enabled (key %s, topic %s)", cfg.KeyID, cfg.Topic)
	return p
}

// validRelayURL: an https URL (the phone's build config; the hub sends the grant and Live Activity contents there),
// or http to this machine (the end-to-end script's local relay).
func validRelayURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.RawQuery != "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		ip := net.ParseIP(u.Hostname())
		return u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
	}
	return false
}

func (p *Pusher) isRevoked(credential string) bool {
	return p != nil && credential != "" && p.revoked != nil && p.revoked(credential)
}

func (p *Pusher) register(d Device) error {
	return p.registerContext(context.Background(), d)
}

func (p *Pusher) registerContext(ctx context.Context, d Device) error {
	d.UpdatedAt = p.now().UTC()
	d.RegisteredAt = d.UpdatedAt
	d.Registering = true
	p.saveMu.Lock()
	defer p.saveMu.Unlock()
	if p.isRevoked(d.Credential) || p.isRevoked(d.CredentialID) {
		return pushapp.ErrCredentialRevoked
	}
	d.RelayURL = strings.TrimRight(d.RelayURL, "/")
	if d.RelayURL != "" && !validRelayURL(d.RelayURL) {
		p.logf("device %s: ignoring relay url %q", d.Name, d.RelayURL)
		d.RelayURL, d.RelayGrant = "", ""
	}
	if d.RelayGrant != "" {
		d.RelayError = ""
	}
	d.RelayError = clipRelayError(d.RelayError)
	cleanVoIP(&d)
	d.Features = cleanFeatures(d.Features)
	p.mu.Lock()
	cur := p.devices[d.DeviceID]
	d.Prefs = cur.Prefs // registration carries the token, not the settings
	if len(d.Prefs) == 0 {
		var latest time.Time
		for _, prior := range p.devices {
			if db.SamePushInstallation(prior, d) && len(prior.Prefs) > 0 && (latest.IsZero() || prior.RegisteredAt.After(latest)) {
				d.Prefs, latest = prior.Prefs, prior.RegisteredAt
			}
		}
	}
	d.LastPushAt = cur.LastPushAt
	if d.RelayGrant != "" && d.RelayGrant == p.replaced[d.DeviceID] && d.RelayURL == cur.RelayURL && d.APNSToken == cur.APNSToken {
		d.RelayGrant = cur.RelayGrant // the app's cached grant, which the hub already renewed
	}
	p.mu.Unlock()
	// Publish only after the ownership check and duplicate retirement commit.
	// A failed enrollment must not expose an unpersisted APNs target to sends.
	if err := p.writeDeviceIn(ctx, d); err != nil {
		if p.isRevoked(d.Credential) || p.isRevoked(d.CredentialID) {
			return pushapp.ErrCredentialRevoked
		}
		return err
	}
	if p.isRevoked(d.Credential) || p.isRevoked(d.CredentialID) {
		removed := false
		p.mu.Lock()
		if existing, ok := p.devices[d.DeviceID]; ok {
			// When p.store != nil, writeDeviceIn already committed d.DeviceID under d's credential,
			// so stay consistent with p.deleteRow(d); without a store, remove only if owned by d's credential.
			owned := p.store != nil ||
				(d.Credential != "" && (existing.Credential == d.Credential || existing.CredentialID == d.Credential)) ||
				(d.CredentialID != "" && (existing.Credential == d.CredentialID || existing.CredentialID == d.CredentialID))
			if owned {
				p.dropDeviceLocked(d.DeviceID)
				p.pendingForgets.Prune(func(x Device) bool { return x.DeviceID == d.DeviceID })
				removed = true
			}
		}
		p.mu.Unlock()
		if removed {
			p.changed()
		}
		p.deleteRow(d)
		return pushapp.ErrCredentialRevoked
	}
	d.Registering = false
	defer p.changed() // after mu is let go
	p.mu.Lock()
	defer p.mu.Unlock()
	if !samePushTarget(d, cur) {
		delete(p.failed, d.DeviceID)
	}
	for id, old := range p.devices {
		if id != d.DeviceID && db.SamePushInstallation(old, d) {
			p.dropDeviceLocked(id)
			p.pendingForgets.Prune(func(x Device) bool { return x.DeviceID == id })
		}
	}
	if latest := p.devices[d.DeviceID]; latest.LastPushAt.After(d.LastPushAt) {
		d.LastPushAt = latest.LastPushAt
	}
	p.devices[d.DeviceID] = d
	p.regEpochs.Advance(d.DeviceID)
	return nil
}

// writeDevice requires saveMu and never publishes a failed write.
func (p *Pusher) writeDevice(d Device) error {
	return p.writeDeviceIn(context.Background(), d)
}

func (p *Pusher) writeDeviceIn(parent context.Context, d Device) error {
	if p.store == nil {
		return nil
	}
	release, ok := p.writeGate().Acquire(parent)
	if !ok {
		return i18n.Err("hub-selfupdate.err_quiesced")
	}
	defer release()
	ctx, cancel := context.WithTimeout(parent, p.storeTimeout)
	defer cancel()
	if err := p.store.UpsertDevice(ctx, d); err != nil {
		p.logf("save device: %v", err)
		return err
	}
	return nil
}

// directFor selects direct APNs delivery independently of per-push-type token checks.
func (p *Pusher) directFor(d Device) bool {
	if p.direct == nil {
		return false
	}
	if p.direct.Cfg.Topic == "" {
		return true
	}
	return d.Topic == p.direct.Cfg.Topic || d.Topic == "" && d.RelayURL == ""
}

// relayed reports whether this device can be pushed through its registered relay.
func (p *Pusher) relayed(d Device) bool {
	return !p.privateOnly && !p.directFor(d) && d.RelayURL != "" && d.RelayGrant != "" && d.PushKey != ""
}

// reachable: a push to this device can go anywhere.
func (p *Pusher) reachable(d Device) bool {
	if p.directFor(d) {
		return d.APNSToken != ""
	}
	return p.relayed(d)
}

// routed: a push to the device with this credential (or push registration id) can go somewhere. APNs keeps its alerts
// while it is away, so the hub keeps none of its WebSocket's for it (notifyring.go).
func (p *Pusher) routed(id string) bool {
	if p == nil || id == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, d := range p.devices {
		if (d.DeviceID == id || d.CredentialID == id) && p.reachable(d) {
			return true
		}
	}
	return false
}

func samePushTarget(a, b Device) bool {
	return a.APNSToken == b.APNSToken && a.RelayURL == b.RelayURL && a.PushKey == b.PushKey &&
		a.Topic == b.Topic && a.APNSEnv == b.APNSEnv &&
		a.Credential == b.Credential && a.CredentialID == b.CredentialID
}

func samePushRegistration(cur, expected Device) bool {
	if !samePushTarget(cur, expected) {
		return false
	}
	return expected.RegisteredAt.IsZero() || cur.RegisteredAt.UTC().Truncate(time.Microsecond).Equal(expected.RegisteredAt.UTC().Truncate(time.Microsecond))
}

func (p *Pusher) currentPushTarget(d Device) bool {
	cur, ok := p.device(d.DeviceID)
	return ok && samePushTarget(cur, d)
}

func (p *Pusher) device(id string) (Device, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	d, ok := p.devices[id]
	return d, ok
}

// deviceRegSnapshot atomically reads id's registration snapshot and revocation
// state under p.mu (calling only leaf p.isRevoked inside p.mu).
func (p *Pusher) deviceRegSnapshot(id string) (pushapp.RegSnapshot, bool) {
	if p == nil {
		return pushapp.RegSnapshot{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	d, ok := p.devices[id]
	if !ok {
		return pushapp.RegSnapshot{}, false
	}
	return pushapp.NewRegSnapshot(d.Credential, d.CredentialID, p.regEpochs.Current(id)),
		p.isRevoked(d.Credential) || p.isRevoked(d.CredentialID)
}

// registrationStale atomically checks under p.mu whether snap has been revoked
// or superseded by a different registration for device.
func (p *Pusher) registrationStale(device string, snap pushapp.RegSnapshot) bool {
	if p == nil || !snap.Present() {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	d, ok := p.devices[device]
	return snap.Stale(p.isRevoked, ok, d.Credential, d.CredentialID, p.regEpochs.Current(device))
}

// devicesForCredential snapshots devices owned by credential (with their
// registration snapshots) plus all active device IDs under a single p.mu lock.
func (p *Pusher) devicesForCredential(credential string) (map[string]Device, map[string]pushapp.RegSnapshot, map[string]struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	owned := map[string]Device{}
	snaps := map[string]pushapp.RegSnapshot{}
	active := make(map[string]struct{}, len(p.devices))
	for id, d := range p.devices {
		active[id] = struct{}{}
		if d.Credential == credential || d.CredentialID == credential {
			owned[id] = d
			snaps[id] = pushapp.NewRegSnapshot(d.Credential, d.CredentialID, p.regEpochs.Current(id))
		}
	}
	return owned, snaps, active
}

func (p *Pusher) dropDeviceLocked(id string) {
	delete(p.devices, id)
	delete(p.failed, id)
	delete(p.replaced, id)
	delete(p.acceptedDirty, id)
	p.regEpochs.Advance(id)
}

// signedOut forgets the devices a revoked credential registered (signing out that Mac, Settings › Devices): an app signed out gets
// no more pushes, its Live Activity included. Its notification settings go with it; pairing again starts from the
// defaults. Serialized under saveMu with registerContext and setPrefsBy so an in-flight write cannot resurrect a
// revoked credential and signedOut never deletes a newer credential's registration for the same device_id.
func (p *Pusher) signedOut(credential string) {
	if p == nil || credential == "" {
		return
	}
	p.saveMu.Lock()
	p.mu.Lock()
	var gone []Device
	for id, d := range p.devices {
		if d.Credential == credential || d.CredentialID == credential {
			gone = append(gone, d)
			p.dropDeviceLocked(id)
		}
	}
	p.pendingForgets.Prune(func(x Device) bool { return x.Credential == credential || x.CredentialID == credential })
	p.mu.Unlock()
	if len(gone) > 0 {
		p.changed()
		for _, d := range gone {
			p.deleteRow(d)
			p.logf("device %s signed out: no more pushes", d.Name)
		}
	}
	p.saveMu.Unlock()
	p.webPusher().SignedOut(credential)
}

// webPusher is p's Web Push runtime (nil for a nil Pusher or unwired Web Push).
func (p *Pusher) webPusher() *pushapp.WebPusher {
	if p == nil || p.web == nil {
		return nil
	}
	return p.web.WebPusher
}

// forget drops a device, whatever token it has now (signedOut), with all of its push bookkeeping: a push accepted
// just before still marked dirty would have maintenance write a row for a device that is gone.
func (p *Pusher) forget(d Device) {
	p.saveMu.Lock()
	defer p.saveMu.Unlock()
	p.mu.Lock()
	p.dropDeviceLocked(d.DeviceID)
	p.pendingForgets.Prune(func(x Device) bool { return x.DeviceID == d.DeviceID })
	p.mu.Unlock()
	p.changed()
	p.deleteRow(d)
}

// deleteRow deletes a forgotten device's row, bounded by storeTimeout. A delete that fails is logged: the row stays,
// so the device is loaded again on the next start and gets pushes until it is forgotten again.
func (p *Pusher) deleteRow(d Device) {
	if p.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), p.storeTimeout)
	defer cancel()
	if err := p.store.DeleteDevice(ctx, d.DeviceID); err != nil {
		p.logf("forget device %s: %v", d.Name, err)
	}
}

// forgetIfCurrent drops a device whose token APNs says is dead, only while that exact registration is still current:
// a push's answer can come seconds after the app registered a new token or re-paired under a new credential, and that
// late answer must not delete the new registration and its settings. Under saveMu, so a save of a newer registration
// is not undone by the delete that follows it, or the other way round.
func (p *Pusher) forgetIfCurrent(d Device) {
	p.mu.Lock()
	cur, ok := p.devices[d.DeviceID]
	still := ok && samePushRegistration(cur, d)
	gen := p.regEpochs.Current(d.DeviceID)
	p.mu.Unlock()
	if !still {
		p.logf("device %s: its old token is gone; kept, it has registered a new one", d.Name)
		return
	}
	p.forgetIfCurrentAt(pushapp.NewDeferredForget(d, gen))
}

func (p *Pusher) forgetIfCurrentAt(f pushapp.DeferredForget[Device]) {
	d := f.Target()
	release, ok := p.writeGate().AcquireOrDefer(context.Background(), func() {
		p.mu.Lock()
		p.pendingForgets.AddIfCurrent(&p.regEpochs, d.DeviceID, f)
		p.mu.Unlock()
	})
	if !ok {
		return
	}
	defer release()
	p.saveMu.Lock()
	defer p.saveMu.Unlock()
	p.mu.Lock()
	cur, exists := p.devices[d.DeviceID]
	still := exists && p.regEpochs.Matches(d.DeviceID, f.Epoch()) && samePushRegistration(cur, d)
	p.mu.Unlock()
	if !still {
		p.logf("device %s: its old token is gone; kept, it has registered a new one", d.Name)
		return
	}
	if p.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), p.storeTimeout)
		deleted, err := p.store.DeleteDeviceIfCurrent(ctx, d)
		if err != nil {
			p.logf("forget device %s: %v", d.Name, err)
		}
		if err == nil && !deleted {
			rows, readErr := p.store.Devices(ctx)
			if readErr == nil {
				p.mu.Lock()
				delete(p.devices, d.DeviceID)
				for _, row := range rows {
					if row.DeviceID == d.DeviceID {
						p.devices[d.DeviceID] = row
					}
				}
				p.regEpochs.Advance(d.DeviceID)
				p.mu.Unlock()
				p.changed()
			} else {
				p.logf("reload push registration after late gone: %v", readErr)
			}
			cancel()
			p.logf("device %s: its old token is gone; kept, persisted registration changed", d.Name)
			return
		}
		cancel()
	}
	p.mu.Lock()
	p.dropDeviceLocked(d.DeviceID)
	p.mu.Unlock()
	p.changed()
}

// changed tells devicesChanged (nil: nobody) the devices or their settings may differ now.
func (p *Pusher) changed() {
	if p.devicesChanged != nil {
		p.devicesChanged()
	}
}

// prefs is a device's notification settings (defaults when it never set any).
func (p *Pusher) prefs(id string) NotifyPrefs {
	p.mu.Lock()
	defer p.mu.Unlock()
	return devicePrefs(p.devices[id].Prefs)
}

// notifyPrefs resolves the identities used by notification transports to their push registration. Web Push names its
// DeviceID directly; WebSockets and offline rings name the authenticated credential. Prefer an exact DeviceID for
// compatibility with devices whose registration and credential IDs are the same. Credential matches prefer a configured
// row, then the newest update and finally DeviceID order, so settings-only and replacement rows cannot randomize selection.
func (p *Pusher) notifyPrefs(device, credential string) NotifyPrefs {
	p.mu.Lock()
	defer p.mu.Unlock()
	if device != "" {
		if d, ok := p.devices[device]; ok {
			return devicePrefs(d.Prefs)
		}
	}
	if credential != "" {
		if d, ok := p.devices[credential]; ok {
			return devicePrefs(d.Prefs)
		}
		var best Device
		found := false
		for _, d := range p.devices {
			if d.CredentialID != credential && d.Credential != credential {
				continue
			}
			configured, bestConfigured := len(d.Prefs) > 0, len(best.Prefs) > 0
			take := !found
			if found {
				switch {
				case configured != bestConfigured:
					take = configured
				case d.UpdatedAt.After(best.UpdatedAt):
					take = true
				case d.UpdatedAt.Equal(best.UpdatedAt) && d.DeviceID < best.DeviceID:
					take = true
				}
			}
			if take {
				best, found = d, true
			}
		}
		if found {
			return devicePrefs(best.Prefs)
		}
	}
	return devicePrefs(nil)
}

// setPrefsBy stores a device's notification settings (also for a device that has not registered a token yet),
// written with a device token (`credential`): a device that has none recorded takes it, so revoking the token
// forgets a device only its prefs made (a browser's Settings › Notifications, which never registers a push token).
// The row is written under saveMu, not mu: a slow database holds this one save (up to storeTimeout), not every
// other device's settings and every push. The settings take effect once the row is written.
func (p *Pusher) setPrefsBy(id, credential string, prefs NotifyPrefs) error {
	return p.setPrefsByContext(context.Background(), id, credential, prefs)
}

func (p *Pusher) setPrefsByContext(parent context.Context, id, credential string, prefs NotifyPrefs) error {
	raw, _ := json.Marshal(prefs)
	p.saveMu.Lock()
	defer p.saveMu.Unlock()
	if p.isRevoked(credential) {
		return pushapp.ErrCredentialRevoked
	}
	if p.store != nil {
		release, ok := p.writeGate().Acquire(parent)
		if !ok {
			return i18n.Err("hub-selfupdate.err_quiesced")
		}
		defer release()
		ctx, cancel := context.WithTimeout(parent, p.storeTimeout)
		err := p.store.SetDevicePrefs(ctx, id, credential, raw)
		cancel()
		if err != nil {
			if p.isRevoked(credential) {
				return pushapp.ErrCredentialRevoked
			}
			return err
		}
	}
	if p.isRevoked(credential) {
		p.mu.Lock()
		cur, ok := p.devices[id]
		owned := ok && (cur.Credential == credential || cur.CredentialID == credential)
		if owned {
			delete(p.devices, id)
			delete(p.failed, id)
			delete(p.replaced, id)
			delete(p.acceptedDirty, id)
		}
		p.mu.Unlock()
		if owned {
			p.changed()
		}
		deleteDB := owned
		if !ok && p.store != nil {
			ctx, cancel := context.WithTimeout(context.Background(), p.storeTimeout)
			rows, err := p.store.Devices(ctx)
			cancel()
			if err == nil {
				for _, row := range rows {
					if row.DeviceID == id && (row.Credential == credential || row.CredentialID == credential) {
						deleteDB = true
						break
					}
				}
			}
		}
		if deleteDB {
			p.deleteRow(Device{DeviceID: id, Name: id})
		}
		return pushapp.ErrCredentialRevoked
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	d, ok := p.devices[id]
	if !ok {
		d = Device{DeviceID: id}
	}
	if d.Credential == "" {
		d.Credential = credential
	}
	d.Prefs = raw
	p.devices[id] = d
	p.changed() // "Needs you" and Phone Muted decide whether an MCP form would be pushed
	return nil
}

// editPrefs changes a device's settings with edit and stores them as setPrefsBy does, holding prefsEdit from the read
// to the write: two partial changes at once (the apps send one switch per PUT) both take effect, the later one is not
// written over the settings as they were before the earlier was stored. before is the settings as they were; after
// as stored, normalized as devicePrefs reads them. An error from edit stores nothing.
func (p *Pusher) editPrefs(id, credential string, edit func(*NotifyPrefs) error) (before, after NotifyPrefs, err error) {
	return p.editPrefsContext(context.Background(), id, credential, edit)
}

func (p *Pusher) editPrefsContext(ctx context.Context, id, credential string, edit func(*NotifyPrefs) error) (before, after NotifyPrefs, err error) {
	p.prefsEdit.Lock()
	defer p.prefsEdit.Unlock()
	after = p.prefs(id)
	before = after
	if after.Look != nil {
		look := *after.Look
		before.Look = &look // a partial look changes the one after points to
	}
	if err := edit(&after); err != nil {
		return before, after, err
	}
	raw, _ := json.Marshal(after)
	after = devicePrefs(raw) // normalizes an unknown "done"
	return before, after, p.setPrefsByContext(ctx, id, credential, after)
}

// mailTargets are the languages some device wants its mail translated into (Settings › Translation on, mail in scope).
func (p *Pusher) mailTargets() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, d := range p.devices {
		t := devicePrefs(d.Prefs).Translate
		if t.Enabled && t.Mail && assistantwire.TranslateLanguages[t.Target] != "" && !seen[t.Target] {
			seen[t.Target] = true
			out = append(out, t.Target)
		}
	}
	sort.Strings(out)
	return out
}

// ready reports whether pushes can go anywhere (a device that can be reached: the hub's own key, or its relay).
func (p *Pusher) ready() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, d := range p.devices {
		if p.reachable(d) {
			return true
		}
	}
	return false
}

// How this hub's pushes reach a device, and why one does not go (docs/operations/push-relay.md, #5998).
const (
	pushDirect      = "direct" // the hub's own APNs key (apns.json)
	pushRelay       = "relay"  // the relay the phone registered with
	pushNone        = "none"
	pushNoToken     = "no_token"     // the device has no APNs token: notifications not allowed, or APNs refused it
	pushRelayFailed = "relay_failed" // the phone's relay registration failed (Detail: its words)
	pushNoRelay     = "no_relay"     // no apns.json, and the phone names no relay (a build without one, or an older app)
	pushFailed      = "push_failed"  // the way is there, but the last push did not go (Detail: APNs' or the relay's words)
	pushNoKey       = "no_push_key"  // office network mode: the phone registered no push key, so nothing it can open is sent
	relayErrorMax   = 300            // bounds what a phone may say about its relay registration
)

// pushRoute and pushDevice are the device push-way wire shapes owned by hub/push.
type (
	pushRoute  = push.Route
	pushDevice = push.Device
)

// pushFailure is the last push to a device that did not go. Kept in memory: the next push says again.
type pushFailure struct {
	text string
	at   time.Time
}

// routeOf is d's way now.
func (p *Pusher) routeOf(d Device) pushRoute {
	var r pushRoute
	switch {
	case d.APNSToken == "":
		return pushRoute{Route: pushNone, Reason: pushNoToken}
	case p.directFor(d):
		r.Route = pushDirect
	case p.relayed(d):
		r.Route = pushRelay
	case d.RelayError != "":
		detail := d.RelayError
		if d.RelayURL != "" {
			detail += " (relay " + d.RelayURL + ")"
		}
		return pushRoute{Route: pushNone, Reason: pushRelayFailed, Detail: detail}
	case d.RelayURL != "" && d.RelayGrant != "":
		return pushRoute{Route: pushNone, Reason: pushRelayFailed, Detail: "no push key"}
	default:
		return pushRoute{Route: pushNone, Reason: pushNoRelay}
	}
	p.mu.Lock()
	f, failed := p.failed[d.DeviceID]
	p.mu.Unlock()
	if failed {
		at := f.at
		r.Reason, r.Detail, r.FailedAt = pushFailed, f.text, &at
	}
	return r
}

// routeOfID is the way of the device with this id; ok false when the hub has no such device.
func (p *Pusher) routeOfID(id string) (pushRoute, bool) {
	d, ok := p.device(id)
	if !ok {
		return pushRoute{}, false
	}
	return p.routeOf(d), true
}

// pushed notes how a push to d's own token went, ignoring stale outcomes after target change or removal.
func (p *Pusher) pushed(d Device, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		cur, ok := p.devices[d.DeviceID]
		if !ok || !samePushTarget(cur, d) {
			return
		}
		p.failed[d.DeviceID] = pushFailure{text: clipRelayError(err.Error()), at: p.now().UTC()}
		return
	}
	if p.acceptedLocked(d) {
		delete(p.failed, d.DeviceID)
	}
}

// pushedAs is pushed for pushType; Live Activity pushes use their own token and neither set nor clear push_failed.
func (p *Pusher) pushedAs(d Device, pushType string, err error) {
	if pushType != "liveactivity" {
		p.pushed(d, err)
		return
	}
	if err == nil {
		p.mu.Lock()
		p.acceptedLocked(d)
		p.mu.Unlock()
	}
}

// acceptedLocked records LastPushAt when APNs or the relay accepted a push for d's current target. p.mu is held.
func (p *Pusher) acceptedLocked(d Device) bool {
	cur, ok := p.devices[d.DeviceID]
	if !ok || !samePushTarget(cur, d) {
		return false
	}
	cur.LastPushAt = p.now().UTC()
	p.devices[d.DeviceID] = cur
	if p.acceptedDirty == nil {
		p.acceptedDirty = map[string]bool{}
	}
	p.acceptedDirty[d.DeviceID] = true
	return true
}

// settingsOnly marks a preferences-only row that never registered for APNs (#1911).
func settingsOnly(d Device) bool { return d.APNSToken == "" && d.Kind == "" }

// routesByCredential returns the latest registered device route per credential, skipping settings-only rows.
func (p *Pusher) routesByCredential() map[string]pushRoute {
	out := map[string]pushRoute{}
	if p == nil {
		return out
	}
	for _, d := range p.list() {
		if d.Credential != "" && !settingsOnly(d) {
			if _, seen := out[d.Credential]; !seen {
				out[d.Credential] = p.routeOf(d)
			}
		}
	}
	return out
}

// list is every device, newest registration first.
func (p *Pusher) list() []Device {
	p.mu.Lock()
	out := make([]Device, 0, len(p.devices))
	for _, d := range p.devices {
		out = append(out, d)
	}
	p.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out
}

// pushDeviceDeps binds GET /api/v1/devices/push to the root's device list.
func (h *Hub) pushDeviceDeps() push.DeviceDeps {
	return push.DeviceDeps{
		Direct: func() bool { return h.push != nil && h.push.direct != nil },
		Devices: func() []push.Device {
			devices := []push.Device{}
			if h.push == nil {
				return devices
			}
			for _, d := range h.push.list() {
				if !settingsOnly(d) {
					devices = append(devices, push.Device{DeviceID: d.DeviceID, Name: d.Name, Kind: d.Kind, UpdatedAt: d.UpdatedAt, Push: h.push.routeOf(d)})
				}
			}
			return devices
		},
		Web: h.webPushList,
	}
}

// pushReady reports whether any registered device or current Web Push browser has a usable push route.
func (h *Hub) pushReady() bool {
	if h.push == nil {
		return false
	}
	for _, d := range h.push.list() {
		if r := h.push.routeOf(d).Route; (r == pushRelay || r == pushDirect && (!h.push.privateOnly || d.PushKey != "")) &&
			!h.push.isRevoked(d.Credential) && !h.push.isRevoked(d.CredentialID) {
			return true
		}
	}
	w := h.push.webPusher()
	if key := w.CurrentKey(); key != "" {
		for _, s := range w.List() {
			if s.Key == key && !w.IsRevoked(s.Credential) {
				return true
			}
		}
	}
	return false
}

// clipRelayError keeps what a phone or a failed push says to one line of relayErrorMax bytes.
func clipRelayError(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= relayErrorMax {
		return s
	}
	cut := relayErrorMax
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
