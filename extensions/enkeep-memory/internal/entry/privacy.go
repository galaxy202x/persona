package entry

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
)

type (
	PrivacyTier   string
	SourceKind    uint8
	InjectMode    uint8
	DerivedMode   uint8
	PrivacyLookup func(id string) (tier PrivacyTier, kind SourceKind)
	SceneRequest  struct {
		CallerScene, Space, Domain string
		AuthorizedTiers            []string
		Mode                       InjectMode
	}
)

const (
	General, Health                                               = "general", "health"
	PrivacyUnset, PrivacyWorkOrGeneral                            = PrivacyTier(""), PrivacyTier("work_or_general")
	PrivacyOwnerLife, PrivacyOwnerHealth                          = PrivacyTier("owner_life"), PrivacyTier("owner_health")
	SourceMissing, SourceNormal, SourceTombstone                  = SourceKind(0), SourceKind(1), SourceKind(2)
	InjectOnDemand, InjectStanding                                = InjectMode(0), InjectMode(1)
	DerivedStrict, DerivedWorkMethod                              = DerivedMode(0), DerivedMode(1)
	DerivedRuleAuto, DerivedRuleUserOwned                         = DerivedMode(2), DerivedMode(3)
	SceneOwnerMain, SceneOwnerLeader                              = "owner_main", "owner_leader"
	SceneOwnerPrivateSpace, SceneWorkSpace                        = "owner_private_space", "work_space"
	SceneDevAgentHandoff, SceneOutward                            = "dev_agent_handoff", "outward"
	SceneLockscreenPush, SceneThirdPartyExt                       = "lockscreen_push", "third_party_ext"
	privHintLegacyHealth, privHintConcretePrivate, privHintSealed = uint8(1), uint8(2), uint8(4)
)

var (
	tierRank       = map[PrivacyTier]uint8{PrivacyWorkOrGeneral: 1, PrivacyOwnerLife: 2, PrivacyOwnerHealth: 3}
	spaceDomainMap = map[string]string{Work: Work, "workspace": Work, Life: Life, "personal": Life, Health: Health}
	domainToTier   = map[string]PrivacyTier{Health: PrivacyOwnerHealth, Life: PrivacyOwnerLife}
	standingScenes = []string{SceneOwnerMain, SceneOwnerLeader, SceneOwnerPrivateSpace, SceneWorkSpace, SceneDevAgentHandoff}
	lifeDims       = []string{PortraitDimNonWorkInterests, PortraitDimEmotionStress, PortraitDimRelationshipsFamily, PortraitDimFinanceLegal}
	healthTags     = []string{"health", "medical", "clinical", "symptom", "diagnos", "健康", "医疗"}                                                                                                                                                                                                                                                                      // i18n-ignore
	lifeCats       = strings.Fields("finance relationships relationship emotion legal_id legal family personal life spouse wife husband parent child sibling brother sister relative friend alumni family_of spouse_of wife_of husband_of parent_of child_of sibling_of brother_of sister_of relative_of friend_of alumni_of personal_of 财务 金融 关系 情感 情绪 证件 家庭 生活 私人") // i18n-ignore
	healthMarkers  = []string{"apple health", "blood pressure", "heart rate", "resting heart", "blood oxygen", "medication", "prescription", "clinic visit", "medical record", "sleep stage", "biometric", "diagnosis", "心率", "血氧", "血压", "医疗", "医院", "吃药", "睡眠分期", "慢性病"}                                                                                            // i18n-ignore
	healthReplacer = strings.NewReplacer("-", " ", "_", " ")
)

func (t PrivacyTier) Valid() bool { return tierRank[t] > 0 }
func NormalizeSpaceDomain(raw string) string {
	return spaceDomainMap[strings.ToLower(strings.TrimSpace(raw))]
}
func BaseEntryID(raw string) string {
	s, _, _ := strings.Cut(strings.TrimSpace(raw), "@")
	return strings.TrimSpace(s)
}
func MaxPrivacyTier(a, b PrivacyTier) PrivacyTier {
	if tierRank[a] >= tierRank[b] {
		return a
	}
	return b
}
func IsUnknownBackingEntry(e *Entry) bool {
	return e == nil || e.Deleted || (len(e.Verdicts) > 0 && e.Verdicts[len(e.Verdicts)-1].Mark == "wrong")
}
func (e *Entry) ClearFullTextPrivacyHints() {
	if e != nil {
		e.privacyHints = 0
	}
}

// AllowInScene is the single exit predicate; empty and unknown CallerScene always fail closed.
func AllowInScene(tier PrivacyTier, originSpace string, req SceneRequest) bool {
	if !tier.Valid() {
		return false
	}
	scene := strings.ToLower(strings.TrimSpace(req.CallerScene))
	if req.Mode == InjectStanding {
		return tier == PrivacyWorkOrGeneral && slices.Contains(standingScenes, scene)
	}
	switch scene {
	case SceneOwnerMain, SceneOwnerLeader:
		return true
	case SceneOwnerPrivateSpace:
		return tier != PrivacyOwnerHealth || strings.EqualFold(strings.TrimSpace(req.Domain), Health) || strings.EqualFold(strings.TrimSpace(req.Space), Health)
	case SceneWorkSpace:
		rs, os := strings.TrimSpace(req.Space), strings.TrimSpace(originSpace)
		return tier == PrivacyWorkOrGeneral || (tier == PrivacyOwnerLife && rs != "" && os != "" && strings.EqualFold(rs, os))
	case SceneDevAgentHandoff, SceneOutward, SceneLockscreenPush:
		return tier == PrivacyWorkOrGeneral
	case SceneThirdPartyExt:
		want := Life
		if tier == PrivacyOwnerHealth {
			want = Health
		}
		return tier == PrivacyWorkOrGeneral || slices.ContainsFunc(req.AuthorizedTiers, func(s string) bool { return strings.EqualFold(strings.TrimSpace(s), want) })
	}
	return false
}
func SpaceDomainsFingerprint(domains map[string]string) string {
	var pairs []string
	for k, v := range domains {
		if sp, dom := strings.ToLower(strings.TrimSpace(k)), NormalizeSpaceDomain(v); sp != "" && dom != "" {
			pairs = append(pairs, sp+"="+dom)
		}
	}
	if len(pairs) == 0 {
		return ""
	}
	slices.Sort(pairs)
	h := sha256.Sum256([]byte(strings.Join(slices.Compact(pairs), "\n")))
	return hex.EncodeToString(h[:8])
}
func ExplicitSpaceDomainTier(space string, explicit map[string]string) PrivacyTier {
	if sp := strings.ToLower(strings.TrimSpace(space)); sp == Health {
		return PrivacyOwnerHealth
	} else if sp != "" {
		for k, v := range explicit {
			if strings.EqualFold(strings.TrimSpace(k), sp) {
				return domainToTier[NormalizeSpaceDomain(v)]
			}
		}
	}
	return PrivacyUnset
}
func MatchesLegacyHealthText(hay string) bool {
	if len(hay) < 6 {
		return false
	}
	low := healthReplacer.Replace(strings.ToLower(hay))
	return slices.ContainsFunc(healthMarkers, func(kw string) bool { return strings.Contains(low, kw) })
}
func IsHealthTag(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	return low != "" && slices.ContainsFunc(healthTags, func(kw string) bool { return strings.Contains(low, kw) })
}

func (e *Entry) privacyScanTexts() []string {
	return []string{e.Text, e.Shown(), e.Situation, e.Choice, e.Why, e.Object, e.Pitfall, e.Fix}
}

func (e *Entry) SealFullTextPrivacyHints() {
	if e != nil {
		e.privacyHints = privHintSealed
		if slices.ContainsFunc(e.privacyScanTexts(), MatchesLegacyHealthText) {
			e.privacyHints |= privHintLegacyHealth
		}
		if IsGuardrailExempt(e) && !CanExemptGuardrailTexts(e.PayloadTexts()...) {
			e.privacyHints |= privHintConcretePrivate
		}
	}
}

func ClassifyOwnMeta(dom, dim, originSpace string, cats []string, explicit map[string]string, guardrailExempt bool, relabelVer int, texts ...string) (PrivacyTier, string) {
	tier, reason := PrivacyWorkOrGeneral, "work"
	bump := func(t PrivacyTier, r string) {
		if tierRank[t] > tierRank[tier] {
			tier, reason = t, r
		}
	}
	if d := strings.ToLower(strings.TrimSpace(dim)); d == PortraitDimHealthLifestyle {
		return PrivacyOwnerHealth, "portrait_dim:health"
	} else if slices.Contains(lifeDims, d) {
		bump(PrivacyOwnerLife, "portrait_dim:"+d)
	}
	if d := strings.ToLower(strings.TrimSpace(dom)); d != "" && d != Work && d != General && d != "workspace" {
		if IsHealthTag(d) {
			return PrivacyOwnerHealth, "domain:health"
		}
		bump(PrivacyOwnerLife, "domain:"+d)
	}
	for _, raw := range cats {
		if c := strings.ToLower(strings.TrimSpace(raw)); IsHealthTag(c) {
			return PrivacyOwnerHealth, "cat:health"
		} else if c != "" && (CategoryOf(c) != "" || slices.Contains(lifeCats, c)) {
			bump(PrivacyOwnerLife, "cat:"+c)
		}
	}
	if st := ExplicitSpaceDomainTier(originSpace, explicit); st.Valid() {
		bump(st, "space_domain:"+strings.TrimPrefix(string(st), "owner_"))
	}
	if tier != PrivacyOwnerHealth && relabelVer < 1 && !guardrailExempt && slices.ContainsFunc(texts, MatchesLegacyHealthText) {
		return PrivacyOwnerHealth, "legacy_health_text"
	}
	return tier, reason
}
func ClassifyEntryOwn(e *Entry, relabelVer int, explicit map[string]string) (PrivacyTier, string) {
	if e == nil {
		return PrivacyUnset, "nil_entry"
	}
	sealed := e.privacyHints&privHintSealed != 0
	exempt := IsGuardrailExempt(e) && (e.privacyHints&privHintConcretePrivate == 0) && (sealed || CanExemptGuardrail(e))
	var cats, texts []string
	addCat := func(raw string, force bool) {
		if c := CategoryOf(raw); c != "" {
			raw = c
		}
		if c := strings.TrimSpace(raw); c != "" && (!exempt || force || IsHealthTag(c)) && !slices.Contains(e.CatsRemoved, c) {
			cats = append(cats, c)
		}
	}
	for _, c := range e.Categories {
		addCat(c.Name, c.By == ByUser)
	}
	addCat(e.Sensitive, false)
	if !sealed {
		texts = e.privacyScanTexts()
	}
	tier, reason := ClassifyOwnMeta(e.Domain, "", e.OriginSpace, cats, explicit, exempt, relabelVer, texts...)
	if relabelVer < 1 && !exempt && tier != PrivacyOwnerHealth && (e.privacyHints&privHintLegacyHealth != 0) {
		return PrivacyOwnerHealth, "legacy_health_text"
	}
	return tier, reason
}
func ResolveDerivedTier(own PrivacyTier, ownReason string, mode DerivedMode, ids []string, skipA, skipB string, lookup, ruleLookup PrivacyLookup) (PrivacyTier, string, bool) {
	if !own.Valid() {
		own, ownReason = PrivacyWorkOrGeneral, "work"
	}
	if own == PrivacyOwnerHealth {
		return own, ownReason, false
	}
	var resolvedRule, hasMissing, hasTomb, hasWork, hasLife, hasHealth bool
	record := func(t PrivacyTier, rk SourceKind) {
		if rk == SourceMissing || (rk == SourceNormal && !t.Valid()) {
			hasMissing = true
		} else if t == PrivacyOwnerHealth {
			hasHealth = true
		} else if t == PrivacyOwnerLife {
			hasLife = true
		} else if rk == SourceTombstone {
			hasTomb = true
		} else {
			hasWork = true
		}
	}
	if skipB != "" {
		rt, rk := PrivacyUnset, SourceMissing
		if ruleLookup != nil {
			rt, rk = ruleLookup(skipB)
		}
		if rk == SourceNormal && rt.Valid() {
			if resolvedRule = true; tierRank[rt] > tierRank[own] {
				own, ownReason = rt, "ledger_ref:"+string(rt)
			}
			if own == PrivacyOwnerHealth {
				return own, ownReason, false
			}
		} else {
			record(rt, rk)
		}
	}
	if lookup == nil {
		return MaxPrivacyTier(own, PrivacyOwnerLife), "index_unavailable", false
	}
	usable := 0
	for _, raw := range ids {
		if id := BaseEntryID(raw); id != "" && !strings.HasPrefix(id, "syn:") && id != skipA && id != skipB {
			usable++
			record(lookup(id))
		}
	}
	switch {
	case hasHealth:
		return PrivacyOwnerHealth, "backing:health", false
	case hasMissing && mode != DerivedRuleUserOwned:
		return MaxPrivacyTier(own, PrivacyOwnerLife), "backing:unknown", false
	case usable == 0 && (resolvedRule || mode == DerivedRuleUserOwned):
		return own, ownReason, false
	case usable == 0 && hasTomb:
		return MaxPrivacyTier(own, PrivacyOwnerLife), "backing:tombstone", false
	case usable == 0:
		return MaxPrivacyTier(own, PrivacyOwnerLife), "unbacked", false
	case hasWork && hasLife && own == PrivacyWorkOrGeneral && (mode == DerivedRuleAuto || mode == DerivedRuleUserOwned):
		return PrivacyWorkOrGeneral, "rule_mixed_work_life", false
	case hasWork && hasLife && own == PrivacyWorkOrGeneral && mode == DerivedWorkMethod:
		return PrivacyWorkOrGeneral, "work_method_mixed_work_life", true
	case hasLife && (!hasWork || own == PrivacyWorkOrGeneral):
		return MaxPrivacyTier(own, PrivacyOwnerLife), "backing:life", false
	case !hasWork && hasTomb && mode != DerivedRuleUserOwned:
		return MaxPrivacyTier(own, PrivacyOwnerLife), "backing:tombstone", false
	}
	return own, ownReason, false
}

func ClassifyPersonExportTiers(factIDs, privateIDs []string, unbackedFact bool, lookup PrivacyLookup) (PrivacyTier, PrivacyTier) {
	if lookup == nil {
		return PrivacyOwnerLife, PrivacyOwnerLife
	}
	agg := func(base PrivacyTier, ids []string) PrivacyTier {
		if len(ids) > 0 {
			base, _, _ = ResolveDerivedTier(base, string(base), DerivedStrict, ids, "", "", lookup, nil)
		}
		return base
	}
	fb := PrivacyWorkOrGeneral
	if unbackedFact {
		fb = PrivacyOwnerLife
	}
	return agg(fb, factIDs), agg(PrivacyOwnerLife, privateIDs)
}
