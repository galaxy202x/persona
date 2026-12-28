package usagesource

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The generic source is Persona's own shape, for a gateway that is not a relay: GET <url> with
// "Authorization: Bearer <key>" answers
//
//	{"accounts": [{
//	  "id": "acct-1",              // optional: the account's identity at the gateway, stable
//	  "provider": "codex",         // "codex" and "claude" merge with the same accounts seen on the computers
//	  "name": "Team seat 3", "plan": "Pro",
//	  "sampled_at": "2026-11-05T09:08:06Z",   // when the numbers were read; missing: now
//	  "windows": [{"label": "5h", "window_minutes": 300, "used_percent": 22.0,
//	               "resets_at": "2026-11-05T13:08:06Z", "model": ""}]
//	}]}
//
// It is the body of Persona's own GET /api/v1/usage/windows: a hub can feed another. window_minutes may be left out when
// the label ("5h", "7d", "45m") says it.
type genericAccount struct {
	ID           string          `json:"id"`
	Provider     string          `json:"provider"`
	Name         string          `json:"name"`
	AccountLabel json.RawMessage `json:"account_label"`
	Plan         string          `json:"plan"`
	SampledAt    *time.Time      `json:"sampled_at"`
	Stale        bool            `json:"stale"`
	Windows      []genericWindow `json:"windows"`
	// Optional fields from a hub's public answer. Keep accepting generic
	// sources that use other shapes for these fields.
	Local         json.RawMessage `json:"local"`
	StaleAt       json.RawMessage `json:"stale_at"`
	Problem       json.RawMessage `json:"problem"`
	Balance       json.RawMessage `json:"balance"`
	ReadingSource json.RawMessage `json:"reading_source"`
}

type genericWindow struct {
	Label          string          `json:"label"`
	WindowMinutes  int             `json:"window_minutes"`
	UsedPercent    *float64        `json:"used_percent"`
	ResetsAt       *time.Time      `json:"resets_at"`
	Model          string          `json:"model"`
	Group          json.RawMessage `json:"group"`
	Exclusive      json.RawMessage `json:"exclusive"`
	ProtectPercent json.RawMessage `json:"protect_percent"`
}

// A hub carries a public account label separately from the title. Forward it
// only for display. A gateway-local ID alone is never a link to a local account.
func (a genericAccount) forwarded(kept int) *proto.ForwardedUsage {
	var label string
	if len(a.AccountLabel) > 0 {
		_ = json.Unmarshal(a.AccountLabel, &label)
	}
	f := &proto.ForwardedUsage{AccountLabel: clip(strings.TrimSpace(label), 128)}
	if string(a.Local) == "true" && a.ID != "" && a.SampledAt != nil && !a.SampledAt.IsZero() &&
		a.Balance == nil && a.Problem == nil && a.ReadingSource == nil && kept == len(a.Windows) &&
		(a.StaleAt == nil || json.Unmarshal(a.StaleAt, &f.StaleAt) == nil) {
		f.ID = proto.UsageRowID(a.ID)
		for _, w := range a.Windows {
			if w.Group != nil || w.Exclusive != nil || w.ProtectPercent != nil {
				f.ID = ""
				break
			}
		}
	}
	if f.ID == "" && f.AccountLabel == "" {
		return nil
	}
	return f
}

func fetchGeneric(ctx context.Context, c *client, now time.Time) (Result, error) {
	var out struct {
		Accounts []genericAccount `json:"accounts"`
	}
	if err := c.do(ctx, "GET", "", nil, &out); err != nil {
		return Result{}, err
	}
	res := Result{Seen: Seen{Providers: map[string]int{}, Listed: distinctAccounts(out.Accounts)}}
	seen := map[string]bool{} // ids already taken: a repeated page or a gateway bug lists an account twice
	for _, a := range out.Accounts {
		if len(res.Accounts) >= AccountsMost {
			break
		}
		a.ID = strings.TrimSpace(a.ID)
		if a.ID != "" {
			if seen[a.ID] { // the first listing wins, as in the relay source
				continue
			}
			seen[a.ID] = true
		}
		var list []proto.UsageWindow
		checked := map[int]time.Time{}
		for _, w := range a.Windows {
			if len(list) >= WindowsMost {
				break
			}
			if w.UsedPercent == nil {
				continue
			}
			minutes := w.WindowMinutes
			if minutes <= 0 {
				if m, ok := KindMinutes(w.Label); ok {
					minutes = m
				}
			}
			used, ok := clampPercent(*w.UsedPercent) // already 0-100: kept as sent, only clamped
			if !ok {
				continue
			}
			if minutes <= 0 {
				continue
			}
			list = addWindow(list, checked, proto.UsageWindow{Label: proto.WindowLabel(minutes), WindowMinutes: minutes, UsedPercent: used,
				ResetsAt: utc(w.ResetsAt), Model: clip(strings.TrimSpace(w.Model), 40)}, time.Time{})
		}
		provider := clip(strings.ToLower(strings.TrimSpace(a.Provider)), 32)
		if len(list) == 0 || provider == "" {
			continue
		}
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].WindowMinutes != list[j].WindowMinutes {
				return list[i].WindowMinutes < list[j].WindowMinutes
			}
			return list[i].Model < list[j].Model
		})
		sampled := now
		if a.SampledAt != nil && !a.SampledAt.IsZero() {
			sampled = notAfter(a.SampledAt.UTC(), now)
		}
		name := clip(strings.TrimSpace(a.Name), 80)
		if name == "" {
			name = provider
		}
		acct := proto.UsageAccount{Provider: provider, Name: name, Plan: clip(strings.TrimSpace(a.Plan), 40), Windows: list,
			SampledAt: sampled, Stale: a.Stale, Ref: a.ID, Forwarded: a.forwarded(len(list))}
		res.Accounts = append(res.Accounts, acct)
		res.Seen.Accounts++
		res.Seen.Windows += len(list)
		res.Seen.Providers[provider]++
	}
	return res, nil
}

// distinctAccounts counts the accounts a generic body lists, an id listed twice once. Accounts without an id cannot
// be told apart, so each counts.
func distinctAccounts(list []genericAccount) int {
	ids := map[string]bool{}
	n := 0
	for _, a := range list {
		id := strings.TrimSpace(a.ID)
		if id == "" {
			n++
			continue
		}
		if !ids[id] {
			ids[id] = true
			n++
		}
	}
	return n
}
