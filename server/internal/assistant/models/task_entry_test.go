package models

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestT3CodeClaudeTaskEntry(t *testing.T) {
	for name, entry := range map[string]TaskToolEntry{
		"claude shell launcher":   TaskEntry(StartAgent{Agent: "claude", Source: "zshrc"}, proto.EngineT3Code),
		"claude legacy launcher":  TaskEntry(StartAgent{Agent: "claude"}, proto.EngineT3Code),
		"claude runtime launcher": TaskEntry(StartAgent{Agent: "claude", Source: proto.EngineT3Code}, ""),
		"claude adopted":          AdoptedTaskEntry(proto.Session{Agent: "claude", Host: proto.EngineT3Code, SourceKind: proto.SourceRuntime}),
		"claude runtime":          AdoptedTaskEntry(proto.Session{Agent: "claude", SourceKind: proto.SourceRuntime, SourceInstanceID: proto.EngineT3Code}),
		"codex shell launcher":    TaskEntry(StartAgent{Agent: "codex", Source: "zshrc"}, proto.EngineT3Code),
		"codex legacy launcher":   TaskEntry(StartAgent{Agent: "codex"}, proto.EngineT3Code),
		"codex runtime launcher":  TaskEntry(StartAgent{Agent: "codex", Source: proto.EngineT3Code}, ""),
		"codex adopted":           AdoptedTaskEntry(proto.Session{Agent: "codex", Host: proto.EngineT3Code, SourceKind: proto.SourceRuntime}),
		"codex runtime":           AdoptedTaskEntry(proto.Session{Agent: "codex", SourceKind: proto.SourceRuntime, SourceInstanceID: proto.EngineT3Code}),
	} {
		if !entry.NeedsExecutable() || entry.UsesMCP() {
			t.Errorf("%s: got %v, want CLI", name, entry)
		}
	}
	for _, agent := range []string{"agy", "pi", "cursor", "opencode"} {
		if entry := AdoptedTaskEntry(proto.Session{Agent: agent, Host: proto.EngineT3Code, SourceKind: proto.SourceRuntime}); entry != (TaskToolEntry{}) {
			t.Errorf("%s: %v", agent, entry)
		}
	}
}

func TestT3CodeDefaultTaskEntry(t *testing.T) {
	m := assistantwire.Device{Engine: proto.EngineT3Code}
	for _, source := range []string{"", "zshrc", "path", "builtin", "persona"} {
		for _, agent := range []string{"claude", "codex", "agy", "pi"} {
			want := TaskToolEntry{cli: agent == "claude" || agent == "codex"}
			if got := TaskEntry(StartAgent{Agent: agent, Source: source}, TaskEntryHost(m, nil, false)); got != want {
				t.Errorf("default T3 %s/%s: got %v, want %v", agent, source, got, want)
			}
		}
	}
}

func TestT3CodeTaskEntryHostOverrides(t *testing.T) {
	m := assistantwire.Device{Engine: proto.EngineT3Code}
	if got := TaskEntryHost(m, nil, true); got != proto.EngineHerdr {
		t.Errorf("pane host = %q", got)
	}
	for _, host := range []string{proto.HostAgy, proto.EngineHerdr, proto.EnginePaseo, proto.EngineCindy} {
		if got := TaskEntryHost(m, map[string]any{"host": host}, false); got != host {
			t.Errorf("host %q became %q", host, got)
		}
	}
	if got := TaskEntry(StartAgent{Agent: "codex", Source: "zshrc"}, proto.EngineT3Code); got != (TaskToolEntry{cli: true}) {
		t.Errorf("explicit T3 Codex entry = %v", got)
	}
	if got := TaskEntry(StartAgent{Agent: "pi", Source: "zshrc"}, proto.EngineT3Code); got != (TaskToolEntry{}) {
		t.Errorf("explicit T3 Pi entry = %v", got)
	}
}
