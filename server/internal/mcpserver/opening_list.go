package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// openingDoc is the document of a conversation's frozen tool list (its opening record, node/assistant/opening_lists.go):
// the tools/list result and the initialize instructions its first process sent. It is kept and sent back as it is, so a
// later process, an upgraded one too, answers with the same bytes.
type openingDoc struct {
	Instructions string          `json:"instructions,omitempty"`
	Result       json.RawMessage `json:"result"`
}

type openingResult struct {
	Tools []struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"inputSchema"`
		Meta        map[string]any  `json:"_meta"`
	} `json:"tools"`
	Meta map[string]bool `json:"_meta"`
}

// keepsOpeningList says whether this server advertises an owner's conversation's own full list. A supervision round's,
// a routine's and a guest's narrower lists, the alias registration and a program that takes the tools unfolded do not.
func keepsOpeningList() bool {
	return isAssistant() && !isGuest() && toolSet() == "" && mcpScope() == "" && !foldAliasMode() && !plain() && !codexReadonlyRoutine()
}

// offerOpeningList has the node record the list this connection is about to advertise for the first time, and pins the
// one it answers with. A list without persona_tool_call stays live: a tool added later could not be reached from it.
func offerOpeningList(ctx context.Context, snapshot toolSnapshot) toolSnapshot {
	s := sotaState(ctx)
	if s == nil || snapshot.listed != nil || !keepsOpeningList() || !hasAdvertisedTool(snapshot.Tools, foldCallTool) {
		return snapshot
	}
	result, err := json.Marshal(snapshot.listResult())
	if err != nil {
		return snapshot
	}
	doc, err := json.Marshal(openingDoc{Instructions: s.initialized(), Result: result})
	if err != nil {
		return snapshot
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	line, err := dialNode(ctx, map[string]any{"kind": "mcp.opening_list", "away_ok": true, "assistant": true, "session_id": sessionID(),
		"pane": nodeclient.HookPane(os.Getenv), "input": map[string]string{"opening_list": string(doc)}})
	var reply assistantwire.MCPOpeningList
	if err != nil || json.Unmarshal(line, &reply) != nil || !reply.Pinned {
		return snapshot
	}
	return s.pin(reply.List)
}

// pinnedTo is the live snapshot s advertising the frozen document doc. Search and calls keep using the live catalog: a
// tool doc does not name is found and called through the meta-tools, and one it names that is gone is in neither set.
func (s toolSnapshot) pinnedTo(doc string) toolSnapshot {
	var opening openingDoc
	var result openingResult
	if json.Unmarshal([]byte(doc), &opening) != nil || json.Unmarshal(opening.Result, &result) != nil || len(result.Tools) == 0 {
		return s
	}
	advertised := make(map[string]bool, len(result.Tools))
	frozen := make([]map[string]any, 0, len(result.Tools))
	for _, t := range result.Tools {
		advertised[t.Name] = true
		tool := map[string]any{"name": t.Name, "description": t.Description, "inputSchema": t.InputSchema}
		if t.Meta != nil {
			tool["_meta"] = t.Meta
		}
		frozen = append(frozen, tool)
	}
	added := slices.DeleteFunc(slices.Clone(s.Tools), func(t map[string]any) bool { return advertised[t["name"].(string)] })
	s.live = slices.DeleteFunc(slices.Clone(s.Tools), func(t map[string]any) bool { return !advertised[t["name"].(string)] })
	entries := directToolEntries(added)
	var hints []string
	if s.Fold != nil {
		hints = s.Fold.readHints
		for _, e := range s.Fold.entries {
			if e.Name() != codeExecTool && advertised[e.Name()] {
				s.live = append(s.live, map[string]any{"name": e.Name(), "description": e.Description(), "inputSchema": json.RawMessage(e.Schema())})
				continue
			}
			entries = append(entries, e)
		}
	}
	core := make(map[string]bool, len(s.live))
	for _, t := range s.live {
		if name := t["name"].(string); !foldMetaNames[name] && name != codeExecTool {
			core[name] = true
		}
	}
	slices.SortStableFunc(entries, func(a, b toolfold.Entry) int { return strings.Compare(a.Name(), b.Name()) })
	s.Tools, s.Fold = frozen, newFoldState(entries, core, hints...)
	s.listed, s.listedCompact = opening.Result, result.Meta["persona/toolBudgetApplied"]
	return s
}

// direct is the current definitions of the tools a conversation calls by their own names.
func (s toolSnapshot) direct() []map[string]any {
	if s.listed != nil {
		return s.live
	}
	return s.Tools
}

// compactSurface says whether the advertised definitions are the compact ones.
func (s toolSnapshot) compactSurface() bool {
	if s.listed != nil {
		return s.listedCompact
	}
	return s.SOTA != nil
}

// gone says that the list the conversation keeps still names a tool the live catalog no longer has.
func (s toolSnapshot) gone(name string) bool {
	return s.listed != nil && hasAdvertisedTool(s.Tools, name) && !hasAdvertisedTool(s.live, name)
}

// pin keeps doc for the life of this connection.
func (s *sotaConnection) pin(doc string) toolSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pinned == "" {
		s.pinned = doc
	}
	s.visible = s.base.pinnedTo(s.pinned)
	return s.visible
}

// openingInstructions is what initialize answers: the frozen instructions of a conversation that has them, else live,
// which goes into the document this connection may offer.
func (s *sotaConnection) openingInstructions(live string) string {
	if s == nil {
		return live
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var doc openingDoc
	if s.pinned != "" && json.Unmarshal([]byte(s.pinned), &doc) == nil && doc.Instructions != "" {
		return doc.Instructions
	}
	s.instructions = live
	return live
}

func (s *sotaConnection) initialized() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.instructions
}
