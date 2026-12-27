package models

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// readonlyElsewhereMost is how long the search for a stand-in goes on to another launcher. It is not a hard limit: the
// launcher being tried is seen through on its own limits (about 26 seconds at worst), because the reads it shares with
// others take a cancelled request for "nothing there" and keep that. In rare cases the search therefore still outlasts the
// claim behind the owner's retry (rolepipeline's recoveryClaimLease), as a role with several refused Agents does: the next
// sweep claims the retry again, and only one of the two can start an Agent.
const readonlyElsewhereMost = 8 * time.Second

// readonlyElsewhere answers a refusal of a role that has no Agent enforcing read-only on its computer: the role on the
// first stand-in there that does, is within quota and can start, with what it stands in for. When the computer's launchers
// were read and every one of them was tried with a definitive answer, the refusal is a NoReadonlyAgentError. It stands as
// it is when somebody chose the Agent, and is a ReadonlySearchCutError when that is not sure, a read failed while a
// launcher was tried or the time is up with launchers left. The draft stays read-only throughout.
func (c *Component) readonlyElsewhere(ctx context.Context, req LaunchResolveReq, refusal error) (assistantwire.ResolvedLaunchWire, *TierPick, error) {
	refuse := func() (assistantwire.ResolvedLaunchWire, *TierPick, error) {
		return assistantwire.ResolvedLaunchWire{}, nil, refusal
	}
	cutShort := func(causes ...error) (assistantwire.ResolvedLaunchWire, *TierPick, error) {
		all := append([]error{refusal}, causes...)
		return assistantwire.ResolvedLaunchWire{}, nil, &assistantwire.ReadonlySearchCutError{Refusal: errors.Join(all...)}
	}
	if req.Draft.Machine == "" || req.Draft.Channel != "" {
		return refuse()
	}
	profile, err := c.ActiveTiers(ctx)
	if err != nil || profile == nil {
		return cutShort()
	}
	name, ok := profile.LookupTier(req.Draft.Preset)
	if !ok {
		return refuse()
	}
	role, swapped := profile.Tiers[name].List(), hasLaunchSelection(req.Draft.Launcher, req.Draft.Runtime, "") || req.Draft.Model != ""
	if swapped && !c.namesTheRole(ctx, req.Draft, name, role[0]) {
		if c.namesRoleWithCarriedModel(ctx, req.Draft, name, role[0]) {
			// The web swap sends the launcher, runtime and model of one role projection. The model here is the default
			// the page showed; if that default has since changed it is not a model somebody picked. The model is dropped
			// below with the rest of the role's selection and the search for another Agent goes on.
		} else if req.Draft.Launcher == role[0].Launcher {
			return cutShort() // it may be the role as the page showed it: the model it fills in is not known at every moment
		} else {
			return refuse()
		}
	}
	refused := c.refusedReadonly(ctx, req.Draft.Machine, refusal, role)
	// The role's model and effort belong to the Agent that was refused.
	req.Draft.Launcher, req.Draft.Runtime, req.Draft.Model, req.Draft.Effort, req.Draft.Speed = "", "", "", "", ""
	req.Draft.ReadonlyWork, req.FailClosedReadonly, req.Caller.Ceiling = true, true, "readonly"
	if swapped {
		if wire, pick, err := c.resolveReadonly(ctx, req); err == nil {
			return wire, pick, nil // another candidate of the role itself
		}
	}
	launchers, known := c.readonlyStandIns(ctx, req.Draft.Machine)
	if !known {
		return cutShort()
	}
	// The budget is for trying stand-ins, not for reading the list or the role's own Agents after a swap: one slow query
	// before the search must not leave the first stand-in untried. Each launch still ends on its own limits.
	searchBegan := time.Now()
	var readProblem error
	for _, launcher := range launchers {
		if time.Since(searchBegan) >= readonlyElsewhereMost {
			return cutShort()
		}
		req.Draft.Launcher = launcher
		wire, pick, err := c.resolveReadonly(ctx, req)
		if err != nil {
			if cause := c.transientLauncherRead(ctx, req.Draft.Machine, err); cause != nil {
				readProblem = cause
			}
			continue
		}
		of, by := KindName(c.LauncherAgent(WithUnhidden(ctx, refused), req.Draft.Machine, refused)), KindName(wire.Runtime)
		if of == "" || of == by { // the same Agent with other options
			of, by = refused, launcher
		}
		wire.ReadonlyFallback = &assistantwire.ReadonlyFallbackWire{Preferred: of, Actual: by, Reason: assistantwire.ReadonlyFallbackOutsideRole}
		return wire, pick, nil
	}
	if ctx.Err() != nil { // the caller left: they were not all asked
		return cutShort()
	}
	if readProblem != nil { // the computer stopped answering while launchers were tried: not an answer that none can
		return cutShort(readProblem)
	}
	return assistantwire.ResolvedLaunchWire{}, nil, &assistantwire.NoReadonlyAgentError{Refusal: refusal}
}

// namesRoleWithCarriedModel reports that a draft names the role's first candidate by launcher and runtime, while the
// model it carries is the role default the web page showed at swap time. A model is treated as explicitly chosen only when
// the launcher and runtime do not identify the role candidate; a missing or changed runtime leaves the pick uncertain.
func (c *Component) namesRoleWithCarriedModel(ctx context.Context, d assistantwire.LaunchDraftInput, name string, first TierCandidate) bool {
	if strings.TrimSpace(d.Launcher) == "" || strings.TrimSpace(d.Model) == "" {
		return false
	}
	runtime := strings.TrimSpace(d.Runtime)
	if runtime == "" {
		return false
	}
	matches := func(own TierCandidate) bool {
		return own.Launcher == d.Launcher && own.Runtime != "" && own.Runtime == runtime
	}
	if matches(first) {
		return true
	}
	shown, err := c.RoleSnapshot(ctx)
	if err != nil || shown == nil {
		return false
	}
	return matches(shown.Tiers[name].First())
}

// transientLauncherRead returns the error when trying a launcher failed because the computer or its launcher catalog
// could not be read, and nil when the launcher gave a definitive answer. The resolver can swallow a failed catalog read
// and answer from its last inventory, so the catalog is read once more here: a read that fails after the attempt leaves
// the search uncertain rather than proving that no Agent there can run read-only.
func (c *Component) transientLauncherRead(ctx context.Context, machine string, err error) error {
	if IsLauncherQueryReconnecting(err) {
		return err
	}
	if _, readErr := c.MachineLaunchers(ctx, machine); readErr != nil {
		return readErr
	}
	return nil
}

// namesTheRole reports that a draft names the first candidate of its role and nothing else: the web's swap to a role
// sends that one, as the role is stored or as it is shown (RoleSnapshot fills in the runtime and the model).
func (c *Component) namesTheRole(ctx context.Context, d assistantwire.LaunchDraftInput, name string, first TierCandidate) bool {
	is := func(own TierCandidate) bool {
		return d.Launcher == own.Launcher && (d.Runtime == "" || d.Runtime == own.Runtime) && (d.Model == "" || d.Model == own.Model)
	}
	if is(first) {
		return true
	}
	shown, err := c.RoleSnapshot(ctx)
	return err == nil && shown != nil && is(shown.Tiers[name].First())
}

// refusedReadonly is the launcher a refusal is about, or the role's first candidate that enforces nothing when the
// refusal does not say. Another one of the role may have been left out for its health or its quota.
func (c *Component) refusedReadonly(ctx context.Context, machine string, refusal error, role []TierCandidate) string {
	var re *rpc.Error
	var about struct {
		Launcher string `json:"launcher"`
	}
	if errors.As(refusal, &re) && json.Unmarshal(re.Data, &about) == nil && about.Launcher != "" {
		return about.Launcher
	}
	for _, own := range role {
		if agent := c.LauncherAgent(WithUnhidden(ctx, own.Launcher), machine, own.Launcher); agent != "" && !runtimeEnforcesReadonly(agent) {
			return own.Launcher
		}
	}
	return role[0].Launcher
}

func (c *Component) resolveReadonly(ctx context.Context, req LaunchResolveReq) (assistantwire.ResolvedLaunchWire, *TierPick, error) {
	wire, pick, err := c.resolveLaunchCandidates(ctx, req)
	if err != nil {
		return wire, pick, err
	}
	if wire.Capability != "readonly" {
		return wire, pick, errors.New("the launch is not read-only")
	}
	if pick = c.CheckResolvedTaskQuota(ctx, wire, pick); pick != nil && pick.QuotaBlocked {
		return wire, pick, errors.New(pick.QuotaNote)
	}
	return wire, pick, nil
}

// readonlyStandIns are the launchers a computer may use for somebody else's read-only work, in the order launchers
// replace each other: never a hidden one, a desktop app or an external adapter. The resolver judges each of them. known is
// false when the computer's list, or what the owner hid, could not be read.
func (c *Component) readonlyStandIns(ctx context.Context, machine string) (names []string, known bool) {
	list, known := c.LaunchersHere(ctx, machine)
	if !known {
		return nil, false
	}
	list = slices.Clone(list)
	if d, ok := c.host.Device(ctx, machine); ok && d.ClaudeVersion != "" {
		list = append(list, proto.Launcher{Name: "claude", Agent: "claude"})
	}
	hidden, err := c.readHiddenLaunchers(ctx)
	if err != nil {
		return nil, false
	}
	list = slices.DeleteFunc(list, func(l proto.Launcher) bool {
		return !StartableLauncher(l) || l.RemoteAgent || l.IsAgyProfile() || l.ReadonlyUnsupported || slices.Contains(hidden, l.Name)
	})
	SortReplacementOrder(list, func(l proto.Launcher) (string, string) { return l.Name, l.Agent })
	for _, l := range list {
		if !slices.Contains(names, l.Name) {
			names = append(names, l.Name)
		}
	}
	return names, true
}
