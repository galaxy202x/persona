package codexask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidRemoteClaimGuardsTruthTable exercises the three claim guards over
// every generated flag combination and checks them against an independent
// boolean oracle.
func TestRapidRemoteClaimGuardsTruthTable(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ready := rapid.Bool().Draw(t, "ready")
		threadExists := rapid.Bool().Draw(t, "exists")
		joined := rapid.Bool().Draw(t, "joined")
		finished := rapid.Bool().Draw(t, "finished")
		existing := rapid.Bool().Draw(t, "existing")

		if got, want := CanStartClaim(ready, threadExists, joined, finished, existing),
			ready && threadExists && joined && !finished && !existing; got != want {
			t.Fatalf("CanStartClaim = %v want %v", got, want)
		}
		if got, want := CanRegisterClaim(ready, finished, existing),
			ready && !finished && !existing; got != want {
			t.Fatalf("CanRegisterClaim = %v want %v", got, want)
		}
		claimCurrent := rapid.Bool().Draw(t, "current")
		provisional := rapid.Bool().Draw(t, "provisional")
		ctxDone := rapid.Bool().Draw(t, "ctxDone")
		if got, want := CanDeliver(claimCurrent, finished, ready, joined, provisional, ctxDone),
			claimCurrent && !finished && ready && joined && !provisional && !ctxDone; got != want {
			t.Fatalf("CanDeliver = %v want %v", got, want)
		}
	})
}

// TestRapidRemoteClaimLifecycle models one request key through start, register
// and delivery. The invariant is that a key is finished at most once, a tracked
// or finished key cannot be claimed again, and a claim delivers only while it
// is current and every guard holds.
func TestRapidRemoteClaimLifecycle(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		const key = "k1"
		var ready, joined, provisional bool
		finished := false
		registered := false // c.asks[key] != nil
		current := true     // this worker still owns the claim
		ctxDone := false
		delivered := 0

		for step := 0; step < rapid.IntRange(1, 120).Draw(t, "steps"); step++ {
			switch rapid.IntRange(0, 7).Draw(t, "op") {
			case 0: // Connection/thread state changes.
				ready = rapid.Bool().Draw(t, "ready")
				joined = rapid.Bool().Draw(t, "joined")
				provisional = rapid.Bool().Draw(t, "provisional")
				ctxDone = rapid.Bool().Draw(t, "ctxDone")
			case 1: // First claim attempt under the start guard.
				if CanStartClaim(ready, true, joined, finished, registered) && !registered && !finished {
					// Locked re-check then registration.
					if CanRegisterClaim(ready, finished, registered) {
						registered = true
						current = true
					}
				}
			case 2: // A competing start must be rejected once tracked/finished.
				if registered || finished {
					if CanStartClaim(ready, true, joined, finished, registered) {
						t.Fatalf("tracked/finished key %s passed start guard", key)
					}
					if CanRegisterClaim(ready, finished, registered) {
						t.Fatalf("tracked/finished key %s passed register guard", key)
					}
				}
			case 3: // The owning worker's post-answer delivery check.
				if registered && CanDeliver(current, finished, ready, joined, provisional, ctxDone) {
					finished = true
					registered = false
					delivered++
				}
			case 4: // A superseded worker loses currentness.
				current = rapid.Bool().Draw(t, "current")
			case 5: // Context cancellation.
				ctxDone = true
			case 6: // A new request generation reuses the key after finish.
				if finished {
					finished = false
					registered = false
					current = true
					ctxDone = false
					delivered = 0
				}
			case 7: // A stale worker's delivery is always rejected.
				if !current && CanDeliver(current, finished, ready, joined, provisional, ctxDone) {
					t.Fatalf("stale worker passed delivery guard")
				}
			}
			if delivered > 1 {
				t.Fatalf("key delivered %d times in one generation", delivered)
			}
		}
	})
}

// TestRapidValidRemoteResolution generates resolutions and checks the
// acceptance predicate against an independent oracle. The question-cancel
// policy uses the real Resolution.IsQuestionCancel rule in both.
func TestRapidValidRemoteResolution(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		reqErr := rapid.Bool().Draw(t, "reqErr")
		ctxErr := rapid.Bool().Draw(t, "ctxErr")
		dismiss := rapid.Bool().Draw(t, "dismiss")
		remembered := rapid.Bool().Draw(t, "remembered")
		late := rapid.Bool().Draw(t, "late")
		cancel := rapid.Bool().Draw(t, "cancel")
		answeredByAssistant := rapid.Bool().Draw(t, "assistant")
		fromSupervisor := rapid.Bool().Draw(t, "supervisor")
		ixQuestion := rapid.Bool().Draw(t, "question-kind")
		canCancel := rapid.Bool().Draw(t, "can-cancel")
		hasAllow := rapid.Bool().Draw(t, "has-allow")
		allow := rapid.Bool().Draw(t, "allow")
		action := rapid.SampledFrom([]string{"", "accept", "decline", "cancel", "unknown"}).Draw(t, "action")
		declineSupported := rapid.Bool().Draw(t, "decline-supported")

		res := proto.Resolution{
			Dismiss:    dismiss,
			Remembered: remembered,
			Late:       late,
			Cancel:     cancel,
			Action:     action,
			AnsweredBy: "",
		}
		if hasAllow {
			res.Allow = &allow
		}
		if answeredByAssistant {
			res.AnsweredBy = proto.AnsweredByAssistant
		}
		ix := proto.Interaction{}
		if ixQuestion {
			ix.Kind = proto.IxQuestion
		} else {
			ix.Kind = proto.IxPermission
		}
		ix.CanCancel = canCancel

		var reqErrV, ctxErrV error
		if reqErr {
			reqErrV = errors.New("call failed")
		}
		if ctxErr {
			ctxErrV = context.DeadlineExceeded
		}
		validCancel := ix.Kind != proto.IxQuestion || (ix.CanCancel && res.IsQuestionCancel())
		validSupervisor := true
		if fromSupervisor {
			validAction := false
			if ix.Kind == proto.IxPermission && res.AnsweredBy == proto.AnsweredByAssistant && res.Allow != nil && !cancel {
				switch action {
				case "", "accept":
					validAction = allow
				case "decline":
					validAction = !allow && declineSupported
				}
			}
			validSupervisor = validAction
		}
		// A refusal grants nothing, so the assistant's counts without a supervisor's mark.
		refused := !ixQuestion && answeredByAssistant && hasAllow && !allow && !cancel && (action == "" || action == "decline")
		want := reqErrV == nil && ctxErrV == nil && !dismiss && !remembered &&
			(res.AnsweredBy == "" || fromSupervisor || refused) && !late && (!cancel || validCancel) && (validSupervisor || refused)

		if got := ValidRemoteResolution(reqErrV, ctxErrV, res, fromSupervisor, ix, declineSupported); got != want {
			t.Fatalf("ValidRemoteResolution = %v want %v (res=%+v ix=%+v)", got, want, res, ix)
		}
	})
}

// TestRapidRefusalIsAlwaysDelivered: whichever decisions Codex lists, a refusal reaches it as a refusal, one that stops
// the turn only when it is offered, and neither ever turns into a permission.
func TestRapidRefusalIsAlwaysDelivered(t *testing.T) {
	remember := json.RawMessage(`{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["go","test"]}}`)
	rapid.Check(t, func(t *rapid.T) {
		method := rapid.SampledFrom([]string{"item/commandExecution/requestApproval", "item/fileChange/requestApproval"}).Draw(t, "method")
		listed := rapid.SliceOfNDistinct(rapid.SampledFrom([]string{`"accept"`, `"acceptForSession"`, `"decline"`, `"cancel"`, string(remember)}), 0, 5, rapid.ID).Draw(t, "listed")
		no, cancels, always := false, rapid.Bool().Draw(t, "cancels"), rapid.Bool().Draw(t, "always")
		r := remoteRequest{Command: json.RawMessage(`"go test ./..."`), ExecAmendment: json.RawMessage(`["go","test"]`)}
		if rapid.Bool().Draw(t, "says what it offers") {
			r.AvailableDecisions = []json.RawMessage{}
			for _, d := range listed {
				r.AvailableDecisions = append(r.AvailableDecisions, json.RawMessage(d))
			}
		}
		ports := NewRemoteAskPorts(func(s string) string { return s }, func(s string) string { return s }, i18n.Default)
		plan, ok := PlanRemoteAsk(NewRemoteAskInput(method, r, proto.Interaction{}, nil, "", ports))
		if !ok {
			t.Fatal("no card for an approval")
		}
		res := proto.Resolution{Allow: &no, Always: always, Message: rapid.SampledFrom([]string{"", "Not here."}).Draw(t, "words")}
		if cancels {
			res.Action = "cancel"
		}
		reply, delivered := plan.Respond()(res)
		got := string(marshalJSON(reply))
		if want := `{"decision":"decline"}`; !cancels && (!delivered || got != want) {
			t.Fatalf("a refusal went out as %s (delivered %v) with %q listed", got, delivered, listed)
		}
		if want := `{"decision":"cancel"}`; cancels && (got != want || delivered != r.OffersDecision("cancel")) {
			t.Fatalf("a stop went out as %s (delivered %v) with %q listed", got, delivered, listed)
		}
	})
}

// TestRapidUnansweredSaysWhy: an answer goes to Codex or there is a reason why not, never both, and a question that its
// owner left to the terminal, or that nobody answered, is not shown again.
func TestRapidUnansweredSaysWhy(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		yes := rapid.Bool().Draw(t, "allow")
		res := proto.Resolution{Allow: &yes, Dismiss: rapid.Bool().Draw(t, "dismiss"), Remembered: rapid.Bool().Draw(t, "remembered"), Late: rapid.Bool().Draw(t, "late"),
			AnsweredBy: rapid.SampledFrom([]string{"", proto.AnsweredByAssistant, proto.AnsweredByTerminal}).Draw(t, "by")}
		var reqErr, ctxErr error
		if rapid.Bool().Draw(t, "refused") {
			reqErr = errors.New("call failed")
		}
		if rapid.Bool().Draw(t, "over") {
			ctxErr = context.DeadlineExceeded
		}
		ix, supervisor := proto.Interaction{Kind: proto.IxPermission}, rapid.Bool().Draw(t, "supervisor")
		why, again := RemoteUnanswered(reqErr, ctxErr, res, supervisor, ix)
		if goes := ValidRemoteResolution(reqErr, ctxErr, res, supervisor, ix); goes != (why == "") || goes && again {
			t.Fatalf("goes to Codex %v, but why = %q, again = %v", goes, why, again)
		}
		if again && (ctxErr != nil || reqErr != nil || res.Dismiss || res.AnsweredBy == proto.AnsweredByTerminal) {
			t.Fatalf("shown again after %q", why)
		}
	})
}

// TestRapidKeptAnswers: a kept answer is given to the same question of the same thread only, as often as Codex asks and until
// it says that it has it, whatever order things come in.
func TestRapidKeptAnswers(t *testing.T) {
	type question struct{ thread, id, params string }
	rapid.Check(t, func(t *rapid.T) {
		var kept KeptAnswers
		model := map[[2]string]string{} // by thread and id: the question's words and the answer
		for range rapid.IntRange(1, 30).Draw(t, "steps") {
			q := question{rapid.SampledFrom([]string{"t1", "t2"}).Draw(t, "thread"), rapid.SampledFrom([]string{"0", "1"}).Draw(t, "id"),
				rapid.SampledFrom([]string{`{"itemId":"a"}`, `{"itemId":"b"}`}).Draw(t, "question")}
			r, at := RemoteRequest{Request: Request{ThreadID: q.thread}}, [2]string{q.thread, q.id}
			switch yes := rapid.Bool().Draw(t, "allow"); rapid.SampledFrom([]string{"keep", "ask", "settled"}).Draw(t, "step") {
			case "keep":
				kept.Keep(r, q.id, json.RawMessage(q.params), proto.Resolution{Allow: &yes})
				model[at] = fmt.Sprint(q.params, yes)
			case "settled":
				kept.Settled(q.thread, q.id)
				delete(model, at)
			case "ask":
				res, ok := kept.Answer(r, q.id, json.RawMessage(q.params))
				if ok != strings.HasPrefix(model[at], q.params) || ok && fmt.Sprint(q.params, *res.Allow) != model[at] {
					t.Fatalf("%+v: kept %v %+v, want %q", q, ok, res, model[at])
				}
			}
		}
	})
}

// TestRapidRefusedFollowUp truth-tables the follow-up render condition.
func TestRapidRefusedFollowUp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		method := rapid.SampledFrom([]string{
			"item/commandExecution/requestApproval",
			"execCommandApproval",
			"item/fileChange/requestApproval",
			"applyPatchApproval",
			"item/tool/requestUserInput",
			"mcpServer/elicitation/request",
		}).Draw(t, "method")
		kind := rapid.SampledFrom([]string{proto.IxPermission, proto.IxElicitation, proto.IxQuestion}).Draw(t, "kind")
		allow := rapid.Bool().Draw(t, "allow")
		hasMsg := rapid.Bool().Draw(t, "message")
		cancel := rapid.Bool().Draw(t, "cancel")
		actionCancel := rapid.Bool().Draw(t, "action-cancel")

		res := proto.Resolution{Allow: &allow, Cancel: cancel}
		if hasMsg {
			res.Message = "please use a different approach"
		}
		if actionCancel {
			res.Action = "cancel"
		}
		ix := proto.Interaction{Kind: kind}

		want := method != "execCommandApproval" && method != "applyPatchApproval" &&
			method != "item/tool/requestUserInput" &&
			kind == proto.IxPermission && res.Allow != nil && !*res.Allow &&
			hasMsg && !cancel && res.Action != "cancel"

		if got := RefusedFollowUp(method, ix, res); got != want {
			t.Fatalf("RefusedFollowUp(%s) = %v want %v", method, got, want)
		}
	})
}

func TestSupervisorAnswerableRequestExcludesExpandedPermissions(t *testing.T) {
	const method = "item/commandExecution/requestApproval"
	for _, tc := range []struct {
		name, params      string
		want, wantDecline bool
	}{
		// Protocol vectors from Codex rust-v0.179.0 and rust-v0.180.0:
		// default_available_decisions ends in Abort, serialized as cancel.
		{"default ordinary command", `{"kind":"command","environmentId":"local","availableDecisions":["accept","cancel"]}`, true, false},
		{"execpolicy command", `{"kind":"command","environmentId":"local","proposedExecpolicyAmendment":["go","test"],"availableDecisions":["accept",{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["go","test"]}},"cancel"]}`, true, false},
		{"explicit non-interrupting decline", `{"kind":"command","environmentId":"local","availableDecisions":["accept","decline","cancel"]}`, true, true},
		{"empty environment legacy", `{"kind":"command","availableDecisions":["accept","decline"]}`, true, true},
		{"human checkpoint", `{"kind":"humanCommand","environmentId":"local","availableDecisions":["accept","decline","cancel"]}`, false, true},
		{"terminal input", `{"kind":"writeStdin","environmentId":"local","availableDecisions":["accept","decline","cancel"]}`, false, true},
		{"extra permissions", `{"additionalPermissions":{"network":{"enabled":true}}}`, false, false},
		{"managed network", `{"networkApprovalContext":{"host":"example.com"}}`, false, false},
		{"network amendments", `{"proposedNetworkPolicyAmendments":[]}`, false, false},
		{"separate environment", `{"environmentId":"env-remote","availableDecisions":["accept","decline"]}`, false, false},
		{"missing accept", `{"availableDecisions":["decline"]}`, false, false},
		{"empty decision list", `{"availableDecisions":[]}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := approvalRequestFromJSON(t, tc.params)
			allow, decline := r.SupervisorDecisionPolicy(method)
			if allow != tc.want || decline != tc.wantDecline {
				t.Fatalf("SupervisorDecisionPolicy = (%v, %v), want (%v, %v)", allow, decline, tc.want, tc.wantDecline)
			}
		})
	}
	for _, params := range []string{`{}`, `{"environmentId":"local","availableDecisions":["accept","decline","cancel"]}`} {
		r := approvalRequestFromJSON(t, params)
		if allow, decline := r.SupervisorDecisionPolicy("item/fileChange/requestApproval"); !allow || !decline {
			t.Fatalf("file approval %s = (%v, %v), want (true, true)", params, allow, decline)
		}
	}
	restrictedFile := approvalRequestFromJSON(t, `{"availableDecisions":["accept","cancel"]}`)
	if allow, decline := restrictedFile.SupervisorDecisionPolicy("item/fileChange/requestApproval"); !allow || decline {
		t.Fatalf("explicit file decisions = (%v, %v), want (true, false)", allow, decline)
	}
	if allow, decline := (remoteRequest{}).SupervisorDecisionPolicy("execCommandApproval"); allow || !decline {
		t.Fatalf("legacy command approval = (%v, %v), want (false, true)", allow, decline)
	}
}

func TestSupervisorPermissionActionValidation(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name             string
		res              proto.Resolution
		declineSupported bool
		want             bool
	}{
		{"allow", proto.Resolution{Allow: &yes}, false, true},
		{"explicit accept", proto.Resolution{Allow: &yes, Action: "accept"}, false, true},
		{"decline offered", proto.Resolution{Allow: &no}, true, true},
		{"explicit decline offered", proto.Resolution{Allow: &no, Action: "decline"}, true, true},
		{"decline unavailable", proto.Resolution{Allow: &no}, false, false},
		{"explicit decline unavailable", proto.Resolution{Allow: &no, Action: "decline"}, false, false},
		{"cancel action", proto.Resolution{Allow: &no, Action: "cancel"}, true, false},
		{"cancel flag", proto.Resolution{Allow: &no, Cancel: true}, true, false},
		{"unknown action", proto.Resolution{Allow: &yes, Action: "approve"}, true, false},
		{"feedback payload", proto.Resolution{Allow: &no, Feedback: "extra"}, true, false},
		{"answer payload", proto.Resolution{Allow: &yes, Answers: map[string]string{"q": "a"}}, true, false},
		{"always", proto.Resolution{Allow: &yes, Always: true}, true, false},
		{"remembered", proto.Resolution{Allow: &yes, Remembered: true}, true, false},
		{"missing allow", proto.Resolution{Action: "accept"}, true, false},
		{"allow with decline action", proto.Resolution{Allow: &yes, Action: "decline"}, true, false},
		{"assistant provenance required", proto.Resolution{Allow: &yes}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "assistant provenance required" {
				tc.res.AnsweredBy = ""
				if tc.res.ValidSupervisorPermissionDecision(tc.declineSupported) {
					t.Fatal("missing assistant provenance was accepted by the provenance-independent decision predicate")
				}
				tc.res.AnsweredBy = proto.AnsweredByAssistant
			}
			tc.res.AnsweredBy = proto.AnsweredByAssistant
			if got := tc.res.ValidSupervisorPermissionDecision(tc.declineSupported); got != tc.want {
				t.Fatalf("ValidSupervisorPermissionDecision = %v, want %v (%+v)", got, tc.want, tc.res)
			}
			ix := proto.Interaction{Kind: proto.IxPermission}
			want := tc.want || strings.HasSuffix(tc.name, "decline unavailable") // Codex takes a refusal that it does not list
			if got := ValidRemoteResolution(nil, nil, tc.res, true, ix, tc.declineSupported); got != want {
				t.Fatalf("ValidRemoteResolution = %v, want %v", got, want)
			}
		})
	}
}

func TestRemoteAskArgsCarrySupervisorCapabilities(t *testing.T) {
	raw, err := json.Marshal(NewRemoteAskArgs(proto.Interaction{ID: "codex-synthetic"}, "origin", "parent", true, false))
	if err != nil {
		t.Fatal(err)
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]bool{"codex_supervisor_answers": true, "codex_supervisor_decline": false} {
		var got bool
		if json.Unmarshal(args[key], &got) != nil || got != want {
			t.Fatalf("%s = %s, want %v", key, args[key], want)
		}
	}
}

func TestAdvertisedDecisionRetentionForFileApprovals(t *testing.T) {
	for _, method := range []string{"item/commandExecution/requestApproval", "item/fileChange/requestApproval"} {
		r := approvalRequestFromJSON(t, `{"availableDecisions":["accept","cancel"]}`)
		r.NormalizeAdvertisedDecisions(method)
		if _, decline := r.SupervisorDecisionPolicy(method); decline {
			t.Fatalf("%s retained an unsupported decline capability", method)
		}
	}
	legacy := approvalRequestFromJSON(t, `{"availableDecisions":["accept","decline"]}`)
	legacy.NormalizeAdvertisedDecisions("applyPatchApproval")
	if legacy.AvailableDecisions != nil {
		t.Fatal("legacy approval retained an unsupported experimental decision list")
	}
}
