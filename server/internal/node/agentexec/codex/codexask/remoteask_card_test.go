package codexask

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var askPorts = NewRemoteAskPorts(osproc.ShellQuote, func(s string) string { return s }, i18n.Default)

// answered is the card for one request of the app-server and what Codex is told once its owner answered res.
func answered(t *testing.T, method string, params map[string]any, res proto.Resolution) (proto.Interaction, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	r, ok := ParseRemote(method, raw)
	plan, shown := PlanRemoteAsk(NewRemoteAskInput(method, r, proto.Interaction{ToolUseID: r.ItemID, Reason: r.Reason}, nil, "/home/me/.codex", askPorts))
	if !ok || !shown {
		t.Fatalf("no card for %s", raw)
	}
	if why, _ := RemoteUnanswered(nil, nil, res, false, plan.Interaction()); why != "" {
		t.Fatalf("the owner's answer %+v does not count: %s", res, why)
	}
	reply, valid := plan.Respond()(res)
	var result map[string]any
	if raw, err = json.Marshal(reply); err != nil || !valid || json.Unmarshal(raw, &result) != nil {
		t.Fatalf("%+v cannot be told to Codex: %s", res, raw)
	}
	return plan.Interaction(), result
}

// Codex lists what its own dialog shows: allow, allow and remember, or cancel the turn. It takes a plain refusal all
// the same, the command does not run and the turn goes on. So a refusal always reaches it, whoever gave it, and
// never as anything else.
func TestRemoteRefusalReachesACodexThatDoesNotListIt(t *testing.T) {
	yes, no := true, false
	always := map[string]any{"acceptWithExecpolicyAmendment": map[string]any{"execpolicy_amendment": []any{"go", "test"}}}
	for name, tc := range map[string]struct {
		res  proto.Resolution
		want any
	}{
		"the owner says no":         {proto.Resolution{Allow: &no}, "decline"},
		"the owner says no and why": {proto.Resolution{Allow: &no, Message: "Use the other folder."}, "decline"},
		"the session is read-only":  {proto.Resolution{Allow: &no, Message: "Read only.", Reason: "readonly_write"}, "decline"},
		"its task was cancelled":    {proto.Resolution{Allow: &no, AnsweredBy: proto.AnsweredByAssistant}, "decline"},
		"the owner stops the turn":  {proto.Resolution{Allow: &no, Action: "cancel"}, "cancel"},
		"allowed once":              {proto.Resolution{Allow: &yes}, "accept"},
		"allowed from now on":       {proto.Resolution{Allow: &yes, Always: true}, always},
	} {
		t.Run(name, func(t *testing.T) {
			_, result := answered(t, "item/commandExecution/requestApproval", map[string]any{"threadId": "thread-1", "command": "go test ./...",
				"proposedExecpolicyAmendment": []string{"go", "test"}, "availableDecisions": []any{"accept", always, "cancel"}}, tc.res)
			if !reflect.DeepEqual(result["decision"], tc.want) {
				t.Fatalf("Codex is told %v, want %v", result["decision"], tc.want)
			}
		})
	}
}

func TestRemoteApprovalAmendmentsAndCancel(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name string
		res  proto.Resolution
		want any
	}{
		{"allow once", proto.Resolution{Allow: &yes}, "accept"},
		{"deny once", proto.Resolution{Allow: &no}, "decline"},
		{"execpolicy", proto.Resolution{Allow: &yes, Always: true}, map[string]any{"acceptWithExecpolicyAmendment": map[string]any{"execpolicy_amendment": []any{"go", "test"}}}},
		{"network allow", proto.Resolution{Allow: &yes, Always: true}, map[string]any{"applyNetworkPolicyAmendment": map[string]any{"network_policy_amendment": map[string]any{"action": "allow", "host": "example.com"}}}},
		{"network deny", proto.Resolution{Allow: &no, Always: true}, map[string]any{"applyNetworkPolicyAmendment": map[string]any{"network_policy_amendment": map[string]any{"action": "deny", "host": "example.com"}}}},
		{"cancel", proto.Resolution{Cancel: true}, "cancel"},
		{"deny and interrupt", proto.Resolution{Allow: &no, Action: "cancel", Message: "Stop this task."}, "cancel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := map[string]any{"threadId": "thread-1", "itemId": "command", "command": "go test ./..."}
			if strings.HasPrefix(tc.name, "network") {
				params["proposedNetworkPolicyAmendments"] = []any{map[string]any{"action": "allow", "host": "example.com"}, map[string]any{"action": "deny", "host": "example.com"}}
			} else {
				params["proposedExecpolicyAmendment"] = []string{"go", "test"}
			}
			if tc.name == "execpolicy" {
				params["availableDecisions"] = []any{tc.want}
			}
			ix, result := answered(t, "item/commandExecution/requestApproval", params, tc.res)
			if ix.Kind != proto.IxPermission || ix.ToolName != "Bash" || ix.ToolUseID != "command" || !reflect.DeepEqual(result["decision"], tc.want) {
				t.Fatalf("approval: interaction=%+v reply=%v", ix, result)
			}
			wantLabel := "持久允许命令前缀（跨会话）：go test"
			if strings.HasPrefix(tc.name, "network") {
				wantLabel = "持久允许访问主机（跨会话）：example.com"
				if !strings.Contains(ix.Reason, "持久拒绝访问主机（跨会话）：example.com") {
					t.Fatalf("network denial scope missing: %q", ix.Reason)
				}
			}
			if ix.AlwaysLabel != wantLabel || !strings.Contains(ix.Reason, wantLabel) ||
				!strings.Contains(ix.Reason, "CODEX_HOME") || !strings.Contains(ix.Reason, "/home/me/.codex") {
				t.Fatalf("persistent scope missing: label=%q reason=%q", ix.AlwaysLabel, ix.Reason)
			}
		})
	}
}

func TestRemoteMalformedAmendmentStaysSessionScoped(t *testing.T) {
	yes := true
	for _, prefix := range []any{[]string{}, []string{"", "test"}, "go test", []any{"go", 42}} {
		t.Run(string(marshalJSON(prefix)), func(t *testing.T) {
			params := map[string]any{"threadId": "thread-1", "command": "go test", "reason": "Run the checks.",
				"proposedExecpolicyAmendment": prefix, "proposedNetworkPolicyAmendments": []any{
					map[string]any{"action": "allow", "host": "https://example.com/path"},
					map[string]any{"action": "allow", "host": ""},
					map[string]any{"action": "other", "host": "example.com"},
				}}
			ix, reply := answered(t, "item/commandExecution/requestApproval", params, proto.Resolution{Allow: &yes, Always: true})
			if reply["decision"] != "acceptForSession" || ix.AlwaysLabel != "本会话不再问这个命令" || ix.Reason != "Run the checks." {
				t.Fatalf("session approval: label=%q reason=%q reply=%v", ix.AlwaysLabel, ix.Reason, reply)
			}
		})
	}
}

func TestRemoteLegacyApprovals(t *testing.T) {
	yes, no := true, false
	for _, method := range []string{"execCommandApproval", "applyPatchApproval"} {
		for _, tc := range []struct {
			name string
			res  proto.Resolution
			want any
		}{
			{"approve", proto.Resolution{Allow: &yes}, "approved"},
			{"session", proto.Resolution{Allow: &yes, Always: true}, "approved_for_session"},
			{"deny", proto.Resolution{Allow: &no, Message: "Keep scope."}, map[string]any{"denied": map[string]any{"rejection": "Keep scope."}}},
			{"cancel", proto.Resolution{Cancel: true}, "abort"},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				params := map[string]any{"conversationId": "thread-1", "callId": "legacy-call", "command": []string{"printf", "two words"}, "fileChanges": map[string]any{"/workspace/example.go": map[string]any{"type": "add"}}}
				ix, result := answered(t, method, params, tc.res)
				wantTool := "Bash"
				if method == "applyPatchApproval" {
					wantTool = "Edit"
					if ix.Summary != "/workspace/example.go" {
						t.Fatalf("missing patch paths: %+v", ix)
					}
				} else if !strings.Contains(ix.Summary, "'two words'") {
					t.Fatalf("legacy argv was not quoted: %+v", ix)
				}
				if ix.Kind != proto.IxPermission || ix.ToolUseID != "legacy-call" || ix.ToolName != wantTool || !reflect.DeepEqual(result["decision"], tc.want) {
					t.Fatalf("legacy approval: interaction=%+v reply=%v", ix, result)
				}
			})
		}
	}
}

func TestRemoteMCPElicitation(t *testing.T) {
	for _, mode := range []string{"form", "openai/form", "openaiForm", "url"} {
		for _, action := range []string{"accept", "decline", "cancel"} {
			t.Run(mode+"/"+action, func(t *testing.T) {
				schema := map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}}
				params := map[string]any{"threadId": "thread-1", "serverName": "sample", "mode": mode, "message": "Confirm access.",
					"requestedSchema": schema, "url": "https://example.com/verify", "elicitationId": "verify-1"}
				res := proto.Resolution{Action: action, Content: map[string]any{"name": "Sample"}, Cancel: action == "cancel"}
				ix, result := answered(t, "mcpServer/elicitation/request", params, res)
				if ix.Kind != proto.IxElicitation || ix.MCPServerName != "sample" || !ix.CanCancel || ix.Elicitation == nil {
					t.Fatalf("elicitation card: %+v", ix)
				}
				e := ix.Elicitation
				var gotSchema map[string]any
				wantMode := "form"
				if mode == "url" {
					wantMode = "url"
				}
				if json.Unmarshal(e.RequestedSchema, &gotSchema) != nil || !reflect.DeepEqual(gotSchema, schema) || e.Mode != wantMode || e.Message != "Confirm access." || e.URL != params["url"] || e.ID != "verify-1" {
					t.Fatalf("elicitation metadata changed: %+v", e)
				}
				var wantContent any
				if action == "accept" {
					wantContent = res.Content
				}
				if result["action"] != action || !reflect.DeepEqual(result["content"], wantContent) || result["_meta"] != nil {
					t.Fatalf("elicitation reply: %v", result)
				}
			})
		}
	}
}

func TestRemoteUnsupportedMCPElicitation(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}}}`)
	for _, tc := range []struct{ mode, schema string }{
		{"openai/userVerification", string(schema)}, {"unknown", string(schema)}, {"form", "{}"}, {"openai/form", "null"},
		{"openaiForm", `{"type":"array","properties":{"name":{"type":"string"}}}`},
		{"form", `{"type":"object","properties":{"name":null}}`},
		{"form", `{"type":"object","properties":{}}`},
	} {
		params, _ := json.Marshal(map[string]any{"threadId": "thread-1", "mode": tc.mode, "requestedSchema": json.RawMessage(tc.schema)})
		r, _ := ParseRemote("mcpServer/elicitation/request", params)
		if _, shown := PlanRemoteAsk(NewRemoteAskInput("mcpServer/elicitation/request", r, proto.Interaction{}, nil, "", askPorts)); shown {
			t.Fatalf("unsupported elicitation %q %s has a card", tc.mode, tc.schema)
		}
	}
}

func TestRemoteRequestUserInputFields(t *testing.T) {
	yes := true
	choices := []any{map[string]any{"label": "A"}, map[string]any{"label": "B"}, map[string]any{"label": "A, B"}}
	for _, tc := range []struct {
		name      string
		kind      string
		questions []any
		res       proto.Resolution
		answers   map[string]any
		fields    []proto.Field
		multi     bool
	}{
		{name: "multi-select options", questions: []any{map[string]any{"id": "choices", "question": "Choose items", "multiSelect": true, "options": choices}}, res: proto.Resolution{Options: []string{"A", "B"}}, answers: map[string]any{"choices": map[string]any{"answers": []any{"A", "B"}}}, multi: true},
		{name: "multi-select values", questions: []any{map[string]any{"id": "choices", "question": "Choose items", "multiSelect": true, "options": choices}}, res: proto.Resolution{Values: map[string]string{"choices": "B, A\nB"}}, answers: map[string]any{"choices": map[string]any{"answers": []any{"B", "A", "B"}}}, multi: true},
		{name: "comma in option label", questions: []any{map[string]any{"id": "choices", "question": "Choose items", "multiSelect": true, "options": choices}}, res: proto.Resolution{Answers: map[string]string{"Choose items": "A, B"}}, answers: map[string]any{"choices": map[string]any{"answers": []any{"A, B"}}}, multi: true},
		{name: "optional omitted", kind: proto.IxElicitation, questions: []any{map[string]any{"id": "note", "question": "Optional note", "isOther": true}}, res: proto.Resolution{Action: "accept"}, answers: map[string]any{}},
		{name: "required and optional text", kind: proto.IxElicitation, questions: []any{map[string]any{"id": "name", "question": "Name"}, map[string]any{"id": "note", "question": "Optional note", "isOther": true}}, res: proto.Resolution{Action: "accept", Content: map[string]any{"name": "Sample"}}, answers: map[string]any{"name": map[string]any{"answers": []any{"Sample"}}}},
		{name: "secret", kind: proto.IxPermission, questions: []any{map[string]any{"id": "password", "question": "Password", "isSecret": true}}, res: proto.Resolution{Allow: &yes, Values: map[string]string{"password": "synthetic-password"}}, answers: map[string]any{"password": map[string]any{"answers": []any{"synthetic-password"}}}, fields: []proto.Field{{Key: "password", Label: "Password", Secret: true}}},
		{name: "optional secret ignores ordinary answers", kind: proto.IxPermission, questions: []any{map[string]any{"id": "password", "question": "Password", "isSecret": true, "isOther": true}}, res: proto.Resolution{Allow: &yes, Answers: map[string]string{"password": "ignored", "Password": "also ignored"}}, answers: map[string]any{}, fields: []proto.Field{{Key: "password", Label: "Password", Secret: true, Optional: true}}},
		{name: "cancel", kind: proto.IxElicitation, questions: []any{map[string]any{"id": "name", "question": "Name"}}, res: proto.Resolution{Action: "cancel"}, answers: map[string]any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := map[string]any{"threadId": "thread-1", "questions": tc.questions}
			ix, result := answered(t, "item/tool/requestUserInput", params, tc.res)
			kind := firstNonEmpty(tc.kind, proto.IxQuestion)
			if ix.Kind != kind || ix.CanCancel != (kind != proto.IxPermission) || !reflect.DeepEqual(ix.Fields, tc.fields) || !reflect.DeepEqual(result["answers"], tc.answers) {
				t.Fatalf("question: interaction=%+v reply=%v", ix, result)
			}
			if kind == proto.IxElicitation && (ix.Elicitation == nil || ix.Elicitation.Mode != "form" ||
				!ElicitationObject(ix.Elicitation.RequestedSchema)) {
				t.Fatalf("missing text form: %+v", ix.Elicitation)
			}
			if tc.multi && (len(ix.Questions) != 1 || !ix.Questions[0].MultiSelect) {
				t.Fatalf("multi-select not preserved: %+v", ix)
			}
			if strings.Contains(tc.name, "secret") && len(ix.Questions) != 0 {
				t.Fatal("secret answer exposed as an ordinary question")
			}
		})
	}
}

// hubStub fails the first calls with err and then answers.
type hubStub struct {
	fails, calls int
	err          error
	withdrawn    []string
}

func (h *hubStub) Call(_ context.Context, _ string, _, result any) error {
	if h.calls++; h.calls <= h.fails {
		return h.err
	}
	return json.Unmarshal([]byte(`{"allow":true}`), result)
}

func (h *hubStub) Notify(method string, _ any) error {
	h.withdrawn = append(h.withdrawn, method)
	return nil
}

// A hub that cannot take the card for a moment is asked again, ever more slowly, while Codex waits; one whose link has gone is
// not. It is noted once, and a card that nobody answered is withdrawn.
func TestAskHubAgainWhileItCannotTakeTheCard(t *testing.T) {
	away := errors.New("the database does not answer")
	for name, tc := range map[string]struct {
		fails      int
		err        error
		calls, out int
		why        string
	}{
		"takes it at once":     {0, nil, 1, 0, ""},
		"takes it after a few": {4, away, 5, 1, ""},
		"never takes it":       {1000, away, 20, 1, "the hub did not take the card"},
		"its link has gone":    {1000, rpc.ErrClosed, 1, 0, "the hub did not take the card"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()
				hub, lines, withdrawn := &hubStub{fails: tc.fails, err: tc.err}, 0, 0
				if tc.why != "" {
					withdrawn = 1
				}
				res, why, again := AskHub(ctx, hub, func(string, ...any) { lines++ }, proto.Interaction{ID: "ix", Kind: proto.IxPermission}, "", "", true, true)
				if hub.calls != tc.calls || lines != tc.out || why != tc.why || again || (res.Allow != nil) != (why == "") || len(hub.withdrawn) != withdrawn {
					t.Fatalf("asked %d times, %d lines: %+v, %q, again %v, withdrawn %v", hub.calls, lines, res, why, again, hub.withdrawn)
				}
			})
		})
	}
}

type codexSaidNo struct{}

func (codexSaidNo) Error() string { return "no active turn to steer" }
func (codexSaidNo) RPCCode() int  { return -32600 }

// What the owner wrote goes into the running turn, there a second time when Codex does not answer, and is a message only when it
// is known not to be in the conversation. What a rule says is never a message, and nothing is read for it.
func TestTellTurnNeitherLosesNorRepeatsInATurnOfItsOwn(t *testing.T) {
	const words = `Use "the other" <folder> & 另一个。` // i18n-ignore: what somebody wrote
	silent := context.DeadlineExceeded
	turn := func(id, status, said string) map[string]any {
		return map[string]any{"id": id, "status": status, "items": []any{map[string]any{"text": said}}}
	}
	over := []error{silent, codexSaidNo{}}
	for name, tc := range map[string]struct {
		steers         []error          // what comes of each turn/steer
		turns          []map[string]any // what Codex lists; nil when it does not answer either
		rule, noTurn   bool
		unsaid, failed bool
	}{
		"taken":                               {steers: []error{nil}},
		"the turn is over":                    {steers: []error{codexSaidNo{}}, turns: []map[string]any{turn("turn-7", "completed", "")}, unsaid: true, failed: true},
		"over, and nothing lists it":          {steers: []error{codexSaidNo{}}, unsaid: true, failed: true},
		"over, two refusals in one wording":   {steers: []error{codexSaidNo{}}, turns: []map[string]any{turn("turn-7", "completed", words)}, unsaid: true, failed: true},
		"stopped before they came":            {steers: []error{codexSaidNo{}}, turns: []map[string]any{turn("turn-7", "interrupted", "")}, failed: true},
		"stopped, and its items are left out": {steers: []error{codexSaidNo{}}, turns: []map[string]any{{"id": "turn-7", "status": "interrupted"}}, failed: true},
		"Codex takes no words in this turn":   {steers: []error{codexSaidNo{}}, turns: []map[string]any{turn("turn-7", "inProgress", "")}, unsaid: true, failed: true},
		"a rule's, the turn is over":          {steers: []error{codexSaidNo{}}, rule: true, failed: true},
		"no answer, then taken":               {steers: []error{silent, nil}},
		"no answer, and they are there":       {steers: over, turns: []map[string]any{turn("turn-8", "inProgress", ""), turn("turn-7", "completed", words)}, failed: true},
		"over without them":                   {steers: over, turns: []map[string]any{turn("turn-7", "completed", "something else")}, unsaid: true, failed: true},
		"only an earlier turn has the words":  {steers: over, turns: []map[string]any{turn("turn-7", "completed", ""), turn("turn-6", "completed", words)}, unsaid: true, failed: true},
		"the owner stopped the turn":          {steers: over, turns: []map[string]any{turn("turn-7", "interrupted", "")}, failed: true},
		"the turn still runs without them":    {steers: []error{silent, silent}, turns: []map[string]any{turn("turn-7", "inProgress", "")}, failed: true},
		"Codex lists no such turn":            {steers: over, turns: []map[string]any{}, failed: true},
		"nothing answers any more":            {steers: []error{silent, silent}, failed: true},
		"a rule's, no answer":                 {steers: []error{silent, silent}, rule: true, failed: true},
		"the request names no turn":           {noTurn: true, unsaid: true, failed: true},
	} {
		t.Run(name, func(t *testing.T) {
			steers := tc.steers
			r := RemoteRequest{Request: Request{ThreadID: "thread-1", TurnID: "turn-7"}}
			if tc.noTurn {
				r.TurnID = ""
			}
			unsaid, err := TellTurn(t.Context(), func(_ context.Context, method string, params, result any) error {
				if method == "thread/turns/list" && !tc.rule {
					if tc.turns == nil {
						return silent
					}
					raw, _ := json.Marshal(map[string]any{"data": tc.turns})
					return json.Unmarshal(raw, result)
				}
				if raw := string(marshalJSON(params)); method != "turn/steer" || !strings.Contains(raw, string(marshalJSON(words))) || !strings.Contains(raw, "turn-7") ||
					strings.Contains(raw, `"clientUserMessageId":"`+prompts.RefusalID) != tc.rule {
					t.Fatalf("%s %s", method, raw)
				}
				err := steers[0]
				steers = steers[1:]
				return err
			}, r, words, !tc.rule)
			if unsaid != tc.unsaid || (err != nil) != tc.failed || len(steers) != 0 {
				t.Fatalf("unsaid %v, %v, %d steers left", unsaid, err, len(steers))
			}
		})
	}
}

// Whose words a refusal has: the owner's stay theirs, a rule's, a supervisor's and a cancelled task's are Persona's.
func TestRefusalWordsNameWhoRefused(t *testing.T) {
	no := false
	for name, tc := range map[string]struct {
		res    proto.Resolution
		owners bool
	}{
		"the owner":        {proto.Resolution{Allow: &no, Message: "Not here."}, true},
		"a rule":           {proto.Resolution{Allow: &no, Message: "Not here.", Reason: "readonly_write"}, false},
		"a supervisor":     {proto.Resolution{Allow: &no, Message: "Not here.", Reason: "Out of scope.", AnsweredBy: proto.AnsweredByAssistant}, false},
		"a cancelled task": {proto.Resolution{Allow: &no, Message: "Not here.", AnsweredBy: proto.AnsweredByAssistant}, false},
	} {
		text, owners := RefusalWords(tc.res)
		if shown := strings.Contains(string(marshalJSON(RefusalSteer("t", "u", "i", tc.res))), `"clientUserMessageId":"`+prompts.RefusalID); owners != tc.owners || shown == tc.owners || !strings.Contains(text, "Not here.") {
			t.Errorf("%s: %q, the owner's %v, shown as Persona's %v", name, text, owners, shown)
		}
	}
}
