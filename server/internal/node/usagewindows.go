package node

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/proto"
)

// Subscription rate-limit windows for this machine's agents (#2432). Collection, merging and privacy rules live in
// docs/server/usage-windows.md; the node polls on a timer and answers usage.windows from its last samples.

const (
	usageWindowsEvery = 5 * time.Minute
	usageWindowsFirst = 20 * time.Second
	usageWindowsScan  = 12 // rollouts looked into per Codex home
)

type usageWindowsState struct {
	round              sync.Mutex // one refreshUsageWindows at a time: the schedule's and usage.windows.refresh's
	localFileScan      sync.Mutex // a slow filesystem must not leave a new outstanding read on every round
	restore            sync.Once
	disk               sync.Mutex // orders saves and removal without holding mu during disk writes
	mu                 sync.Mutex
	off                bool // the hub said usage_windows false
	awaitingConfig     bool // Cursor probing waits for the manager's usage settings
	cancel             context.CancelFunc
	cancelCursor       context.CancelFunc
	disabledProviders  []string
	at                 time.Time
	accounts           map[string]proto.UsageNodeAccount // by reporting source
	dirty              bool                              // accounts need saving
	scanRestored       bool                              // still need to scan local files over the restored samples
	scanGen            uint64                            // bumps on completed local/poll scans so concurrent snapshots keep runtime updates
	builtinAgyInferred bool                              // current built-in runtime:agy entry came from local-status backfill (legacy companion)
	agyIdentity        *agyUsageIdentity
	claudeProbes       map[string]claudeUsageProbe // by realPath(configDir): last probe time and next reset
	agyProbes          map[string]agyUsageProbe    // by launcher name
	cursorProbe        cursor.UsageProbe           // local cursor-agent CLI probe state
	afterUseOnce       sync.Once
	afterUse           *orchestrator.AfterUseQueue  // profile after-use queue + due wake state (usagewindows_agy_afteruse.go)
	agyWorking         map[string]agyWorkingSession // profile sessions seen working, by session id
	codexCLI           func() (string, error)       // nil disables external Codex app-server probes; immutable after New
	now                func() time.Time             // nil uses time.Now; immutable after New
}

// WithUsageWindowClock replaces the clock used by one refresh's scans and stored sample time.
func WithUsageWindowClock(now func() time.Time) NodeOption {
	return func(n *Node) { n.usageWin.now = now }
}

// setUsageWindows is the hub's word (node.configure usage_windows): whether the node reads the windows at all. Off
// forgets what was read.
func (n *Node) setUsageWindows(on bool) {
	st := &n.usageWin
	if !on {
		st.restore.Do(func() {}) // Skip any startup restore that has not started.
	}
	st.disk.Lock()
	defer st.disk.Unlock()
	st.mu.Lock()
	st.off, st.awaitingConfig = !on, false
	q := st.afterUseQueue()
	q.SetOff(!on)
	if !on {
		if st.cancel != nil {
			st.cancel()
		}
		st.at, st.accounts, st.claudeProbes = time.Time{}, nil, nil
		st.agyProbes, st.cursorProbe = nil, cursor.UsageProbe{}
		q.Reset()
		st.agyWorking, st.agyIdentity = nil, nil
		st.dirty, st.scanRestored, st.builtinAgyInferred = false, false, false
	}
	st.mu.Unlock()
	if !on {
		n.removeUsageWindowsFile()
	}
}

func (n *Node) setUsageWindowsDisabledProviders(providers []string) {
	providers = usagequota.NormalizeProviderNames(providers)
	cursorOff := slices.Contains(providers, "cursor")
	if cursorOff {
		n.restoreUsageWindows(time.Now())
	}
	st := &n.usageWin
	st.mu.Lock()
	st.disabledProviders, st.awaitingConfig = providers, false
	if cursorOff {
		if st.cancelCursor != nil {
			st.cancelCursor()
		}
		st.cursorProbe = cursor.UsageProbe{}
		accounts := usagequota.WithoutCursorCLIUsage(st.accounts)
		st.dirty = st.dirty || len(accounts) != len(st.accounts)
		st.accounts = accounts
	}
	st.mu.Unlock()
	if cursorOff {
		n.persistUsageWindows()
	}
}

// runUsageWindows polls on a schedule so that an answer is never a cold scan for the hub.
func (n *Node) runUsageWindows(ctx context.Context) {
	n.restoreUsageWindows(time.Now())
	go n.runAgyAfterUse(ctx)
	t := time.NewTimer(usageWindowsFirst)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		n.refreshUsageWindows(ctx)
		t.Reset(usageWindowsEvery)
	}
}

// refreshUsageWindows keeps CLI / app-server calls outside the lock, so an RPC can still read local files or return the
// last sample while the CLIs check accounts. Disabling polling also cancels and discards an in-flight round.
func (n *Node) refreshUsageWindows(ctx context.Context) {
	n.refreshUsageWindowsMode(ctx, orchestrator.Scheduled)
}

func (n *Node) refreshUsageWindowsMode(ctx context.Context, mode orchestrator.RefreshMode) {
	now := n.usageWin.now
	if now == nil {
		now = time.Now
	}
	n.restoreUsageWindows(now())
	st := &n.usageWin
	st.round.Lock()
	defer st.round.Unlock()
	st.mu.Lock()
	if st.off || st.cancel != nil || ctx.Err() != nil {
		st.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	st.cancel = cancel
	cursorCtx, stopCursor := context.WithCancel(ctx)
	st.cancelCursor = stopCursor
	cursorReady := !st.awaitingConfig
	disabledProviders := st.disabledProviders
	prevClaudeProbes := maps.Clone(st.claudeProbes)
	prevAgyProbes := maps.Clone(st.agyProbes)
	prevCursorProbe := st.cursorProbe
	prevAccounts := maps.Clone(st.accounts)
	st.mu.Unlock()
	defer cancel()

	homes := n.usageWindowCodexHomes()
	claudeDirs := n.usageWindowClaudeDirs()
	found := n.collectUsageWindowsWithClaudeDirs(now(), homes, claudeDirs)
	maps.Copy(found, n.collectLocalUsageFiles(ctx, now()))
	if n.driverRegistry != nil && n.runtimes != nil {
		maps.Copy(found, orchestrator.CollectDriverUsage(ctx, n.driverRegistry, n.runtimes.launchers(), disabledProviders, now()))
	}
	collectCodexAppUsage(ctx, n.usageWin.codexCLI, homes, found)
	probeUpdates := n.collectClaudeCLIUsage(ctx, claudeDirs, prevClaudeProbes, found)
	agyUpdates := n.collectAgyWrapperUsage(ctx, prevAgyProbes, prevAccounts, found, mode == orchestrator.Manual)
	var cursorUpdate cursor.UsageProbe
	var cursorRan bool
	if cursorReady {
		cursorUpdate, cursorRan = cursor.CollectCLIUsage(cursorCtx, cursor.NewUsageProbeEnv(
			n.home, n.dir, disabledProviders,
			func() []string { return desktopSeedEnv(os.Environ()) },
			func(d string) bool { _, ok := n.dirReadable(d, time.Now().Add(n.dirProbes.ListBudget())); return ok },
			func(since time.Time) bool {
				return n.runtimes != nil && slices.ContainsFunc(n.runtimes.appendSessions(nil), func(s proto.Session) bool {
					return strings.EqualFold(s.Agent, "cursor") && (s.Status == proto.StatusWorking || s.UpdatedAt.After(since))
				})
			},
		), prevCursorProbe, found, mode == orchestrator.Manual)
	}

	st.mu.Lock()
	st.cancel, st.cancelCursor = nil, nil
	if ctx.Err() == nil {
		at := now()
		if len(probeUpdates) > 0 {
			if st.claudeProbes == nil {
				st.claudeProbes = map[string]claudeUsageProbe{}
			}
			for k, v := range probeUpdates {
				st.claudeProbes[k] = v
			}
		}
		if len(agyUpdates) > 0 {
			if st.agyProbes == nil {
				st.agyProbes = map[string]agyUsageProbe{}
			}
			maps.Copy(st.agyProbes, agyUpdates)
		}
		accounts := mergeUsage(st.accounts, found, at)
		if cursorCtx.Err() != nil || cursor.UsageProbeDisabled(n.dir, st.disabledProviders) {
			st.cursorProbe = cursor.UsageProbe{}
			accounts = usagequota.WithoutCursorCLIUsage(accounts)
		} else if cursorRan {
			st.cursorProbe = cursorUpdate
		}
		st.setAccounts(accounts, at)
		st.scanRestored = false
		st.scanGen++
	}
	st.mu.Unlock()
	n.persistUsageWindows()
}

// usageSnapshot is usage.windows: the last poll, or local files until the first poll finishes.
func (n *Node) usageSnapshot() proto.UsageSnapshot {
	n.restoreUsageWindows(time.Now())
	st := &n.usageWin
	st.mu.Lock()
	if st.off {
		st.mu.Unlock()
		return proto.UsageSnapshot{Accounts: []proto.UsageNodeAccount{}}
	}
	if st.accounts != nil && !st.scanRestored {
		view := maps.Clone(st.accounts)
		at := st.at
		st.mu.Unlock()
		n.backfillAgyWrapperLaunchers(view)
		n.filterAgyProfileUsage(view)
		return formatUsageSnapshot(view, at)
	}
	gen := st.scanGen
	st.mu.Unlock()

	now := time.Now()
	found := n.collectUsageWindows(now, n.usageWindowCodexHomes())

	st.mu.Lock()
	if st.off {
		st.mu.Unlock()
		return proto.UsageSnapshot{Accounts: []proto.UsageNodeAccount{}}
	}
	scanned := false
	if st.scanGen == gen {
		st.setAccounts(mergeUsage(st.accounts, found, now), now)
		st.scanRestored = false
		st.scanGen++
		scanned = true
	}
	view := maps.Clone(st.accounts)
	at := st.at
	st.mu.Unlock()
	if scanned {
		n.persistUsageWindows()
	}
	n.backfillAgyWrapperLaunchers(view)
	n.filterAgyProfileUsage(view)
	return formatUsageSnapshot(view, at)
}
func formatUsageSnapshot(view map[string]proto.UsageNodeAccount, at time.Time) proto.UsageSnapshot {
	return usagequota.FormatSnapshot(view, at, claudeUsageNow().UTC())
}
func mergeUsage(kept, found map[string]proto.UsageNodeAccount, now time.Time) map[string]proto.UsageNodeAccount {
	return usagequota.MergeUsage(kept, found, now)
}

// runtimeUsageWindows stores a local runtime's subscription snapshot by runtime id and, when known, account key.
// This keeps accounts distinct and lets a companion restart update the same account's reading.
func (n *Node) runtimeUsageWindows(h *runtimeConn, params json.RawMessage, now time.Time) {
	if h.isDaemon() {
		return
	}
	var a proto.UsageAccount
	if json.Unmarshal(params, &a) != nil {
		return
	}
	var required struct {
		AccountKey string `json:"account_key"`
		Windows    []struct {
			UsedPercent *float64 `json:"used_percent"`
		} `json:"windows"`
	}
	// A missing or null number becomes a float64 zero, so check its presence at the raw event boundary too.
	if json.Unmarshal(params, &required) != nil || len(required.Windows) != len(a.Windows) {
		return
	}
	accountKey := strings.TrimSpace(required.AccountKey)
	a.Provider = strings.TrimSpace(a.Provider)
	a.Name = strings.TrimSpace(a.Name)
	a.Plan = strings.TrimSpace(a.Plan)
	a.AccountLabel = cleanAgyText(a.AccountLabel, 128)
	if a.Provider == "" || len(a.Provider) > 64 || a.Name == "" || len(a.Name) > 128 || len(a.Plan) > 128 || len(accountKey) > 128 ||
		!orchestrator.SampleValid(a.SampledAt, now) ||
		a.Windows == nil || len(a.Windows) > 32 {
		return
	}
	windows := make([]proto.UsageWindow, 0, len(a.Windows))
	for i, w := range a.Windows {
		if required.Windows[i].UsedPercent == nil || w.WindowMinutes <= 0 || len(w.Model) > 256 {
			return
		}
		w.Label = proto.WindowLabel(w.WindowMinutes)
		w.UsedPercent = usagequota.ClampPercent(w.UsedPercent)
		if w.ResetsAt != nil {
			t := w.ResetsAt.UTC()
			w.ResetsAt = &t
		}
		windows = append(windows, w)
	}
	a.ReadingSource = "" // A runtime event is independent of this node's rollout reader.
	a.Windows = usagequota.LiveWindows(windows, now)
	a.SampledAt = a.SampledAt.UTC()

	h.mu.Lock()
	base := "runtime:" + h.hello.Runtime
	var origin agyUsageOrigin
	if h.builtinAgy || h.localAgy {
		for _, pid := range h.agyACPPIDs {
			if pid <= 1 || origin.worker != 0 && origin.worker != pid {
				origin = agyUsageOrigin{}
				break
			}
			origin = agyUsageOrigin{companion: h.pid, worker: pid}
		}
	}
	h.mu.Unlock()
	isAgy := isAgyUsageProvider(a.Provider)
	isBuiltinAgy := base == "runtime:"+agyRuntimeID && isAgy
	if isAgy && accountKey == "" {
		if email := agyUsageEmail(agyUsageLabel(a)); email != "" {
			accountKey = agyAccountKey(email)
		}
	}
	anonymous := isAgy && accountKey == "" && agyUsageLabel(a) == ""
	n.restoreUsageWindows(now)
	st := &n.usageWin
	st.mu.Lock()
	if st.off {
		st.mu.Unlock()
		return
	}
	accounts := st.copyAccounts()
	var probe *agyUsageIdentity
	inferred := false
	if isBuiltinAgy && anonymous {
		if !st.builtinAgyInferred && hasBuiltinAgyNamedOrKeyedEntry(accounts) {
			st.mu.Unlock()
			return
		}
		if len(a.Windows) > 0 && origin.companion > 1 {
			cached := st.agyIdentity
			switch {
			case cached == nil || cached.origin != origin || !usagequota.Fresh(cached.at, now, agyStatusCacheTTL):
				probe = &agyUsageIdentity{origin: origin, at: now}
			case cached.value.name != "" || cached.value.accountKey != "":
				applyAgyIdentity(&a, cached.value)
				accountKey, inferred = cached.value.accountKey, true
			}
		}
	}
	source := base
	if accountKey != "" {
		source += ":" + accountKey
	}
	if previous, ok := accounts[source]; ok && a.SampledAt.Before(previous.SampledAt) {
		st.mu.Unlock()
		return
	}
	if isBuiltinAgy {
		if !replaceBuiltinAgyRuntimeUsage(accounts, source, a.SampledAt) {
			st.mu.Unlock()
			return
		}
	} else if anonymous {
		for key, other := range accounts {
			if strings.HasPrefix(key, base+":") && isAgyUsageProvider(other.Provider) {
				st.mu.Unlock()
				return
			}
		}
	}
	if accountKey != "" {
		if legacy, ok := accounts[base]; ok && (strings.EqualFold(legacy.Provider, a.Provider) ||
			isAgyUsageProvider(legacy.Provider) && isAgyUsageProvider(a.Provider)) {
			delete(accounts, base)
		}
	}
	if len(a.Windows) == 0 {
		delete(accounts, source)
	} else {
		accounts[source] = proto.UsageNodeAccount{UsageAccount: a, AccountKey: accountKey, SourceKey: source}
	}
	st.setAccounts(accounts, now)
	if isBuiltinAgy {
		inferred = inferred && len(a.Windows) > 0
		st.dirty = st.dirty || st.builtinAgyInferred != inferred
		st.builtinAgyInferred = inferred
		if !anonymous || len(a.Windows) == 0 || origin.companion <= 1 || probe != nil {
			st.agyIdentity = probe
		}
	}
	st.mu.Unlock()
	if probe != nil {
		go n.backfillAgyUsage(probe, a.SampledAt)
	}
	n.persistUsageWindows()
}
func (n *Node) readableUsageCodexHomes(homes []string) []string {
	if n.codices == nil || len(homes) == 0 {
		return homes
	}
	deadline := time.Now().Add(n.codexHomeListBudget())
	out := make([]string, 0, len(homes))
	for _, home := range homes {
		if n.codexHomeReadable(home, deadline) {
			out = append(out, home)
		}
	}
	return out
}

// collectUsageWindows reads the local files of every source once.
func (n *Node) collectUsageWindows(now time.Time, homes []string) map[string]proto.UsageNodeAccount {
	return n.collectUsageWindowsWithClaudeDirs(now, homes, nil)
}

func (n *Node) collectUsageWindowsWithClaudeDirs(now time.Time, homes, claudeDirs []string) map[string]proto.UsageNodeAccount {
	out := map[string]proto.UsageNodeAccount{}
	pass := newCodexListPass()
	if n.codices != nil {
		pass.index = &n.codices.index
	}
	for _, home := range n.readableUsageCodexHomes(homes) {
		if a, ok := codexUsageAccountIn(home, now, pass); ok {
			source := codexUsageKey(usageRealPath(home))
			out["codex:"+source] = proto.UsageNodeAccount{UsageAccount: a, SourceKey: source}
		}
	}
	files, _ := filepath.Glob(filepath.Join(n.dir, "usage", "claude*.json"))
	var statusKeys []string
	for _, p := range files {
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 || now.Sub(st.ModTime()) > usageWindowsMaxAge {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if a, ok := usagequota.ParseClaudeStatusLimits(data, st.ModTime(), now); ok {
			key := "claude:" + filepath.Base(p)
			out[key] = proto.UsageNodeAccount{UsageAccount: a, SourceKey: key, Details: usagequota.ParseClaudeStatusAccount(data)}
			statusKeys = append(statusKeys, key)
		}
	}
	// Enrich a status-line-only Claude account from local .claude.json only when both the drop and the computer's
	// Claude config directory are unambiguous (one unnamed drop and one Claude config directory).
	if len(statusKeys) == 1 {
		key := statusKeys[0]
		entry := out[key]
		if entry.Details == nil {
			dirs := claudeDirs
			if dirs == nil {
				dirs = n.usageWindowClaudeDirs()
			}
			if len(dirs) == 1 {
				local := readClaudeLocalPlan(n.claudeConfigPathForDir(dirs[0]))
				if entry.Plan == "" {
					applyClaudeLocalPlan(&entry.UsageAccount, local)
				}
				if entry.AccountKey == "" {
					entry.AccountKey = local.accountKey
				}
				out[key] = entry
			}
		}
	}
	return out
}

var usageRealPath = realPath

// The registry may list the default home again through an alias. Poll one source for each physical home, using
// the first spelling to start the app-server with the same CODEX_HOME as the existing local install.
// Filter unreachable or blocked homes before resolving symlinks so offline mounts cannot stall the caller.
func (n *Node) usageWindowCodexHomes() []string {
	seen := map[string]bool{}
	return slices.DeleteFunc(n.readableUsageCodexHomes(n.usageCodexHomes()), func(home string) bool {
		path := usageRealPath(home)
		duplicate := seen[path]
		seen[path] = true
		return duplicate
	})
}

// usageCodexHomes are the default and registered Codex homes.
func (n *Node) usageCodexHomes() []string {
	homes := []string{n.codexHome()}
	if r := n.codices; r != nil {
		r.mu.Lock()
		for _, h := range r.config.Homes {
			if h != "" && !usagequota.ContainsString(homes, h) {
				homes = append(homes, h)
			}
		}
		r.mu.Unlock()
	}
	return homes
}

func codexUsageKey(value string) string { return usagequota.HashKey(value) }
func codexUsageAccountIn(home string, now time.Time, pass *codexListPass) (proto.UsageAccount, bool) {
	list, ok := rolloutsIn(home, pass)
	if !ok {
		return proto.UsageAccount{}, false
	}
	for i, r := range list {
		if i >= usageWindowsScan || now.Sub(r.mtime) > usageWindowsMaxAge {
			break
		}
		if account, ok := orchestrator.CodexRolloutUsageAccount(r.path, now); ok {
			return account, true
		}
	}
	return proto.UsageAccount{}, false
}
