package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	stateFile   = "search_as_code_state.json"
	maxRecipes  = 50
	maxHistory  = 20
	maxSteps    = 12
	maxCodeLen  = 4000
	defaultLim  = 25
	maxLimitCap = 100
	// maxLocatorFileBytes bounds the data-dir pointer read into memory.
	maxLocatorFileBytes = 64 << 10
	// maxDescriptionRunes matches the page form limit for a recipe description.
	maxDescriptionRunes = 2000
	// maxQueryRunes and maxFilterRunes bound search input kept in history and last_run without rejecting ordinary
	// long pasted queries (the page form clips at 1500 runes).
	maxQueryRunes  = 16000
	maxFilterRunes = 1024
	// maxExternalCodeBytes bounds pipeline code supplied through the HTTP API, MCP tools and the page code form.
	// Saved recipes use maxCodeLen; history reruns accept any compiled listing produced within these bounds.
	maxExternalCodeBytes = 64 << 10
)

// maxStateFileBytes bounds the state file read and written to memory; a var so tests can shrink it.
var maxStateFileBytes = int64(32 << 20)

// Bounds of metadata copied into persisted search results so a transcript with huge fields cannot make the state
// file unreadable. Normal search results stay far below them.
const (
	maxPersistedFieldRunes   = 200
	maxPersistedPathRunes    = 512
	maxPersistedIDRunes      = 256
	maxPersistedSnippetRunes = 400
	maxPersistedSnippets     = 8
	maxPersistedFiles        = 24
	maxPersistedCorrelated   = 8
	maxPersistedHits         = maxLimitCap
	maxPersistedGroups       = 200
	maxPersistedMachines     = 200
	maxPersistedTraces       = 64
	maxPersistedQueryBytes   = 256 << 10
	maxPersistedCodeBytes    = 512 << 10
)

var validID = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,47}$`)

var scopes = []string{"conversation", "all", "user", "assistant", "errors"}

var scopeLabels = map[string]string{
	"conversation": "只看对话",
	"all":          "全部（含命令和工具输出）",
	"user":         "只看我说的",
	"assistant":    "只看助手说的",
	"errors":       "只看报错",
}

func isValidScope(s string) bool {
	return slices.Contains(scopes, s)
}

// Recipe is a reusable Search-as-Code program template.
type Recipe struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Icon        string    `json:"icon,omitempty"`
	Description string    `json:"description,omitempty"`
	Scope       string    `json:"scope"`
	Code        string    `json:"code"`
	Builtin     bool      `json:"builtin,omitempty"`
	UpdatedAt   time.Time `json:"updated_at,omitzero"`
}

// RunSummary records a brief summary of a past Search-as-Code execution.
type RunSummary struct {
	ID              string    `json:"id"`
	Title           string    `json:"title"`
	Query           string    `json:"query,omitempty"`
	RecipeID        string    `json:"recipe_id,omitempty"`
	Scope           string    `json:"scope"`
	Code            string    `json:"code"`
	TotalMatches    int       `json:"total_matches"`
	StepCount       int       `json:"step_count"`
	TotalDurationMs int64     `json:"total_duration_ms"`
	RanAt           time.Time `json:"ran_at"`
}

// State is persisted in <dir>/search_as_code_state.json and shared between the hub extension and `search-as-code mcp`.
type State struct {
	DefaultScope string           `json:"default_scope,omitempty"`
	SessionDirs  []string         `json:"session_dirs,omitempty"`
	RepoDirs     []string         `json:"repo_dirs,omitempty"`
	ColdTextDirs []string         `json:"cold_text_dirs,omitempty"`
	Recipes      []*Recipe        `json:"recipes"`
	LastRun      *ExecutionResult `json:"last_run,omitempty"`
	History      []RunSummary     `json:"history,omitempty"`
	// Restores are the page's recent restores of archived sessions, newest first (at most maxRestoreNotices).
	Restores []RestoreNotice `json:"restores,omitempty"`
	// Semantic, EmbedURL and EmbedModel are the vector settings (embed.go), kept here so the MCP server on the
	// hub's computer uses the hub's vector index too.
	Semantic   string `json:"semantic,omitempty"`
	EmbedURL   string `json:"embed_url,omitempty"`
	EmbedModel string `json:"embed_model,omitempty"`

	// semHints: the sessions of this computer the hub's vector index found for the current search, and
	// semActive: the vector stage ran for it (hints or none), so keyword relevance takes its hybrid weight on
	// every computer alike (not stored).
	semHints  map[string]semHint
	semActive bool
}

// scanState is what a search reads of the state (the directories), apart from the rest, so a search can run
// without holding the store.
func (st *State) scanState() *State {
	return &State{
		SessionDirs:  slices.Clone(st.SessionDirs),
		RepoDirs:     slices.Clone(st.RepoDirs),
		ColdTextDirs: slices.Clone(st.ColdTextDirs),
	}
}

func (st *State) sameSources(other *State) bool {
	return slices.Equal(st.SessionDirs, other.SessionDirs) && slices.Equal(st.RepoDirs, other.RepoDirs) &&
		slices.Equal(st.ColdTextDirs, other.ColdTextDirs)
}

// setSources reports whether a previous transcript or archive directory was replaced.
func (st *State) setSources(sessions, repos, cold string) bool {
	next := State{SessionDirs: splitDirs(sessions), RepoDirs: splitDirs(repos), ColdTextDirs: splitDirs(cold)}
	if st.sameSources(&next) {
		return false
	}
	replaced := len(st.SessionDirs) > 0 && !slices.Equal(st.SessionDirs, next.SessionDirs) ||
		len(st.ColdTextDirs) > 0 && !slices.Equal(st.ColdTextDirs, next.ColdTextDirs)
	st.SessionDirs, st.RepoDirs, st.ColdTextDirs = next.SessionDirs, next.RepoDirs, next.ColdTextDirs
	st.LastRun = nil
	return replaced
}

var indexFile = regexp.MustCompile(`^[0-9a-f]{16}$`)

// The compact copies and vector indexes cannot identify the source directory of each
// record. Discard those derived files on scope changes, leaving unrelated files alone.
func (s *store) pruneIndexes(st *State, machines []string, changed bool) error {
	selected := cleanMachines(machines)
	keep := map[string]bool{}
	if !changed {
		for _, id := range selected {
			keep[cacheFileName(id)] = true
		}
	}
	removed, err := s.pruneCache("machines", ".json", keep)
	if err != nil {
		return err
	}
	if st.LastRun != nil {
		for _, m := range st.LastRun.Machines {
			if m.ID != "" && !slices.Contains(selected, m.ID) {
				st.LastRun = nil
				removed = true
				break
			}
		}
	}
	if st.LastRun != nil {
		for _, h := range st.LastRun.Hits {
			if h != nil && h.Machine != "" && !slices.Contains(selected, h.Machine) {
				st.LastRun = nil
				removed = true
				break
			}
		}
	}
	if removed || changed {
		_, err = s.pruneCache("vectors", ".gob", nil)
	}
	return err
}

func (s *store) pruneCache(dir, suffix string, keep map[string]bool) (bool, error) {
	if s.dir == "" {
		return false, nil
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return false, withoutPath(err)
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, withoutPath(err)
	}
	removed := false
	for _, entry := range entries {
		name := entry.Name()
		stem, ok := strings.CutSuffix(name, suffix)
		if !ok || !indexFile.MatchString(stem) || !entry.Type().IsRegular() || keep[name] {
			continue
		}
		if err := root.Remove(filepath.Join(dir, name)); err != nil {
			return false, withoutPath(err)
		}
		removed = true
	}
	return removed, nil
}

const maxRestoreNotices = 5

// RestoreNotice is one restore started from the page: running, then its outcome.
type RestoreNotice struct {
	EntryID   string    `json:"entry_id"`
	Machine   string    `json:"machine,omitempty"` // the computer restoring it; "" for the hub's
	Title     string    `json:"title,omitempty"`
	Path      string    `json:"path,omitempty"`
	Running   bool      `json:"running,omitempty"`
	OK        bool      `json:"ok,omitempty"`
	Message   string    `json:"message,omitempty"`
	Resume    string    `json:"resume,omitempty"`
	StartedAt time.Time `json:"started_at"`
	At        time.Time `json:"at,omitzero"`
}

// restoreRunning reports whether the page is restoring entryID.
func (st *State) restoreRunning(entryID string) bool {
	for _, n := range st.Restores {
		if n.EntryID == entryID && n.Running {
			return true
		}
	}
	return false
}

// setRestore records n, replacing an earlier notice of the same entry.
func (st *State) setRestore(n RestoreNotice) {
	st.Restores = slices.DeleteFunc(st.Restores, func(o RestoreNotice) bool { return o.EntryID == n.EntryID })
	st.Restores = append([]RestoreNotice{n}, st.Restores...)
	if len(st.Restores) > maxRestoreNotices {
		st.Restores = st.Restores[:maxRestoreNotices]
	}
}

var builtinRecipes = []Recipe{
	{
		ID:          "error-triage",
		Name:        "最近的报错",
		Icon:        "warning",
		Description: "找出最近聊天里出现过的报错和失败，按项目分好，还会带上聊到同一个文件的其他聊天。",
		Scope:       "errors",
		Code: "scan_sessions(query=\"\", scope=\"errors\")\n" +
			"|> exclude_tools()\n" +
			"|> correlate(by=\"file\")\n" +
			"|> group_by(field=\"project\")\n" +
			"|> rank(by=\"errors_first\")\n" +
			"|> limit(n=25)",
		Builtin: true,
	},
	{
		ID:          "cross-session-context",
		Name:        "以前是怎么定的",
		Icon:        "branch",
		Description: "只看你和助手说的话，找回以前讨论设计、做决定的那几次聊天，按项目串起来。加几个词搜得更准。",
		Scope:       "conversation",
		Code: "scan_sessions(query=\"\", scope=\"conversation\")\n" +
			"|> exclude_tools()\n" +
			"|> correlate(by=\"project\")\n" +
			"|> dedup(by=\"session\")\n" +
			"|> group_by(field=\"project\")\n" +
			"|> rank(by=\"relevance_freshness\")\n" +
			"|> limit(n=25)",
		Builtin: true,
	},
	{
		ID:          "model-harness-audit",
		Name:        "各个模型都做了什么",
		Icon:        "chart",
		Description: "看看 Claude Code 和 Codex 里各个模型最近做了哪些事、改了哪些文件、出了多少报错。",
		Scope:       "all",
		Code: "scan_sessions(query=\"\", scope=\"all\")\n" +
			"|> correlate(by=\"file\")\n" +
			"|> group_by(field=\"model\")\n" +
			"|> rank(by=\"freshness\")\n" +
			"|> limit(n=30)",
		Builtin: true,
	},
}

// allRecipes returns the built-in recipes (unless overridden by a custom recipe with the same ID) followed by user recipes.
func (st *State) allRecipes() []*Recipe {
	customByID := map[string]*Recipe{}
	for _, r := range st.Recipes {
		customByID[r.ID] = r
	}
	var out []*Recipe
	for _, b := range builtinRecipes {
		if c, ok := customByID[b.ID]; ok {
			cp := *c
			cp.Builtin = true
			out = append(out, &cp)
			delete(customByID, b.ID)
		} else {
			cp := b
			out = append(out, &cp)
		}
	}
	for _, r := range st.Recipes {
		if _, ok := customByID[r.ID]; ok {
			out = append(out, r)
		}
	}
	return out
}

func (st *State) recipe(id string) *Recipe {
	for _, r := range st.allRecipes() {
		if r.ID == id {
			return r
		}
	}
	return nil
}

type RecipeInput struct {
	ID          string
	Name        string
	Icon        string
	Description string
	Scope       string
	Code        string
}

func (st *State) upsertRecipe(in RecipeInput, now time.Time) (*Recipe, error) {
	id := strings.TrimSpace(in.ID)
	name := strings.TrimSpace(in.Name)
	code := strings.TrimSpace(in.Code)
	scope := cmp.Or(strings.TrimSpace(in.Scope), "conversation")
	icon := cmp.Or(strings.TrimSpace(in.Icon), "code")
	desc := strings.TrimSpace(in.Description)

	if id == "" {
		id = slugify(name)
	}
	if !validID.MatchString(id) {
		return nil, fmt.Errorf("代号 %q 不行：要用小写字母开头，只能有小写字母、数字、- 和 _，2 到 48 个字", id)
	}
	if name == "" || utf8.RuneCountInString(name) > 80 {
		return nil, errors.New("名称必须填，最多 80 个字")
	}
	if utf8.RuneCountInString(desc) > maxDescriptionRunes {
		return nil, fmt.Errorf("说明最多 %d 个字", maxDescriptionRunes)
	}
	if !isValidScope(scope) {
		return nil, fmt.Errorf("不支持的范围 %q（可选：%s）", scope, strings.Join(scopes, ", "))
	}
	if code == "" || len(code) > maxCodeLen {
		return nil, fmt.Errorf("搜索步骤必须填，最多 %d 个字节", maxCodeLen)
	}
	if !slices.Contains(
		[]string{"code", "search", "warning", "branch", "chart", "doc", "folder", "star", "check", "clock", "tag", "list", "file"},
		icon,
	) {
		icon = "code"
	}
	if _, err := CompileProgram(CompileInput{Code: code, Scope: scope}); err != nil {
		return nil, fmt.Errorf("搜索步骤写得不对：%w", err)
	}

	for _, r := range st.Recipes {
		if r.ID == id {
			r.Name = name
			r.Icon = icon
			r.Description = desc
			r.Scope = scope
			r.Code = code
			r.UpdatedAt = now
			return r, nil
		}
	}
	if len(st.Recipes) >= maxRecipes {
		return nil, fmt.Errorf("自己建的常用搜索最多 %d 个，先删掉几个", maxRecipes)
	}
	r := &Recipe{
		ID:          id,
		Name:        name,
		Icon:        icon,
		Description: desc,
		Scope:       scope,
		Code:        code,
		UpdatedAt:   now,
	}
	st.Recipes = append(st.Recipes, r)
	return r, nil
}

func (st *State) deleteRecipe(id string) error {
	id = strings.TrimSpace(id)
	for i, r := range st.Recipes {
		if r.ID == id {
			st.Recipes = slices.Delete(st.Recipes, i, i+1)
			return nil
		}
	}
	for _, b := range builtinRecipes {
		if b.ID == id {
			return fmt.Errorf("自带的常用搜索 %q 没改过，不用删", id)
		}
	}
	return fmt.Errorf("找不到常用搜索 %q", id)
}

func (st *State) recordRun(res *ExecutionResult, now time.Time) {
	stored := persistedResult(res)
	st.LastRun = stored
	if res == nil {
		return
	}
	prog := persistedProgram(res.Program)
	stepCount := len(res.StepTraces)
	if stored != nil {
		prog = stored.Program
		stepCount = len(stored.StepTraces)
	}
	sum := persistedSummary(RunSummary{
		ID:              fmt.Sprintf("run-%d", now.UnixMilli()),
		Title:           prog.Title,
		Query:           prog.Query,
		RecipeID:        prog.RecipeID,
		Scope:           prog.Scope,
		Code:            prog.CodeListing,
		TotalMatches:    res.TotalMatches,
		StepCount:       stepCount,
		TotalDurationMs: res.TotalDurationMs,
		RanAt:           now,
	})
	st.History = append([]RunSummary{sum}, st.History...)
	if len(st.History) > maxHistory {
		st.History = st.History[:maxHistory]
	}
}

// clipBytes shortens s to at most maxBytes at a UTF-8 rune boundary.
func clipBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func persistedHit(h *SearchHit) *SearchHit {
	if h == nil {
		return nil
	}
	cp := *h
	cp.ID = clipRunes(h.ID, maxPersistedIDRunes)
	cp.SessionID = clipRunes(h.SessionID, maxPersistedIDRunes)
	cp.Title = clipRunes(h.Title, maxPersistedFieldRunes)
	cp.Project = clipRunes(h.Project, maxPersistedFieldRunes)
	cp.CWD = clipRunes(h.CWD, maxPersistedPathRunes)
	cp.Branch = clipRunes(h.Branch, maxPersistedFieldRunes)
	cp.Harness = clipRunes(h.Harness, maxPersistedFieldRunes)
	cp.Model = clipRunes(h.Model, maxPersistedFieldRunes)
	cp.ErrorKind = clipRunes(h.ErrorKind, maxPersistedFieldRunes)
	cp.Location = clipRunes(h.Location, maxPersistedFieldRunes)
	cp.EntryID = clipRunes(h.EntryID, maxPersistedIDRunes)
	cp.OriginalPath = clipRunes(h.OriginalPath, maxPersistedPathRunes)
	cp.Machine = clipRunes(h.Machine, maxPersistedIDRunes)
	cp.MachineName = clipRunes(h.MachineName, maxPersistedFieldRunes)
	if h.Files != nil {
		files := h.Files
		if len(files) > maxPersistedFiles {
			files = files[:maxPersistedFiles]
		}
		cp.Files = make([]string, len(files))
		for i, f := range files {
			cp.Files[i] = clipRunes(f, maxPersistedPathRunes)
		}
	}
	if h.Snippets != nil {
		snips := h.Snippets
		if len(snips) > maxPersistedSnippets {
			snips = snips[:maxPersistedSnippets]
		}
		cp.Snippets = make([]EvidenceSnippet, len(snips))
		for i, sn := range snips {
			cp.Snippets[i] = EvidenceSnippet{
				Role: clipRunes(sn.Role, 32), Line: sn.Line, Text: clipRunes(sn.Text, maxPersistedSnippetRunes), Semantic: sn.Semantic,
			}
		}
	}
	if h.Correlated != nil {
		refs := h.Correlated
		if len(refs) > maxPersistedCorrelated {
			refs = refs[:maxPersistedCorrelated]
		}
		cp.Correlated = make([]CorrelatedRef, len(refs))
		for i, cr := range refs {
			cp.Correlated[i] = CorrelatedRef{
				ID: clipRunes(cr.ID, maxPersistedIDRunes), Title: clipRunes(cr.Title, maxPersistedFieldRunes),
				Kind: clipRunes(cr.Kind, 32), SharedKey: clipRunes(cr.SharedKey, maxPersistedPathRunes),
				Reason: clipRunes(cr.Reason, maxPersistedSnippetRunes),
			}
		}
	}
	return &cp
}

func persistedProgram(p SearchProgram) SearchProgram {
	p.Title = clipRunes(p.Title, maxPersistedFieldRunes)
	p.Query = clipBytes(p.Query, maxPersistedQueryBytes)
	p.CodeListing = clipBytes(p.CodeListing, maxPersistedCodeBytes)
	if p.Steps != nil {
		steps := p.Steps
		if len(steps) > maxSteps {
			steps = steps[:maxSteps]
		}
		out := make([]StepSpec, len(steps))
		for i, step := range steps {
			out[i].Op = step.Op
			if step.Args != nil {
				args := make(map[string]string, len(step.Args))
				for k, v := range step.Args {
					args[clipRunes(k, 64)] = clipBytes(v, maxPersistedQueryBytes)
				}
				out[i].Args = args
			}
		}
		p.Steps = out
	}
	return p
}

func persistedResult(res *ExecutionResult) *ExecutionResult {
	if res == nil || len(res.Machines) > maxPersistedMachines {
		return nil
	}
	cp := *res
	cp.Program = persistedProgram(res.Program)
	if res.StepTraces != nil {
		traces := res.StepTraces
		if len(traces) > maxPersistedTraces {
			traces = traces[:maxPersistedTraces]
		}
		cp.StepTraces = make([]StepTrace, len(traces))
		for i, tr := range traces {
			tr.Code = clipBytes(tr.Code, maxPersistedCodeBytes)
			tr.Note = clipRunes(tr.Note, maxPersistedSnippetRunes)
			cp.StepTraces[i] = tr
		}
	}
	if res.Groups != nil {
		groups := res.Groups
		if len(groups) > maxPersistedGroups {
			groups = groups[:maxPersistedGroups]
		}
		cp.Groups = make([]GroupSummary, len(groups))
		for i, g := range groups {
			g.Field = clipRunes(g.Field, 64)
			g.Key = clipRunes(g.Key, maxPersistedFieldRunes)
			if len(g.Samples) > 3 {
				g.Samples = g.Samples[:3]
			}
			samples := make([]string, len(g.Samples))
			for j, sm := range g.Samples {
				samples[j] = clipRunes(sm, maxPersistedFieldRunes)
			}
			g.Samples = samples
			cp.Groups[i] = g
		}
	}
	if res.Hits != nil {
		hits := res.Hits
		if len(hits) > maxPersistedHits {
			hits = hits[:maxPersistedHits]
		}
		cp.Hits = make([]*SearchHit, len(hits))
		for i, h := range hits {
			cp.Hits[i] = persistedHit(h)
		}
	}
	if res.Machines != nil {
		cp.Machines = make([]MachineRun, len(res.Machines))
		for i, m := range res.Machines {
			m.ID = clipRunes(m.ID, maxPersistedIDRunes)
			m.Name = clipRunes(m.Name, maxPersistedFieldRunes)
			m.Key = clipRunes(m.Key, maxPersistedFieldRunes)
			m.Note = clipRunes(m.Note, maxPersistedSnippetRunes)
			cp.Machines[i] = m
		}
	}
	return &cp
}

func persistedSummary(s RunSummary) RunSummary {
	s.Title = clipRunes(s.Title, maxPersistedFieldRunes)
	s.Query = clipBytes(s.Query, maxPersistedQueryBytes)
	s.RecipeID = clipRunes(s.RecipeID, 64)
	s.Scope = clipRunes(s.Scope, 32)
	s.Code = clipBytes(s.Code, maxPersistedCodeBytes)
	return s
}

func persistedState(st *State) *State {
	cp := *st
	if st.LastRun != nil {
		cp.LastRun = persistedResult(st.LastRun)
	}
	if st.History != nil {
		history := st.History
		if len(history) > maxHistory {
			history = history[:maxHistory]
		}
		out := make([]RunSummary, len(history))
		for i, s := range history {
			out[i] = persistedSummary(s)
		}
		cp.History = out
	}
	return &cp
}

// marshalPersistedState serializes st within maxStateFileBytes, first with bounded metadata and then, if needed,
// by progressively dropping the regenerable LastRun result while keeping recipes, settings and sources intact.
func marshalPersistedState(st *State) ([]byte, error) {
	candidates := []*State{persistedState(st)}
	if st.LastRun != nil {
		noHits := persistedState(st)
		if noHits.LastRun != nil {
			lr := *noHits.LastRun
			lr.Hits = nil
			lr.Groups = nil
			noHits.LastRun = &lr
			candidates = append(candidates, noHits)
		}
		noLast := persistedState(st)
		noLast.LastRun = nil
		candidates = append(candidates, noLast)
	}
	for _, cand := range candidates {
		raw, err := json.MarshalIndent(cand, "", "  ")
		if err != nil {
			return nil, err
		}
		if int64(len(raw))+1 <= maxStateFileBytes {
			return raw, nil
		}
	}
	return nil, errFileTooLarge
}

func slugify(s string) string {
	var b strings.Builder
	b.WriteString("recipe-")
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if b.Len() > 7 && !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) < 8 {
		return fmt.Sprintf("recipe-%d", time.Now().Unix()%100000)
	}
	if len(out) > 40 {
		out = strings.Trim(out[:40], "-")
	}
	return out
}

func splitDirs(raw string) []string {
	home, _ := os.UserHomeDir()
	var out []string
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n'
	}) {
		p := strings.TrimSpace(part)
		if home != "" && strings.HasPrefix(p, "~/") {
			p = filepath.Join(home, strings.TrimPrefix(p, "~/"))
		}
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// store persists State in <dir>/search_as_code_state.json with flock synchronization.
type store struct {
	mu          sync.Mutex
	dir         string
	mem         []byte
	seen        stamp
	now         func() time.Time
	machines    []string
	hasMachines bool
}

func (s *store) setMachinesLocked(ids []string) {
	s.machines = cleanMachines(ids)
	s.hasMachines = true
}

// machinesAllowedLocked verifies (while s.mu is held) that every remote machine in runs is still selected.
// If the fleet that executed the search was detached by a re-init, it checks the latest configured machine list.
func (s *store) machinesAllowedLocked(f *fleet, runs []MachineRun) bool {
	for _, m := range runs {
		if m.ID == "" {
			continue
		}
		if f == nil || f.isDetached() {
			if !s.hasMachines || !slices.Contains(s.machines, m.ID) {
				return false
			}
			continue
		}
		if !f.isSelected(m.ID) {
			return false
		}
	}
	return true
}

type stamp struct {
	mod  time.Time
	size int64
}

func newStore(dir string) *store { return &store{dir: dir, now: time.Now} }

func (s *store) path() string { return filepath.Join(s.dir, stateFile) }

func (s *store) read(f func(st *State)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load()
	if err != nil {
		return err
	}
	f(st)
	return nil
}

func (s *store) update(f func(st *State, now time.Time) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir != "" {
		if err := os.MkdirAll(s.dir, 0o700); err != nil {
			return withoutPath(err)
		}
		lock, err := os.OpenFile(filepath.Join(s.dir, ".search_as_code.lock"), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return withoutPath(err)
		}
		if err := lockFileExclusive(lock); err != nil {
			_ = lock.Close()
			return withoutPath(err)
		}
		defer func() {
			_ = unlockFile(lock)
			_ = lock.Close()
		}()
	}
	st, err := s.load()
	if err != nil {
		return err
	}
	if err := f(st, s.now().UTC()); err != nil {
		return err
	}
	return s.save(st)
}

func (s *store) changed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.stat()
	if now == s.seen {
		return false
	}
	s.seen = now
	return true
}

func (s *store) stat() stamp {
	if s.dir == "" {
		return stamp{}
	}
	fi, err := os.Stat(s.path())
	if err != nil {
		return stamp{}
	}
	return stamp{fi.ModTime(), fi.Size()}
}

func (s *store) load() (*State, error) {
	raw := s.mem
	if s.dir != "" {
		s.seen = s.stat()
		var err error
		raw, err = readRegularFileBounded(s.path(), maxStateFileBytes)
		if errors.Is(err, os.ErrNotExist) {
			raw = nil
		} else if err != nil {
			return nil, fmt.Errorf("搜索状态文件无法读取（文件保持原样）：%w", err)
		}
	}
	st := &State{DefaultScope: "conversation", Recipes: []*Recipe{}, History: []RunSummary{}}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, st); err != nil {
			return nil, fmt.Errorf("搜索状态文件无法读取（文件保持原样）：%v", err)
		}
	}
	st.Recipes = slices.DeleteFunc(st.Recipes, func(r *Recipe) bool { return r == nil })
	if st.LastRun != nil {
		st.LastRun.Hits = slices.DeleteFunc(st.LastRun.Hits, func(h *SearchHit) bool { return h == nil })
	}
	if !isValidScope(st.DefaultScope) {
		st.DefaultScope = "conversation"
	}
	return st, nil
}

func (s *store) save(st *State) error {
	raw, err := marshalPersistedState(st)
	if err != nil {
		return err
	}
	if int64(len(raw))+1 > maxStateFileBytes {
		return errFileTooLarge
	}
	if s.dir == "" {
		s.mem = raw
		return nil
	}
	err = writeFileAtomic(s.path(), append(raw, '\n'), 0o600)
	if err != nil {
		return err
	}
	s.seen = s.stat()
	return nil
}

// locatorFile is where the extension the hub runs leaves its data directory for `search-as-code mcp` on the same computer.
var locatorFile = func() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "persona-search-as-code", "data-dir")
}

func rememberDataDir(dir string) {
	if path := locatorFile(); path != "" && dir != "" {
		if os.MkdirAll(filepath.Dir(path), 0o700) == nil {
			_ = writeFileAtomic(path, []byte(dir+"\n"), 0o600)
		}
	}
}

func dataDir(flagDir string) (string, error) {
	if flagDir != "" {
		return flagDir, nil
	}
	if d := strings.TrimSpace(os.Getenv("PERSONA_SEARCH_AS_CODE_DATA")); d != "" {
		return d, nil
	}
	if path := locatorFile(); path != "" {
		if raw, err := readRegularFileBounded(path, maxLocatorFileBytes); err == nil {
			if d := strings.TrimSpace(string(raw)); d != "" {
				if fi, err := os.Stat(d); err == nil && fi.IsDir() {
					return d, nil
				}
			}
		}
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("no data directory: pass --data or set PERSONA_SEARCH_AS_CODE_DATA (%w)", err)
	}
	return filepath.Join(dir, "persona-search-as-code", "data"), nil
}
