package devices

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestAssistantSendVariantsSanitizeContentTaint(t *testing.T) {
	d := newTestDevices(t)
	n := &testNode{info: &proto.NodeInfo{Version: "test", Protocol: nodeproto.Version, Capabilities: nodeproto.Announced}}
	connectedMachine(t, d, "box", n)
	taintObj := `{"source_class":"inbox","origin":"inbox:9","hops":1,"session_scoped":true}`

	for _, method := range []string{
		assistantwire.DeviceAssistantAnswerAgain,
		assistantwire.DeviceAssistantResumeTurn,
	} {
		t.Run(method+"/unattested_call_stripped", func(t *testing.T) {
			for _, caller := range []*devicewire.Caller{
				{Kind: devicewire.CallerKindSystem},
				{Kind: devicewire.CallerKindDevice},
				nil,
			} {
				if _, err := d.Call(t.Context(), devicewire.NodeCall{
					MachineID:            "box",
					Method:               method,
					Caller:               caller,
					ContentTaintAttested: false,
					Params: json.RawMessage(`{"session_id":"s-tainted","text":"hi","clear_content_taint":true,` +
						`"CLEAR_CONTENT_TAINT":true,"content_taint":` + taintObj + `,"CONTENT_TAINT":` + taintObj + `}`),
				}); err != nil {
					t.Fatalf("unattested %s Call: %v", method, err)
				}
			}

			calls := n.seen(method + " ")
			if len(calls) < 3 {
				t.Fatalf("expected at least 3 %s calls, got %d: %v", method, len(calls), calls)
			}
			for _, rawCall := range calls[len(calls)-3:] {
				payload := strings.TrimPrefix(rawCall, method+" ")
				var decoded struct {
					SessionID         string              `json:"session_id"`
					ContentTaint      *proto.ContentTaint `json:"content_taint"`
					ClearContentTaint bool                `json:"clear_content_taint"`
				}
				if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
					t.Fatalf("unmarshal %s: %v", payload, err)
				}
				if decoded.SessionID != "s-tainted" {
					t.Fatalf("session_id altered: %s", payload)
				}
				if decoded.ContentTaint != nil || decoded.ClearContentTaint {
					t.Fatalf("unattested %s leaked taint/clear fields to node: %s", method, payload)
				}
			}
		})

		t.Run(method+"/attested_call_strips_case_variants", func(t *testing.T) {
			if _, err := d.Call(t.Context(), devicewire.NodeCall{
				MachineID:            "box",
				Method:               method,
				Caller:               &devicewire.Caller{Kind: devicewire.CallerKindSystem},
				ContentTaintAttested: true,
				Params: json.RawMessage(`{"session_id":"s-attested","clear_content_taint":true,` +
					`"CLEAR_CONTENT_TAINT":false,"CONTENT_TAINT":` + taintObj + `}`),
			}); err != nil {
				t.Fatalf("attested %s Call: %v", method, err)
			}

			calls := n.seen(method + " ")
			payload := strings.TrimPrefix(calls[len(calls)-1], method+" ")
			var fields map[string]json.RawMessage
			if err := json.Unmarshal([]byte(payload), &fields); err != nil {
				t.Fatalf("unmarshal %s: %v", payload, err)
			}
			for k := range fields {
				if (strings.EqualFold(k, proto.ParamContentTaint) && k != proto.ParamContentTaint) ||
					(strings.EqualFold(k, proto.ParamClearContentTaint) && k != proto.ParamClearContentTaint) {
					t.Fatalf("attested %s kept non-canonical key %q: %s", method, k, payload)
				}
			}
			if _, ok := fields[proto.ParamClearContentTaint]; !ok {
				t.Fatalf("attested %s dropped canonical clear_content_taint: %s", method, payload)
			}
			if _, ok := fields[proto.ParamContentTaint]; ok {
				t.Fatalf("attested %s unexpectedly had canonical content_taint: %s", method, payload)
			}
		})
	}

	t.Run("session.send_unseen/callnode_strips_case_variants", func(t *testing.T) {
		if _, err := d.CallNode(t.Context(), "box", proto.MethodSessionSendUnseen, json.RawMessage(
			`{"session_id":"s-unseen","text":"retry","CLEAR_CONTENT_TAINT":true,"CONTENT_TAINT":`+taintObj+`}`,
		)); err != nil {
			t.Fatalf("CallNode session.send_unseen: %v", err)
		}
		calls := n.seen(proto.MethodSessionSendUnseen + " ")
		if len(calls) != 1 {
			t.Fatalf("expected 1 %s call, got %d", proto.MethodSessionSendUnseen, len(calls))
		}
		payload := strings.TrimPrefix(calls[0], proto.MethodSessionSendUnseen+" ")
		var decoded struct {
			ContentTaint      *proto.ContentTaint `json:"content_taint"`
			ClearContentTaint bool                `json:"clear_content_taint"`
		}
		if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
			t.Fatalf("unmarshal %s: %v", payload, err)
		}
		if decoded.ContentTaint != nil || decoded.ClearContentTaint {
			t.Fatalf("CallNode session.send_unseen leaked non-canonical taint/clear fields: %s", payload)
		}
	})
}

func TestRapidContentTaintMethodSanitization(t *testing.T) {
	taintMethods := []string{
		"session.start",
		devicewire.MethodStartWorkSession,
		devicewire.MethodStartBackendSession,
		devicewire.MethodResumeSessionOnce,
		"session.send",
		proto.MethodSessionSendUnseen,
		"session.send_once",
		"session.a2a.send",
		"session.a2a.wake",
		assistantwire.DeviceAssistantSend,
		assistantwire.DeviceAssistantAnswerAgain,
		assistantwire.DeviceAssistantResumeTurn,
	}
	taintKeys := []string{"content_taint", "CONTENT_TAINT", "Content_Taint", "content_Taint"}
	clearKeys := []string{"clear_content_taint", "CLEAR_CONTENT_TAINT", "Clear_Content_Taint", "clear_Content_taint"}
	taintVal := json.RawMessage(`{"source_class":"web","origin":"https://example.com","hops":1,"session_scoped":true}`)

	rapid.Check(t, func(rt *rapid.T) {
		method := rapid.SampledFrom(taintMethods).Draw(rt, "method")
		attested := rapid.Bool().Draw(rt, "attested")
		includeCanonicalTaint := rapid.Bool().Draw(rt, "canonical_taint")
		includeCanonicalClear := rapid.Bool().Draw(rt, "canonical_clear")
		variantTaintKey := rapid.SampledFrom(taintKeys[1:]).Draw(rt, "variant_taint_key")
		variantClearKey := rapid.SampledFrom(clearKeys[1:]).Draw(rt, "variant_clear_key")
		includeVariantTaint := rapid.Bool().Draw(rt, "include_variant_taint")
		includeVariantClear := rapid.Bool().Draw(rt, "include_variant_clear")

		in := map[string]json.RawMessage{
			"session_id": json.RawMessage(`"sess-1"`),
			"text":       json.RawMessage(`"hello"`),
		}
		if includeCanonicalTaint {
			in[proto.ParamContentTaint] = taintVal
		}
		if includeCanonicalClear {
			in[proto.ParamClearContentTaint] = json.RawMessage(`true`)
		}
		if includeVariantTaint {
			in[variantTaintKey] = taintVal
		}
		if includeVariantClear {
			in[variantClearKey] = json.RawMessage(`true`)
		}
		raw, err := json.Marshal(in)
		if err != nil {
			rt.Fatal(err)
		}

		out, err := sanitizeContentTaintParams(devicewire.NodeCall{
			Method:               method,
			ContentTaintAttested: attested,
		}, raw)
		if err != nil {
			rt.Fatalf("sanitizeContentTaintParams(%s): %v", method, err)
		}

		var fields map[string]json.RawMessage
		if err := json.Unmarshal(out, &fields); err != nil {
			rt.Fatalf("unmarshal output %s: %v", out, err)
		}
		if string(fields["session_id"]) != `"sess-1"` || string(fields["text"]) != `"hello"` {
			rt.Fatalf("method=%s altered unrelated fields: %s", method, out)
		}

		var asNode struct {
			ContentTaint      *proto.ContentTaint `json:"content_taint"`
			ClearContentTaint bool                `json:"clear_content_taint"`
		}
		if err := json.Unmarshal(out, &asNode); err != nil {
			rt.Fatalf("unmarshal as node %s: %v", out, err)
		}

		for k := range fields {
			if strings.EqualFold(k, proto.ParamContentTaint) && (!attested || k != proto.ParamContentTaint) {
				rt.Fatalf("method=%s attested=%v leaked taint key %q in %s", method, attested, k, out)
			}
			if strings.EqualFold(k, proto.ParamClearContentTaint) && (!attested || k != proto.ParamClearContentTaint) {
				rt.Fatalf("method=%s attested=%v leaked clear key %q in %s", method, attested, k, out)
			}
		}

		wantTaint := attested && includeCanonicalTaint
		wantClear := attested && includeCanonicalClear
		if (asNode.ContentTaint != nil) != wantTaint || asNode.ClearContentTaint != wantClear {
			rt.Fatalf("method=%s attested=%v got (taint=%v, clear=%v) want (%v, %v) in %s",
				method, attested, asNode.ContentTaint != nil, asNode.ClearContentTaint, wantTaint, wantClear, out)
		}
	})
}
