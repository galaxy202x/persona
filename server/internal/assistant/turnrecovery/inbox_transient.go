package turnrecovery

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
)

// ClassifyInboxTransient decides whether agents_work may enroll or execute a WaitTransient retry for
// an origin=="inbox" session.
//
// Ownership and retirement rules:
//   - An open Inbox item actively in HandlingLooking (or AgentRunning/Wake) with inbox.agent enabled
//     is owned by sweepInboxAgents, which handles retries, PrepareInboxSessionSend model alignment,
//     and cross-engine detachLost; agents_work must not race it.
//   - An open Inbox item with an active user-triggered draft-agent handoff (PendingSuggestion)
//     keeps agents_work transient recovery running even when inbox.agent is disabled.
//   - When inbox.agent is disabled or the item is closed, detached, failed, or settled, background
//     agents_work retries must stop unless the owner explicitly initiated the failed turn.
//   - Standalone origin=="inbox" sessions (no linked item and no OriginRef) or owner-continued turns
//     may proceed through agents_work, which must align sends via PrepareInboxSessionSend.
func ClassifyInboxTransient(inboxAgentEnabled, ownerContinued, hasOpenAttached, openLooking, openFailed, hasPendingHandoff, hasDetachedOrOld bool) (allow bool, reason string) {
	if hasOpenAttached {
		if openLooking {
			if inboxAgentEnabled {
				return false, "inbox sweep owns retry"
			}
			if ownerContinued || hasPendingHandoff {
				return true, ""
			}
			return false, "inbox agent disabled"
		}
		if ownerContinued || hasPendingHandoff {
			return true, ""
		}
		if openFailed {
			return false, "inbox handling failed"
		}
		return false, "inbox handling settled"
	}
	if hasPendingHandoff {
		return true, ""
	}
	if hasDetachedOrOld {
		if ownerContinued {
			return true, ""
		}
		return false, "inbox item closed or detached"
	}
	if !inboxAgentEnabled && !ownerContinued {
		return false, "inbox agent disabled"
	}
	return true, ""
}

// PriorOwnerContinued reports whether a prior WaitTransient work row authorizes continuing an
// owner-initiated inbox transient retry chain across subsequent retry turns and manager restarts.
func PriorOwnerContinued(had bool, prev proto.WorkState, prevOwner bool) bool {
	return had && prevOwner && prev.Phase == proto.WorkBlocked && prev.On == proto.WaitTransient
}

// CarryOwnerContinued computes whether cur preserves owner-continued inbox transient authorization.
func CarryOwnerContinued(cur, prev proto.WorkState, liveOwner, prevOwner bool) bool {
	if cur.Phase != proto.WorkBlocked || cur.On != proto.WaitTransient {
		return false
	}
	return liveOwner || PriorOwnerContinued(true, prev, prevOwner)
}

// InboxRetryLauncher returns the effective launcher for transient retry policy and pacing checks on
// an origin=="inbox" session, preferring the prepared inbox target launcher over the session's stale
// historical launcher so an unusable old launcher does not prematurely kill a retry after inbox.agent
// has switched to a healthy launcher.
func InboxRetryLauncher(sessionLauncher string, preparedParams map[string]any) string {
	if planned, _ := preparedParams["launcher"].(string); strings.TrimSpace(planned) != "" {
		return strings.TrimSpace(planned)
	}
	return sessionLauncher
}

// InboxRetryTargetSession returns c with Launcher, Model, RequestedModel, and QuotaScope aligned
// to a read-only or prepared inbox target so policy checks and shared channel pacing target the
// actual launcher and model rather than stale session metadata.
func InboxRetryTargetSession(c proto.Session, targetLauncher, targetModel string) proto.Session {
	targetLauncher = strings.TrimSpace(targetLauncher)
	targetModel = strings.TrimSpace(targetModel)
	if targetLauncher != "" && targetLauncher != c.Launcher {
		c.Launcher = targetLauncher
		c.SetQuotaScope("")
		if targetModel == "" {
			c.Model = ""
			c.RequestedModel = nil
		}
	}
	if targetModel != "" {
		c.Model = targetModel
		if c.RequestedModel != nil {
			m := targetModel
			c.RequestedModel = &m
		}
	}
	return c
}

// InboxRetrySession returns c aligned to the prepared inbox target launcher and model when
// PrepareInboxSessionSend selects a different compatible target.
func InboxRetrySession(c proto.Session, preparedParams map[string]any) proto.Session {
	plannedLauncher, _ := preparedParams["launcher"].(string)
	plannedModel, _ := preparedParams["model"].(string)
	return InboxRetryTargetSession(c, plannedLauncher, plannedModel)
}

// SwitchedInboxRetryDelay computes bounded jittered retry backoff when an inbox transient retry
// switches away from the failed session's historical launcher or model, avoiding poisoning the
// healthy target launcher/model in shared 429 rate-limit pacing.
func SwitchedInboxRetryDelay(retries, retryBaseSeconds int, rateLimited, capacityQueued bool, capacityInitial time.Duration) time.Duration {
	defaultBase := 15
	if capacityQueued {
		defaultBase = int(capacityInitial / time.Second)
	}
	baseSec := retryBaseSeconds
	if baseSec <= 0 {
		baseSec = defaultBase
	}
	ceiling := modelretry.Ceiling(time.Duration(min(baseSec, 1800))*time.Second, retries, rateLimited)
	return modelretry.DelayWithHint(ceiling, 0, modelretry.MaxDelay, 0, 0, true)
}

// InboxLauncherIncompatibleInPlace reports whether switching an existing inbox session to
// targetLauncher crosses an engine, runtime-vs-native, or managed private-profile boundary.
func InboxLauncherIncompatibleInPlace(sourceKind, sessEngine, curLauncher, curRuntimeSrc, targetEngine, targetLauncher, targetRuntimeSrc string, leavesPrivateProfile bool) bool {
	targetLauncher = strings.TrimSpace(targetLauncher)
	if targetLauncher == "" {
		return false
	}
	if sessEngine != "" && targetEngine != "" && sessEngine != targetEngine {
		return true
	}
	curLauncher = strings.TrimSpace(curLauncher)
	if sourceKind == proto.SourceRuntime {
		if curLauncher != "" && curLauncher != targetLauncher {
			return true
		}
		if curLauncher == "" && targetRuntimeSrc == "" {
			return true
		}
		return false
	}
	if curLauncher == "" && targetRuntimeSrc != "" {
		return true
	}
	if curLauncher != "" && curLauncher != targetLauncher {
		return curRuntimeSrc != targetRuntimeSrc || leavesPrivateProfile
	}
	return false
}

// PickInboxTargetCandidate selects the first usable candidate from an ordered [primary, backups...]
// list of (launcher, model) pairs without mutating health or probe state, skipping backups that
// cannot run in place and falling back to the primary candidate if every candidate is degraded.
func PickInboxTargetCandidate(candidates [][2]string, unusable func(launcher, model string) bool, incompatibleBackup func(launcher string) bool) (launcher, model string) {
	var firstL, firstM string
	for i, cand := range candidates {
		ln, m := strings.TrimSpace(cand[0]), strings.TrimSpace(cand[1])
		if ln == "" {
			continue
		}
		if firstL == "" {
			firstL, firstM = ln, m
		}
		if i > 0 && incompatibleBackup != nil && incompatibleBackup(ln) {
			continue
		}
		if unusable == nil || !unusable(ln, m) {
			return ln, m
		}
	}
	return firstL, firstM
}

// ApplyInboxRetryParams copies prepared inbox model/launcher params into dst without overwriting
// core send identity keys.
func ApplyInboxRetryParams(dst, prepared map[string]any) {
	for k, v := range prepared {
		switch k {
		case "session_id", "text", "client_msg_id", "message_source":
			continue
		default:
			dst[k] = v
		}
	}
}
