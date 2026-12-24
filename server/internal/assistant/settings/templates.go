package settings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Templates (#16772, docs/protocol/protocol.md "Templates"): a template is a named set of configuration the owner applies
// in one step from Settings › General › Templates. The apps apply its browser, navigation and extension parts through
// their own routes; its `settings` part is persona_settings keys, which only the manager can check and write. This route
// is that part: each item goes through the same setter persona_settings uses (its validation, its before → after words
// and its write), so a template can carry any of the assistant's own settings without a second copy of their rules.
//
// It is the owner's own action from the settings page (a full device, as every other settings write), so it takes no
// card; `dry_run` answers what each item would do first, and the app shows that before the owner applies it. Items run
// in order and independently: one that fails does not stop the rest, and each answers what happened to it.

// MaxTemplateSettings bounds one template's settings part.
const MaxTemplateSettings = 64

// Template setting statuses: what the item would do (change, unchanged) on a dry run, what it did (applied, unchanged,
// failed) otherwise, or why it was left alone (unsupported: not a setting this manager writes; not_allowed: excluded
// below; invalid: its setter refused the value).
const (
	TemplateStatusChange      = "change"
	TemplateStatusUnchanged   = "unchanged"
	TemplateStatusApplied     = "applied"
	TemplateStatusFailed      = "failed"
	TemplateStatusUnsupported = "unsupported"
	TemplateStatusNotAllowed  = "not_allowed"
	TemplateStatusInvalid     = "invalid"
)

// templateExcludedKeys are settings a template may not carry: they grant permissions or speak for the owner, and stay
// changes the owner makes one by one (standing authorizations only from the main conversation; the outward-message
// identity because it decides who messages are sent as; tasks.trust because it lets plans run without asking).
var templateExcludedKeys = map[string]bool{
	"assistant.standing_authorizations": true,
	"assistant.outbound_identity":       true,
	trustSettingKey:                     true,
}

type templateSettingItem struct {
	Key    string          `json:"key"`
	Action string          `json:"action,omitempty"` // set (the default), add or remove, as the setting takes
	Value  json.RawMessage `json:"value"`
}

type templateSettingsRequest struct {
	Settings []templateSettingItem `json:"settings"`
	DryRun   bool                  `json:"dry_run"`
}

type templateSettingResult struct {
	Key    string `json:"key"`
	Action string `json:"action"`
	Title  string `json:"title,omitempty"`
	Status string `json:"status"`
	// Text is the change in the owner's words (the card persona_settings would show) for change, or what the setter
	// said for applied and unchanged.
	Text  string `json:"text,omitempty"`
	Error string `json:"error,omitempty"`
}

// TemplateAction runs one prepared template setting item: unchanged when apply is nil, preview on dry run, write otherwise.
type TemplateAction struct {
	title   string
	summary string
	card    func(i18n.Lang) string
	apply   func(context.Context) (string, error)
}

// NewTemplateAction builds a prepared template setting action for TemplateRoutes.
func NewTemplateAction(title, summary string, card func(i18n.Lang) string, apply func(context.Context) (string, error)) TemplateAction {
	return TemplateAction{title: title, summary: summary, card: card, apply: apply}
}

// TemplateHost connects POST /api/v1/templates/settings to the manager's persona_settings setters.
type TemplateHost interface {
	Lang(context.Context) i18n.Lang
	PrepareTemplateSetting(ctx context.Context, key, action string, value json.RawMessage, l i18n.Lang) (actionPlan TemplateAction, found bool, invalid bool, err error)
}

// TemplateRoutes registers POST /api/v1/templates/settings.
func TemplateRoutes(handle func(string, http.HandlerFunc), h TemplateHost) {
	handle(assistantwire.RouteTemplateSettings, func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only a device with full access may apply a template"))
			return
		}
		var body templateSettingsRequest
		if err := reqbody.Decode(w, r, &body, 256<<10); err != nil || body.Settings == nil {
			reqbody.WriteErr(w, err, errors.New("settings is required"))
			return
		}
		if len(body.Settings) > MaxTemplateSettings {
			apierr.Write(w, http.StatusBadRequest, errors.New("a template carries at most 64 settings"))
			return
		}
		ctx := r.Context()
		l := h.Lang(ctx)
		results := make([]templateSettingResult, 0, len(body.Settings))
		for _, item := range body.Settings {
			results = append(results, runTemplateSetting(ctx, h, item, body.DryRun, l))
		}
		apierr.WriteJSON(w, map[string]any{"results": results, "dry_run": body.DryRun})
	})
}

// OwnSettingCardTitle returns the localized approval-card title for a managed setting.
func OwnSettingCardTitle(key, fallbackTitle string, cardTitle func(i18n.Lang) string, l i18n.Lang) string {
	if cardTitle != nil {
		return cardTitle(l)
	}
	if k, ok := CardTitleKeys[key]; ok {
		return i18n.T(l, "assistant-settings_tool."+k)
	}
	return fallbackTitle
}

// MissingManagedSettingError reports a known reason why a managed setting key is absent, or nil when it is simply unknown.
func MissingManagedSettingError(key string, errUIUnavailable, errNoDirection error) error {
	switch {
	case key == UIPlacementsKey:
		return errUIUnavailable
	case key == RetiredModelLedBundleKey:
		return ErrModelLedBundleRetired
	}
	if _, ok := DirectionPromptID(key); ok {
		return errNoDirection
	}
	if _, ok := DirectionAutoReviewPolicyID(key); ok {
		return errNoDirection
	}
	return MissingModuleSetting(key)
}

// IsTemplateExcluded reports whether a template may never carry key.
func IsTemplateExcluded(key string) bool {
	canonical := ManagerKey(key)
	_, directionPrompt := DirectionPromptID(canonical)
	return templateExcludedKeys[canonical] || directionPrompt
}

func runTemplateSetting(ctx context.Context, h TemplateHost, item templateSettingItem, dryRun bool, l i18n.Lang) templateSettingResult {
	res := templateSettingResult{Key: item.Key, Action: item.Action}
	if res.Action == "" {
		res.Action = "set"
	}
	if IsTemplateExcluded(item.Key) {
		res.Status = TemplateStatusNotAllowed
		return res
	}
	if !slices.Contains([]string{"set", "add", "remove"}, res.Action) {
		_, found, _, err := h.PrepareTemplateSetting(ctx, item.Key, "", nil, l)
		switch {
		case err != nil:
			res.Status, res.Error = TemplateStatusFailed, err.Error()
		case !found:
			res.Status = TemplateStatusUnsupported
		default:
			res.Status, res.Error = TemplateStatusInvalid, "action must be set, add or remove"
		}
		return res
	}
	plan, found, invalid, err := h.PrepareTemplateSetting(ctx, item.Key, res.Action, item.Value, l)
	switch {
	case err != nil && !invalid:
		res.Status, res.Error = TemplateStatusFailed, err.Error()
	case !found:
		res.Status = TemplateStatusUnsupported
	case invalid:
		res.Title = plan.title
		res.Status, res.Error = TemplateStatusInvalid, err.Error()
	case plan.apply == nil:
		res.Title = plan.title
		res.Status, res.Text = TemplateStatusUnchanged, plan.summary
	case dryRun:
		res.Title = plan.title
		if plan.card != nil {
			res.Text = plan.card(l)
		}
		res.Status = TemplateStatusChange
	default:
		res.Title = plan.title
		text, applyErr := plan.apply(ctx)
		if applyErr != nil {
			res.Status, res.Error = TemplateStatusFailed, applyErr.Error()
			return res
		}
		res.Status, res.Text = TemplateStatusApplied, text
	}
	return res
}
