package extmgr

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// browserSecretUnlockWait bounds how long a locked-provider unlock card waits for the owner.
	browserSecretUnlockWait = 10 * time.Minute
	// secretUnlockTurnLookupTimeout bounds the read-only lookup of the current conversation turn anchor.
	secretUnlockTurnLookupTimeout = 5 * time.Second
	// secretUnlockTurnHistoryMax bounds remembered ended turn keys so memory cannot grow unboundedly.
	secretUnlockTurnHistoryMax = 1024
)

const (
	waitOutcomePending        = ""
	waitOutcomeApproved       = "approved"
	waitOutcomeDeclined       = "declined"
	waitOutcomeExpired        = "expired"
	waitOutcomeClosed         = "closed"
	waitOutcomeNotOwner       = "not_owner"
	waitOutcomeCancelled      = "cancelled"
	waitOutcomeAlreadyResumed = "already_resumed"
	waitOutcomeTurnEnded      = "turn_ended"
)

type secretUnlockWaitKey struct {
	convMachine   string
	session       string
	machine       string
	unlockMachine string
	site          string
	provider      string
}

type secretUnlockTurnKey struct {
	key  secretUnlockWaitKey
	turn string
}

type secretUnlockWaitEntry struct {
	card      string
	pageKey   string
	createdAt time.Time
	expiresAt time.Time
	done      chan struct{}

	mu      sync.Mutex
	outcome string
	resumed bool
}

func (e *secretUnlockWaitEntry) resolvedOutcome() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.outcome
}

func (e *secretUnlockWaitEntry) isResumed() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.resumed
}

// transition moves a pending wait entry into its single immutable terminal outcome.
// Late or repeated calls are no-ops and return false.
func (e *secretUnlockWaitEntry) transition(outcome string, claimResume bool) bool {
	if outcome == waitOutcomePending {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.outcome != waitOutcomePending {
		return false
	}
	e.outcome = outcome
	if claimResume && outcome == waitOutcomeApproved {
		e.resumed = true
	}
	return true
}

// claimResume grants continuation at most once, and only after an owner-approved unlock.
func (e *secretUnlockWaitEntry) claimResume() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.outcome != waitOutcomeApproved || e.resumed {
		return false
	}
	e.resumed = true
	return true
}

// browserSecretUnlockWaits coordinates in-flight unlock cards so concurrent calls for the same
// conversation, site, computer and provider raise exactly one card and continue at most once.
type browserSecretUnlockWaits struct {
	mu             sync.Mutex
	pending        map[secretUnlockWaitKey]*secretUnlockWaitEntry
	endedTurns     map[secretUnlockTurnKey]string
	endedOrder     []secretUnlockTurnKey
	onWaiterJoined func()
}

func (w *browserSecretUnlockWaits) begin(key secretUnlockWaitKey, turn, card, pageKey string, now time.Time, ttl time.Duration) (entry *secretUnlockWaitEntry, leader bool, blocked string) {
	w.mu.Lock()
	if turn != "" && w.endedTurns != nil {
		if prev, ok := w.endedTurns[secretUnlockTurnKey{key: key, turn: turn}]; ok {
			w.mu.Unlock()
			return nil, false, prev
		}
	}
	if w.pending != nil {
		if active, ok := w.pending[key]; ok {
			hook := w.onWaiterJoined
			w.mu.Unlock()
			if hook != nil {
				hook()
			}
			return active, false, waitOutcomePending
		}
	} else {
		w.pending = make(map[secretUnlockWaitKey]*secretUnlockWaitEntry)
	}
	entry = &secretUnlockWaitEntry{
		card:      card,
		pageKey:   pageKey,
		createdAt: now,
		expiresAt: now.Add(ttl),
		done:      make(chan struct{}),
	}
	w.pending[key] = entry
	w.mu.Unlock()
	return entry, true, waitOutcomePending
}

func (w *browserSecretUnlockWaits) finishEntry(key secretUnlockWaitKey, turn string, entry *secretUnlockWaitEntry, outcome, endedOutcome string, claimResume bool) bool {
	if entry == nil {
		return false
	}
	w.mu.Lock()
	if !entry.transition(outcome, claimResume) {
		w.mu.Unlock()
		return false
	}
	if w.pending[key] == entry {
		delete(w.pending, key)
	}
	if turn != "" {
		w.recordEndedLocked(key, turn, endedOutcome)
	}
	w.mu.Unlock()
	close(entry.done)
	return true
}

func (w *browserSecretUnlockWaits) finishApprovedAndClaim(key secretUnlockWaitKey, turn string, entry *secretUnlockWaitEntry) bool {
	return w.finishEntry(key, turn, entry, waitOutcomeApproved, waitOutcomeTurnEnded, true)
}

func (w *browserSecretUnlockWaits) finish(key secretUnlockWaitKey, turn string, entry *secretUnlockWaitEntry, outcome string) bool {
	return w.finishEntry(key, turn, entry, outcome, outcome, false)
}

func (w *browserSecretUnlockWaits) abortIfPending(key secretUnlockWaitKey, turn string, entry *secretUnlockWaitEntry, outcome string) {
	if entry == nil || entry.resolvedOutcome() != waitOutcomePending {
		return
	}
	w.finish(key, turn, entry, outcome)
}

func (w *browserSecretUnlockWaits) recordEndedLocked(key secretUnlockWaitKey, turn string, outcome string) {
	if w.endedTurns == nil {
		w.endedTurns = make(map[secretUnlockTurnKey]string)
	}
	tk := secretUnlockTurnKey{key: key, turn: turn}
	if _, exists := w.endedTurns[tk]; !exists {
		if len(w.endedOrder) >= secretUnlockTurnHistoryMax {
			oldest := w.endedOrder[0]
			w.endedOrder = w.endedOrder[1:]
			delete(w.endedTurns, oldest)
		}
		w.endedOrder = append(w.endedOrder, tk)
	}
	w.endedTurns[tk] = outcome
}

func (w *browserSecretUnlockWaits) pendingCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.pending)
}

// unlockWaitTurnAnchor derives a privacy-safe structural anchor for the current turn from
// session.items(turns=1). It never reads or retains user-typed text.
func unlockWaitTurnAnchor(items []proto.Item) string {
	if len(items) == 0 {
		return ""
	}
	first := items[0]
	var parts []string
	if first.ID != "" {
		id := first.ID
		if i := strings.LastIndexByte(id, '#'); i >= 0 {
			id = id[:i]
		}
		if id != "" {
			parts = append(parts, "id:"+id)
		}
	}
	if first.Seq > 0 {
		parts = append(parts, fmt.Sprintf("seq:%d", first.Seq))
	}
	if len(parts) == 0 && first.ClientMsgID != "" {
		parts = append(parts, "msg:"+first.ClientMsgID)
	}
	if len(parts) == 0 && !first.TS.IsZero() {
		parts = append(parts, "ts:"+first.TS.UTC().Format(time.RFC3339Nano))
	}
	return strings.Join(parts, "|")
}

func (h *Manager) callConversationSessionItems(ctx context.Context, machineID, sessionID string) ([]proto.Item, error) {
	if ctx.Err() != nil || machineID == "" || sessionID == "" {
		return nil, nil
	}
	tctx, cancel := context.WithTimeout(ctx, secretUnlockTurnLookupTimeout)
	defer cancel()
	params := map[string]any{"session_id": sessionID, "turns": 1, "lazy_images": true}
	var page struct {
		Items []proto.Item `json:"items"`
	}
	if h.opts.Devices != nil && h.opts.Devices.Has(machineID) {
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		res, err := h.opts.Devices.CallNode(tctx, machineID, assistantwire.DeviceSessionItems, raw)
		if err != nil || len(res) == 0 {
			return nil, err
		}
		if err := json.Unmarshal(res, &page); err != nil {
			return nil, err
		}
		return page.Items, nil
	}
	if m := h.machineByID(machineID); m != nil && m.isOnline() {
		if err := m.call(tctx, assistantwire.DeviceSessionItems, params, &page); err != nil {
			return nil, err
		}
		return page.Items, nil
	}
	return nil, nil
}

// resolveUnlockWaitTurn resolves the current assistant turn's structural identity from the
// conversation's node so ended unlock cards are suppressed for the rest of the same turn.
func (h *Manager) resolveUnlockWaitTurn(ctx context.Context, callerMachine string, by asker, sessionID string) string {
	physMachine := cmp.Or(callerMachine, by.machine)
	physSession := cmp.Or(by.session, sessionID)
	epochPrefix := ""
	if caller, ok := ctx.Value(logicalhistory.LogicalAuthenticatedKey{}).(logicalhistory.LogicalAuthenticated); ok &&
		caller.Current() && caller.PhysicalMachine != "" && caller.PhysicalSession != "" &&
		(caller.Session == sessionID || caller.Session == by.session) {
		physMachine = caller.PhysicalMachine
		physSession = caller.PhysicalSession
		if caller.Epoch > 0 {
			epochPrefix = fmt.Sprintf("e%d:", caller.Epoch)
		}
	}
	items, err := h.callConversationSessionItems(ctx, physMachine, physSession)
	if err != nil {
		return ""
	}
	anchor := unlockWaitTurnAnchor(items)
	if anchor == "" {
		return ""
	}
	return fmt.Sprintf("%s:%s:%s%s", physMachine, physSession, epochPrefix, anchor)
}

// isRecoverableLockError reports whether err indicates a password manager that is locally locked
// or awaiting desktop authorization and can recover once the owner unlocks it on that computer.
// Unrecoverable auth/config errors (not_signed_in, which also covers unconfigured service accounts,
// revoked or expired tokens, and missing CLI setup) and permanent errors (not_found, app_missing,
// offline, refused, rate_limited, etc.) return false.
func isRecoverableLockError(err error) (string, bool) {
	var se *SecretError
	if !errors.As(err, &se) {
		return "", false
	}
	switch se.Code {
	case "locked", opAuthorizeStoreCode:
		return se.Code, true
	}
	return "", false
}

// secretProviderUnlockMachine resolves the single online computer where prov executes its local
// unlockable password manager. It returns (nil, false) when the provider is not configured on a
// computer (for example service-account or cloud mode on a remote hub), is configured for multiple
// computers (ambiguous execution route), or its target computer is unknown, offline, or ineligible.
func (h *Manager) secretProviderUnlockMachine(ctx context.Context, prov extension.SecretProvider, browserM *Machine) (*Machine, bool) {
	if h.extensions == nil || h.extensions.reg == nil {
		return nil, false
	}
	p := h.extensions.reg.SnapshotExact(prov.Extension)
	if p == nil || !p.Record.Enabled || p.Problem != "" || p.Manifest == nil {
		return nil, false
	}
	if p.Manifest.NodeProgram() != nil {
		var ids []string
		for _, raw := range h.extensions.nodeMachines(p) {
			if id := strings.TrimSpace(raw); id != "" && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		if len(ids) != 1 {
			return nil, false
		}
		target := h.machineByID(ids[0])
		if target == nil || !target.isOnline() || !h.extensions.nodeRunsOn(ctx, p, target) {
			return nil, false
		}
		return target, true
	}
	// Hub-only provider (no node program): it runs on the Hub's own local computer, never on an
	// unrelated remote computer. Only wait when the Hub has an unambiguous online local machine.
	if browserM != nil && browserM.config().Kind == "local" && browserM.isOnline() {
		return browserM, true
	}
	var local *Machine
	for _, cand := range h.machinesNow() {
		if cand.config().Kind != "local" {
			continue
		}
		if local != nil {
			return nil, false
		}
		local = cand
	}
	if local == nil || !local.isOnline() {
		return nil, false
	}
	return local, true
}

// classifyUnlockResolution enforces that only a fresh, non-expired, owner-in-person allow counts.
// Supervisors, rules, autonomous mode, late answers, dismissals and cancellations never approve.
func classifyUnlockResolution(ix proto.Interaction, r proto.Resolution, askErr, ctxErr, askCtxErr error, now time.Time) string {
	if ctxErr != nil {
		return waitOutcomeCancelled
	}
	if askErr != nil {
		if errors.Is(askErr, context.DeadlineExceeded) || errors.Is(askCtxErr, context.DeadlineExceeded) {
			return waitOutcomeExpired
		}
		return waitOutcomeCancelled
	}
	if r.Late || !now.Before(ix.ExpiresAt) {
		return waitOutcomeExpired
	}
	if r.AnsweredBy != "" || r.Remembered {
		return waitOutcomeNotOwner
	}
	if r.Cancel || r.Dismiss {
		if r.Outcome() == proto.OutcomeExpired {
			return waitOutcomeExpired
		}
		return waitOutcomeClosed
	}
	if r.UserAllowed() {
		return waitOutcomeApproved
	}
	if r.UserDenied() {
		return waitOutcomeDeclined
	}
	return waitOutcomeClosed
}

func (h *Manager) unlockNow() time.Time {
	if h.secretUnlockNow != nil {
		return h.secretUnlockNow().UTC()
	}
	return time.Now().UTC()
}

func (h *Manager) unlockWaitTimeout() time.Duration {
	if h.secretUnlockWaitTimeout > 0 {
		return h.secretUnlockWaitTimeout
	}
	return browserSecretUnlockWait
}

func unlockCardDurationText(d time.Duration, l i18n.Lang) string {
	if d <= 0 {
		d = browserSecretUnlockWait
	}
	if d >= time.Minute && d%time.Minute == 0 {
		return i18n.T(l, "hub-browser.unlock_timeout_minutes", i18n.Args{"count": int(d / time.Minute)})
	}
	secs := max(1, int((d+time.Second-1)/time.Second))
	return i18n.T(l, "hub-browser.unlock_timeout_seconds", i18n.Args{"count": secs})
}

// buildUnlockCard builds an owner-only card naming only the provider, site host, browser computer,
// unlock computer, required action and time limit. It never includes item names, accounts, references, scripts or values.
func buildUnlockCard(by asker, browserM, unlockM *Machine, prov extension.SecretProvider, siteHost string, now time.Time, ttl time.Duration, l i18n.Lang) proto.Interaction {
	timeoutSec := max(1, int((ttl+time.Second-1)/time.Second))
	input, _ := json.Marshal(struct {
		Action             string `json:"action"`
		Machine            string `json:"machine"`
		MachineName        string `json:"machine_name"`
		BrowserMachine     string `json:"browser_machine,omitempty"`
		BrowserMachineName string `json:"browser_machine_name,omitempty"`
		Provider           string `json:"provider"`
		ProviderName       string `json:"provider_name"`
		Site               string `json:"site"`
		TimeoutSeconds     int    `json:"timeout_seconds"`
	}{
		Action:             "unlock_secret_provider",
		Machine:            unlockM.cfg.ID,
		MachineName:        unlockM.name(),
		BrowserMachine:     browserM.cfg.ID,
		BrowserMachineName: browserM.name(),
		Provider:           prov.Extension,
		ProviderName:       prov.Name,
		Site:               siteHost,
		TimeoutSeconds:     timeoutSec,
	})
	args := i18n.Args{
		"provider":        prov.Name,
		"site":            siteHost,
		"browser_machine": browserM.name(),
		"machine":         unlockM.name(),
		"timeout":         unlockCardDurationText(ttl, l),
	}
	return proto.Interaction{
		ID:             "ix_" + randomHex(6),
		MachineID:      by.machine,
		SessionID:      by.session,
		SessionTitle:   "Persona",
		Kind:           proto.IxPermission,
		ToolName:       "browser_run",
		ToolTitle:      i18n.T(l, "hub-browser.unlock_secret_title", args),
		Summary:        i18n.T(l, "hub-browser.unlock_secret_summary", args),
		ToolInput:      input,
		DecisionClass:  proto.DecisionInPerson,
		CreatedAt:      now,
		ExpiresAt:      now.Add(ttl),
		SeenTTLSeconds: timeoutSec,
	}
}

func unlockOutcomeMessage(outcome string, provName, siteHost, machineName string, ttl time.Duration) string {
	switch outcome {
	case waitOutcomeDeclined:
		return fmt.Sprintf("the user declined unlocking %s for %s on %s. Do not retry unless they ask", provName, siteHost, machineName)
	case waitOutcomeExpired:
		return fmt.Sprintf("the unlock request for %s on %s expired after %s without confirmation. Do not retry automatically",
			provName, machineName, unlockCardDurationText(ttl, i18n.En))
	case waitOutcomeNotOwner:
		return fmt.Sprintf("only the owner in person can confirm unlocking %s on %s. Do not retry automatically", provName, machineName)
	case waitOutcomeCancelled:
		return fmt.Sprintf("the task was cancelled while waiting for %s to unlock on %s", provName, machineName)
	case waitOutcomeAlreadyResumed:
		return fmt.Sprintf("an unlock request for %s on %s (%s) is already continuing in this task", provName, siteHost, machineName)
	case waitOutcomeTurnEnded:
		return fmt.Sprintf("an unlock request for %s on %s (%s) already ended in this turn. Do not retry automatically", provName, siteHost, machineName)
	default:
		return fmt.Sprintf("the unlock request for %s on %s was closed without confirmation. Do not retry automatically", provName, machineName)
	}
}

// waitForBrowserSecretUnlock suspends browser_run behind one owner-only card per
// (conversation, site, browser computer, unlock computer, provider) and grants continuation to at most one caller.
func (h *Manager) waitForBrowserSecretUnlock(ctx context.Context, callerMachine string, by asker, sessionID string, browserM, unlockM *Machine, prov extension.SecretProvider, site, pageKey string) (bool, string) {
	now := h.unlockNow()
	ttl := h.unlockWaitTimeout()
	siteHost := strings.TrimPrefix(site, "https://")
	convKey := cmp.Or(by.session, sessionID)
	key := secretUnlockWaitKey{
		convMachine:   by.machine,
		session:       convKey,
		machine:       browserM.cfg.ID,
		unlockMachine: unlockM.cfg.ID,
		site:          site,
		provider:      prov.Extension,
	}
	turn := h.resolveUnlockWaitTurn(ctx, callerMachine, by, sessionID)
	ix := buildUnlockCard(by, browserM, unlockM, prov, siteHost, now, ttl, h.userLang())
	entry, leader, blocked := h.secretUnlockWaits.begin(key, turn, ix.ID, pageKey, now, ttl)
	if blocked != waitOutcomePending {
		return false, unlockOutcomeMessage(blocked, prov.Name, siteHost, unlockM.name(), ttl)
	}
	if !leader {
		select {
		case <-entry.done:
		case <-ctx.Done():
			return false, unlockOutcomeMessage(waitOutcomeCancelled, prov.Name, siteHost, unlockM.name(), ttl)
		}
		outcome := entry.resolvedOutcome()
		if outcome == waitOutcomeApproved {
			if entry.claimResume() {
				return true, ""
			}
			return false, unlockOutcomeMessage(waitOutcomeAlreadyResumed, prov.Name, siteHost, unlockM.name(), ttl)
		}
		return false, unlockOutcomeMessage(outcome, prov.Name, siteHost, unlockM.name(), ttl)
	}
	defer h.secretUnlockWaits.abortIfPending(key, turn, entry, waitOutcomeCancelled)
	askCtx, askCancel := context.WithDeadline(ctx, ix.ExpiresAt)
	defer askCancel()
	r, askErr := h.opts.Ask(askCtx, ix)
	endNow := h.unlockNow()
	outcome := classifyUnlockResolution(ix, r, askErr, ctx.Err(), askCtx.Err(), endNow)
	h.logf("[%s] browser_run unlock wait for %s (%s on %s): %s in %v",
		browserM.cfg.ID, convID(convKey), prov.Extension, unlockM.cfg.ID, outcome, endNow.Sub(now).Round(time.Millisecond))
	if outcome == waitOutcomeApproved {
		if h.secretUnlockWaits.finishApprovedAndClaim(key, turn, entry) {
			return true, ""
		}
		return false, unlockOutcomeMessage(waitOutcomeAlreadyResumed, prov.Name, siteHost, unlockM.name(), ttl)
	}
	h.secretUnlockWaits.finish(key, turn, entry, outcome)
	return false, unlockOutcomeMessage(outcome, prov.Name, siteHost, unlockM.name(), ttl)
}
