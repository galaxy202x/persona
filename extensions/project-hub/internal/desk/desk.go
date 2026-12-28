// Package desk handles business commands across UI pages, events, schedules, and the primary assistant.
package desk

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
	_ "time/tzdata"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/policy"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

type Config struct {
	MeetingEvents bool `json:"scan_minutes"`
	AI            bool `json:"use_model"`
	Lark          bool `json:"lark_intake"`
	Classify      bool `json:"classify"`
}

// Keep 0.2.0 scan_minutes enabled by default while preserving an explicit opt-out across upgrades.
func (c *Config) UnmarshalJSON(data []byte) error {
	type plain Config
	v := plain{MeetingEvents: true}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*c = Config(v)
	return nil
}

type Desk struct {
	c          *hub.Client
	config     Config
	dir        string
	state      *store.State
	stateStamp store.FileStamp
	seenStamp  store.FileStamp
	usage      *store.UsageStore
	mu         sync.RWMutex
	writer     chan struct{}
	cache      readCache
	now        func() time.Time
	zone       *time.Location
	invalidate func()
}

func New(c *hub.Client, dir, zone string, config Config, invalidate func()) (*Desk, error) {
	s, st, e := store.LoadWithStamp(dir)
	if e != nil {
		return nil, e
	}
	loc, e := time.LoadLocation(zone)
	if e != nil || zone == "" {
		loc = time.UTC
	}
	return &Desk{c: c, dir: dir, config: config, state: s, stateStamp: st, seenStamp: st, usage: store.NewUsageStore(dir), zone: loc, writer: make(chan struct{}, 1), now: time.Now, invalidate: invalidate}, nil
}

// reloadStateIfChanged hot-reloads state.json from disk when modified by an external process (such as project-hub mcp).
func (d *Desk) reloadStateIfChanged() (*store.State, store.FileStamp, bool) {
	if d.dir == "" {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return d.state, d.stateStamp, false
	}
	diskStamp := store.StatFile(store.StatePath(d.dir))
	d.mu.RLock()
	if diskStamp.Same(d.stateStamp) {
		cur, st := d.state, d.stateStamp
		d.mu.RUnlock()
		return cur, st, false
	}
	d.mu.RUnlock()

	d.mu.Lock()
	defer d.mu.Unlock()
	diskStamp = store.StatFile(store.StatePath(d.dir))
	if diskStamp.Same(d.stateStamp) {
		return d.state, d.stateStamp, false
	}
	loaded, st, err := store.LoadWithStamp(d.dir)
	if err != nil {
		return d.state, d.stateStamp, false
	}
	d.state = loaded
	d.stateStamp = st
	d.cache.clear()
	return loaded, st, true
}

// CheckExternalChanges is called periodically by a background watcher goroutine to detect external writes to state.json or usage.json and trigger a UI refresh.
func (d *Desk) CheckExternalChanges() bool {
	if d.dir == "" {
		return false
	}
	changed := false
	diskStamp := store.StatFile(store.StatePath(d.dir))
	d.mu.RLock()
	stateChanged := !diskStamp.Same(d.seenStamp)
	d.mu.RUnlock()
	if stateChanged {
		d.mu.Lock()
		diskStamp = store.StatFile(store.StatePath(d.dir))
		if !diskStamp.Same(d.seenStamp) {
			if loaded, st, err := store.LoadWithStamp(d.dir); err == nil {
				d.state = loaded
				d.stateStamp = st
				d.seenStamp = st
				d.cache.clear()
				changed = true
			} else {
				d.seenStamp = diskStamp
			}
		}
		d.mu.Unlock()
	}
	if d.usageStore().Changed() {
		changed = true
	}
	if changed && d.invalidate != nil {
		d.invalidate()
	}
	return changed
}

type op struct {
	context.Context
	*Desk
	state         *store.State
	baseState     *store.State
	baseStamp     store.FileStamp
	write         bool
	warned        bool
	nowAt         time.Time
	ts            []ext.Todo
	todoCausal    map[string]hub.TodoCausal
	closedLimited bool
	historyReads  int
	profiles      []policy.Profile
	entries       []projectSummary
	readDays      map[string]bool
}

type project struct {
	*store.Project
}

type args map[string]string

func split(text string) []string {
	var a []string
	for _, v := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(",，\n", r) }) {
		v = strings.TrimSpace(v)
		if v != "" && !slices.Contains(a, v) {
			a = append(a, v)
		}
	}
	return a
}

func clip(text string, n int) string {
	r := []rune(text)
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return text
}

func first(v ...string) string {
	for _, x := range v {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}

func toJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
func (d *Desk) with(ctx context.Context, write bool, fn func(*op) error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if d.c.HubHTTPClient == nil {
		return errors.New("请授权原生待办与会话访问")
	}
	// Only side effects are serialized; readers use the last published immutable snapshot without blocking on writers or disk.
	if write {
		select {
		case d.writer <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		defer func() { <-d.writer }()
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	current, baseStamp, _ := d.reloadStateIfChanged()
	o := &op{Context: ctx, Desk: d, state: current, baseState: current, baseStamp: baseStamp, write: write, nowAt: d.now().In(d.zone), readDays: map[string]bool{}}
	if !write {
		readCtx, cancel := context.WithTimeout(ctx, 16*time.Second)
		defer cancel()
		o.Context = readCtx
		return fn(o)
	}
	var err error
	o.state, err = current.Clone()
	if err != nil {
		return err
	}
	err = fn(o)
	if !o.warned && (err == nil || !o.recentWarning()) {
		o.state.LastWarning = ""
		o.state.WarningAt = time.Time{}
	}
	// Even partially failed external operations may have allocated IDs or compensation records, so acquire the cross-process lock, merge-save, and invalidate the cache.
	if e := o.save(); e != nil {
		d.cache.clear()
		return errors.Join(err, e)
	}
	d.mu.Lock()
	d.state = o.state
	d.stateStamp = o.baseStamp
	d.seenStamp = o.baseStamp
	d.cache.clear()
	d.mu.Unlock()
	if d.invalidate != nil && (o.ts != nil || store.Hash(current) != store.Hash(o.state)) {
		d.invalidate()
	}
	return err
}

func (o *op) recentWarning() bool {
	age := o.nowAt.Sub(o.state.WarningAt)
	return o.state.LastWarning != "" && age >= 0 && age < 15*time.Minute
}
func (o *op) warning(message string) {
	o.warned = true
	o.state.WarningAt = o.nowAt
	o.state.LastWarning = message
}

func (o *op) save() error {
	finalState, newStamp, err := store.Commit(o.dir, o.baseStamp, o.baseState, o.state)
	if err != nil {
		return err
	}
	o.state = finalState
	if snap, err := finalState.Clone(); err == nil {
		o.baseState = snap
	}
	o.baseStamp = newStamp
	return nil
}
func (o *op) load() error {
	if o.ts != nil {
		return nil
	}
	var s hub.TodoSnapshot
	var e error
	if o.write { // Re-read before writing to avoid overwriting external changes with cached dependencies or stale previews.
		s, e = o.c.Snapshot(o)
	} else {
		s, e = o.cache.todos.get(o, "todos", o.c.Snapshot)
	}
	if e != nil {
		return fmt.Errorf("%w: %w", errTodoRead, e)
	}
	o.closedLimited = s.ClosedHasMore
	o.ts = slices.Clone(s.Todos)
	if o.ts == nil {
		o.ts = []ext.Todo{}
	}
	o.todoCausal = s.Causal
	return nil
}

var (
	errTodoRead           = errors.New("待办读取失败")
	errKBRead             = errors.New("知识库读取失败")
	errProjectUnavailable = errors.New("工作台项目不存在")
)

// Historical items omitted from legacy list responses are not necessarily deleted; backfill only referenced items and let
// same-project, predecessor completeness, and cycle checks block affected operations without impacting other nodes or the home view.
func (o *op) includeHistory(ids ...string) {
	if !o.closedLimited || len(ids) == 0 {
		return
	}
	seen := map[string]bool{}
	queue := slices.Clone(ids)
	for len(queue) != 0 && o.Err() == nil {
		id := queue[0]
		queue = queue[1:]
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		t := graph.Find(o.ts, id)
		if t == nil {
			// Missing parents with no local project assignment cannot pass same-project validation, so skip remote backfill.
			if o.state.NodeProject[id] == "" {
				continue
			}
			if o.historyReads >= 200 {
				return
			}
			o.historyReads++
			var d ext.TodoDetail
			var err error
			if o.write {
				d, err = o.c.GetTodo(o, id)
			} else {
				d, err = o.cache.history.get(o, id, func(ctx context.Context) (ext.TodoDetail, error) { return o.c.GetTodo(ctx, id) })
			}
			if err != nil || d.Todo.ID != id || graph.State(d.Todo) != "已完成" {
				continue
			}
			o.ts = append(o.ts, d.Todo)
			t = &d.Todo
		}
		queue = append(queue, graph.Parents(*t)...)
	}
}

func (o *op) includeParents(projectID string) {
	if !o.closedLimited {
		return
	}
	var ids []string
	for _, t := range o.ts {
		if (projectID == "" || o.state.NodeProject[t.ID] == projectID) && graph.State(t) != "已完成" {
			ids = append(ids, graph.Parents(t)...)
		}
	}
	o.includeHistory(ids...)
}

func (o *op) profile(id string) (project, error) {
	p := o.state.Projects[id]
	if id == "" || p == nil {
		return project{}, errProjectUnavailable
	}
	return project{p}, nil
}

type projectSummary struct{ ID, Name, Status, OneLine string }

func (o *op) all() error {
	if o.entries != nil {
		return nil
	}
	o.entries = []projectSummary{}
	for id, p := range o.state.Projects {
		if id != "" {
			o.entries = append(o.entries, projectSummary{id, p.Name, p.Status, clip(first(p.Summary, p.Goal, p.Note), 160)})
		}
	}
	rank := map[string]int{"active": 0, "paused": 1, "archived": 2}
	slices.SortFunc(o.entries, func(a, b projectSummary) int {
		return cmp.Or(cmp.Compare(rank[a.Status], rank[b.Status]), strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID))
	})
	for _, e := range o.entries {
		if e.Status == "active" {
			o.profiles = append(o.profiles, o.state.Projects[e.ID].Profile)
		}
	}
	return nil
}

func (o *op) findTodo(id string) *ext.Todo {
	t := graph.Find(o.ts, id)
	if t == nil && o.closedLimited {
		o.includeHistory(id)
		t = graph.Find(o.ts, id)
	}
	return t
}

func (o *op) node(p project, id string) (*ext.Todo, error) {
	if e := o.load(); e != nil {
		return nil, e
	}
	t := o.findTodo(id)
	if t == nil || o.state.NodeProject[t.ID] != p.ID {
		return nil, errors.New("节点不在当前项目")
	}
	return t, nil
}

func (o *op) level(p project, node string) string {
	if p.Settings.Policy == "red" || p.Status != "" && p.Status != "active" {
		return "red"
	}
	if tr := graph.Track(p.Project, p.Membership[node]); tr != nil && tr.Policy != "" {
		return tr.Policy
	}
	return first(p.Settings.Policy, "yellow")
}

func (o *op) propose(p project, kind, title, text, ref, node, parent string) *store.Proposal {
	for _, q := range p.Pending {
		if q.Ref == ref && q.Kind == kind {
			return q
		}
	}
	q := &store.Proposal{ID: store.ID(), Kind: kind, Title: title, Text: text, Ref: ref, Node: node, Parent: parent, Status: "pending", At: o.nowAt}
	p.Pending = append(p.Pending, q)
	return q
}

func (o *op) notify(p project, gate, ref string) {
	if gate == "" {
		return
	}
	key := store.Hash("notify", p.ID, gate, ref)
	if o.state.Receipts[key] != "" {
		return
	}
	_, e := o.c.SendNotify(o, ext.NotifyRequest{ID: "ph-" + key[:32], Title: clip(p.Name, 60), Body: gate + "，请在项目工作台查看。", UI: "board", State: ext.EncodeState(page{Project: p.ID})})
	if e == nil {
		o.state.Receipts[key] = "ok"
	} else {
		o.warning("提醒未送达，请检查通知权限")
	}
}

func (o *op) block(p project, title, ref, node string) error {
	o.propose(p, "red", title, "等你拍板：请在原生现场核实，工作台不会执行该操作。", ref, node, "")
	o.notify(p, "不可逆或对外操作", ref)
	return errors.New("红灯拦截，已放入待拍板区")
}

func (o *op) command(p project, cmd string, a args) (string, error) {
	switch cmd {
	case "settings":
		return "档案已更新", o.settings(p, a)
	case "summary":
		return "摘要已刷新", o.summarize(p)
	case "import":
		return o.importLog(p)
	case "sync":
		return "已同步", o.sync(p)
	case "record", "promote":
		return o.record(p, cmd, a)
	case "track":
		name, level := a["title"], a["policy"]
		if strings.TrimSpace(name) == "" || level != "" && !policy.Valid(level) {
			return "", errors.New("请检查名称与策略")
		}
		if id := a["track"]; id != "" {
			tr := graph.Track(p.Project, id)
			if tr == nil {
				return "", errors.New("主线不存在")
			}
			tr.Name, tr.Policy = name, level
			return id, nil
		}
		id := store.ID()
		p.Tracks = append(p.Tracks, store.Track{ID: id, Name: name, Policy: level})
		return id, nil
	case "create", "patch", "remove", "adopt", "done", "reopen":
		return o.change(p, cmd, a)
	case "launch", "attach", "detach", "interrupt":
		return o.agent(p, cmd, a, false)
	case "job", "toggle", "run", "delete":
		return o.job(p, cmd, a)
	case "approve", "dismiss":
		return o.resolve(p, cmd, a)
	}
	return "", fmt.Errorf("不支持的操作：%s", clip(cmd, 30))
}
