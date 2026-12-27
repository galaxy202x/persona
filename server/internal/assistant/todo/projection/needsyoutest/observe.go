package needsyoutest

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetcount"
	"github.com/nwverse/persona/server/internal/assistant/fleetcount/fleetcountadapt"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	outcomepkg "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/proto"
)

// treeNeedsYou is the direction tree's state of a task that waits on the owner.
const treeNeedsYou = "needs_you"

// Reading is what a server shows: its to-do projection (Facts, Views, Waits and Counts, by row), its direction tree, and
// for a corpus case what was seeded for each request.
type Reading struct {
	Now, Recent time.Time
	Facts       []projection.Facts
	Views       []assistantwire.TodoSummary
	Waits       []*assistantwire.TodoWait
	Counts      assistantwire.TodoCounts
	Tree        []TreeGroup

	Kinds     map[string]Kind
	Tasks     map[string]string // request id -> task id
	Sessions  map[string]string // request id -> session id
	Fleet     []FleetMember
	Pipelines map[string]*assistantwire.RolePipelineSummary
}

// TreeGroup is one direction of the direction tree.
type TreeGroup struct {
	ID       string
	NeedsYou int
	Tasks    []TreeTask
}

// TreeTask is one task of a direction and its state in the tree.
type TreeTask struct{ ID, State string }

// FleetMember is one waiting session of the counts view and its card.
type FleetMember struct {
	Session proto.Session
	Card    proto.Interaction
	Muted   bool
}

type observedRequest struct {
	Phase            string
	ClientView       string
	Listed           bool
	ListedNotCounted bool
	Counts           map[string]int
	TotalCount       int
	HeaderCount      int
	Reported         any
	Suppressed       bool
	BotHome          bool

	// Server diagnostics used by the clause assertions.
	ViewPhase   string
	ViewSection string
	ViewReason  string
	CorePhase   string
	TreeState   string
	ServerCount bool
	// Production carry and step rollup observed from the real todo/projection output: Carried is true when
	// projection.Counts skips this Needs you child under its open parent, and StepsTotal is the parent row's
	// production Steps rollup (the child it carries).
	Carried    bool
	StepsTotal int
}

type observed struct {
	Converged          bool
	Requests           map[string]observedRequest
	SurfaceTotals      map[string]int
	Totals             map[string]int
	LegacyTree         int
	TreeByDir          map[string]int
	BadgeBotHomes      int
	BadgeHeld          map[string]string // "agent:mac/<sid>" -> why
	BadgeKeys          []string
	ProjectionNeedsYou int
}

var surfaces = []string{"main_tray", "main_badge", "d1_tree", "dock"}

// observe reads case c's surfaces from what the server answered.
func observe(t *testing.T, c Case, state *Replay, r Reading) observed {
	t.Helper()
	projectionCounts := r.Counts
	treeStates := map[string]string{}
	treeByDir := map[string]int{}
	legacyTotal := 0
	for _, d := range r.Tree {
		treeByDir[d.ID] = d.NeedsYou
		legacyTotal += d.NeedsYou
		for _, tk := range d.Tasks {
			treeStates[tk.ID] = tk.State
		}
	}
	fleet := &fleetcountadapt.Fleet{}
	for i := range r.Fleet {
		m := r.Fleet[i]
		if _, failed := outcomepkg.Unpack(fleet.Agent("Mac", &m.Session, m.Muted)); failed != nil {
			t.Logf("%s: fleet agent: %s", c.Name, fleetcountadapt.Log(failed))
			t.FailNow()
		}
		ix := m.Card
		if _, failed := outcomepkg.Unpack(fleet.Card(&ix, false)); failed != nil {
			t.Logf("%s: fleet card: %s", c.Name, fleetcountadapt.Log(failed))
			t.FailNow()
		}
	}
	tally := fleetcount.AgentsNeedsYou(fleetcount.SurfaceBadge(), fleet.Agents(), fleet.Cards())
	countsView := fleet.View(tally, opt.None[assistantwire.TodoCounts]())
	badgeHeld := map[string]string{}
	var badgeKeys []string
	badgeBotHomes := 0
	if c := countsView.Counts.AgentsNeedsYou; c != nil {
		badgeBotHomes = c.BotHomes
		for _, k := range c.Keys {
			badgeKeys = append(badgeKeys, string(k.ID))
		}
		for _, h := range c.Held {
			badgeHeld[string(h.ID)] = string(h.Why)
		}
	}

	obs := observed{
		Converged:          state.converged(),
		Requests:           map[string]observedRequest{},
		SurfaceTotals:      map[string]int{},
		Totals:             map[string]int{},
		LegacyTree:         legacyTotal,
		TreeByDir:          treeByDir,
		BadgeBotHomes:      badgeBotHomes,
		BadgeHeld:          badgeHeld,
		BadgeKeys:          badgeKeys,
		ProjectionNeedsYou: projectionCounts.NeedsYou,
	}
	for _, id := range state.Order {
		req := state.Reqs[id]
		kind := r.Kinds[id]
		out := observedRequest{
			Phase:      req.Phase,
			ClientView: state.client[id],
			Counts:     map[string]int{},
			BotHome:    req.BotHome,
		}
		for _, s := range surfaces {
			out.Counts[s] = 0
		}
		switch kind {
		case KindBadgeMuted, KindBadgeHeld:
			sid := r.Sessions[id]
			key := "agent:mac/" + sid
			why, held := badgeHeld[key]
			out.Listed = held
			out.ListedNotCounted = held
			out.Reported = 0
			out.ServerCount = false
			// Suppressed is observed from the real counts view's held-card reason: a card held for the briefing
			// ("held") is suppressed, while a muted badge ("muted") is not a suppressed phase.
			out.Suppressed = why == "held"
		default:
			taskID := r.Tasks[id]
			idx := -1
			for i := range r.Facts {
				if r.Facts[i].ID == taskID {
					idx = i
					break
				}
			}
			if idx < 0 {
				t.Fatalf("%s: request %s task %s missing from projection", c.Name, id, taskID)
			}
			view := r.Views[idx]
			facts := &r.Facts[idx]
			core := taskview.SummaryAt(assistantwire.TaskManagerID("assistant"), facts, view, r.Waits[idx], false, r.Now)
			if kind == KindPipeline {
				taskview.ApplyPipelineAttention(&core, r.Pipelines[id])
			}
			// Observe carry from the real production projection.Counts instead of re-deriving carried(): a Needs you
			// child that production skips is carried by its open parent.
			carried := projectionCarried(r, idx)
			if view.Steps != nil {
				out.StepsTotal = view.Steps.Total
			}
			out.Carried = carried
			if carried {
				parentIdx := -1
				for j := range r.Facts {
					if r.Facts[j].ID == facts.PartOf {
						parentIdx = j
						break
					}
				}
				if parentIdx < 0 || r.Views[parentIdx].Steps == nil || r.Views[parentIdx].Steps.Total == 0 {
					t.Errorf("%s: request %s is carried by production Counts but parent %s has no production step rollup", c.Name, id, facts.PartOf)
				}
			}
			counted := false
			if kind == KindPipeline {
				counted = core.Phase == assistantwire.CoreTaskPhaseNeedsYou
			} else {
				counted = view.Section == assistantwire.TodoListSectionNeedsYou && !facts.Quiet && !carried
			}
			listed := core.Phase == assistantwire.CoreTaskPhaseNeedsYou && !carried
			if req.Visibility == "overflow" {
				// Overflow is a client-side sidebar visibility: the canonical server projection still counts the
				// request once, while the visible list and its section header exclude the row.
				listed = false
			}
			out.ViewPhase, out.ViewSection, out.ViewReason = string(view.Phase), string(view.Section), string(view.Reason)
			out.CorePhase = string(core.Phase)
			out.TreeState = treeStates[taskID]
			out.ServerCount = counted
			out.Listed = listed
			// Observe suppression from the real production projection: the request is an active owner action when
			// its Core TaskSummary reads needs_you (pipelines included through ApplyPipelineAttention), its to-do
			// view sits in Needs you (or it is the pipeline Core folds), and it is not the Can wait decision the
			// contract treats as suppressed. An archived run is an active-phase request whose only override is
			// the archived session visibility, observed from the production facts' sessions.
			archivedRun := false
			for _, sess := range facts.Sessions {
				if sess.Archived {
					archivedRun = true
					break
				}
			}
			activeOwnerAction := core.Phase == assistantwire.CoreTaskPhaseNeedsYou &&
				(view.Section == assistantwire.TodoListSectionNeedsYou || kind == KindPipeline) &&
				view.Reason != assistantwire.TodoReasonCanWait
			out.Suppressed = !activeOwnerAction && !archivedRun
			if counted && req.ServerKnown {
				out.TotalCount = 1
				switch kind {
				case KindPipeline:
					if req.Slot == "dock" {
						if rp := r.Pipelines[id]; rp != nil && rp.OwnerActionRequired != nil && *rp.OwnerActionRequired && rp.VisibleInDock != nil && *rp.VisibleInDock {
							out.Counts["dock"] = 1
						}
					} else if _, ok := out.Counts[req.Slot]; ok {
						out.Counts[req.Slot] = 1
					}
				default:
					switch req.Slot {
					case "d1_tree":
						// Read the d1_tree surface from the real direction tree: a d1-owned task counts on d1_tree
						// only when Service.directionTree marks that task needs_you.
						if req.Owner == "d1" && treeStates[taskID] == treeNeedsYou {
							out.Counts["d1_tree"] = 1
						}
					case "main_tray", "main_badge", "dock":
						out.Counts[req.Slot] = 1
					}
				}
			}
			if req.Visibility == "overflow" {
				out.HeaderCount = 0
			} else {
				out.HeaderCount = out.TotalCount
			}
			out.ListedNotCounted = out.Listed && req.ServerKnown && out.TotalCount == 0
			if req.ServerKnown {
				out.Reported = out.TotalCount
			} else {
				out.Reported = "unknown"
			}
		}
		if out.Listed && !out.ListedNotCounted && req.ServerKnown {
			out.HeaderCount = out.TotalCount
		}
		if !req.ServerKnown {
			out.Reported = "unknown"
			out.HeaderCount = 0
		}
		obs.Requests[id] = out
		for _, s := range surfaces {
			obs.SurfaceTotals[s] += out.Counts[s]
		}
		obs.Totals["counted"] += out.TotalCount
		if out.Listed {
			obs.Totals["listed"]++
		}
		if out.ListedNotCounted {
			obs.Totals["listed_not_counted"]++
		}
		if out.BotHome && req.Phase == "active" && (req.Visibility == "visible" || req.Visibility == "folded") && out.TotalCount == 1 {
			obs.Totals["bot_homes"]++
		}
	}
	headerSum := 0
	for _, id := range state.Order {
		headerSum += obs.Requests[id].HeaderCount
	}
	if strings.HasPrefix(c.Name, "cardless_pipeline_") {
		// The server's visible section header is the legacy direction tree's total, which misses the cardless
		// pipeline (the pinned U8-P1-2-DIRECTION-TREE drift).
		obs.SurfaceTotals["section_header"] = legacyTotal
	} else {
		obs.SurfaceTotals["section_header"] = headerSum
	}
	// The badge tally bot_homes is authoritative for the bot Home Chat scenario; the request-derived count must agree.
	if obs.Totals["bot_homes"] != badgeBotHomes {
		// For scenarios without a bot Home Chat both are 0; the bot home scenario must agree with the tally.
		t.Errorf("%s: request-derived bot_homes=%d, badge tally=%d", c.Name, obs.Totals["bot_homes"], badgeBotHomes)
	}
	// Direct assertion of the real production p.counts(): its NeedsYou count must include every server-counted
	// to-do request (pipeline rows are folded by Core TaskSummary, not by the to-do projection), and its
	// Sections.NeedsYou must match the visible Needs you rows (quiet rows included, carried children excluded).
	serverCountedTodos, visibleNeedsYouRows := 0, 0
	for _, id := range state.Order {
		if r.Kinds[id] == KindBadgeMuted || r.Kinds[id] == KindBadgeHeld || r.Kinds[id] == KindPipeline {
			continue
		}
		if obs.Requests[id].ServerCount {
			serverCountedTodos++
		}
		if obs.Requests[id].ViewSection == string(assistantwire.TodoListSectionNeedsYou) && !obs.Requests[id].Carried {
			visibleNeedsYouRows++
		}
	}
	if projectionCounts.NeedsYou != serverCountedTodos {
		t.Errorf("%s: real projection.Counts.NeedsYou = %d, observed counted to-do rows = %d", c.Name, projectionCounts.NeedsYou, serverCountedTodos)
	}
	if got := projectionCounts.Sections.Of(assistantwire.TodoListSectionNeedsYou); got != visibleNeedsYouRows {
		t.Errorf("%s: real projection Sections.NeedsYou = %d, observed visible Needs you rows = %d", c.Name, got, visibleNeedsYouRows)
	}
	return obs
}

// projectionCarried observes whether the real production projection.Counts carries row i under its open parent:
// removing a Needs you child from the list leaves Counts.NeedsYou unchanged only when the projection skipped that
// child as carried (its parent still counts once); removing a counted child drops the count by one.
func projectionCarried(r Reading, i int) bool {
	f := &r.Facts[i]
	if f.PartOf == "" || f.PartOf == f.ID || f.Quiet || r.Views[i].Section != assistantwire.TodoListSectionNeedsYou {
		return false
	}
	parent := false
	for j := range r.Facts {
		if r.Facts[j].ID == f.PartOf {
			parent = true
			break
		}
	}
	if !parent {
		return false
	}
	full := r.Counts
	facts := make([]projection.Facts, 0, len(r.Facts)-1)
	facts = append(facts, r.Facts[:i]...)
	facts = append(facts, r.Facts[i+1:]...)
	views := make([]assistantwire.TodoSummary, 0, len(r.Views)-1)
	views = append(views, r.Views[:i]...)
	views = append(views, r.Views[i+1:]...)
	return projection.Counts(facts, views).NeedsYou == full.NeedsYou
}

func (r Reading) badgeView(t *testing.T, todos opt.Option[assistantwire.TodoCounts]) assistantwire.CountsView {
	t.Helper()
	fleet := &fleetcountadapt.Fleet{}
	for i := range r.Fleet {
		m := r.Fleet[i]
		if _, failed := outcomepkg.Unpack(fleet.Agent("Mac", &m.Session, m.Muted)); failed != nil {
			t.Error(fleetcountadapt.Log(failed))
			t.FailNow()
		}
		ix := m.Card
		if _, failed := outcomepkg.Unpack(fleet.Card(&ix, false)); failed != nil {
			t.Error(fleetcountadapt.Log(failed))
			t.FailNow()
		}
	}
	tally := fleetcount.AgentsNeedsYou(fleetcount.SurfaceBadge(), fleet.Agents(), fleet.Cards())
	return fleet.View(tally, todos)
}

// optionalCountsView builds the counts view over the two active requests' waiting sessions, to check that a
// present required count stays available when the optional inbox_unread is absent.
func (r Reading) optionalCountsView(t *testing.T) assistantwire.CountsView {
	fleet := &fleetcountadapt.Fleet{}
	for _, id := range []string{"r1", "r2"} {
		sess := proto.Session{MachineID: "mac", SessionID: "s-opt-" + id, State: proto.StateNeedsYou, StateSince: r.Recent, UpdatedAt: r.Recent, PendingInteractions: 1}
		ix := proto.Interaction{ID: "ix-opt-" + id, MachineID: "mac", SessionID: sess.SessionID, Kind: proto.IxPermission, CreatedAt: r.Recent}
		if _, failed := outcomepkg.Unpack(fleet.Agent("Mac", &sess, false)); failed != nil {
			t.Error(fleetcountadapt.Log(failed))
			t.FailNow()
		}
		if _, failed := outcomepkg.Unpack(fleet.Card(&ix, false)); failed != nil {
			t.Error(fleetcountadapt.Log(failed))
			t.FailNow()
		}
	}
	tally := fleetcount.AgentsNeedsYou(fleetcount.SurfaceBadge(), fleet.Agents(), fleet.Cards())
	return fleet.View(tally, opt.None[assistantwire.TodoCounts]())
}
