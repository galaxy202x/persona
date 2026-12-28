package devices

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A generic source may be another hub's public usage answer. Only an echoed
// account-derived row ID can link it to a computer, never a label or reset.
// Keep the poll's source rows intact for dispatch and quota protection.
func reconcileForwardedUsage(accounts []proto.UsageAccount, now time.Time) []proto.UsageAccount {
	if !slices.ContainsFunc(accounts, func(a proto.UsageAccount) bool { return a.Forwarded != nil }) {
		return accounts
	}
	type key struct {
		provider string
		id       proto.UsageRowID
	}
	local, forwarded := map[key]int{}, map[key]int{}
	record := func(index map[key]int, k key, i int) {
		if _, exists := index[k]; exists {
			i = -1 // ambiguous, even if only one candidate's windows match
		}
		index[k] = i
	}
	out := slices.Clone(accounts)
	for i, a := range accounts {
		if f := a.Forwarded; f != nil {
			out[i].AccountLabel = cmp.Or(a.AccountLabel, f.AccountLabel)
			if f.ID != "" {
				record(forwarded, key{a.Provider, f.ID}, i)
			}
		} else if a.Local && a.CodexAccountKey != "" && len(a.Sources) == 0 && len(a.Windows) > 0 && a.ReadingSource == "" {
			// Compare before collision suffixes so a numbered sibling also vetoes the match.
			record(local, key{a.Provider, proto.UsageRowID(usageAccountID(a))}, i)
		}
	}
	removed := make(map[int]bool)
	for k, j := range forwarded {
		i, ok := local[k]
		if !ok || i < 0 || j < 0 || proto.UsageRowID(out[i].ID) != k.id || k.provider == antigravityUsageProvider {
			continue
		}
		a, b := &out[i], out[j]
		if deadline := b.Forwarded.StaleAt; deadline != nil && (b.StaleAt == nil || deadline.Before(*b.StaleAt)) {
			b.StaleAt = deadline
		}
		if !compatibleForwardedUsage(*a, b, now) {
			continue
		}
		a.Sources = b.Sources
		if b.Name != "" && !strings.EqualFold(b.Name, b.Provider) {
			a.Name = b.Name
		}
		// A paired details response may already have projected the local
		// collector's email. Keep it there, never copy it into a public row.
		if a.Details == nil || a.Details.Email == "" || a.AccountLabel != a.Details.Email {
			a.AccountLabel = cmp.Or(b.AccountLabel, a.AccountLabel)
		}
		a.Plan = cmp.Or(a.Plan, b.Plan)
		if usageAccountReading(b, now).preferredTo(usageAccountReading(*a, now)) {
			a.SampledAt, a.StaleAt, a.Stale = b.SampledAt, b.StaleAt, b.Stale
			a.Windows = slices.Clone(a.Windows)
			for w := range a.Windows {
				a.Windows[w].UsedPercent = b.Windows[w].UsedPercent
			}
		}
		removed[j] = true
	}
	if len(removed) > 0 {
		kept := out[:0]
		for i, a := range out {
			if !removed[i] {
				kept = append(kept, a)
			}
		}
		out = kept
		sortUsageAccounts(out)
	}
	return out
}

// The two rows have already been sorted by duration and model. Require the
// whole snapshot, including at least one timed plan window, to agree before
// replacing any values. A partial feed must not hide another limit.
func compatibleForwardedUsage(a, b proto.UsageAccount, now time.Time) bool {
	localPlan := a.Plan
	if a.Details != nil {
		localPlan = cmp.Or(a.Details.Plan, localPlan)
	}
	if b.Local || len(b.Sources) != 1 || b.Pass || a.Pass || isBalanceSample(a) || isBalanceSample(b) ||
		a.Problem != "" || b.Problem != "" || len(a.Windows) != len(b.Windows) ||
		(localPlan != "" && b.Plan != "" && !strings.EqualFold(localPlan, b.Plan)) ||
		(usageAccountReading(a, now).stale && usageAccountReading(b, now).stale) {
		return false
	}
	plan := false
	for i, w := range a.Windows {
		v := b.Windows[i]
		if w.WindowMinutes != v.WindowMinutes || w.Model != v.Model || w.Group != v.Group || w.Exclusive != v.Exclusive ||
			w.ProtectPercent != nil || v.ProtectPercent != nil || w.ResetsAt == nil || v.ResetsAt == nil ||
			!w.ResetsAt.After(now) || !w.ResetsAt.Equal(*v.ResetsAt) {
			return false
		}
		plan = plan || w.Model == ""
	}
	return plan
}
