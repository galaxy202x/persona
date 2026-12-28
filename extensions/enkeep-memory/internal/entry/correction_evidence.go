package entry

import (
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Shared verifiable direct user correction cues and multi-target supersession
// helpers consumed consistently across curation, ledger resolution, exports,
// standing compilation, and recall.
var (
	directCorrectionCueENRe = regexp.MustCompile(`(?i)` +
		`(?:^|[,;:!?]\s+|\bplease\s+|\byou\s+)(?:stop\s+[\w-]+ing|don't|do\s+not|never|must\s+not|mustn't|should\s+not|shouldn't)\b` +
		`|\bno,\s+(?:use|do|don't|do\s+not|never|always|switch|change|stop|keep|verify|check|confirm|run)\b` +
		`|\buse\s+[^.,!?\n]{1,32},\s*not\s+` +
		`|\b(?:instead\s+of|no\s+longer|` +
		`from\s+now\s+on|going\s+forward|next\s+time|i\s+(?:already\s+)?told\s+you|` +
		`switch(?:ed|ing)?\s+(?:from\s+[^.!?\n]{1,32}\s+)?to|` +
		`chang(?:e|ed|ing)\s+(?:it\s+|this\s+|that\s+|the\s+(?:rule|default|setting|policy|workflow|behavior)\s+)?to|` +
		`replac(?:e|ed|ing)\s+[^.!?\n]{1,32}\s+with|` +
		`(?:use|always|check|verify|confirm|run|do)\s+[^.!?\n]{1,40}\s+instead|` +
		`that'?s\s+wrong|that\s+is\s+not\s+right|(?:that|this|it|your\s+\w+)\s+is\s+wrong|got\s+(?:it|that)\s+wrong|` +
		`(?:that'?s|this\s+is|it'?s|you\s+are)\s+incorrect|my\s+mistake|you\s+misunderstood|misread|` +
		`let'?s\s+go\s+with|remember\s+(?:this|from\s+now\s+on)|` +
		`override\s+(?:the\s+|that\s+|old\s+|previous\s+|default\s+)?(?:rule|preference|setting|policy|behavior|choice)|supersede)\b` +
		`|\bcorrection\s*:` +
		`|\bnot\s+[^.,!?\n]{1,32}[,;]\s*(?:but\s+(?:use|do|switch|change|keep|run|verify|check|confirm|always|never)|use|do|switch|change|keep|run|verify|check|confirm)\b` +
		`|\bactually,?\s+(?:i\s+(?:am\s+now|switched|changed|moved|use|prefer|no\s+longer)|it'?s\s+not|use|switch|change|don't|do\s+not|never|always|not)\b`)

	directCorrectionENFalsePosRe = regexp.MustCompile(`(?i)^\s*(?:don't\s+worry(?:\s+about\s+(?:it|that|this))?|never\s+mind)[\s.!?,]*$`)

	directCorrectionCueZHRe = regexp.MustCompile(
		`不是说|(?:我|之前|早就|已经|刚才)说过|说了.{0,6}(?:遍|次)|又(?:来这套|犯|这样|问|跳过|直接|改回|忘了|搞错)|别再|不要再|为什么还|怎么还|怎么又|第[二三四五六]遍|` +
			`以后(?:都|一律|别|不要|改|换|必须|务必|只|先|直接)|一律|直接(?:做|干|往下)|别(?:问|来问)我|不用问|` +
			`搞错|(?:^|[^不])错了|弄错|理解错|记错|写错|说错|判断错|(?:^|[，,。；;！!\s])(?:不对|这不对|理解不对|方向不对)(?:[，,。！!\s]|$)|更正|纠正|修正|` +
			`不要这样|下次(?:直接|别|不要|改|换|必须|务必)|请改成|注意不要|` +
			`改成|改为|换成|改回|换回|切换到|切到|调整为|变更为|替换成|替换为|改用|换用|` +
			`不再用|不要用|别用|取消(?:之前|原来|原有|这条|那个|默认|自动)|撤销(?:之前|原来|这条|那个)|废除|作废|` +
			`不再(?:使用|采用|用|执行|跳过|自动|默认|保留|需要|这样|担任|在|住)|严禁|禁止|(?:^|[，,。；;！!\s])不得(?:再|随意|擅自|直接|跳过|覆盖|推送|修改|删除)|切勿|` +
			`从(?:今天|现在)起|就按(?:这个|这样|此)定|就这么定|定下来|设为|设定为|记住(?:以后|下次)|统一用|默认用|` +
			`(?:^|[^是])(?:不是|并非|再也不是|已经不是)[^。！？!?\n]{0,24}(?:而是|现在是|目前是|如今是|其实是|改成|改为|换成)`)

	nonDirectRelayMarkRe = regexp.MustCompile(`(?i)` +
		`\[转达原话\]|\[代发\]|【代发】|` +
		`\[conversation_send\]|\bconversation_send\b.{0,32}(?:转发|发送|发给|同步|通知|转交|forward|relay)|` +
		`\[a2a_send\]|\[supervisor[-_ ]?(?:forward|relay|patrol|handoff)\]|\[heartbeat\]|\[scheduled\]|` +
		`【(?:主管转发|主管同步|主管转交|定时巡检|巡检通报|自动巡检|心跳巡检)】|` +
		`(?:主管转达|主对话转达|经主对话转|（转自主管|主管间转发|来自[^。\n]{0,16}主管转发|由[^。\n]{0,16}主管通过\s*conversation_send\s*转发)|` +
		`\b(?:relayed\s+by\s+the\s+supervisor|relayed\s+from\s+the\s+assistant|forwarded\s+from\s+(?:another\s+)?supervisor|heartbeat\s+(?:check|ping|patrol)|cron\s+job)\b|` +
		`<persona-context|<jarvis-context|<cross-session-message|\[cross-session|<task-notification|<pasted_content|\[粘贴材料|persona\s+task\s+handoffs:|` +
		`心跳巡检触发|定时任务触发|` +
		`用户(?:之前|已经|刚才|本人)?(?:要求|让|希望|交代|说过|同意|授权|吩咐)(?:了)?你|` +
		`按用户(?:的)?(?:要求|交代|意思|指示)|替用户|代用户|以用户(?:的)?名义|用户本人(?:要求|说|同意|决定)|` +
		`\b(?:the\s+user\s+(?:asked|told|wants|wanted|instructed|requested)\s+(?:you|me|us)|per\s+the\s+user'?s\s+(?:request|instructions?|preference)|on\s+behalf\s+of\s+the\s+user)\b|` +
		`🤖\s*generated|generated\s+with\s+\[?(?:claude\s+code|codex|cursor|copilot|aider|gemini)|` +
		`co\x2dauthored\x2dby:[^\n]*(?:claude|anthropic|codex|openai|copilot|cursor|gemini|\[bot\]|noreply@)|` +
		`(?:generated|drafted|written|posted)\s+by\s+(?:claude|codex|copilot|an?\s+(?:ai|agent))|` +
		`由\s?(?:claude|codex|ai|agent|助手)\s?(?:代写|生成|撰写|起草)|（?ai\s?代写）?`)

	bareAgreementQuoteRe = regexp.MustCompile(`(?i)^[\s,，.。!！?？~～]*(?:(?:好|好的|好滴|好嘞|好吧|行|行吧|可以|对|对的|对对|是|是的|嗯+|恩+|哦+|收到|同意|赞|没问题|就这样|就这么办|ok|okay|okk|lgtm|yes|yep|sure|thanks|谢谢|多谢)[\s,，.。!！?？~～]*)+$`)

	automatedSpeakerNameRe = regexp.MustCompile(`(?i)(?:\bbot(?:[_0-9-]|\b)|bot\b)|\b(?:assistant|system|agent|cron|scheduler|alert|alarm|notif|noreply|no-reply|digest|webhook)\b|oncall assistant|机器人|助手|小秘书|通知|推送|播报|报警|告警|系统`)
)

// HasDirectCorrectionCue reports whether text contains verifiable direct user
// correction, override, or explicit contrast wording (never trusting model
// labels alone). Ordinary statements and preferences return false.
func HasDirectCorrectionCue(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" || IsRelayedOrNonDirectQuote(t) || directCorrectionENFalsePosRe.MatchString(t) {
		return false
	}
	return directCorrectionCueZHRe.MatchString(t) || directCorrectionCueENRe.MatchString(t)
}

// IsRelayedOrNonDirectQuote reports whether text carries a relay prefix,
// supervisor-forward/heartbeat/paste/cron envelope, third-person relay framing,
// AI draft marker, or bare agreement with no substantive correction.
func IsRelayedOrNonDirectQuote(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" {
		return true
	}
	return nonDirectRelayMarkRe.MatchString(t) || bareAgreementQuoteRe.MatchString(t)
}

// IsNonOwnerOrUnverifiedSpeaker reports whether a per-message speaker label
// denotes a non-owner, automated sender, assistant/agent draft, pasted material,
// or an unresolved channel speaker (aligned with per-message speaker provenance).
func IsNonOwnerOrUnverifiedSpeaker(speaker string) bool {
	s := strings.TrimSpace(speaker)
	if s == "" || s == "我" {
		return false
	}
	switch strings.ToLower(s) {
	case "persona", "测试提示", "其他会话", "来源待核", "我·代写", "助手", "粘贴材料", "转达待核",
		"代理", "执行", "agent", "assistant", "system", "工作", "卡片", "结局", "待办", "决定", "台账":
		return true
	}
	return automatedSpeakerNameRe.MatchString(s)
}

// IsDirectUserCorrectionEvidence reports whether a persisted evidence row plus
// its resolved quote constitute verifiable direct user correction evidence.
// Callers with a store should call IsDirectUserCorrectionEvidenceResolved with
// quoteResolved=true so a redacted empty quote never falls back to inline ev.Quote.
func IsDirectUserCorrectionEvidence(ev Evidence, hint SessionQuoteHint, quote string) bool {
	return IsDirectUserCorrectionEvidenceResolved(ev, hint, quote, false)
}

// IsDirectUserCorrectionEvidenceResolved checks verifiable direct user
// correction evidence with explicit redaction-safe quote resolution:
//   - per-message owner provenance: WhoSelf + Role="user", non-owner/unverified
//     speaker excluded, not reported, not offline history replay (EraHistory),
//     not ASR recording (including persisted Ch==ChannelASR), not S6/seed/tools/ledger;
//   - strict direct-owner session provenance (ClassifyOwnerQuote ProfileStrict
//     == OwnerQuoteDirect) with no untrusted/dispatched/scheduled/meta_dev class;
//   - clean direct channel (ChannelCorrect or ChannelTyped);
//   - verifiable non-relayed correction cue in quote (fail-closed on empty,
//     redacted, or ordinary statement quotes even if Authority was previously C1).
func IsDirectUserCorrectionEvidenceResolved(ev Evidence, hint SessionQuoteHint, quote string, quoteResolved bool) bool {
	if ev.Who != WhoSelf || !strings.EqualFold(strings.TrimSpace(ev.Role), evidenceRoleUser) {
		return false
	}
	if IsNonOwnerOrUnverifiedSpeaker(ev.Speaker) {
		return false
	}
	if ev.Reported || strings.EqualFold(strings.TrimSpace(ev.Era), EraHistory) {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(string(ev.Ch)), string(ChannelASR)) {
		return false
	}
	src := strings.TrimSpace(ev.Source)
	ref := strings.TrimSpace(ev.Ref)
	refLower := strings.ToLower(ref)
	if src == SrcRecording || src == SrcMemory || src == SrcTools || src == SrcLedger ||
		strings.EqualFold(src, "seed") ||
		strings.HasPrefix(refLower, "recordings/") ||
		strings.HasPrefix(refLower, "memory/") ||
		strings.HasPrefix(refLower, "segments/") ||
		strings.HasPrefix(refLower, "ledger/") ||
		strings.HasPrefix(refLower, "cron/") ||
		strings.HasPrefix(refLower, "scheduled/") ||
		strings.HasPrefix(refLower, "seed") {
		return false
	}
	if ev.SessionClass.IsUntrusted() || hint.SessionClass.IsUntrusted() {
		return false
	}
	if ClassifyOwnerQuote(ev, hint, ProfileStrict) != OwnerQuoteDirect {
		return false
	}
	ch := ChannelOfWithHint(ev, UnitMeta{}, hint)
	if ch != ChannelCorrect && ch != ChannelTyped {
		return false
	}
	q := strings.TrimSpace(quote)
	if !quoteResolved && q == "" {
		q = strings.TrimSpace(ev.Quote)
	}
	return HasDirectCorrectionCue(q)
}

// AllSupersededRuleIDs returns the canonical sorted, deduplicated set of rule
// IDs superseded by r across both the legacy single pointer SupersedesRuleID
// and the multi-target SupersedesRuleIDs slice, excluding empty and self IDs.
func (r ResidentLedgerItem) AllSupersededRuleIDs() []string {
	return MergeSupersededRuleIDs(r.ID, r.SupersedesRuleID, r.SupersedesRuleIDs)
}

// MergeSupersededRuleIDs normalizes, deduplicates, and sorts the union of a
// legacy single superseded pointer and a multi-target superseded slice,
// excluding empty strings and selfID.
func MergeSupersededRuleIDs(selfID, single string, multi []string) []string {
	self := strings.TrimSpace(selfID)
	s1 := strings.TrimSpace(single)
	if len(multi) == 0 {
		if s1 == "" || (self != "" && s1 == self) {
			return nil
		}
		return []string{s1}
	}
	out := make([]string, 0, len(multi)+1)
	var seen map[string]bool
	if len(multi) > 16 {
		seen = make(map[string]bool, len(multi)+1)
	}
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || (self != "" && id == self) {
			return
		}
		if seen != nil {
			if seen[id] {
				return
			}
			seen[id] = true
		} else if slices.Contains(out, id) {
			return
		}
		out = append(out, id)
	}
	add(s1)
	for _, id := range multi {
		add(id)
	}
	if len(out) == 0 {
		return nil
	}
	if len(out) > 1 {
		sort.Strings(out)
	}
	return out
}

// SupersededGraphNode is the minimal authoritative node view shared by ledger
// projection, exports, standing compilation, and recall to evaluate conflict
// supersession consistently across single-pointer, multi-target, transitive
// chain, and cyclic graphs.
type SupersededGraphNode struct {
	ID            string
	Status        string   // proposed | active | hard | demoted | retired
	Eligible      bool     // true iff live, unmerged, non-tombstoned, and non-withheld
	SupersedesIDs []string // canonical targets (excluding self)
}

// ResolveSupersededRuleSet computes the authoritative set of superseded rule IDs
// from nodes under root-only non-cyclic semantics:
//   - Only Eligible nodes whose Status is proposed/active/hard may emit edges.
//   - A StatusProposed node may only supersede another StatusProposed node
//     (preventing unpromoted proposed rules from blacking out active/hard rules).
//   - Only unsuperseded root nodes (in-degree == 0 among active edges) exert
//     supersession: in a transitive chain A -> B -> C, B is suppressed while C
//     is not killed by defeated B; in a 2-cycle A <-> B, neither kills the other.
func ResolveSupersededRuleSet(nodes []SupersededGraphNode) map[string]bool {
	if len(nodes) == 0 {
		return nil
	}
	statusByID := make(map[string]string, len(nodes))
	for _, n := range nodes {
		id := strings.TrimSpace(n.ID)
		if id == "" {
			continue
		}
		statusByID[id] = strings.ToLower(strings.TrimSpace(n.Status))
	}

	type activeNode struct {
		id      string
		targets []string
	}
	var active []activeNode
	var inDeg map[string]int
	for _, n := range nodes {
		if !n.Eligible || len(n.SupersedesIDs) == 0 {
			continue
		}
		id := strings.TrimSpace(n.ID)
		if id == "" {
			continue
		}
		st := statusByID[id]
		if st != LedgerStatusProposed && st != LedgerStatusActive && st != LedgerStatusHard {
			continue
		}
		var valid []string
		for _, target := range n.SupersedesIDs {
			target = strings.TrimSpace(target)
			if target == "" || target == id {
				continue
			}
			if st == LedgerStatusProposed {
				// Proposed rules cannot suppress active/hard rules (or unknown targets
				// that may be active/hard outside the projection).
				if ts, known := statusByID[target]; !known || ts != LedgerStatusProposed {
					continue
				}
			}
			valid = append(valid, target)
		}
		if len(valid) == 0 {
			continue
		}
		active = append(active, activeNode{id: id, targets: valid})
		if inDeg == nil {
			inDeg = make(map[string]int, len(valid))
		}
		for _, target := range valid {
			inDeg[target]++
		}
	}
	if len(active) == 0 {
		return nil
	}
	var out map[string]bool
	for _, n := range active {
		if inDeg[n.id] > 0 {
			continue // defeated intermediate or cycle member cannot exert supersession
		}
		if out == nil {
			out = make(map[string]bool, len(n.targets))
		}
		for _, target := range n.targets {
			out[target] = true
		}
	}
	return out
}

// ResidentLedgerItemCanExertSupersession reports whether an exported ledger
// item is live and non-withheld so it is allowed to exert conflict supersession.
func ResidentLedgerItemCanExertSupersession(it ResidentLedgerItem) bool {
	st := strings.ToLower(strings.TrimSpace(it.Status))
	if st != LedgerStatusProposed && st != LedgerStatusActive && st != LedgerStatusHard {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(it.Origin), "seed_hypothesis") {
		return false
	}
	txt := it.EffectiveText()
	if IsAdhocIncidentShellText(txt) || IsAssistantReportingScriptText(txt) {
		return false
	}
	userOrSeed := it.UserEdited ||
		strings.EqualFold(strings.TrimSpace(it.ConfirmedBy), "user") ||
		strings.EqualFold(strings.TrimSpace(it.ConfirmedBy), "seed") ||
		strings.EqualFold(strings.TrimSpace(it.Origin), "user_authored") ||
		strings.EqualFold(strings.TrimSpace(it.Origin), "seed_confirmed")
	if !userOrSeed && NormalizePermissionPolarity(it.PermissionPolarity) == PermissionGrantOrRelax {
		return false
	}
	return true
}

// BuildSupersededRuleSet computes the authoritative set of rule IDs superseded
// by any live, non-withheld root ResidentLedgerItem across both legacy
// SupersedesRuleID and multi-target SupersedesRuleIDs.
func BuildSupersededRuleSet(items []ResidentLedgerItem) map[string]bool {
	if len(items) == 0 {
		return nil
	}
	nodes := make([]SupersededGraphNode, 0, len(items))
	hasEdges := false
	for _, it := range items {
		ids := it.AllSupersededRuleIDs()
		eligible := ResidentLedgerItemCanExertSupersession(it)
		if eligible && len(ids) > 0 {
			hasEdges = true
		}
		nodes = append(nodes, SupersededGraphNode{
			ID:            it.ID,
			Status:        it.Status,
			Eligible:      eligible,
			SupersedesIDs: ids,
		})
	}
	if !hasEdges {
		return nil
	}
	return ResolveSupersededRuleSet(nodes)
}

// IsResidentLedgerItemSuperseded reports whether it is superseded by a live
// conflict winner via either its precomputed DemotedByConflict flag or the
// authoritative superseded set built from exported items.
func IsResidentLedgerItemSuperseded(it ResidentLedgerItem, superseded map[string]bool) bool {
	if it.DemotedByConflict {
		return true
	}
	id := strings.TrimSpace(it.ID)
	return id != "" && superseded[id]
}

// CanReopenSupersededStanding evaluates whether a previously superseded
// ResidentLedgerItem may re-enter permanent standing once its conflict winner
// is removed by a tombstone. It fails closed on safety gates and uncertified
// non-user/seed items, returning the real disqualification reason when blocked.
func CanReopenSupersededStanding(it ResidentLedgerItem) (qualified bool, reason string) {
	status := strings.ToLower(strings.TrimSpace(it.Status))
	if status != LedgerStatusActive && status != LedgerStatusHard {
		return false, ""
	}
	origin := strings.ToLower(strings.TrimSpace(it.Origin))
	if origin == "seed_hypothesis" {
		return false, ""
	}
	if it.IsConfirmedHard() {
		return true, ""
	}
	isAutoHard := status == LedgerStatusHard
	safetyReason := ""
	if isAutoHard {
		safetyReason = ExitReasonAutoHardSafetyBlocked
	}
	userOrSeed := it.UserEdited ||
		it.Origin == "user_authored" || it.Origin == "seed_confirmed" ||
		it.ConfirmedBy == "user" || it.ConfirmedBy == "seed" ||
		it.HardReason == "user_confirmed" || it.HardReason == "seed_hard"

	if !userOrSeed {
		if IsAdhocIncidentShellText(it.Text) || (strings.TrimSpace(it.CompactText) != "" && IsAdhocIncidentShellText(it.CompactText)) {
			return false, safetyReason
		}
		if IsAssistantReportingScriptText(it.Text) || (strings.TrimSpace(it.CompactText) != "" && IsAssistantReportingScriptText(it.CompactText)) {
			return false, safetyReason
		}
		// Fail-closed permission polarity union across all rule text fields.
		permPol := ClassifyPermissionPolarity(it.Text, it.PermissionPolarity)
		if permPol != PermissionGrantOrRelax {
			for _, field := range []string{it.CompactText, it.Exception, it.Situation} {
				if strings.TrimSpace(field) != "" && ClassifyPermissionPolarity(field, "") == PermissionGrantOrRelax {
					permPol = PermissionGrantOrRelax
					break
				}
			}
		}
		if permPol == "" && (strings.EqualFold(strings.TrimSpace(it.Kind), LedgerKindGuardrail) || it.GuardrailExempt) {
			permPol = PermissionNeutral
		}
		if permPol == PermissionGrantOrRelax || !IsPermissionPolarityAllowedForAutoStanding(permPol) {
			return false, safetyReason
		}
		if sc := strings.TrimSpace(it.Scope); sc != "" && !strings.EqualFold(sc, "global") {
			return false, safetyReason
		}
		if !it.GuardrailExempt {
			mc := strings.ToLower(strings.TrimSpace(it.MemoryClassV06))
			if mc == string(ClassEnvProcedure) || mc == string(ClassOpsRunbook) || mc == string(ClassEphemeral) {
				return false, safetyReason
			}
		}
	}
	if userOrSeed {
		return true, ""
	}
	if it.ReopenStandingQualified {
		return true, ""
	}
	if isAutoHard {
		return false, ExitReasonAutoHardNoUserQuote
	}
	return false, ""
}
