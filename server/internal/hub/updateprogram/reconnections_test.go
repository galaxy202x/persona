package updateprogram

import (
	"slices"
	"strconv"
	"testing"

	"pgregory.net/rapid"
)

func TestMissingNodesByConnectionKind(t *testing.T) {
	for _, tc := range []struct {
		name             string
		nodes            []NodeConnection
		missing, blocked []string
	}{
		{"only computer", []NodeConnection{{"a", "local", false}}, []string{"a"}, []string{"a"}},
		{"late peer", []NodeConnection{{"a", "local", false}, {"b", "local", true}}, []string{"a"}, nil},
		{"different kinds", []NodeConnection{{"a", "local", false}, {"b", "ssh", true}}, []string{"a"}, []string{"a"}},
		{"only the absent kind blocks", []NodeConnection{
			{"a", "ssh", false}, {"b", "link", false}, {"c", "ssh", true}, {"d", "link", false},
		}, []string{"a", "b", "d"}, []string{"b", "d"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			missing, blocked := missingNodes(tc.nodes)
			if !slices.Equal(missing, tc.missing) || !slices.Equal(blocked, tc.blocked) {
				t.Fatalf("missing %v, blocked %v, want %v and %v", missing, blocked, tc.missing, tc.blocked)
			}
		})
	}
}

func TestRapidMissingNodesByConnectionKind(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		kinds := rapid.SliceOf(rapid.SampledFrom([]string{"local", "ssh", "link", "service"})).Draw(t, "kinds")
		nodes := make([]NodeConnection, len(kinds))
		for i, kind := range kinds {
			id := strconv.Itoa(i)
			nodes[i] = NewNodeConnection(id, kind, rapid.Bool().Draw(t, "connected "+id))
		}

		// Check each missing computer against all its peers independently of the grouping algorithm.
		var wantMissing, wantBlocked []string
		for _, n := range nodes {
			if n.connected {
				continue
			}
			wantMissing = append(wantMissing, n.id)
			if !slices.ContainsFunc(nodes, func(peer NodeConnection) bool {
				return peer.kind == n.kind && peer.connected
			}) {
				wantBlocked = append(wantBlocked, n.id)
			}
		}
		missing, blocked := missingNodes(nodes)
		if !slices.Equal(missing, wantMissing) || !slices.Equal(blocked, wantBlocked) {
			t.Fatalf("for %v got missing %v, blocked %v, want %v and %v", nodes, missing, blocked, wantMissing, wantBlocked)
		}
	})
}
