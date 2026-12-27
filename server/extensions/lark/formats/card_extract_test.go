package formats

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestExtractCardSchema20DeterministicAndStripsHiddenPayloads(t *testing.T) {
	// Schema 2.0 multi-section alert card with header, div.fields, column_set, collapsible_panel,
	// table, note, plus interactive div.extra buttons, action blocks, and hidden callback/value payloads.
	card := map[string]any{
		"schema": "2.0",
		"config": map[string]any{"wide_screen_mode": true, "secret_cfg": "LEAK_CONFIG"},
		"header": map[string]any{
			"title":    map[string]any{"tag": "plain_text", "content": "[P0] Checkout Latency Spike"},
			"subtitle": map[string]any{"tag": "plain_text", "content": "Region US-East"},
			"text_tag_list": []any{
				map[string]any{"tag": "text_tag", "text": map[string]any{"tag": "plain_text", "content": "CRITICAL"}},
			},
			"icon": map[string]any{"img_key": "LEAK_ICON"},
		},
		"body": map[string]any{
			"elements": []any{
				map[string]any{
					"tag":  "div",
					"text": map[string]any{"tag": "lark_md", "content": "**Ticket:** INC-9021"},
					"fields": []any{
						map[string]any{"is_short": true, "text": map[string]any{"tag": "lark_md", "content": "Service: pay.gateway.worker"}},
						map[string]any{"is_short": true, "text": map[string]any{"tag": "lark_md", "content": "On-call: Alex"}},
					},
					"extra": map[string]any{
						"tag":  "button",
						"text": map[string]any{"tag": "plain_text", "content": "LEAK_DIV_EXTRA_BUTTON"},
						"value": map[string]any{
							"internal_token": "LEAK_EXTRA_VALUE",
						},
					},
				},
				map[string]any{
					"tag": "column_set",
					"columns": []any{
						map[string]any{
							"tag": "column",
							"elements": []any{
								map[string]any{"tag": "markdown", "content": "Error rate: 12.4%"},
							},
						},
						map[string]any{
							"tag": "column",
							"elements": []any{
								map[string]any{"tag": "markdown", "content": "P99 latency: 2400ms"},
							},
						},
					},
				},
				map[string]any{
					"tag": "collapsible_panel",
					"header": map[string]any{
						"title": map[string]any{"tag": "plain_text", "content": "Recent Deployments"},
					},
					"elements": []any{
						map[string]any{"tag": "markdown", "content": "Commit a1b2c3d4 rolled out 5m ago"},
					},
				},
				map[string]any{
					"tag": "table",
					"columns": []any{
						map[string]any{"name": "node", "display_name": "Node"},
						map[string]any{"name": "status", "display_name": "Status"},
					},
					"rows": []any{
						map[string]any{"status": "degraded", "node": "gw-01"},
						map[string]any{"status": "healthy", "node": "gw-02"},
					},
				},
				map[string]any{
					"tag": "action",
					"actions": []any{
						map[string]any{
							"tag":  "button",
							"text": map[string]any{"tag": "plain_text", "content": "LEAK_ACTION_BUTTON"},
							"behaviors": []any{
								map[string]any{"type": "callback", "value": map[string]any{"cmd": "LEAK_CALLBACK"}},
							},
							"confirm": map[string]any{"title": map[string]any{"content": "LEAK_CONFIRM"}},
						},
					},
				},
				map[string]any{
					"tag": "select_static",
					"placeholder": map[string]any{
						"content": "LEAK_SELECT",
					},
				},
				map[string]any{
					"tag": "note",
					"elements": []any{
						map[string]any{"tag": "standard_icon", "token": "LEAK_STD_ICON"},
						map[string]any{"tag": "plain_text", "content": "Escalation window: 15m"},
					},
				},
			},
		},
	}

	raw, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	// Wrap as string-encoded JSON (how Feishu IM APIs deliver interactive content).
	wrapped, err := json.Marshal(string(raw))
	if err != nil {
		t.Fatal(err)
	}

	wantOrder := []string{
		"[P0] Checkout Latency Spike",
		"Region US-East",
		"CRITICAL",
		"**Ticket:** INC-9021",
		"Service: pay.gateway.worker",
		"On-call: Alex",
		"Error rate: 12.4%",
		"P99 latency: 2400ms",
		"Recent Deployments",
		"Commit a1b2c3d4 rolled out 5m ago",
		"Node | Status",
		"gw-01 | degraded",
		"gw-02 | healthy",
		"Escalation window: 15m",
	}
	wantText := strings.Join(wantOrder, "\n")

	for range 50 {
		text, cov, reason := ExtractCardText(wrapped)
		if cov != CardCoverageFull || reason != "" {
			t.Fatalf("coverage = (%q, %q), want (%q, %q)", cov, reason, CardCoverageFull, "")
		}
		if text != wantText {
			t.Fatalf("extracted text mismatch:\ngot:\n%s\n\nwant:\n%s", text, wantText)
		}
		for _, secret := range []string{"LEAK_CONFIG", "LEAK_ICON", "LEAK_DIV_EXTRA_BUTTON", "LEAK_EXTRA_VALUE", "LEAK_ACTION_BUTTON", "LEAK_CALLBACK", "LEAK_CONFIRM", "LEAK_SELECT", "LEAK_STD_ICON"} {
			if strings.Contains(text, secret) {
				t.Fatalf("hidden/interactive payload leaked: %s", secret)
			}
		}
	}
}

func TestExtractCardSchema10AndCompactReceivedCard(t *testing.T) {
	t.Run("schema 1.0 with header and elements", func(t *testing.T) {
		raw := json.RawMessage(`{
			"header":{"title":{"tag":"plain_text","content":"Build Failed"}},
			"elements":[
				{"tag":"div","text":{"tag":"lark_md","content":"Pipeline #4421 failed"}},
				{"tag":"hr"},
				{"tag":"button","text":{"tag":"plain_text","content":"Retry"}}
			]
		}`)
		text, cov, reason := ExtractCardText(raw)
		if cov != CardCoverageFull || reason != "" {
			t.Fatalf("got coverage (%q, %q), want full", cov, reason)
		}
		if text != "Build Failed\nPipeline #4421 failed" {
			t.Fatalf("text = %q", text)
		}
	})

	t.Run("compact received card preserves links and mentions", func(t *testing.T) {
		raw := json.RawMessage(`{
			"title":"Release Review",
			"elements":[
				[
					{"tag":"text","text":"Please review"},
					{"tag":"a","text":"PR #12","href":"https://releases.example.com/workspaces/app/releases/42"},
					{"tag":"at","user_id":"ou_123","user_name":"Alex"}
				],
				[
					{"tag":"at","user_id":"all"}
				]
			]
		}`)
		text, cov, _ := ExtractCardText(raw)
		if cov != CardCoverageFull {
			t.Fatalf("coverage = %q, want full", cov)
		}
		want := "Release Review\nPlease review PR #12 (https://releases.example.com/workspaces/app/releases/42) @Alex\n@all"
		if text != want {
			t.Fatalf("text = %q, want %q", text, want)
		}
	})

	t.Run("at without user_name emits nothing", func(t *testing.T) {
		raw := json.RawMessage(`{"elements":[{"tag":"at","user_id":"ou_example_user"}]}`)
		text, cov, reason := ExtractCardText(raw)
		if text != "" || cov != CardCoverageOpaque || reason != CardReasonEmpty {
			t.Fatalf("got (%q, %q, %q), want empty/opaque", text, cov, reason)
		}
	})
}

func TestExtractCardCoverageModes(t *testing.T) {
	t.Run("xml title only is partial card_title_only", func(t *testing.T) {
		raw, _ := json.Marshal(`<card title="Oncall Notice"></card>`)
		text, cov, reason := ExtractCardText(raw)
		if text != "Oncall Notice" || cov != CardCoveragePartial || reason != CardReasonTitleOnly {
			t.Fatalf("got (%q, %q, %q)", text, cov, reason)
		}
	})

	t.Run("json header only with empty elements is partial card_title_only", func(t *testing.T) {
		raw := json.RawMessage(`{"header":{"title":{"tag":"plain_text","content":"Alert Summary"}},"elements":[]}`)
		text, cov, reason := ExtractCardText(raw)
		if text != "Alert Summary" || cov != CardCoveragePartial || reason != CardReasonTitleOnly {
			t.Fatalf("got (%q, %q, %q)", text, cov, reason)
		}
	})

	t.Run("xml empty card is opaque card_empty", func(t *testing.T) {
		raw, _ := json.Marshal(`<card></card>`)
		text, cov, reason := ExtractCardText(raw)
		if text != "" || cov != CardCoverageOpaque || reason != CardReasonEmpty {
			t.Fatalf("got (%q, %q, %q)", text, cov, reason)
		}
	})

	t.Run("image only card is opaque card_opaque", func(t *testing.T) {
		raw := json.RawMessage(`{"elements":[{"tag":"img","img_key":"img_v2_abc"}]}`)
		text, cov, reason := ExtractCardText(raw)
		if text != "" || cov != CardCoverageOpaque || reason != CardReasonOpaque {
			t.Fatalf("got (%q, %q, %q)", text, cov, reason)
		}
	})

	t.Run("text plus image block is partial card_partial_blocks", func(t *testing.T) {
		raw := json.RawMessage(`{"header":{"title":{"content":"Chart Report"}},"elements":[{"tag":"markdown","content":"See graph below"},{"tag":"img","img_key":"img_v2_abc"}]}`)
		text, cov, reason := ExtractCardText(raw)
		if text != "Chart Report\nSee graph below" || cov != CardCoveragePartial || reason != CardReasonPartialBlocks {
			t.Fatalf("got (%q, %q, %q)", text, cov, reason)
		}
	})

	t.Run("oversized card clipped at 4000 runes is partial card_truncated", func(t *testing.T) {
		longBody := strings.Repeat("测", 4500)
		raw, _ := json.Marshal(map[string]any{
			"header":   map[string]any{"title": map[string]any{"content": "Big Card"}},
			"elements": []any{map[string]any{"tag": "markdown", "content": longBody}},
		})
		text, cov, reason := ExtractCardText(raw)
		if cov != CardCoveragePartial || reason != CardReasonTruncated {
			t.Fatalf("got coverage (%q, %q), want partial/card_truncated", cov, reason)
		}
		if got := utf8.RuneCountInString(text); got != maxCardExtractRunes {
			t.Fatalf("rune count = %d, want %d", got, maxCardExtractRunes)
		}
		if !utf8.ValidString(text) {
			t.Fatalf("clipped text is not valid UTF-8")
		}
	})

	t.Run("deep nesting capped at maxDepth 16 marks partial card_truncated", func(t *testing.T) {
		node := map[string]any{"tag": "markdown", "content": "deep leaf"}
		for range 20 {
			node = map[string]any{"tag": "column", "elements": []any{node}}
		}
		card := map[string]any{
			"header":   map[string]any{"title": map[string]any{"content": "Nested"}},
			"elements": []any{node},
		}
		text, cov, reason := ExtractCardMap(card)
		if cov != CardCoveragePartial || reason != CardReasonTruncated {
			t.Fatalf("got (%q, %q, %q), want partial/card_truncated", text, cov, reason)
		}
		if !strings.Contains(text, "Nested") || strings.Contains(text, "deep leaf") {
			t.Fatalf("unexpected text = %q", text)
		}
	})
}

func TestCardTextPreservesLegacyXMLAndPlainBehavior(t *testing.T) {
	if got := CardText("<card title=\"Merge Request Merged\">\n  Example change was merged\n</card>"); got != "Merge Request Merged\nExample change was merged" {
		t.Fatalf("card = %q", got)
	}
	if got := CardText("<card>\n:OK:\n</card>"); got != ":OK:" {
		t.Fatalf("untitled card = %q", got)
	}
	if got := CardText("plain <b>text</b>"); got != "plain <b>text</b>" {
		t.Fatalf("plain text changed = %q", got)
	}
}

func TestExtractCardXMLSelfClosingEntitiesAndBarePlaceholders(t *testing.T) {
	t.Run("self-closing card tag with title is partial card_title_only", func(t *testing.T) {
		text, cov, reason := ExtractCardXML(`<card title="Oncall Notice"/>`)
		if text != "Oncall Notice" || cov != CardCoveragePartial || reason != CardReasonTitleOnly {
			t.Fatalf("got (%q, %q, %q), want (Oncall Notice, partial, card_title_only)", text, cov, reason)
		}
	})

	t.Run("xml entities decoded in title and body", func(t *testing.T) {
		text, cov, reason := ExtractCardXML(`<card title="A &amp; B">x &lt; y &amp; &quot;ok&quot;</card>`)
		if text != "A & B\nx < y & \"ok\"" || cov != CardCoverageFull || reason != "" {
			t.Fatalf("got (%q, %q, %q)", text, cov, reason)
		}
	})

	t.Run("bare card placeholders are opaque card_opaque", func(t *testing.T) {
		for _, raw := range []string{"[card]", "  [卡片]  ", "[カード]", "  [カード]  "} {
			_, cov, reason := ExtractCardXML(raw)
			if cov != CardCoverageOpaque || reason != CardReasonOpaque {
				t.Fatalf("ExtractCardXML(%q) = (%q, %q), want (opaque, card_opaque)", raw, cov, reason)
			}
		}
	})
}

func TestExtractMessageCoveragePostsTextAndBatchMerge(t *testing.T) {
	t.Run("post with text and image is partial card_partial_blocks", func(t *testing.T) {
		raw := json.RawMessage(`{"title":"Status","content":[[{"tag":"text","text":"See chart"},{"tag":"img","image_key":"img_1"}]]}`)
		cov, reason := ExtractMessageCoverage("post", raw)
		if cov != CardCoveragePartial || reason != CardReasonPartialBlocks {
			t.Fatalf("got (%q, %q), want (partial, card_partial_blocks)", cov, reason)
		}
	})

	t.Run("image-only post is opaque media_only", func(t *testing.T) {
		raw := json.RawMessage(`{"content":[[{"tag":"img","image_key":"img_1"}]]}`)
		cov, reason := ExtractMessageCoverage("post", raw)
		if cov != CardCoverageOpaque || reason != CardReasonMediaOnly {
			t.Fatalf("got (%q, %q), want (opaque, media_only)", cov, reason)
		}
	})

	t.Run("text bare card placeholder is opaque card_opaque", func(t *testing.T) {
		for _, raw := range []string{`{"text":"[卡片]"}`, `{"text":"[card]"}`, `{"text":"[カード]"}`} {
			cov, reason := ExtractMessageCoverage("text", json.RawMessage(raw))
			if cov != CardCoverageOpaque || reason != CardReasonOpaque {
				t.Fatalf("ExtractMessageCoverage(text, %s) = (%q, %q), want (opaque, card_opaque)", raw, cov, reason)
			}
		}
		if cov, reason := ExtractMessageCoverage("post", json.RawMessage(`"[カード]"`)); cov != CardCoverageOpaque || reason != CardReasonOpaque {
			t.Fatalf("ExtractMessageCoverage(post, [カード]) = (%q, %q), want (opaque, card_opaque)", cov, reason)
		}
		if cov, reason := ExtractMessageCoverage("post", json.RawMessage(`"[画像]"`)); cov != CardCoverageOpaque || reason != CardReasonMediaOnly {
			t.Fatalf("ExtractMessageCoverage(post, [画像]) = (%q, %q), want (opaque, media_only)", cov, reason)
		}
		if cov, reason := ExtractMessageCoverage("post", json.RawMessage(`"詳細 [画像]"`)); cov != CardCoveragePartial || reason != CardReasonPartialBlocks {
			t.Fatalf("ExtractMessageCoverage(post, 詳細 [画像]) = (%q, %q), want (partial, card_partial_blocks)", cov, reason)
		}
	})

	t.Run("oversized text is partial card_truncated", func(t *testing.T) {
		raw, _ := json.Marshal(map[string]string{"text": strings.Repeat("a", maxCardExtractRunes+50)})
		cov, reason := ExtractMessageCoverage("text", raw)
		if cov != CardCoveragePartial || reason != CardReasonTruncated {
			t.Fatalf("got (%q, %q), want (partial, card_truncated)", cov, reason)
		}
	})

	t.Run("MergeContentCoverage keeps worst visibility and first worst reason", func(t *testing.T) {
		cov, reason := MergeContentCoverage(CardCoveragePartial, CardReasonTitleOnly, CardCoverageFull, "")
		if cov != CardCoveragePartial || reason != CardReasonTitleOnly {
			t.Fatalf("got (%q, %q), want (partial, card_title_only)", cov, reason)
		}
		cov, reason = MergeContentCoverage(CardCoveragePartial, CardReasonTitleOnly, CardCoverageOpaque, CardReasonOpaque)
		if cov != CardCoverageOpaque || reason != CardReasonOpaque {
			t.Fatalf("got (%q, %q), want (opaque, card_opaque)", cov, reason)
		}
	})
}

func TestExtractCardNestedInlineFlushAndTableNestedText(t *testing.T) {
	t.Run("nested inline slice flushes preceding text in order", func(t *testing.T) {
		card := map[string]any{
			"elements": []any{
				[]any{
					map[string]any{"tag": "text", "text": "First line"},
					[]any{map[string]any{"tag": "text", "text": "Nested second line"}},
					map[string]any{"tag": "text", "text": "Third line"},
				},
			},
		}
		text, cov, _ := ExtractCardMap(card)
		want := "First line\nNested second line\nThird line"
		if cov != CardCoverageFull || text != want {
			t.Fatalf("got (%q, %q), want (%q, full)", text, cov, want)
		}
	})

	t.Run("table cell with nested text object extracts content", func(t *testing.T) {
		card := map[string]any{
			"elements": []any{
				map[string]any{
					"tag": "table",
					"columns": []any{
						map[string]any{"name": "svc", "display_name": "Service"},
						map[string]any{"name": "state", "display_name": "State"},
					},
					"rows": []any{
						map[string]any{
							"svc":   "api",
							"state": map[string]any{"text": map[string]any{"tag": "plain_text", "content": "Degraded"}},
						},
					},
				},
			},
		}
		text, cov, _ := ExtractCardMap(card)
		want := "Service | State\napi | Degraded"
		if cov != CardCoverageFull || text != want {
			t.Fatalf("got (%q, %q), want (%q, full)", text, cov, want)
		}
	})

	t.Run("ExtractCardBodyText preserves table cell boundaries while ExtractCardMap keeps display pipes", func(t *testing.T) {
		card := map[string]any{
			"schema": "2.0",
			"header": map[string]any{
				"title": map[string]any{"tag": "plain_text", "content": "Checkout Alert"},
			},
			"body": map[string]any{
				"elements": []any{
					map[string]any{
						"tag": "table",
						"columns": []any{
							map[string]any{"name": "svc", "display_name": "Service"},
							map[string]any{"name": "sev", "display_name": "Severity"},
							map[string]any{"name": "ref", "display_name": "Resolved"},
						},
						"rows": []any{
							map[string]any{
								"svc": "checkout",
								"sev": map[string]any{"tag": "lark_md", "content": "**Severity:** P0"},
								"ref": []any{
									map[string]any{"tag": "lark_md", "content": "Ticket: INC-9021"},
									map[string]any{"tag": "button", "text": map[string]any{"content": "Status: resolved"}},
								},
							},
						},
					},
				},
			},
		}
		display, cov, _ := ExtractCardMap(card)
		wantDisplay := "Checkout Alert\nService | Severity | Resolved\ncheckout | **Severity:** P0 | Ticket: INC-9021"
		if cov != CardCoverageFull || display != wantDisplay {
			t.Fatalf("ExtractCardMap = (%q, %q), want (%q, full)", display, cov, wantDisplay)
		}
		body := ExtractCardBodyText(card)
		wantBody := "checkout\n**Severity:** P0\nTicket: INC-9021"
		if body != wantBody {
			t.Fatalf("ExtractCardBodyText = %q, want %q", body, wantBody)
		}
	})

	t.Run("ExtractCardBodyText preserves cell boundaries on columnless tables", func(t *testing.T) {
		card := map[string]any{
			"elements": []any{
				map[string]any{
					"tag": "table",
					"rows": []any{
						map[string]any{
							"a_service": "payments",
							"b_sev":     "Severity: P1",
							"c_ticket":  "Ticket: ONC-77",
						},
					},
				},
			},
		}
		body := ExtractCardBodyText(card)
		wantBody := "payments\nSeverity: P1\nTicket: ONC-77"
		if body != wantBody {
			t.Fatalf("ExtractCardBodyText = %q, want %q", body, wantBody)
		}
	})
}

func TestExtractCardUserDSLButtonsAndCardLink(t *testing.T) {
	innerCard := map[string]any{
		"schema": "2.0",
		"header": map[string]any{
			"title":    map[string]any{"tag": "plain_text", "content": "Deployment Approval"},
			"subtitle": map[string]any{"tag": "plain_text", "content": "Production Cluster"},
		},
		"body": map[string]any{
			"elements": []any{
				map[string]any{"tag": "markdown", "content": "Release v2.4 is ready."},
				map[string]any{
					"tag":  "button",
					"text": map[string]any{"tag": "plain_text", "content": "Open Runbook"},
					"behaviors": []any{
						map[string]any{"type": "open_url", "default_url": "https://docs.example.com/runbook?id=7"},
					},
				},
				map[string]any{
					"tag":  "button",
					"text": map[string]any{"tag": "plain_text", "content": "Approve Now"},
					"behaviors": []any{
						map[string]any{"type": "callback", "value": map[string]any{"secret": "DO_NOT_LEAK"}},
					},
				},
				map[string]any{
					"tag": "action",
					"actions": []any{
						map[string]any{
							"tag":  "button",
							"text": map[string]any{"tag": "plain_text", "content": "View PR"},
							"url":  "https://code.example.com/pr/42",
						},
						map[string]any{
							"tag":       "button",
							"text":      map[string]any{"tag": "plain_text", "content": "Logs"},
							"multi_url": map[string]any{"url": "https://logs.example.com/job/9"},
						},
						map[string]any{
							"tag":  "button",
							"text": map[string]any{"tag": "plain_text", "content": "CallbackOnly"},
						},
					},
				},
			},
		},
	}
	innerBytes, err := json.Marshal(innerCard)
	if err != nil {
		t.Fatal(err)
	}
	formatBBytes, err := json.Marshal(map[string]any{"user_dsl": string(innerBytes)})
	if err != nil {
		t.Fatal(err)
	}
	formatA := `{"title":"Deployment Approval","card_link":{"url":"https://status.example.com/deploy/42"},"elements":[[{"tag":"text","text":"请升级至最新版本客户端，以查看内容"}]]}` // i18n-ignore: Feishu third-party card upgrade fallback fixture

	merged := MergeCardLink(string(formatBBytes), formatA)
	text, cov, reason := ExtractCardText(json.RawMessage(merged))
	if cov != CardCoverageFull || reason != "" {
		t.Fatalf("coverage = (%q, %q), want (full, \"\")", cov, reason)
	}
	want := strings.Join([]string{
		"Deployment Approval",
		"Production Cluster",
		"Release v2.4 is ready.",
		"Open Runbook (https://docs.example.com/runbook?id=7)",
		"View PR (https://code.example.com/pr/42)",
		"Logs (https://logs.example.com/job/9)",
		"https://status.example.com/deploy/42",
	}, "\n")
	if text != want {
		t.Fatalf("extracted text mismatch:\ngot:\n%s\n\nwant:\n%s", text, want)
	}
	for _, hidden := range []string{"Approve Now", "DO_NOT_LEAK", "CallbackOnly"} {
		if strings.Contains(text, hidden) {
			t.Fatalf("unexpected callback button payload leaked: %s", hidden)
		}
	}
}

func TestIsCardUpgradeFallback(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{
			name: "simplified chinese json card",
			raw:  `{"elements":[[{"tag":"text","text":"请升级至最新版本客户端，以查看内容"}]]}`, // i18n-ignore: Feishu third-party card upgrade fallback fixture
			want: true,
		},
		{
			name: "simplified chinese card with leading image",
			raw:  `{"elements":[[{"tag":"img","image_key":"img_1"},{"tag":"text","text":"请升级至最新版本客户端，以查看内容"}]]}`, // i18n-ignore: Feishu third-party card upgrade fallback fixture
			want: true,
		},
		{
			name: "unicode escaped chinese notice",
			raw:  `{"elements":[[{"tag":"text","text":"\u8bf7\u5347\u7ea7\u81f3\u6700\u65b0\u7248\u672c\u5ba2\u6237\u7aef"}]]}`,
			want: true,
		},
		{
			name: "user_dsl wrapped upgrade notice",
			raw:  `{"user_dsl":"{\"elements\":[[{\"tag\":\"text\",\"text\":\"请升级至最新版本客户端，以查看内容\"}]]}"}`, // i18n-ignore: Feishu third-party card upgrade fallback fixture
			want: true,
		},
		{
			name: "plain text with media placeholder prefix",
			raw:  `[图片]请升级至最新版本客户端，以查看内容`, // i18n-ignore: Feishu third-party card upgrade fallback fixture
			want: true,
		},
		{
			name: "english upgrade fallback notice",
			raw:  `{"elements":[[{"tag":"text","text":"Please upgrade to the latest version of the client to view the content."}]]}`,
			want: true,
		},
		{
			name: "authored card discussing the upgrade fallback phrase",
			raw:  `{"header":{"title":{"content":"Bug Report"}},"elements":[{"tag":"markdown","content":"Fixed the 请升级至最新版本客户端 card fallback issue."}]}`, // i18n-ignore: Feishu third-party card upgrade fallback fixture
			want: false,
		},
		{
			name: "authored sentence starting with the phrase",
			raw:  `{"elements":[[{"tag":"text","text":"请升级至最新版本客户端后，可在历史页查看审批详情"}]]}`, // i18n-ignore: Feishu third-party card upgrade fallback fixture
			want: false,
		},
		{
			name: "empty or image only card is not an upgrade notice",
			raw:  `{"elements":[{"tag":"img","img_key":"img_v2_abc"}]}`,
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsCardUpgradeFallback(tc.raw); got != tc.want {
				t.Fatalf("IsCardUpgradeFallback(%s) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestMergeCardLinkAndResolveCardText(t *testing.T) {
	t.Run("preserves existing valid Format B card_link", func(t *testing.T) {
		formatB := `{"schema":"2.0","card_link":{"url":"https://b.example.com/item"},"body":{"elements":[{"tag":"markdown","content":"Body B"}]}}`
		formatA := `{"card_link":{"url":"https://a.example.com/item"}}`
		merged := MergeCardLink(formatB, formatA)
		if merged != formatB {
			t.Fatalf("merged = %s, want unchanged Format B", merged)
		}
	})

	t.Run("replaces empty Format B card_link placeholder with Format A pc_url", func(t *testing.T) {
		formatB := `{"schema":"2.0","card_link":{"url":""},"body":{"elements":[{"tag":"markdown","content":"Body B"}]}}`
		formatA := `{"card_link":{"url":"","pc_url":"https://a.example.com/article?k=1"}}`
		merged := MergeCardLink(formatB, formatA)
		text, _, _ := ExtractCardText(json.RawMessage(merged))
		if !strings.Contains(text, "Body B") || !strings.Contains(text, "https://a.example.com/article?k=1") {
			t.Fatalf("unexpected merged text: %q", text)
		}
	})

	t.Run("ignores non-http card_link in Format A", func(t *testing.T) {
		formatB := `{"schema":"2.0","body":{"elements":[{"tag":"markdown","content":"Body B"}]}}`
		formatA := `{"card_link":{"url":"javascript:alert(1)"}}`
		if merged := MergeCardLink(formatB, formatA); merged != formatB {
			t.Fatalf("merged = %s, want unchanged Format B", merged)
		}
	})

	t.Run("ResolveCardText falls back to Format A when Format B is upgrade fallback or empty", func(t *testing.T) {
		formatA := `{"title":"Incident","card_link":{"url":"https://inc.example.com/9"},"elements":[[{"tag":"text","text":"DB CPU at 98%"}]]}`
		fallbackB := `{"elements":[[{"tag":"text","text":"请升级至最新版本客户端，以查看内容"}]]}` // i18n-ignore: Feishu third-party card upgrade fallback fixture
		got := ResolveCardText(fallbackB, formatA)
		if !strings.Contains(got, "Incident") || !strings.Contains(got, "DB CPU at 98%") || !strings.Contains(got, "https://inc.example.com/9") {
			t.Fatalf("ResolveCardText fallback = %q", got)
		}
		if gotEmpty := ResolveCardText("", formatA); gotEmpty != got {
			t.Fatalf("ResolveCardText empty B = %q, want %q", gotEmpty, got)
		}
	})

	t.Run("ReplaceMentionKeys respects whole-key boundaries", func(t *testing.T) {
		got := ReplaceMentionKeys("Hi @_user_1 and @_user_10", [][2]string{{"@_user_1", "Alice"}, {"@_user_10", "Bob"}})
		if got != "Hi @Alice and @Bob" {
			t.Fatalf("ReplaceMentionKeys = %q", got)
		}
	})
}
