package mainchat

import (
	"context"
	"crypto/rand"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Renew puts the main conversation away ("New main chat"): what it left is kept for the next one (carry), it is no
// longer the main one, renamed and archived. The next message to the main conversation starts a new one (Start). expect,
// when set, is the main conversation the caller saw. It answers the old conversation's id ("" when there was none) and
// whether anything of it is carried over.
func (c *Chat) Renew(ctx context.Context, carry bool, expect string) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.profiles.Profile(ctx)
	old := now.selection.main
	if expect != "" && expect != old {
		return "", false, c.changed(ctx)
	}
	if old == "" {
		if h, _ := c.readHandoff(ctx); h.Pick != nil { // after a clear: the next one starts fresh, on the default
			c.dropCarriedPick(ctx, h)
		}
		return "", false, nil
	}
	machine, row, found := c.find(ctx, now)
	if found && (row.Status == proto.StatusWorking || row.Compaction.Running()) {
		return "", false, c.busy(ctx)
	}
	at := time.Now().UTC()
	left := handoff{From: old, MachineID: machine}
	if carry && (found || c.sessions.HistoryKnown(ctx, machine, old)) {
		var err error
		if left, err = c.prepareHandoff(ctx, machine, old); err != nil {
			c.core.Logf("assistant: what the main conversation left: %v", err)
		}
	}
	left.Until = at
	if err := c.saveHandoff(ctx, left); err != nil {
		return "", false, err
	}
	if err := c.putAway(ctx, NewFormer(machine, old, at)); err != nil {
		return "", false, err
	}
	c.core.Logf("assistant: main conversation %s put away (carried over: %v)", textfmt.Short(old), left.carries())
	return old, left.carries(), nil
}

// Clear clears the main conversation's context in place (the apps' "Clear context" and /clear, as Cindy's /clear
// does): it is put away as Renew puts it, with no summary carried over, then its process is closed whether it works or
// not (a turn stops, and nothing it ran in the background starts another turn there) and a question it waits on is
// taken back. What an earlier Renew left for the next conversation is dropped too, so the next message to the main
// conversation starts a new one with a fresh context (Start): no --resume, no handoff. Its model pick goes with it
// (handoff.Pick): the context is cleared, not the model the user picked. Nothing is deleted, and the work it handed
// out (tasks, their Agents) goes on. It answers the old conversation's id ("" when there was none).
func (c *Chat) Clear(ctx context.Context, expect string) (string, error) {
	// past the checks it goes through as one change, even when the app stops waiting for the answer
	ctx = context.WithoutCancel(ctx)
	old, machine, row, found, err := c.clearLocked(ctx, expect)
	if err != nil || old == "" {
		return old, err
	}
	// after the lock: the node may be slow, and every message to the main conversation waits on that lock
	if found {
		c.closeMain(ctx, machine, row)
	}
	c.core.Logf("assistant: main conversation %s cleared", textfmt.Short(old))
	return old, nil
}

// clearLocked is Clear's change under the lock: the check, the handoff dropped and the conversation put away.
func (c *Chat) clearLocked(ctx context.Context, expect string) (old, machine string, row proto.Session, found bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.profiles.Profile(ctx)
	old = now.selection.main
	if expect != "" && expect != old {
		return "", "", row, false, c.changed(ctx)
	}
	cleared := handoff{}
	if old == "" {
		h, readErr := c.readHandoff(ctx)
		if readErr != nil {
			return "", "", row, false, readErr
		}
		cleared.Pick = h.Pick // cleared again before a new one started: the pick still waits for it
		if h.Pick != nil && proto.IsExternalLauncher(h.Pick.Launcher) {
			cleared.For = h.For // a failed external start keeps its manager-reserved ID
		}
	} else if p, ok := c.models.ModelPickOf(ctx, now.route().MachineID, old); ok {
		cleared.Pick = &p // the context is cleared, not the model the user picked for the main conversation
	}
	if err := c.saveHandoff(ctx, cleared); err != nil {
		return "", "", row, false, err
	}
	if old == "" {
		return "", "", row, false, c.forgetRotation(ctx, now.selection)
	}
	machine, row, found = c.find(ctx, now)
	if database, ok := c.core.Store().(*db.DB); ok {
		_, _ = database.PauseConversationShares(context.WithoutCancel(ctx), machine, old, "conversation_cleared")
	}
	if err := c.putAway(ctx, NewFormer(machine, old, time.Now().UTC())); err != nil {
		return "", "", row, false, err
	}
	return old, machine, row, found, nil
}

// forgetRotation is a clear with no main conversation: the link to a rotated one goes, and a start under way with its
// own reservation is superseded.
func (c *Chat) forgetRotation(ctx context.Context, now Selection) error {
	if now.rotatedFrom == nil && now.revision == "" {
		return nil
	}
	if err := c.profiles.Amend(ctx, func(p Profile) (Selection, error) { return p.selection.Forgotten(rand.Text()), nil }); err != nil {
		return err
	}
	c.profiles.Changed(ctx)
	return nil
}

// closeMain ends the main conversation's process once a clear has put it away: its turn stops as with the Stop button,
// and a waiting question or delete confirmation is taken back. Only Persona's own headless process is closed: a
// terminal session is the user's, and the node's session.close would close that terminal. Unlike the Stop button it
// does not stop a Feishu request the conversation reports on (UserStopped): that would interrupt the Agents working on
// the tasks it handed out, which a clear leaves running. A failure is only logged: an offline machine runs no turn.
func (c *Chat) closeMain(ctx context.Context, machine string, row proto.Session) {
	c.archive.WithdrawCards(row.SessionID)
	if row.PaneID != "" {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := c.core.Call(cctx, machine, "session.close", map[string]any{"session_id": row.SessionID}, nil); err != nil {
		c.core.Logf("assistant: close the main conversation %s: %v", textfmt.Short(row.SessionID), err)
	}
}

// find is the main conversation's row and its machine, the one its messages go to when no machine lists it.
func (c *Chat) find(ctx context.Context, now Profile) (string, proto.Session, bool) {
	route := now.route()
	machine, row, found := c.sessions.Find(ctx, route.SessionID, route.MachineID)
	if !found {
		machine = route.MachineID
	}
	return machine, row, found
}

// putAway makes away no longer the main conversation: first among the former ones (its machine keeps listing it),
// renamed and archived; sending to it again brings it back (archive.ReopenForMessage). The caller holds the lock.
func (c *Chat) putAway(ctx context.Context, away Former) error {
	if err := c.profiles.Commit(ctx, func(p Profile) (Selection, error) { return p.selection.PutAway(away), nil }); err != nil {
		return err
	}
	c.renameFormer(ctx, away)
	if err := c.archive.Archive(ctx, away.machine, away.session); err != nil {
		c.core.Logf("assistant: archive the old main conversation %s: %v", textfmt.Short(away.session), err)
	}
	c.profiles.Changed(ctx)
	return nil
}

func (c *Chat) renameFormer(ctx context.Context, away Former) {
	local := away.until.In(c.core.Location(ctx))
	// i18n-ignore: the title every main conversation put away so far is stored under; the move keeps its words
	c.archive.Rename(away.machine, away.session, fmt.Sprintf("旧主对话 · 至 %d月%d日", local.Month(), local.Day()))
}
