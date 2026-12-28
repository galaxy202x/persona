package prompts

import "testing"

// Tests that lived in the assistant root package although they test only this package's API (#33387).
// Their goldens stay with the assistant root package's other prompt fixtures; assistantGolden reads them there.

func TestGoldenReportLineMovedFromAssistantRoot(t *testing.T) {
	assistantGolden(t, "agent_report_line.system", RenderAgentReportLine(AgentReportLine{Max: 30}))
	assistantGolden(t, "agent_report_line.system_en", RenderAgentReportLine(AgentReportLine{Language: "English", Max: 60}))
	assistantGolden(t, "agent_report_line.user", RenderAgentReportLineInput(AgentReportLineInput{Task: "Migrate the database",
		Kind: "progress", Text: "Ran the **migration** script on staging:\n\n- 41 tables moved\n- `orders` needs a backfill"}))
}

func TestGoldenWorkspaceMentionMovedFromAssistantRoot(t *testing.T) {
	assistantGolden(t, "workspace_mention", RenderWorkspaceMention(WorkspaceMention{
		Title: "weather", Machine: "box", MachineName: "Work laptop", Cwd: "/code/weather", Branch: "main", Online: false,
		Projects: []WorkspaceProject{{Name: "Weather App", Slug: "weather-app", OneLine: "The weather app for iOS and Android"}},
		Sessions: []WorkspaceSession{
			{Title: "Fix login", Agent: "codex", Status: "working", When: "11-06 09:30", ID: "ios", Cwd: "/code/weather/ios"},
			{Title: "Old work", Agent: "claude", Status: "idle", When: "11-05 18:02", ID: "old"},
		},
	}))
}
