package main

import (
	"encoding/json"
	"strconv"
	"strings"
)

// flexInt64 accepts either a JSON string ("28348") or integer (28348) so the
// extension handles both Graft's Persona adapter (string PR numbers) and numeric fields.
type flexInt64 int64

func (n *flexInt64) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var str string
		if err := json.Unmarshal(data, &str); err != nil {
			return err
		}
		v, err := strconv.ParseInt(strings.TrimSpace(str), 10, 64)
		if err != nil {
			return err
		}
		*n = flexInt64(v)
		return nil
	}
	var v int64
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*n = flexInt64(v)
	return nil
}

type deliveryGate struct {
	Kind   string `json:"kind"`
	Reason string `json:"reason,omitempty"`
}

type mergeProof struct {
	BaseOID      string `json:"base_oid"`
	HeadOID      string `json:"head_oid"`
	MergeTreeOID string `json:"merge_tree_oid,omitempty"`
	PolicyHash   string `json:"policy_hash,omitempty"`
}

type pullRequest struct {
	Number       flexInt64     `json:"number"`
	CanonicalURL string        `json:"canonical_url,omitempty"`
	Title        string        `json:"title"`
	State        string        `json:"state"`
	Draft        bool          `json:"draft"`
	HeadSHA      string        `json:"head_sha"`
	HeadRef      string        `json:"head_ref"`
	BaseRef      string        `json:"base_ref"`
	BaseSHA      string        `json:"base_sha"`
	Mergeable    string        `json:"mergeable"`
	CIState      string        `json:"ci_state"`
	PolicyHash   string        `json:"policy_hash,omitempty"`
	DeliveryGate *deliveryGate `json:"delivery_gate,omitempty"`
	MergeProof   *mergeProof   `json:"merge_proof,omitempty"`
	Author       string        `json:"author"`
	BlastModules []string      `json:"blast_modules,omitempty"`
	HotspotHits  []string      `json:"hotspot_hits,omitempty"`
	UpdatedAt    string        `json:"updated_at,omitempty"`
}

type commentAuthor struct {
	Kind    string `json:"kind,omitempty"`
	Login   string `json:"login"`
	AgentID string `json:"agent_id,omitempty"`
}

func (a commentAuthor) display() string {
	if s := strings.TrimSpace(a.Login); s != "" {
		return s
	}
	if s := strings.TrimSpace(a.AgentID); s != "" {
		return s
	}
	if s := strings.TrimSpace(a.Kind); s != "" {
		return s
	}
	return "unknown"
}

type comment struct {
	ID           string        `json:"id"`
	ChangeNumber int64         `json:"change_number,omitempty"`
	Author       commentAuthor `json:"author"`
	Body         string        `json:"body"`
	Path         string        `json:"path,omitempty"`
	Line         *uint32       `json:"line,omitempty"`
	CommitID     string        `json:"commit_id,omitempty"`
	CreatedAt    string        `json:"created_at,omitempty"`
	UpdatedAt    string        `json:"updated_at,omitempty"`
}

type pairOverlap struct {
	ChangeA       int64    `json:"change_a"`
	ChangeB       int64    `json:"change_b"`
	TitleA        string   `json:"title_a"`
	TitleB        string   `json:"title_b"`
	SharedPaths   []string `json:"shared_paths"`
	MergeConflict bool     `json:"merge_conflict"`
}

type hotspotContention struct {
	Hotspot string  `json:"hotspot"`
	Changes []int64 `json:"changes"`
}

type budgetAlert struct {
	Kind      string  `json:"kind"`
	Target    string  `json:"target"`
	Current   int64   `json:"current"`
	Threshold int64   `json:"threshold"`
	Changes   []int64 `json:"changes"`
	Summary   string  `json:"summary"`
}

type radarReport struct {
	Repo              string              `json:"repo"`
	BaseBranch        string              `json:"base_branch"`
	BaseOID           string              `json:"base_oid"`
	ActiveChanges     int64               `json:"active_changes"`
	PairOverlaps      []pairOverlap       `json:"pair_overlaps"`
	HotspotContention []hotspotContention `json:"hotspot_contention"`
	BudgetAlerts      []budgetAlert       `json:"budget_alerts"`
	GeneratedAt       string              `json:"generated_at,omitempty"`
}

type observationBasis struct {
	Kind string `json:"kind"`
}

type shadowReport struct {
	Repo                            string           `json:"repo"`
	ObservationBasis                observationBasis `json:"observation_basis"`
	SamplesCount                    int64            `json:"samples_count"`
	AvgSyncDurationMS               int64            `json:"avg_sync_duration_ms"`
	TotalAlertedPRs                 int64            `json:"total_alerted_prs"`
	ConfirmedFollowups              int64            `json:"confirmed_followups"`
	ClassifiedFollowupCount         int64            `json:"classified_followup_count"`
	LegacyFollowupCount             int64            `json:"legacy_followup_count"`
	PredictedHits                   int64            `json:"predicted_hits"`
	FalsePositives                  int64            `json:"false_positives"`
	PredictionHitRate               float64          `json:"prediction_hit_rate"`
	PredictionHitRateAllFollowups   float64          `json:"prediction_hit_rate_all_followups"`
	ObservedPreMergeResolutionCount int64            `json:"observed_pre_merge_resolution_count"`
	ObservedPreMergeResolutionRate  float64          `json:"observed_pre_merge_resolution_rate"`
	EarlyInterceptionCount          int64            `json:"early_interception_count"`
	EarlyInterceptionRate           float64          `json:"early_interception_rate"`
	ResolvedBeforeMergeCount        int64            `json:"resolved_before_merge_count"`
	ClosedWithoutMergeCount         int64            `json:"closed_without_merge_count"`
	MainRegressionConfirmedCount    int64            `json:"main_regression_confirmed_count"`
	MergedAfterFixCount             int64            `json:"merged_after_fix_count"`
	MergedUnchangedCount            int64            `json:"merged_unchanged_count"`
}
