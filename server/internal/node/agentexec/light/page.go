package light

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/agentjson"
	"github.com/nwverse/persona/server/internal/proto"
)

// itemsParams is the subset of session.items parameters the disk reader honors.
type itemsParams struct {
	AfterSeq  *int `json:"after_seq"`
	BeforeSeq int  `json:"before_seq"`
	Limit     int  `json:"limit"`
}

// DiskItemsPage pages the items a node-read disk transcript holds (a stopped omp's, a Cursor CLI chat's) with the
// session.items contract of the node's transcript files and the runtime SDK's page helper: after_seq pages forward
// (more_after), otherwise the newest limit items counted back (has_more). lines is the last source line read, the
// to_seq of an empty page; history names the projection a cached page belongs to.
func DiskItemsPage(items []proto.Item, lines int, history string, raw json.RawMessage) agentjson.Object {
	var p itemsParams
	_ = json.Unmarshal(raw, &p)
	if p.AfterSeq != nil {
		after := *p.AfterSeq
		var rest []proto.Item
		for _, it := range items {
			if it.Seq > after {
				rest = append(rest, it)
			}
		}
		page := rest
		cut := false
		if len(page) > 500 {
			k := 500
			for k < len(page) && page[k].Seq == page[k-1].Seq {
				k++ // never split one source line's items across pages
			}
			cut = k < len(page)
			page = page[:k]
		}
		toSeq := lines
		if cut && len(page) > 0 {
			toSeq = page[len(page)-1].Seq
		} else if len(page) > 0 && page[len(page)-1].Seq > toSeq {
			toSeq = page[len(page)-1].Seq
		}
		return agentjson.Object{
			"items": page, "has_more": false, "more_after": cut,
			"history": history, "from_seq": after, "to_seq": toSeq,
		}
	}
	before := p.BeforeSeq
	var base []proto.Item
	for _, it := range items {
		if before <= 0 || it.Seq < before {
			base = append(base, it)
		}
	}
	limit := p.Limit
	if limit <= 0 || limit > 500 {
		limit = 80
	}
	start := max(0, len(base)-limit)
	for start > 0 && base[start].Seq == base[start-1].Seq {
		start--
	}
	page := base[start:]
	toSeq := lines
	if before > 0 && len(page) > 0 {
		toSeq = page[len(page)-1].Seq
	} else if len(page) > 0 && page[len(page)-1].Seq > toSeq {
		toSeq = page[len(page)-1].Seq
	}
	return agentjson.Object{
		"items": page, "has_more": start > 0, "history": history, "to_seq": toSeq,
	}
}
