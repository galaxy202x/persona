package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/push"
	pushapp "github.com/nwverse/persona/server/internal/hub/push/app"
)

// The "Fleet" Live Activity (docs/apple/live-activity.md): one activity per phone, on the lock screen and in the Dynamic
// Island, summing up every agent that needs you, is working, or finished unseen.
//
// The stateful delivery runtime (rows, registration snapshots, coalescing, per-device pacing, push-to-start claim/hold
// lifecycle, pause/resume ordering, revocation fencing, and Home Screen widget wake tracking) lives in
// server/internal/hub/push/app.LiveActivities. This file keeps only the thin Hub wiring adapter and route mounting.

const (
	fleetCoalesce     = pushapp.FleetCoalesce
	fleetMinGap       = pushapp.FleetMinGap
	fleetStaleIn      = pushapp.FleetStaleIn
	fleetRefresh      = pushapp.FleetRefresh
	fleetOpenFresh    = pushapp.FleetOpenFresh
	fleetEndAfter     = pushapp.FleetEndAfter
	fleetDoneLinger   = pushapp.FleetDoneLinger
	fleetMaxAge       = pushapp.FleetMaxAge
	fleetRetireBefore = pushapp.FleetRetireBefore
)

// The activity's content and numbers are the manager's (assistant/fleetlive/fleet_live.go): the hub gives each device
// its part and pushes it.
type (
	FleetState    = assistantwire.FleetState
	FleetLook     = assistantwire.FleetLook
	FleetStats    = assistantwire.FleetStats
	FleetLoad     = assistantwire.FleetLoad
	FleetItem     = assistantwire.FleetItem
	FleetProgress = assistantwire.FleetProgress
)

// fleetStats are the island's numbers as the manager told them last.
func (h *Hub) fleetStats() FleetStats {
	_, stats := h.fleetLive()
	return stats
}

func liveActivityPrefsOf(p NotifyPrefs) pushapp.LiveActivityPrefs {
	left, right := p.Island.sides()
	return pushapp.LiveActivityPrefs{
		LiveActivity:     p.LiveActivity,
		LockDetails:      p.LockDetails,
		Look:             p.Look,
		IslandLeft:       left,
		IslandRight:      right,
		IslandMachine:    p.Island.Machine,
		MuteWhileDesktop: p.MuteWhileDesktop,
		MutedManagers:    p.MutedManagers,
	}
}

func forDevice(s FleetState, p NotifyPrefs, stats FleetStats) FleetState {
	return pushapp.ForDevice(s, liveActivityPrefsOf(p), stats)
}

func fleetEmpty(s FleetState) bool { return pushapp.FleetEmpty(s) }

func toLiveStartResult(o pushResult) pushapp.StartResult {
	switch o {
	case pushAccepted:
		return pushapp.StartAccepted
	case pushRefused:
		return pushapp.StartRefused
	default:
		return pushapp.StartUnknown
	}
}

// liveActivities is the hub root's thin gateway shell around pushapp.LiveActivities.
type liveActivities struct {
	*pushapp.LiveActivities
	h *Hub
}

func newLiveActivities(h *Hub) *liveActivities {
	la := &liveActivities{h: h}
	la.LiveActivities = pushapp.NewLiveActivities(pushapp.LiveActivityConfig{
		Store: func() pushapp.LiveActivityStore {
			if h == nil || h.store == nil {
				return nil
			}
			return h.store
		},
		WriteGate: func() pushapp.WriteGate {
			if h == nil {
				return pushapp.WriteGate{}
			}
			return h.quiesce.writeGate()
		},
		SpawnWorker: func(fn func()) {
			if h == nil {
				go fn()
				return
			}
			h.nodeWorkers.Add(1)
			go func() {
				defer h.nodeWorkers.Done()
				fn()
			}()
		},
		FleetLive: func() (FleetState, FleetStats, string) {
			if h == nil {
				return FleetState{}, FleetStats{}, ""
			}
			return h.fleetLiveOf()
		},
		BroadcastFleet: func(st FleetState) {
			if h != nil {
				h.broadcast(newFleetEvent(st))
			}
		},
		MetricsInterval: func() time.Duration {
			if h == nil || h.cfg == nil {
				return 0
			}
			return h.cfg.Notify.liveMetrics()
		},
		UserLang:      h.userLang,
		IsMember:      h.peerComponent().IsMember,
		DRQuarantined: h.drQuarantined,
		PhoneOpen:     h.phoneOpen,
		DesktopOnline: func() bool {
			return h != nil && h.push != nil && h.push.desktopOnline != nil && h.push.desktopOnline()
		},
		PrivateOnly: func() bool {
			return h != nil && h.push != nil && h.push.privateOnly
		},
		Device: func(id string) (db.Device, bool) {
			if h == nil || h.push == nil {
				return db.Device{}, false
			}
			return h.push.device(id)
		},
		ListDevices: func() []db.Device {
			if h == nil || h.push == nil {
				return nil
			}
			return h.push.list()
		},
		Reachable: func(d db.Device) bool {
			return h != nil && h.push != nil && h.push.reachable(d)
		},
		DevicePrefs: func(raw json.RawMessage) pushapp.LiveActivityPrefs {
			return liveActivityPrefsOf(devicePrefs(raw))
		},
		InQuiet: func(raw json.RawMessage) bool {
			return h != nil && h.push != nil && h.push.inQuiet(devicePrefs(raw))
		},
		IsRevoked: func(credential string) bool {
			return h != nil && h.push != nil && h.push.isRevoked(credential)
		},
		PrincipalID: func(ctx context.Context) string {
			return principalOf(ctx).ID
		},
		DeviceRegSnapshot: func(id string) (pushapp.RegSnapshot, bool) {
			if h == nil || h.push == nil {
				return pushapp.RegSnapshot{}, false
			}
			return h.push.deviceRegSnapshot(id)
		},
		RegistrationStale: func(device string, snap pushapp.RegSnapshot) bool {
			return h != nil && h.push != nil && h.push.registrationStale(device, snap)
		},
		DevicesForCredential: func(credential string) (map[string]db.Device, map[string]pushapp.RegSnapshot, map[string]struct{}) {
			if h == nil || h.push == nil {
				return nil, nil, nil
			}
			return h.push.devicesForCredential(credential)
		},
		SendLiveActivity: func(d db.Device, token string, payload map[string]any, priority string, gone func()) <-chan struct{} {
			if h == nil || h.push == nil {
				done := make(chan struct{})
				close(done)
				return done
			}
			return h.push.sendLiveActivity(d, token, payload, priority, gone)
		},
		SendStart: func(d db.Device, token string, payload map[string]any, gone func(), outcome func(pushapp.StartResult)) <-chan struct{} {
			if h == nil || h.push == nil {
				if outcome != nil {
					outcome(pushapp.StartRefused)
				}
				done := make(chan struct{})
				close(done)
				return done
			}
			return h.push.sendLiveActivityThen(d, token, compatibleStartPayload(d, payload), "10", gone, func(o pushResult) {
				if outcome != nil {
					outcome(toLiveStartResult(o))
				}
			})
		},
		WidgetDevices: func() []string {
			if h == nil || h.push == nil {
				return nil
			}
			return h.push.widgetDevices()
		},
		WakeWidgets: func(ids map[string]bool) {
			if h != nil && h.push != nil {
				h.push.wakeDevices("widgets", ids)
			}
		},
		Logf:          h.logf,
		IdentityLabel: trafficIdentity,
		StoreTimeout:  deviceStoreTimeout,
		AnswerLimit:   helloPendingLimit,
	})
	return la
}

func (la *liveActivities) run(ctx context.Context)  { la.Run(ctx) }
func (la *liveActivities) load(ctx context.Context) { la.Load(ctx) }
func (la *liveActivities) changed() {
	if la == nil {
		return
	}
	la.LiveActivities.Changed()
}
func (la *liveActivities) snapshot() FleetState                 { return la.Snapshot() }
func (la *liveActivities) broadcast(st FleetState)              { la.Broadcast(st) }
func (la *liveActivities) tick()                                { la.Tick() }
func (la *liveActivities) metrics(last FleetState, t time.Time) { la.Metrics(last, t) }
func (la *liveActivities) phoneLeft(device string, clean bool) {
	if la == nil {
		return
	}
	la.PhoneLeft(device, clean)
}
func (la *liveActivities) phoneAnswered(ctx context.Context, device string) {
	if la == nil {
		return
	}
	la.PhoneAnswered(ctx, device)
}
func (la *liveActivities) phoneConnectedLater(pushID, credential string) {
	if la == nil {
		return
	}
	la.PhoneConnectedLater(pushID, credential)
}
func (la *liveActivities) settingsChanged(device string, before, after NotifyPrefs) {
	if la == nil {
		return
	}
	la.SettingsChanged(device, liveActivityPrefsOf(before), liveActivityPrefsOf(after))
}
func (la *liveActivities) flush(st FleetState, urgent, force bool, settingsDevices ...string) time.Time {
	return la.Flush(st, urgent, force, settingsDevices...)
}
func (la *liveActivities) claimStart(r db.LiveActivity, now time.Time) (time.Time, bool) {
	return la.ClaimStart(r, now)
}
func (la *liveActivities) holdStart(ctx context.Context, device string, asOf time.Time, hold time.Duration) {
	la.HoldStart(ctx, device, asOf, hold)
}
func (la *liveActivities) endCredential(credential string) {
	if la == nil {
		return
	}
	la.EndCredential(credential)
}
func (la *liveActivities) retire(now time.Time) { la.Retire(now) }
func (la *liveActivities) update(device string, fn func(*db.LiveActivity)) {
	la.Update(device, fn)
}
func (la *liveActivities) updateIfPresent(device string, fn func(*db.LiveActivity) bool) {
	la.UpdateIfPresent(device, fn)
}
func (la *liveActivities) updateContext(ctx context.Context, device string, fn func(*db.LiveActivity)) error {
	return la.UpdateContext(ctx, device, fn)
}
func (la *liveActivities) resumeWrites() {
	if la == nil {
		return
	}
	la.ResumeWrites()
}

// routes mounts the Live Activity report and fleet-state routes on the protected app api mux.
func (la *liveActivities) routes(api *http.ServeMux) {
	push.RegisterLiveActivityRoutes(api, push.LiveActivityDeps{
		UpdateContext: la.UpdateContext,
		EndToken:      la.EndToken,
		Now:           la.Now,
		FleetState: func() FleetState {
			st := la.Snapshot()
			stats := la.FleetStats()
			st.Stats = &stats
			return st
		},
	})
}
