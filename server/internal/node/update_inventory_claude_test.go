package node

import (
	"strings"
	"testing"
)

func TestUpdateClaudeBackgroundEventWithoutListKeepsActiveWork(t *testing.T) {
	n := assistantNode(t)
	p := &assistantProc{id: "11111111-2222-3333-4444-555555555555"}
	stream := strings.NewReader("{\"type\":\"system\",\"subtype\":\"background_tasks_changed\",\"tasks\":[{\"description\":\"synthetic work\"}]}\n" +
		"{\"type\":\"system\",\"subtype\":\"background_tasks_changed\"}\n")
	n.readAssistant(p, stream)
	if _, _, err := p.observedUpdateTasks(); err == nil {
		t.Fatal("omitted event list became complete empty evidence")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.tasks) != 1 {
		t.Fatal("omitted event list erased active work")
	}
}
