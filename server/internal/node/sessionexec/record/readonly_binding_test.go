package record

import "testing"

func TestMergeReadonlyBinding(t *testing.T) {
	runtimeID := ""
	sandbox := false
	MergeReadonlyBinding(&runtimeID, &sandbox, "reviewbot", false)
	if runtimeID != "reviewbot" || sandbox {
		t.Fatalf("first binding = %q/%v", runtimeID, sandbox)
	}
	MergeReadonlyBinding(&runtimeID, &sandbox, "agy", true)
	if runtimeID != "reviewbot" || sandbox {
		t.Fatalf("different identity or false evidence changed binding: %q/%v", runtimeID, sandbox)
	}
	for _, tt := range []struct {
		name            string
		first, incoming bool
		want            bool
	}{
		{name: "false then true stays false", first: false, incoming: true, want: false},
		{name: "true then false becomes false", first: true, incoming: false, want: false},
		{name: "true then true stays true", first: true, incoming: true, want: true},
		{name: "false then false stays false", first: false, incoming: false, want: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id := "reviewbot"
			sb := tt.first
			MergeReadonlyBinding(&id, &sb, "reviewbot", tt.incoming)
			if sb != tt.want {
				t.Fatalf("sandbox = %v, want %v", sb, tt.want)
			}
		})
	}
	MergeReadonlyBinding(&runtimeID, nil, "ignored", true)
}

func TestPreserveReadonlyBinding(t *testing.T) {
	dispatch := false
	runtimeID := ""
	sandbox := false
	PreserveReadonlyBinding(&dispatch, &runtimeID, &sandbox, true, "ext-ro", true)
	if !dispatch || runtimeID != "ext-ro" || !sandbox {
		t.Fatalf("old binding not preserved: %v %q %v", dispatch, runtimeID, sandbox)
	}

	dispatch, runtimeID, sandbox = false, "other-ro", true
	PreserveReadonlyBinding(&dispatch, &runtimeID, &sandbox, false, "ext-ro", false)
	if runtimeID != "ext-ro" || sandbox {
		t.Fatalf("old runtime/sandbox must win: %q %v", runtimeID, sandbox)
	}

	dispatch, runtimeID, sandbox = false, "ext-ro", true
	PreserveReadonlyBinding(&dispatch, &runtimeID, &sandbox, false, "ext-ro", false)
	if sandbox {
		t.Fatal("sandbox evidence must be an intersection")
	}

	dispatch, runtimeID, sandbox = false, "", false
	PreserveReadonlyBinding(&dispatch, &runtimeID, &sandbox, true, "", false)
	if !dispatch || runtimeID != "" {
		t.Fatalf("dispatch-only old mark must survive: %v %q", dispatch, runtimeID)
	}
}
