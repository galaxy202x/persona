package wa

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	hubSessionOriginAgent     = "lark_agent"
	hubSessionOriginExtID     = "whatsapp"
	hubAgentPurpose           = "lark.agent"
	maxHubSessionOriginRefLen = 128
)

type agentStarted struct {
	machineID, sessionID string
	replaced             bool
	launcher             string
	model                string
	effort               string
	keepTitle            bool
	clientMsgID          string
	deliveryPending      bool
	actualTarget         string
	actualCandidateKey   string
	fallbackFrom         string
	fallbackTo           string
}

type hubSendAck struct {
	Delivered       string `json:"delivered"`
	State           string `json:"state"`
	Queued          bool   `json:"queued"`
	WaitsOnComputer bool   `json:"waits_on_computer"`
}

func sendAckPending(status int, raw []byte) bool {
	if status == http.StatusAccepted {
		return true
	}
	var ack hubSendAck
	if len(raw) == 0 || json.Unmarshal(raw, &ack) != nil {
		return false
	}
	return ack.Delivered == "later" || ack.State == "pending" || ack.Queued || ack.WaitsOnComputer
}

func (a *agentRunner) postSessionMessage(ctx context.Context, path string, msg map[string]any) (bool, error) {
	var raw []byte
	status, err := a.hub.callWithStatus(ctx, http.MethodPost, path, msg, &raw)
	if err != nil {
		return false, err
	}
	return sendAckPending(status, raw), nil
}

func newHubClientMsgID() string {
	return "whatsapp-" + uuid.NewString()
}

func newHubOpID() string {
	return uuid.NewString()
}

func hubOpHeaders(opID string) map[string]string {
	opID = strings.TrimSpace(opID)
	if opID == "" {
		return nil
	}
	return map[string]string{"X-Persona-Op-Id": opID}
}

func (a *agentRunner) promoteSessionUnread(ctx context.Context, machineID, sessionID string) {
	if a == nil || a.hub == nil {
		return
	}
	machineID = strings.TrimSpace(machineID)
	sessionID = strings.TrimSpace(sessionID)
	if machineID == "" || sessionID == "" {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	path := "/api/v1/sessions/" + url.PathEscape(machineID) + "/" + url.PathEscape(sessionID) + "/unread-promote"
	err := a.hub.call(pctx, http.MethodPost, path, map[string]any{"promoted": true}, nil)
	if err == nil {
		return
	}
	if he := hubErrorOf(err); he != nil {
		switch he.status {
		case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusForbidden, http.StatusNotImplemented:
			return
		}
	}
	a.logf("whatsapp agent: promote session %s: %s", sessionID, safeHubMessage(err))
}

func (a *agentRunner) startDefault(ctx context.Context, machineID, sessionID string, prompt func(resumed bool) string, launcher string, pick agentPick, resumedRouteTarget string, ownerRequest bool) (agentStarted, error) {
	cfg := a.cfg()
	mode := cfg.AgentPermissionMode
	if pick.Launcher != "" {
		launcher = pick.Launcher
	}
	replaced := false
	if sessionID != "" && machineID != "" {
		path := "/api/v1/sessions/" + url.PathEscape(machineID) + "/" + url.PathEscape(sessionID)
		var err error
		if mode != "" && !(ownerRequest && resumedRouteTarget == agentRouteTargetSession) {
			err = a.hub.call(ctx, http.MethodPost, path+"/modes", map[string]any{"permission_mode": mode}, nil)
			if replaced = !errorAlreadyDelivered(err) && (notOpened(err) || conversationGone(err)); err != nil && !replaced {
				return agentStarted{}, fmt.Errorf("set /agent permission mode: %w", err)
			}
		}
		if !replaced {
			cid := newHubClientMsgID()
			msg := map[string]any{
				"text":          prompt(true),
				"client_msg_id": cid,
			}
			if pick.Launcher != "" {
				msg["launcher"] = pick.Launcher
			}
			var pending bool
			if pending, err = a.postSessionMessage(ctx, path+"/messages", msg); err == nil {
				actualTarget := ""
				if ownerRequest && resumedRouteTarget == agentRouteTargetSession {
					actualTarget = agentRouteTargetSession
				}
				return agentStarted{
					machineID:       machineID,
					sessionID:       sessionID,
					clientMsgID:     cid,
					deliveryPending: pending,
					actualTarget:    actualTarget,
				}, nil
			}
			if errors.Is(err, context.Canceled) || errorAlreadyDelivered(err) || isAmbiguousContinuationTransportError(err) || modelOrLauncherRefused(err) {
				return agentStarted{}, err
			}
			replaced = conversationGone(err)
		}
		a.logf("whatsapp agent: go on in %s: %s; starting a new conversation", sessionID, safeHubMessage(err))
	}
	machine := cfg.AgentMachine
	if pick.Machine != "" {
		machine = pick.Machine
	}
	return a.openAssistantConversationWithOp(ctx, prompt(false), launcher, "", "", machine, mode, replaced, newHubOpID())
}

func (a *agentRunner) openAssistantConversationWithOp(ctx context.Context, promptText, launcher, model, effort, machine, mode string, replaced bool, opID string) (agentStarted, error) {
	var res struct {
		Session struct {
			MachineID string `json:"machine_id"`
			SessionID string `json:"session_id"`
			Launcher  string `json:"launcher"`
			Model     string `json:"model"`
			Effort    string `json:"effort"`
		} `json:"session"`
	}
	in := map[string]any{
		"prompt":       promptText,
		"purpose":      hubAgentPurpose,
		"report_tasks": true,
	}
	if mode != "" {
		in["permission_mode"] = mode
	}
	if launcher != "" {
		in["launcher"] = launcher
	}
	if model != "" {
		in["model"] = model
	}
	if effort != "" {
		in["effort"] = effort
	}
	if machine != "" {
		in["machine_id"] = machine
	}
	if _, _, err := a.hub.callWithHeaders(ctx, http.MethodPost, "/api/v1/assistant/conversations", hubOpHeaders(opID), in, &res); err != nil {
		return agentStarted{}, err
	}
	if res.Session.SessionID == "" {
		return agentStarted{}, errors.New("the hub started no conversation")
	}
	return agentStarted{
		machineID: res.Session.MachineID,
		sessionID: res.Session.SessionID,
		replaced:  replaced,
		launcher:  res.Session.Launcher,
		model:     res.Session.Model,
		effort:    res.Session.Effort,
	}, nil
}
