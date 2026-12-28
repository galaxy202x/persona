package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

type dependencyLimits struct {
	requests, nodes, edges int
	bytes                  int
}

func standardDependencyLimits() dependencyLimits {
	return dependencyLimits{requests: 24, nodes: 40, edges: 128, bytes: 8 << 20}
}

// A node is queued once, at its shortest distance from any selection.
// Knowledge of a linked ID alone confers no knowledge of its status.
type dependencyNode struct {
	id             int64
	depth          int
	verified, done bool
	title          string
	incoming       []int64
	issue          string
	omissions      int
}

type dependencyGraph struct {
	nodes    map[int64]*dependencyNode
	order    []int64
	requests int
	edges    int
}

type dependencyRecord struct {
	ID        int64           `json:"id"`
	Title     string          `json:"title"`
	Done      *bool           `json:"done"`
	Relations json.RawMessage `json:"related_tasks"`
}

// The relation object contains shallow task copies. Only take the
// numeric ID from a blocked entry. Actual task data must come from
// a separate, authorized GET of that task.
func incomingBlockers(raw json.RawMessage) (ids []int64, issue string, err error) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, "relations_missing", nil
	}
	var relations map[string]json.RawMessage
	if json.Unmarshal(raw, &relations) != nil || relations == nil {
		return nil, "", errBlockerTask
	}
	for key := range relations {
		if key != "blocked" && strings.EqualFold(key, "blocked") {
			return nil, "", errBlockerTask
		}
	}
	blocked, ok := relations["blocked"]
	if !ok {
		return nil, "", nil
	}
	if bytes.Equal(blocked, []byte("null")) {
		return nil, "relations_missing", nil
	}
	dec := json.NewDecoder(bytes.NewReader(blocked))
	start, err := dec.Token()
	if err != nil || start != json.Delim('[') {
		return nil, "", errBlockerTask
	}
	const maxSourceLinks = 256
	for dec.More() {
		if len(ids) == maxSourceLinks {
			issue = "source_limit"
			break
		}
		var ref map[string]json.RawMessage
		if dec.Decode(&ref) != nil {
			return nil, "", errBlockerTask
		}
		var id int64
		if json.Unmarshal(ref["id"], &id) != nil || !validDependencyID(id) {
			return nil, "", errBlockerTask
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return slices.Compact(ids), issue, nil
}

func decodeDependency(raw json.RawMessage, node *dependencyNode, token string, titles bool) ([]int64, error) {
	var record dependencyRecord
	if checkStrictJSONObject(raw, maxResponseBytes, true, knownJSONFields(&record)) != nil ||
		json.Unmarshal(raw, &record) != nil || record.ID != node.id || record.Done == nil {
		return nil, errBlockerTask
	}
	node.verified, node.done = true, *record.Done
	if titles {
		clean := redactSecrets(record.Title, token)
		node.title = clipText(strings.Join(strings.Fields(clean), " "), 120)
	}
	if node.done {
		return nil, nil
	}
	ids, issue, err := incomingBlockers(record.Relations)
	node.issue = issue
	return ids, err
}

func (g *dependencyGraph) enqueue(id int64, depth int) {
	g.nodes[id] = &dependencyNode{id: id, depth: depth}
	g.order = append(g.order, id)
}

func (g *dependencyGraph) connect(node *dependencyNode, ids []int64, limits dependencyLimits) {
	for _, id := range ids {
		if g.edges >= limits.edges {
			node.omissions++
			if node.issue == "" {
				node.issue = "edge_limit"
			}
			continue
		}
		if g.nodes[id] == nil {
			if len(g.order) >= limits.nodes {
				node.omissions++
				if node.issue == "" {
					node.issue = "task_limit"
				}
				continue
			}
			g.enqueue(id, node.depth+1)
		}
		node.incoming = append(node.incoming, id)
		g.edges++
	}
}

func (c *client) dependencies(ctx context.Context, in dependencyInput, limits dependencyLimits) (dependencyGraph, error) {
	g := dependencyGraph{nodes: map[int64]*dependencyNode{}}
	for _, id := range in.IDs {
		g.enqueue(id, 0)
	}
	remaining := limits.bytes
	for pos := 0; pos < len(g.order); pos++ {
		if err := ctx.Err(); err != nil {
			return dependencyGraph{}, err
		}
		node := g.nodes[g.order[pos]]
		switch {
		case node.depth > in.Depth:
			node.issue = "depth_limit"
			continue
		case g.requests >= limits.requests:
			node.issue = "request_limit"
			continue
		case remaining <= 0:
			node.issue = "byte_limit"
			continue
		}
		g.requests++
		var raw json.RawMessage
		_, err := c.do(ctx, http.MethodGet, "/tasks/"+strconv.FormatInt(node.id, 10), nil, nil, &raw, false)
		switch {
		case errors.Is(err, errNotFound):
			node.issue = "not_found"
			continue
		case errors.Is(err, errRateLimited), errors.Is(err, errToken):
			return dependencyGraph{}, err
		case err != nil:
			if ctx.Err() != nil {
				return dependencyGraph{}, ctx.Err()
			}
			// Do not expose raw bodies, transport diagnostics or URLs.
			return dependencyGraph{}, errUnavailable
		}
		remaining -= len(raw)
		if remaining < 0 {
			node.issue = "byte_limit"
			continue
		}
		incoming, err := decodeDependency(raw, node, c.token, in.Titles)
		if err != nil {
			return dependencyGraph{}, err
		}
		g.connect(node, incoming, limits)
	}
	return g, nil
}
