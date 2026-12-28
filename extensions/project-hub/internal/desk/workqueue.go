package desk

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/policy"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

// ATCSlotStatus describes the live concurrency level and queueing status of a machine or shared scarce resource.
type ATCSlotStatus struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Kind        string   `json:"kind"` // machine | resource
	Machine     string   `json:"machine,omitempty"`
	MaxSlots    int      `json:"max_slots"`
	UsedSlots   int      `json:"used_slots"`
	Available   int      `json:"available"`
	QueuedCount int      `json:"queued_count"`
	Saturated   bool     `json:"saturated"`
	Holders     []string `json:"holders"`
	Note        string   `json:"note,omitempty"`
}

func normalizeTargetPath(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\\", "/"))
	s = strings.TrimPrefix(s, "./")
	return strings.TrimRight(s, "/")
}

func pathsOverlap(a, b string) bool {
	na, nb := normalizeTargetPath(a), normalizeTargetPath(b)
	if na == "" || nb == "" {
		return false
	}
	return na == nb || strings.HasPrefix(na, nb+"/") || strings.HasPrefix(nb, na+"/")
}

func queueConflicts(items []*store.QueueItem) map[string][]string {
	out := map[string][]string{}
	for _, item := range items {
		if item == nil || item.Status == "done" || len(item.TargetFiles) == 0 {
			continue
		}
		for _, other := range items {
			if other == nil || other.ID == item.ID || other.Status != "claimed" || len(other.TargetFiles) == 0 {
				continue
			}
			hit := false
			for _, f1 := range item.TargetFiles {
				for _, f2 := range other.TargetFiles {
					if pathsOverlap(f1, f2) {
						hit = true
						break
					}
				}
				if hit {
					break
				}
			}
			if hit && !slices.Contains(out[item.ID], other.Title) {
				out[item.ID] = append(out[item.ID], other.Title)
			}
		}
	}
	return out
}

func (o *op) buildATCStatus(p project, cat Catalog) []ATCSlotStatus {
	liveByKey := map[string]SessionOption{}
	activeByMachine := map[string][]string{}
	for _, s := range cat.Sessions {
		key := agentKey(s.Machine, s.Session)
		liveByKey[key] = s
		if s.Starting || s.State == "working" || s.State == "needs_you" {
			activeByMachine[s.Machine] = append(activeByMachine[s.Machine], first(s.Title, s.Session))
		}
	}
	queuedBySlot := map[string]int{}
	for _, w := range p.ATCQueue {
		if w != nil {
			queuedBySlot[w.SlotID]++
		}
	}
	activeByResource := map[string][]string{}
	for key, meta := range p.Agents {
		if meta == nil || meta.Resource == "" || meta.Hidden || meta.State == "halted" || meta.State == "accepted" {
			continue
		}
		if s, ok := liveByKey[key]; ok {
			if s.Starting || s.State == "working" || s.State == "needs_you" {
				activeByResource[meta.Resource] = append(activeByResource[meta.Resource], first(meta.Title, s.Title, key))
			}
		}
	}

	out := make([]ATCSlotStatus, 0, len(p.ATCSlots))
	seen := map[string]bool{}
	for _, sl := range p.ATCSlots {
		seen[sl.ID] = true
		var holders []string
		if sl.Kind == "resource" {
			holders = append(holders, activeByResource[sl.ID]...)
		} else {
			mid := first(sl.Machine, sl.ID)
			holders = append(holders, activeByMachine[mid]...)
		}
		used := len(holders)
		avail := max(0, sl.MaxSlots-used)
		out = append(out, ATCSlotStatus{
			ID:          sl.ID,
			Name:        first(sl.Name, sl.ID),
			Kind:        first(sl.Kind, "machine"),
			Machine:     sl.Machine,
			MaxSlots:    sl.MaxSlots,
			UsedSlots:   used,
			Available:   avail,
			QueuedCount: queuedBySlot[sl.ID],
			Saturated:   sl.MaxSlots > 0 && used >= sl.MaxSlots,
			Holders:     nonNil(holders),
			Note:        sl.Note,
		})
	}
	// Populate default observability slot views for online machines (MaxSlots=0 means unlimited when no explicit cap is set, letting the UI inspect load and set limits in one click).
	for _, m := range cat.Machines {
		if seen[m.ID] {
			continue
		}
		holders := activeByMachine[m.ID]
		out = append(out, ATCSlotStatus{
			ID:          m.ID,
			Name:        first(m.Name, m.ID),
			Kind:        "machine",
			Machine:     m.ID,
			MaxSlots:    0,
			UsedSlots:   len(holders),
			Available:   99,
			QueuedCount: queuedBySlot[m.ID],
			Saturated:   false,
			Holders:     nonNil(holders),
		})
	}
	return out
}

// checkATCSlot checks concurrency caps for the target machine and optional shared resource, returning the blocking slotID if any slot is full.
func (o *op) checkATCSlot(p project, cat Catalog, machine, resource string) (blockedSlot string, slotName string) {
	if len(p.ATCSlots) == 0 {
		return "", ""
	}
	statuses := o.buildATCStatus(p, cat)
	for _, st := range statuses {
		if st.MaxSlots <= 0 {
			continue
		}
		matchMachine := st.Kind != "resource" && (st.Machine == machine || st.ID == machine)
		matchResource := resource != "" && st.Kind == "resource" && st.ID == resource
		if (matchMachine || matchResource) && st.UsedSlots >= st.MaxSlots {
			return st.ID, st.Name
		}
	}
	return "", ""
}

// pickMachineWithATC selects the best online machine with a free slot based on both machine load and ATC concurrency limits.
func (o *op) pickMachineWithATC(p project, cat Catalog, requested, requestedCwd, resource string) (string, string, string) {
	dirByMachine := map[string]string{}
	for _, dir := range p.Dirs {
		if m, path, ok := strings.Cut(dir, ":"); ok && m != "" && path != "" {
			if _, exists := dirByMachine[m]; !exists {
				dirByMachine[m] = path
			}
		}
	}
	req := strings.TrimSpace(requested)
	if req != "" && req != "auto" {
		slotID, _ := o.checkATCSlot(p, cat, req, resource)
		return req, first(strings.TrimSpace(requestedCwd), dirByMachine[req]), slotID
	}
	// For auto-selection, prefer the least-loaded online machine bound to the project directory that has not hit its ATC cap; if all online project machines are full, return the blocking slot of the least-loaded one to enter the ATC queue.
	var firstSaturatedMachine, firstSaturatedCwd, firstSaturatedSlot string
	for _, m := range cat.Machines {
		if !m.Online || dirByMachine[m.ID] == "" {
			continue
		}
		cwd := first(strings.TrimSpace(requestedCwd), dirByMachine[m.ID])
		slotID, _ := o.checkATCSlot(p, cat, m.ID, resource)
		if slotID == "" {
			return m.ID, cwd, ""
		}
		if firstSaturatedMachine == "" {
			firstSaturatedMachine, firstSaturatedCwd, firstSaturatedSlot = m.ID, cwd, slotID
		}
	}
	if firstSaturatedMachine != "" {
		return firstSaturatedMachine, firstSaturatedCwd, firstSaturatedSlot
	}
	// Fall back to standard machine selection, then check ATC slots to determine whether queueing is needed.
	m, cwd := o.pickMachine(p, req, requestedCwd)
	slotID, _ := o.checkATCSlot(p, cat, m, resource)
	return m, cwd, slotID
}

func (o *op) saveATCSlot(p project, a args) (string, error) {
	id := strings.TrimSpace(a["id"])
	if id == "" {
		id = strings.TrimSpace(a["machine"])
	}
	if id == "" {
		return "", errors.New("请指定槽位 ID 或机器 ID")
	}
	if len([]rune(id)) > 80 {
		return "", errors.New("槽位 ID 过长")
	}
	maxVal, err := strconv.Atoi(strings.TrimSpace(a["max_slots"]))
	if err != nil || maxVal < 1 || maxVal > 64 {
		return "", errors.New("并发槽位上限需为 1–64 之间的整数")
	}
	kind := first(strings.TrimSpace(a["kind"]), "machine")
	if kind != "machine" && kind != "resource" {
		return "", errors.New("槽位类型仅支持 machine 或 resource")
	}
	machine := strings.TrimSpace(a["machine"])
	if kind == "machine" && machine == "" {
		machine = id
	}
	slot := store.ATCSlot{
		ID:       id,
		Name:     clip(first(strings.TrimSpace(a["name"]), id), 80),
		Kind:     kind,
		Machine:  machine,
		MaxSlots: maxVal,
		Note:     clip(strings.TrimSpace(a["note"]), 240),
	}
	for i := range p.ATCSlots {
		if p.ATCSlots[i].ID == id {
			p.ATCSlots[i] = slot
			return id, nil
		}
	}
	p.ATCSlots = append(p.ATCSlots, slot)
	return id, nil
}

func (o *op) deleteATCSlot(p project, a args) (string, error) {
	id := strings.TrimSpace(a["id"])
	if id == "" {
		return "", errors.New("请指定要删除的槽位 ID")
	}
	idx := slices.IndexFunc(p.ATCSlots, func(s store.ATCSlot) bool { return s.ID == id })
	if idx < 0 {
		return "", errors.New("槽位配置不存在")
	}
	p.ATCSlots = slices.Delete(p.ATCSlots, idx, idx+1)
	return id, nil
}

func (o *op) enqueueATC(p project, w *store.ATCWaiter) string {
	for _, existing := range p.ATCQueue {
		if existing != nil && ((w.QueueItemID != "" && existing.QueueItemID == w.QueueItemID) ||
			(w.AgentKey != "" && existing.AgentKey == w.AgentKey) ||
			(w.RelayID != "" && existing.RelayID == w.RelayID)) {
			return existing.ID
		}
	}
	if w.ID == "" {
		w.ID = store.ID()
	}
	w.EnqueuedAt = o.nowAt
	p.ATCQueue = append(p.ATCQueue, w)
	return w.ID
}

func findQueueItem(items []*store.QueueItem, id string) *store.QueueItem {
	if id == "" {
		return nil
	}
	for _, q := range items {
		if q != nil && q.ID == id {
			return q
		}
	}
	return nil
}

func syntheticSessionOption(machine, key, title string) SessionOption {
	m, sid, planned := parseAgentKey(key)
	if planned || sid == "" {
		sid = key
	}
	if m == "" {
		m = machine
	}
	return SessionOption{
		Machine:  m,
		Session:  sid,
		Title:    title,
		State:    "working",
		Starting: true,
	}
}

func waiterCwd(reqMachine, reqCwd, resolvedCwd string) string {
	req := strings.TrimSpace(reqMachine)
	if req == "" || req == "auto" {
		return strings.TrimSpace(reqCwd)
	}
	return first(strings.TrimSpace(reqCwd), strings.TrimSpace(resolvedCwd))
}

func waiterResource(p project, w *store.ATCWaiter, q *store.QueueItem) string {
	if res := strings.TrimSpace(w.Resource); res != "" {
		return res
	}
	if q != nil {
		if res := strings.TrimSpace(q.Resource); res != "" {
			return res
		}
	}
	if w.AgentKey != "" {
		if m := p.Agents[w.AgentKey]; m != nil {
			if res := strings.TrimSpace(m.Resource); res != "" {
				return res
			}
		}
	}
	for _, sl := range p.ATCSlots {
		if sl.ID == w.SlotID && sl.Kind == "resource" {
			return sl.ID
		}
	}
	return ""
}

func (o *op) reconcileBlockedWaiter(p project, w *store.ATCWaiter) {
	if q := findQueueItem(p.WorkQueue, w.QueueItemID); q != nil && q.Status == "queued_slot" {
		q.Status = "blocked"
		q.UpdatedAt = o.nowAt
	}
	if w.AgentKey != "" {
		if m := p.Agents[w.AgentKey]; m != nil && m.State == "queued_slot" {
			m.State = "halted"
			m.UpdatedAt = o.nowAt
		}
	}
	if w.RelayID != "" {
		for i := range p.Relays {
			if p.Relays[i].ID == w.RelayID && p.Relays[i].Status == "waiting_slot" {
				p.Relays[i].Status = "blocked"
				p.Relays[i].LastError = "ATC 排队任务触发红灯门禁"
			}
		}
	}
}

func (o *op) resetQueuedAgent(p project, agentKey string) {
	if agentKey == "" {
		return
	}
	if m := p.Agents[agentKey]; m != nil && m.State == "queued_slot" {
		if isPlannedKey(agentKey) || m.Role == "planned" {
			m.State = "planned"
		} else {
			m.State = "active"
		}
		m.UpdatedAt = o.nowAt
	}
}

func (o *op) dropWaitersForRelays(p project, relayIDs map[string]bool) {
	if len(relayIDs) == 0 || len(p.ATCQueue) == 0 {
		return
	}
	p.ATCQueue = slices.DeleteFunc(p.ATCQueue, func(w *store.ATCWaiter) bool {
		if w == nil {
			return true
		}
		if w.RelayID != "" && relayIDs[w.RelayID] {
			o.resetQueuedAgent(p, w.AgentKey)
			return true
		}
		return false
	})
}

func (o *op) reconcileCancelledWaiter(p project, w *store.ATCWaiter) {
	if q := findQueueItem(p.WorkQueue, w.QueueItemID); q != nil && q.Status == "queued_slot" {
		q.Status = "open"
		q.UpdatedAt = o.nowAt
	}
	o.resetQueuedAgent(p, w.AgentKey)
	if w.RelayID != "" {
		for i := range p.Relays {
			if p.Relays[i].ID == w.RelayID && p.Relays[i].Status == "waiting_slot" {
				p.Relays[i].Status = "armed"
				p.Relays[i].LastError = ""
			}
		}
	}
}

// drainATCQueue scans queued ATC tasks and dispatches them in FIFO order once their required slots become available.
func (o *op) drainATCQueue(p project, auto bool) ([]string, error) {
	if len(p.ATCQueue) == 0 || p.Status != "active" {
		return nil, nil
	}
	cat := o.catalog()
	var started []string
	var remain []*store.ATCWaiter
	for _, w := range p.ATCQueue {
		if w == nil {
			continue
		}
		var q *store.QueueItem
		if w.QueueItemID != "" {
			q = findQueueItem(p.WorkQueue, w.QueueItemID)
			if q == nil || q.Status != "queued_slot" {
				continue
			}
			if !w.ForceConflict {
				if conflicts := queueConflicts(p.WorkQueue); len(conflicts[q.ID]) > 0 {
					remain = append(remain, w)
					continue
				}
			}
		}
		if w.RelayID != "" {
			idx := slices.IndexFunc(p.Relays, func(r store.RelayEdge) bool { return r.ID == w.RelayID })
			if idx < 0 || p.Relays[idx].Status != "waiting_slot" {
				o.resetQueuedAgent(p, w.AgentKey)
				continue
			}
			if isPlannedKey(w.AgentKey) && p.Agents[w.AgentKey] == nil {
				p.Relays[idx].Status = "blocked"
				p.Relays[idx].LastError = "下游预设节点不存在"
				continue
			}
		} else if isPlannedKey(w.AgentKey) && p.Agents[w.AgentKey] == nil {
			continue
		}
		res := waiterResource(p, w, q)
		if res != "" && strings.TrimSpace(w.Resource) == "" {
			w.Resource = res
		}
		machine, cwd, blocked := o.pickMachineWithATC(p, cat, w.Machine, w.Cwd, res)
		if blocked != "" {
			w.SlotID = blocked
			if w.RelayID != "" {
				for i := range p.Relays {
					if p.Relays[i].ID == w.RelayID && p.Relays[i].Status == "waiting_slot" {
						p.Relays[i].LastError = "等待 ATC 槽位释放：" + blocked
					}
				}
			}
			remain = append(remain, w)
			continue
		}
		if auto && (policy.Red(w.Title+w.Prompt) || policy.Scope(w.Title+w.Prompt) || o.level(p, "") == "red") {
			_ = o.block(p, "ATC 排队任务触发红灯："+clip(w.Title, 60), "atc:"+w.ID, "")
			o.reconcileBlockedWaiter(p, w)
			continue
		}
		spec := teamLaunchSpec{
			AgentKey:    w.AgentKey,
			QueueItemID: w.QueueItemID,
			RelayID:     w.RelayID,
			Title:       w.Title,
			Prompt:      w.Prompt,
			Machine:     machine,
			Cwd:         cwd,
			Launcher:    w.Launcher,
			Mode:        first(w.Mode, "plan"),
			Resource:    res,
			Auto:        auto,
		}
		if q != nil {
			spec.Topic = q.Topic
			spec.TargetFiles = q.TargetFiles
		} else if w.AgentKey != "" {
			if m := p.Agents[w.AgentKey]; m != nil {
				spec.Topic = m.Topic
			}
		}
		key, err := o.executeTeamLaunch(p, spec)
		if err != nil {
			remain = append(remain, w)
			continue
		}
		started = append(started, key)
		// Refresh occupancy estimates in cat with the raw session ID so both machine and resource slots reflect the new launch.
		cat.Sessions = append(cat.Sessions, syntheticSessionOption(machine, key, w.Title))
	}
	p.ATCQueue = remain
	return started, nil
}

func (o *op) releaseATCWaiter(p project, a args) (string, error) {
	id := strings.TrimSpace(a["waiter"])
	if a["cancel"] == "true" && id != "" {
		idx := slices.IndexFunc(p.ATCQueue, func(w *store.ATCWaiter) bool { return w != nil && w.ID == id })
		if idx < 0 {
			return "", errors.New("排队记录不存在")
		}
		w := p.ATCQueue[idx]
		p.ATCQueue = slices.Delete(p.ATCQueue, idx, idx+1)
		o.reconcileCancelledWaiter(p, w)
		return id, nil
	}
	started, err := o.drainATCQueue(p, false)
	if err != nil {
		return "", err
	}
	return toJSON(dto{"started": nonNil(started), "remaining": len(p.ATCQueue)}), nil
}

// ---------- Shared Work Queue ----------

type batchQueueSpec struct {
	Topic       string   `json:"topic,omitempty"`
	Title       string   `json:"title"`
	Prompt      string   `json:"prompt,omitempty"`
	TargetFiles []string `json:"target_files,omitempty"`
	Resource    string   `json:"resource,omitempty"`
	Machine     string   `json:"machine,omitempty"`
	Launcher    string   `json:"launcher,omitempty"`
	Mode        string   `json:"mode,omitempty"`
}

func (o *op) queueAdd(p project, a args) (string, error) {
	if raw := strings.TrimSpace(a["items"]); raw != "" {
		var specs []batchQueueSpec
		if err := json.Unmarshal([]byte(raw), &specs); err != nil {
			return "", errors.New("items 需为 JSON 数组，每项含 title 及可选 topic/prompt/target_files/resource")
		}
		if len(specs) == 0 || len(specs) > 30 {
			return "", errors.New("单次批量入队需在 1–30 项之间")
		}
		defaultTopic := strings.TrimSpace(a["topic"])
		createdBy := first(strings.TrimSpace(a["created_by"]), "user")
		ids := make([]string, 0, len(specs))
		for _, sp := range specs {
			title := strings.TrimSpace(sp.Title)
			if title == "" {
				return "", errors.New("队列任务标题不能为空")
			}
			item := &store.QueueItem{
				ID:          store.ID(),
				Topic:       clip(first(strings.TrimSpace(sp.Topic), defaultTopic), 80),
				Title:       clip(title, 180),
				Prompt:      clip(strings.TrimSpace(sp.Prompt), 2400),
				TargetFiles: sp.TargetFiles,
				Resource:    strings.TrimSpace(sp.Resource),
				Machine:     strings.TrimSpace(sp.Machine),
				Launcher:    strings.TrimSpace(sp.Launcher),
				Mode:        first(strings.TrimSpace(sp.Mode), "plan"),
				Status:      "open",
				CreatedBy:   createdBy,
				CreatedAt:   o.nowAt,
				UpdatedAt:   o.nowAt,
			}
			p.WorkQueue = append(p.WorkQueue, item)
			ids = append(ids, item.ID)
		}
		return toJSON(dto{"added": ids, "count": len(ids)}), nil
	}
	title := strings.TrimSpace(a["title"])
	if title == "" {
		return "", errors.New("请填写任务切片标题")
	}
	mode := first(strings.TrimSpace(a["mode"]), "plan")
	if mode != "plan" && mode != "default" {
		return "", errors.New("mode 仅支持 plan 或 default")
	}
	item := &store.QueueItem{
		ID:          store.ID(),
		Topic:       clip(strings.TrimSpace(a["topic"]), 80),
		Title:       clip(title, 180),
		Prompt:      clip(strings.TrimSpace(a["prompt"]), 2400),
		TargetFiles: split(a["target_files"]),
		Resource:    strings.TrimSpace(a["resource"]),
		Machine:     strings.TrimSpace(a["machine"]),
		Launcher:    strings.TrimSpace(a["launcher"]),
		Mode:        mode,
		Status:      "open",
		CreatedBy:   first(strings.TrimSpace(a["created_by"]), "user"),
		CreatedAt:   o.nowAt,
		UpdatedAt:   o.nowAt,
	}
	p.WorkQueue = append(p.WorkQueue, item)
	return item.ID, nil
}

// queueClaim claims 1 or up to N (batch) non-conflicting open items from the shared work queue and launches agents according to idle machines and ATC concurrency slots.
func (o *op) queueClaim(p project, a args) (string, error) {
	if p.Status != "active" {
		return "", errors.New("仅活跃项目可认领共享队列任务")
	}
	targetID := strings.TrimSpace(a["item"])
	batch := 1
	if raw := strings.TrimSpace(a["batch"]); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 8 {
			return "", errors.New("batch 需为 1–8 之间的整数")
		}
		batch = n
	}
	cat := o.catalog()
	claimed, queued, skipped := []dto{}, []dto{}, []dto{}
	count := 0
	for _, item := range p.WorkQueue {
		if item == nil {
			continue
		}
		if targetID != "" && item.ID != targetID {
			continue
		}
		if item.Status != "open" {
			if targetID != "" {
				return "", errors.New("该队列项已被认领或已完成")
			}
			continue
		}
		conflicts := queueConflicts(p.WorkQueue)
		if len(conflicts[item.ID]) > 0 && a["force"] != "true" {
			skipped = append(skipped, dto{"id": item.ID, "title": item.Title, "reason": "目标文件与在跑任务冲突：" + strings.Join(conflicts[item.ID], "、")})
			if targetID != "" {
				return "", errors.New("目标文件与在跑任务存在写入冲突（" + strings.Join(conflicts[item.ID], "、") + "），请错开或明确忽略冲突")
			}
			continue
		}
		if policy.Red(item.Title+item.Prompt) || policy.Scope(item.Title+item.Prompt) || o.level(p, "") == "red" {
			_ = o.block(p, "共享队列任务触发红灯："+item.Title, "queue:"+item.ID, "")
			item.Status = "blocked"
			item.UpdatedAt = o.nowAt
			skipped = append(skipped, dto{"id": item.ID, "title": item.Title, "reason": "红灯拦截，已移入批奏折"})
			if targetID != "" {
				return "", errors.New("红灯拦截，已放入待拍板区")
			}
			continue
		}
		reqMachine := first(strings.TrimSpace(a["machine"]), item.Machine)
		reqCwd := strings.TrimSpace(a["cwd"])
		reqLauncher := first(strings.TrimSpace(a["launcher"]), item.Launcher)
		reqMode := first(strings.TrimSpace(a["mode"]), item.Mode, "plan")
		machine, cwd, blockedSlot := o.pickMachineWithATC(p, cat, reqMachine, reqCwd, item.Resource)
		if blockedSlot != "" {
			wid := o.enqueueATC(p, &store.ATCWaiter{
				SlotID:        blockedSlot,
				QueueItemID:   item.ID,
				Resource:      item.Resource,
				ForceConflict: a["force"] == "true",
				Title:         item.Title,
				Machine:       reqMachine,
				Launcher:      reqLauncher,
				Mode:          reqMode,
				Cwd:           waiterCwd(reqMachine, reqCwd, cwd),
				Prompt:        item.Prompt,
			})
			item.Status = "queued_slot"
			item.UpdatedAt = o.nowAt
			queued = append(queued, dto{"id": item.ID, "title": item.Title, "slot": blockedSlot, "waiter": wid})
			count++
			if count >= batch {
				break
			}
			continue
		}
		key, err := o.executeTeamLaunch(p, teamLaunchSpec{
			QueueItemID: item.ID,
			Topic:       item.Topic,
			Title:       item.Title,
			Prompt:      item.Prompt,
			Machine:     machine,
			Cwd:         cwd,
			Launcher:    reqLauncher,
			Mode:        reqMode,
			Resource:    item.Resource,
			TargetFiles: item.TargetFiles,
		})
		if err != nil {
			if targetID != "" {
				return "", err
			}
			skipped = append(skipped, dto{"id": item.ID, "title": item.Title, "reason": err.Error()})
			continue
		}
		item.Status = "claimed"
		item.ClaimedBy = key
		item.UpdatedAt = o.nowAt
		claimed = append(claimed, dto{"id": item.ID, "title": item.Title, "agent": key, "machine": machine})
		cat.Sessions = append(cat.Sessions, syntheticSessionOption(machine, key, item.Title))
		count++
		if count >= batch {
			break
		}
	}
	if len(claimed) == 0 && len(queued) == 0 {
		if targetID != "" {
			return "", errors.New("未找到指定的队列任务")
		}
		if len(skipped) > 0 {
			return toJSON(dto{"claimed": claimed, "queued": queued, "skipped": skipped}), nil
		}
		return "", errors.New("共享队列暂无可认领的开放任务")
	}
	return toJSON(dto{"claimed": claimed, "queued": queued, "skipped": skipped}), nil
}

func (o *op) queueComplete(p project, a args) (string, error) {
	id := strings.TrimSpace(a["item"])
	for _, q := range p.WorkQueue {
		if q != nil && q.ID == id {
			q.Status = "done"
			if out := strings.TrimSpace(a["output"]); out != "" {
				q.Output = clip(out, 1600)
			}
			q.UpdatedAt = o.nowAt
			p.ATCQueue = slices.DeleteFunc(p.ATCQueue, func(w *store.ATCWaiter) bool { return w != nil && w.QueueItemID == id })
			return q.ID, nil
		}
	}
	return "", errors.New("队列项不存在")
}

func (o *op) queueDelete(p project, a args) (string, error) {
	id := strings.TrimSpace(a["item"])
	idx := slices.IndexFunc(p.WorkQueue, func(q *store.QueueItem) bool { return q != nil && q.ID == id })
	if idx < 0 {
		return "", errors.New("队列项不存在")
	}
	p.WorkQueue = slices.Delete(p.WorkQueue, idx, idx+1)
	p.ATCQueue = slices.DeleteFunc(p.ATCQueue, func(w *store.ATCWaiter) bool { return w != nil && w.QueueItemID == id })
	return id, nil
}
