package formats

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRenderMergeForwardNestedTreeAndAttachments(t *testing.T) {
	items := []ForwardItem{
		NewForwardItem("om_root", "", "merge_forward", 1000, false, "user", "ou_owner", "{}"),
		// Out-of-order timestamps at depth 0 to verify chronological sort.
		NewForwardItem("om_sub1", "om_root", "merge_forward", 2000, false, "user", "ou_bob", "{}"),
		NewForwardItem("om_first", "om_root", "text", 1500, false, "user", "ou_alice", `{"text":"Top level first"}`),
		NewForwardItem("om_deleted", "om_root", "text", 1600, true, "user", "ou_alice", `{"text":"Should not appear"}`),
		// Depth 1 children under om_sub1.
		NewForwardItem("om_d1_img", "om_sub1", "image", 2100, false, "user", "ou_carol", `{"image_key":"img_nested_1"}`),
		NewForwardItem("om_sub2", "om_sub1", "merge_forward", 2200, false, "user", "ou_carol", "{}"),
		// Depth 2 children under om_sub2, including duplicate image key and file/audio/media/post attachments.
		NewForwardItem("om_d2_dup", "om_sub2", "image", 2300, false, "user", "ou_dave", `{"image_key":"img_nested_1"}`),
		NewForwardItem("om_d2_file", "om_sub2", "file", 2400, false, "user", "ou_dave", `{"file_key":"file_log_1","file_name":"error.log"}`),
		NewForwardItem("om_d2_audio", "om_sub2", "audio", 2500, false, "user", "ou_dave", `{"file_key":"file_audio_1"}`),
		NewForwardItem("om_d2_media", "om_sub2", "media", 2600, false, "user", "ou_dave", `{"file_key":"file_vid_1","file_name":"demo.mp4"}`),
		NewForwardItem("om_d2_post", "om_sub2", "post", 2700, false, "user", "ou_dave",
			`{"title":"Screenshot","content":[[{"tag":"text","text":"See below"},{"tag":"img","image_key":"img_post_1"}]]}`),
	}

	res := RenderMergeForward("om_root", items, func(item ForwardItem, _ int, nested bool) string {
		return item.MessageID() + ": " + FormatForwardBody(item, nested, "[image]")
	}, "(clipped)", "(empty)")

	if res.Truncated() {
		t.Fatalf("unexpected truncation: %s", res.Text())
	}
	wantLines := []string{
		"om_first: Top level first",
		"om_sub1: [nested forward]",
		"  om_d1_img: [image]",
		"  om_sub2: [nested forward]",
		"    om_d2_dup: [image]",
		"    om_d2_file: [file: error.log]",
		"    om_d2_audio: [audio]",
		"    om_d2_media: [video]",
		"    om_d2_post: Screenshot",
		"    See below",
	}
	if got := res.Text(); got != strings.Join(wantLines, "\n") {
		t.Fatalf("rendered tree mismatch:\ngot:\n%s\n\nwant:\n%s", got, strings.Join(wantLines, "\n"))
	}
	if strings.Contains(res.Text(), "Should not appear") {
		t.Fatalf("deleted message leaked: %s", res.Text())
	}

	atts := res.Attachments()
	type wantAtt struct{ primary, fallback, kind, key, name string }
	want := []wantAtt{
		{"om_root", "om_d1_img", "image", "img_nested_1", ""},
		{"om_root", "om_d2_file", "file", "file_log_1", "error.log"},
		{"om_root", "om_d2_audio", "file", "file_audio_1", "audio.opus"},
		{"om_root", "om_d2_media", "file", "file_vid_1", "demo.mp4"},
		{"om_root", "om_d2_post", "image", "img_post_1", ""},
	}
	if len(atts) != len(want) {
		t.Fatalf("attachments count = %d, want %d: %+v", len(atts), len(want), atts)
	}
	for i, w := range want {
		a := atts[i]
		if a.PrimaryMessageID() != w.primary || a.FallbackMessageID() != w.fallback ||
			a.Kind() != w.kind || a.Key() != w.key || a.Name() != w.name {
			t.Fatalf("attachment[%d] = (%q, %q, %q, %q, %q), want %+v",
				i, a.PrimaryMessageID(), a.FallbackMessageID(), a.Kind(), a.Key(), a.Name(), w)
		}
	}
}

func TestRenderMergeForwardBoundsDepthChildrenRunesAndCycles(t *testing.T) {
	t.Run("stops recursion beyond max depth 5", func(t *testing.T) {
		var items []ForwardItem
		parent := "om_root"
		for d := 0; d <= MaxMergeForwardDepth+2; d++ {
			id := fmt.Sprintf("om_lvl_%d", d)
			items = append(items, NewForwardItem(id, parent, "merge_forward", int64(d+1)*1000, false, "user", "ou_u", "{}"))
			parent = id
		}
		items = append(items, NewForwardItem("om_too_deep", parent, "text", 99000, false, "user", "ou_u", `{"text":"Too deep leaf"}`))
		res := RenderMergeForward("om_root", items, nil, "(clipped)", "(empty)")
		if !res.Truncated() {
			t.Fatalf("expected depth truncation")
		}
		if strings.Contains(res.Text(), "Too deep leaf") {
			t.Fatalf("depth limit exceeded: %s", res.Text())
		}
		if !strings.HasSuffix(res.Text(), "(clipped)") {
			t.Fatalf("expected clipped marker, got: %s", res.Text())
		}
	})

	t.Run("handles circular upper_message_id without infinite recursion", func(t *testing.T) {
		items := []ForwardItem{
			NewForwardItem("om_a", "om_root", "merge_forward", 1000, false, "user", "ou_u", "{}"),
			NewForwardItem("om_b", "om_a", "merge_forward", 2000, false, "user", "ou_u", "{}"),
			NewForwardItem("om_a", "om_b", "merge_forward", 3000, false, "user", "ou_u", "{}"),
		}
		res := RenderMergeForward("om_root", items, nil, "(clipped)", "(empty)")
		if res.Text() == "" {
			t.Fatalf("expected non-empty output")
		}
	})

	t.Run("caps total children at 50", func(t *testing.T) {
		var items []ForwardItem
		for i := 1; i <= 55; i++ {
			items = append(items, NewForwardItem(
				fmt.Sprintf("om_%02d", i), "om_root", "image", int64(i)*1000, false, "user", "ou_u",
				fmt.Sprintf(`{"image_key":"img_%02d"}`, i),
			))
		}
		res := RenderMergeForward("om_root", items, func(item ForwardItem, _ int, _ bool) string {
			return item.MessageID()
		}, "(clipped)", "(empty)")
		if !res.Truncated() {
			t.Fatalf("expected child-count truncation")
		}
		if len(res.Attachments()) != MaxMergeForwardChildren {
			t.Fatalf("attachments = %d, want %d", len(res.Attachments()), MaxMergeForwardChildren)
		}
		if strings.Contains(res.Text(), "om_51") || !strings.Contains(res.Text(), "om_50") {
			t.Fatalf("unexpected child boundary: %s", res.Text())
		}
	})

	t.Run("caps total length at 30000 runes including clipped line", func(t *testing.T) {
		chunk := strings.Repeat("测", 9000)
		items := []ForwardItem{
			NewForwardItem("om_1", "om_root", "text", 1000, false, "user", "ou_u", fmt.Sprintf(`{"text":%q}`, chunk)),
			NewForwardItem("om_2", "om_root", "text", 2000, false, "user", "ou_u", fmt.Sprintf(`{"text":%q}`, chunk)),
			NewForwardItem("om_3", "om_root", "text", 3000, false, "user", "ou_u", fmt.Sprintf(`{"text":%q}`, chunk)),
			NewForwardItem("om_4", "om_root", "text", 4000, false, "user", "ou_u", fmt.Sprintf(`{"text":%q}`, chunk)),
		}
		res := RenderMergeForward("om_root", items, nil, "(clipped)", "(empty)")
		if !res.Truncated() {
			t.Fatalf("expected rune truncation")
		}
		if got := utf8.RuneCountInString(res.Text()); got > MaxMergeForwardRunes {
			t.Fatalf("rune count = %d, exceeds %d", got, MaxMergeForwardRunes)
		}
		if !strings.HasSuffix(res.Text(), "(clipped)") {
			t.Fatalf("missing clipped marker")
		}
	})
}

func TestIsMissingForwardResourceCode(t *testing.T) {
	for _, code := range []int{400, 404, 234003} {
		if !IsMissingForwardResourceCode(code) {
			t.Fatalf("IsMissingForwardResourceCode(%d) = false, want true", code)
		}
	}
	for _, code := range []int{0, 200, 403, 500, 230002, 230099} {
		if IsMissingForwardResourceCode(code) {
			t.Fatalf("IsMissingForwardResourceCode(%d) = true, want false", code)
		}
	}
}

func TestExpandMergeForwardCardLinkComplementAndFallback(t *testing.T) {
	t.Run("fetches Format B then complements Format A card_link for interactive child", func(t *testing.T) {
		var calls []bool
		res, err := ExpandMergeForward("om_root", nil, func(userCard bool) ([]ForwardItem, error) {
			calls = append(calls, userCard)
			if userCard {
				return []ForwardItem{
					NewForwardItem("om_root", "", "merge_forward", 1000, false, "user", "ou_u", "{}"),
					NewForwardItem("om_card", "om_root", "interactive", 2000, false, "app", "cli_bot",
						`{"user_dsl":"{\"schema\":\"2.0\",\"header\":{\"title\":{\"tag\":\"plain_text\",\"content\":\"Weekly Digest\"}},\"body\":{\"elements\":[{\"tag\":\"markdown\",\"content\":\"Revenue up 12%\"}]}}"}`),
				}, nil
			}
			return []ForwardItem{
				NewForwardItem("om_root", "", "merge_forward", 1000, false, "user", "ou_u", "{}"),
				NewForwardItem("om_card", "om_root", "interactive", 2000, false, "app", "cli_bot",
					`{"title":"Weekly Digest","card_link":{"url":"https://digest.example.com/w12"}}`),
			}, nil
		}, nil, "(clipped)", "(empty)")
		if err != nil {
			t.Fatal(err)
		}
		if len(calls) != 2 || !calls[0] || calls[1] {
			t.Fatalf("fetch calls = %v, want [true false]", calls)
		}
		for _, want := range []string{"Weekly Digest", "Revenue up 12%", "https://digest.example.com/w12"} {
			if !strings.Contains(res.Text(), want) {
				t.Fatalf("missing %q in %q", want, res.Text())
			}
		}
	})

	t.Run("falls back to Format A when Format B fails", func(t *testing.T) {
		var calls []bool
		res, err := ExpandMergeForward("om_root", nil, func(userCard bool) ([]ForwardItem, error) {
			calls = append(calls, userCard)
			if userCard {
				return nil, errors.New("feishu read message: 500 temporary error")
			}
			return []ForwardItem{
				NewForwardItem("om_root", "", "merge_forward", 1000, false, "user", "ou_u", "{}"),
				NewForwardItem("om_txt", "om_root", "text", 2000, false, "user", "ou_u", `{"text":"Recovered line"}`),
			}, nil
		}, nil, "(clipped)", "(empty)")
		if err != nil {
			t.Fatal(err)
		}
		if len(calls) != 2 || !calls[0] || calls[1] {
			t.Fatalf("fetch calls = %v, want [true false]", calls)
		}
		if !strings.Contains(res.Text(), "Recovered line") {
			t.Fatalf("unexpected text: %q", res.Text())
		}
	})

	t.Run("skips extra fetch when existing Format A has no interactive children", func(t *testing.T) {
		existing := []ForwardItem{
			NewForwardItem("om_root", "", "merge_forward", 1000, false, "user", "ou_u", "{}"),
			NewForwardItem("om_txt", "om_root", "text", 2000, false, "user", "ou_u", `{"text":"Plain child"}`),
		}
		called := false
		res, err := ExpandMergeForward("om_root", existing, func(bool) ([]ForwardItem, error) {
			called = true
			return nil, nil
		}, nil, "(clipped)", "(empty)")
		if err != nil {
			t.Fatal(err)
		}
		if called {
			t.Fatal("unexpected extra fetch for non-interactive existing Format A")
		}
		if !strings.Contains(res.Text(), "Plain child") {
			t.Fatalf("unexpected text: %q", res.Text())
		}
	})
}
