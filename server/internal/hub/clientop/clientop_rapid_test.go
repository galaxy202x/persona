package clientop_test

// Rapid independent-oracle property tests for server/internal/hub/clientop
// (Refs #40625).
//
// Every test keeps two disjoint hit maps: witnessHits is incremented only by
// the deterministic matrix outside rapid.Check (asserted unconditionally, even
// under -short), while genHits is incremented only inside rapid.Check from
// genuine rapid.Draw choices and production outcomes.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/hub/clientop/clientoptest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

func rapidLabel(label string, i int) string {
	return fmt.Sprintf("%s_%d", label, i)
}

func rapidString(rt *rapid.T, label string, max int) string {
	n := rapid.IntRange(0, max).Draw(rt, label+"_len")
	alphabet := []string{"a", "b", "1", "-", "x", "_", " "}
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString(alphabet[rapid.IntRange(0, len(alphabet)-1).Draw(rt, rapidLabel(label, i))])
	}
	return b.String()
}

func rapidRequireWitnessHits(t *testing.T, hits map[string]int, names []string) {
	t.Helper()
	var missing []string
	for _, name := range names {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("deterministic witness branches never executed: %v (all hits: %v)", missing, hits)
	}
}

func rapidRequireBranchHits(t *testing.T, hits map[string]int, names []string) {
	t.Helper()
	if testing.Short() {
		// rapid.Check reduces checks from 100 to 20 under -short, so a
		// Draw-driven branch map can miss a branch by chance. The deterministic
		// witness matrix asserted by rapidRequireWitnessHits still covers every
		// branch under -short; default full runs enforce strict Draw-driven
		// branch coverage.
		return
	}
	var missing []string
	for _, name := range names {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("rapid generator branches never executed: %v (all hits: %v)", missing, hits)
	}
}

// ---------------------------------------------------------------------------
// Prepare identity and digest.

func rapidCheckPrepare(t *testing.T, hits map[string]int, kind, id, raw string) {
	t.Helper()
	body, params := clientop.Prepare(kind, id, []byte(raw))
	digest, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("Prepare(%s,%q,%q) digest marshal: %v", kind, id, raw, err)
	}
	switch kind {
	case "message":
		hits["kind:message"]++
		trimmed := strings.TrimSpace(raw)
		if trimmed != "" && !json.Valid([]byte(raw)) {
			hits["kind:message_malformed"]++
			if string(body) != raw {
				t.Fatalf("Prepare message malformed body = %q, want raw passthrough %q", body, raw)
			}
			if bytes.Contains(body, []byte("client_msg_id")) || strings.Contains(string(digest), `"client_msg_id"`) {
				t.Fatalf("Prepare message malformed injected client_msg_id: body=%q digest=%s", body, digest)
			}
			if json.Valid(body) {
				t.Fatalf("Prepare message malformed body became valid JSON: %q", body)
			}
			break
		}
		obj := map[string]any{}
		if trimmed == "" {
			hits["kind:message_empty"]++
		} else if err := json.Unmarshal([]byte(raw), &obj); err != nil {
			t.Fatalf("message fixture is not JSON: %q", raw)
		}
		obj["client_msg_id"] = id
		var sent map[string]any
		if err := json.Unmarshal(body, &sent); err != nil || !reflect.DeepEqual(sent, obj) {
			t.Fatalf("Prepare message body = %s, oracle %v (err=%v)", body, obj, err)
		}
		var gotDigest map[string]any
		if err := json.Unmarshal(digest, &gotDigest); err != nil || !reflect.DeepEqual(gotDigest, obj) {
			t.Fatalf("Prepare message digest = %s, oracle %v (err=%v)", digest, obj, err)
		}
	case "clarify":
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			hits["kind:clarify_empty"]++
			if string(body) != "" || string(digest) != "{}" {
				t.Fatalf("Prepare clarify empty = body %q digest %s, want unchanged body and empty object", body, digest)
			}
			break
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(raw), &obj); err != nil {
			t.Fatalf("clarify fixture is not JSON: %q", raw)
		}
		existing, _ := obj["client_msg_id"].(string)
		wantID := existing
		if strings.TrimSpace(existing) == "" {
			wantID = "approval-question-" + id
			hits["kind:clarify_filled"]++
		} else {
			hits["kind:clarify_kept"]++
		}
		obj["client_msg_id"] = wantID
		var sent map[string]any
		if err := json.Unmarshal(body, &sent); err != nil || !reflect.DeepEqual(sent, obj) {
			t.Fatalf("Prepare clarify body = %s, oracle %v (err=%v)", body, obj, err)
		}
		var gotDigest map[string]any
		if err := json.Unmarshal(digest, &gotDigest); err != nil || !reflect.DeepEqual(gotDigest, obj) {
			t.Fatalf("Prepare clarify digest = %s, oracle %v (err=%v)", digest, obj, err)
		}
	case "resolve":
		if string(body) != raw {
			t.Fatalf("Prepare resolve forwarded body changed: %s, want %s", body, raw)
		}
		if !json.Valid([]byte(raw)) {
			hits["kind:resolve_malformed"]++
			if string(digest) != `"not a resolution"` {
				t.Fatalf("Prepare resolve malformed digest = %s, want fixed sentinel", digest)
			}
			break
		}
		hits["kind:resolve_valid"]++
		var obj map[string]any
		if err := json.Unmarshal([]byte(raw), &obj); err != nil {
			t.Fatalf("resolve fixture is not an object: %q", raw)
		}
		values, _ := obj["values"].(map[string]any)
		for _, value := range values {
			if secret, ok := value.(string); ok && secret != "" && strings.Contains(string(digest), secret) {
				t.Fatalf("Prepare resolve digest leaked answer value %q: %s", secret, digest)
			}
		}
		var gotValues struct {
			Values map[string]string `json:"values"`
		}
		if err := json.Unmarshal(digest, &gotValues); err != nil {
			t.Fatalf("Prepare resolve digest decode: %v (%s)", err, digest)
		}
		for key := range values {
			if gotValues.Values[key] != key {
				t.Fatalf("Prepare resolve digest values = %v, want each key mapped to itself", gotValues.Values)
			}
		}
		altValues := map[string]string{}
		for key := range values {
			altValues[key] = "other-" + key
		}
		altRaw, err := json.Marshal(map[string]any{"Allow": true, "Values": altValues})
		if err != nil {
			t.Fatalf("alt resolve marshal: %v", err)
		}
		_, altParams := clientop.Prepare("resolve", id, altRaw)
		altDigest, err := json.Marshal(altParams)
		if err != nil {
			t.Fatalf("alt resolve digest marshal: %v", err)
		}
		if string(altDigest) != string(digest) {
			t.Fatalf("Prepare resolve digest depends on field case or values: %s vs %s", digest, altDigest)
		}
	default:
		t.Fatalf("unknown Prepare kind %q", kind)
	}
	body2, params2 := clientop.Prepare(kind, id, []byte(raw))
	digest2, err := json.Marshal(params2)
	if err != nil || !bytes.Equal(body2, body) || string(digest2) != string(digest) {
		t.Fatalf("Prepare replay unstable: body %s -> %s digest %s -> %s (err=%v)", body, body2, digest, digest2, err)
	}
	hits["replay_stable"]++
}

func TestRapidPrepareIdentityAndDigest(t *testing.T) {
	required := []string{
		"kind:message", "kind:message_empty", "kind:message_malformed", "kind:clarify_filled",
		"kind:clarify_kept", "kind:clarify_empty", "kind:resolve_valid", "kind:resolve_malformed",
		"replay_stable",
	}
	witnessHits := map[string]int{}
	rapidCheckPrepare(t, witnessHits, "message", "op1", `{"text":"hi"}`)
	rapidCheckPrepare(t, witnessHits, "message", "op1", "")
	rapidCheckPrepare(t, witnessHits, "message", "op1", `not json sample-secret`)
	rapidCheckPrepare(t, witnessHits, "clarify", "op1", `{"text":"hi"}`)
	rapidCheckPrepare(t, witnessHits, "clarify", "op1", `{"client_msg_id":"kept"}`)
	rapidCheckPrepare(t, witnessHits, "clarify", "op1", "")
	rapidCheckPrepare(t, witnessHits, "resolve", "op1", `{"allow":true,"values":{"password":"sample-secret"}}`)
	rapidCheckPrepare(t, witnessHits, "resolve", "op1", `not json sample-secret`)
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(2, 4).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return rapidLabel(name, i) }
			caseID := rapid.IntRange(0, 8).Draw(rt, lb("case"))
			id := "op-" + rapidString(rt, lb("id"), 6)
			text := rapidString(rt, lb("text"), 8)
			key := "k-" + rapidString(rt, lb("key"), 4)
			secret := "secret-" + rapidString(rt, lb("secret"), 5)
			switch caseID {
			case 0:
				rapidCheckPrepare(t, genHits, "message", id, `{"text":"`+text+`"}`)
			case 1:
				rapidCheckPrepare(t, genHits, "message", id, "")
			case 2:
				rapidCheckPrepare(t, genHits, "clarify", id, `{"text":"`+text+`"}`)
			case 3:
				rapidCheckPrepare(t, genHits, "clarify", id, `{"client_msg_id":"kept","text":"`+text+`"}`)
			case 4:
				rapidCheckPrepare(t, genHits, "clarify", id, "")
			case 5:
				rapidCheckPrepare(t, genHits, "resolve", id, `{"allow":true,"values":{"`+key+`":"`+secret+`"}}`)
			case 6:
				rapidCheckPrepare(t, genHits, "resolve", id, `not json `+secret)
			case 7:
				rapidCheckPrepare(t, genHits, "message", id, `{"client_msg_id":"old","text":"`+text+`"}`)
			default:
				rapidCheckPrepare(t, genHits, "message", id, `not json `+secret)
			}
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

// ---------------------------------------------------------------------------
// Receipt state, MessageTypedNothing and ConvergeSendResult.

func rapidOracleState(kind string, status int, body []byte) string {
	var reply struct {
		Delivered string `json:"delivered"`
		Retryable bool   `json:"retryable"`
	}
	_ = json.Unmarshal(body, &reply)
	if reply.Delivered == "unknown" || (reply.Delivered == "yes" && status >= 400) {
		return "unknown"
	}
	if status >= 200 && status < 300 {
		return "done"
	}
	group := kind == "conversation_groups" || kind == "conversation_group" || kind == "conversation_group_rename"
	if status == http.StatusBadRequest || status == http.StatusConflict ||
		(group && (status == http.StatusNotFound || status == http.StatusGone)) {
		return "failed"
	}
	if kind == "assistant_start" && reply.Delivered == "none" && !reply.Retryable {
		return "failed" // #42570: a start that started nothing failed, whatever its status
	}
	return "unknown"
}

func rapidOracleTypedNothing(status int, body []byte) bool {
	if status >= 200 && status < 300 {
		return false
	}
	var reply struct {
		Delivered string `json:"delivered"`
	}
	_ = json.Unmarshal(body, &reply)
	return reply.Delivered != "unknown" && reply.Delivered != "yes"
}

func rapidOracleConvergeSendResult(status int, body []byte) (string, bool) {
	var out struct {
		Delivered string `json:"delivered"`
	}
	_ = json.Unmarshal(body, &out)
	switch {
	case status == http.StatusOK:
		return "delivered", false
	case status == http.StatusAccepted && out.Delivered == "later":
		return "kept", false
	case out.Delivered == "unknown":
		return "unknown", false
	case out.Delivered == "yes":
		return "unknown", false
	case out.Delivered == "none":
		return "failed", true
	case out.Delivered == "" && status >= http.StatusBadRequest && status < http.StatusInternalServerError && status != http.StatusRequestTimeout:
		return "failed", true
	default:
		return "unknown", false
	}
}

func rapidCheckReceiptClassification(t *testing.T, hits map[string]int, kind string, status int, body string) {
	t.Helper()
	raw := []byte(body)
	gotState := clientop.State(kind, status, raw)
	wantState := rapidOracleState(kind, status, raw)
	if gotState != wantState {
		t.Fatalf("State(%q,%d,%s) = %q, oracle %q", kind, status, body, gotState, wantState)
	}
	hits["state:"+gotState]++
	if kind == "assistant_start" && status != http.StatusBadRequest && status != http.StatusConflict {
		hits["state:"+gotState+"_start"]++
	}
	if kind == "conversation_groups" || kind == "conversation_group" || kind == "conversation_group_rename" {
		if status == http.StatusNotFound || status == http.StatusGone {
			hits["state:failed_group"]++
		}
	}
	gotTyped := clientop.MessageTypedNothing(status, raw)
	wantTyped := rapidOracleTypedNothing(status, raw)
	if gotTyped != wantTyped {
		t.Fatalf("MessageTypedNothing(%d,%s) = %v, oracle %v", status, body, gotTyped, wantTyped)
	}
	if gotTyped {
		hits["typed_nothing:true"]++
	} else {
		hits["typed_nothing:false"]++
	}
	gotResult, outBody, forget := clientop.ConvergeSendResult(status, raw)
	wantResult, wantForget := rapidOracleConvergeSendResult(status, raw)
	if string(gotResult) != wantResult || forget != wantForget {
		t.Fatalf("ConvergeSendResult(%d,%s) = (%q, forget=%v), oracle (%q, %v)", status, body, gotResult, forget, wantResult, wantForget)
	}
	hits["result:"+wantResult]++
	if forget {
		hits["forget:true"]++
	} else {
		hits["forget:false"]++
	}
	var in struct {
		Delivered string `json:"delivered"`
	}
	_ = json.Unmarshal(raw, &in)
	if wantResult == "unknown" {
		var delivered struct {
			Delivered string `json:"delivered"`
		}
		if err := json.Unmarshal(outBody, &delivered); err != nil {
			t.Fatalf("ConvergeSendResult unknown body = %s, want JSON object (err=%v)", outBody, err)
		}
		switch in.Delivered {
		case "unknown", "yes":
			if delivered.Delivered != in.Delivered {
				t.Fatalf("ConvergeSendResult unknown body = %s, want delivered %q preserved", outBody, in.Delivered)
			}
			if clientop.MessageTypedNothing(status, outBody) {
				t.Fatalf("ConvergeSendResult unknown body %s is classified typed-nothing", outBody)
			}
		case "":
			if delivered.Delivered != "unknown" {
				t.Fatalf("ConvergeSendResult default unknown body = %s, want delivered unknown", outBody)
			}
			if clientop.MessageTypedNothing(status, outBody) {
				t.Fatalf("ConvergeSendResult unknown body %s is classified typed-nothing", outBody)
			}
		default:
			if delivered.Delivered != in.Delivered {
				t.Fatalf("ConvergeSendResult unknown body = %s, want existing delivered %q preserved", outBody, in.Delivered)
			}
		}
	}
	switch in.Delivered {
	case "unknown":
		hits["delivered:unknown"]++
	case "yes":
		hits["delivered:yes"]++
	case "none":
		hits["delivered:none"]++
	case "later":
		hits["delivered:later"]++
	case "":
		hits["delivered:empty"]++
	}
	if wantResult == "unknown" && in.Delivered != "unknown" && in.Delivered != "yes" {
		hits["unknown_default"]++
	}
}

func TestRapidReceiptStateAndSendResultClassification(t *testing.T) {
	required := []string{
		"state:done", "state:failed", "state:unknown", "state:failed_group", "state:failed_start", "state:unknown_start",
		"delivered:unknown", "delivered:yes", "delivered:none", "delivered:later", "delivered:empty",
		"result:delivered", "result:kept", "result:unknown", "result:failed",
		"forget:true", "forget:false", "typed_nothing:true", "typed_nothing:false", "unknown_default",
	}
	type fixture struct {
		kind   string
		status int
		body   string
	}
	fixtures := []fixture{
		{"message", 200, `{}`},
		{"message", 202, `{"delivered":"later"}`},
		{"message", 400, `{"delivered":"none"}`},
		{"message", 409, `{"delivered":"unknown"}`},
		{"message", 409, `{"delivered":"yes"}`},
		{"message", 502, `{"error":"x"}`},
		{"message", 504, `not json`},
		{"message", 408, `{"error":"timeout"}`},
		{"message", 400, `{"error":"invalid"}`},
		{"message", 200, `{"delivered":"unknown"}`},
		{"conversation_groups", 404, `{}`},
		{"conversation_group", 410, `{}`},
		{"message", 503, `{"delivered":"later"}`},
		{"message", 409, `{"delivered":"none"}`},
		{"assistant_start", 503, `{"delivered":"none","retryable":false}`},
		{"assistant_start", 502, `{"code":"launcher_missing","delivered":"none"}`},
		{"assistant_start", 503, `{"delivered":"none","retryable":true}`},
		{"assistant_start", 503, `{"error":"x"}`},
		{"message", 503, `{"delivered":"none","retryable":false}`},
	}
	witnessHits := map[string]int{}
	for _, fx := range fixtures {
		rapidCheckReceiptClassification(t, witnessHits, fx.kind, fx.status, fx.body)
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(2, 4).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return rapidLabel(name, i) }
			caseID := rapid.IntRange(0, len(fixtures)-1).Draw(rt, lb("case"))
			fx := fixtures[caseID]
			if caseID == 5 || caseID == 6 || caseID == 7 || caseID == 8 || caseID == 17 {
				fx.body = strings.Replace(fx.body, "x", rapidString(rt, lb("note"), 6), 1)
			}
			rapidCheckReceiptClassification(t, genHits, fx.kind, fx.status, fx.body)
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

// ---------------------------------------------------------------------------
// Deadline, held-start and send-outcome classification.

func rapidOracleDeadlineNone(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != devicewire.CodeDeadline {
		return false
	}
	var meta struct {
		Delivered string `json:"delivered"`
	}
	if len(re.Data) > 0 {
		_ = json.Unmarshal(re.Data, &meta)
	}
	return meta.Delivered == "none"
}

func rapidOracleSendOutcome(err error) string {
	if err == nil {
		return "delivered"
	}
	if errors.Is(err, rpc.ErrDropped) {
		return "unknown"
	}
	var re *rpc.Error
	notSent := errors.Is(err, apierr.ErrOffline) || errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten)
	if errors.As(err, &re) {
		var d struct {
			Delivered string `json:"delivered"`
		}
		_ = json.Unmarshal(re.Data, &d)
		if d.Delivered == "unknown" ||
			(re.Code == devicewire.CodeDeadline || re.Code == rpc.CodeLimitExceeded) && !notSent && d.Delivered != "none" {
			return "unknown"
		}
		return ""
	}
	if notSent {
		return ""
	}
	return "unknown"
}

func rapidOracleHeld(err error, offline, managerOffline bool) string {
	if err == nil {
		return "unclear"
	}
	if offline {
		return "not_sent"
	}
	if managerOffline || errors.Is(err, rpc.ErrDropped) {
		return "unclear"
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		return "unclear"
	}
	var meta struct {
		Delivered string `json:"delivered"`
		Retryable bool   `json:"retryable"`
	}
	if len(re.Data) > 0 {
		_ = json.Unmarshal(re.Data, &meta)
	}
	if re.Code == devicewire.CodeDeadline {
		if meta.Delivered == "none" {
			if meta.Retryable {
				return "not_sent"
			}
			return "refused"
		}
		return "unclear"
	}
	if re.Code == devicewire.CodeNodeClosed || meta.Delivered == "unknown" {
		return "unclear"
	}
	return "refused"
}

func rapidCheckErrorClassification(t *testing.T, hits map[string]int, err error, offline, managerOffline bool, evidence string) {
	t.Helper()
	gotOutcome := clientop.SendOutcome(err)
	wantOutcome := rapidOracleSendOutcome(err)
	if gotOutcome != wantOutcome {
		t.Fatalf("SendOutcome(%v) = %q, oracle %q", err, gotOutcome, wantOutcome)
	}
	switch gotOutcome {
	case "delivered":
		hits["outcome:delivered"]++
	case "unknown":
		hits["outcome:unknown"]++
	case "":
		hits["outcome:empty"]++
	}
	gotDeadline := clientop.DeadlineDeliveredNone(err)
	wantDeadline := rapidOracleDeadlineNone(err)
	if gotDeadline != wantDeadline {
		t.Fatalf("DeadlineDeliveredNone(%v) = %v, oracle %v", err, gotDeadline, wantDeadline)
	}
	if gotDeadline {
		hits["deadline_none:true"]++
	} else {
		hits["deadline_none:false"]++
	}
	reason := func([]byte) string { return "reason" }
	gotHeld := clientop.ClassifyHeldStartNodeErr(err, nil, offline, managerOffline, reason)
	wantHeld := rapidOracleHeld(err, offline, managerOffline)
	if string(gotHeld.Outcome) != wantHeld {
		t.Fatalf("ClassifyHeldStartNodeErr(%v, offline=%v, managerOffline=%v) = %q, oracle %q",
			err, offline, managerOffline, gotHeld.Outcome, wantHeld)
	}
	switch wantHeld {
	case "not_sent":
		hits["held:not_sent"]++
	case "refused":
		hits["held:refused"]++
	default:
		hits["held:unclear"]++
	}
	hits["evidence:"+evidence]++
}

func rapidErrorCase(caseID int, note string) (err error, offline, managerOffline bool, evidence string) {
	switch caseID {
	case 0:
		return nil, false, false, "nil"
	case 1:
		return errors.New("offline " + note), true, false, "offline"
	case 2:
		return errors.New("mgr away " + note), false, true, "manager_offline"
	case 3:
		return rpc.ErrDropped, false, false, "dropped"
	case 4:
		return &rpc.Error{Code: devicewire.CodeDeadline, Message: note, Data: json.RawMessage(`{"delivered":"none","retryable":true}`)}, false, false, "deadline_retryable"
	case 5:
		return &rpc.Error{Code: devicewire.CodeDeadline, Message: note, Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}, false, false, "deadline_terminal"
	case 6:
		return &rpc.Error{Code: devicewire.CodeDeadline, Message: note}, false, false, "bare_deadline"
	case 7:
		return &rpc.Error{Code: devicewire.CodeDeadline, Message: note, Data: json.RawMessage(`{"delivered":"unknown"}`)}, false, false, "deadline_unknown"
	case 8:
		return &rpc.Error{Code: devicewire.CodeNodeClosed, Message: note}, false, false, "node_closed"
	case 9:
		return &rpc.Error{Code: "launcher_missing", Message: note, Data: json.RawMessage(`{"delivered":"none"}`)}, false, false, "ordinary_refusal"
	case 10:
		return rpc.NotSent(context.DeadlineExceeded), false, false, "not_sent_unclear"
	case 11:
		return &rpc.Error{Code: rpc.CodeLimitExceeded, Message: note, Data: json.RawMessage(`{"delivered":"none"}`)}, false, false, "limit_none"
	default:
		return errors.New("unknown " + note), false, false, "ordinary_refusal"
	}
}

func TestRapidDeadlineAndSendOutcomeClassification(t *testing.T) {
	required := []string{
		"outcome:delivered", "outcome:unknown", "outcome:empty",
		"held:not_sent", "held:refused", "held:unclear",
		"deadline_none:true", "deadline_none:false",
		"evidence:nil", "evidence:offline", "evidence:manager_offline", "evidence:dropped",
		"evidence:deadline_retryable", "evidence:deadline_terminal", "evidence:bare_deadline",
		"evidence:deadline_unknown", "evidence:node_closed", "evidence:ordinary_refusal",
		"evidence:not_sent_unclear", "evidence:limit_none",
	}
	witnessHits := map[string]int{}
	for caseID := 0; caseID <= 11; caseID++ {
		err, offline, managerOffline, evidence := rapidErrorCase(caseID, "witness")
		rapidCheckErrorClassification(t, witnessHits, err, offline, managerOffline, evidence)
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(2, 4).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return rapidLabel(name, i) }
			caseID := rapid.IntRange(0, 11).Draw(rt, lb("case"))
			note := rapidString(rt, lb("note"), 8)
			err, offline, managerOffline, evidence := rapidErrorCase(caseID, note)
			rapidCheckErrorClassification(t, genHits, err, offline, managerOffline, evidence)
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

// ---------------------------------------------------------------------------
// Converge, terminal projection, staleness and recovery grace.

type rapidConvergeStore struct {
	op           db.ClientOp
	present      bool
	finishCalls  int
	failFinish   error
	readErr      error
	beforeFinish func()
}

func (s *rapidConvergeStore) ClientOp(_ context.Context, id string) (*db.ClientOp, error) {
	if s.readErr != nil {
		return nil, s.readErr
	}
	if !s.present || id != s.op.ID {
		return nil, nil
	}
	copied := s.op
	return &copied, nil
}

func (s *rapidConvergeStore) FinishClientOp(_ context.Context, id, state string, result json.RawMessage) error {
	s.finishCalls++
	if s.beforeFinish != nil {
		s.beforeFinish()
	}
	if s.failFinish != nil {
		return s.failFinish
	}
	if !s.present || id != s.op.ID {
		return nil
	}
	unfinished := s.op.State == "pending" || (s.op.State == "unknown" && s.op.RecoveredAt != nil && len(s.op.Result) == 0)
	if !unfinished {
		return nil
	}
	s.op.State = state
	s.op.Result = append(json.RawMessage(nil), result...)
	s.op.RecoveredAt = nil
	return nil
}

type rapidFinishOnlyStore struct {
	op          db.ClientOp
	finishCalls int
}

func (s *rapidFinishOnlyStore) FinishClientOp(_ context.Context, id, state string, result json.RawMessage) error {
	s.finishCalls++
	if id != s.op.ID {
		return nil
	}
	unfinished := s.op.State == "pending" || (s.op.State == "unknown" && s.op.RecoveredAt != nil && len(s.op.Result) == 0)
	if !unfinished {
		return nil
	}
	s.op.State = state
	s.op.Result = append(json.RawMessage(nil), result...)
	s.op.RecoveredAt = nil
	return nil
}

func rapidOracleActivityAt(op *db.ClientOp) time.Time {
	if op == nil {
		return time.Time{}
	}
	if !op.UpdatedAt.IsZero() {
		return op.UpdatedAt
	}
	return op.CreatedAt
}

func rapidOracleHasPendingSettle(result []byte) bool {
	if len(result) == 0 {
		return false
	}
	var parsed struct {
		Settle json.RawMessage `json:"settle"`
	}
	if json.Unmarshal(result, &parsed) != nil {
		return false
	}
	trimmed := bytes.TrimSpace(parsed.Settle)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func rapidOracleStalePending(op *db.ClientOp, now time.Time) bool {
	if op == nil || op.State != "pending" {
		return false
	}
	ref := rapidOracleActivityAt(op)
	return !ref.IsZero() && now.Sub(ref) >= clientop.PendingStaleAfter
}

func rapidOracleStaleRecovered(op *db.ClientOp, now time.Time) bool {
	if op == nil || op.State != "unknown" || len(op.Result) != 0 || op.RecoveredAt == nil {
		return false
	}
	if now.Sub(*op.RecoveredAt) < clientop.LateFinish {
		return false
	}
	ref := rapidOracleActivityAt(op)
	return !ref.IsZero() && now.Sub(ref) >= clientop.PendingStaleAfter
}

func rapidOracleMayStillFinish(op *db.ClientOp, now time.Time) bool {
	return op != nil && op.State == "unknown" && len(op.Result) == 0 && op.RecoveredAt != nil &&
		now.Sub(*op.RecoveredAt) < clientop.LateFinish
}

func rapidOracleIsTerminal(op *db.ClientOp, now time.Time) bool {
	if op == nil {
		return false
	}
	switch op.State {
	case "done", "failed":
		return true
	case "pending":
		return rapidOracleStalePending(op, now)
	case "unknown":
		if rapidOracleMayStillFinish(op, now) {
			return false
		}
		if rapidOracleHasPendingSettle(op.Result) {
			ref := rapidOracleActivityAt(op)
			return !ref.IsZero() && now.Sub(ref) >= clientop.PendingStaleAfter
		}
		return true
	default:
		return false
	}
}

func rapidOracleTimeoutResult(result []byte) (status int, code, delivered string, ok bool) {
	var res struct {
		Status int    `json:"status"`
		Body   []byte `json:"body"`
	}
	if json.Unmarshal(result, &res) != nil || res.Status != http.StatusGatewayTimeout {
		return 0, "", "", false
	}
	var body struct {
		Code      string `json:"code"`
		Delivered string `json:"delivered"`
	}
	if json.Unmarshal(res.Body, &body) != nil || body.Code != "op_timed_out" || body.Delivered != "unknown" {
		return res.Status, body.Code, body.Delivered, false
	}
	return res.Status, body.Code, body.Delivered, true
}

func rapidConvergeFixture(caseID int, now time.Time) (db.ClientOp, string) {
	fresh := now.Add(-time.Minute)
	stale := now.Add(-clientop.PendingStaleAfter - time.Second)
	boundary := now.Add(-clientop.PendingStaleAfter)
	oldRecovered := now.Add(-clientop.LateFinish - time.Second)
	boundaryRecovered := now.Add(-clientop.LateFinish)
	recentRecovered := now.Add(-time.Second)
	settleResult := json.RawMessage(`{"status":200,"body":"e30=","settle":{"manager":"m","ref":"r"}}`)
	doneResult := json.RawMessage(`{"status":200,"body":"eyJvayI6dHJ1ZX0="}`)
	unknownResult := json.RawMessage(`{"status":502,"body":"eyJkZWxpdmVyZWQiOiJ1bmtub3duIn0="}`)
	base := db.ClientOp{ID: "op1", Kind: "message", Target: devicewire.ClientOpTarget("/api/v1/sessions/m1/s1/messages", "")}
	with := func(state string, createdAt, updatedAt time.Time, result json.RawMessage, recovered *time.Time) db.ClientOp {
		op := base
		op.State = state
		op.CreatedAt = createdAt
		op.UpdatedAt = updatedAt
		op.Result = result
		op.RecoveredAt = recovered
		return op
	}
	switch caseID {
	case 0:
		return with("pending", now.Add(-time.Hour), fresh, nil, nil), "ok"
	case 1:
		return with("pending", boundary, time.Time{}, nil, nil), "ok"
	case 2:
		return with("pending", now.Add(-2*time.Hour), stale, nil, nil), "ok"
	case 3:
		return with("done", stale, stale, doneResult, nil), "ok"
	case 4:
		return with("failed", stale, stale, doneResult, nil), "ok"
	case 5:
		return with("unknown", fresh, fresh, unknownResult, nil), "ok"
	case 6:
		return with("unknown", recentRecovered, recentRecovered, nil, &recentRecovered), "ok"
	case 7:
		return with("unknown", stale, stale, nil, &oldRecovered), "ok"
	case 8:
		return with("unknown", fresh, fresh, nil, &oldRecovered), "ok"
	case 9:
		return with("unknown", fresh, fresh, settleResult, nil), "ok"
	case 10:
		return with("unknown", stale, stale, settleResult, nil), "ok"
	case 11:
		return with("pending", stale, stale, nil, nil), "error"
	case 12:
		return with("pending", stale, stale, nil, nil), "concurrent"
	case 13:
		return with("pending", stale, stale, nil, nil), "nil"
	case 14:
		return with("pending", stale, stale, nil, nil), "no_reader"
	case 15:
		return with("pending", stale, stale, nil, nil), "reader_error"
	case 16:
		return with("pending", time.Time{}, time.Time{}, nil, nil), "ok"
	case 17:
		return with("unknown", stale, stale, nil, &boundaryRecovered), "ok"
	default:
		return with("pending", stale, stale, nil, nil), "ok"
	}
}

func rapidCheckConvergeCase(t *testing.T, hits map[string]int, caseID int) {
	t.Helper()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	op, mode := rapidConvergeFixture(caseID, now)
	opCopy := op
	gotOp := &opCopy

	activity := clientop.ActivityAt(gotOp)
	wantActivity := rapidOracleActivityAt(gotOp)
	if !activity.Equal(wantActivity) {
		t.Fatalf("ActivityAt = %v, oracle %v", activity, wantActivity)
	}
	stalePending := clientop.IsStalePending(gotOp, now)
	if stalePending != rapidOracleStalePending(gotOp, now) {
		t.Fatalf("IsStalePending = %v, oracle %v", stalePending, rapidOracleStalePending(gotOp, now))
	}
	staleRecovered := clientop.IsStaleRecovered(gotOp, now)
	if staleRecovered != rapidOracleStaleRecovered(gotOp, now) {
		t.Fatalf("IsStaleRecovered = %v, oracle %v", staleRecovered, rapidOracleStaleRecovered(gotOp, now))
	}
	if got := clientop.MayStillFinish(gotOp, now); got != rapidOracleMayStillFinish(gotOp, now) {
		t.Fatalf("MayStillFinish = %v, oracle %v", got, rapidOracleMayStillFinish(gotOp, now))
	}
	terminal := clientop.IsTerminal(gotOp, now)
	wantTerminal := rapidOracleIsTerminal(gotOp, now)
	if terminal != wantTerminal {
		t.Fatalf("IsTerminal = %v, oracle %v (op=%+v)", terminal, wantTerminal, *gotOp)
	}
	if terminal {
		hits["terminal_true"]++
	} else {
		hits["terminal_false"]++
	}
	switch gotOp.State {
	case "pending":
		if stalePending {
			hits["stale_pending"]++
		} else if rapidOracleActivityAt(gotOp).IsZero() {
			hits["zero_timestamps"]++
		} else {
			hits["active_pending"]++
		}
	case "done":
		hits["done"]++
	case "failed":
		hits["failed"]++
	case "unknown":
		if rapidOracleHasPendingSettle(gotOp.Result) {
			if terminal {
				hits["settle_stale"]++
			} else {
				hits["settle_fresh"]++
			}
		} else if len(gotOp.Result) > 0 {
			hits["unknown_recorded"]++
		} else if gotOp.RecoveredAt != nil {
			if rapidOracleMayStillFinish(gotOp, now) {
				hits["recovered_grace"]++
			} else {
				hits["recovered_expired"]++
			}
		}
	}
	eligible := stalePending || staleRecovered
	finishCalls := 0
	var store any
	storeOp := op
	switch mode {
	case "ok":
		s := &rapidConvergeStore{op: storeOp, present: true}
		store = s
		got := clientop.Converge(context.Background(), store, gotOp, now)
		finishCalls = s.finishCalls
		if !eligible {
			if got.State != op.State || !bytes.Equal(got.Result, op.Result) || !got.UpdatedAt.Equal(op.UpdatedAt) ||
				(got.RecoveredAt == nil) != (op.RecoveredAt == nil) || finishCalls != 0 {
				t.Fatalf("Converge active changed op: %+v (finishCalls=%d)", *got, finishCalls)
			}
			hits["converge_untouched"]++
			return
		}
		if got.State != "unknown" || got.RecoveredAt != nil || finishCalls != 1 {
			t.Fatalf("Converge store result = %+v finishCalls=%d", *got, finishCalls)
		}
		if _, _, _, ok := rapidOracleTimeoutResult(got.Result); !ok {
			t.Fatalf("Converge store timeout result = %s", got.Result)
		}
		if clientop.MessageTypedNothing(http.StatusGatewayTimeout, []byte(`{"code":"op_timed_out","delivered":"unknown"}`)) {
			t.Fatal("timeout oracle body is typed-nothing")
		}
		if s.op.State != "unknown" || len(s.op.Result) == 0 || s.op.RecoveredAt != nil {
			t.Fatalf("Converge store persisted op = %+v", s.op)
		}
		hits["converge_store"]++
	case "error":
		s := &rapidConvergeStore{op: storeOp, present: true, failFinish: errors.New("db unavailable")}
		store = s
		got := clientop.Converge(context.Background(), store, gotOp, now)
		finishCalls = s.finishCalls
		if !eligible || got.State != "unknown" || got.RecoveredAt != nil || finishCalls != 1 {
			t.Fatalf("Converge error result = %+v finishCalls=%d", *got, finishCalls)
		}
		if _, _, _, ok := rapidOracleTimeoutResult(got.Result); !ok {
			t.Fatalf("Converge error timeout result = %s", got.Result)
		}
		if s.op.State != op.State {
			t.Fatalf("Converge error mutated store op: %+v", s.op)
		}
		hits["converge_fallback_error"]++
	case "concurrent":
		doneResult := json.RawMessage(`{"status":200,"body":"eyJvayI6dHJ1ZX0="}`)
		s := &rapidConvergeStore{op: storeOp, present: true}
		s.beforeFinish = func() {
			s.op.State = "done"
			s.op.Result = doneResult
			s.op.RecoveredAt = nil
		}
		store = s
		got := clientop.Converge(context.Background(), store, gotOp, now)
		finishCalls = s.finishCalls
		if !eligible || got.State != "done" || !bytes.Equal(got.Result, doneResult) || finishCalls != 1 {
			t.Fatalf("Converge concurrent result = %+v finishCalls=%d", *got, finishCalls)
		}
		hits["converge_concurrent_done"]++
	case "nil":
		got := clientop.Converge(context.Background(), nil, gotOp, now)
		if !eligible || got.State != "unknown" || got.RecoveredAt != nil {
			t.Fatalf("Converge nil store result = %+v", *got)
		}
		if _, _, _, ok := rapidOracleTimeoutResult(got.Result); !ok {
			t.Fatalf("Converge nil timeout result = %s", got.Result)
		}
		hits["converge_no_store"]++
	case "no_reader":
		s := &rapidFinishOnlyStore{op: storeOp}
		store = s
		got := clientop.Converge(context.Background(), store, gotOp, now)
		finishCalls = s.finishCalls
		if !eligible || got.State != "unknown" || got.RecoveredAt != nil || finishCalls != 1 {
			t.Fatalf("Converge no-reader result = %+v finishCalls=%d", *got, finishCalls)
		}
		if _, _, _, ok := rapidOracleTimeoutResult(got.Result); !ok {
			t.Fatalf("Converge no-reader timeout result = %s", got.Result)
		}
		if s.op.State != "unknown" || len(s.op.Result) == 0 {
			t.Fatalf("Converge no-reader persisted op = %+v", s.op)
		}
		hits["converge_no_reader"]++
	case "reader_error":
		s := &rapidConvergeStore{op: storeOp, present: true, readErr: errors.New("read failed")}
		store = s
		got := clientop.Converge(context.Background(), store, gotOp, now)
		finishCalls = s.finishCalls
		if !eligible || got.State != "unknown" || got.RecoveredAt != nil || finishCalls != 1 {
			t.Fatalf("Converge reader-error result = %+v finishCalls=%d", *got, finishCalls)
		}
		if _, _, _, ok := rapidOracleTimeoutResult(got.Result); !ok {
			t.Fatalf("Converge reader-error timeout result = %s", got.Result)
		}
		if s.op.State != "unknown" || len(s.op.Result) == 0 {
			t.Fatalf("Converge reader-error persisted op = %+v", s.op)
		}
		hits["converge_reader_error"]++
	}
}

func TestRapidConvergeTerminalAndRecovery(t *testing.T) {
	required := []string{
		"active_pending", "stale_pending", "zero_timestamps", "done", "failed", "unknown_recorded",
		"recovered_grace", "recovered_expired", "settle_fresh", "settle_stale",
		"terminal_true", "terminal_false", "converge_untouched", "converge_store",
		"converge_fallback_error", "converge_concurrent_done", "converge_no_store",
		"converge_no_reader", "converge_reader_error",
	}
	witnessHits := map[string]int{}
	for caseID := 0; caseID <= 17; caseID++ {
		rapidCheckConvergeCase(t, witnessHits, caseID)
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(3, 5).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			caseID := rapid.IntRange(0, 17).Draw(rt, rapidLabel("case", i))
			rapidCheckConvergeCase(t, genHits, caseID)
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

// ---------------------------------------------------------------------------
// SendReceipt target binding and claim-only stores.

type rapidSentRow struct {
	machine, session, state string
}

type rapidClaimOnlyStore struct {
	rows map[string]rapidSentRow
}

type rapidReaderRow struct {
	row rapidSentRow
}

func (r rapidReaderRow) Scan(dest ...any) error {
	if r.row.state == "" {
		return pgx.ErrNoRows
	}
	*dest[0].(*string) = r.row.machine
	*dest[1].(*string) = r.row.session
	*dest[2].(*string) = r.row.state
	return nil
}

type rapidReaderStore struct {
	rows map[string]rapidSentRow
}

func (s *rapidReaderStore) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	id := args[0].(string)
	return rapidReaderRow{row: s.rows[id]}
}

func (s *rapidReaderStore) ClaimSend(_ context.Context, id, machine, session string) (string, error) {
	if s.rows == nil {
		s.rows = map[string]rapidSentRow{}
	}
	if row, ok := s.rows[id]; ok {
		return row.state, nil
	}
	s.rows[id] = rapidSentRow{machine: machine, session: session, state: db.SendStateSending}
	return "", nil
}

func (s *rapidReaderStore) SettleSend(_ context.Context, id, state string) error {
	if state == "" {
		delete(s.rows, id)
		return nil
	}
	if row, ok := s.rows[id]; ok {
		row.state = state
		s.rows[id] = row
	}
	return nil
}

func (s *rapidClaimOnlyStore) ClaimSend(_ context.Context, id, machine, session string) (string, error) {
	if s.rows == nil {
		s.rows = map[string]rapidSentRow{}
	}
	if row, ok := s.rows[id]; ok {
		return row.state, nil
	}
	s.rows[id] = rapidSentRow{machine: machine, session: session, state: db.SendStateSending}
	return "", nil
}

func (s *rapidClaimOnlyStore) SettleSend(_ context.Context, id, state string) error {
	if state == "" {
		delete(s.rows, id)
		return nil
	}
	if row, ok := s.rows[id]; ok {
		row.state = state
		s.rows[id] = row
	}
	return nil
}

func rapidCheckSendReceiptStep(t *testing.T, hits map[string]int, useReader bool, store clientop.SendClaimer, rows map[string]rapidSentRow,
	op int, machine, session, settleState string) {
	t.Helper()
	const id = "msg1"
	oracle := func() (state string, errTarget bool) {
		row, exists := rows[id]
		switch op {
		case 0, 4: // read, read with possibly other target
			if !useReader {
				return "", false
			}
			if !exists {
				return "", false
			}
			if row.machine != machine || row.session != session {
				return "", true
			}
			return row.state, false
		case 1, 3: // claim, claim with possibly other target
			if !useReader {
				if exists {
					return row.state, false
				}
				rows[id] = rapidSentRow{machine: machine, session: session, state: db.SendStateSending}
				return "", false
			}
			if exists {
				if row.machine != machine || row.session != session {
					return "", true
				}
				return row.state, false
			}
			rows[id] = rapidSentRow{machine: machine, session: session, state: db.SendStateSending}
			return "", false
		case 2:
			if settleState == "" {
				delete(rows, id)
			} else if row, ok := rows[id]; ok {
				row.state = settleState
				rows[id] = row
			}
			return "", false
		default:
			return "", false
		}
	}
	hadRow := false
	if op == 2 {
		_, hadRow = rows[id]
	}
	wantState, wantTarget := oracle()
	var gotState string
	var gotErr error
	switch op {
	case 0, 4:
		gotState, gotErr = clientop.SendReceipt(context.Background(), store, id, machine, session, false)
	case 1, 3:
		gotState, gotErr = clientop.SendReceipt(context.Background(), store, id, machine, session, true)
	case 2:
		switch st := store.(type) {
		case *rapidReaderStore:
			gotErr = st.SettleSend(context.Background(), id, settleState)
		case *rapidClaimOnlyStore:
			gotErr = st.SettleSend(context.Background(), id, settleState)
		default:
			t.Fatalf("unexpected send store %T", store)
		}
	}
	if wantTarget != errors.Is(gotErr, clientop.ErrSendTarget) {
		t.Fatalf("SendReceipt op=%d target conflict = %v, oracle %v (err=%v)", op, errors.Is(gotErr, clientop.ErrSendTarget), wantTarget, gotErr)
	}
	if !wantTarget && (gotErr != nil || gotState != wantState) {
		t.Fatalf("SendReceipt op=%d state=%q err=%v, oracle state=%q", op, gotState, gotErr, wantState)
	}
	switch op {
	case 0, 4:
		if !useReader {
			hits["claim_only_read"]++
		} else if wantTarget {
			hits["read_conflict"]++
		} else if wantState == "" {
			hits["read_clear"]++
		} else {
			hits["read_bound"]++
		}
	case 1, 3:
		if !useReader {
			if wantState == "" {
				hits["claim_only_new"]++
			} else {
				hits["claim_only_duplicate"]++
			}
		} else if wantTarget {
			hits["claim_conflict"]++
		} else if wantState == "" {
			hits["claim_new"]++
		} else {
			hits["claim_duplicate"]++
		}
	case 2:
		if hadRow {
			if settleState == "" {
				hits["settle_release"]++
			} else {
				hits["settle_state"]++
			}
		}
	}
}

func TestRapidSendReceiptBinding(t *testing.T) {
	required := []string{
		"read_clear", "read_bound", "read_conflict",
		"claim_new", "claim_duplicate", "claim_conflict",
		"claim_only_read", "claim_only_new", "claim_only_duplicate",
		"settle_state", "settle_release",
	}
	witnessHits := map[string]int{}
	runWitness := func(useReader bool) {
		rows := map[string]rapidSentRow{}
		var store clientop.SendClaimer
		if useReader {
			store = &rapidReaderStore{}
		} else {
			store = &rapidClaimOnlyStore{}
		}
		rapidCheckSendReceiptStep(t, witnessHits, useReader, store, rows, 0, "box", "s1", "")
		rapidCheckSendReceiptStep(t, witnessHits, useReader, store, rows, 1, "box", "s1", "")
		rapidCheckSendReceiptStep(t, witnessHits, useReader, store, rows, 1, "box", "s1", "")
		rapidCheckSendReceiptStep(t, witnessHits, useReader, store, rows, 0, "box", "s1", "")
		rapidCheckSendReceiptStep(t, witnessHits, useReader, store, rows, 4, "box", "s2", "")
		rapidCheckSendReceiptStep(t, witnessHits, useReader, store, rows, 3, "box", "s2", "")
		rapidCheckSendReceiptStep(t, witnessHits, useReader, store, rows, 2, "box", "s1", "delivered")
		rapidCheckSendReceiptStep(t, witnessHits, useReader, store, rows, 0, "box", "s1", "")
		rapidCheckSendReceiptStep(t, witnessHits, useReader, store, rows, 2, "box", "s1", "")
		rapidCheckSendReceiptStep(t, witnessHits, useReader, store, rows, 0, "box", "s1", "")
	}
	runWitness(true)
	runWitness(false)
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(2, 4).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return rapidLabel(name, i) }
			useReader := rapid.Bool().Draw(rt, lb("use_reader"))
			rows := map[string]rapidSentRow{}
			var store clientop.SendClaimer
			if useReader {
				store = &rapidReaderStore{}
			} else {
				store = &rapidClaimOnlyStore{}
			}
			steps := rapid.IntRange(4, 8).Draw(rt, lb("steps"))
			for step := 0; step < steps; step++ {
				sl := func(name string) string { return rapidLabel(name, step) }
				op := rapid.IntRange(0, 4).Draw(rt, sl("op"))
				target := rapid.IntRange(0, 2).Draw(rt, sl("target"))
				machine, session := "box", "s1"
				switch target {
				case 1:
					session = "s2"
				case 2:
					machine = "other"
				}
				settleState := []string{"delivered", "unknown", "later", ""}[rapid.IntRange(0, 3).Draw(rt, sl("settle"))]
				rapidCheckSendReceiptStep(t, genHits, useReader, store, rows, op, machine, session, settleState)
			}
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

// ---------------------------------------------------------------------------
// BeginChannelSend claim, replay, in-doubt and settlement outcomes.

func rapidOracleChannelOutcome(err error) string {
	if err == nil {
		return "delivered"
	}
	if errors.Is(err, rpc.ErrDropped) {
		return "unknown"
	}
	var re *rpc.Error
	notSent := errors.Is(err, apierr.ErrOffline) || errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten)
	if errors.As(err, &re) {
		var d struct {
			Delivered string `json:"delivered"`
		}
		_ = json.Unmarshal(re.Data, &d)
		if d.Delivered == "unknown" ||
			(re.Code == devicewire.CodeDeadline || re.Code == rpc.CodeLimitExceeded) && !notSent && d.Delivered != "none" {
			return "unknown"
		}
		return ""
	}
	if notSent {
		return ""
	}
	return "unknown"
}

func rapidOracleChannelSettle(err error) string {
	if state := rapidOracleChannelOutcome(err); state != "" {
		return state
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		var reply struct {
			OK        bool   `json:"ok"`
			Queued    bool   `json:"queued"`
			Held      bool   `json:"held"`
			Waits     bool   `json:"waits"`
			Compact   bool   `json:"compact"`
			Delivered string `json:"delivered"`
		}
		if len(re.Data) != 0 && json.Unmarshal(re.Data, &reply) != nil {
			return "unknown"
		}
		if reply.OK || reply.Queued || reply.Held || reply.Waits || reply.Compact {
			return "unknown"
		}
		switch reply.Delivered {
		case "none":
			return ""
		case "":
			switch re.Code {
			case "agent_stopped", "dialog_open", "input_draft", "not_delivered", "node_restarting":
				return ""
			}
		default:
			return "unknown"
		}
	}
	if errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) || errors.Is(err, apierr.ErrOffline) {
		return ""
	}
	return "unknown"
}

func rapidSettleError(caseID int, note string) error {
	switch caseID {
	case 0:
		return nil
	case 1:
		return rpc.NotSent(context.DeadlineExceeded)
	case 2:
		return context.DeadlineExceeded
	case 3:
		return &rpc.Error{Code: "echo_unconfirmed", Message: note, Data: json.RawMessage(`{"delivered":"unknown"}`)}
	case 4:
		return &rpc.Error{Code: "not_delivered", Message: note, Data: json.RawMessage(`{"delivered":"none"}`)}
	case 5:
		return &rpc.Error{Code: "dialog_open", Message: note}
	case 6:
		return &rpc.Error{Code: "node_restarting", Message: note}
	case 7:
		return &rpc.Error{Code: "node_restarting", Message: note, Data: json.RawMessage(`{"delivered":"unknown"}`)}
	case 8:
		return &rpc.Error{Code: "node_restarting", Message: note, Data: json.RawMessage(`{"ok":true}`)}
	case 9:
		return &rpc.Error{Code: "echo_unconfirmed", Message: note, Data: json.RawMessage(`{"delivered":false}`)}
	case 10:
		return errors.Join(&rpc.Error{Code: "node_restarting", Message: note}, rpc.ErrDropped)
	case 11:
		return errors.New("connection ended " + note)
	case 12:
		return apierr.ErrOffline
	default:
		return context.DeadlineExceeded
	}
}

func rapidCheckChannelSend(t *testing.T, hits map[string]int, rowState, targetMode string, settleCase int, note string) {
	t.Helper()
	store := &clientoptest.SentMessages{}
	const id = "msg1"
	if rowState != "none" {
		if _, err := store.ClaimSend(context.Background(), id, "box", "s1"); err != nil {
			t.Fatalf("seed claim: %v", err)
		}
		if rowState != "sending" {
			if err := store.SettleSend(context.Background(), id, rowState); err != nil {
				t.Fatalf("seed settle: %v", err)
			}
		}
	}
	machine, session := "box", "s1"
	if targetMode == "other" {
		session = "s2"
	}
	settle, prior, err := clientop.BeginChannelSend(context.Background(), store, id, machine, session)
	switch rowState {
	case "none":
		if err != nil || settle == nil || len(prior) != 0 {
			t.Fatalf("BeginChannelSend new = (settle=%v prior=%s err=%v)", settle != nil, prior, err)
		}
		hits["channel_winner"]++
		settleErr := rapidSettleError(settleCase, note)
		wantOutcome := rapidOracleChannelSettle(settleErr)
		if settleErr2 := settle(settleErr); settleErr2 != nil {
			t.Fatalf("settle(%v) = %v", settleErr, settleErr2)
		}
		row, found := rapidSendRowState(t, store, id, machine, session)
		switch wantOutcome {
		case "delivered":
			if !found || row != db.SendStateDelivered {
				t.Fatalf("settle delivered row = (%q, %v)", row, found)
			}
			hits["settle_delivered"]++
		case "unknown":
			if !found || row != db.SendStateUnknown {
				t.Fatalf("settle unknown row = (%q, %v)", row, found)
			}
			hits["settle_unknown"]++
		default:
			if found {
				t.Fatalf("settle release row still present: %q", row)
			}
			hits["settle_release"]++
		}
	case "delivered":
		if targetMode == "other" {
			var re *rpc.Error
			if settle != nil || !errors.As(err, &re) || re.Code != "client_msg_id_reused" {
				t.Fatalf("BeginChannelSend conflict = (settle=%v err=%v)", settle != nil, err)
			}
			hits["channel_conflict"]++
			return
		}
		var reply struct {
			SentBefore bool `json:"sent_before"`
		}
		if err != nil || settle != nil || json.Unmarshal(prior, &reply) != nil || !reply.SentBefore {
			t.Fatalf("BeginChannelSend sent_before = (settle=%v prior=%s err=%v)", settle != nil, prior, err)
		}
		hits["channel_sent_before"]++
	default:
		if targetMode == "other" {
			var re *rpc.Error
			if settle != nil || !errors.As(err, &re) || re.Code != "client_msg_id_reused" {
				t.Fatalf("BeginChannelSend conflict = (settle=%v err=%v)", settle != nil, err)
			}
			hits["channel_conflict"]++
			return
		}
		var re *rpc.Error
		if settle != nil || len(prior) != 0 || !errors.As(err, &re) || re.Code != assistantwire.CodeChannelSendInDoubt {
			t.Fatalf("BeginChannelSend in-doubt = (settle=%v prior=%s err=%v)", settle != nil, prior, err)
		}
		switch rowState {
		case "sending":
			hits["channel_in_doubt_sending"]++
		case "unknown":
			hits["channel_in_doubt_unknown"]++
		case "later":
			hits["channel_in_doubt_later"]++
		}
	}
}

func rapidSendRowState(t *testing.T, sends *clientoptest.SentMessages, id, wantMachine, wantSession string) (string, bool) {
	t.Helper()
	machine, session, state, found := traceSendRow(t, sends, id)
	if found && (machine != wantMachine || session != wantSession) {
		t.Fatalf("sent row target = (%q,%q), want %s/%s", machine, session, wantMachine, wantSession)
	}
	return state, found
}

func TestRapidChannelSendClaimAndSettle(t *testing.T) {
	required := []string{
		"channel_winner", "channel_sent_before", "channel_in_doubt_sending",
		"channel_in_doubt_unknown", "channel_in_doubt_later", "channel_conflict",
		"settle_delivered", "settle_unknown", "settle_release",
	}
	witnessHits := map[string]int{}
	for _, rowState := range []string{"none", "delivered", "sending", "unknown", "later"} {
		for _, targetMode := range []string{"same", "other"} {
			for settleCase := 0; settleCase <= 12; settleCase++ {
				rapidCheckChannelSend(t, witnessHits, rowState, targetMode, settleCase, "witness")
			}
		}
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(2, 4).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return rapidLabel(name, i) }
			// Draw the scenario directly so each required branch, including
			// every settlement outcome, has high per-check probability.
			var rowState, targetMode string
			var settleCase int
			switch rapid.IntRange(0, 9).Draw(rt, lb("scenario")) {
			case 0:
				rowState, targetMode, settleCase = "none", "same", 0
			case 1:
				rowState, targetMode = "none", "same"
				settleCase = []int{2, 3, 7, 8, 9, 10, 11}[rapid.IntRange(0, 6).Draw(rt, lb("settle_unknown"))]
			case 2:
				rowState, targetMode = "none", "same"
				settleCase = []int{1, 4, 5, 6, 12}[rapid.IntRange(0, 4).Draw(rt, lb("settle_release"))]
			case 3:
				rowState, targetMode = "delivered", "same"
				settleCase = rapid.IntRange(0, 12).Draw(rt, lb("settle"))
			case 4:
				rowState, targetMode = "delivered", "other"
				settleCase = rapid.IntRange(0, 12).Draw(rt, lb("settle"))
			case 5:
				rowState, targetMode = "sending", "same"
				settleCase = rapid.IntRange(0, 12).Draw(rt, lb("settle"))
			case 6:
				rowState, targetMode = "unknown", "same"
				settleCase = rapid.IntRange(0, 12).Draw(rt, lb("settle"))
			case 7:
				rowState, targetMode = "later", "same"
				settleCase = rapid.IntRange(0, 12).Draw(rt, lb("settle"))
			case 8:
				rowState = []string{"delivered", "sending", "unknown", "later"}[rapid.IntRange(0, 3).Draw(rt, lb("row"))]
				targetMode = "other"
				settleCase = rapid.IntRange(0, 12).Draw(rt, lb("settle"))
			default:
				rowState = []string{"sending", "unknown", "later"}[rapid.IntRange(0, 2).Draw(rt, lb("row"))]
				targetMode = "same"
				settleCase = rapid.IntRange(0, 12).Draw(rt, lb("settle"))
			}
			note := rapidString(rt, lb("note"), 8)
			rapidCheckChannelSend(t, genHits, rowState, targetMode, settleCase, note)
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

// ---------------------------------------------------------------------------
// SendLog in-flight dedup, target and annotation binding.

func rapidRunSendLogCase(t *testing.T, hits map[string]int, caseID int, n int, machine, session string, status int, body string) {
	t.Helper()
	const id = "id1"
	var log clientop.SendLog
	flight, first := log.Join(id, machine, session, false)
	if !first {
		t.Fatalf("SendLog.Join first = false")
	}
	hits["join_new"]++
	switch caseID {
	case 0:
		again, firstAgain := log.Join(id, machine, session, false)
		if firstAgain || again != flight {
			t.Fatalf("SendLog.Join existing = (%p, %v), want same flight", again, firstAgain)
		}
		hits["join_existing"]++
	case 1:
		log.Finish(id, flight, status, []byte(body), false)
		hits["finish_keep"]++
		gotStatus, gotBody, err := flight.Wait(context.Background(), machine, session, false)
		if err != nil || gotStatus != status || string(gotBody) != body {
			t.Fatalf("SendFlight.Wait = (%d, %q, %v), want (%d, %q, nil)", gotStatus, gotBody, err, status, body)
		}
		hits["wait_ok"]++
	case 2:
		if _, _, err := flight.Wait(context.Background(), machine+"-other", session, false); !errors.Is(err, clientop.ErrSendTarget) {
			t.Fatalf("SendFlight.Wait target conflict = %v, want ErrSendTarget", err)
		}
		hits["wait_target_conflict"]++
	case 3:
		if _, _, err := flight.Wait(context.Background(), machine, session, true); !errors.Is(err, clientop.ErrAnnotationReplay) {
			t.Fatalf("SendFlight.Wait annotation conflict = %v, want ErrAnnotationReplay", err)
		}
		hits["wait_annotation_conflict"]++
	case 4:
		log.Finish(id, flight, status, []byte(body), true)
		hits["finish_forget"]++
		again, firstAgain := log.Join(id, machine, session, false)
		if !firstAgain || again == flight {
			t.Fatalf("SendLog.Join after forget = (%p, %v), want new flight", again, firstAgain)
		}
		hits["rejoin_forget"]++
	case 5:
		log.Finish(id, flight, status, []byte(body), false)
		hits["finish_keep"]++
		again, firstAgain := log.Join(id, machine, session, false)
		if firstAgain || again != flight {
			t.Fatalf("SendLog.Join after keep = (%p, %v), want same flight", again, firstAgain)
		}
		hits["rejoin_keep"]++
		gotStatus, gotBody, err := flight.Wait(context.Background(), machine, session, false)
		if err != nil || gotStatus != status || string(gotBody) != body {
			t.Fatalf("SendFlight.Wait kept = (%d, %q, %v), want (%d, %q, nil)", gotStatus, gotBody, err, status, body)
		}
		hits["wait_ok"]++
	case 6:
		log.Finish(id, flight, status, []byte(body), false)
		hits["finish_keep"]++
		again, firstAgain := log.Join(id, machine, session, false)
		if firstAgain || again != flight {
			t.Fatalf("SendLog.Join same flight = (%p, %v)", again, firstAgain)
		}
		hits["join_existing"]++
	case 7:
		log.Finish(id, flight, status, []byte(body), true)
		hits["finish_forget"]++
		again, firstAgain := log.Join(id, "other", "s2", false)
		if !firstAgain || again == flight {
			t.Fatalf("SendLog.Join after forget target change = (%p, %v), want new flight", again, firstAgain)
		}
		hits["rejoin_forget"]++
	}
}

func rapidRunSendLogConcurrent(t *testing.T, hits map[string]int, n int, machine, session string, status int, body string) {
	t.Helper()
	const id = "id-conc"
	var log clientop.SendLog
	flights := make([]*clientop.SendFlight, n)
	firsts := make([]bool, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			flights[index], firsts[index] = log.Join(id, machine, session, false)
		}(i)
	}
	wg.Wait()
	firstCount := 0
	var winner *clientop.SendFlight
	for i := 0; i < n; i++ {
		if firsts[i] {
			firstCount++
		}
		if winner == nil {
			winner = flights[i]
		}
		if flights[i] != winner {
			t.Fatalf("SendLog concurrent Join returned different flights")
		}
	}
	if firstCount != 1 {
		t.Fatalf("SendLog concurrent Join winners = %d, want 1", firstCount)
	}
	hits["concurrent_single_winner"]++
	log.Finish(id, winner, status, []byte(body), false)
	for i := 0; i < n; i++ {
		gotStatus, gotBody, err := winner.Wait(context.Background(), machine, session, false)
		if err != nil || gotStatus != status || string(gotBody) != body {
			t.Fatalf("SendLog concurrent Wait = (%d, %q, %v), want (%d, %q, nil)", gotStatus, gotBody, err, status, body)
		}
	}
	hits["concurrent_wait_ok"]++
}

func TestRapidSendLogDedupAndTargets(t *testing.T) {
	required := []string{
		"join_new", "join_existing", "wait_ok", "wait_target_conflict", "wait_annotation_conflict",
		"finish_forget", "finish_keep", "rejoin_forget", "rejoin_keep",
		"concurrent_single_winner", "concurrent_wait_ok",
	}
	witnessHits := map[string]int{}
	for caseID := 0; caseID <= 7; caseID++ {
		rapidRunSendLogCase(t, witnessHits, caseID, 3, "box", "s1", 200, "ok")
	}
	rapidRunSendLogConcurrent(t, witnessHits, 3, "box", "s1", 200, "ok")
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(2, 4).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return rapidLabel(name, i) }
			caseID := rapid.IntRange(0, 7).Draw(rt, lb("case"))
			machine := []string{"box", "other"}[rapid.IntRange(0, 1).Draw(rt, lb("machine"))]
			session := []string{"s1", "s2"}[rapid.IntRange(0, 1).Draw(rt, lb("session"))]
			status := []int{200, 202, 409, 500}[rapid.IntRange(0, 3).Draw(rt, lb("status"))]
			body := rapidString(rt, lb("body"), 10)
			rapidRunSendLogCase(t, genHits, caseID, 3, machine, session, status, body)
		}
		if rapid.Bool().Draw(rt, "concurrent") {
			n := rapid.IntRange(2, 6).Draw(rt, "n")
			rapidRunSendLogConcurrent(t, genHits, n, "box", "s1", 200, "ok")
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

// ---------------------------------------------------------------------------
// OwnedReceipt ownership gate.

func rapidCheckOwnedReceipt(t *testing.T, hits map[string]int, allowed bool, owner string, denyStatus int) {
	t.Helper()
	var receiptRan, forwardRan bool
	var withManagerCalls int
	var gotManager, gotPath string
	handler := clientop.OwnedReceipt(
		func(w http.ResponseWriter, _ *http.Request) (string, bool) {
			if !allowed {
				w.WriteHeader(denyStatus)
				return "", false
			}
			return owner, true
		},
		func(req *http.Request, id string) *http.Request {
			withManagerCalls++
			return req.WithContext(context.WithValue(req.Context(), traceManagerKey{}, id))
		},
		func(next http.HandlerFunc) http.HandlerFunc {
			return func(w http.ResponseWriter, req *http.Request) {
				receiptRan = true
				next(w, req)
			}
		},
		func(w http.ResponseWriter, req *http.Request) {
			forwardRan = true
			gotManager, _ = req.Context().Value(traceManagerKey{}).(string)
			gotPath = req.URL.Path
			w.WriteHeader(http.StatusNoContent)
		},
	)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m1/s1/messages", nil)
	w := httptest.NewRecorder()
	handler(w, req)
	if !allowed {
		if receiptRan || forwardRan || withManagerCalls != 0 || gotManager != "" || w.Code != denyStatus {
			t.Fatalf("OwnedReceipt denied = receipt=%v forward=%v withManager=%d manager=%q code=%d, want skip/%d",
				receiptRan, forwardRan, withManagerCalls, gotManager, w.Code, denyStatus)
		}
		hits["owned_denied"]++
		return
	}
	if !receiptRan || !forwardRan || withManagerCalls != 1 || gotManager != owner || gotPath != "/api/v1/sessions/m1/s1/messages" || w.Code != http.StatusNoContent {
		t.Fatalf("OwnedReceipt allowed = receipt=%v forward=%v withManager=%d manager=%q path=%q code=%d, want %q",
			receiptRan, forwardRan, withManagerCalls, gotManager, gotPath, w.Code, owner)
	}
	hits["owned_allowed"]++
	hits["owned_manager_injected"]++
}

func TestRapidOwnedReceiptGate(t *testing.T) {
	required := []string{"owned_allowed", "owned_denied", "owned_manager_injected"}
	witnessHits := map[string]int{}
	rapidCheckOwnedReceipt(t, witnessHits, true, "mgrA", http.StatusForbidden)
	rapidCheckOwnedReceipt(t, witnessHits, false, "", http.StatusUnauthorized)
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(2, 4).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return rapidLabel(name, i) }
			allowed := rapid.Bool().Draw(rt, lb("allowed"))
			owner := []string{"mgrA", "mgrB", "manager-" + rapidString(rt, lb("owner"), 4)}[rapid.IntRange(0, 2).Draw(rt, lb("owner_pick"))]
			denyStatus := []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound}[rapid.IntRange(0, 2).Draw(rt, lb("deny"))]
			rapidCheckOwnedReceipt(t, genHits, allowed, owner, denyStatus)
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}

// ---------------------------------------------------------------------------
// RecordModelInput and WithModelInput projection.

type rapidModelStore struct {
	state  devicewire.ModelInputState
	err    error
	report []devicewire.ModelInputReport
}

func (s *rapidModelStore) RecordModelInput(_ context.Context, _ string, proof devicewire.ModelInputReport) error {
	if s.err != nil {
		return s.err
	}
	s.report = append(s.report, proof)
	s.state = proof.State
	return nil
}

func (s *rapidModelStore) MessageModelInput(_ context.Context, machine, session, id string) (devicewire.ModelInputState, error) {
	if s.err != nil {
		return devicewire.ModelInputUnconfirmed, s.err
	}
	if machine == "m1" && session == "s1" && id == "op1" {
		return s.state, nil
	}
	return devicewire.ModelInputUnconfirmed, nil
}

func rapidOracleModelReport(raw []byte) (devicewire.ModelInputReport, bool) {
	var report devicewire.ModelInputReport
	if json.Unmarshal(raw, &report) != nil {
		return report, false
	}
	if report.ClientMsgID == "" || len(report.ClientMsgID) > 512 || len(report.ModelLine) > 256 {
		return report, false
	}
	switch report.State {
	case devicewire.ModelInputRead:
		return report, report.ModelLine != ""
	case devicewire.ModelInputUnconfirmed, devicewire.ModelInputCancelled:
		return report, report.ModelLine == ""
	default:
		return report, false
	}
}

func rapidCheckRecordModelInput(t *testing.T, hits map[string]int, caseID int, line string) {
	t.Helper()
	var raw string
	var store any
	switch caseID {
	case 0:
		raw = `{"client_msg_id":"op1","state":"read","model_line":"` + line + `"}`
		hits["model_valid_read"]++
	case 1:
		raw = `{"client_msg_id":"op1","state":"cancelled"}`
		hits["model_valid_cancelled"]++
	case 2:
		raw = `{"client_msg_id":"op1","state":"unconfirmed"}`
		hits["model_valid_unconfirmed"]++
	case 3:
		raw = `{"client_msg_id":"op1","state":"bogus"}`
		hits["model_invalid_state"]++
	case 4:
		raw = `{"client_msg_id":"op1","state":"read"}`
		hits["model_invalid_read_no_line"]++
	case 5:
		raw = `{"client_msg_id":"op1","state":"cancelled","model_line":"` + line + `"}`
		hits["model_invalid_cancelled_with_line"]++
	case 6:
		raw = `{"client_msg_id":"","state":"cancelled"}`
		hits["model_invalid_id_empty"]++
	case 7:
		raw = `{"client_msg_id":"op1","state":"read","model_line":"` + strings.Repeat("x", 257) + `"}`
		hits["model_invalid_long_line"]++
	case 8:
		raw = `{"client_msg_id":"op1","state":"cancelled"}`
		store = nil
		hits["model_store_missing"]++
	case 9:
		raw = `{"client_msg_id":"op1","state":"cancelled"}`
		store = &rapidModelStore{err: errors.New("store unavailable")}
		hits["model_store_error"]++
	default:
		t.Fatalf("unknown model record case %d", caseID)
	}
	want, valid := rapidOracleModelReport([]byte(raw))
	modelStore, _ := store.(*rapidModelStore)
	wantErr := !valid || store == nil || modelStore.err != nil
	before := 0
	if modelStore != nil {
		before = len(modelStore.report)
	}
	_, err := clientop.RecordModelInput(context.Background(), store, "m1", json.RawMessage(raw))
	if !wantErr {
		if err != nil {
			t.Fatalf("RecordModelInput valid case %d failed: %v", caseID, err)
		}
		if modelStore == nil || len(modelStore.report) != before+1 || modelStore.state != want.State {
			t.Fatalf("RecordModelInput valid case %d store=%+v", caseID, modelStore)
		}
		return
	}
	if err == nil {
		t.Fatalf("RecordModelInput invalid case %d accepted %s", caseID, raw)
	}
	if modelStore != nil && len(modelStore.report) != before {
		t.Fatalf("RecordModelInput invalid case %d stored a report", caseID)
	}
}

func rapidCheckWithModelInput(t *testing.T, hits map[string]int, caseID int) {
	t.Helper()
	op := &db.ClientOp{
		ID:     "op1",
		Kind:   "message",
		State:  "done",
		Result: json.RawMessage(`{"status":200,"body":"e30="}`),
		Target: devicewire.ClientOpTarget("/api/v1/sessions/m1/s1/messages", ""),
	}
	store := &rapidModelStore{}
	switch caseID {
	case 0:
		store.state = devicewire.ModelInputRead
		hits["project_read"]++
	case 1:
		store.state = devicewire.ModelInputCancelled
		hits["project_cancelled"]++
	case 2:
		store.state = ""
		hits["project_unconfirmed_none"]++
	case 3:
		store.err = errors.New("store error")
		hits["project_unconfirmed_error"]++
	case 4:
		store.state = devicewire.ModelInputRead
		op.Target = devicewire.ClientOpTarget("/api/v1/sessions/m2/s1/messages", "")
		hits["project_unconfirmed_target"]++
	case 5:
		store.state = devicewire.ModelInputRead
		op.Target = devicewire.ClientOpTarget("/api/v1/machines/m1/sessions/s1/send", "")
		hits["project_machine_target_read"]++
	case 6:
		store.state = devicewire.ModelInputRead
		op.Target = json.RawMessage(`{"path":"/api/v1/other"}`)
		hits["project_unconfirmed_target"]++
	case 7:
		store.state = devicewire.ModelInputRead
		op.Kind = "assistant_start"
		hits["project_non_message"]++
	case 8:
		store.state = devicewire.ModelInputRead
		op.ID = "other"
		hits["project_unconfirmed_id"]++
	case 9:
		store.state = devicewire.ModelInputRead
		op.Target = devicewire.ClientOpTarget("/api/v1/sessions/m1/s1/messages", "")
		hits["project_read"]++
	default:
		t.Fatalf("unknown model project case %d", caseID)
	}
	raw, err := json.Marshal(clientop.WithModelInput(context.Background(), store, op, i18n.Default))
	if err != nil {
		t.Fatalf("WithModelInput marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("WithModelInput JSON: %v (%s)", err, raw)
	}
	if op.Kind != "message" {
		if _, present := fields["model_input"]; present {
			t.Fatalf("WithModelInput non-message projected model_input: %s", raw)
		}
		return
	}
	var got struct {
		State            string                     `json:"state"`
		ID               string                     `json:"id"`
		ModelInput       devicewire.ModelInputState `json:"model_input"`
		ModelInputNotice string                     `json:"model_input_notice"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("WithModelInput decode: %v (%s)", err, raw)
	}
	want := "unconfirmed"
	switch {
	case caseID == 5:
		want = "read"
	case store.err == nil && (store.state == devicewire.ModelInputRead || store.state == devicewire.ModelInputCancelled) &&
		caseID != 4 && caseID != 6 && caseID != 8:
		want = string(store.state)
	}
	if string(got.ModelInput) != want || got.State != op.State || got.ID != op.ID {
		t.Fatalf("WithModelInput case %d = %s, want model_input %q state %q id %q", caseID, raw, want, op.State, op.ID)
	}
	if (got.ModelInputNotice != "") != (want == "unconfirmed") {
		t.Fatalf("WithModelInput case %d notice = %q, want present=%v", caseID, got.ModelInputNotice, want == "unconfirmed")
	}
	if want == "unconfirmed" {
		hits["project_notice"]++
	} else {
		hits["project_no_notice"]++
	}
}

func TestRapidModelInputProjection(t *testing.T) {
	required := []string{
		"model_valid_read", "model_valid_cancelled", "model_valid_unconfirmed",
		"model_invalid_state", "model_invalid_read_no_line", "model_invalid_cancelled_with_line",
		"model_invalid_id_empty", "model_invalid_long_line", "model_store_missing", "model_store_error",
		"project_read", "project_cancelled", "project_unconfirmed_none", "project_unconfirmed_error",
		"project_unconfirmed_target", "project_unconfirmed_id", "project_machine_target_read",
		"project_non_message", "project_notice", "project_no_notice",
	}
	witnessHits := map[string]int{}
	for caseID := 0; caseID <= 9; caseID++ {
		rapidCheckRecordModelInput(t, witnessHits, caseID, "claude")
	}
	for caseID := 0; caseID <= 9; caseID++ {
		rapidCheckWithModelInput(t, witnessHits, caseID)
	}
	rapidRequireWitnessHits(t, witnessHits, required)

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		samples := rapid.IntRange(2, 4).Draw(rt, "samples")
		for i := 0; i < samples; i++ {
			lb := func(name string) string { return rapidLabel(name, i) }
			recordCase := rapid.IntRange(0, 9).Draw(rt, lb("record_case"))
			line := rapidString(rt, lb("line"), 12)
			if line == "" {
				line = "claude"
			}
			rapidCheckRecordModelInput(t, genHits, recordCase, line)
			projectCase := rapid.IntRange(0, 9).Draw(rt, lb("project_case"))
			rapidCheckWithModelInput(t, genHits, projectCase)
		}
	})
	rapidRequireBranchHits(t, genHits, required)
}
