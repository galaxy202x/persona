package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// PreflightInboxAgent validates a new-Agent Inbox suggestion's tier and, when readonly is requested
// (or the chosen tier/role enforces read-only), verifies read-only launch compatibility on the target
// computer using the same ResolveLaunch pipeline as owner-confirmed agent_start. Unknown/offline
// targets and non-read-only transient failures fail open so suggestions are never falsely blocked
// before confirmation.
func (c *Component) PreflightInboxAgent(ctx context.Context, machine, tier, model string, readonly bool, callerSpace, directionID string) (resolvedTier string, err error) {
	tier = strings.TrimSpace(tier)
	model = strings.TrimSpace(model)
	rolesEnabled := c.collaborationRolesEnabled(ctx)
	var target assistantwire.Device
	var hasTarget bool
	if targetName := cmp.Or(strings.TrimSpace(machine), c.host.Settings(ctx).machineID); targetName != "" {
		target, hasTarget = c.host.MachineByName(ctx, targetName)
	}
	roleReadonly := false
	if tier != "" {
		pick, pickErr := c.PickTierCandidate(ctx, tier, TierFacts{
			Machine: target.ID, Model: model, TaskDispatch: rolesEnabled,
		})
		if pickErr != nil {
			return "", pickErr
		}
		resolvedTier = pick.Name
		roleReadonly = pick.Name != "" && pick.Tier.Readonly
	}
	if !readonly && !roleReadonly {
		return resolvedTier, nil
	}
	if !hasTarget || !(target.Online || target.Reachable || target.Kind == "local") {
		return resolvedTier, nil
	}
	effHost := AgentStartHost(target, "")
	lctx, cancel := context.WithTimeout(WithLauncherStartRead(ctx), c.host.AgentStartListTimeout())
	res, listErr := c.machineLauncherListing(lctx, target.ID, effHost)
	list, hostRuntime := c.MachineLaunchersFrom(lctx, target.ID, res, true)
	cancel()
	if listErr != nil || (effHost != "" && !hostRuntime) {
		return resolvedTier, nil
	}
	liveKnown := res.Launchers != nil && (hostRuntime || hasLiveNodeRow(res.Launchers, list))
	if !liveKnown {
		return resolvedTier, nil
	}
	list = mergeConfiguredLaunchers(c.launchersWithinScope(ctx, target.ID, list), c.host.Hello(ctx).Models.Launchers[target.ID])

	_, pick, resolveErr := c.resolveLaunchCandidates(ctx, LaunchResolveReq{
		Draft: assistantwire.LaunchDraftInput{
			Machine:    target.ID,
			Preset:     resolvedTier,
			Model:      model,
			Capability: "readonly",
		},
		DraftFn:            launchadapt.DraftFromAgentStart,
		EntryPoint:         "agent_start",
		DescribePreset:     true,
		TaskDispatch:       rolesEnabled,
		Space:              strings.TrimSpace(callerSpace),
		DirectionID:        strings.TrimSpace(directionID),
		Target:             &target,
		FailClosedReadonly: true,
		Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	})
	if resolveErr == nil {
		return resolvedTier, nil
	}

	excludeTier := resolvedTier
	if excludeTier == "" && pick != nil {
		excludeTier = pick.Name
	}
	machineLabel := textfmt.FirstNonEmpty(target.Name, target.ID)
	var re *rpc.Error
	if IsReadonlyRefusal(resolveErr) && errors.As(resolveErr, &re) {
		var payload struct {
			Launcher  string `json:"launcher"`
			Launchers string `json:"launchers"`
		}
		if len(re.Data) > 0 {
			_ = json.Unmarshal(re.Data, &payload)
		}
		badLauncher := strings.TrimSpace(payload.Launcher)
		altLaunchers := strings.TrimSpace(payload.Launchers)
		if altLaunchers == "—" {
			altLaunchers = ""
		}
		compatTiers := c.compatibleReadonlyTiers(ctx, target, rolesEnabled, excludeTier, list, hostRuntime, liveKnown)
		return "", formatInboxReadonlyRefusal(machineLabel, resolvedTier, model, badLauncher, altLaunchers, readonly, compatTiers)
	}

	var lre *assistantwire.LaunchRefusalError
	if model != "" && errors.As(resolveErr, &lre) &&
		(lre.Code == assistantwire.LaunchFailModelNotFound || lre.Code == assistantwire.LaunchFailModelAmbiguous) {
		compatTiers := c.compatibleReadonlyTiers(ctx, target, rolesEnabled, excludeTier, list, hostRuntime, liveKnown)
		return "", formatInboxReadonlyModelRefusal(machineLabel, resolvedTier, model, lre, readonly, compatTiers)
	}

	return resolvedTier, nil
}

func runtimeEnforcesReadonly(rt string) bool {
	rt = strings.TrimSpace(rt)
	return rt != "" && rt != "agy" && (rt == "cursor" || (!proto.IsWorkAgentType(rt) && !proto.IsNoModeAgentType(rt)))
}

// inboxHostSnapshot is the read-only inventory of one start host (the machine's own terminal list or one runtime
// engine's list), already normalized the way the preflight answer is. A tier whose start host differs from the
// machine default must be judged against its own snapshot; mixing hosts would let a terminal list justify an engine
// tier or vice versa.
type inboxHostSnapshot struct {
	byName       map[string]proto.Launcher
	enforcedByRT map[string]bool
	unsupported  map[string]bool
	hostRuntime  bool
	liveKnown    bool
}

// buildInboxHostSnapshot derives the family facts for one host from its live list. An engine host runs its own
// launchers; entries it appended from other runtimes still start on those runtimes, so they get the same-family block
// as a terminal host's entries. Only the engine-owned entries (source equal to the engine host) establish no local
// family block; their explicit ReadonlyUnsupported claim is what counts.
func buildInboxHostSnapshot(liveList []proto.Launcher, hostRuntime, liveKnown bool, engineHost string) inboxHostSnapshot {
	snap := inboxHostSnapshot{
		byName:      make(map[string]proto.Launcher, len(liveList)),
		hostRuntime: hostRuntime,
		liveKnown:   liveKnown,
	}
	for _, l := range liveList {
		snap.byName[l.Name] = l
	}
	if !liveKnown {
		return snap
	}
	engineOwned := func(l proto.Launcher) bool {
		return hostRuntime && engineHost != "" && compat.Source(l.Source) == engineHost
	}
	snap.enforcedByRT = map[string]bool{}
	for _, l := range liveList {
		if engineOwned(l) || !launcherEnforcesReadonly(l) {
			continue
		}
		snap.enforcedByRT[snapshotRuntime(l)] = true
	}
	snap.unsupported = map[string]bool{}
	for _, l := range liveList {
		if isExternalAdapterLauncher(l) {
			continue
		}
		if engineOwned(l) {
			if l.ReadonlyUnsupported {
				snap.unsupported[l.Name] = true
			}
			continue
		}
		rt := snapshotRuntime(l)
		if l.ReadonlyUnsupported || (snap.enforcedByRT[rt] && !launcherEnforcesReadonly(l)) {
			snap.unsupported[l.Name] = true
		}
	}
	return snap
}

// inboxHostSnapshotFor reads and validates the inventory of engineHost ("" the machine's own terminal list). The
// answer is confirmed only when the list is known and its host-runtime flag agrees with the requested host; otherwise
// ok is false and the caller omits the tier instead of recommending on an unverified inventory.
func (c *Component) inboxHostSnapshotFor(ctx context.Context, target assistantwire.Device, engineHost string) (inboxHostSnapshot, bool) {
	lctx, cancel := context.WithTimeout(WithLauncherStartRead(ctx), c.host.AgentStartListTimeout())
	defer cancel()
	res, listErr := c.machineLauncherListing(lctx, target.ID, engineHost)
	if listErr != nil {
		return inboxHostSnapshot{}, false
	}
	tList, tHostRuntime := c.MachineLaunchersFrom(lctx, target.ID, res, true, target)
	tLiveKnown := res.Launchers != nil && (tHostRuntime || slices.ContainsFunc(tList, func(l proto.Launcher) bool {
		src := compat.Source(l.Source)
		return src != "persona" && src != "builtin"
	}))
	if !tLiveKnown {
		return inboxHostSnapshot{}, false
	}
	if engineHost != "" && !tHostRuntime {
		return inboxHostSnapshot{}, false
	}
	if engineHost == "" && tHostRuntime {
		return inboxHostSnapshot{}, false
	}
	tList = c.launchersWithinScope(ctx, target.ID, tList)
	if engineHost == "" {
		for _, ov := range c.host.Hello(ctx).Models.Launchers[target.ID] {
			if ov.Name != "" && !proto.IsExternalLauncher(ov.Name) && ov.Source != proto.ExternalLauncherSource &&
				!slices.ContainsFunc(tList, func(l proto.Launcher) bool { return l.Name == ov.Name }) {
				tList = append(tList, ov.Launcher)
			}
		}
	}
	return buildInboxHostSnapshot(tList, tHostRuntime, tLiveKnown, engineHost), true
}

func (c *Component) compatibleReadonlyTiers(ctx context.Context, target assistantwire.Device, rolesEnabled bool, excludeTier string, liveList []proto.Launcher, hostRuntime, liveKnown bool) []string {
	profile, err := c.ActiveTiers(ctx)
	if err != nil || profile == nil || len(profile.Tiers) == 0 {
		return nil
	}
	decl := c.ExecDeclOf(ctx, true, "", []assistantwire.Device{target})
	defaultEngineHost := AgentStartHost(target, "")
	snapshots := map[string]inboxHostSnapshot{
		defaultEngineHost: buildInboxHostSnapshot(liveList, hostRuntime, liveKnown, defaultEngineHost),
	}
	apiOnly := map[string]bool{}
	for _, sl := range c.StoredLaunchers(ctx) {
		if sl.Kind == "api" && !MessagesAPI(sl.API) {
			apiOnly[sl.Name] = true
		}
	}
	var out []string
	for _, name := range slices.Sorted(maps.Keys(profile.Tiers)) {
		if name == excludeTier || (rolesEnabled && name == SuperviseRole) {
			continue
		}
		tier := profile.Tiers[name]
		tierEngineHost := AgentStartHost(target, tier.StartHost())
		if companionHost(tier.StartHost()) || (tier.Readonly && !readonlyPermissionMode(tier.PermissionMode)) {
			continue
		}
		snap, ok := snapshots[tierEngineHost]
		if !ok {
			snap, ok = c.inboxHostSnapshotFor(ctx, target, tierEngineHost)
			if !ok {
				continue
			}
			snapshots[tierEngineHost] = snap
		}
		for _, cand := range c.ReprojectCandidates(ctx, tier.List()) {
			launcher := strings.TrimSpace(cand.Launcher)
			if launcher == "" || proto.IsExternalLauncher(launcher) || apiOnly[launcher] ||
				c.desktopAppProvider(ctx, LauncherProvider(launcher)) || c.LauncherScopeErr(ctx, target.ID, launcher) != nil {
				continue
			}
			l, inLive := snap.byName[launcher]
			alias, hasAlias := decl.Alias(launcher)
			var rt, ch string
			if snap.liveKnown {
				if !inLive {
					continue
				}
				if isExternalAdapterLauncher(l) {
					continue
				}
				rt = snapshotRuntime(l)
				ch, _ = snapshotChannel(l, rt)
				if l.Source == "persona" && hasAlias {
					ch = alias.Spec.Channel
				}
			} else if hasAlias {
				rt, ch = alias.Spec.Runtime, alias.Spec.Channel
			} else {
				rt = c.launcherKindOn(ctx, target.ID, launcher)
			}
			engineOwned := snap.liveKnown && inLive && snap.hostRuntime && tierEngineHost != "" &&
				compat.Source(l.Source) == tierEngineHost
			if snap.liveKnown {
				if engineOwned {
					if l.ReadonlyUnsupported {
						continue
					}
				} else if l.ReadonlyUnsupported || snap.unsupported[launcher] {
					continue
				}
			} else if slices.Contains(decl.readonlyUnsupported[target.ID], launcher) {
				continue
			}
			if snap.liveKnown && inLive {
				if engineOwned {
					// The engine runs its own entries under its own contract; a non-empty runtime is enough.
					if strings.TrimSpace(rt) == "" {
						continue
					}
				} else {
					// Terminal entries start on the machine; an entry appended to an engine listing from another
					// runtime starts on that runtime instead, so it must qualify in its own right.
					hostOK := (tierEngineHost == "" || (snap.hostRuntime && !engineOwned)) &&
						(rt != "agy" || !proto.IsEngineHost(tier.StartHost()))
					if !runtimeEnforcesReadonly(rt) && !(hostOK && launcherEnforcesReadonly(l)) {
						continue
					}
				}
			} else if !snap.hostRuntime && !runtimeEnforcesReadonly(rt) {
				continue
			} else if snap.hostRuntime && strings.TrimSpace(rt) == "" {
				continue
			}
			if ch != "" {
				if decl.channelNotLoggedIn[target.ID][ch] ||
					slices.Contains(decl.unhealthyPairs[target.ID], [2]string{rt, ch}) {
					continue
				}
			}
			out = append(out, fmt.Sprintf("%s (%s)", name, launcher))
			break
		}
	}
	return out
}

func formatInboxReadonlyRefusal(machine, tier, model, badLauncher, altLaunchers string, explicitReadonly bool, compatTiers []string) error {
	var subject string
	switch {
	case tier != "" && badLauncher != "":
		subject = fmt.Sprintf("tier %q resolves to launcher %q, which cannot enforce read-only mode", tier, badLauncher)
	case tier != "":
		subject = fmt.Sprintf("tier %q cannot enforce read-only mode", tier)
	case model != "" && badLauncher != "":
		subject = fmt.Sprintf("the default Agent launcher %q for model %q cannot enforce read-only mode", badLauncher, model)
	case badLauncher != "":
		subject = fmt.Sprintf("the default Agent launcher %q cannot enforce read-only mode", badLauncher)
	default:
		subject = "the default Agent launcher cannot enforce read-only mode"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "cannot start a read-only Agent on %s: %s.", machine, subject)
	if len(compatTiers) > 0 {
		fmt.Fprintf(&b, " Compatible read-only tiers on %s: %s.", machine, strings.Join(compatTiers, ", "))
	}
	if altLaunchers != "" {
		fmt.Fprintf(&b, " Compatible read-only launchers on %s: %s.", machine, altLaunchers)
	}
	switch {
	case !explicitReadonly && len(compatTiers) > 0:
		b.WriteString(` Retry inbox_suggest with a compatible read-only tier or a writable tier, choose another machine, or use kind "handoff".`)
	case !explicitReadonly:
		b.WriteString(` Retry inbox_suggest with a writable tier, omit tier, choose another machine with a read-only launcher, or use kind "handoff".`)
	case len(compatTiers) > 0 && tier != "" && altLaunchers != "":
		b.WriteString(` Retry inbox_suggest with a compatible tier (or omit tier if the default routes to a read-only launcher), omit readonly to start a writable Agent, choose another machine, or use kind "handoff".`)
	case len(compatTiers) > 0:
		b.WriteString(` Retry inbox_suggest with a compatible tier, omit readonly to start a writable Agent, choose another machine, or use kind "handoff".`)
	case tier != "" && altLaunchers != "":
		b.WriteString(` Retry inbox_suggest without tier so the default can route to a read-only launcher, omit readonly to start a writable Agent, choose another machine, or use kind "handoff".`)
	default:
		b.WriteString(` Omit readonly to start a writable Agent, choose another machine with a read-only launcher, or use kind "handoff".`)
	}
	return errors.New(b.String())
}

func formatInboxReadonlyModelRefusal(machine, tier, model string, lre *assistantwire.LaunchRefusalError, explicitReadonly bool, compatTiers []string) error {
	reason := "is not available on the read-only launcher"
	if lre.Code == assistantwire.LaunchFailModelAmbiguous {
		reason = "is ambiguous on the read-only launcher"
	}
	var b strings.Builder
	if tier != "" {
		fmt.Fprintf(&b, "cannot start a read-only Agent on %s with tier %q: model %q %s.", machine, tier, model, reason)
	} else {
		fmt.Fprintf(&b, "cannot start a read-only Agent on %s: model %q %s.", machine, model, reason)
	}
	if len(lre.Available) > 0 {
		shown := lre.Available
		if len(shown) > 6 {
			shown = shown[:6]
		}
		fmt.Fprintf(&b, " Available models: %s.", strings.Join(shown, ", "))
	}
	if len(compatTiers) > 0 {
		fmt.Fprintf(&b, " Compatible read-only tiers on %s: %s.", machine, strings.Join(compatTiers, ", "))
	}
	if explicitReadonly {
		b.WriteString(` Retry inbox_suggest with a supported model or compatible tier, omit model or readonly, choose another machine, or use kind "handoff".`)
	} else {
		b.WriteString(` Retry inbox_suggest with a supported model or another tier, omit model, choose another machine, or use kind "handoff".`)
	}
	return errors.New(b.String())
}
