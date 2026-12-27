package upgrade

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
)

// AppIdentity is the admission identity of one inventory entry. A report stored before the inventory carried a
// channel has none and is judged as its platform's default unit.
func AppIdentity(app assistantwire.ClientApp) ClientIdentity {
	return NewClientIdentity(app.Platform, app.Channel, compat.ParseClientBuild(app.Build), app.ClientProtocol, app.MinHubProtocol)
}

// RegisteredDevices returns the names of the credentials that can still sign in, keyed by token id. The result is
// never nil.
func RegisteredDevices(tokens []db.DeviceToken, now time.Time) map[string]string {
	names := make(map[string]string, len(tokens))
	for _, token := range tokens {
		if token.RevokedAt == nil && (token.ExpiresAt == nil || token.ExpiresAt.After(now)) {
			names[token.ID] = token.Name
		}
	}
	return names
}

// ClientVerdict is what a program's rules say about one client.
type ClientVerdict struct {
	id, name   string
	app        assistantwire.ClientApp
	online     bool
	reason     ClientCompatibility
	previously bool
}

// Name is the device's registered name, "" when it has none.
func (v ClientVerdict) Name() string { return v.name }

// App is the client's own report.
func (v ClientVerdict) App() assistantwire.ClientApp { return v.app }

// Online reports whether the client is connected now.
func (v ClientVerdict) Online() bool { return v.online }

// Affected reports whether the assessed program refuses the client.
func (v ClientVerdict) Affected() bool { return v.reason != ClientCompatible() }

// PreviouslyIncompatible reports whether the running program refuses it too. It is false without a baseline.
func (v ClientVerdict) PreviouslyIncompatible() bool { return v.previously }

// ClientAssessor judges clients one by one against one program's rules and adds up the impact. The online preflight
// and the direct deployment check both use it, each with the rules of the program it would start. What a refusal
// means is theirs to decide: the first asks only about newly affected clients, the second refuses on any.
type ClientAssessor struct {
	policy      HubPolicy
	hubProtocol int
	baseline    *clientBaseline
	devices     map[string]string
	observed    map[string]struct{}
	affected    []ClientVerdict
	byDevice    map[string]int // index in affected
}

type clientBaseline struct {
	policy      HubPolicy
	hubProtocol int
}

// NewClientAssessor assesses against policy as a program speaking hubProtocol applies it. devices are the registered
// credentials (RegisteredDevices); nil means they are unknown and every client counts.
func NewClientAssessor(policy HubPolicy, hubProtocol int, devices map[string]string) *ClientAssessor {
	return &ClientAssessor{policy: policy, hubProtocol: hubProtocol, devices: devices,
		observed: map[string]struct{}{}, byDevice: map[string]int{}}
}

// WithBaseline also judges each client by the running program's rules, which splits the affected ones into newly
// affected and already incompatible.
func (a *ClientAssessor) WithBaseline(policy HubPolicy, hubProtocol int) *ClientAssessor {
	a.baseline = &clientBaseline{policy, hubProtocol}
	return a
}

// Assess judges one client. It returns false for a credential that is no longer registered: it is not a device,
// except for a pairing token that has not been traded yet.
func (a *ClientAssessor) Assess(id string, app assistantwire.ClientApp, online bool) (ClientVerdict, bool) {
	name, registered := a.devices[id]
	if a.devices != nil && !registered && id != "" && !strings.HasPrefix(id, "pair_") {
		return ClientVerdict{}, false
	}
	if registered {
		a.observed[id] = struct{}{}
	}
	identity := AppIdentity(app)
	v := ClientVerdict{id: id, name: name, app: app, online: online, reason: a.policy.CheckClientIdentity(a.hubProtocol, identity)}
	if b := a.baseline; b != nil {
		v.previously = b.policy.CheckClientIdentity(b.hubProtocol, identity) != ClientCompatible()
	}
	if v.Affected() {
		a.record(v)
	}
	return v, true
}

// record keeps one verdict per device. A device can hold several connections; a newly affected one stands for it.
func (a *ClientAssessor) record(v ClientVerdict) {
	if v.id != "" {
		if i, ok := a.byDevice[v.id]; ok {
			if a.affected[i].previously && !v.previously {
				a.affected[i] = v
			}
			return
		}
		a.byDevice[v.id] = len(a.affected)
	}
	a.affected = append(a.affected, v)
}

// Affected returns the refused clients, one per device, in the order they were assessed.
func (a *ClientAssessor) Affected() []ClientVerdict { return a.affected }

// Coverage adds up what was assessed and names what could not be observed.
func (a *ClientAssessor) Coverage() ImpactCoverage {
	c := ImpactCoverage{
		knownAffected:        len(a.affected),
		manageableObserved:   len(a.observed),
		unobservedManageable: len(a.devices) - len(a.observed),
		surfaces:             DefaultUnobservedSurfaces(),
	}
	for _, v := range a.affected {
		switch v.reason {
		case ClientTooOld():
			c.recoverable++
		case HubTooOld():
			c.serverMismatch++
		}
		if a.baseline != nil {
			if v.previously {
				c.alreadyIncompatible++
			} else {
				c.newlyAffected++
			}
		}
		if _, registered := a.devices[v.id]; registered {
			c.manageableRejected++
		}
	}
	c.lastEntryLockout = c.manageableObserved > 0 && c.manageableRejected == c.manageableObserved
	return c
}
