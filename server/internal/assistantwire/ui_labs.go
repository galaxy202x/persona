package assistantwire

import "github.com/nwverse/persona/server/internal/proto"

type LabChoice = proto.OptionalBool

const (
	LabUnset = proto.BoolUnset
	LabOff   = proto.BoolFalse
	LabOn    = proto.BoolTrue
)

// LabChoiceOf converts a nullable expected_ui_labs entry to its stored value.
func LabChoiceOf(v *bool) LabChoice {
	if v == nil {
		return LabUnset
	}
	return proto.BoolOf(*v)
}

// UILabs advertises support with null until a device saves an explicit choice.
// Older managers omit the field, so clients can keep using browser preferences.
type UILabs struct {
	HealthMainChat    LabChoice `json:"health_main_chat"`
	MainContextMenu   LabChoice `json:"main_context_menu"`
	FocusedDirections LabChoice `json:"focused_directions"`
	TaskDetailTabs    LabChoice `json:"task_detail_tabs"`
	RPGRoleIcons      LabChoice `json:"rpg_role_icons"`
	TodoDetailLayout  LabChoice `json:"todo_detail_layout"`
	VerifyDrawer      LabChoice `json:"verify_drawer"`
	ReviewReport      LabChoice `json:"review_report"`
	SidebarKeepPlace  LabChoice `json:"sidebar_keep_place"`
	CodeProjects      LabChoice `json:"code_projects"`
	KBTopicTree       LabChoice `json:"kb_topic_tree"`
	SideWorkspace     LabChoice `json:"side_workspace"`
	SessionInsights   LabChoice `json:"session_insights"`
	SelectionMenu     LabChoice `json:"selection_menu"`
	// HideLeaderViewBar hides the pinned Focused/Full log switch bar in direction (leader) conversations while
	// keeping the default Focused view and the inline fold summary rows (#33228).
	HideLeaderViewBar LabChoice `json:"hide_leader_view_bar"`
	// SidebarDerivedClickPopover controls whether a plain click on a derived-sidebar conversation row also opens the
	// derived work popover. Unset and explicit true keep the historical click-to-popover behavior; explicit false
	// navigates only and leaves the count entry as the popover's keyboard-accessible opener.
	SidebarDerivedClickPopover LabChoice `json:"sidebar_derived_click_popover"`
}

// LabExpectations contains the optional compare-and-swap values for a partial assistant settings update.
type LabExpectations struct {
	ExpectedUILabs                 map[string]*bool `json:"expected_ui_labs"`
	ExpectedWorkGuide              *bool            `json:"expected_work_guide"`
	ExpectedAgentsHighlights       *bool            `json:"expected_agents_highlights"`
	ExpectedTimelineHighlights     *bool            `json:"expected_timeline_highlights"`
	ExpectedReadableWorkRows       *bool            `json:"expected_readable_work_rows"`
	ExpectedCheckpointRewind       *bool            `json:"expected_workspace_checkpoint_rewind"`
	ExpectedCollaborationRoles     *bool            `json:"expected_collaboration_roles"`
	ExpectedCoveredByTask          *bool            `json:"expected_covered_by_task"`
	ExpectedVisualAnswersDensity   *string          `json:"expected_visual_answers_density"`
	ExpectedIntelligentUIV1        *bool            `json:"expected_intelligent_ui_v1"`
	ExpectedVisualAnswersLane2B    *bool            `json:"expected_visual_answers_lane2b"`
	ExpectedWorktreeBuildCache     *bool            `json:"expected_worktree_build_cache"`
	ExpectedHealthStrengthAtlas    *bool            `json:"expected_health_strength_atlas"`
	ExpectedSidebarDerivedNav      *bool            `json:"expected_sidebar_derived_nav"`
	ExpectedSwitchReferenceHandoff *bool            `json:"expected_switch_reference_handoff"`
}
