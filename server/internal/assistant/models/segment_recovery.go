package models

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models/fallback"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// segmentTurn is a send of switched conversation sid on machine that names no launcher: its active segment runs cur on
// engine, on computer exec. checkEngine says which engine another launcher runs there.
type segmentTurn struct {
	machine, sid, exec string
	purpose, engine    string
	cur                ModelPick
	checkEngine        func(string) (string, error)

	message             map[string]any // the call's params, never changed here
	askedModel          string         // the model the message names
	model, effort, mode string         // the segment's
	byDefault           bool           // the conversation is one that follows purpose's default, whatever its segment or a pin says
	follows             bool           // and it follows it now: no model of the segment's own, no pin
}

// sameEngine reports whether launcher name runs t's engine. A computer that can't be asked counts as no.
func (t segmentTurn) sameEngine(name string) bool {
	e, err := t.checkEngine(name)
	return err == nil && e == t.engine
}

// params are t's message for another launcher: on the segment's model and effort where the message names none, an effort
// with its own model only, or on neither (own false).
func (t segmentTurn) params(own bool) map[string]any {
	next := maps.Clone(t.message)
	delete(next, "launcher")
	delete(next, "model")
	if own {
		next["model"] = cmp.Or(t.askedModel, t.model)
		if e, _ := next["effort"].(string); strings.TrimSpace(e) == "" && t.effort != "" && (t.askedModel == "" || t.askedModel == t.model) {
			next["effort"] = t.effort
		}
	}
	if m, _ := next["permission_mode"].(string); m == "" && t.mode != "" {
		next["permission_mode"] = t.mode
	}
	return next
}

// segmentInstead is what t's message is sent with when the segment's launcher can't take it, nil when it goes there. The
// segment keeps its launcher, so a later message goes back to it. A launcher that can't be used is one of two things:
//
//   - The default the conversation follows: the message goes where one that never switched goes, to the default's backup,
//     role fallback or another member of it (defaultInstead).
//   - Any other launcher the computer doesn't list: recoverSegmentLauncher.
//
// While the managed launchers can't be read nothing says that one of them is gone, nor which private profile the
// conversation is in.
func (c *Component) segmentInstead(ctx context.Context, t segmentTurn) (map[string]any, error) {
	if t.cur.Launcher == "" || proto.IsExternalLauncher(t.cur.Launcher) || t.checkEngine == nil {
		return nil, nil
	}
	if _, known := c.StoredLaunchersKnown(ctx); !known {
		return nil, nil
	}
	if t.follows {
		_, pinned := c.DirectionModelPin(ctx, t.sid)
		t.follows = !pinned // a pinned direction lead follows no default
	}
	if t.follows && t.askedModel == "" && c.runsDefault(ctx, t) {
		if next, err := c.defaultInstead(ctx, t, c.DefaultOf(t.purpose)); next != nil || err != nil {
			return next, err
		}
	}
	return c.recoverSegmentLauncher(ctx, t)
}

// segmentRuns reports whether launcher name can go on with t's segment: another launcher of the same engine, no runtime
// adapter's (another process's transcript), and in the same private profile. leaves says only the profile is against it.
func (c *Component) segmentRuns(ctx context.Context, t segmentTurn, name string) (ok, leaves bool) {
	if name == "" || name == t.cur.Launcher || proto.IsExternalLauncher(name) || t.checkEngine == nil || c.LauncherRuntimeSource(WithUnhidden(ctx, name), t.exec, name) != "" {
		return false, false
	}
	if !t.sameEngine(name) {
		return false, false
	}
	leaves = c.autoLeavesProfile(ctx, t.cur, ModelPick{Launcher: name}, t.byDefault)
	return !leaves, leaves
}

// segmentLauncherRemoved reports whether the launcher of t's segment was just removed or disabled (RemovedLauncherPrune)
// and the conversation has to move: no managed launcher of the name is left, and the owner configured no substitutes for
// it. Those are for the next send to take, in their order (recoverSegmentLauncher).
func (c *Component) segmentLauncherRemoved(ctx context.Context, t segmentTurn) bool {
	name := t.cur.Launcher
	if !RemovedLauncherPrune(ctx) || name == "" || name == "claude" || proto.IsExternalLauncher(name) {
		return false
	}
	if _, managed := c.ManagedOn(ctx, t.exec, name); managed {
		return false // still configured: out of scope and own service stay explicit refusals
	}
	_, substitutes := c.LauncherRecovery(ctx, t.exec, name)
	return len(substitutes) == 0
}

// resetTakes reports whether clearing the pick of t's conversation may write launcher name. One that follows the default
// goes to a runtime adapter's launcher of its engine too, as the setting says.
func (c *Component) resetTakes(ctx context.Context, t segmentTurn, name string) bool {
	if name == "" || name == t.cur.Launcher || proto.IsExternalLauncher(name) || t.checkEngine == nil || c.ModelPickRefusal(ctx, t.exec, name, c.host.Lang(ctx), false) != nil {
		return false
	}
	if !t.byDefault {
		ok, _ := c.segmentRuns(ctx, t, name)
		return ok
	}
	return t.sameEngine(name) && !c.LeavesPrivateProfile(ctx, t.cur, ModelPick{Launcher: name}) // else a transcript name can't resume
}

// settingDefault is the launcher purpose is set to on machine: a composite's (kind "fallback") as the member it runs now,
// an execution pool's as its candidate.
func (c *Component) settingDefault(ctx context.Context, purpose, machine string) (string, error) {
	b, err := c.ResolveModel(ctx, purpose)
	if err != nil {
		return "", err
	}
	if member, composite, err := c.resolveFallbackLauncherBinding(ctx, purpose, machine, b); err != nil {
		return "", err
	} else if composite {
		b = member
	} else if p, err := c.ModelPurposeDef(ctx, purpose); err == nil {
		p.MachineID = cmp.Or(machine, p.MachineID)
		if candidate, ok := c.purposePoolBinding(ctx, p); ok {
			b = candidate
		}
	}
	name, _ := strings.CutPrefix(b.Provider, "launcher.")
	return name, nil
}

// runsDefault reports whether t's segment runs what its purpose is set to: that launcher, or a member of that composite
// that can't run now. While the member runs, it may be the owner's pick. An execution pool picks for the purpose itself.
func (c *Component) runsDefault(ctx context.Context, t segmentTurn) bool {
	b, err := c.ResolveModel(ctx, t.purpose)
	if err != nil || c.PurposeLaunchPool(ctx, t.purpose) != "" {
		return false
	}
	name, _ := strings.CutPrefix(b.Provider, "launcher.")
	if name == t.cur.Launcher {
		return true
	}
	if !slices.ContainsFunc(fallback.Expand(managedLaunchersOf(c.StoredLaunchers(ctx)), name, "", ""), func(m proto.FallbackTarget) bool {
		return m.Provider == LauncherProvider(t.cur.Launcher)
	}) {
		return false
	}
	_, bad := c.LauncherUnusable(ctx, t.exec, t.cur.Launcher)
	return bad || c.MainChatFitState(ctx, t.exec, t.cur.Launcher, false).Fit == MainChatGone
}

// defaultInstead is t's message on what def runs on right now, nil when that is what the segment runs on anyway or can't go
// on with the segment. What stands in for the default may be another model of the same launcher.
func (c *Component) defaultInstead(ctx context.Context, t segmentTurn, def *Default) (map[string]any, error) {
	b, err := def.resolve(WithPoolMachine(ctx, t.exec))
	if err != nil {
		return nil, nil
	}
	name, _ := strings.CutPrefix(b.Provider, "launcher.")
	ok, _ := c.segmentRuns(ctx, t, name)
	if !ok && name == t.cur.Launcher {
		set, err := c.ResolveModel(ctx, t.purpose)
		if err != nil {
			return nil, nil
		}
		own := set.Model
		if set.Provider != b.Provider {
			own = "" // a member of the composite the default is set to
		}
		ok = def.sel.fallbackLabel != "" || b.Model != own
	}
	if !ok || c.ModelPickRefusal(ctx, t.exec, name, c.host.Lang(ctx), false) != nil {
		return nil, nil
	}
	next := t.params(false)
	if err := PreservePermissionMode(next, func() error { return def.Apply(WithPoolMachine(ctx, t.exec), next) }); err != nil {
		return nil, err
	}
	c.host.Logf("[%s] switched conversation's launcher %s can't run it, using %s of its default (model %q)", t.exec, t.cur.Launcher, name, b.Model)
	return next, nil
}

// recoverSegmentLauncher is finishConversationModel for t: when the computer doesn't list the segment's launcher, it looks
// again for the recovery time, then takes the first of the substitutes the owner configured that can go on with the
// segment, or else the default the conversation follows. With none, nothing is sent and the error says why. One that is
// there but can't run the assistant, or a managed one that can't run on the computer, gives way to a substitute at once;
// without one the send itself refuses it in its own words. Neither, when the launcher runs, or nothing proves that it does
// not (the computer's list can't be read), or the conversation is on its way to another launcher. Only the first message
// waits, when the conversation then runs on another launcher. A deleted launcher (launcherRemoved) is not waited for, and
// the default may take its place: before any substitute in a conversation that follows it, without substitutes in others.
func (c *Component) recoverSegmentLauncher(ctx context.Context, t segmentTurn) (map[string]any, error) {
	name, machine := t.cur.Launcher, t.exec
	wait, substitutes := c.LauncherRecovery(ctx, machine, name)
	if _, managed := c.ManagedOn(ctx, machine, name); managed && len(substitutes) == 0 {
		return nil, nil
	}
	r, removed := c.fitOrRemoved(ctx, machine, name)
	if r.Fit == MainChatFits || LocalNodeRefused(r.refusal) {
		return nil, nil // it runs, or the user updates that computer
	}
	if switching, _ := c.conversationMoving(t.machine, t.sid); switching {
		return nil, nil
	}
	missing := r.Fit == MainChatGone && r.Transient
	if missing && !removed && ctx.Value(recoveryWaitedKey{}) == true {
		r = c.MainChatFitState(ctx, machine, name, true)
	} else if missing && !removed && wait > 0 && !c.ranInstead(ctx, t, substitutes) {
		c.host.Logf("[%s] switched conversation's launcher %s is missing; refreshing discovery for up to %s", machine, name, wait)
		r = c.WaitMainChatLauncher(ctx, machine, name, wait)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if switching, segment := c.conversationMoving(t.machine, t.sid); switching {
			return nil, nil
		} else if segment != "" && segment != name {
			return nil, c.host.LogicalRefusal(ctx, "segment_clear_epoch_changed")
		}
	}
	if r.Fit == MainChatFits || r.DiscoveryErr != nil || LocalNodeRefused(r.refusal) {
		return nil, nil // it is back, or the list can't be read
	}
	missing = missing && r.Fit == MainChatGone && r.Transient // else it is back, but can't run it: a substitute takes over
	d, _ := c.host.Device(ctx, machine)
	args := i18n.Args{"launcher": name, "machine": textfmt.FirstNonEmpty(d.Name, machine)}
	t.byDefault = t.byDefault || removed && c.ownedByTask(ctx, t.machine, t.sid)
	var held string // the default, when only the private profile keeps the conversation from it
	if removed && (t.byDefault || len(substitutes) == 0) {
		next, left, err := c.removedInstead(ctx, t, args)
		if next != nil || err != nil {
			return next, err
		}
		held = left
	}
	launchers := r.Launchers
	if (!missing || removed) && launchers == nil && len(substitutes) > 0 {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		launchers, _ = c.AssistantLaunchers(cctx, machine)
		cancel()
	}
	to, left := c.segmentSubstitute(ctx, t, launchers, substitutes)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if to != "" {
		return c.substituteInstead(ctx, t, args, to, true)
	}
	if !missing {
		return nil, nil
	}
	if t.follows && !removed {
		if next, err := c.followedInstead(ctx, t, args); next != nil || err != nil {
			return next, err
		}
	}
	if left = cmp.Or(held, left); left != "" {
		args["to"] = left
		return nil, i18n.Err("assistant-start.launcher_substitute_leaves_profile", args)
	}
	return nil, noSubstitute(args, !t.follows && !(removed && t.byDefault))
}

// substituteInstead is t's message on launcher to in place of args' launcher, which can't run it: with the message's or
// the segment's model where to has it, else to's own default (picked) or what the purpose is set to on it, and the note
// that says so.
func (c *Component) substituteInstead(ctx context.Context, t segmentTurn, args i18n.Args, to string, picked bool) (map[string]any, error) {
	next := t.params(true)
	gone, _ := args["launcher"].(string)
	if err := PreservePermissionMode(next, func() error {
		_, err := c.runInstead(ctx, t.exec, t.purpose, gone, to, picked, next)
		return err
	}); err != nil {
		return nil, err
	}
	return next, nil
}

// followedInstead is t's message on the default its conversation follows, nil when that can't go on with the segment: on
// the default's model, or on the one the message names. args are the note's.
func (c *Component) followedInstead(ctx context.Context, t segmentTurn, args i18n.Args) (map[string]any, error) {
	def := c.DefaultOf(t.purpose)
	next, err := c.defaultInstead(ctx, t, def)
	if next == nil || err != nil {
		return nil, err
	}
	to, _ := next["launcher"].(string)
	if t.askedModel != "" {
		def.ReleaseProbe()
		return c.substituteInstead(ctx, t, args, to, true)
	}
	args["to"] = to
	LeaveLauncherNote(ctx, i18n.T(c.host.Lang(ctx), "assistant-start.launcher_swapped", args))
	return next, nil
}

type recoveryWaitedKey struct{}

// QueuedSegmentSend finishes p, a queued message, for the active segment of switched conversation sid that takes it. What
// was resolved when it was queued no longer counts: only its content travels, and it runs on the segment's launcher and
// settings, or, while that launcher can't take it, on what a message sent now would run on (segmentInstead), but without
// its wait: the message waited when it was sent, or for the switch. own reports a segment with a model or an external
// launcher of its own, whose execution the caller puts on p. A choice that no longer checks goes to the segment's launcher
// all the same, which the computer judges, rather than holding the queue.
func (c *Component) QueuedSegmentSend(ctx context.Context, purpose, machine, sid, execMachine string, cur ModelPick, engine, mode string, follows bool, p map[string]any, checkEngine func(string) (string, error)) (own bool) {
	for _, key := range []string{"launcher", "model", "effort", "permission_mode", "config_dir", "model_fingerprint", "proc_fingerprint", "runtime", "external", "exec"} {
		delete(p, key)
	}
	_, done, err := c.ApplyLogicalSegmentDefault(context.WithValue(ctx, recoveryWaitedKey{}, true), purpose, machine, sid, execMachine,
		cur.Launcher, engine, cur.Runtime, cur.Channel, cur.Model, cur.Effort, mode, "", "", false, follows, p, checkEngine)
	if err != nil {
		c.host.Logf("[%s] %s: queued input's segment model: %v", machine, textfmt.Short(sid), err)
	}
	if !done || err != nil {
		p["launcher"], p["model"], p["effort"], p["permission_mode"] = cur.Launcher, cur.Model, cur.Effort, mode
		if cur.Model != "" || cur.Launcher == "" || proto.IsExternalLauncher(cur.Launcher) {
			return true
		}
		delete(p, "model")
		if err := PreservePermissionMode(p, func() error { return c.ApplyModel(ctx, purpose, p) }); err != nil {
			c.host.Logf("[%s] %s: queued input's segment model: %v", machine, textfmt.Short(sid), err)
		}
	}
	if _, set := p["model"]; !set {
		p["model"] = "" // the launcher's own default, sent as before
	}
	return false
}

// ranInstead reports whether t's conversation last ran on one of substitutes, or on the default it follows, in place of
// the segment's launcher: an earlier message waited for that already.
func (c *Component) ranInstead(ctx context.Context, t segmentTurn, substitutes []string) bool {
	row, known := c.host.Session(ctx, t.machine, t.sid)
	if !known || row.Launcher == "" || row.Launcher == t.cur.Launcher {
		return false
	}
	if slices.Contains(substitutes, row.Launcher) {
		return true
	}
	if !t.follows {
		return false
	}
	b, err := c.DefaultOf(t.purpose).resolve(WithPoolMachine(ctx, t.exec))
	return err == nil && b.Provider == LauncherProvider(row.Launcher)
}

// conversationMoving reports whether a switch of conversation sid on machine is on its way: a message waits for it in the
// queue, and then runs on the switch's launcher whatever it names. launcher is the active segment's, "" for a conversation
// that never switched.
func (c *Component) conversationMoving(machine, sid string) (switching bool, launcher string) {
	rows, _, err := c.host.LogicalIndex()
	if err != nil {
		return false, ""
	}
	for _, lc := range rows {
		if lc.SessionID != sid || lc.Deleted || !c.host.SameMachine(lc.MachineID, machine) {
			continue
		}
		if a, ok := lc.Active(); ok && a.Ordinal > 1 {
			launcher = a.Launcher
		}
		return lc.Switch != nil && lc.Switch.Phase != "active", launcher
	}
	return false, ""
}

// segmentSubstitute is the first of names, in the owner's order, that can go on with t's segment: listed on its computer,
// healthy, and segmentRuns. left names the first passed over for its private profile alone.
func (c *Component) segmentSubstitute(ctx context.Context, t segmentTurn, launchers []assistantwire.ConfiguredLauncher, names []string) (to, left string) {
	for _, n := range names {
		if !slices.ContainsFunc(launchers, func(l assistantwire.ConfiguredLauncher) bool {
			return l.Name == n && l.Source != proto.ExternalLauncherSource
		}) {
			continue
		}
		if _, bad := c.LauncherUnusable(ctx, t.exec, n); bad {
			continue
		}
		ok, leaves := c.segmentRuns(ctx, t, n)
		if ok {
			return n, left
		}
		if leaves {
			left = cmp.Or(left, n)
		}
	}
	return "", left
}
