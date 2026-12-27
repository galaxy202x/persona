package sceneuse

import (
	"slices"
	"strings"

	sdkwire "github.com/nwverse/persona/sdk/go/wire"
)

// MemoryPrivacy is the closed three-tier sensitivity classification of a memory
// record, derived strictly from structured fields (domain, categories, origin
// space, and legacy track subjects).
type MemoryPrivacy struct {
	level uint8
}

// MemoryPrivacyWorkOrGeneral represents ordinary non-sensitive work or general memory.
func MemoryPrivacyWorkOrGeneral() MemoryPrivacy { return MemoryPrivacy{level: 0} }

// MemoryPrivacyOwnerLife represents personal or life-domain sensitive memory.
func MemoryPrivacyOwnerLife() MemoryPrivacy { return MemoryPrivacy{level: 1} }

// MemoryPrivacyOwnerHealth represents health or clinical sensitive memory.
func MemoryPrivacyOwnerHealth() MemoryPrivacy { return MemoryPrivacy{level: 2} }

func (p MemoryPrivacy) IsWorkOrGeneral() bool { return p.level == 0 }
func (p MemoryPrivacy) IsLife() bool          { return p.level == 1 }
func (p MemoryPrivacy) IsHealth() bool        { return p.level == 2 }
func (p MemoryPrivacy) IsSensitive() bool     { return p.level != 0 }

var (
	healthTagTokens = []string{"health", "medical", "clinical", "symptom", "symptoms", "diagnosis", "diagnoses"}
	lifeCatTokens   = []string{
		"finance", "relationship", "relationships", "emotion", "emotions", "legal_id", "legal",
		"family", "personal", "life", "spouse", "wife", "husband", "parent", "parents",
		"child", "children", "sibling", "siblings", "brother", "sister", "relative", "relatives",
		"friend", "friends", "alumni", "non_work_interests",
	}
	lifeSpaceTokens = []string{"life", "personal", "family", "visa", "private"}
)

func hasExactToken(raw string, tokens []string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return false
	}
	return slices.Contains(tokens, s)
}

func hasSpaceToken(raw string, tokens []string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return false
	}
	if slices.Contains(tokens, s) {
		return true
	}
	for _, part := range strings.FieldsFunc(s, func(r rune) bool {
		return r == '-' || r == '_' || r == '/' || r == ':' || r == ' ' || r == '\t'
	}) {
		if slices.Contains(tokens, part) {
			return true
		}
	}
	return false
}

// IsKnownPublicDomain reports whether raw is empty or a known non-private domain.
func IsKnownPublicDomain(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "work", "general", "workspace":
		return true
	}
	return false
}

// IsHealthTag reports whether a structured domain or category tag denotes
// health-sensitive information by exact case-insensitive match.
func IsHealthTag(raw string) bool { return hasExactToken(raw, healthTagTokens) }

// IsHealthSpaceTag reports whether a structured origin space denotes a health space
// by delimiter-segmented reserved token match (fail-closed: reserved health space
// segments always override a "work" domain, matching the extension classifier).
func IsHealthSpaceTag(raw string) bool { return hasSpaceToken(raw, healthTagTokens) }

// IsPersonalSpaceTag reports whether a structured origin space denotes a personal
// or life-domain space by delimiter-segmented reserved token match (fail-closed:
// reserved personal/life space segments always override a "work" domain).
func IsPersonalSpaceTag(raw string) bool { return hasSpaceToken(raw, lifeSpaceTokens) }

// IsLifeCategoryTag reports whether a structured category tag denotes personal or
// life-sensitive information by exact case-insensitive match.
func IsLifeCategoryTag(raw string) bool { return hasExactToken(raw, lifeCatTokens) }

// NormalizeCallerScene canonicalizes raw into one of the eight closed
// sdkwire.MemoryCallerScene values. Empty or unrecognized scenes fail closed to
// sdkwire.MemoryCallerSceneWorkSpace.
func NormalizeCallerScene(raw sdkwire.MemoryCallerScene) sdkwire.MemoryCallerScene {
	s := sdkwire.MemoryCallerScene(strings.ToLower(strings.TrimSpace(string(raw))))
	if s.Valid() {
		return s
	}
	return sdkwire.MemoryCallerSceneWorkSpace
}

// NormalizeAuthorizedTiers returns deduplicated, lowercase authorized privacy
// tiers ("life", "health") when scene is third_party_ext (capped at 8 items),
// and nil for every other scene.
func NormalizeAuthorizedTiers(scene sdkwire.MemoryCallerScene, tiers []string) []string {
	if NormalizeCallerScene(scene) != sdkwire.MemoryCallerSceneThirdPartyExt || len(tiers) == 0 {
		return nil
	}
	var out []string
	for _, raw := range tiers {
		t := strings.ToLower(strings.TrimSpace(raw))
		if t != "life" && t != "health" {
			continue
		}
		if slices.Contains(out, t) {
			continue
		}
		out = append(out, t)
		if len(out) >= 8 {
			break
		}
	}
	return out
}

// ClassifyMemoryPrivacy is the platform's single structured classifier for
// memory sensitivity:
// Health (domain/space/category/subject) > Life (non-public domain, sensitive
// category, personal origin space, or legacy life/portrait subject) > WorkOrGeneral.
func ClassifyMemoryPrivacy(domain string, categories []string, originSpace string, subjects []string) MemoryPrivacy {
	knownPublic := IsKnownPublicDomain(domain)
	if !knownPublic && IsHealthTag(domain) {
		return MemoryPrivacyOwnerHealth()
	}
	if IsHealthSpaceTag(originSpace) {
		return MemoryPrivacyOwnerHealth()
	}
	for _, c := range categories {
		if IsHealthTag(c) {
			return MemoryPrivacyOwnerHealth()
		}
	}
	for _, subj := range subjects {
		if strings.EqualFold(strings.TrimSpace(subj), "track:health") {
			return MemoryPrivacyOwnerHealth()
		}
	}
	if !knownPublic {
		return MemoryPrivacyOwnerLife()
	}
	for _, c := range categories {
		if IsLifeCategoryTag(c) {
			return MemoryPrivacyOwnerLife()
		}
	}
	if IsPersonalSpaceTag(originSpace) {
		return MemoryPrivacyOwnerLife()
	}
	for _, subj := range subjects {
		s := strings.ToLower(strings.TrimSpace(subj))
		if s == "track:life" || s == "track:portrait" {
			return MemoryPrivacyOwnerLife()
		}
	}
	return MemoryPrivacyWorkOrGeneral()
}

// AllowMemoryInScene is the single platform scene-authorization gate shared across
// standing assembly, memory.entries scene filtering, full-pool filtering, and
// memory.recall defense-in-depth.
//
// Standing injection (standing=true) never admits life or health entries.
// For on-demand reads (standing=false):
//   - WorkOrGeneral is always allowed by privacy tier.
//   - OwnerLife and OwnerHealth are allowed only for owner_main, owner_leader,
//     owner_private_space, or third_party_ext carrying the matching explicit tier
//     in authorizedTiers, and only when requestedDomain does not conflict (for
//     example, domain="work" blocks both life and health; domain="life" blocks
//     health; domain="health" blocks life).
//   - work_space, dev_agent_handoff, outward, lockscreen_push, and any empty or
//     unrecognized scene fail closed.
func AllowMemoryInScene(
	privacy MemoryPrivacy,
	callerScene sdkwire.MemoryCallerScene,
	requestedDomain string,
	authorizedTiers []string,
	standing bool,
) bool {
	if standing {
		return privacy.IsWorkOrGeneral()
	}
	if privacy.IsWorkOrGeneral() {
		return true
	}
	reqDom := strings.ToLower(strings.TrimSpace(requestedDomain))
	switch reqDom {
	case "", "general":
	case "work", "workspace":
		return false
	case "life", "personal":
		if privacy.IsHealth() {
			return false
		}
	case "health":
		if privacy.IsLife() {
			return false
		}
	default:
		return false
	}
	sc := NormalizeCallerScene(callerScene)
	switch sc {
	case sdkwire.MemoryCallerSceneOwnerMain, sdkwire.MemoryCallerSceneOwnerLeader, sdkwire.MemoryCallerSceneOwnerPrivateSpace:
		return true
	case sdkwire.MemoryCallerSceneThirdPartyExt:
		want := "life"
		if privacy.IsHealth() {
			want = "health"
		}
		return slices.Contains(NormalizeAuthorizedTiers(sc, authorizedTiers), want)
	default:
		return false
	}
}
