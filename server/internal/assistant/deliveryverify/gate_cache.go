package deliveryverify

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/workspace/deliveryrepo"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	gateCacheCapacity  = 512
	legacyGateQuiet    = 10 * time.Minute
	missingGateReason  = "verifier_not_configured"
	missingGateMessage = "no delivery gate verifier is configured for this repository"
)

type gateFleet interface {
	MachineResources(string) (*proto.Machine, *proto.MetricSample, *bool)
}

type gateScope struct {
	machine    string
	repository deliveryrepo.Ref
	instance   proto.NodeInstanceID
}

// GateCache remembers verifier availability, independent of the commit being checked. The node loads its registry
// at startup, so its process instance is the configuration generation. The zero value is ready for use.
type GateCache struct {
	mu       sync.Mutex
	observed map[gateScope]gateAvailability
	probing  map[gateScope]chan struct{}
}

type gateAvailability struct {
	at      time.Time
	missing bool
}

func gateScopeFor(fleet gateFleet, machine string, repo deliveryrepo.Ref) (gateScope, bool) {
	scope := gateScope{machine: machine, repository: repo}
	if fleet != nil {
		if m, _, _ := fleet.MachineResources(machine); m != nil {
			scope.machine = m.ID
			if m.NodeInstance.Valid() {
				scope.instance = m.NodeInstance.ID
			}
			return scope, m.Online
		}
	}
	return scope, true
}

func isGateNotConfigured(err error) bool {
	refusal, ok := errors.AsType[*rpc.Error](err)
	return ok && refusal != nil && refusal.Code == repositorywire.DeliveryGateNotConfigured
}

// Caller applies the cache to gate requests. Explicit checks always go to the node and update its availability.
func (c *GateCache) Caller(call NodeCall, fleet gateFleet, fresh bool, now time.Time) NodeCall {
	if call == nil {
		return nil
	}
	return func(ctx context.Context, machine, method string, params, out any) error {
		if method != repositorywire.MethodDeliveryGateStatus {
			return call(ctx, machine, method, params, out)
		}
		p, ok := params.(repositorywire.DeliveryEvidenceParams)
		if !ok {
			return call(ctx, machine, method, params, out)
		}
		repo := deliveryrepo.Requested(p.Repository, p.RepositoryURL)
		if repo.Path() == "" {
			return call(ctx, machine, method, params, out)
		}
		scope := func() gateScope {
			key, _ := gateScopeFor(fleet, machine, repo)
			return key
		}
		return c.check(ctx, scope, fresh, now, func() error { return call(ctx, machine, method, params, out) })
	}
}

// begin shares the first probe only while availability is unknown. A configured verifier still checks each commit.
func (c *GateCache) begin(key gateScope, now time.Time) (gateAvailability, <-chan struct{}, func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	known, ok := c.availabilityLocked(key, now)
	if ok {
		return known, nil, nil
	}
	if wait := c.probing[key]; wait != nil {
		return gateAvailability{}, wait, nil
	}
	if c.probing == nil {
		c.probing = make(map[gateScope]chan struct{})
	}
	done := make(chan struct{})
	c.probing[key] = done
	return gateAvailability{}, nil, func() {
		c.mu.Lock()
		delete(c.probing, key)
		close(done)
		c.mu.Unlock()
	}
}

func (c *GateCache) check(ctx context.Context, scope func() gateScope, fresh bool, now time.Time, call func() error) error {
	for ctx.Err() == nil {
		key := scope()
		known, wait, finish := c.begin(key, now)
		if finish != nil {
			defer finish()
		}
		if !fresh && wait != nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-wait:
			}
			if key != scope() {
				continue
			}
			c.mu.Lock()
			known, _ = c.availabilityLocked(key, now)
			c.mu.Unlock()
		}
		if !fresh && known.missing {
			return &rpc.Error{Code: repositorywire.DeliveryGateNotConfigured, Message: missingGateMessage}
		}

		err := call()
		missing := isGateNotConfigured(err)
		if (missing || err == nil) && key == scope() {
			c.remember(key, gateAvailability{at: now, missing: missing})
		}
		return err
	}
	return ctx.Err()
}

func (c *GateCache) availabilityLocked(key gateScope, now time.Time) (gateAvailability, bool) {
	entry, ok := c.observed[key]
	if ok && key.instance == "" && !now.Before(entry.at.Add(legacyGateQuiet)) {
		delete(c.observed, key)
		return gateAvailability{}, false
	}
	return entry, ok
}

func (c *GateCache) remember(key gateScope, entry gateAvailability) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.observed == nil {
		c.observed = make(map[gateScope]gateAvailability)
	}
	if observed, ok := c.observed[key]; ok && entry.at.Before(observed.at) {
		return
	} else if !ok && len(c.observed) >= gateCacheCapacity {
		var oldest gateScope
		var at time.Time
		for scope, observed := range c.observed {
			if at.IsZero() || observed.at.Before(at) {
				oldest, at = scope, observed.at
			}
		}
		delete(c.observed, oldest)
	}
	c.observed[key] = entry
}

// HasMissingGate reports whether the last gate observation found no configured verifier.
func HasMissingGate(report *assistantwire.DeliveryVerification) bool {
	return report != nil && slices.ContainsFunc(report.Checks, func(check assistantwire.DeliveryCheck) bool {
		return check.Kind == assistantwire.DeliveryCheckGate && check.Status == assistantwire.DeliveryUnverified &&
			(check.Reason == missingGateReason || check.Reason == repository.PRFollowupReasonHostNotConnected)
	})
}

// RecheckDue lets the existing evidence refresh revisit a saved missing-verifier report after its quiet period or
// a change of node or process instance. The first PR in the report owns the gate subject.
func (c *GateCache) RecheckDue(report *assistantwire.DeliveryVerification, fleet gateFleet, agents func() []proto.Session, now time.Time) bool {
	if !HasMissingGate(report) {
		return false
	}
	pr := relevantPR(claims{}, report.Checks)
	if pr == nil {
		return false
	}
	repo := repositoryOf(pr.URL)
	target := deliveryrepo.Requested(repo.path, repo.canonical)
	if target.Path() == "" {
		return false
	}
	for _, agent := range gateCandidates(agents()) {
		key, online := gateScopeFor(fleet, agent.MachineID, target)
		if !online {
			continue
		}
		c.mu.Lock()
		known, _ := c.availabilityLocked(key, now)
		c.mu.Unlock()
		if !known.missing {
			return true
		}
	}
	return false
}
