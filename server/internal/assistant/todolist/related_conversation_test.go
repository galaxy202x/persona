package todolist

import "testing"

func TestRelatedConversationIDs(t *testing.T) {
	type row struct {
		id, origin, convID, supervisor, directionID, effectiveDirectionID, partOf string
	}
	fields := func(r row) (string, string, string, string, string, string, string) {
		return r.id, r.origin, r.convID, r.supervisor, r.directionID, r.effectiveDirectionID, r.partOf
	}
	rows := []row{
		{id: "t_origin", origin: "conv_a"},
		{id: "t_conv", convID: "conv_a"},
		{id: "t_sup", supervisor: "conv_a"},
		{id: "t_dir", origin: "main", directionID: "conv_a"},
		{id: "t_eff_dir", origin: "main", supervisor: "main", effectiveDirectionID: "conv_a"},
		{id: "t_multi", origin: "conv_a", convID: "conv_a", supervisor: "conv_a", directionID: "conv_a", effectiveDirectionID: "conv_a"},
		{id: "t_child", origin: "other", partOf: "t_origin"},
		{id: "t_same_dir_child", origin: "other", effectiveDirectionID: "conv_a", partOf: "t_origin"},
		{id: "t_cross_eff_dir_child", origin: "other", effectiveDirectionID: "conv_b", partOf: "t_origin"},
		{id: "t_cross_explicit_dir_child", origin: "other", directionID: "conv_b", partOf: "t_origin"},
		{id: "t_unowned_parent"},
		{id: "t_owned_child", origin: "conv_a", partOf: "t_unowned_parent"},
		{id: "t_eff_dir_parent", effectiveDirectionID: "conv_b"},
		{id: "t_eff_dir_parent_child", origin: "conv_a", partOf: "t_eff_dir_parent"},
		{id: "t_other_parent", origin: "conv_b"},
		{id: "t_other_child", origin: "conv_a", partOf: "t_other_parent"},
		{id: "t_other", origin: "conv_b"},
		{id: "t_ext_sanitized", origin: "main"},
	}
	got := RelatedConversationIDs(rows, "conv_a", fields)
	wantPresent := []string{
		"t_origin", "t_conv", "t_sup", "t_dir", "t_eff_dir", "t_multi",
		"t_child", "t_same_dir_child", "t_unowned_parent", "t_owned_child",
		"t_eff_dir_parent_child", "t_other_child",
	}
	for _, want := range wantPresent {
		if !got[want] {
			t.Fatalf("RelatedConversationIDs missing %s: %+v", want, got)
		}
	}
	if len(got) != len(wantPresent) {
		t.Fatalf("RelatedConversationIDs count = %d, want %d: %+v", len(got), len(wantPresent), got)
	}
	for _, unwant := range []string{
		"t_cross_eff_dir_child", "t_cross_explicit_dir_child",
		"t_eff_dir_parent", "t_other_parent", "t_other", "t_ext_sanitized",
	} {
		if got[unwant] {
			t.Fatalf("RelatedConversationIDs leaked unrelated todo %s: %+v", unwant, got)
		}
	}
	if empty := RelatedConversationIDs(rows, "", fields); len(empty) != 0 {
		t.Fatalf("RelatedConversationIDs empty sid = %+v, want empty", empty)
	}
}

func TestRelatedConversationIDsOrdinaryChatSameDirectionSubtask(t *testing.T) {
	type row struct {
		id, origin, convID, supervisor, directionID, effectiveDirectionID, partOf string
	}
	fields := func(r row) (string, string, string, string, string, string, string) {
		return r.id, r.origin, r.convID, r.supervisor, r.directionID, r.effectiveDirectionID, r.partOf
	}
	rows := []row{
		{id: "p_chat_dir_a", convID: "conv_c", effectiveDirectionID: "dir_a"},
		{id: "c_same_dir_a", partOf: "p_chat_dir_a", effectiveDirectionID: "dir_a"},
		{id: "c_no_dir", partOf: "p_chat_dir_a"},
		{id: "c_cross_dir_b", partOf: "p_chat_dir_a", effectiveDirectionID: "dir_b"},
		{id: "t_dir_b_marker", effectiveDirectionID: "dir_b"},
		{id: "p_origin_dir_b_moved_a", origin: "dir_b", effectiveDirectionID: "dir_a"},
		{id: "c_moved_a_child", partOf: "p_origin_dir_b_moved_a", effectiveDirectionID: "dir_a"},
	}

	gotChat := RelatedConversationIDs(rows, "conv_c", fields)
	for _, want := range []string{"p_chat_dir_a", "c_same_dir_a", "c_no_dir"} {
		if !gotChat[want] {
			t.Fatalf("ordinary chat query missing %s: %+v", want, gotChat)
		}
	}
	if gotChat["c_cross_dir_b"] {
		t.Fatalf("ordinary chat query leaked cross-direction child: %+v", gotChat)
	}

	gotDirB := RelatedConversationIDs(rows, "dir_b", fields)
	for _, want := range []string{"c_cross_dir_b", "t_dir_b_marker", "p_origin_dir_b_moved_a"} {
		if !gotDirB[want] {
			t.Fatalf("direction query missing %s: %+v", want, gotDirB)
		}
	}
	if gotDirB["c_moved_a_child"] {
		t.Fatalf("direction query leaked child belonging to dir_a via parent origin: %+v", gotDirB)
	}
}
