package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const (
	overviewUI = "overview"
	summaryUI  = "summary"
	cardUI     = "overview_card"

	machineStatusOnline      = "online"
	machineStatusCached      = "cached"
	machineStatusUnavailable = "unavailable"

	hubSyncInterval     = 5 * time.Minute
	hubInitialSyncDelay = 3 * time.Second
	hubMachinesCacheTTL = 30 * time.Second
	hubNodeCallTimeout  = 25 * time.Second
	hubOnDemandTimeout  = 8 * time.Second
	hubOnDemandFreshTTL = 15 * time.Second
	maxHubMachinesBody  = 4 << 20
	hubStateFileName    = "hub-state.json"
	hubSnapshotFileName = "snapshot.json"
	pressureL1SyncGap   = 500 * time.Millisecond
)

type configSpec struct {
	Machines []string `json:"machines"`
	Timezone string   `json:"timezone"`
}

// hubMachine represents one computer returned by GET /api/v1/machines.
type hubMachine struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Online   bool   `json:"online"`
	Kind     string `json:"kind,omitempty"`
	Hostname string `json:"hostname,omitempty"`
}

type nodeCaller interface {
	Call(ctx context.Context, machine, method string, params, out any) error
}

type machineLister interface {
	Machines(ctx context.Context) ([]hubMachine, error)
}

type pressureReader interface {
	HostPressure(ctx context.Context) (ext.Pressure, error)
}

type rpcNodes struct{ hub *ext.Hub }

func (n rpcNodes) Call(ctx context.Context, machine, method string, params, out any) error {
	return n.hub.Call(ctx, "nodes.call", map[string]any{
		"machine": machine,
		"method":  method,
		"params":  params,
	}, out)
}

// hubClient queries the Hub's machine list with the extension's token (scope machines.read).
type hubClient struct {
	base   string
	token  string
	client *http.Client
}

func (c *hubClient) Machines(ctx context.Context) ([]hubMachine, error) {
	if c.base == "" || c.token == "" {
		return nil, errors.New("no hub API configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/api/v1/machines", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxHubMachinesBody+1))
	if err != nil {
		return nil, fmt.Errorf("read machines list: %w", err)
	}
	if len(raw) > maxHubMachinesBody {
		return nil, fmt.Errorf("machines response exceeds %d bytes", maxHubMachinesBody)
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("machines list: http %d", resp.StatusCode)
	}
	var out struct {
		Machines []hubMachine `json:"machines"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out.Machines, nil
}

// machineRecord persists the latest derived Snapshot synced from one selected computer.
type machineRecord struct {
	ID       string    `json:"id"`
	Name     string    `json:"name,omitempty"`
	SyncedAt time.Time `json:"synced_at"`
	Snapshot Snapshot  `json:"snapshot"`
}

// hubState is persisted atomically in the Hub extension DataDir (0600).
type hubState struct {
	Version  int                      `json:"version"`
	Machines map[string]machineRecord `json:"machines"`
}

func newHubState() *hubState {
	return &hubState{
		Version:  1,
		Machines: map[string]machineRecord{},
	}
}

type app struct {
	mu         sync.Mutex
	syncMu     sync.Mutex
	dir        string
	cfg        configSpec
	state      *hubState
	nodes      nodeCaller
	lister     machineLister
	pressure   pressureReader
	hub        *ext.Hub
	stop       chan struct{}
	now        func() time.Time
	known      []hubMachine
	knownAt    time.Time
	lastSyncAt time.Time
}

func newApp(dir string) *app {
	return &app{
		dir:   dir,
		state: newHubState(),
		now:   time.Now,
	}
}

func hubProgram(a *app) ext.Program {
	return ext.Program{
		ID:       about.ID,
		Version:  about.Version,
		Manifest: manifest,
		Init:     a.init,
		UI: map[string]ext.Page{
			overviewUI: {Render: a.renderSummary, Query: a.querySnapshot},
			summaryUI:  {Render: a.renderSummary},
			cardUI:     {Render: a.renderCard},
		},
		Namespaces: map[string]ext.Handler{
			"node": func(context.Context, string, json.RawMessage) (any, error) {
				return map[string]any{}, nil
			},
		},
	}
}

func cleanMachines(in []string) []string {
	var out []string
	for _, m := range in {
		if m = strings.TrimSpace(m); m != "" && !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	return out
}

func (a *app) init(_ context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	a.mu.Lock()
	if a.stop != nil {
		close(a.stop)
		a.stop = nil
	}
	var cfg configSpec
	if err := in.Config(&cfg); err != nil {
		a.mu.Unlock()
		return nil, fmt.Errorf("read model-vitals settings: %w", err)
	}
	cfg.Machines = cleanMachines(cfg.Machines)
	cfg.Timezone = strings.TrimSpace(cfg.Timezone)
	a.cfg = cfg

	if dir := in.Info().DataDir; dir != "" {
		a.dir = dir
	}
	_, zone := resolveLocationAt(cfg.Timezone, a.now())
	st := loadHubState(a.dir)
	pruneHubState(st, cfg.Machines, a.now(), zone)
	a.state = st
	_ = saveHubState(a.dir, st)

	a.hub = hub
	if hub != nil {
		a.nodes = rpcNodes{hub: hub}
		a.pressure = hub
		base := strings.TrimRight(in.Hub.URL, "/")
		if base != "" && in.Hub.Token != "" {
			a.lister = &hubClient{
				base:   base,
				token:  in.Hub.Token,
				client: ext.NewSafeHTTPClient(10 * time.Second),
			}
		} else {
			a.lister = nil
		}
	} else {
		a.nodes = nil
		a.lister = nil
		a.pressure = nil
	}
	a.known = nil
	a.knownAt = time.Time{}
	a.lastSyncAt = time.Time{}

	stop := make(chan struct{})
	a.stop = stop
	a.mu.Unlock()

	if len(cfg.Machines) > 0 && a.nodes != nil {
		go a.syncLoop(stop)
	}
	return nil, nil
}

func (a *app) syncLoop(stop chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-stop
		cancel()
	}()

	first := time.NewTimer(hubInitialSyncDelay)
	defer first.Stop()
	tick := time.NewTicker(hubSyncInterval)
	defer tick.Stop()

	firstC := first.C
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-firstC:
			firstC = nil
		case <-tick.C:
		}
		if a.shouldSkipForPressure(ctx) {
			continue
		}
		changed := a.syncAll(ctx, hubNodeCallTimeout)
		if changed {
			a.mu.Lock()
			hub := a.hub
			a.mu.Unlock()
			if hub != nil {
				_ = hub.Invalidate("")
			}
		}
	}
}

func (a *app) shouldSkipForPressure(ctx context.Context) bool {
	a.mu.Lock()
	pr := a.pressure
	a.mu.Unlock()
	if pr == nil {
		return false
	}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	p, err := pr.HostPressure(pctx)
	if err != nil {
		return false
	}
	return p.Tier == ext.PressureL2
}

func (a *app) pressureSyncGap(ctx context.Context) time.Duration {
	a.mu.Lock()
	pr := a.pressure
	a.mu.Unlock()
	if pr == nil {
		return 0
	}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	p, err := pr.HostPressure(pctx)
	if err == nil && p.Tier == ext.PressureL1 {
		return pressureL1SyncGap
	}
	return 0
}

func (a *app) fetchKnownMachines(ctx context.Context) []hubMachine {
	a.mu.Lock()
	lister := a.lister
	stale := lister != nil && (a.knownAt.IsZero() || a.now().Sub(a.knownAt) > hubMachinesCacheTTL)
	known := slices.Clone(a.known)
	a.mu.Unlock()

	if !stale {
		return known
	}
	lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	list, err := lister.Machines(lctx)
	cancel()

	a.mu.Lock()
	defer a.mu.Unlock()
	if err == nil {
		a.known = list
		a.knownAt = a.now()
		return slices.Clone(a.known)
	}
	if ctx.Err() == nil {
		a.knownAt = a.now()
	}
	return slices.Clone(a.known)
}

// syncAll pulls derived numeric aggregates from every online selected computer via nodes.call.
func (a *app) syncAll(ctx context.Context, callTimeout time.Duration) bool {
	a.syncMu.Lock()
	defer a.syncMu.Unlock()

	a.mu.Lock()
	selected := slices.Clone(a.cfg.Machines)
	tz := a.cfg.Timezone
	nodes := a.nodes
	dir := a.dir
	now := a.now()
	a.mu.Unlock()

	if len(selected) == 0 || nodes == nil {
		return false
	}

	// Resolve one explicit timezone on the Hub and send that exact zone to every node so
	// Hub filtering and node daily bucketing share a basis even when the setting is empty.
	_, zone := resolveLocationAt(tz, now)

	known := a.fetchKnownMachines(ctx)
	byID := make(map[string]hubMachine, len(known))
	for _, m := range known {
		byID[m.ID] = m
	}

	candidates := make([]string, 0, len(selected))
	for _, id := range selected {
		if info, hasInfo := byID[id]; hasInfo && !info.Online {
			continue
		}
		candidates = append(candidates, id)
	}

	gap := a.pressureSyncGap(ctx)
	changed := false

	for idx, id := range candidates {
		if ctx.Err() != nil {
			break
		}
		if idx > 0 && gap > 0 {
			timer := time.NewTimer(gap)
			select {
			case <-ctx.Done():
				timer.Stop()
				return changed
			case <-timer.C:
			}
		}

		perCall := callTimeout
		if deadline, ok := ctx.Deadline(); ok {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				break
			}
			left := len(candidates) - idx
			if left > 1 {
				share := remaining / time.Duration(left)
				if share > 0 && share < perCall {
					perCall = share
				}
			}
		}

		cctx, cancel := context.WithTimeout(ctx, perCall)
		var snap Snapshot
		err := nodes.Call(cctx, id, "vitals.sync", nodeSyncParams{Timezone: zone}, &snap)
		cancel()
		if err != nil {
			continue
		}

		info, hasInfo := byID[id]
		name := id
		if hasInfo && strings.TrimSpace(info.Name) != "" {
			name = strings.TrimSpace(info.Name)
		}

		a.mu.Lock()
		if !slices.Contains(a.cfg.Machines, id) {
			a.mu.Unlock()
			continue
		}
		if a.state == nil {
			a.state = newHubState()
		}
		curNow := a.now()
		_, curZone := resolveLocationAt(a.cfg.Timezone, curNow)
		curDir := a.dir
		a.state.Machines[id] = machineRecord{
			ID:       id,
			Name:     name,
			SyncedAt: curNow.UTC(),
			Snapshot: snap,
		}
		pruneHubState(a.state, a.cfg.Machines, curNow, curZone)
		_ = saveHubState(curDir, a.state)
		a.lastSyncAt = curNow
		dir = curDir
		a.mu.Unlock()
		changed = true
	}

	if changed {
		snap := a.mergedSnapshot(ctx)
		_ = saveSnapshotJSON(dir, snap)
	}
	return changed
}

// maybeRefreshOnDemand runs a bounded refresh when queried if cached data is stale or empty.
func (a *app) maybeRefreshOnDemand(ctx context.Context) {
	a.mu.Lock()
	selectedCount := len(a.cfg.Machines)
	hasNodes := a.nodes != nil
	stale := a.lastSyncAt.IsZero() || a.now().Sub(a.lastSyncAt) >= hubOnDemandFreshTTL
	a.mu.Unlock()

	if selectedCount == 0 || !hasNodes || !stale {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, hubOnDemandTimeout)
	defer cancel()
	_ = a.syncAll(rctx, hubOnDemandTimeout)
}

// mergedSnapshot builds the combined 30-day multi-computer Snapshot across all selected machines.
func (a *app) mergedSnapshot(ctx context.Context) Snapshot {
	known := a.fetchKnownMachines(ctx)
	byID := make(map[string]hubMachine, len(known))
	for _, m := range known {
		byID[m.ID] = m
	}

	a.mu.Lock()
	selected := slices.Clone(a.cfg.Machines)
	tz := a.cfg.Timezone
	now := a.now()
	records := map[string]machineRecord{}
	if a.state != nil {
		records = make(map[string]machineRecord, len(a.state.Machines))
		for k, v := range a.state.Machines {
			records[k] = v
		}
	}
	a.mu.Unlock()

	loc, zone := resolveLocationAt(tz, now)
	return mergeMachineSnapshots(selected, byID, records, now, loc, zone)
}

func mergeMachineSnapshots(
	selected []string,
	known map[string]hubMachine,
	records map[string]machineRecord,
	now time.Time,
	loc *time.Location,
	zone string,
) Snapshot {
	nowLocal := now.In(loc)
	today := nowLocal.Format("2006-01-02")
	cutoff := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc).
		AddDate(0, 0, -(RetentionDays - 1)).Format("2006-01-02")

	grouped := map[aggKey]*Counters{}
	sourceFiles := make(map[string]int64, len(KnownRuntimes))
	sourceLatest := make(map[string]time.Time, len(KnownRuntimes))
	for _, rt := range KnownRuntimes {
		sourceFiles[rt] = 0
	}

	var totalErrors int64
	var anyPartial bool
	var newestGen time.Time
	machines := make([]MachineSummary, 0, len(selected))

	for _, id := range selected {
		km, hasKnown := known[id]
		rec, hasRec := records[id]
		name := cmp.Or(strings.TrimSpace(km.Name), strings.TrimSpace(rec.Name), id)
		ms := MachineSummary{Name: name}

		if !hasRec {
			ms.Status = machineStatusUnavailable
			machines = append(machines, ms)
			continue
		}

		if hasKnown && km.Online {
			ms.Status = machineStatusOnline
		} else if !hasKnown {
			ms.Status = machineStatusOnline
		} else {
			ms.Status = machineStatusCached
		}
		if !rec.SyncedAt.IsZero() {
			ms.SyncedAt = rec.SyncedAt.In(loc).Format(time.RFC3339)
			if rec.SyncedAt.After(newestGen) {
				newestGen = rec.SyncedAt
			}
		}
		ms.Partial = rec.Snapshot.Partial
		recErrors := max(rec.Snapshot.Errors, int64(0))
		ms.Errors = recErrors
		machines = append(machines, ms)

		totalErrors += recErrors
		if rec.Snapshot.Partial {
			anyPartial = true
		}

		for _, s := range rec.Snapshot.Sources {
			if s.Runtime == "" {
				continue
			}
			if s.Files > 0 {
				sourceFiles[s.Runtime] += s.Files
			}
			if s.LastAt != "" {
				if t, err := time.Parse(time.RFC3339, s.LastAt); err == nil {
					if t.After(sourceLatest[s.Runtime]) {
						sourceLatest[s.Runtime] = t
					}
				}
			}
		}

		for _, row := range rec.Snapshot.Rows {
			if !isValidYMD(row.Date) || row.Date < cutoff || row.Date > today || !row.Counters.Valid() {
				continue
			}
			k := aggKey{
				Date:    row.Date,
				Runtime: row.Runtime,
				Model:   SafeLabel(row.Model, false),
				Effort:  SafeLabel(row.Effort, true),
			}
			acc := grouped[k]
			if acc == nil {
				acc = &Counters{}
				grouped[k] = acc
			}
			acc.Add(row.Counters)
		}
	}

	rows := make([]AggRow, 0, len(grouped))
	for k, c := range grouped {
		row := AggRow{
			Date:     k.Date,
			Runtime:  k.Runtime,
			Model:    k.Model,
			Effort:   k.Effort,
			Counters: *c,
		}
		applyClaudePlaceholderGuard(&row)
		rows = append(rows, row)
	}
	sortAggRows(rows)

	sources := make([]SourceInfo, 0, len(KnownRuntimes))
	for _, rt := range KnownRuntimes {
		si := SourceInfo{Runtime: rt, Files: sourceFiles[rt]}
		if t := sourceLatest[rt]; !t.IsZero() {
			si.LastAt = t.In(loc).Format(time.RFC3339)
		}
		sources = append(sources, si)
	}

	genAt := nowLocal.Format(time.RFC3339)
	if !newestGen.IsZero() {
		genAt = newestGen.In(loc).Format(time.RFC3339)
	}

	out := Snapshot{
		Version:            1,
		GeneratedAt:        genAt,
		Today:              today,
		Zone:               zone,
		Days:               RetentionDays,
		Partial:            anyPartial,
		Errors:             totalErrors,
		ConfiguredMachines: len(selected),
		Machines:           machines,
		Sources:            sources,
		Rows:               make([]AggRow, 0, len(rows)),
	}

	size := 2048
	for _, row := range rows {
		b, err := json.Marshal(row)
		if err != nil {
			continue
		}
		size += len(b) + 1
		if size > MaxReplyBytes {
			out.Partial = true
			break
		}
		out.Rows = append(out.Rows, row)
	}
	return out
}

func pruneHubState(st *hubState, selected []string, now time.Time, tzName string) {
	if st == nil {
		return
	}
	keep := make(map[string]bool, len(selected))
	for _, id := range selected {
		keep[id] = true
	}
	loc, _ := resolveLocationAt(tzName, now)
	nowLocal := now.In(loc)
	today := nowLocal.Format("2006-01-02")
	cutoff := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc).
		AddDate(0, 0, -(RetentionDays - 1)).Format("2006-01-02")

	for id, rec := range st.Machines {
		if !keep[id] {
			delete(st.Machines, id)
			continue
		}
		needsFilter := false
		for _, row := range rec.Snapshot.Rows {
			if !isValidYMD(row.Date) || row.Date < cutoff || row.Date > today {
				needsFilter = true
				break
			}
		}
		if !needsFilter {
			continue
		}
		filtered := make([]AggRow, 0, len(rec.Snapshot.Rows))
		for _, row := range rec.Snapshot.Rows {
			if isValidYMD(row.Date) && row.Date >= cutoff && row.Date <= today {
				filtered = append(filtered, row)
			}
		}
		rec.Snapshot.Rows = filtered
		st.Machines[id] = rec
	}
}

func loadHubState(dir string) *hubState {
	if dir == "" {
		return newHubState()
	}
	f, err := os.Open(filepath.Join(dir, hubStateFileName))
	if err != nil {
		return newHubState()
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 8<<20))
	if err != nil {
		return newHubState()
	}
	var st hubState
	if err := json.Unmarshal(raw, &st); err != nil || st.Machines == nil {
		return newHubState()
	}
	return &st
}

func saveHubState(dir string, st *hubState) error {
	if dir == "" || st == nil {
		return nil
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return writeAtomicFile(filepath.Join(dir, hubStateFileName), raw, 0o600)
}

func saveSnapshotJSON(dir string, snap Snapshot) error {
	if dir == "" {
		return nil
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	return writeAtomicFile(filepath.Join(dir, hubSnapshotFileName), raw, 0o600)
}
