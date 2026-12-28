package entry

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	SessionProvenanceRulesFilename = "session-provenance-rules.json"
	SessionProvenanceRulesEnv      = "ENKEEP_SESSION_PROVENANCE_RULES"
	ReasonRevokedUnverifiedLegacy  = "revoked_unverified_legacy"
)

// Public platform-protocol structural regexes (zero personal names or ad-hoc ops path lists).
var (
	ScheduledTitleRe = regexp.MustCompile(`(?i)\bcron\b|\bscheduled\s+(job|task|run|patrol|export)\b|定时(任务|巡检|导出|拉取|同步|汇总|播报|推送)|每日(导出|巡检|拉取|同步|汇总|用量)`)
	scheduledPathRe  = regexp.MustCompile(`(?i)(?:^|/)spaces/task-|/cron/|/scheduled/`)
	worktreePathRe   = regexp.MustCompile(`(?i)(?:^|[/\\._-])task-todo[-_]|/\.worktrees(?:/|$)|/worktrees(?:/|$)|/\.herdr/worktrees(?:/|$)|/\.claude/worktrees(?:/|$)`)
	metaDevPathRe    = regexp.MustCompile(`(?i)(?:^|/)(?:enkeep-memory|persona-extensions)(?:/|$)`)
	dispatchTitleRe  = regexp.MustCompile(`(?i)^\[task\]|^\[to-do context handoff|persona task handoff|<persona-context|<jarvis-context|<cross-session-message|<task-notification|<persona-supervision`)
	devRepoGenericRe = regexp.MustCompile(`(?i)/(?:repos|git)(?:/|$)`)
)

// SessionProvenanceRules holds optional local-only regex rules loaded from stateDir.
// Slots: 0=schedPaths, 1=schedTitles, 2=worktreeOps, 3=dispatchTitles, 4=devRepos, 5=personalFlowPaths.
type SessionProvenanceRules struct{ patterns [6][]*regexp.Regexp }

func (r *SessionProvenanceRules) match(slot int, s string) bool {
	if r == nil {
		return false
	}
	for _, re := range r.patterns[slot] {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

// ParseSessionProvenanceRules parses local session-provenance-rules.json; returns (nil, reason) on error.
func ParseSessionProvenanceRules(raw []byte) (*SessionProvenanceRules, string) {
	if len(raw) == 0 || len(raw) > 256<<10 {
		return nil, "invalid_size"
	}
	var f struct {
		Version                  int      `json:"version"`
		ScheduledPathPatterns    []string `json:"scheduled_path_patterns"`
		ScheduledTitlePatterns   []string `json:"scheduled_title_patterns"`
		WorktreeOpsPathPatterns  []string `json:"worktree_ops_path_patterns"`
		DispatchTitlePatterns    []string `json:"dispatch_title_patterns"`
		DevRepoPathPatterns      []string `json:"dev_repo_path_patterns"`
		PersonalFlowPathPatterns []string `json:"personal_flow_path_patterns"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&f); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		return nil, "invalid_json"
	}
	if f.Version != 1 {
		return nil, "unsupported_version"
	}
	r := &SessionProvenanceRules{}
	for i, pats := range [][]string{f.ScheduledPathPatterns, f.ScheduledTitlePatterns, f.WorktreeOpsPathPatterns, f.DispatchTitlePatterns, f.DevRepoPathPatterns, f.PersonalFlowPathPatterns} {
		for _, p := range pats {
			if p = strings.TrimSpace(p); p != "" {
				re, err := regexp.Compile("(?i)" + p)
				if err != nil {
					return nil, "invalid_pattern"
				}
				r.patterns[i] = append(r.patterns[i], re)
			}
		}
	}
	return r, ""
}

// SessionProvenanceRulesLoader hot-reloads session-provenance-rules.json on mtime/size changes (fail-closed).
type SessionProvenanceRulesLoader struct {
	stateDir, explicit, path string
	logf                     func(string, ...any)
	mu                       sync.Mutex
	mtime                    time.Time
	size                     int64
	rules                    *SessionProvenanceRules
}

func NewSessionProvenanceRulesLoader(stateDir string, logf func(string, ...any)) *SessionProvenanceRulesLoader {
	return &SessionProvenanceRulesLoader{stateDir: stateDir, logf: logf, size: -2}
}

func LoadSessionProvenanceRules(stateDir, explicit string, logf func(string, ...any)) *SessionProvenanceRules {
	return (&SessionProvenanceRulesLoader{stateDir: stateDir, explicit: explicit, logf: logf, size: -2}).Current()
}

// LoadSessionProvenanceRulesStrict reads and parses an explicitly specified rules file, failing fast on error.
func LoadSessionProvenanceRulesStrict(path string) (*SessionProvenanceRules, error) {
	raw, err := os.ReadFile(strings.TrimSpace(path))
	if err != nil {
		return nil, fmt.Errorf("read rules %s: %w", filepath.Base(path), err)
	}
	if r, reason := ParseSessionProvenanceRules(raw); reason != "" {
		return nil, fmt.Errorf("invalid rules %s: %s", filepath.Base(path), reason)
	} else {
		return r, nil
	}
}

func (l *SessionProvenanceRulesLoader) Current() *SessionProvenanceRules {
	if l == nil {
		return nil
	}
	p := strings.TrimSpace(l.explicit)
	if p == "" {
		p = strings.TrimSpace(os.Getenv(SessionProvenanceRulesEnv))
	}
	if p == "" && strings.TrimSpace(l.stateDir) != "" {
		p = filepath.Join(strings.TrimSpace(l.stateDir), SessionProvenanceRulesFilename)
	}
	if p == "" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	fi, err := os.Stat(p)
	if err == nil && l.size >= 0 && l.path == p && fi.ModTime().Equal(l.mtime) && fi.Size() == l.size {
		return l.rules
	}
	if err != nil {
		if l.size != -1 || l.path != p {
			l.size, l.path, l.rules = -1, p, nil
			if l.logf != nil {
				l.logf("session provenance rules unavailable (%s): %v; fail-closed", filepath.Base(p), err)
			}
		}
		return nil
	}
	r, rerr := LoadSessionProvenanceRulesStrict(p)
	if rerr != nil && l.logf != nil {
		l.logf("session provenance rules invalid (%s): %v; fail-closed", filepath.Base(p), rerr)
	}
	l.path, l.mtime, l.size, l.rules = p, fi.ModTime(), fi.Size(), r
	return r
}

type SessionStructuralInput struct {
	SessionID, Title, Project, Cwd, FirstMsgOrigin, FirstMsgRelay string
	ByPersona                                                     bool
}

// ClassifySessionStructural is the single structural classifier shared by backfill, live collection, and migration.
func ClassifySessionStructural(in SessionStructuralInput, rules *SessionProvenanceRules) (SessionClass, string) {
	both := strings.TrimSpace(strings.ReplaceAll(strings.TrimSpace(in.Project), "\\", "/") + " " + strings.ReplaceAll(strings.TrimSpace(in.Cwd), "\\", "/"))
	title := strings.TrimSpace(in.Title)
	orig, rel := strings.ToLower(strings.TrimSpace(in.FirstMsgOrigin)), strings.ToLower(strings.TrimSpace(in.FirstMsgRelay))
	switch {
	case in.ByPersona:
		return SessionDispatchedTask, "by_persona"
	case orig == "notice":
		return SessionDispatchedTask, "first_msg_notice"
	case rel == "persona_strong" || rel == "persona":
		return SessionDispatchedTask, "first_msg_relay_strong"
	case both != "" && (scheduledPathRe.MatchString(both) || rules.match(0, both)):
		return SessionScheduled, "scheduled_path"
	case title != "" && (ScheduledTitleRe.MatchString(title) || rules.match(1, title)):
		return SessionScheduled, "scheduled_title"
	case both != "" && (worktreePathRe.MatchString(both) || rules.match(2, both)):
		if metaDevPathRe.MatchString(both) {
			return SessionMetaDev, "worktree_meta_dev"
		}
		return SessionDispatchedTask, "worktree_ops_path"
	case title != "" && (dispatchTitleRe.MatchString(title) || rules.match(3, title)):
		return SessionDispatchedTask, "dispatch_title"
	case both != "" && rules.match(5, both) && strings.Contains(strings.ToLower(in.SessionID), "enkeep.ses_"):
		return SessionDirectHuman, "legacy_personal_flow_space"
	case both != "" && (devRepoGenericRe.MatchString(both) || rules.match(4, both)):
		return SessionCodingAgent, "dev_repo_path"
	default:
		return "", ReasonRevokedUnverifiedLegacy
	}
}

func isManagedSessionClass(c SessionClass) bool {
	return c == SessionDispatchedTask || c == SessionScheduled || c == SessionMetaDev
}

// SessionClassStrength ranks SessionClass by provenance strength:
// scheduled (4) > dispatched_task (3) > meta_dev (2) > direct_human / coding_agent (1) > unverified (0).
func SessionClassStrength(c SessionClass) int {
	switch c {
	case SessionScheduled:
		return 4
	case SessionDispatchedTask:
		return 3
	case SessionMetaDev:
		return 2
	case SessionDirectHuman, SessionCodingAgent:
		return 1
	default:
		return 0
	}
}

func firstMsgOriginRank(v string) int {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "notice":
		return 2
	case "":
		return 0
	default:
		return 1
	}
}

func firstMsgRelayRank(v string) int {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "persona_strong", "persona":
		return 2
	case "persona_weak":
		return 1
	default:
		return 0
	}
}

// StrongerFirstMsgOrigin keeps the stronger first-message origin: notice > user > "".
func StrongerFirstMsgOrigin(prev, next string) string {
	p, n := strings.TrimSpace(prev), strings.TrimSpace(next)
	if firstMsgOriginRank(n) > firstMsgOriginRank(p) {
		return n
	}
	return p
}

// StrongerFirstMsgRelay keeps the stronger first-message relay tag: persona_strong/persona > persona_weak > "".
func StrongerFirstMsgRelay(prev, next string) string {
	p, n := strings.TrimSpace(prev), strings.TrimSpace(next)
	if firstMsgRelayRank(n) > firstMsgRelayRank(p) {
		return n
	}
	return p
}

// ResolveSessionProvenance combines persisted session metadata and current-turn input
// into one (SessionClass, reason, managed) judgment; unknown sessions fail closed.
func ResolveSessionProvenance(savedClass SessionClass, savedReason string, savedByPersona bool, live SessionStructuralInput, rules *SessionProvenanceRules) (SessionClass, string, bool) {
	if sr := strings.TrimSpace(savedReason); sr == "explicit_override" || strings.HasPrefix(sr, "explicit_override:") || sr == "platform_started_by_persona_false_user_first" {
		return savedClass, savedReason, savedByPersona || isManagedSessionClass(savedClass)
	}
	live.ByPersona = live.ByPersona || savedByPersona
	if cls, reason := ClassifySessionStructural(live, rules); isManagedSessionClass(cls) {
		return cls, reason, true
	} else if isManagedSessionClass(savedClass) {
		return savedClass, savedReason, true
	} else if cls != "" {
		return cls, reason, false
	}
	if savedClass == SessionDirectHuman || savedClass == SessionCodingAgent {
		return savedClass, savedReason, false
	}
	return "", ReasonRevokedUnverifiedLegacy, false
}

func IsManagedSession(in SessionStructuralInput, rules *SessionProvenanceRules) bool {
	_, _, managed := ResolveSessionProvenance("", "", false, in, rules)
	return managed
}

type EvidenceSessionProvenance struct {
	Class                             SessionClass
	Managed, Unverified, LegacyEnkeep bool
}

func isPersonaDispatchedHint(hint SessionQuoteHint) bool {
	orig, rel := strings.ToLower(strings.TrimSpace(hint.FirstMsgOrigin)), strings.ToLower(strings.TrimSpace(hint.FirstMsgRelay))
	return hint.ByPersona || orig == "notice" || rel == "persona" || rel == "persona_strong"
}

// ResolveEvidenceSessionProvenance is the single source of truth for managed, revoked, and unverified status.
func ResolveEvidenceSessionProvenance(ev Evidence, hint SessionQuoteHint) EvidenceSessionProvenance {
	if isPersonaDispatchedHint(hint) ||
		isManagedSessionClass(hint.SessionClass) || ev.Authority == AuthAutomatedDispatch ||
		isManagedSessionClass(ev.SessionClass) {
		cls := hint.SessionClass
		if !isManagedSessionClass(cls) && isManagedSessionClass(ev.SessionClass) {
			cls = ev.SessionClass
		}
		if cls == "" {
			cls = ev.SessionClass
		}
		if cls == "" {
			cls = SessionDispatchedTask
		}
		return EvidenceSessionProvenance{Class: cls, Managed: true}
	}
	if hint.SessionClass == "" && strings.TrimSpace(hint.StickyBy) == ReasonRevokedUnverifiedLegacy {
		return EvidenceSessionProvenance{Unverified: true}
	}
	cls := ev.SessionClass
	if hint.SessionClass != "" {
		cls = hint.SessionClass
	}
	if strings.TrimSpace(ev.Source) == SrcAgent && cls == "" && strings.Contains(strings.ToLower(strings.TrimSpace(ev.Ref)), "enkeep.ses_") {
		return EvidenceSessionProvenance{LegacyEnkeep: true}
	}
	return EvidenceSessionProvenance{Class: cls}
}
