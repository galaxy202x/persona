package desk

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/hub"
)

type LauncherOption struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
	Agent       string `json:"agent,omitempty"`
	Model       string `json:"model,omitempty"`
	Source      string `json:"source,omitempty"`
}

type MachineOption struct {
	ID              string           `json:"id"`
	Name            string           `json:"name"`
	Online          bool             `json:"online"`
	OS              string           `json:"os,omitempty"`
	Kind            string           `json:"kind,omitempty"`
	Hostname        string           `json:"hostname,omitempty"`
	ActiveSessions  int              `json:"active_sessions"`
	DefaultLauncher string           `json:"default_launcher,omitempty"`
	Launchers       []LauncherOption `json:"launchers"`
	Inferred        bool             `json:"inferred,omitempty"`
}

type LeaderOption struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Project   string `json:"project,omitempty"`
	External  bool   `json:"external,omitempty"`
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

type SessionOption struct {
	Machine             string `json:"machine"`
	MachineName         string `json:"machine_name,omitempty"`
	Session             string `json:"session"`
	ParentSessionID     string `json:"parent_session_id,omitempty"`
	Title               string `json:"title"`
	State               string `json:"state"`
	Status              string `json:"status,omitempty"`
	Agent               string `json:"agent,omitempty"`
	Launcher            string `json:"launcher,omitempty"`
	Model               string `json:"model,omitempty"`
	Cwd                 string `json:"cwd,omitempty"`
	RepoRoot            string `json:"repo_root,omitempty"`
	Started             string `json:"started_at,omitempty"`
	Updated             string `json:"updated_at,omitempty"`
	StartError          string `json:"start_error,omitempty"`
	TurnError           string `json:"turn_error,omitempty"`
	TurnErrorKind       string `json:"turn_error_kind,omitempty"`
	PendingInteractions int    `json:"pending_interactions,omitempty"`
	Starting            bool   `json:"starting,omitempty"`
	BackgroundWorking   bool   `json:"background_working,omitempty"`
	Assistant           bool   `json:"assistant,omitempty"`
	IsSubagent          bool   `json:"is_subagent,omitempty"`
}

type InteractionOption struct {
	ID        string   `json:"id"`
	Machine   string   `json:"machine"`
	Session   string   `json:"session"`
	Kind      string   `json:"kind"` // permission | question | ...
	ToolName  string   `json:"tool_name,omitempty"`
	Summary   string   `json:"summary,omitempty"`
	Questions []string `json:"questions"`
	HighRisk  bool     `json:"high_risk"`
}

type Catalog struct {
	Machines     []MachineOption     `json:"machines"`
	Launchers    []LauncherOption    `json:"launchers"`
	Leaders      []LeaderOption      `json:"leaders"`
	Sessions     []SessionOption     `json:"sessions"`
	Interactions []InteractionOption `json:"interactions"`
	Degraded     []string            `json:"degraded"`
}

func isActiveSessionState(s hub.Session) bool {
	return s.Starting || s.State == "working" || s.State == "needs_you"
}

func addLauncherOpt(dst *[]LauncherOption, opt LauncherOption) {
	opt.Name = strings.TrimSpace(opt.Name)
	if opt.Name == "" {
		return
	}
	for i := range *dst {
		if (*dst)[i].Name == opt.Name {
			if (*dst)[i].DisplayName == "" {
				(*dst)[i].DisplayName = opt.DisplayName
			}
			if (*dst)[i].Model == "" {
				(*dst)[i].Model = opt.Model
			}
			if (*dst)[i].Agent == "" {
				(*dst)[i].Agent = opt.Agent
			}
			if (*dst)[i].Source == "" {
				(*dst)[i].Source = opt.Source
			}
			return
		}
	}
	*dst = append(*dst, opt)
}

func toLauncherOption(l hub.Launcher) LauncherOption {
	agent := first(l.Agent, l.AgentType)
	return LauncherOption{
		Name:        strings.TrimSpace(l.Name),
		DisplayName: strings.TrimSpace(l.DisplayName),
		Agent:       strings.TrimSpace(agent),
		Model:       strings.TrimSpace(l.Model),
		Source:      strings.TrimSpace(l.Source),
	}
}

// catalog aggregates available machines, launchers, direction leaders, and recent sessions; degrades gracefully on older Hub versions missing endpoints and never blocks the main view.
func (o *op) catalog() Catalog { return o.loadCatalog(true, false) }

// Summaries do not need global launchers and should not probe launchers per machine on legacy hosts.
func (o *op) summaryCatalog() Catalog { return o.loadCatalog(false, false) }

func (o *op) loadCatalog(withLaunchers, history bool) Catalog {
	cat := Catalog{
		Machines:     []MachineOption{},
		Launchers:    []LauncherOption{},
		Leaders:      []LeaderOption{},
		Sessions:     []SessionOption{},
		Interactions: []InteractionOption{},
		Degraded:     []string{},
	}
	byMachine := map[string]*MachineOption{}
	ensureMachine := func(id, name string, online, inferred bool) *MachineOption {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil
		}
		if m := byMachine[id]; m != nil {
			if !inferred && m.Inferred {
				m.Inferred = false
				m.Online = online
				if name != "" {
					m.Name = name
				}
			}
			return m
		}
		if name == "" {
			name = id
		}
		m := &MachineOption{ID: id, Name: name, Online: online, Inferred: inferred, Launchers: []LauncherOption{}}
		byMachine[id] = m
		return m
	}

	// 1. Fetch machines / launchers / sessions / leaders / interactions in parallel (each with bounded timeout fallback).
	var (
		wg              sync.WaitGroup
		hubMachines     []hub.Machine
		machinesErr     error
		hubLaunchers    []hub.Launcher
		launchersErr    error
		hubSessions     []hub.Session
		sessionsErr     error
		hubLeaders      []extLeaderItem
		leadersErr      error
		hubInteractions []hub.Interaction
		interactionsErr error
	)
	wg.Add(5)
	go func() {
		defer wg.Done()
		hubMachines, machinesErr = o.machines()
	}()
	go func() {
		defer wg.Done()
		if withLaunchers {
			hubLaunchers, launchersErr = o.launchers()
		}
	}()
	go func() {
		defer wg.Done()
		if history {
			hubSessions, sessionsErr = o.cache.sessions.get(o, "all_sessions", o.c.AllSessions)
		} else {
			hubSessions, sessionsErr = o.sessions()
		}
	}()
	go func() {
		defer wg.Done()
		ls, err := o.leaders()
		leadersErr = err
		if err == nil {
			for _, l := range ls {
				if l.Ended {
					continue
				}
				hubLeaders = append(hubLeaders, extLeaderItem{
					ID: l.ID, Title: first(l.Title, l.Name, l.ID), Project: l.Project,
					External: l.External, MachineID: l.MachineID, SessionID: l.SessionID,
				})
			}
		}
	}()
	go func() {
		defer wg.Done()
		hubInteractions, interactionsErr = o.interactions()
	}()
	wg.Wait()

	if machinesErr != nil {
		cat.Degraded = append(cat.Degraded, "machines")
	} else {
		for _, m := range hubMachines {
			if m.ID == "" {
				continue
			}
			opt := ensureMachine(m.ID, first(m.Name, m.Hostname, m.ID), m.Online, false)
			opt.OS = m.OS
			opt.Kind = m.Kind
			opt.Hostname = m.Hostname
			opt.DefaultLauncher = m.DefaultLauncher
		}
	}

	// 2. Merge active sessions while computing real-time load per machine.
	if sessionsErr != nil {
		cat.Degraded = append(cat.Degraded, "sessions")
	} else {
		hubSessions = slices.Clone(hubSessions)
		slices.SortStableFunc(hubSessions, func(a, b hub.Session) int {
			return parseTimeFlex(first(b.Updated, b.Started)).Compare(parseTimeFlex(first(a.Updated, a.Started)))
		})
		for _, s := range hubSessions {
			if s.Machine == "" {
				continue
			}
			m := ensureMachine(s.Machine, s.Machine, s.State != "offline", true)
			if isActiveSessionState(s) && m != nil {
				m.ActiveSessions++
			}
			if withLaunchers && s.Launcher != "" && m != nil {
				opt := LauncherOption{Name: s.Launcher, Model: s.Model, Source: "session"}
				addLauncherOpt(&m.Launchers, opt)
				addLauncherOpt(&cat.Launchers, opt)
			}

			mName := s.Machine
			if m != nil && m.Name != "" {
				mName = m.Name
			}
			cat.Sessions = append(cat.Sessions, SessionOption{
				Machine:             s.Machine,
				MachineName:         mName,
				Session:             s.ID,
				ParentSessionID:     s.ParentSessionID,
				Title:               first(s.Title, s.ID),
				State:               s.State,
				Status:              s.Status,
				Agent:               s.Agent,
				Launcher:            s.Launcher,
				Model:               s.Model,
				Cwd:                 s.Cwd,
				RepoRoot:            s.RepoRoot,
				Started:             s.Started,
				Updated:             s.Updated,
				StartError:          s.StartError,
				TurnError:           s.TurnError,
				TurnErrorKind:       s.TurnErrorKind,
				PendingInteractions: s.PendingInteractions,
				Starting:            s.Starting,
				BackgroundWorking:   s.BackgroundWorking,
				Assistant:           s.Assistant,
				IsSubagent:          s.IsSubagent,
			})
		}
	}

	if interactionsErr != nil {
		cat.Degraded = append(cat.Degraded, "interactions")
	} else {
		for _, it := range hubInteractions {
			if it.ID == "" {
				continue
			}
			qs := []string{}
			for _, q := range it.Questions {
				if strings.TrimSpace(q.Question) != "" {
					qs = append(qs, strings.TrimSpace(q.Question))
				}
			}
			highRisk := highRiskKind(it.Kind)
			cat.Interactions = append(cat.Interactions, InteractionOption{
				ID:        it.ID,
				Machine:   it.MachineID,
				Session:   it.SessionID,
				Kind:      it.Kind,
				ToolName:  it.ToolName,
				Summary:   clip(it.Summary, 400),
				Questions: qs,
				HighRisk:  highRisk,
			})
		}
	}

	// 3. Merge the launcher catalog; if global /api/v1/launchers is unavailable, fall back to bounded probing of online machines.
	if launchersErr == nil {
		for _, l := range hubLaunchers {
			if l.Hidden || strings.TrimSpace(l.Name) == "" {
				continue
			}
			opt := toLauncherOption(l)
			addLauncherOpt(&cat.Launchers, opt)
			if len(l.Machines) == 0 {
				for _, m := range byMachine {
					addLauncherOpt(&m.Launchers, opt)
				}
				continue
			}
			for _, mid := range l.Machines {
				if m := ensureMachine(mid, mid, false, true); m != nil {
					addLauncherOpt(&m.Launchers, opt)
				}
			}
		}
	} else {
		// Probe at most 6 known online machines concurrently with a short timeout to avoid blocking.
		var onlineIDs []string
		for _, m := range byMachine {
			if m.Online && !m.Inferred {
				onlineIDs = append(onlineIDs, m.ID)
			}
		}
		slices.Sort(onlineIDs)
		if len(onlineIDs) > 6 {
			onlineIDs = onlineIDs[:6]
		}
		probed := false
		if len(onlineIDs) > 0 {
			pctx, cancel := context.WithTimeout(o, 2500*time.Millisecond)
			var mu sync.Mutex
			var pwg sync.WaitGroup
			for _, mid := range onlineIDs {
				pwg.Add(1)
				go func(id string) {
					defer pwg.Done()
					list, def, err := o.c.MachineLaunchers(pctx, id)
					if err != nil {
						return
					}
					mu.Lock()
					defer mu.Unlock()
					probed = true
					m := byMachine[id]
					if m == nil {
						return
					}
					if def != "" {
						m.DefaultLauncher = def
					}
					for _, l := range list {
						if l.Hidden || strings.TrimSpace(l.Name) == "" {
							continue
						}
						opt := toLauncherOption(l)
						addLauncherOpt(&m.Launchers, opt)
						addLauncherOpt(&cat.Launchers, opt)
					}
				}(mid)
			}
			pwg.Wait()
			cancel()
		}
		if !probed {
			cat.Degraded = append(cat.Degraded, "launchers")
		}
	}

	// 4. Backfill previously used machines and launchers from saved project configs, working directories, and scheduled jobs so legacy data is preserved.
	for id, local := range o.state.Projects {
		if id == "" || local == nil {
			continue
		}
		if local.Settings.Machine != "" {
			m := ensureMachine(local.Settings.Machine, local.Settings.Machine, false, true)
			if local.Settings.Launcher != "" && m != nil {
				opt := LauncherOption{Name: local.Settings.Launcher, Source: "saved"}
				addLauncherOpt(&m.Launchers, opt)
				addLauncherOpt(&cat.Launchers, opt)
			}
		} else if local.Settings.Launcher != "" {
			addLauncherOpt(&cat.Launchers, LauncherOption{Name: local.Settings.Launcher, Source: "saved"})
		}
		for _, d := range local.Dirs {
			if mid, _, ok := strings.Cut(d, ":"); ok && mid != "" {
				ensureMachine(mid, mid, false, true)
			}
		}
		for _, j := range local.Jobs {
			if j.Machine != "" {
				m := ensureMachine(j.Machine, j.Machine, false, true)
				if j.Launcher != "" && m != nil {
					opt := LauncherOption{Name: j.Launcher, Source: "saved"}
					addLauncherOpt(&m.Launchers, opt)
					addLauncherOpt(&cat.Launchers, opt)
				}
			}
		}
	}

	// 5. Direction leader list.
	if leadersErr != nil {
		cat.Degraded = append(cat.Degraded, "leaders")
	} else {
		for _, l := range hubLeaders {
			cat.Leaders = append(cat.Leaders, LeaderOption{
				ID: l.ID, Title: first(l.Title, l.ID), Project: l.Project,
				External: l.External, MachineID: l.MachineID, SessionID: l.SessionID,
			})
		}
		slices.SortFunc(cat.Leaders, func(a, b LeaderOption) int {
			return cmp.Or(strings.Compare(a.Title, b.Title), strings.Compare(a.ID, b.ID))
		})
	}

	// 6. Stable sort: online first -> fewer running tasks -> name.
	for _, m := range byMachine {
		slices.SortFunc(m.Launchers, func(a, b LauncherOption) int {
			return strings.Compare(a.Name, b.Name)
		})
		cat.Machines = append(cat.Machines, *m)
	}
	slices.SortFunc(cat.Machines, func(a, b MachineOption) int {
		if a.Online != b.Online {
			if a.Online {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.ActiveSessions, b.ActiveSessions), strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID))
	})
	slices.SortFunc(cat.Launchers, func(a, b LauncherOption) int {
		return strings.Compare(a.Name, b.Name)
	})
	return cat
}

type extLeaderItem struct {
	ID, Title, Project, MachineID, SessionID string
	External                                 bool
}

// pickMachine selects an execution machine by explicit override -> project default -> least-loaded online machine with a project dir -> least-loaded online machine, and returns its cwd.
func (o *op) pickMachine(p project, requested, requestedCwd string) (string, string) {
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
		return req, first(strings.TrimSpace(requestedCwd), dirByMachine[req])
	}
	if req == "" && p.Settings.Machine != "" && p.Settings.Machine != "auto" {
		return p.Settings.Machine, first(strings.TrimSpace(requestedCwd), dirByMachine[p.Settings.Machine])
	}
	cat := o.catalog()
	// Prefer the least-loaded online machine that has a configured project directory.
	for _, m := range cat.Machines {
		if m.Online && dirByMachine[m.ID] != "" {
			return m.ID, first(strings.TrimSpace(requestedCwd), dirByMachine[m.ID])
		}
	}
	// Next, pick any machine with a configured project directory (e.g., legacy Hub without machines.read).
	if len(p.Dirs) > 0 {
		if m, path, ok := strings.Cut(p.Dirs[0], ":"); ok && m != "" {
			return m, first(strings.TrimSpace(requestedCwd), path)
		}
	}
	// Finally, fall back to the first online machine.
	for _, m := range cat.Machines {
		if m.Online {
			return m.ID, strings.TrimSpace(requestedCwd)
		}
	}
	return p.Settings.Machine, strings.TrimSpace(requestedCwd)
}

func highRiskKind(kind string) bool {
	k := strings.ToLower(kind)
	return strings.Contains(k, "permission") || strings.Contains(k, "approval") || strings.Contains(k, "danger")
}

// Filter sessions for display only; ownership resolution, risk checks, and explicit history queries still use the full catalog.
func (c Catalog) recentSessions(now time.Time, limit int) []SessionOption {
	out := []SessionOption{}
	for _, offline := range []bool{false, true} {
		for _, s := range c.Sessions {
			if strings.EqualFold(s.State, "offline") != offline {
				continue
			}
			if offline && parseTimeFlex(first(s.Updated, s.Started)).Before(now.Add(-72*time.Hour)) {
				continue
			}
			out = append(out, s)
			if len(out) == limit {
				return out
			}
		}
	}
	return out
}
func (c Catalog) web(now time.Time) Catalog {
	c.Sessions = c.recentSessions(now, 80)
	return c
}
func (c Catalog) compact(now time.Time) dto {
	machines, sessions := []dto{}, []dto{}
	for _, m := range c.Machines {
		machines = append(machines, dto{"id": m.ID, "name": clip(m.Name, 50), "online": m.Online, "active_sessions": m.ActiveSessions, "default_launcher": m.DefaultLauncher})
	}
	for _, s := range c.recentSessions(now, 30) {
		sessions = append(sessions, dto{"machine": s.Machine, "session": s.Session, "title": clip(s.Title, 48), "state": s.State, "updated_at": s.Updated})
	}
	return dto{"machines": machines, "sessions": sessions, "degraded": c.Degraded}
}
