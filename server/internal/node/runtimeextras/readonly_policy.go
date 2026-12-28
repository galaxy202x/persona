package runtimeextras

import (
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

// CollectReadonlySessionIDs aggregates a call session with its child parent, persisted state parent, row parent and
// asking/assistant context.
func CollectReadonlySessionIDs(id string, row proto.Session, hasRow, stateAvailable bool, stateParent string,
	rowOf func(string) (proto.Session, bool), isAssistant func(string) bool, validID func(string) bool,
) []string {
	if id == "" {
		return nil
	}
	ids := make([]string, 0, 6)
	add := func(value string) {
		if value == "" {
			return
		}
		for _, existing := range ids {
			if existing == value {
				return
			}
		}
		ids = append(ids, value)
	}
	add(id)
	if parent, _, ok := SplitChild(id, validID); ok {
		add(parent)
	}
	if stateAvailable {
		add(stateParent)
	}
	if hasRow {
		add(row.ParentSessionID)
		add(row.AskingParentSessionID())
	}
	if rowOf != nil && isAssistant != nil {
		assistantSID, _, _, _, parentSID := ResolveAskAssistantContext(
			id, row, hasRow, stateAvailable, validID, rowOf, isAssistant,
		)
		add(parentSID)
		add(assistantSID)
	}
	return ids
}

// CollectTrustedSandboxSessionIDs returns only IDs whose OS-sandbox evidence may be inherited: the session itself,
// the node-verifiable parent encoded by a "<parent>@<child>" id, and the parent persisted in durable state. A
// runtime-reported row parent or asking parent is deliberately excluded because the runtime can attach an unrelated
// standalone row to a protected session; its claim must not reuse that session's sandbox exemption.
func CollectTrustedSandboxSessionIDs(id string, stateAvailable bool, stateParent string,
	validID func(string) bool,
) []string {
	if id == "" {
		return nil
	}
	ids := []string{id}
	add := func(value string) {
		if value == "" {
			return
		}
		for _, existing := range ids {
			if existing == value {
				return
			}
		}
		ids = append(ids, value)
	}
	if parent, _, ok := SplitChild(id, validID); ok {
		add(parent)
	}
	if stateAvailable {
		add(stateParent)
	}
	return ids
}

// AggregateReadonlyBindings merges the sticky runtime bindings, dispatch marks and working directories of a session
// and its parent/assistant aliases.
func AggregateReadonlyBindings(ids []string, lookup func(id string) (runtimeID string, sandbox, dispatch bool, cwd string, ok bool),
) (runtimeID string, persistedSandbox bool, dispatch bool, cwd string, conflict bool) {
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		boundID, sandbox, boundDispatch, boundCwd, ok := lookup(id)
		if !ok {
			continue
		}
		if boundID != "" {
			switch {
			case runtimeID == "":
				runtimeID = boundID
				persistedSandbox = sandbox
			case runtimeID != boundID:
				conflict = true
			default:
				persistedSandbox = persistedSandbox && sandbox
			}
		}
		if boundDispatch {
			dispatch = true
		}
		if cwd == "" {
			cwd = boundCwd
		}
	}
	return runtimeID, persistedSandbox, dispatch, cwd, conflict
}

// FirstReadonlyLauncher returns the first non-empty launcher among the ids.
func FirstReadonlyLauncher(ids []string, lookup func(id string) (string, bool)) string {
	for _, id := range ids {
		if launcher, ok := lookup(id); ok && launcher != "" {
			return launcher
		}
	}
	return ""
}

// ReadonlyResumeBindingAllowed checks a sticky binding against the connection that currently owns or hosts it.
func ReadonlyResumeBindingAllowed(enforcedRuntime, currentRuntime, currentAgent, ownerRuntime string, ownerKnown bool,
	persistedSandbox, connSandboxSent, launcherSupported, engine, agyPane bool,
) bool {
	if enforcedRuntime == "" {
		return true
	}
	if agyPane {
		return false
	}
	if ownerKnown && ownerRuntime != enforcedRuntime {
		return false
	}
	if !ownerKnown && currentRuntime != enforcedRuntime {
		return false
	}
	if engine {
		return false
	}
	if persistedSandbox != (currentAgent == agyAgentID) {
		return false
	}
	if persistedSandbox && (!connSandboxSent || !launcherSupported) {
		return false
	}
	return launcherSupported
}

// ReadonlyResumeStartAllowed checks the launcher and current binding immediately before resume dispatch.
func ReadonlyResumeStartAllowed(launcherKnown, canStart, engine, hasBinding, bindingMatches,
	sandboxConsistent, launcherSupported bool,
) bool {
	if !launcherKnown || !canStart {
		return false
	}
	if engine && !hasBinding {
		return true
	}
	if hasBinding {
		return bindingMatches && sandboxConsistent && launcherSupported
	}
	return launcherSupported
}

// VerifyReadonlyCallDecision evaluates the current connection and persisted binding for a send or modes call.
func VerifyReadonlyCallDecision(pending, generationStale bool, hasBinding, bindingMatches, sandboxBound,
	currentAgy, connSandboxSent, launcherSupported bool,
) bool {
	if pending || generationStale {
		return false
	}
	if hasBinding {
		if !bindingMatches {
			return false
		}
		if sandboxBound {
			return currentAgy && connSandboxSent && launcherSupported
		}
		if currentAgy {
			return false
		}
	}
	return launcherSupported
}

// EnsureMap initializes a nil map so callers with zero-value registries can record windows.
func EnsureMap[K comparable, V any](m *map[K]V) {
	if *m == nil {
		*m = map[K]V{}
	}
}

// SessionIDSet returns the IDs present in a runtime session snapshot.
func SessionIDSet(rows []proto.Session) map[string]bool {
	set := make(map[string]bool, len(rows))
	for _, row := range rows {
		set[row.SessionID] = true
	}
	return set
}

// WindowContains reports whether any per-connection window bucket contains id.
func WindowContains[K comparable](windows map[K]map[uint64]map[string]bool, id string) bool {
	for _, byWindow := range windows {
		for _, window := range byWindow {
			if window[id] {
				return true
			}
		}
	}
	return false
}

// WindowMaps collects every window bucket into a slice for pending checks.
func WindowMaps[K comparable](windows map[K]map[uint64]map[string]bool) []map[string]bool {
	out := make([]map[string]bool, 0)
	for _, byWindow := range windows {
		for _, window := range byWindow {
			out = append(out, window)
		}
	}
	return out
}

// ClearWindowTaint removes id from persistent taint, its causal sequence and every window bucket.
func ClearWindowTaint[K comparable](id string, tainted map[string]bool, windowSeq map[string]uint64,
	windows map[K]map[uint64]map[string]bool, owner map[string]K,
) {
	delete(tainted, id)
	delete(windowSeq, id)
	delete(owner, id)
	for _, byWindow := range windows {
		for _, window := range byWindow {
			delete(window, id)
		}
	}
}

// AnyOtherConnHasSession reports whether a connection other than self that passes skip reports id.
// The has callback takes the connection lock in the registry's b.mu -> conn.mu order.
func AnyOtherConnHasSession[K comparable, C comparable](conns map[K]C, self C, id string,
	skip func(C) bool, has func(C, string) bool,
) bool {
	for _, other := range conns {
		if other == self || skip(other) {
			continue
		}
		if has(other, id) {
			return true
		}
	}
	return false
}

// DesktopClaimPeers counts listed desktop peers other than from and whether the self peer matches expectGen.
func DesktopClaimPeers[P, C any](peers []P, self C, from C, same func(P, C) bool,
	genOf func(P) uint64, expectGen uint64,
) (other int, matched bool) {
	for _, peer := range peers {
		if any(from) != nil && same(peer, from) {
			continue
		}
		other++
		if same(peer, self) && genOf(peer) == expectGen {
			matched = true
		}
	}
	return other, matched
}

// AnyBlockedID reports whether blocked accepts any non-empty id.
func AnyBlockedID(ids []string, blocked func(string) bool) bool {
	for _, id := range ids {
		if id != "" && blocked(id) {
			return true
		}
	}
	return false
}

// BeginReadonlyWindowByID allocates one window bucket for key, records predicted IDs and returns its token plus the
// finish closure. The caller holds the registry lock for both begin and finish calls.
func BeginReadonlyWindowByID[K comparable](seq *uint64, starts *map[K]int, key K, pending *map[string]int,
	windows *map[K]map[uint64]map[string]bool, tainted, knownTainted *map[string]bool,
	windowSeq *map[string]uint64, windowOwner *map[string]K,
	windowOwners *map[K]map[uint64]map[string]bool, existingOwners map[string]bool, ids ...string,
) (uint64, func(bool, ...string)) {
	EnsureMap(starts)
	EnsureMap(pending)
	EnsureMap(windows)
	EnsureMap(tainted)
	EnsureMap(knownTainted)
	EnsureMap(windowSeq)
	EnsureMap(windowOwner)
	if seq != nil {
		*seq++
	}
	windowID := uint64(0)
	if seq != nil {
		windowID = *seq
	}
	startCount := (*starts)[key]
	known := BeginReadonlyPending(&startCount, *pending, ids...)
	(*starts)[key] = startCount
	EnsureMap(windows)
	byWindow := (*windows)[key]
	if byWindow == nil {
		byWindow = map[uint64]map[string]bool{}
		(*windows)[key] = byWindow
	}
	byWindow[windowID] = map[string]bool{}
	if windowOwners != nil {
		EnsureMap(windowOwners)
		ownerWindows := (*windowOwners)[key]
		if ownerWindows == nil {
			ownerWindows = map[uint64]map[string]bool{}
			(*windowOwners)[key] = ownerWindows
		}
		preExisting := map[string]bool{}
		for id := range existingOwners {
			if id != "" && !known[id] {
				preExisting[id] = true
			}
		}
		ownerWindows[windowID] = preExisting
	}
	return windowID, func(succeeded bool, finalIDs ...string) {
		startCount := (*starts)[key]
		var owners map[K]map[uint64]map[string]bool
		if windowOwners != nil {
			owners = *windowOwners
		}
		remaining := FinishReadonlyPendingByID(&startCount, *pending, known, *windows, key, windowID,
			*tainted, *knownTainted, *windowSeq, *windowOwner, owners, seq, succeeded, finalIDs...)
		(*starts)[key] = startCount
		if remaining == 0 {
			delete(*starts, key)
			delete(*windows, key)
		}
	}
}

// BeginReadonlyPending records predicted IDs for one start window and returns the IDs owned by that window.
func BeginReadonlyPending(startCount *int, pending map[string]int, ids ...string) map[string]bool {
	if startCount == nil {
		return nil
	}
	*startCount++
	known := map[string]bool{}
	for _, id := range ids {
		if id == "" {
			continue
		}
		known[id] = true
		pending[id]++
	}
	return known
}

// firstNonEmpty returns the first non-empty candidate id, or "".
func firstNonEmpty(ids ...string) string {
	for _, id := range ids {
		if id != "" {
			return id
		}
	}
	return ""
}

// FinishReadonlyPendingByID closes one window bucket. Success removes only the accepted final ID from every open
// bucket of the connection and never removes pre-existing persistent taint; failure promotes the window's rows, the
// explicitly requested IDs and the final ID into persistent taint.
func FinishReadonlyPendingByID[K comparable](startCount *int, pending map[string]int, known map[string]bool,
	windows map[K]map[uint64]map[string]bool, self K, windowID uint64,
	tainted, knownTainted map[string]bool,
	windowSeq map[string]uint64, windowOwner map[string]K,
	windowOwners map[K]map[uint64]map[string]bool, seq *uint64,
	succeeded bool, finalIDs ...string,
) int {
	if startCount == nil {
		return 0
	}
	if windowOwners != nil {
		defer func() {
			ownerWindows := windowOwners[self]
			if ownerWindows == nil {
				return
			}
			delete(ownerWindows, windowID)
			if len(ownerWindows) == 0 {
				delete(windowOwners, self)
			}
		}()
	}
	if *startCount > 0 {
		*startCount--
	}
	for id := range known {
		if pending[id] > 1 {
			pending[id]--
		} else {
			delete(pending, id)
		}
	}
	byWindow := windows[self]
	bucket := byWindow[windowID]
	if succeeded {
		finalID := firstNonEmpty(finalIDs...)
		if finalID != "" {
			for _, other := range byWindow {
				delete(other, finalID)
			}
		}
		delete(byWindow, windowID)
		if finalID != "" && !tainted[finalID] && !WindowContains(windows, finalID) {
			delete(windowSeq, finalID)
			delete(windowOwner, finalID)
		}
		for id := range bucket {
			if tainted[id] || WindowContains(windows, id) {
				continue
			}
			delete(windowSeq, id)
			delete(windowOwner, id)
		}
		if len(byWindow) == 0 {
			delete(windows, self)
		}
		return *startCount
	}
	for id := range known {
		tainted[id] = true
		knownTainted[id] = true
	}
	for _, finalID := range finalIDs {
		if finalID != "" {
			tainted[finalID] = true
			knownTainted[finalID] = true
		}
	}
	for id := range bucket {
		tainted[id] = true
		if windowSeq != nil && windowSeq[id] == 0 && seq != nil {
			*seq++
			windowSeq[id] = *seq
		}
	}
	delete(byWindow, windowID)
	if len(byWindow) == 0 {
		delete(windows, self)
	}
	return *startCount
}

// ReadonlyAcceptBlocked decides whether an accepted row may enter a start or fork window. parentIDs and the id's
// encoded parent must be clean; the id must not carry historical or current-window contamination owned by another
// request, connection or window. A row is acceptable only when it is clean or lives solely in this request's own
// window bucket.
func ReadonlyAcceptBlocked[K comparable](id string, parentIDs []string, ownWindowID uint64, ownPredictedCount int,
	pendingRO map[string]int, windows map[K]map[uint64]map[string]bool, self K,
	tainted, knownTainted map[string]bool, validID func(string) bool,
) bool {
	if id == "" {
		return true
	}
	parents := append([]string{}, parentIDs...)
	if validID != nil {
		if parent, _, ok := SplitChild(id, validID); ok && parent != "" {
			parents = AppendUniqueNonEmpty(parents, parent)
		}
	}
	parentBlocked := func(parent string) bool {
		if parent == "" || parent == id {
			return false
		}
		if pendingRO[parent] > 0 || tainted[parent] || knownTainted[parent] {
			return true
		}
		return WindowContains(windows, parent)
	}
	for _, parent := range parents {
		if parentBlocked(parent) {
			return true
		}
	}
	if tainted[id] || knownTainted[id] {
		return true
	}
	if pendingRO[id] > ownPredictedCount {
		return true
	}
	ownBucket := windows[self][ownWindowID]
	for conn, byWindow := range windows {
		for otherWindowID, bucket := range byWindow {
			if !bucket[id] {
				continue
			}
			if conn != self || (otherWindowID != ownWindowID && !ownBucket[id]) {
				return true
			}
		}
	}
	return false
}

// ReadonlyStartWindowAllowed is the lock-held recheck performed immediately before registering a read-only start
// window. Every fact is read by the caller while the registry lock is held or through lock-ordered accessors.
func ReadonlyStartWindowAllowed(profileGen, capGen, expectProfile, expectCap uint64, pending, conflict bool,
	boundRT string, runtimeMatch, startSandbox, boundSandbox, wantSandbox, sandboxSent, ownerOther bool,
	curLauncher, requestedLauncher string, launcherSupported bool,
) bool {
	if profileGen != expectProfile || capGen != expectCap || pending || conflict || ownerOther {
		return false
	}
	if boundRT == "" {
		return true
	}
	if !runtimeMatch || boundSandbox != wantSandbox || (wantSandbox && (!sandboxSent || !startSandbox)) {
		return false
	}
	if curLauncher != "" && requestedLauncher != "" && requestedLauncher != curLauncher {
		return false
	}
	return launcherSupported
}

// OwnPredictionCount reports how many times id was predicted by one start window.
func OwnPredictionCount(ids []string, id string) int {
	count := 0
	for _, candidate := range ids {
		if candidate == id {
			count++
		}
	}
	return count
}

// IsReadonlySessionPending reports whether an ID or its parent is inside an unverified start window.
func IsReadonlySessionPending(id string, pending map[string]int, windowTainted, tainted map[string]bool,
	validID func(string) bool,
) bool {
	if id == "" {
		return false
	}
	if pending[id] > 0 || windowTainted[id] || tainted[id] {
		return true
	}
	if validID != nil {
		if parent, _, ok := SplitChild(id, validID); ok {
			return pending[parent] > 0 || windowTainted[parent] || tainted[parent]
		}
	}
	return false
}

// AnyReadonlySessionPending reports whether an ID is pending in the global registry, in any supplied connection
// window, in the persistent taint set, or in a parent session. Every taint class blocks a new start; a plain start's
// narrow reclaim is decided separately by PlainStartTaintDecision using causal sequence numbers.
func AnyReadonlySessionPending(ids []string, pending map[string]int, windows []map[string]bool,
	tainted map[string]bool, validID func(string) bool,
) bool {
	for _, id := range ids {
		if IsReadonlySessionPending(id, pending, nil, tainted, validID) {
			return true
		}
		for _, window := range windows {
			if IsReadonlySessionPending(id, pending, window, nil, validID) {
				return true
			}
		}
	}
	return false
}

// AppendUniqueNonEmpty copies base and appends non-empty extras that are not already present.
func AppendUniqueNonEmpty(base []string, extra ...string) []string {
	out := append([]string{}, base...)
	for _, id := range extra {
		if id == "" {
			continue
		}
		exists := false
		for _, existing := range out {
			if existing == id {
				exists = true
				break
			}
		}
		if !exists {
			out = append(out, id)
		}
	}
	return out
}

// AppendTrustedSessionIDs appends trusted sandbox IDs collected for each seed.
func AppendTrustedSessionIDs(base []string, collect func(string) []string, seeds ...string) []string {
	out := AppendUniqueNonEmpty(base)
	for _, seed := range seeds {
		out = AppendUniqueNonEmpty(out, collect(seed)...)
	}
	return out
}

// OtherOwner reports whether any ID has an owner different from self.
func OtherOwner[C any](owners map[string]*C, self *C, ids ...string) bool {
	for _, id := range ids {
		if id != "" && owners[id] != nil && owners[id] != self {
			return true
		}
	}
	return false
}

// PlainStartAllowed rechecks a plain start after its registry lock callback starts.
func PlainStartAllowed(profileGen, capGen, expectProfile, expectCap uint64,
	pending func(...string) bool,
	binding func(...string) (string, bool, bool, string, bool),
	ids []string, allowDispatchRO bool,
	collectTrusted func(string) []string, seeds ...string,
) bool {
	trustedIDs := AppendTrustedSessionIDs(nil, collectTrusted, seeds...)
	if profileGen != expectProfile || capGen != expectCap || pending(trustedIDs...) {
		return false
	}
	rt, _, dispatch, _, conflict := binding(ids...)
	trustedRT, _, trustedDispatch, _, trustedConflict := binding(trustedIDs...)
	return !conflict && !trustedConflict && rt == "" && trustedRT == "" &&
		(allowDispatchRO || (!dispatch && !trustedDispatch))
}

// ReadonlyStartWindowForIDs aggregates current trusted IDs and checks a readonly start window.
func ReadonlyStartWindowForIDs(profileGen, capGen, expectProfile, expectCap uint64,
	pending func(...string) bool,
	binding func(...string) (string, bool, bool, string, bool),
	launcherFor func([]string) string,
	collectTrusted func(string) []string,
	baseIDs []string, checkIDs []string,
	selfRuntimeID string, startSandbox, wantSandbox, sandboxSent bool,
	ownerOther bool, requestedLauncher string, launcherSupported bool,
) bool {
	ids := AppendTrustedSessionIDs(baseIDs, collectTrusted, checkIDs...)
	curRT, curSandbox, _, _, conflict := binding(ids...)
	return ReadonlyStartWindowAllowed(
		profileGen, capGen, expectProfile, expectCap, pending(ids...), conflict,
		curRT, curRT == selfRuntimeID, startSandbox, curSandbox, wantSandbox, sandboxSent, ownerOther,
		launcherFor(ids), requestedLauncher, launcherSupported,
	)
}

// TaintUnknownReadonlySessionsByWindow records rows absent from the previous snapshot into every active window
// bucket of owner. A failed window promotes the bucket into persistent taint when it finishes. windowSeq records the
// first causal sequence at which each ID entered any window taint, and windowOwner records its first connection.
func TaintUnknownReadonlySessionsByWindow[K comparable](count int, oldSessions map[string]bool, rows []proto.Session,
	windows map[K]map[uint64]map[string]bool, owner K, windowSeq map[string]uint64,
	windowOwner map[string]K, windowOwners map[K]map[uint64]map[string]bool, seq *uint64,
) {
	if count == 0 {
		return
	}
	byWindow := windows[owner]
	if len(byWindow) == 0 {
		return
	}
	var preExisting map[uint64]map[string]bool
	if windowOwners != nil {
		preExisting = windowOwners[owner]
	}
	for _, row := range rows {
		if row.SessionID == "" || oldSessions[row.SessionID] {
			continue
		}
		alreadyWindowed := WindowContains(windows, row.SessionID)
		written := false
		for wid, bucket := range byWindow {
			if preExisting != nil && preExisting[wid][row.SessionID] {
				continue
			}
			bucket[row.SessionID] = true
			written = true
		}
		if !written {
			continue
		}
		if !alreadyWindowed {
			if _, exists := windowOwner[row.SessionID]; !exists {
				windowOwner[row.SessionID] = owner
			}
			if windowSeq[row.SessionID] == 0 && seq != nil {
				*seq++
				windowSeq[row.SessionID] = *seq
			}
		}
	}
}

// PlainStartTaintDecision decides whether a row returned by a plain start may be published despite read-only-window
// taint. Contamination from a known failed ID, a pending read-only prediction, a runtime binding, persistent taint or
// any open window blocks the start. The sole reclaim case is window-derived taint whose first causal sequence is
// strictly later than plainStartSeq (the plain start was already in flight when the concurrent window marked the ID);
// such an ID is clearable. Everything else fails closed, so an ID tainted after a failed read-only start can never be
// laundered by a later plain start.
func PlainStartTaintDecision(id string, tainted, knownTainted map[string]bool, windowSeq map[string]uint64,
	pending map[string]int, inAnyWindow bool, boundRuntime string, dispatchReadonly bool,
	expectedID string, ownerMatches bool, plainStartSeq uint64,
) (blocked bool, clearable bool) {
	if id == "" {
		return false, false
	}
	contaminated := knownTainted[id] || pending[id] > 0 || boundRuntime != "" || dispatchReadonly ||
		tainted[id] || inAnyWindow
	if !contaminated {
		return false, false
	}
	if !knownTainted[id] && pending[id] == 0 && boundRuntime == "" && !dispatchReadonly &&
		expectedID != "" && id == expectedID && ownerMatches && windowSeq[id] > plainStartSeq {
		return false, true
	}
	return true, false
}

// ApplyReadonlyStartState merges start evidence and launcher/cwd fallbacks into persisted state fields.
func ApplyReadonlyStartState(dispatch *bool, runtimeID *string, sandbox *bool, launcher, cwd *string,
	incomingRuntimeID string, incomingSandbox bool, launcherValue, cwdValue string, evDispatch, requested bool,
) bool {
	changed := false
	if (evDispatch || requested) && dispatch != nil && !*dispatch {
		*dispatch = true
		changed = true
	}
	if incomingRuntimeID != "" {
		oldRuntime := ""
		if runtimeID != nil {
			oldRuntime = *runtimeID
		}
		oldSandbox := false
		if sandbox != nil {
			oldSandbox = *sandbox
		}
		record.MergeReadonlyBinding(runtimeID, sandbox, incomingRuntimeID, incomingSandbox)
		if (runtimeID != nil && *runtimeID != oldRuntime) || (sandbox != nil && *sandbox != oldSandbox) {
			changed = true
		}
	}
	if launcher != nil && *launcher == "" && launcherValue != "" {
		*launcher = launcherValue
		changed = true
	}
	if cwd != nil && *cwd == "" && cwdValue != "" {
		*cwd = cwdValue
		changed = true
	}
	return changed
}
