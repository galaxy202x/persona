package node

import (
	"cmp"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// The information categories of an assistant process's conversation (#13246, docs/extensions/extensions.md
// "Assistant"): next to PERSONA_SPACE and PERSONA_TRACK_KIND, the process gets PERSONA_CATEGORIES. Pure normalization,
// env extraction and strictness rules live in internal/node/assistant/categories.go; this file keeps only Node's lock
// and per-session state map. An idle process restarts when its categories become stricter. A working Claude process whose
// Bash commands read them live (updateLiveCategories) takes them in place, so background work never holds a message back;
// any other one refuses the message.

// categoriesEnv is the variable, and categoriesFileEnv the file a Claude process's Bash commands read it from.
const categoriesEnv, categoriesFileEnv = nodeassistant.CategoriesEnv, nodeclient.CategoriesFileEnv

// sessionCategoriesState is the last manager-attested categories state for one assistant conversation.
type sessionCategoriesState struct {
	value string
	known bool
}

func categoriesValue(cats []string) (string, bool) { return nodeassistant.CategoriesValue(cats) }

// setSessionCategories records the manager-attested categories for conversation id (assistant.send, session.send,
// assistant.model). An older manager that sends neither categories nor categories_unknown leaves existing state alone.
func (n *Node) setSessionCategories(id string, cats *[]string, unknown bool) {
	if id == "" || (!unknown && cats == nil) {
		return
	}
	var st sessionCategoriesState
	if !unknown && cats != nil {
		st.value, st.known = categoriesValue(*cats)
	}
	n.mu.Lock()
	if n.assistantState.assistantCategories == nil {
		n.assistantState.assistantCategories = map[string]sessionCategoriesState{}
	}
	n.assistantState.assistantCategories[id] = st
	n.mu.Unlock()
}

// failClosedUnattestedSessionCategories marks conversation id's categories as unknown (PERSONA_CATEGORIES unset)
// when recovery or cold start has no fresh manager attestation and no prior session state on this node.
func (n *Node) failClosedUnattestedSessionCategories(id string) {
	if id == "" {
		return
	}
	n.mu.Lock()
	if n.assistantState.assistantCategories == nil {
		n.assistantState.assistantCategories = map[string]sessionCategoriesState{}
	}
	if _, ok := n.assistantState.assistantCategories[id]; !ok {
		n.assistantState.assistantCategories[id] = sessionCategoriesState{}
	}
	n.mu.Unlock()
}

func (n *Node) processCategoriesLocked(cwd, session string) sessionCategoriesState {
	key := assistantPrepareDir(cwd)
	if session != "" {
		if st, ok := n.assistantState.assistantCategories[session]; ok {
			return st
		}
	}
	prep := n.assistantPrepared[key]
	return sessionCategoriesState{value: prep.categories, known: prep.categoriesKnown}
}

func (n *Node) processCategories(cwd, session string) (string, bool) {
	n.mu.Lock()
	st := n.processCategoriesLocked(cwd, session)
	n.mu.Unlock()
	return st.value, st.known
}

func categoriesFromEnv(env []string) sessionCategoriesState {
	v, ok := nodeassistant.CategoriesFromEnv(env)
	return sessionCategoriesState{value: v, known: ok}
}

func categoriesStricter(have, want sessionCategoriesState) bool {
	return nodeassistant.CategoriesStricter(have.value, have.known, want.value, want.known)
}

// currentCategories is what commands p starts now get. It moves only for a process that reads them live.
func (p *assistantProc) currentCategories() sessionCategoriesState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.categories
}

// noteLiveCategories: the SessionStart hook of the process that owns file made its Bash commands read them from it.
func noteLiveCategories(file string) {
	liveAssistants.Range(func(k, _ any) bool {
		if p := k.(*assistantProc); file != "" && p.categoriesFile == file {
			p.mu.Lock()
			p.categoriesLive = true
			p.mu.Unlock()
		}
		return true
	})
}

// updateLiveCategories gives the commands p starts from now on the categories its conversation has now, without a new
// process, and reports whether they have them. False: p's commands do not read them live (an older hook, Codex, Windows).
func (n *Node) updateLiveCategories(p *assistantProc, cwd string) bool {
	n.mu.Lock()
	want := n.processCategoriesLocked(cmp.Or(cwd, p.cwd), p.id)
	n.mu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.categoriesLive || want != p.categories && nodeassistant.WriteCategoriesFile(p.categoriesFile, want.value, want.known) != nil {
		return false
	}
	p.categories = want
	return true
}

func (n *Node) categoriesStale(p *assistantProc, cwd string) bool {
	if p == nil || p.guest {
		return false
	}
	n.mu.Lock()
	want := n.processCategoriesLocked(cmp.Or(cwd, p.cwd), p.id)
	n.mu.Unlock()
	return categoriesStricter(p.currentCategories(), want)
}

func (n *Node) categoriesStaleSpareLocked(p *assistantProc) bool {
	if p == nil || p.guest {
		return false
	}
	return p.currentCategories() != n.processCategoriesLocked(p.cwd, "")
}

func (n *Node) categoriesChangeWord(p *assistantProc, cwd string) string {
	n.mu.Lock()
	want := n.processCategoriesLocked(cmp.Or(cwd, p.cwd), p.id)
	n.mu.Unlock()
	have := p.currentCategories()
	return runtimeextras.CategoriesChangeWord(have.value, have.known, want.value, want.known, categoriesStricter(have, want))
}
