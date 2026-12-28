package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMCPConformance(t *testing.T) {
	var spec wire.Manifest
	if err := json.Unmarshal(manifest, &spec); err != nil || spec.Node != nil || spec.Runtime == nil || !spec.Runtime.HTTP {
		t.Fatalf("provider manifest: %v", err)
	}
	exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program()))
}

func TestWrongContribution(t *testing.T) {
	a := &app{}
	params := wire.MCPToolCallParams{Contribution: "wrong", Args: wire.MCPToolArguments(`{}`)}
	raw, _ := json.Marshal(params)
	_, err := a.callMCP(context.Background(), raw)
	var coded *ext.Error
	if !errors.As(err, &coded) || coded.Code != wire.ErrorCodeNoContribution {
		t.Fatalf("err=%v", err)
	}
}

func TestRejectsBothPathAndBase64(t *testing.T) {
	a := &app{}
	args := transcribeArgs{Path: "/tmp/a.wav", AudioBase64: "AAAA"}
	rawArgs, _ := json.Marshal(args)
	params := wire.MCPToolCallParams{Contribution: toolName, Args: wire.MCPToolArguments(rawArgs)}
	raw, _ := json.Marshal(params)
	_, err := a.callMCP(context.Background(), raw)
	var coded *ext.Error
	if !errors.As(err, &coded) || coded.Code != "invalid_params" {
		t.Fatalf("err=%v", err)
	}
}

func TestLearnMCPWriteFlow(t *testing.T) {
	dir := t.TempDir()
	a := &app{dataDir: dir}
	args, _ := json.Marshal(learnArgs{Input: "acme billing api", Output: "acme.billing_api"})

	// describe returns a non-blank approval summary.
	descRaw, _ := json.Marshal(wire.MCPToolCallParams{Contribution: learnToolName, Args: wire.MCPToolArguments(args)})
	desc, err := a.describeLearn(context.Background(), descRaw)
	if err != nil {
		t.Fatal(err)
	}
	if s, ok := desc.(wire.MCPToolDescribeResult); !ok || s.Summary == "" {
		t.Fatalf("describe=%+v", desc)
	}

	// do performs the write once after approval.
	doRaw, _ := json.Marshal(wire.MCPToolDoParams{
		Contribution: learnToolName,
		Args:         wire.MCPToolArguments(args),
		RequestID:    "req-1",
	})
	out, err := a.doLearn(context.Background(), doRaw)
	if err != nil {
		t.Fatal(err)
	}
	result, ok := out.(wire.MCPToolCallResult)
	if !ok || !strings.Contains(result.Text, `"entry_count":1`) {
		t.Fatalf("do result=%+v", out)
	}

	// call routes the same tool (the hub only calls it for read tools in
	// production; the shared handler must still validate).
	callRaw, _ := json.Marshal(wire.MCPToolCallParams{Contribution: learnToolName, Args: wire.MCPToolArguments(args)})
	out2, err := a.callMCP(context.Background(), callRaw)
	if err != nil {
		t.Fatal(err)
	}
	result2, _ := out2.(wire.MCPToolCallResult)
	if !strings.Contains(result2.Text, `"updated":true`) {
		t.Fatalf("second learn should update: %s", result2.Text)
	}

	// Persisted file exists and reloads with the rule.
	v, err := LoadVocabulary(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := v.Apply("acme billing api"); got != "acme.billing_api" {
		t.Fatalf("learned rule not active: %q", got)
	}
}

func TestLearnRejectsMissingArgs(t *testing.T) {
	a := &app{dataDir: t.TempDir()}
	raw, _ := json.Marshal(wire.MCPToolCallParams{Contribution: learnToolName, Args: wire.MCPToolArguments(`{"input":"x"}`)})
	_, err := a.callMCP(context.Background(), raw)
	var coded *ext.Error
	if !errors.As(err, &coded) || coded.Code != "invalid_params" {
		t.Fatalf("err=%v", err)
	}
}
