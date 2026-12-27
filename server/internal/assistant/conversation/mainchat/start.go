package mainchat

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type expectedVersion struct{}

// WithVersion has a start under ctx refused unless the selection still has version: a queued turn's start.
func WithVersion(ctx context.Context, version string) context.Context {
	return context.WithValue(ctx, expectedVersion{}, version)
}

// Start starts a new main conversation with the user's first message: what the old one left goes before it
// (prompts/assistant/main_handoff), once. Started without a message, it waits for the first one sent to it.
func (c *Chat) Start(ctx context.Context, p assistantwire.StartParams) (proto.Session, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.startMainLocked(ctx, p)
}

// Start is Chat.Start while the main conversation is held.
func (h Held) Start(ctx context.Context, p assistantwire.StartParams) (proto.Session, error) {
	return h.chat.startMainLocked(ctx, p)
}

// ReserveMain is the main conversation's id; on a fresh installation it opens one without sending a turn to its model.
// archguard's start paths opt it out by this name.
func (c *Chat) ReserveMain(ctx context.Context) (string, error) {
	if main := c.profiles.Profile(ctx).selection.main; main != "" {
		return main, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if main := c.profiles.Profile(ctx).selection.main; main != "" {
		return main, nil
	}
	if _, err := c.startMainLocked(ctx, assistantwire.StartParams{}); err != nil {
		return "", err
	}
	if main := c.profiles.Profile(ctx).selection.main; main != "" {
		return main, nil
	}
	return "", errors.New("main conversation was not saved")
}

// CommitReconciled makes the conversation a recovered start receipt found the main one, if its reservation still stands.
func (c *Chat) CommitReconciled(ctx context.Context, sess proto.Session, op proto.StartOpID) {
	c.mu.Lock()
	err := c.commit(ctx, sess, op, "", false)
	c.mu.Unlock()
	if err == nil {
		c.profiles.Changed(ctx)
	}
}

func (c *Chat) commit(ctx context.Context, sess proto.Session, op proto.StartOpID, version string, external bool) error {
	return c.profiles.Commit(ctx, func(p Profile) (Selection, error) {
		return p.selection.Committed(assistantwire.SessionRef{MachineID: sess.MachineID, SessionID: sess.SessionID}, op, version, external)
	})
}

func (c *Chat) startMainLocked(ctx context.Context, p assistantwire.StartParams) (proto.Session, error) {
	saved, ok := c.profiles.Saved(ctx)
	if !ok {
		return proto.Session{}, c.profiles.Unread()
	}
	before := saved.selection
	version := before.Version()
	if expected, queued := ctx.Value(expectedVersion{}).(string); queued && expected != version {
		return proto.Session{}, i18n.Err("assistant-start.main_changed")
	}
	left, err := c.readHandoff(ctx)
	if err != nil {
		return proto.Session{}, err // an unreadable carried choice is not permission to fall back
	}
	empty := strings.TrimSpace(p.Text) == "" && len(p.Images) == 0
	if left.From != "" && !empty {
		cfg := c.profiles.Profile(ctx)
		p.Text = left.render(c.core.Location(ctx), p.Text, c.models.LauncherAgent(ctx, cfg.machine, cmp.Or(p.Launcher, cfg.launcher)))
	}
	p.MachineID, p.Purpose, p.Main = "", "", false
	p.Origin, p.OriginRef, p.OpenedBy = conversationhistory.OriginUser, "", "" // the main conversation is the user's, whatever channel opened it
	// A cleared main conversation's pick, unless this start names its own launcher or model.
	carried := left.Pick
	if carried != nil && (p.Launcher != "" || p.Model != "" || strings.TrimSpace(p.Runtime) != "" || strings.TrimSpace(p.Channel) != "") {
		carried = nil
	}
	if carried != nil && p.ServiceTier != "" && p.Launcher == "" && p.Model == "" {
		// An unnamed tier can belong only to the client's displayed default, not to this carried setup it did not show.
		p.ServiceTier = ""
	}
	external := carried != nil && proto.IsExternalLauncher(carried.Launcher)
	if carried != nil {
		if external {
			ctx, p, left, err = c.prepareExternal(ctx, p, left)
			if err != nil {
				return proto.Session{}, models.RefusePick(http.StatusBadRequest, err)
			}
		} else if err := c.models.ModelPickRefusal(ctx, c.profiles.Profile(ctx).machine, carried.Launcher, c.models.RequestCtxLang(ctx), true); err != nil {
			// Ordinary carried picks keep the existing one-refusal behavior. An external choice is retained for retry.
			return proto.Session{}, models.HandleCarriedPickRefusal(err, func() { c.dropCarriedPick(ctx, left) }) // it can't run assistant chats
		}
		p.Launcher, p.Model, p.Effort = carried.Launcher, carried.Model, carried.Effort
	}
	if p.StartOpID != "" {
		if err := c.profiles.Amend(ctx, func(now Profile) (Selection, error) { return now.selection.Reserved(version, p.StartOpID) }); err != nil {
			return proto.Session{}, err
		}
	}
	// Pre-inherit overrides before the first send; Always grants stay post-start. External main picks already reserve p.NewSessionID in prepareExternal; only an empty id is minted (#41213).
	from := left.From
	if from == "" && len(before.former) > 0 {
		from = before.former[0].session
	}
	if from != "" {
		p.NewSessionID = cmp.Or(p.NewSessionID, c.starter.NewSessionID())
		if c.work.GrantsMayFollow(context.WithoutCancel(ctx), from, p.NewSessionID) {
			_ = c.models.InheritCompactWindowOverrides(context.WithoutCancel(ctx), from, p.NewSessionID)
		}
	}
	sess, err := c.starter.StartConversationOn(ctx, p, true)
	if err != nil {
		var refused *models.PickError
		if carried != nil && !external && errors.As(err, &refused) {
			c.dropCarriedPick(ctx, left) // its model can't reach that launcher's agent (pickedModelRefusal)
		}
		return proto.Session{}, err
	}
	if external {
		kept, persisted := c.models.ModelPickOf(ctx, sess.MachineID, sess.SessionID)
		if sess.SessionID != p.NewSessionID || !persisted || kept != *carried ||
			!c.GrantsExternalStart(ctx, sess.MachineID, sess.SessionID, *carried) {
			return proto.Session{}, models.RefusePick(http.StatusBadRequest, i18n.Err("external-adapter.scope_required"))
		}
		sess.ModelPick = carried.ProtoPick() // persisted before the node was called
	} else if carried != nil {
		c.models.KeepStartPick(ctx, &sess, carried.Launcher, carried.Model, carried.Effort, carried.Runtime, carried.Channel, false)
	}
	if err := c.commit(ctx, sess, p.StartOpID, version, external); err != nil {
		if external && !errors.Is(err, settings.ErrProfileConflict) {
			return proto.Session{}, err
		}
		c.core.Logf("assistant: save main: %v", err)
		return sess, nil // no handoff consumption or transfer for a superseded start
	}
	if left.From != "" || left.Pick != nil {
		next := handoff{} // used
		if empty && left.From != "" {
			next, next.For, next.Pick = left, sess.SessionID, nil
		}
		if err := c.saveHandoff(ctx, next); err != nil {
			c.core.Logf("assistant: what the old main conversation left: %v", err)
		}
	}
	c.profiles.Changed(ctx)
	if left.From != "" {
		c.work.TasksFollow(context.WithoutCancel(ctx), left.From, sess.SessionID)
	} else {
		c.work.FormerTasksFollow(context.WithoutCancel(ctx)) // after a clear: the old main is a former one, left.From empty
	}
	if from != "" && from != sess.SessionID {
		c.work.GrantsFollow(context.WithoutCancel(ctx), from, sess.SessionID) // grants follow once (#16158); overrides already inherited early
	}
	return sess, nil
}

type externalStartKey struct{}

type externalStart struct {
	session string
	pick    models.ModelPick
}

// GrantsExternalStart is a one-start authority made only by a start under the lock. The persisted handoff, not a
// client's main flag or session ID, proves the cleared choice.
func (c *Chat) GrantsExternalStart(ctx context.Context, machine, sid string, pick models.ModelPick) bool {
	start, ok := ctx.Value(externalStartKey{}).(externalStart)
	if !ok || start.session != sid || start.pick != pick || pick.MachineID != machine || sid == "" {
		return false
	}
	saved, known := c.profiles.Saved(ctx)
	now := saved.route()
	if !known || now.SessionID != "" && (now.SessionID != sid || now.MachineID != machine) {
		return false
	}
	h, err := c.readHandoff(ctx)
	return err == nil && h.From == "" && h.For == sid && h.Pick != nil && *h.Pick == pick && c.sessions.ExternalScope(ctx, machine, sid)
}

// prepareExternal reserves the cleared choice's new ID before any node call. A failed start keeps this reservation, so
// retries and manager restarts cannot change its source.
func (c *Chat) prepareExternal(ctx context.Context, p assistantwire.StartParams, h handoff) (context.Context, assistantwire.StartParams, handoff, error) {
	if h.Pick == nil || h.Pick.Model == "" {
		return ctx, p, h, i18n.Err("external-adapter.scope_required")
	}
	if h.For == "" {
		h.For = c.starter.NewSessionID()
		if err := c.saveHandoff(ctx, h); err != nil {
			return ctx, p, h, err
		}
	}
	ctx = context.WithValue(ctx, externalStartKey{}, externalStart{session: h.For, pick: *h.Pick})
	if !c.GrantsExternalStart(ctx, h.Pick.MachineID, h.For, *h.Pick) {
		return ctx, p, h, i18n.Err("external-adapter.scope_required")
	}
	conflict := false
	if err := c.models.UpdateModelPick(ctx, h.For, func(current models.ModelPick, had bool) (*models.ModelPick, bool) {
		if had && current != *h.Pick {
			conflict = true
			return nil, false // the user changed this reserved conversation while its start was being retried
		}
		return h.Pick, true
	}); err != nil {
		return ctx, p, h, err
	}
	if conflict {
		return ctx, p, h, i18n.Err("external-adapter.scope_required")
	}
	ctx, err := c.models.ExternalPickContext(ctx, h.Pick.MachineID, h.For, *h.Pick)
	if err != nil {
		return ctx, p, h, err
	}
	p.MachineID, p.NewSessionID = h.Pick.MachineID, h.For
	return ctx, p, h, nil
}
