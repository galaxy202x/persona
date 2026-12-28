//go:build !assistant_shard || assistant_tools_prompts

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// moduleTools are the tools their own packages register (#44874), in the order the assistant lists them.
var moduleTools = []string{"schedule_followup", "schedule_routine", "schedule_state_set", "schedule_run_quiet", "delete_routine",
	"list_followups", "cancel_followup", "machines_list", "machine_redeploy", "model_profiles_list", "model_profile_get",
	"model_profile_switch", "model_profile_rollback", "model_profile_capture", "model_profile_deactivate", "model_profile_clear", "model_probe", "launcher_import", "repositories_list", "repository_get", "repository_add", "view_show", "view_update", "view_get", "page"}

var nextRunRe = regexp.MustCompile(`next \d{2}-\d{2} \d{2}:\d{2} [A-Z][a-z]{2}`) // clock-dependent next run, pinned to a placeholder
// dispatchOrderHarness is a conversation in state, "+" joining several: what each check before a tool reads.
func dispatchOrderHarness(t *testing.T, state string) (*dispatchPolicyHarness, *memStore, context.Context, string) {
	t.Helper()
	st, ctx := &memStore{}, t.Context()
	mustDo(t, st.PutSetting(ctx, meetingbook.WriterSettingKey, meetingbook.WriterSetting{Mode: meetingbook.WriterCandidate}))
	d := newDispatchPolicyHarnessOn(t, st)
	self := d.sideID
	d.s.originSet(ctx, "server", self, OriginUser, "", "")
	for part := range strings.SplitSeq(state, "+") {
		switch part {
		case "deleted":
			mustDo(t, st.PutSetting(ctx, deletedConversationsKey, map[string]deletedConversation{runtimeListID("server", self): {}}))
			d.s.refreshDurableConversationDeletion(ctx, "server", self, deletedConversation{})
		case "hidden":
			deny, _ := json.Marshal(moduleTools)
			if w := serveAs(d.s, roleFull, "PUT", assistantwire.ToolVisibilityRoute, `{"tool_visibility":{"roles":{"ordinary":{"denylist":`+string(deny)+`}}}}`); w.Code != 200 {
				t.Fatal(w.Body)
			}
		case "inbox":
			d.s.originSet(ctx, "server", self, OriginInbox, "lark:f1:100", "")
		case "unknown": // the origin book cannot be read
			d.s.origins.mu.Lock()
			d.s.origins.loaded, d.s.origins.m = false, nil
			d.s.origins.mu.Unlock()
			st.FailKey(originsKey, errors.New("unavailable"))
		case "outward":
			ctx = withOutwardReader(ctx)
		case "meeting":
			_, err := d.s.meetingHooks().TurnSent(ctx, "server", self, "rec", true)
			mustDo(t, err)
			d.s.meetingHooks().TurnStarted("server", self, true)
		case "policy":
			self = d.patrolID
			d.putPolicy(t, &DispatchPolicy{Rules: []DispatchRule{{ConversationClass: dispatchClassScheduled, Deny: []string{dispatchActionTaskPlan}, Message: "Write the finding into the matching leader's requirement-pool file instead."}}})
		case "compact": // the main conversation's
			self = d.mainID
			setSettings(t, d.s, func(v *Settings) { v.ToolSurface = assistantwire.ToolSurfaceCompact })
		}
	}
	return d, st, ctx, self
}

// TestModuleToolsKeepTheirCheckOrder pins what a module's tool answers in each state through the node's entry (mcp),
// the model's (tool) and the hub's own (run), which skips the checks of the other two: which check answers first, in
// its words, that a refused call writes and asks nothing, and that the rest reach the tool. The golden was written by
// the central switch, before the tools moved (#44874).
func TestModuleToolsKeepTheirCheckOrder(t *testing.T) {
	var out strings.Builder
	reached := map[string]string{}
	for _, state := range []string{"open", "deleted", "hidden", "inbox", "meeting", "policy", "outward", "unknown", "unknown+policy", "policy+meeting", "inbox+meeting", "hidden+inbox", "deleted+hidden"} {
		for _, entry := range []string{"run", "tool", "mcp"} {
			d, st, base, self := dispatchOrderHarness(t, state)
			answers, order := map[string][]string{}, []string{}
			for _, name := range moduleTools {
				wait := 10 * time.Second
				if name == "model_profile_deactivate" || name == "model_profile_clear" {
					wait = 300 * time.Millisecond // reached, they ask on the phone; nobody answers
				}
				ctx, cancel := context.WithTimeout(base, wait)
				before := st.Puts()
				text, failed := callModuleTool(ctx, d.s, entry, self, name, `{}`)
				cancel()
				answer := nextRunRe.ReplaceAllString(fmt.Sprintf("%v %s", failed, strings.ReplaceAll(oneLine(text), name, "<tool>")), "next <time>")
				if state == "open" && entry == "run" {
					reached[name] = answer
					fmt.Fprintf(&out, "%s: %s\n", name, answer)
					continue
				}
				if answer == reached[name] {
					answer = "reaches the tool"
				} else if n, asked := st.Puts()-before, len(d.s.pendingQuestions()); n != 0 || asked != 0 {
					t.Errorf("%s %s %s was refused after %d writes and %d questions", state, entry, name, n, asked)
				}
				if answers[answer] == nil {
					order = append(order, answer)
				}
				answers[answer] = append(answers[answer], name)
			}
			for _, answer := range order {
				fmt.Fprintf(&out, "\n%s, %s: %s\n  %s\n", state, entry, answer, strings.Join(answers[answer], " "))
			}
		}
	}
	golden(t, "module_tools_order", out.String())
}

// callModuleTool calls name for conversation self through entry; the text is the answer or the error.
func callModuleTool(ctx context.Context, s *Service, entry, self, name, args string) (string, bool) {
	switch entry {
	case "mcp":
		r := s.mcpCallWithOrigin(ctx, "server", self, name, json.RawMessage(args), true, "")
		return toolText(r), r.IsError
	case "tool":
		r := s.Tool(ctx, ToolCall{MachineID: "server", SessionID: self, Name: name, Arguments: json.RawMessage(args)})
		return toolText(r), r.IsError
	}
	text, err := s.runTool(ctx, "server", self, name, json.RawMessage(args))
	if err != nil {
		return err.Error(), true
	}
	return text, false
}

// What a call carries reaches the module's tool: whose conversation it is, that it is not the owner's, and the compact
// surface's one schedule tool, which may be let schedule no follow-up.
func TestModuleToolsReadTheirCaller(t *testing.T) {
	for _, entry := range []string{"run", "tool", "mcp"} {
		for _, outward := range []bool{false, true} {
			d, _, ctx, self := dispatchOrderHarness(t, map[bool]string{false: "open", true: "outward"}[outward])
			if text, failed := callModuleTool(ctx, d.s, entry, self, "schedule_followup", `{"title":"check","prompt":"look again","at":"30m"}`); failed {
				t.Fatalf("%s: %s", entry, text)
			}
			sc := d.s.schedule().LoadSchedule(ctx)
			sc.Mu.Lock()
			task := sc.Tasks[len(sc.Tasks)-1]
			sc.Mu.Unlock()
			if task.Title != "check" || task.SessionID != self || task.Visitor != outward {
				t.Errorf("%s, outward %v: task %+v", entry, outward, task)
			}
		}
		d, _, ctx, self := dispatchOrderHarness(t, "compact")
		if text, _ := callModuleTool(ctx, d.s, entry, self, "schedule_routine", `{"at":"30m"}`); text != "prompt is required" {
			t.Errorf("%s: the compact schedule tool did not schedule a follow-up: %s", entry, text)
		}
		if w := serveAs(d.s, roleFull, "PUT", assistantwire.ToolVisibilityRoute, `{"tool_visibility":{"roles":{"main":{"denylist":["schedule_followup"]}}}}`); w.Code != 200 {
			t.Fatal(w.Body)
		}
		if text, failed := callModuleTool(ctx, d.s, entry, self, "schedule_routine", `{"at":"30m"}`); !failed || text == "prompt is required" {
			t.Errorf("%s: a hidden follow-up was scheduled: %s", entry, text)
		}
	}
}

// The tools keep their places in the assistant's list: schedule, machines, then models, repositories and views, each run
// after the same neighbour, before the kernel and without one; and no optional module may take one of their names.
func TestModuleToolsKeepTheirPlaceInTheList(t *testing.T) {
	d, _, ctx, _ := dispatchOrderHarness(t, "open")
	for _, s := range []*Service{d.s, withKnowledge(&Service{})} {
		names := guardNamesOf(s.Tools(ctx))
		for before, run := range map[string][]string{"supervision_finish": moduleTools[:7], "save_place": moduleTools[7:9], "skill_import": moduleTools[9:]} {
			at := slices.Index(names, before) + 1
			if at == 0 || !slices.Equal(names[at:at+len(run)], run) {
				t.Errorf("after %s the list has %v, want %v", before, names[at:at+len(run)], run)
			}
		}
	}
	reserved := reservedCoreToolNames()
	for _, name := range moduleTools {
		if !reserved[name] {
			t.Errorf("%s may be taken by an optional module", name)
		}
	}
}
