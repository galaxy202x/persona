package supervisionpolicy

import "testing"

func TestOwnsTask(t *testing.T) {
	if !OwnsTask("conv-a", "conv-a", "", "", "", false) {
		t.Fatal("origin should own task without supervisor")
	}
	if OwnsTask("conv-a", "conv-a", "conv-b", "", "", false) {
		t.Fatal("origin must not own task after supervision moved to conv-b")
	}
	if !OwnsTask("conv-b", "conv-a", "conv-b", "", "", false) {
		t.Fatal("assigned supervisor should own task")
	}
	if !OwnsTask("lead-1", "", "", "lead-1", "", false) {
		t.Fatal("direction should own task with no origin/supervisor")
	}
	if OwnsTask("lead-1", "other", "", "lead-1", "", false) {
		t.Fatal("direction alone must not override another origin")
	}
	if !OwnsTask("conv-1", "", "", "", "conv-1", false) {
		t.Fatal("linked conversation should own unowned task")
	}
	if !OwnsTask("space-lead", "member-1", "", "", "", true) {
		t.Fatal("space governor should own task in its space")
	}
	if OwnsTask("conv-a", "", "", "", "", false) || OwnsTask("", "conv-a", "", "", "", false) {
		t.Fatal("unowned task or empty caller must not pass")
	}
}
