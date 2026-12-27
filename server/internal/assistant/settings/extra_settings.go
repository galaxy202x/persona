package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/todo/radar"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/spendcap"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

// Catalog keys for additional user-visible manager settings exposed via persona_settings.
const (
	FeatureChannelKey                 = "assistant.feature_channel"
	TimezoneKey                       = "assistant.timezone"
	NextSuggestionsKey                = "assistant.next_suggestions"
	WorkGuideKey                      = "assistant.work_guide"
	RestartAutoResumeKey              = "assistant.restart_auto_resume"
	IdleCloseHoursKey                 = "assistant.idle_close_hours"
	ArchiveClosedDaysKey              = "assistant.archive_closed_days"
	StaleTodoUnstartedAfterMinutesKey = "assistant.stale_todo_unstarted_after_minutes"
	ApprovalInlinePreviewKey          = "assistant.approval_inline_preview"
	ApprovalInlinePreviewMaxCharsKey  = "assistant.approval_inline_preview_max_chars"
	AgentAutoNamingKey                = "assistant.agent_auto_naming"
	InboxTriageEnabledKey             = "assistant.inbox_triage_enabled"
	InboxTranslateEnabledKey          = "assistant.inbox_translate_enabled"
	SchedulesPausedKey                = "assistant.schedules_paused"
	RuleSuggestionsEnabledKey         = "assistant.rule_suggestions_enabled"
	SupervisionDigestEnabledKey       = "assistant.supervision_digest_enabled"
	SupervisionDirectionDenoiseKey    = "assistant.supervision_direction_denoise"
	SpendingCapSettingToolKey         = "assistant.spending_cap"
	WorkflowBudgetSettingToolKey      = "assistant.workflow_budget"
)

// AllLabsWithProfile builds every manager-scoped Lab entry, all extra user-visible profile settings,
// plus spending_cap, workflow_budget and outbound_user_confirm, returning the adapted slice directly so the root
// package stays flat.
func BindAllLabsAndExtra[P, C, T any](
	c LabCatalog[P, C],
	uiLabs func(*P) *assistantwire.UILabs,
	bools func(string, *P) **bool,
	strs func(string, *P) *string,
	ints func(string, *P) **int,
	store func() platform.Store,
	budget func() *workflowbudget.Controller,
	adapt func(string, func(i18n.Lang) string, func(context.Context) (string, error), error) (C, error),
	bind func(assistantwire.Setting, func(i18n.Lang) string, func(P) string, func(context.Context) (string, error), func(context.Context, json.RawMessage) (C, error)) T,
) []T {
	b := func(name string) func(*P) **bool { return func(p *P) **bool { return bools(name, p) } }
	s := func(name string) func(*P) *string { return func(p *P) *string { return strs(name, p) } }
	i := func(name string) func(*P) **int { return func(p *P) **int { return ints(name, p) } }
	entries := append(c.UI(uiLabs),
		c.Bool("timeline_highlights", b("timeline_highlights"), false),
		c.Bool("agents_highlights", b("agents_highlights"), false),
		c.Density(s("visual_answers_density")),
		c.Bool("intelligent_ui_v1", b("intelligent_ui_v1"), false),
		c.Bool("visual_answers_lane2b", b("visual_answers_lane2b"), false),
		c.Bool("workspace_checkpoint_rewind", b("workspace_checkpoint_rewind"), false),
		c.Bool("collaboration_roles", b("collaboration_roles"), false),
		c.Bool("worktree_build_cache", b("worktree_build_cache"), false),
		c.Bool("readable_work_rows", b("readable_work_rows"), false),
		c.Bool("covered_by_task", b("covered_by_task"), false),
		c.Bool("health_strength_atlas", b("health_strength_atlas"), false),
		c.Approval(b("auto_approve_reversible_settings")),
		c.featureChannelEntry(s("feature_channel")),
		c.timezoneEntry(s("timezone"), b("timezone_picked")),
		c.profileBoolEntry(NextSuggestionsKey, "next_suggestions", b("next_suggestions"), false),
		c.profileBoolEntry(WorkGuideKey, "work_guide", b("work_guide"), true),
		c.profileBoolEntry(RestartAutoResumeKey, "restart_auto_resume", b("restart_auto_resume"), false),
		c.profileIntEntry(IdleCloseHoursKey, "idle_close_hours", i("idle_close_hours"), idleclose.DefaultIdleCloseHours, 0, idleclose.MaxIdleCloseHours),
		c.profileIntEntry(ArchiveClosedDaysKey, "archive_closed_days", i("archive_closed_days"), 3, 0, 3650),
		c.profileIntEntry(StaleTodoUnstartedAfterMinutesKey, "stale_todo_unstarted_after_minutes", i("stale_todo_unstarted_after_minutes"), 360, radar.MinThresholdMinutes, radar.MaxThresholdMinutes),
		c.profileBoolEntry(ApprovalInlinePreviewKey, "approval_inline_preview", b("approval_inline_preview"), true),
		c.approvalPreviewMaxCharsEntry(i("approval_inline_preview_max_chars")),
		c.profileBoolEntry(AgentAutoNamingKey, "agent_auto_naming", b("agent_auto_naming"), true),
		c.profileBoolEntry(InboxTriageEnabledKey, "inbox_triage_enabled", b("inbox_triage_enabled"), true),
		c.profileBoolEntry(InboxTranslateEnabledKey, "inbox_translate_enabled", b("inbox_translate_enabled"), true),
		c.profileBoolEntry(SchedulesPausedKey, "schedules_paused", b("schedules_paused"), false),
		c.profileBoolEntry(RuleSuggestionsEnabledKey, "rule_suggestions_enabled", b("rule_suggestions_enabled"), true),
		c.profileBoolEntry(SupervisionDigestEnabledKey, "supervision_digest_enabled", b("supervision_digest_enabled"), false),
		c.profileBoolEntry(SupervisionDirectionDenoiseKey, "supervision_direction_denoise", b("supervision_direction_denoise"), false),
	)
	out := make([]T, 0, len(entries)+3)
	for _, entry := range entries {
		out = append(out, BindLab(entry, bind))
	}
	getSet := []string{"get", "set"}
	out = append(out,
		bind(ManagerEntry(SpendingCapSettingToolKey, getSet), nil, nil, SpendingCapGet(nil), SpendingCapSet(store, nil, adapt)),
		bind(ManagerEntry(WorkflowBudgetSettingToolKey, getSet), nil, nil, WorkflowBudgetGet(budget), WorkflowBudgetSet(store, budget, adapt)),
		bind(ManagerEntry(OutboundUserConfirmKey, getSet), nil, nil, OutboundUserConfirmGet(store), OutboundUserConfirmSet(store, adapt)),
	)
	return out
}

func (c LabCatalog[P, C]) featureChannelEntry(field func(*P) *string) Lab[P, C] {
	title := func(l i18n.Lang) string { return i18n.T(l, "assistant-settings_tool.title_feature_channel") }
	effective := func(raw string) string {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "beta", "dev":
			return strings.ToLower(strings.TrimSpace(raw))
		default:
			return "stable"
		}
	}
	return Lab[P, C]{
		spec:  ManagerEntry(FeatureChannelKey, []string{"get", "set"}),
		title: title,
		get: func(ctx context.Context) (string, error) {
			v, ok := c.read(ctx)
			if !ok {
				return "", c.unread
			}
			return effective(*field(&v)), nil
		},
		set: func(ctx context.Context, raw json.RawMessage) (C, error) {
			var next string
			if err := json.Unmarshal(raw, &next); err != nil {
				var zero C
				return zero, errors.New(`feature_channel must be "stable", "beta", or "dev"`)
			}
			next = strings.ToLower(strings.TrimSpace(next))
			if next != "stable" && next != "beta" && next != "dev" {
				var zero C
				return zero, errors.New(`feature_channel must be "stable", "beta", or "dev"`)
			}
			v, ok := c.saved(ctx)
			if !ok {
				var zero C
				return zero, c.unread
			}
			before := effective(*field(&v))
			storedNext := next
			if storedNext == "stable" {
				storedNext = ""
			}
			return c.prepare(newLabChange(FeatureChannelKey, fieldValue(field), v, storedNext,
				func(p *P) { *field(p) = storedNext }, before, next, false, title))
		},
	}
}

func (c LabCatalog[P, C]) timezoneEntry(tzField func(*P) *string, pickedField func(*P) **bool) Lab[P, C] {
	title := func(l i18n.Lang) string { return i18n.T(l, "assistant-settings_tool.title_timezone") }
	type tzState struct {
		Timezone string `json:"timezone"`
		Picked   bool   `json:"picked"`
	}
	snapshot := func(p P) json.RawMessage {
		picked := *pickedField(&p)
		return SettingJSON(tzState{
			Timezone: strings.TrimSpace(*tzField(&p)),
			Picked:   picked != nil && *picked,
		})
	}
	return Lab[P, C]{
		spec:  ManagerEntry(TimezoneKey, []string{"get", "set"}),
		title: title,
		get: func(ctx context.Context) (string, error) {
			v, ok := c.read(ctx)
			if !ok {
				return "", c.unread
			}
			return *tzField(&v), nil
		},
		set: func(ctx context.Context, raw json.RawMessage) (C, error) {
			var next string
			if err := json.Unmarshal(raw, &next); err != nil {
				var zero C
				return zero, errors.New("timezone must be an IANA time zone string or empty string")
			}
			next = strings.TrimSpace(next)
			if next != "" {
				if _, err := time.LoadLocation(next); err != nil {
					var zero C
					return zero, fmt.Errorf("invalid IANA time zone %q", next)
				}
			}
			v, ok := c.saved(ctx)
			if !ok {
				var zero C
				return zero, c.unread
			}
			before := strings.TrimSpace(*tzField(&v))
			current := fieldValue(tzField)
			var after any = next
			if bytes.Equal(current(v), SettingJSON(next)) {
				current = snapshot
				after = tzState{Timezone: next, Picked: next != ""}
			}
			return c.prepare(newLabChange(TimezoneKey, current, v, after, func(p *P) {
				*tzField(p) = next
				if next == "" {
					*pickedField(p) = nil
				} else {
					picked := true
					*pickedField(p) = &picked
				}
			}, before, next, false, title))
		},
	}
}

func (c LabCatalog[P, C]) approvalPreviewMaxCharsEntry(field func(*P) **int) Lab[P, C] {
	title := func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.title_approval_inline_preview_max_chars")
	}
	return Lab[P, C]{
		spec:  ManagerEntry(ApprovalInlinePreviewMaxCharsKey, []string{"get", "set"}),
		title: title,
		get: func(ctx context.Context) (string, error) {
			v, ok := c.read(ctx)
			if !ok {
				return "", c.unread
			}
			return strconv.Itoa(proto.ApprovalInlinePreviewMaxChars(*field(&v))), nil
		},
		set: func(ctx context.Context, raw json.RawMessage) (C, error) {
			var nextVal int
			if err := json.Unmarshal(raw, &nextVal); err != nil || !proto.ValidApprovalInlinePreviewMaxChars(&nextVal) {
				var zero C
				return zero, fmt.Errorf("%s must be 0 (default 8000) or an integer from 200 to 16000", ApprovalInlinePreviewMaxCharsKey)
			}
			v, ok := c.saved(ctx)
			if !ok {
				var zero C
				return zero, c.unread
			}
			before := proto.ApprovalInlinePreviewMaxChars(*field(&v))
			normalized := proto.NormalizeApprovalInlinePreviewMaxChars(&nextVal)
			afterEffective := proto.ApprovalInlinePreviewMaxChars(normalized)
			return c.prepare(newLabChange(ApprovalInlinePreviewMaxCharsKey, fieldValue(field), v, normalized,
				func(p *P) { *field(p) = normalized }, before, afterEffective, false, title))
		},
	}
}

func (c LabCatalog[P, C]) profileBoolEntry(key, msgSuffix string, field func(*P) **bool, fallback bool) Lab[P, C] {
	title := func(l i18n.Lang) string { return i18n.T(l, "assistant-settings_tool.title_"+msgSuffix) }
	effective := func(p *bool) bool {
		if p == nil {
			return fallback
		}
		return *p
	}
	return Lab[P, C]{
		spec:  ManagerEntry(key, []string{"get", "set"}),
		title: title,
		get: func(ctx context.Context) (string, error) {
			v, ok := c.read(ctx)
			if !ok {
				return "", c.unread
			}
			return strconv.FormatBool(effective(*field(&v))), nil
		},
		set: func(ctx context.Context, raw json.RawMessage) (C, error) {
			trimmed := bytes.TrimSpace(raw)
			if !bytes.Equal(trimmed, []byte("true")) && !bytes.Equal(trimmed, []byte("false")) {
				var zero C
				return zero, fmt.Errorf("%s must be true or false", key)
			}
			nextVal, _ := strconv.ParseBool(string(trimmed))
			v, ok := c.saved(ctx)
			if !ok {
				var zero C
				return zero, c.unread
			}
			before := effective(*field(&v))
			nextPtr := &nextVal
			return c.prepare(newLabChange(key, fieldValue(field), v, nextPtr,
				func(p *P) { *field(p) = nextPtr }, before, nextVal, false, title))
		},
	}
}

func (c LabCatalog[P, C]) profileIntEntry(key, msgSuffix string, field func(*P) **int, fallback, lo, hi int) Lab[P, C] {
	title := func(l i18n.Lang) string { return i18n.T(l, "assistant-settings_tool.title_"+msgSuffix) }
	effective := func(p *int) int {
		if p == nil {
			return fallback
		}
		return *p
	}
	return Lab[P, C]{
		spec:  ManagerEntry(key, []string{"get", "set"}),
		title: title,
		get: func(ctx context.Context) (string, error) {
			v, ok := c.read(ctx)
			if !ok {
				return "", c.unread
			}
			return strconv.Itoa(effective(*field(&v))), nil
		},
		set: func(ctx context.Context, raw json.RawMessage) (C, error) {
			var nextVal int
			if err := json.Unmarshal(raw, &nextVal); err != nil || nextVal < lo || nextVal > hi {
				var zero C
				return zero, fmt.Errorf("%s must be an integer from %d to %d", key, lo, hi)
			}
			v, ok := c.saved(ctx)
			if !ok {
				var zero C
				return zero, c.unread
			}
			before := effective(*field(&v))
			nextPtr := &nextVal
			return c.prepare(newLabChange(key, fieldValue(field), v, nextPtr,
				func(p *P) { *field(p) = nextPtr }, before, nextVal, false, title))
		},
	}
}

// SpendingCapGet reads the active global API spending-cap policy snapshot as JSON.
func SpendingCapGet(limiter func() *spendcap.Limiter) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		var l *spendcap.Limiter
		if limiter != nil {
			l = limiter()
		}
		if l == nil {
			l = spendcap.Default()
		}
		raw, err := json.Marshal(l.Snapshot())
		return string(raw), err
	}
}

// SpendingCapSet validates and prepares a Tier 3 owner-confirmed change to assistant.spending_cap.
func SpendingCapSet[C any](
	store func() platform.Store,
	limiter func() *spendcap.Limiter,
	adapt func(string, func(i18n.Lang) string, func(context.Context) (string, error), error) (C, error),
) func(context.Context, json.RawMessage) (C, error) {
	return func(ctx context.Context, raw json.RawMessage) (C, error) {
		var req assistantwire.SpendingCapPolicy
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			return adapt("", nil, nil, fmt.Errorf("invalid spending_cap policy: %w", err))
		}
		normalized, err := spendcap.ValidatePolicy(req)
		if err != nil {
			return adapt("", nil, nil, err)
		}
		var l *spendcap.Limiter
		if limiter != nil {
			l = limiter()
		}
		if l == nil {
			l = spendcap.Default()
		}
		before := l.Snapshot().Policy
		beforeJSON, _ := json.Marshal(before)
		afterJSON, _ := json.Marshal(normalized)
		if bytes.Equal(beforeJSON, afterJSON) {
			return adapt(SpendingCapSettingToolKey+" is unchanged", nil, nil, nil)
		}
		st := store()
		if st == nil {
			return adapt("", nil, nil, errors.New("no database on this hub"))
		}
		cardText := func(lang i18n.Lang) string {
			return i18n.T(lang, "assistant-settings_tool.change_spending_cap", i18n.Args{
				"before": string(beforeJSON), "after": string(afterJSON),
			})
		}
		apply := func(ctx context.Context) (string, error) {
			if err := st.PutSetting(ctx, assistantwire.SpendingCapSettingKey, normalized); err != nil {
				return "", err
			}
			if err := l.SetPolicy(normalized); err != nil {
				return "", err
			}
			out, _ := json.Marshal(l.Snapshot())
			return string(out), nil
		}
		return adapt("", cardText, apply, nil)
	}
}

// WorkflowBudgetGet reads the active per-workflow budget policy as JSON.
func WorkflowBudgetGet(controller func() *workflowbudget.Controller) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		ctrl := controller()
		var pol assistantwire.WorkflowBudgetPolicy
		if ctrl != nil {
			pol = ctrl.Policy()
		}
		raw, err := json.Marshal(pol)
		return string(raw), err
	}
}

// WorkflowBudgetSet validates and prepares a Tier 3 owner-confirmed change to assistant.workflow_budget.
func WorkflowBudgetSet[C any](
	store func() platform.Store,
	controller func() *workflowbudget.Controller,
	adapt func(string, func(i18n.Lang) string, func(context.Context) (string, error), error) (C, error),
) func(context.Context, json.RawMessage) (C, error) {
	return func(ctx context.Context, raw json.RawMessage) (C, error) {
		var req assistantwire.WorkflowBudgetPolicy
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			return adapt("", nil, nil, fmt.Errorf("invalid workflow_budget policy: %w", err))
		}
		normalized, err := workflowbudget.ValidatePolicy(req)
		if err != nil {
			return adapt("", nil, nil, err)
		}
		ctrl := controller()
		var before assistantwire.WorkflowBudgetPolicy
		if ctrl != nil {
			before = ctrl.Policy()
		}
		beforeJSON, _ := json.Marshal(before)
		afterJSON, _ := json.Marshal(normalized)
		if bytes.Equal(beforeJSON, afterJSON) {
			return adapt(WorkflowBudgetSettingToolKey+" is unchanged", nil, nil, nil)
		}
		st := store()
		if st == nil {
			return adapt("", nil, nil, errors.New("no database on this hub"))
		}
		cardText := func(lang i18n.Lang) string {
			return i18n.T(lang, "assistant-settings_tool.change_workflow_budget", i18n.Args{
				"before": string(beforeJSON), "after": string(afterJSON),
			})
		}
		apply := func(ctx context.Context) (string, error) {
			if err := st.PutSetting(ctx, assistantwire.WorkflowBudgetPolicySettingKey, normalized); err != nil {
				return "", err
			}
			if ctrl != nil {
				if err := ctrl.SetPolicy(normalized); err != nil {
					return "", err
				}
			}
			return string(afterJSON), nil
		}
		return adapt("", cardText, apply, nil)
	}
}
