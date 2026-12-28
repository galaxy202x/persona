// Package graph handles native dependency topology and non-blocking mainlines.
package graph

import (
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func Parents(t ext.Todo) []string {
	if t.PartOf == "" {
		return t.After
	}
	return append(slices.Clone(t.After), t.PartOf)
}

func Find(ts []ext.Todo, id string) *ext.Todo {
	for i := range ts {
		if ts[i].ID == id {
			return &ts[i]
		}
	}
	return nil
}

// Index references only native todos from the current request; an entire classification batch shares one index instead of cloning the full table per candidate.
type Index map[string]*ext.Todo

func NewIndex(ts []ext.Todo) Index {
	index := make(Index, len(ts))
	for i := range ts {
		index[ts[i].ID] = &ts[i]
	}
	return index
}
func (index Index) Check(owner map[string]string, project string, candidate ext.Todo) error {
	state := map[string]int{}
	var visit func(string) error
	visit = func(id string) error {
		if state[id] == 1 {
			return errors.New("依赖会形成环")
		}
		if state[id] == 2 {
			return nil
		}
		t := index[id]
		if id == candidate.ID {
			t = &candidate
		} else if owner[id] != project {
			t = nil
		}
		if t == nil || id == "" {
			return errors.New("依赖必须属于同一项目且可见")
		}
		state[id] = 1
		for _, a := range Parents(*t) {
			if err := visit(a); err != nil {
				return err
			}
		}
		state[id] = 2
		return nil
	}
	return visit(candidate.ID)
}

var carrier = regexp.MustCompile(`https://[^\s，。；）)]+|(?:分支|branch|产物)[:： ]+[a-zA-Z0-9._/-]+`)

func Carriers(t ext.Todo) []string { return carrier.FindAllString(t.Title+" "+t.Notes+" "+t.PRURL, -1) }
func Related(owner map[string]string, project string, t ext.Todo, ts []ext.Todo) []string {
	ids := slices.Clone(Parents(t))
	if t.SplitFrom != "" {
		ids = append(ids, t.SplitFrom)
	}
	keys := Carriers(t)
	for _, x := range ts {
		if x.ID == t.ID || owner[x.ID] != project {
			continue
		}
		if slices.Contains(Parents(x), t.ID) || x.SplitFrom == t.ID || strings.Contains(t.Notes, "返工:"+x.ID) || strings.Contains(t.Notes, "消费:"+x.ID) || len(keys) > 0 && slices.ContainsFunc(Carriers(x), func(k string) bool { return slices.Contains(keys, k) }) {
			ids = append(ids, x.ID)
		}
	}
	return ids
}

func Track(p *store.Project, id string) *store.Track {
	for i := range p.Tracks {
		if p.Tracks[i].ID == id {
			return &p.Tracks[i]
		}
	}
	return nil
}

// Plan performs a dry run first; new mainlines and single-item promotions are committed only after the native write succeeds.
func Plan(p *store.Project, owner map[string]string, t ext.Todo, ts []ext.Todo, requested string, explicit bool) (*store.Track, []string, error) {
	if err := NewIndex(ts).Check(owner, p.ID, t); err != nil {
		return nil, nil, err
	}
	target := requested
	if !explicit && requested == "" {
		target = p.Membership[t.ID]
	}
	ids := []string{t.ID}
	links := Related(owner, p.ID, t, ts)
	if explicit {
		links = slices.Clone(Parents(t))
		for _, x := range ts {
			if x.ID != t.ID && owner[x.ID] == p.ID && slices.Contains(Parents(x), t.ID) {
				links = append(links, x.ID)
			}
		}
	}
	for _, id := range links {
		if x := Find(ts, id); x != nil && owner[x.ID] == p.ID && !slices.Contains(ids, id) {
			ids = append(ids, id)
			if track := p.Membership[id]; track != "" {
				if target != "" && target != track || explicit && requested == "" {
					return nil, nil, errors.New("请先解除跨主线依赖或手动合并主线")
				}
				target = track
			}
		}
	}
	if target != "" {
		tr := Track(p, target)
		if tr == nil {
			return nil, nil, errors.New("主线不存在")
		}
		return tr, ids, nil
	}
	if len(ids) == 1 {
		return nil, ids, nil
	}
	if explicit {
		return nil, nil, errors.New("有依赖的节点不能独立")
	}
	root := Find(ts, ids[1])
	return &store.Track{ID: store.ID(), Name: root.Title, PromotedFrom: root.ID}, ids, nil
}

func Apply(p *store.Project, tr *store.Track, ids []string) {
	if tr != nil && Track(p, tr.ID) == nil {
		p.Tracks = append(p.Tracks, *tr)
	}
	for _, id := range ids {
		if tr == nil {
			delete(p.Membership, id)
		} else {
			p.Membership[id] = tr.ID
		}
	}
}

// Hub only allows PATCH done; other manual markers are written explicitly on the first visible note line rather than fabricating a writable stage field.
func Mark(notes string) (string, string) {
	for _, state := range []string{"已阻塞", "等你拍板"} {
		if body, ok := strings.CutPrefix(notes, "【项目工作台："+state+"】\n"); ok {
			return state, body
		}
	}
	return "进行中", notes
}

func State(t ext.Todo) string {
	switch {
	case t.DoneAt != nil || t.CancelledAt != nil:
		return "已完成"
	case t.StartError != "" || len(t.PrerequisiteBlockers) > 0:
		return "已阻塞"
	case t.Stage == "needs_you" || t.StageKind == "needs_you":
		return "等你拍板"
	default:
		state, _ := Mark(t.Notes)
		return state
	}
}
