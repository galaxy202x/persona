package federation

import (
	"sort"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/peercount"
)

// PeerItems is GET /api/v1/admin/peers's paired-hub list: one row per pairing with live link/dial state and the
// member machine counts this hub can see. The machine roster and its path index come from the root through Host.
func (p *peer) PeerItems() []peerItem {
	v := p.Host.View()
	idx := peercount.NewIndex()
	p.Host.IndexPeerMachines(idx)
	ms := p.Mesh
	ms.Mu.Lock()
	out := make([]peerItem, 0, len(*ms.Peers))
	for id, pr := range *ms.Peers {
		it := peerItem{HubID: id, Name: pr.Name, State: "connecting", Role: "member"}
		if v != nil && v.Available() {
			if name := v.Name(id); name != "" {
				it.Name = name
			}
		}
		if l := (*ms.Links)[id]; l != nil && l.Ctx.Err() == nil {
			since := l.Since
			it.State, it.Address, it.Since = "connected", l.Address, &since
			if rtt := l.RTTMS(); rtt > 0 {
				it.RTTMS = &rtt
			}
		} else if st, ok := (*ms.DialErr)[id]; ok && st.Error != "" {
			it.State, it.Error = "offline", st.Error
			if st.Refused {
				it.State = "refused"
			}
		}
		if id == (*ms.Group).Center {
			it.Role = "center"
		}
		if r := (*ms.Records)[id]; r != nil {
			it.Machines = len(r.Machines)
			it.MachinesRelayed, it.MachinesDirect = idx.Count(id, len(r.Machines), func(i int) string { return r.Machines[i].ID })
		}
		out = append(out, it)
	}
	ms.Mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name || out[i].Name == out[j].Name && out[i].HubID < out[j].HubID
	})
	return out
}

// meshHubRoute is one hub of the routing picture.
type meshHubRoute struct {
	HubID     string `json:"hub_id"`
	Name      string `json:"name"`
	Reachable bool   `json:"reachable"`
	Hops      int    `json:"hops"`
	RTTMS     *int   `json:"rtt_ms,omitempty"`
	Next      string `json:"next,omitempty"`
	Self      bool   `json:"self,omitempty"`
	Center    bool   `json:"center,omitempty"`
}

// meshMachineRoute is one computer with its reported paths.
type meshMachineRoute struct {
	ID    string                `json:"id"`
	UID   string                `json:"machine_uid,omitempty"`
	Name  string                `json:"name"`
	Paths []devicewire.PathInfo `json:"paths"`
}

// MeshRoutes is the exported alias for the routes response record, shared with the root's lazy deps adapter.
type MeshRoutes = meshRoutes

type meshRoutes struct {
	Hubs     []meshHubRoute     `json:"hubs"`
	Machines []meshMachineRoute `json:"machines"`
}

// MeshRoutes is GET /api/v1/admin/routes: how every hub of the group is reached, and every computer with its paths.
func (p *peer) MeshRoutes() meshRoutes {
	v := p.Host.View()
	out := meshRoutes{Hubs: []meshHubRoute{}, Machines: []meshMachineRoute{}}
	if v == nil || !v.Available() {
		return out
	}
	center := p.Host.CenterID()
	var hubs []meshHubRoute
	for _, vh := range v.RouteHubs() {
		hr := meshHubRoute{HubID: vh.HubID, Name: vh.Name, Reachable: vh.Reachable, Hops: vh.Hops, Next: vh.Next,
			Self: vh.Self, Center: vh.HubID == center}
		if vh.RTT >= 0 {
			rtt := vh.RTT
			hr.RTTMS = &rtt
		}
		hubs = append(hubs, hr)
	}
	sort.Slice(hubs, func(i, j int) bool {
		return hubs[i].Hops < hubs[j].Hops || hubs[i].Hops == hubs[j].Hops && hubs[i].HubID < hubs[j].HubID
	})
	machines := []meshMachineRoute{}
	for _, m := range p.Host.RouteMachines() {
		machines = append(machines, meshMachineRoute{ID: m.ID, UID: m.UID, Name: m.Name, Paths: m.Paths})
	}
	out.Hubs, out.Machines = hubs, machines
	return out
}
