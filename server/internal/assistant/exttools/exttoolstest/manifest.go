package exttoolstest

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// MCPManifest declares the test tools shared by installed and development packages.
func MCPManifest(platform string) string {
	return fmt.Sprintf(`{
  "manifest_version": 1,
  "id": "mcptest",
  "name": "MCP Tools Test",
  "version": "1.0.0",
  "engines": {"plugin_protocol": 1},
  "activation_events": ["on_call"],
  "runtime": {"command": {%q: "mcptest"}},
  "configuration": {"type": "object", "properties": {"note": {"type": "string"}}},
  "contributes": {"mcp_tools": [
    {"id": "mcptest_find", "description": "Find a thing.", "access": "read",
     "input_schema": {"type": "object", "properties": {"query": {"type": "string"}}, "required": ["query"]}},
    {"id": "mcptest_shared", "description": "A shared read tool.", "access": "read", "agents": true,
     "input_schema": {"type": "object", "properties": {}}},
    {"id": "mcptest_err", "description": "Always fails.", "access": "read",
     "input_schema": {"type": "object", "properties": {}}},
    {"id": "mcptest_timeoutcode", "description": "Fails with a program timeout code.", "access": "read",
     "input_schema": {"type": "object", "properties": {}}},
    {"id": "mcptest_slow", "description": "Answers slowly, for the timeout mapping.", "access": "read",
     "input_schema": {"type": "object", "properties": {}}},
    {"id": "mcptest_manage", "description": "Query items or change their state.", "access": "mixed", "agents": true,
     "input_schema": {"type":"object","properties":{"action":{"type":"string"}}}},
    {"id": "mcptest_save", "description": "Save a thing (write).", "access": "write", "agents": true,
     "input_schema": {"type": "object", "properties": {"title": {"type": "string"}}, "required": ["title"]}},
    {"id": "mcptest_bad", "description": "A write whose description fails.", "access": "write",
     "input_schema": {"type": "object", "properties": {}}}
  ]}
}`, platform)
}

// WriteMCPLauncher makes the test binary serve the mcptest program. Empty
// paths turn off the corresponding fixture logs.
func WriteMCPLauncher(t testing.TB, dir, callLog, doLog, doCtxLog string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launcher := fmt.Sprintf("#!/bin/sh\nMCP_TOOLS_FIXTURE_LOG=%q MCP_TOOLS_DO_LOG=%q MCP_TOOLS_DO_CTX_LOG=%q PERSONA_TEST_PLUGIN=mcptools exec %q \"$@\"\n", callLog, doLog, doCtxLog, self)
	if err := os.WriteFile(filepath.Join(dir, "mcptest"), []byte(launcher), 0o755); err != nil {
		t.Fatal(err)
	}
}
