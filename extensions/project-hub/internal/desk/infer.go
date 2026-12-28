package desk

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/policy"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

// 0.9.0 relation vocabulary: concise noun definitions for verified causal and semantically inferred links.
var (
	causalRelationNouns = []string{
		"前置阻塞", "前置解锁", "方案落地", "拆解执行", "缺陷返工", "接力续跑", "互查复核", "合并收口",
	}
	inferredRelationNouns = []string{
		"结论触发", "验证支撑", "路线转向", "口径更正", "范围扩充", "同题延续",
	}
	validEdgeRelations = []string{
		"blocks", "spawns", "rework", "handoff", "review", "note_ref", "context", "timeline",
	}
)

func normalizeStrength(strength, relation string) string {
	s := strings.ToLower(strings.TrimSpace(strength))
	if s == "causal" || s == "inferred" {
		return s
	}
	switch strings.ToLower(strings.TrimSpace(relation)) {
	case "blocks", "spawns", "rework", "handoff", "review":
		return "causal"
	default:
		return "inferred"
	}
}

func normalizeRelation(relation, strength, kind string) string {
	r := strings.ToLower(strings.TrimSpace(relation))
	if slices.Contains(validEdgeRelations, r) {
		return r
	}
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "depends":
		return "blocks"
	case "part_of":
		return "spawns"
	case "relay", "handoff":
		return "handoff"
	case "review", "review_gate":
		return "review"
	}
	if strings.ToLower(strings.TrimSpace(strength)) == "causal" {
		return "spawns"
	}
	return "context"
}

func kindForRelation(relation, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(relation)) {
	case "blocks":
		return "depends"
	case "spawns":
		return "derive"
	case "rework", "handoff":
		return "handoff"
	case "review":
		return "review"
	case "note_ref":
		return "handoff"
	default:
		if fallback != "" {
			return fallback
		}
		return "derive"
	}
}

func defaultEdgeNoun(strength, relation, status string) string {
	if strength == "causal" {
		switch relation {
		case "blocks":
			if status == "blocking" {
				return "前置阻塞"
			}
			return "前置解锁"
		case "spawns":
			return "拆解执行"
		case "rework":
			return "缺陷返工"
		case "handoff":
			return "接力续跑"
		case "review":
			return "互查复核"
		default:
			return "方案落地"
		}
	}
	switch relation {
	case "note_ref":
		return "结论触发"
	case "timeline":
		return "同题延续"
	default:
		return "同题延续"
	}
}

func defaultEdgeBasis(strength, relation string) string {
	if strength == "causal" {
		switch relation {
		case "blocks":
			return "受原生前置依赖约束"
		case "spawns":
			return "由上游任务拆解或直接派生"
		case "rework":
			return "上次执行失败、中断或打回后返工重做"
		case "handoff":
			return "按任务接续或显式管道正式交接"
		case "review":
			return "独立互查复核门控"
		default:
			return "已明确标注的强因果依赖"
		}
	}
	switch relation {
	case "note_ref":
		return "按备注文本提及关联"
	case "timeline":
		return "按同主题演进脉络推断"
	default:
		return "上下文关联，可由主管补标因果依据"
	}
}

func relationForInferredNoun(noun string) string {
	switch noun {
	case "结论触发", "验证支撑", "路线转向", "口径更正", "范围扩充":
		return "context"
	case "同题延续":
		return "timeline"
	default:
		return "context"
	}
}

// inferProjectRelations runs lightweight incremental relation inference and persists results on events (agent.finished / todo.changed) or user-triggered layout organization,
// targeting only blank nodes that still lack semantic relations.
// Never call inside pulse, and never overwrite existing strong causal edges or manual/leader annotations.
func (o *op) inferProjectRelations(p project, maxNodes int, budget time.Duration) (int, error) {
	if p.Project == nil || p.Status != "active" {
		return 0, nil
	}
	if maxNodes <= 0 {
		maxNodes = 4
	}
	if budget <= 0 {
		budget = 3500 * time.Millisecond
	}
	deadline := time.Now().Add(budget)
	if err := o.load(); err != nil {
		return 0, nil
	}
	cat := o.summaryCatalog()
	tv := o.buildTeamView(p, cat)
	if len(tv.Agents) < 2 {
		return 0, nil
	}

	nodeByKey := map[string]TeamAgentNode{}
	for _, n := range tv.Agents {
		if n.Role == "coordinator" {
			continue
		}
		nodeByKey[n.Key] = n
	}

	// Collect existing strong causal incoming edges and explicit semantic annotations to protect them from being overwritten.
	hasCausalIn := map[string]bool{}
	hasExplicitSemantic := map[string]bool{}
	hasAutoInferred := map[string]bool{}
	adj := map[string][]string{}
	for _, e := range tv.Edges {
		adj[e.From] = append(adj[e.From], e.To)
		if e.Strength == "causal" {
			hasCausalIn[e.To] = true
		}
	}
	for k, m := range p.Agents {
		if m == nil {
			continue
		}
		if m.ParentKey != "" && (m.EdgeStrength == "causal" || m.EdgeLabel != "") {
			hasExplicitSemantic[k] = true
		}
		for _, lk := range m.Links {
			if lk.From == "" || lk.From == k {
				continue
			}
			if !lk.Auto {
				hasExplicitSemantic[k] = true
			} else if lk.Label != "" {
				hasAutoInferred[k] = true
			}
		}
	}

	wouldCycle := func(from, to string) bool {
		if from == to {
			return true
		}
		seen := map[string]bool{to: true}
		q := []string{to}
		for len(q) > 0 {
			cur := q[0]
			q = q[1:]
			for _, nxt := range adj[cur] {
				if nxt == from {
					return true
				}
				if !seen[nxt] {
					seen[nxt] = true
					q = append(q, nxt)
				}
			}
		}
		return false
	}

	// Select inference candidates: real session nodes (non-read_only) with no strong causal incoming edge, no manual annotation, and no persisted auto-inference.
	// Also include nodes with only a legacy bare parent_key (missing EdgeLabel / EdgeStrength) to backfill a specific relation noun and basis.
	type inferTarget struct {
		node        TeamAgentNode
		bareParent  string
		candidates  []TeamAgentNode
		fingerprint string
	}
	allSorted := slices.Clone(tv.Agents)
	slices.SortFunc(allSorted, func(a, b TeamAgentNode) int {
		return cmp.Or(cmp.Compare(b.SortTS, a.SortTS), strings.Compare(a.Key, b.Key))
	})

	var targets []inferTarget
	for _, n := range allSorted {
		if len(targets) >= maxNodes {
			break
		}
		if n.Role == "coordinator" || n.ReadOnly || n.Planned {
			continue
		}
		if hasCausalIn[n.Key] || hasExplicitSemantic[n.Key] || hasAutoInferred[n.Key] {
			continue
		}
		bareParent := ""
		if m := p.Agents[n.Key]; m != nil && m.ParentKey != "" && m.EdgeLabel == "" && m.EdgeStrength == "" {
			if _, ok := nodeByKey[m.ParentKey]; ok && m.ParentKey != n.Key {
				bareParent = m.ParentKey
			}
		}
		var cands []TeamAgentNode
		if bareParent != "" {
			cands = []TeamAgentNode{nodeByKey[bareParent]}
		} else {
			for _, c := range allSorted {
				if c.Key == n.Key || c.Role == "coordinator" {
					continue
				}
				if c.SortTS > n.SortTS {
					continue
				}
				if wouldCycle(c.Key, n.Key) {
					continue
				}
				cands = append(cands, c)
				if len(cands) >= 12 {
					break
				}
			}
		}
		if len(cands) == 0 {
			continue
		}
		candKeys := make([]string, 0, len(cands))
		for _, c := range cands {
			candKeys = append(candKeys, c.Key+":"+clip(c.Title, 40))
		}
		fp := store.Hash("infer-v1", n.Key, n.Title, clip(n.LastReply, 120), n.Topic, bareParent, candKeys)
		receiptKey := "infer:" + p.ID + ":" + n.Key
		if o.state.Receipts[receiptKey] == fp {
			continue
		}
		targets = append(targets, inferTarget{
			node:        n,
			bareParent:  bareParent,
			candidates:  cands,
			fingerprint: fp,
		})
	}
	if len(targets) == 0 {
		return 0, nil
	}

	type inferredPick struct {
		From  string `json:"from"`
		To    string `json:"to"`
		Label string `json:"label"`
		Basis string `json:"basis"`
	}
	picked := map[string]inferredPick{}

	// Track 1: when Hub models are enabled and budget permits, infer relations in a single batched lightweight model call.
	if o.config.AI && time.Until(deadline) >= 1500*time.Millisecond {
		type promptNode struct {
			Key     string `json:"key"`
			Title   string `json:"title"`
			State   string `json:"state"`
			Topic   string `json:"topic,omitempty"`
			Cwd     string `json:"cwd,omitempty"`
			Summary string `json:"summary,omitempty"`
			SortTS  int64  `json:"sort_ts"`
		}
		toPromptNode := func(n TeamAgentNode) promptNode {
			return promptNode{
				Key:     n.Key,
				Title:   clip(n.Title, 80),
				State:   n.State,
				Topic:   clip(n.Topic, 40),
				Cwd:     clip(n.Cwd, 80),
				Summary: oneLine(first(n.AcceptNote, n.LastReply), 120),
				SortTS:  n.SortTS,
			}
		}
		candPoolMap := map[string]promptNode{}
		targetPayload := make([]map[string]any, 0, len(targets))
		validTarget := map[string]map[string]bool{}
		for _, tg := range targets {
			allowedFrom := map[string]bool{}
			cKeys := make([]string, 0, len(tg.candidates))
			for _, c := range tg.candidates {
				allowedFrom[c.Key] = true
				cKeys = append(cKeys, c.Key)
				candPoolMap[c.Key] = toPromptNode(c)
			}
			validTarget[tg.node.Key] = allowedFrom
			targetPayload = append(targetPayload, map[string]any{
				"node":       toPromptNode(tg.node),
				"candidates": cKeys,
			})
		}
		sysPrompt := fmt.Sprintf(
			"你是项目演进关系分析器。根据目标节点和早于它的候选上游节点，判断是否存在清晰的业务演进关联。"+
				"只返回 JSON 数组，每项格式 {\"to\":\"目标key\",\"from\":\"上游key\",\"label\":\"短名词\",\"basis\":\"一句<=36字中文依据\"}。"+
				"label 必须严格选自：%s。若无明确业务关联则不要输出该目标，严禁强行连边。",
			strings.Join(inferredRelationNouns, "、"),
		)
		payload := toJSON(map[string]any{
			"project":    p.Name,
			"targets":    targetPayload,
			"candidates": candPoolMap,
		})
		timeout := min(3*time.Second, time.Until(deadline))
		if raw := o.completeBounded(sysPrompt, payload, 500, timeout); raw != "" {
			raw = extractJSONArray(raw)
			var parsed []inferredPick
			if json.Unmarshal([]byte(raw), &parsed) == nil {
				for _, item := range parsed {
					item.From = strings.TrimSpace(item.From)
					item.To = strings.TrimSpace(item.To)
					item.Label = strings.TrimSpace(item.Label)
					item.Basis = clip(singleLine(item.Basis), 160)
					if !validTarget[item.To][item.From] || item.From == item.To {
						continue
					}
					if !slices.Contains(inferredRelationNouns, item.Label) || item.Basis == "" {
						continue
					}
					if wouldCycle(item.From, item.To) {
						continue
					}
					if _, exists := picked[item.To]; !exists {
						picked[item.To] = item
					}
				}
			}
		}
	}

	// Track 2: deterministic rule fallback (when no model is available, timed out, or missed nodes; never force spurious edges).
	for _, tg := range targets {
		if time.Now().After(deadline) {
			break
		}
		if _, ok := picked[tg.node.Key]; ok {
			continue
		}
		if rulePick, ok := inferByRules(tg.node, tg.candidates, tg.bareParent != ""); ok && !wouldCycle(rulePick.From, tg.node.Key) {
			picked[tg.node.Key] = inferredPick{
				From:  rulePick.From,
				To:    tg.node.Key,
				Label: rulePick.Label,
				Basis: rulePick.Basis,
			}
		}
	}

	// Persist back to state.json and record deduplication fingerprints.
	agents := ensureAgentsMap(p)
	inferredCount := 0
	for _, tg := range targets {
		receiptKey := "infer:" + p.ID + ":" + tg.node.Key
		o.state.Receipts[receiptKey] = tg.fingerprint
		pick, ok := picked[tg.node.Key]
		if !ok {
			continue
		}
		if wouldCycle(pick.From, tg.node.Key) {
			continue
		}
		m := agents[tg.node.Key]
		if m == nil {
			m = &store.AgentMeta{
				Key:     tg.node.Key,
				Machine: tg.node.Machine,
				Session: tg.node.Session,
				Role:    first(tg.node.Role, "worker"),
			}
			agents[tg.node.Key] = m
		}
		rel := relationForInferredNoun(pick.Label)
		if tg.bareParent != "" && m.ParentKey == pick.From && m.EdgeLabel == "" && m.EdgeStrength == "" {
			m.EdgeStrength = "inferred"
			m.EdgeRelation = rel
			m.EdgeLabel = pick.Label
			m.EdgeBasis = pick.Basis
		} else {
			exists := false
			for _, lk := range m.Links {
				if lk.From == pick.From {
					exists = true
					break
				}
			}
			if !exists {
				m.Links = append(m.Links, store.AgentLink{
					From:     pick.From,
					Strength: "inferred",
					Relation: rel,
					Label:    pick.Label,
					Basis:    pick.Basis,
					Auto:     true,
				})
			}
		}
		m.LayoutUpdatedAt = o.nowAt
		adj[pick.From] = append(adj[pick.From], tg.node.Key)
		inferredCount++
	}
	return inferredCount, nil
}

func extractJSONArray(raw string) string {
	s := strings.TrimSpace(raw)
	if start := strings.Index(s, "["); start >= 0 {
		if end := strings.LastIndex(s, "]"); end > start {
			return s[start : end+1]
		}
	}
	return s
}

type ruleRelation struct {
	From  string
	Label string
	Basis string
}

func inferByRules(target TeamAgentNode, candidates []TeamAgentNode, forceForBareParent bool) (ruleRelation, bool) {
	tText := strings.TrimSpace(target.Title + " " + oneLine(first(target.AcceptNote, target.LastReply), 180) + " " + target.Topic)
	tTokens := extractDomainTokens(tText)

	bestScore := 0
	var bestCand *TeamAgentNode
	var bestShared []string

	for i := range candidates {
		c := &candidates[i]
		cText := strings.TrimSpace(c.Title + " " + oneLine(first(c.AcceptNote, c.LastReply), 180) + " " + c.Topic)
		cTokens := extractDomainTokens(cText)
		var shared []string
		for tok := range tTokens {
			if cTokens[tok] {
				shared = append(shared, tok)
			}
		}
		slices.Sort(shared)
		score := len(shared) * 3
		if target.Topic != "" && c.Topic != "" && strings.EqualFold(target.Topic, c.Topic) {
			score += 5
		}
		sameDir := target.Cwd != "" && c.Cwd != "" && target.Cwd == c.Cwd
		gapSec := target.SortTS - c.SortTS
		if sameDir && gapSec >= 0 && gapSec <= 12*3600 && len(shared) > 0 {
			score += 2
		}
		if sameDir && gapSec >= 0 && gapSec <= 4*3600 && hasDirectionalCue(c.Title, target.Title) {
			score += 4
		}
		if forceForBareParent && score < 3 {
			score = 3
		}
		if score > bestScore || (score == bestScore && score > 0 && bestCand != nil && c.SortTS > bestCand.SortTS) {
			bestScore = score
			bestCand = c
			bestShared = shared
		}
	}

	if bestCand == nil || (!forceForBareParent && bestScore < 4) {
		return ruleRelation{}, false
	}

	label, basis := classifyInferredRelation(*bestCand, target, bestShared)
	return ruleRelation{From: bestCand.Key, Label: label, Basis: basis}, true
}

func hasDirectionalCue(prevTitle, nextTitle string) bool {
	prevIsDesign := policy.Has(prevTitle, "调研", "分析", "排查", "设计", "方案", "诊断", "评估", "梳理", "计划")
	nextIsFollow := policy.Has(nextTitle, "实现", "落地", "改造", "修复", "测试", "验证", "压测", "自验", "重构", "迁移", "补充", "优化")
	return prevIsDesign && nextIsFollow
}

func classifyInferredRelation(prev, cur TeamAgentNode, shared []string) (string, string) {
	curText := cur.Title + " " + oneLine(cur.LastReply, 140)
	prevTitle := clip(first(prev.Title, prev.Key), 28)
	sharedHint := ""
	if len(shared) > 0 {
		sharedHint = "（共涉：" + strings.Join(shared[:min(3, len(shared))], "/") + "）"
	}

	switch {
	case policy.Has(curText, "口径", "纠偏", "更正", "纠正", "修正", "对齐口径", "改写口径") ||
		((prev.State == "error" || prev.State == "rejected" || prev.State == "halted") && policy.Has(curText, "修复", "重试", "重做", "补修")):
		return "口径更正", clip(fmt.Sprintf("基于「%s」的结果进行口径更正或问题修正%s", prevTitle, sharedHint), 120)
	case policy.Has(curText, "测试", "验证", "压测", "基准", "验收", "自验", "核对", "benchmark", "单测", "回归"):
		return "验证支撑", clip(fmt.Sprintf("为「%s」补充测试验证与数据支撑%s", prevTitle, sharedHint), 120)
	case policy.Has(curText, "转向", "改用", "重构", "切换方案", "替代方案", "路线调整", "迁移"):
		return "路线转向", clip(fmt.Sprintf("在「%s」基础上调整技术路线或实施方案%s", prevTitle, sharedHint), 120)
	case policy.Has(curText, "扩展", "扩充", "二期", "新增", "补充能力", "接入", "增强"):
		return "范围扩充", clip(fmt.Sprintf("基于「%s」扩展新能力或覆盖范围%s", prevTitle, sharedHint), 120)
	case policy.Has(prev.Title, "调研", "分析", "排查", "设计", "方案", "诊断", "评审", "结论"):
		return "结论触发", clip(fmt.Sprintf("由「%s」的分析或方案结论触发后续推进%s", prevTitle, sharedHint), 120)
	default:
		return "同题延续", clip(fmt.Sprintf("与「%s」围绕同一主题持续推进%s", prevTitle, sharedHint), 120)
	}
}

var domainStopwords = map[string]bool{
	"任务": true, "会话": true, "项目": true, "工作": true, "处理": true, "进行": true, "完成": true,
	"问题": true, "需要": true, "确认": true, "查看": true, "已经": true, "目前": true, "可以": true,
	"一个": true, "这个": true, "那个": true, "相关": true, "支持": true, "优化": true, "更新": true,
	"task": true, "todo": true, "test": true, "fix": true, "feat": true, "update": true,
	"session": true, "agent": true, "project": true, "worker": true, "plan": true,
}

func extractDomainTokens(text string) map[string]bool {
	out := map[string]bool{}
	lower := strings.ToLower(text)
	// Extract English/alphanumeric content tokens (length >= 3).
	var asciiBuf strings.Builder
	flushASCII := func() {
		if asciiBuf.Len() >= 3 {
			w := asciiBuf.String()
			if !domainStopwords[w] {
				out[w] = true
			}
		}
		asciiBuf.Reset()
	}
	// Extract contiguous CJK segments and build 2-grams.
	var hanRunes []rune
	flushHan := func() {
		if len(hanRunes) >= 2 {
			for i := 0; i+2 <= len(hanRunes); i++ {
				g := string(hanRunes[i : i+2])
				if !domainStopwords[g] {
					out[g] = true
				}
			}
		}
		hanRunes = hanRunes[:0]
	}
	for _, r := range lower {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-':
			flushHan()
			asciiBuf.WriteRune(r)
		case unicode.Is(unicode.Han, r):
			flushASCII()
			hanRunes = append(hanRunes, r)
		default:
			flushASCII()
			flushHan()
		}
	}
	flushASCII()
	flushHan()
	return out
}
