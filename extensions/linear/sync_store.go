package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	syncOff    = "off"    // nothing is read or written (the default)
	syncManual = "manual" // only what the owner picks
	syncAuto   = "auto"   // the owner's new to-dos and new Linear issues too

	statusOpen      = "open"
	statusDone      = "done"
	statusCancelled = "cancelled"

	fieldTitle  = "title"
	fieldStatus = "status"
	fieldPlace  = "place"

	fromPersona = "persona"
	fromLinear  = "linear"

	// Notices: what a link has to tell the owner. All but noticeHeld and noticeRefused of an
	// open link end it.
	noticeHeld           = "held"            // the title may hold something that must stay in Persona
	noticeRefused        = "refused"         // Linear or Persona refused a change
	noticeLinearDeleted  = "linear_deleted"  // the issue is gone; the to-do stays
	noticePersonaDeleted = "persona_deleted" // the to-do is gone; the issue stays
	noticeWorkspace      = "workspace"       // the API key now belongs to another workspace
	noticeUnlinked       = "unlinked"        // the owner took the link apart

	syncLinksMost = 5000
)

// syncSide is one side's synced fields. Version is that side's own change time, kept to show
// and to trace; what changed is decided by the values.
type syncSide struct {
	Title   string `json:"title"`
	Status  string `json:"status"`
	Place   string `json:"place,omitempty"` // the bound project it is in
	Version string `json:"version,omitempty"`
}

func (s syncSide) get(field string) string {
	switch field {
	case fieldTitle:
		return s.Title
	case fieldPlace:
		return s.Place
	}
	return s.Status
}

func (s *syncSide) set(field, value string) {
	switch field {
	case fieldTitle:
		s.Title = value
	case fieldPlace:
		s.Place = value
	default:
		s.Status = value
	}
}

// syncPending is a write recorded before it is sent. While it stands the outcome is unknown,
// and it is settled by reading the other side, never by sending it again.
type syncPending struct {
	Side  string `json:"side"`            // where it writes
	Field string `json:"field,omitempty"` // empty: creating the item
	Value string `json:"value,omitempty"`
	// Source is what the other side held when this was sent: the change it carries.
	Source string    `json:"source,omitempty"`
	At     time.Time `json:"at"`
}

type syncDiffer struct {
	Persona string `json:"persona"`
	Linear  string `json:"linear"`
}

// syncLink ties one to-do to one issue. An ended link stays as a record, so neither side is
// made again.
type syncLink struct {
	IssueID    string `json:"issue_id"` // chosen here before an issue is created
	TodoID     string `json:"todo_id,omitempty"`
	Identifier string `json:"identifier,omitempty"`
	URL        string `json:"url,omitempty"`
	From       string `json:"from"`
	Task       bool   `json:"task,omitempty"`    // an Agent's task: Linear never changes it
	Working    bool   `json:"working,omitempty"` // a checklist item with work handed over: only shown, too
	TeamID     string `json:"team_id,omitempty"`

	// The value each side had when they last agreed or were last written.
	Persona syncSide `json:"persona"`
	Linear  syncSide `json:"linear"`

	// Where the two were last seen: the to-do's direction and the issue's project, bound or not.
	Placed  bool   `json:"placed,omitempty"`
	Dir     string `json:"direction_id,omitempty"`
	Project string `json:"project_id,omitempty"`
	// Refused: the places between which a move was refused. It is not tried again by itself until
	// one of them changes; title and status go on.
	Refused *syncDiffer `json:"refused,omitempty"`

	Pending *syncPending `json:"pending,omitempty"`
	Tries   []time.Time  `json:"tries,omitempty"`  // when the hub was asked for its to-do, until it answers
	Unsure  bool         `json:"unsure,omitempty"` // something looks like that to-do, but may not be it
	// Conflicts: fields both sides changed. Hints: fields Linear changed on a task.
	Conflicts map[string]syncDiffer `json:"conflicts,omitempty"`
	Hints     map[string]syncDiffer `json:"hints,omitempty"`
	Notice    string                `json:"notice,omitempty"`
	Ended     bool                  `json:"ended,omitempty"`
	Paired    bool                  `json:"paired,omitempty"`   // both sides were there before the link
	Attached  bool                  `json:"attached,omitempty"` // the issue was given its link to the to-do
	Noted     bool                  `json:"noted,omitempty"`    // the other side carries the link back
	CreatedAt time.Time             `json:"created_at"`
}

type syncState struct {
	Mode   string `json:"mode"`
	TeamID string `json:"team_id,omitempty"`
	Team   string `json:"team,omitempty"`
	Notes  bool   `json:"notes,omitempty"` // send a personal to-do's short note
	// Checklist: also the owner's checklist items the hub does not mark as theirs. The apps make
	// such items, and so may another extension, which the hub cannot tell apart.
	Checklist bool      `json:"checklist,omitempty"`
	Since     time.Time `json:"since,omitzero"` // only items created from here on sync by themselves
	Scan      time.Time `json:"scan,omitzero"`  // new issues are looked for from here on
	Org       string    `json:"org,omitempty"`

	Links    map[string]syncLink    `json:"links"`              // by issue ID
	Choices  map[string]string      `json:"choices,omitempty"`  // the owner's answers waiting to be carried out, by issue ID
	Picks    []string               `json:"picks,omitempty"`    // to-dos the owner picked
	Held     map[string]string      `json:"held,omitempty"`     // to-dos not sent, by ID, with their title
	Next     string                 `json:"next,omitempty"`     // the linked issue the next run begins with
	Settled  string                 `json:"settled,omitempty"`  // the pair settled long ago the next run looks at first
	Alike    map[string]string      `json:"alike,omitempty"`    // to-dos not synced because their notes are those of an issue's to-do
	Bindings map[string]syncBinding `json:"bindings,omitempty"` // by project ID

	RetryAt time.Time `json:"retry_at,omitzero"`
	Fails   int       `json:"fails,omitempty"`
	LastRun time.Time `json:"last_run,omitzero"`
	LastErr string    `json:"last_err,omitempty"`
}

// syncStore keeps the state in the extension's data directory. Every change is on disk before
// the caller goes on.
type syncStore struct {
	mu     sync.Mutex
	path   string
	st     syncState
	broken bool // the file could not be read: nothing syncs and it is not overwritten
	gen    int  // counts the owner's changes to the settings
}

var errSyncRecord = errors.New("the to-do sync record cannot be read or saved")

func newSyncStore(path string) *syncStore {
	return &syncStore{path: path, st: syncState{Mode: syncOff, Links: map[string]syncLink{}}}
}

func openSyncStore(dir string) *syncStore {
	if dir == "" {
		return newSyncStore("")
	}
	s := newSyncStore(filepath.Join(dir, "todo-sync.json"))
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s
	}
	var st syncState
	if err != nil || json.Unmarshal(data, &st) != nil || !validSyncState(st) {
		s.broken = true
		return s
	}
	if st.Links == nil {
		st.Links = map[string]syncLink{}
	}
	s.st = st
	return s
}

func validSyncState(st syncState) bool {
	if st.Mode != syncOff && st.Mode != syncManual && st.Mode != syncAuto {
		return false
	}
	for id, l := range st.Links {
		if id == "" || l.IssueID != id || (l.From != fromPersona && l.From != fromLinear) {
			return false
		}
	}
	for id, b := range st.Bindings {
		if id == "" || b.ProjectID != id {
			return false
		}
	}
	return true
}

// snapshot is a copy safe to read while the sync runs.
func (s *syncStore) snapshot() (syncState, bool) {
	st, broken, _ := s.begin()
	return st, broken
}

// begin is a snapshot and the generation of the settings in it, taken together: what a run
// saves under that generation is refused once the settings have changed.
func (s *syncStore) begin() (syncState, bool, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, _ := json.Marshal(s.st)
	var out syncState
	_ = json.Unmarshal(data, &out)
	return out, s.broken, s.gen
}

// update applies a change and saves it; a change that cannot be saved is not kept.
func (s *syncStore) update(change func(*syncState)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.apply(change)
}

// updateAt is update for a run begun under generation gen.
func (s *syncStore) updateAt(gen int, change func(*syncState)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen != gen {
		return errSyncStopped
	}
	return s.apply(change)
}

// settings saves new settings and ends every run begun under the old ones in one step.
func (s *syncStore) settings(change func(*syncState)) error {
	return s.settingsIf(func(syncState) error { return nil }, change)
}

// settingsIf is settings, unless refuse finds a reason in the state it would be made on. A
// refused change leaves the runs begun before it alone.
func (s *syncStore) settingsIf(refuse func(syncState) error, change func(*syncState)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := refuse(s.st); err != nil {
		return err
	}
	s.gen++
	return s.apply(change)
}

func (s *syncStore) apply(change func(*syncState)) error {
	if s.broken {
		return errSyncRecord
	}
	before, _ := json.Marshal(s.st)
	change(&s.st)
	if err := saveJSON(s.path, s.st); err != nil {
		var old syncState
		_ = json.Unmarshal(before, &old)
		s.st = old
		return errSyncRecord
	}
	return nil
}

func (s *syncStore) generation() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen
}
