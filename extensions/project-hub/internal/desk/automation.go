package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/policy"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func (o *op) candidate(t ext.Todo) bool {
	if strings.HasPrefix(t.ID, "todo_ask_") || strings.EqualFold(t.Kind, "question") {
		return false
	}
	return o.state.NodeProject[t.ID] == "" && t.DoneAt == nil && t.CancelledAt == nil && o.state.Receipts["removed:"+t.ID] == ""
}
func (o *op) openCount() int {
	n := 0
	for _, t := range o.ts {
		if t.DoneAt == nil && t.CancelledAt == nil {
			n++
		}
	}
	return n
}

// Query only explicitly configured, deduplicated chats. Keep a one-to-many source mapping so shared chats are not misassigned across projects.
func (o *op) chatProfiles() ([]policy.Profile, error) {
	if !slices.ContainsFunc(o.ts, func(t ext.Todo) bool {
		return o.candidate(t) && t.Thread != nil && t.Thread.Channel == "feishu" && t.Thread.ChatID != ""
	}) {
		return o.profiles, nil
	}
	ids := map[string]int{}
	for _, p := range o.profiles {
		for _, c := range p.Chats {
			if _, ok := ids[c]; !ok {
				ids[c] = len(ids)
			}
		}
	}
	if len(ids) == 0 {
		return o.profiles, nil
	}
	ctx, cancel := context.WithTimeout(o, 8*time.Second)
	defer cancel()
	jobs := make(chan string, len(ids))
	for c := range ids {
		jobs <- c
	}
	close(jobs)
	sources := make([]string, len(ids))
	var wg sync.WaitGroup
	var once sync.Once
	var failure error
	for range min(6, len(ids)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range jobs {
				if ctx.Err() != nil {
					return
				}
				m, e := o.chatMeta(ctx, id)
				if e != nil {
					once.Do(func() { failure = e; cancel() })
					return
				}
				if m.Source == "lark" && m.Kind == "group" {
					sources[ids[id]] = m.SourceID
				}
			}
		}()
	}
	wg.Wait()
	if failure != nil {
		return nil, failure
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	profiles := slices.Clone(o.profiles)
	for i, p := range profiles {
		chats := slices.Clone(p.Chats)
		for _, c := range p.Chats {
			if source := sources[ids[c]]; source != "" {
				chats = append(chats, source)
			}
		}
		profiles[i].Chats = chats
	}
	return profiles, nil
}

// Recompute on the same snapshot before applying a preview; never silently write on hard-signal conflicts or weak signals.
func (o *op) preview() ([]policy.Match, string, error) {
	if e := o.load(); e != nil {
		return nil, "", e
	}
	if e := o.all(); e != nil {
		return nil, "", e
	}
	if len(o.profiles) == 0 {
		return []policy.Match{}, "", nil
	}
	profiles, e := o.chatProfiles()
	if e != nil {
		return nil, "", e
	}
	o.includeParents("")
	// Hub's default order is not topological. Place predecessors first so successors can pass same-project validation.
	signals := policy.NewSignals(o.ts, o.state.NodeProject)
	matches := []policy.Match{}
	visited := map[string]bool{}
	var ordered []ext.Todo
	var visit func(ext.Todo)
	visit = func(t ext.Todo) {
		if visited[t.ID] {
			return
		}
		visited[t.ID] = true
		for _, parent := range graph.Parents(t) {
			if x := signals.Nodes[parent]; x != nil {
				visit(*x)
			}
		}
		ordered = append(ordered, t)
	}
	for _, t := range o.ts {
		visit(t)
	}
	// Dry runs write only to a shadow index so newly adopted predecessors in the same batch also act as hard signals for successors.
	simulated := *o.state
	simulated.NodeProject = maps.Clone(o.state.NodeProject)
	for _, t := range ordered {
		if err := o.Err(); err != nil {
			return nil, "", err
		}
		if !o.candidate(t) {
			continue
		}
		m := signals.Classify(t, profiles, &simulated)
		if m.Hard {
			if err := signals.Nodes.Check(simulated.NodeProject, m.Project, t); err != nil {
				m.Hard = false
				m.Reason = "依赖或归属冲突，需手动确认"
			} else {
				simulated.NodeProject[t.ID] = m.Project
				signals.Add(t, m.Project)
			}
		}
		matches = append(matches, m)
	}
	lines := map[string]any{}
	for _, p := range profiles {
		local := o.state.Projects[p.ID]
		lines[p.ID] = []any{local.Tracks, local.Membership}
	}
	return matches, store.Hash(matches, o.ts, profiles, o.state.NodeProject, lines), nil
}

// Defer to graph.Plan when tracked dependencies exist; text matching must not override dependencies or resolve conflicts.
func (o *op) suggestedTrack(p project, t ext.Todo) string {
	for _, id := range graph.Related(o.state.NodeProject, p.ID, t, o.ts) {
		if p.Membership[id] != "" {
			return ""
		}
	}
	text := t.Title + " " + t.Notes
	hit := ""
	for _, tr := range p.Tracks {
		words := []string{strings.TrimSpace(tr.Name)}
		for _, word := range strings.FieldsFunc(tr.Name, func(r rune) bool { return strings.ContainsRune(" /、|·，,-：:", r) }) {
			if len([]rune(word)) >= 2 {
				words = append(words, word)
			}
		}
		if policy.Has(text, words...) {
			if hit != "" {
				return ""
			}
			hit = tr.ID
		}
	}
	return hit
}

func (o *op) classify(revision, node string) error {
	matches, hash, e := o.preview()
	if e != nil {
		return e
	}
	if len(o.profiles) == 0 {
		if node != "" {
			return nil
		}
		return errors.New("先建工作台项目再归类，或恢复活跃项目")
	}
	if node == "" && hash != revision {
		return errors.New("预览已变更，请重新预览")
	}
	for _, m := range matches {
		if node != "" && m.Node != node {
			continue
		}
		p := project{Project: o.state.For("")}
		if m.Project != "" {
			p, e = o.profile(m.Project)
			if e != nil {
				return e
			}
		}
		if m.Hard {
			if t := graph.Find(o.ts, m.Node); t != nil {
				target := o.suggestedTrack(p, *t)
				if _, err := o.change(p, "adopt", args{"node": m.Node, "track": target}); err == nil {
					continue
				}
			}
		}
		// 0.7.0 simplification: auto-adopt only on a unique hard signal; stop emitting classify approval noise for weak matches, closed todos, or Q&A todos.
	}
	// Also organize historical chains that already belong to a project without modifying any native dependencies.
	if node == "" {
		for _, t := range o.ts {
			if o.state.NodeProject[t.ID] == "" || graph.State(t) == "已完成" || !slices.ContainsFunc(o.profiles, func(x policy.Profile) bool { return x.ID == o.state.NodeProject[t.ID] }) {
				continue
			}
			p := o.state.For(o.state.NodeProject[t.ID])
			if p.Membership[t.ID] != "" {
				continue
			}
			if tr, ids, err := graph.Plan(p, o.state.NodeProject, t, o.ts, "", false); err == nil {
				graph.Apply(p, tr, ids)
			}
		}
	}
	return nil
}

func (o *op) resolve(p project, cmd string, a args) (string, error) {
	var q *store.Proposal
	for _, v := range p.Pending {
		if v.ID == a["proposal"] && v.Status == "pending" {
			q = v
		}
	}
	if q == nil {
		return "", errors.New("建议已处理或不存在")
	}
	if cmd == "dismiss" {
		q.Status = "dismissed"
		return "已忽略", nil
	}
	var err error
	var id string
	switch q.Kind {
	case "draft":
		if draft, ok := a["draft"]; ok {
			if strings.TrimSpace(draft) == "" || len([]rune(draft)) > 1900 {
				return "", errors.New("回复需为 1–1900 字")
			}
			q.Text = draft
		}
		q.Status = "confirmed"
		return "文案已确认；未发送，请手动复制", nil
	case "classify":
		if p.ID == "" {
			p, err = o.profile(a["target"])
			if err != nil {
				return "", err
			}
		}
		id, err = o.change(p, "adopt", args{"node": q.Node})
	case "bind":
		id, err = o.agent(p, "attach", args{"node": q.Node, "machine": q.Parent, "session": q.Text}, false)
	case "repair":
		var patch args
		if json.Unmarshal([]byte(q.Text), &patch) != nil {
			return "", errors.New("修复记录损坏")
		}
		id, err = o.change(p, "patch", patch)
	case "replace":
		var rec args
		if json.Unmarshal([]byte(q.Text), &rec) != nil {
			return "", errors.New("替代记录损坏")
		}
		id, err = o.record(p, "record", rec)
	case "next", "action", "alarm", "launch":
		if policy.Red(q.Title+q.Text) || policy.Scope(q.Title) || o.level(p, first(q.Node, q.Parent)) == "red" {
			return "", o.block(p, q.Title, q.Ref, q.Node)
		}
		if q.Node == "" {
			id, err = o.change(p, "create", args{"title": q.Title, "after": q.Parent})
			q.Node = id
			if err != nil {
				return id, err
			}
		}
		if q.Kind == "action" && q.Source != "" {
			for _, draft := range p.Pending {
				if draft.Kind == "draft" && draft.Source == q.Source && draft.Status == "pending" {
					draft.Node = q.Node
				}
			}
		}
		if q.Kind == "next" || q.Kind == "launch" || q.Kind == "action" {
			id, err = o.agent(p, "launch", args{"node": q.Node}, false)
			if id != "" && err != nil {
				q.Status = "binding"
			}
		}
	default:
		return "", errors.New("此项只能在原生现场人工拍板")
	}
	if err == nil {
		q.Status = "accepted"
	}
	return id, err
}

// Reserve a placeholder before auto-writing. On uncertain remote outcomes, pause for manual review instead of retrying.
func (o *op) claim(key string) error {
	o.state.Receipts[key] = "pending"
	if e := o.save(); e != nil {
		delete(o.state.Receipts, key)
		return e
	}
	return nil
}

func (o *op) intake(p project, title, source, ref string, start bool) (string, error) {
	key := store.Hash("intake", p.ID, ref)
	if v := o.state.Receipts[key]; v != "" {
		return v, nil
	}
	light := policy.Light(o.level(p, ""), title, "")
	if light == "red" || policy.Scope(title) {
		_ = o.block(p, title, ref, "")
		return "", nil
	}
	if !p.Settings.Autonomous || light != "green" {
		q := o.propose(p, "action", title, "确认后创建并以规划模式启动", ref, "", "")
		q.Source = source
		return "", nil
	}
	if e := o.claim(key); e != nil {
		return "", e
	}
	id, e := o.change(p, "create", args{"title": title})
	if e != nil {
		o.propose(p, "check", title, "创建结果待核对，未自动重试", ref, id, "")
		return "", e
	}
	o.state.Receipts[key] = id
	if start {
		e = o.autoLaunch(p, id, ref)
	}
	return id, e
}

func (o *op) autoLaunch(p project, id, ref string) error {
	key := "started:" + id
	if o.state.Receipts[key] != "" {
		return nil
	}
	if err := o.claim(key); err != nil {
		return err
	}
	sid, e := o.agent(p, "launch", args{"node": id}, true)
	if e != nil {
		if sid == "" {
			o.propose(p, "check", "启动结果待核对", "请检查原生会话及机器配置，工作台不会自动重试", ref, id, "")
		}
		return e
	}
	o.state.Receipts[key] = sid
	return nil
}

func (o *op) advance(p project, t ext.Todo) error {
	if !p.Settings.Autonomous || !accepted(t, false) {
		return nil
	}
	key := store.Hash("done", t.ID, t.DoneAt)
	if o.state.Receipts[key] != "" {
		return nil
	}
	found := false
	o.includeParents(p.ID)
	for _, x := range o.ts {
		if o.state.NodeProject[x.ID] != p.ID || !slices.Contains(x.After, t.ID) {
			continue
		}
		found = true
		if graph.State(x) != "进行中" {
			continue
		}
		if _, waiting := p.Waits[x.ID]; waiting {
			continue
		}
		ready := true
		for _, id := range x.After {
			prev := graph.Find(o.ts, id)
			if prev == nil || o.state.NodeProject[prev.ID] != p.ID || !accepted(*prev, x.RequireAcceptedAfter) {
				ready = false
			}
		}
		for _, agent := range x.Agents {
			if agent.ReleasedAt == nil && agent.DismissedAt == nil {
				ready = false
			}
		}
		if !ready {
			continue
		}
		ref := "after:" + x.ID
		lvl := o.level(p, x.ID)
		switch policy.Light(lvl, x.Title, x.Notes) {
		case "red":
			_ = o.block(p, x.Title, ref, x.ID)
		case "green":
			if e := o.autoLaunch(p, x.ID, ref); e != nil {
				return e
			}
		case "yellow":
			if lvl == "yellow" && policy.SafeTask(x.Title) && strings.TrimSpace(x.Notes) == "" {
				if e := o.autoLaunch(p, x.ID, ref); e != nil {
					return e
				}
			} else {
				o.propose(p, "launch", x.Title, x.Notes, ref, x.ID, "")
			}
		}
	}
	if !found {
		if o.level(p, t.ID) == "red" {
			_ = o.block(p, "后续推进需拍板", key, t.ID)
		}
		// 0.7.0 simplification: stop inserting synthetic dashed-suggestion approvals to read-only check a completed task's acceptance results.
		if p.Membership[t.ID] != "" {
			o.notify(p, "里程碑交付", key)
		}
	}
	o.state.Receipts[key] = "done"
	if p.Settings.Autonomous && p.Settings.Leader != "" && p.Settings.LeaderAutoSupervise {
		_, _ = o.nudgeLeader(p, "", "上游节点「"+clip(t.Title, 40)+"」已交付，请检查并推进下游", true)
	}
	return o.summarize(p)
}

func (o *op) todoEvent(topic string, data json.RawMessage) error {
	var ev wire.TodoChangedEvent
	if e := json.Unmarshal(data, &ev); e != nil {
		return e
	}
	if ev.What == "deleted" || o.state.NodeProject[ev.ID] == "" && (topic != "todo.changed" || !o.config.Classify || len(o.state.Projects) == 0) {
		return nil
	}
	if e := o.load(); e != nil {
		return e
	}
	o.includeHistory(ev.ID)
	t := graph.Find(o.ts, ev.ID)
	if t == nil {
		return nil
	}
	if o.state.NodeProject[t.ID] == "" {
		if o.config.Classify && topic == "todo.changed" {
			if err := o.classify("", t.ID); err != nil {
				return err
			}
			if pid := o.state.NodeProject[t.ID]; pid != "" {
				if p, err := o.profile(pid); err == nil && p.Status == "active" {
					_, _ = o.inferProjectRelations(p, 3, 2500*time.Millisecond)
				}
			}
		}
		return nil
	}
	p, e := o.profile(o.state.NodeProject[t.ID])
	if e != nil {
		return e
	}
	if topic == "todo.decision" {
		// 0.7.0 simplification: stop keyword-scanning closed decisions or pitfall notes to generate synthetic check approval items.
		return nil
	}
	if tr, ids, e := graph.Plan(p.Project, o.state.NodeProject, *t, o.ts, "", false); e == nil {
		graph.Apply(p.Project, tr, ids)
	} else {
		o.propose(p, "check", t.Title, e.Error(), "dag:"+t.ID, t.ID, "")
		return nil
	}
	if topic == "todo.changed" && p.Status == "active" {
		_, _ = o.inferProjectRelations(p, 3, 2500*time.Millisecond)
	}
	if ev.Done && p.Status == "active" {
		return o.advance(p, *t)
	}
	return nil
}

func (o *op) leader(topic string, data json.RawMessage) error {
	var ev wire.LeaderReportEvent
	if e := json.Unmarshal(data, &ev); e != nil {
		return e
	}
	var ch wire.LeaderChangedEvent
	if topic == "leader.changed" {
		if e := json.Unmarshal(data, &ch); e != nil {
			return e
		}
		ev.Leader = ch.ID
	}
	if ev.Leader == "" {
		return nil
	}
	for id, local := range o.state.Projects {
		if local.Status != "active" || local.Settings.Leader != ev.Leader || !local.Settings.Autonomous {
			continue
		}
		p, e := o.profile(id)
		if e != nil {
			return e
		}
		key := store.Hash(topic, id, data)
		if o.state.Receipts[key] != "" {
			continue
		}
		o.state.Receipts[key] = "seen"
		if topic == "leader.changed" {
			if ch.Ended || ch.Project != "" && !slices.Contains(p.LinkedKBProjects, ch.Project) {
				local.Settings.Autonomous = false
			} else {
				continue
			}
		}
		k := "leader:" + ev.Leader
		if ev.Kind == "stuck" {
			o.state.Faults[k]++
		} else {
			o.state.Faults[k] = 0
		}
		// 0.7.0 simplification: stop keyword-scanning leader.report / leader.changed for synthetic check approvals; keep only sustained stall or direction-change alerts.
		if topic == "leader.changed" {
			o.notify(p, "方向变化", key)
		} else if ev.Kind == "stuck" && o.state.Faults[k] == 3 {
			o.notify(p, "持续阻塞", key)
		}
	}
	return nil
}

type agentEvent struct {
	Machine       string `json:"machine_id"`
	Session       string `json:"session_id"`
	Summary, Kind string
}

func (o *op) agentEvent(topic string, data json.RawMessage) error {
	var ev agentEvent
	if e := json.Unmarshal(data, &ev); e != nil {
		return e
	}
	if ev.Machine == "" || ev.Session == "" {
		return nil
	}
	for id, local := range o.state.Projects {
		if id == "" {
			continue
		}
		// 0.5.0 Agent-First: handle cross-machine relay pipelines, independent review gates, shared queue writeback, anti-bureaucracy churn counters, and ATC slot release.
		if p, e := o.profile(id); e == nil {
			o.handleTeamAgentEvent(p, topic, ev)
		}
		for _, r := range local.Runs {
			if r.Machine == ev.Machine && r.Session == ev.Session && r.State == "运行中" && topic == "agent.finished" {
				p, e := o.profile(id)
				if e != nil {
					return e
				}
				if e = o.finishRun(p, r, ev.Summary); e != nil {
					return e
				}
			}
		}
		if local.Status != "active" || !local.Settings.Autonomous {
			continue
		}
		for _, b := range local.Bindings {
			if b.Machine != ev.Machine || b.Session != ev.Session {
				continue
			}
			p, e := o.profile(id)
			if e != nil {
				return e
			}
			t, e := o.node(p, b.Node)
			if e != nil || !bound(*t, b.Machine, b.Session) {
				continue
			}
			key := store.Hash(topic, data, b.Node)
			if o.state.Receipts[key] != "" {
				continue
			}
			if topic == "agent.finished" {
				if ev.Summary == "" {
					// Completion events may omit the conclusion; read back the final turn only for bound sessions with a pending reply.
					for _, q := range p.Pending {
						if q.Kind == "draft" && q.Node == b.Node && q.Status == "pending" {
							ev.Summary, e = o.c.Reply(o, ev.Machine, ev.Session)
							if e != nil {
								return e
							}
							break
						}
					}
				}
				o.state.Faults[b.Node] = 0
				for _, q := range p.Pending {
					if q.Kind == "draft" && q.Node == b.Node && q.Status == "pending" && ev.Summary != "" {
						q.Text = "处理结果：" + clip(ev.Summary, 1000)
					}
				}
			} else {
				o.state.Faults[b.Node]++
			}
			o.state.Receipts[key] = "seen"
			// 0.7.0 simplification: stop keyword-scanning an agent's final-turn text for synthetic check approvals; alert only when consecutive stalls reach the threshold.
			if topic == "agent.needs_you" && o.state.Faults[b.Node] == 3 {
				o.notify(p, "持续阻塞", key)
			}
			if topic == "agent.needs_you" && p.Settings.Leader != "" && p.Settings.LeaderAutoSupervise {
				_, _ = o.nudgeLeader(p, "", "节点「"+clip(t.Title, 40)+"」执行会话需要协助/纠偏", true)
			}
		}
	}
	return nil
}

func (o *op) event(topic string, data json.RawMessage) error {
	switch topic {
	case "todo.changed", "todo.decision":
		return o.todoEvent(topic, data)
	case "leader.report", "leader.changed":
		return o.leader(topic, data)
	case "agent.finished", "agent.needs_you":
		return o.agentEvent(topic, data)
	case "kb.changed":
		var x wire.KBChangedEvent
		if err := json.Unmarshal(data, &x); err != nil {
			return err
		}
		if x.ID != "" && x.What != "deleted" && o.config.MeetingEvents && (x.Kind == "events" || x.Kind == "meetings" || x.Kind == "recordings") {
			return o.meetingChanged(x.Kind, x.ID)
		}
		if x.Kind == "chats" && x.ID != "" {
			return o.chats(x.ID)
		}
	case "lark.messages":
		return o.chats("")
	}
	return nil
}

func (o *op) warn(err error) {
	if err != nil {
		o.warning(fmt.Sprintf("%s 自动处理未完成，请核对授权、待确认区和原生记录。", o.nowAt.Format("01-02 15:04")))
	}
}
