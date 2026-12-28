package convpins

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ValidateSupervisorTarget validates that id may receive task_plan(supervisor=...) or agent_transfer work:
// an active space supervisor, a conversation-backed direction lead (never an outside reporting direction),
// or any active eligible non-main assistant conversation.
func ValidateSupervisorTarget(
	id string,
	isSpace, isLeader, hasDirection, directionLoaded, outside, eligibleSide bool,
	errUnavailable error,
) error {
	if isSpace {
		return nil
	}
	if isLeader {
		if !directionLoaded {
			return errUnavailable
		}
		if outside {
			return i18n.Err("assistant-conversations.reporting_direction_supervisor")
		}
		return nil
	}
	if hasDirection && outside {
		return i18n.Err("assistant-conversations.reporting_direction_supervisor")
	}
	if eligibleSide {
		return nil
	}
	return fmt.Errorf("%s is not an active supervisor or eligible assistant conversation (conversations_list or GET /api/v1/assistant/leaders lists them)", id)
}

// CanTransferTasks reports whether caller self may invoke agent_transfer (main, an active supervisor, or an eligible
// non-main assistant conversation handing off its own supervised task).
func CanTransferTasks(isMain, isLeader, eligibleSide bool) bool {
	return isMain || isLeader || eligibleSide
}

// TransferRefusalWho returns the actor clause explaining who may transfer a task currently supervised by cur.
func TransferRefusalWho(isMain, isLeader, eligibleSide bool) string {
	if !isMain && (isLeader || eligibleSide) {
		return "only that supervisor, the main conversation, or the owner can move it"
	}
	return "only the main conversation or the owner can move it"
}

// CanReportProgress reports whether caller self may report goal-level progress through leader_progress.
func CanReportProgress(ctx context.Context, self string, isLeader, eligibleSide func(context.Context, string) bool) bool {
	if strings.TrimSpace(self) == "" {
		return false
	}
	return isLeader(ctx, self) || eligibleSide(ctx, self)
}

// CanCreateConversationDirection reports whether id without an existing direction record may lazily materialize one
// for per-conversation notes or auto-review policy writes.
func CanCreateConversationDirection(id string, requireCurrent, isLeader, eligibleSide bool) bool {
	if strings.TrimSpace(id) == "" {
		return false
	}
	if requireCurrent {
		return isLeader
	}
	return isLeader || eligibleSide
}

// ShouldApplyConversationNotes reports whether conversation id should receive saved direction/conversation notes in
// its own role policy or in newly dispatched Agents. Legacy ended directions (ConversationOnly == false, not in
// assistant.leaders) do not apply notes even before directionsSync sets EndedAt.
func ShouldApplyConversationNotes(isLeader, hasRecord, conversationOnly, ended, outside, hasNotes bool) bool {
	if !hasNotes || outside || !hasRecord || ended {
		return false
	}
	return isLeader || conversationOnly
}

// DeleteProtectionKey returns the i18n key protecting conversation id from deletion, or "" when unprotected.
func DeleteProtectionKey(isMainOrBg, isDirectionLead, isPinned bool) string {
	return DeleteProtectionKeyWithGroup(isMainOrBg, isDirectionLead, isPinned, false)
}

// DeleteProtectionKeyWithGroup returns the i18n key protecting conversation id from deletion,
// distinguishing Pinned, custom sidebar tag groups, and direction leads.
func DeleteProtectionKeyWithGroup(isMainOrBg, isDirectionLead, isPinned, isGrouped bool) string {
	switch {
	case isMainOrBg:
		return "assistant-conversation_delete.protected"
	case isPinned:
		return "assistant-conversation_delete.pinned_protected"
	case isGrouped:
		return "assistant-conversation_delete.grouped_protected"
	case isDirectionLead:
		return "assistant-conversation_delete.lead_protected"
	default:
		return ""
	}
}

// DeleteProtectionKeyFor returns the i18n key protecting conversation id from deletion, allowing an active
// direction lead (and its direction pin) to pass when endDirection is explicitly requested.
func DeleteProtectionKeyFor(isMainOrBg, isDirectionLead, isPinned, endDirection bool) string {
	return DeleteProtectionKeyForWithGroup(isMainOrBg, isDirectionLead, isPinned, false, endDirection)
}

// DeleteProtectionKeyForWithGroup returns the i18n key protecting conversation id from deletion,
// allowing an active direction lead (and its pin or sidebar group) to pass when endDirection is explicitly requested.
func DeleteProtectionKeyForWithGroup(isMainOrBg, isDirectionLead, isPinned, isGrouped, endDirection bool) string {
	if endDirection && isDirectionLead {
		return DeleteProtectionKeyWithGroup(isMainOrBg, false, false, false)
	}
	return DeleteProtectionKeyWithGroup(isMainOrBg, isDirectionLead, isPinned, isGrouped)
}

// DeleteEndDirection applies the profile mutation for deleting an active direction conversation:
// it refuses outside directions, ends id in leaders, and drops id's pin in one profile transaction.
func DeleteEndDirection(leaders *[]string, pins *[]assistantwire.ConversationPin, id string, outside bool, errOutside error) (ended, changed bool, err error) {
	if !slices.Contains(*leaders, id) {
		return false, false, nil
	}
	if outside {
		return false, false, errOutside
	}
	ended = End(leaders, id)
	dropped := DropPin(pins, id)
	return ended, ended || dropped, nil
}

// CheckDeleteDirectionSnapshot validates that an active direction can be ended during conversation deletion.
func CheckDeleteDirectionSnapshot(loaded, outside bool, lang i18n.Lang, errUnavailable error) error {
	if !loaded {
		return errUnavailable
	}
	if outside {
		return &rpc.Error{Code: "conversation_protected", Message: i18n.T(lang, "assistant-conversation_delete.lead_protected")}
	}
	return nil
}

// DeleteEndTasksPlan checks whether open tasks owned or supervised by id block deletion.
// When endingDirection is true, tasks that are only supervised by id (origin != id) can be handed back to main
// if main can receive them; tasks with origin == id (or supervised by id without a valid main target) still block.
func DeleteEndTasksPlan(id, main string, endingDirection bool, mainReady bool, visit func(yield func(origin, supervisor string) bool)) (blocked bool, needsHandBack bool) {
	visit(func(origin, supervisor string) bool {
		if origin == id {
			blocked = true
			return false
		}
		if supervisor == id {
			if !endingDirection || main == "" || main == id || !mainReady {
				blocked = true
				return false
			}
			needsHandBack = true
		}
		return true
	})
	return blocked, needsHandBack
}

// PrepareDeleteDirection decides whether conversation deletion with endDirection may hand back supervised tasks
// (either because id is an active conversation-backed direction or because id is an already-ended non-outside
// direction retrying a failed hand-back) and validates the active direction snapshot before any state changes.
func PrepareDeleteDirection(endDirection, isLead, loaded, outside, ended bool, lang i18n.Lang, errUnavailable error) (endingDirection, canHandBack bool, err error) {
	if !endDirection {
		return false, false, nil
	}
	if isLead {
		if err := CheckDeleteDirectionSnapshot(loaded, outside, lang, errUnavailable); err != nil {
			return false, false, err
		}
		return true, true, nil
	}
	return false, loaded && !outside && ended, nil
}

// RunDeleteDirectionEnd executes active-direction termination and/or ended-direction hand-back recovery, then
// rechecks that no open tasks remain owned or supervised by id before committing deletion.
func RunDeleteDirectionEnd(
	id string,
	endingDirection, needsHandBack bool,
	lang i18n.Lang,
	endLead func() (bool, error),
	stillDirection func() bool,
	handBack func(),
	visitOpenTodos func(yield func(origin, supervisor string) bool),
) (bool, error) {
	directionEnded := false
	if endingDirection {
		ended, err := endLead()
		if err != nil {
			if errors.Is(err, ErrRole) {
				return false, &rpc.Error{Code: "conversation_protected", Message: i18n.T(lang, "assistant-conversation_delete.lead_protected")}
			}
			return false, err
		}
		directionEnded = ended
		if !directionEnded && stillDirection() {
			return false, &rpc.Error{Code: "conversation_protected", Message: i18n.T(lang, "assistant-conversation_delete.lead_protected")}
		}
	}
	if needsHandBack && !directionEnded {
		handBack()
	}
	if directionEnded || needsHandBack {
		if blocked, _ := DeleteEndTasksPlan(id, "", false, false, visitOpenTodos); blocked {
			return directionEnded, &rpc.Error{Code: "conversation_busy", Message: i18n.T(lang, "assistant-conversation_delete.tasks_active")}
		}
	}
	return directionEnded, nil
}

// DeleteReply builds the HTTP JSON body for DELETE /api/v1/assistant/conversations/{id}.
func DeleteReply(directionEnded bool) map[string]any {
	out := map[string]any{"ok": true, "deleted": true}
	if directionEnded {
		out["direction_ended"] = true
	}
	return out
}

// ErrTransferUnauthorized is returned when an ineligible caller invokes agent_transfer.
var ErrTransferUnauthorized = errors.New("only the main conversation or an active assistant conversation supervising its task may transfer tasks")
