package memoryapp

import (
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestMainFactsVerificationCoverage(t *testing.T) {
	const query = "Atlas 绘图工具过去用哪个编辑器环境做真机验收？" // i18n-ignore: synthetic query
	var rows []Entry
	for i, text := range []string{
		"Atlas 编辑器已在测试环境验收。", // i18n-ignore: synthetic evidence
		"Atlas 编辑器真机验收。",     // i18n-ignore: synthetic evidence
		"哪个编辑器允许导出？",         // i18n-ignore: synthetic evidence
		"绘图编辑器验收。",           // i18n-ignore: synthetic evidence
		"编辑器在沙箱环境保留明暗截图。",    // i18n-ignore: synthetic evidence
		"无关的日历明暗截图。",         // i18n-ignore: synthetic evidence
	} {
		row, ok, _ := FromWire(wire.MemoryEntry{ID: strconv.Itoa(i + 1), SourceRef: "projects/example/summary.md", Text: text, Layer: "fact", Status: "active"})
		if !ok {
			t.Fatal("invalid fixture")
		}
		rows = append(rows, row)
	}
	got := FuseMainFacts(query, rows, nil)
	found := false
	for i, row := range got {
		if row.ID() == rows[2].ID() || row.ID() == rows[5].ID() {
			t.Error("question wording or an unrelated artifact admitted")
		}
		if i < FactCount && row.ID() == rows[4].ID() {
			found = true
		}
	}
	if !found {
		t.Error("missing verification evidence in rendered shortlist")
	}
}

func TestMainFactsAnswerBeforeProcess(t *testing.T) {
	for _, tc := range []struct{ query, source, answer string }{
		{"Orchard archive import failure root cause", "projects/orchard/log.md", "Archive import failed due to a missing column."},
		{"Atlas web prototype verification browser environment review", "owner:working-rules", "Use the isolated browser for web pages."},
	} {
		var rows []Entry
		for i, text := range []string{tc.query + " discussion scheduled.", tc.query + " meeting moved.", tc.query + " request pending.", tc.answer} {
			path := "projects/example/summary.md"
			if text == tc.answer {
				path = tc.source
			}
			row, ok, _ := FromWire(wire.MemoryEntry{ID: strconv.Itoa(i + 1), SourceRef: path, Text: text, Layer: "fact", Status: "active"})
			if !ok {
				t.Fatal("invalid fixture")
			}
			rows = append(rows, row)
		}
		got := FuseMainFacts(tc.query, rows, nil)
		if len(got) == 0 || got[0].ID() != rows[3].ID() {
			t.Errorf("missing direct answer for %s", tc.source)
		}
	}
}

func TestMainFactsQuestionWordAlone(t *testing.T) {
	const query = "山地果园采用哪种灌溉设备？" // i18n-ignore: synthetic query

	row, ok, _ := FromWire(wire.MemoryEntry{ID: "one", SourceRef: "projects/example/summary.md", Text: "文档使用哪个格式归档？", Layer: "fact", Status: "active"}) // i18n-ignore: synthetic evidence
	if !ok {
		t.Fatal("invalid fixture")
	}
	got := MainFactCandidates(query, []Entry{row})
	if len(got) != 0 || len(FuseMainFacts(query, nil, []Entry{row})) != 0 {
		t.Error("question word alone admitted unrelated evidence")
	}
}

func TestLeaderProjectPriorityAndSnapshotDedup(t *testing.T) {
	var entries []Entry
	for i, ref := range []string{"projects/other/summary.md", "projects/orchard/memory.jsonl"} {
		row, ok, _ := FromWire(wire.MemoryEntry{ID: strconv.Itoa(i + 1), SourceRef: ref, Layer: "fact", Status: "active", Text: []string{"Water supply uses a well", "Water supply Install drip irrigation Reduce waste"}[i]})
		if !ok {
			t.Fatal("invalid fixture")
		}
		entries = append(entries, row)
	}
	got := FuseMainFacts("Water supply", nil, entries, "orchard")
	if len(got) < 1 || got[0].ID() != "2" {
		t.Fatal("bound project did not win")
	}
	snapshot := "[decision|accepted] Water supply -> Install drip irrigation (reason: Reduce waste)"
	if rows := WithoutSnapshotFacts(snapshot, entries, strings.ToLower); len(rows) != 1 || rows[0].ID() != "1" {
		t.Fatal("static evidence repeated")
	}
}

func TestWorkingRuleActions(t *testing.T) {
	for q, r := range map[string]string{
		"对外发言需要批准吗":  "向外部群发消息须先审批", // i18n-ignore
		"提工单需要授权吗":   "开工单先征得同意",    // i18n-ignore
		"生产变更能直接操作吗": "线上变更先审批",     // i18n-ignore
		"部署路径可以改代码吗": "部署目录只读",      // i18n-ignore
		"等结果可以反复查吗":  "等待时禁止轮询",     // i18n-ignore
	} {
		f := evidenceFor(q)
		if !f.allowsRule(f.overlap(evidenceFor(r))) {
			t.Error(q)
		}
	}
}

func TestDecisionListWordBoundaries(t *testing.T) {
	if !DecisionRelevant("Atlas supports Export、Import、Validate", "Atlas Import") {
		t.Fatal("joined separate command names")
	} // i18n-ignore
}

func TestWorkerDenseScopeRanking(t *testing.T) {
	for _, slug := range []string{"sample-orchard", "sample_orchard"} {
		var rows []Entry
		for i := 0; i < 15; i++ {
			text := "Orchard furnace log " + strconv.Itoa(i)
			if i == 0 {
				text = "Orchard calendar"
			}
			if i == 14 {
				text = "Orchard furnace pressure threshold"
			}
			row, ok, _ := FromWire(wire.MemoryEntry{ID: strconv.Itoa(i), Text: text, Subjects: []string{"orchard"}, Layer: "fact", Status: "active", SourceRef: "project:" + slug, Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: wire.MemoryPlaceID(slug)}}}})
			if !ok {
				t.Fatal("bad fixture")
			}
			rows = append(rows, row)
		}
		const q = "Orchard furnace pressure threshold"
		got := RankedWorkerFacts(q, ProjectWorkerCandidates(q, rows))
		if len(got) != 14 || !strings.Contains(got[0].Assistant("").Text, "threshold") {
			t.Errorf("lost tail or included scope-only fact: %d", len(got))
		}
	}
}

func TestWorkerProjectNameIsNotTaskEvidence(t *testing.T) {
	row, ok, _ := FromWire(wire.MemoryEntry{ID: "item", Text: "Orchard planting", Layer: "fact", Status: "active", SourceRef: "project:orchard", Where: &wire.MemoryWhere{Mode: "limited", Places: []wire.MemoryPlaceRef{{Kind: "project", ID: "orchard"}}}})
	if !ok {
		t.Fatal("bad fixture")
	}
	if len(ProjectWorkerCandidates("orchard", []Entry{row})) != 0 {
		t.Fatal("scope alone selected unrelated facts")
	}
	if len(ProjectWorkerCandidates("", []Entry{row})) != 1 {
		t.Fatal("empty handoff lost fallback")
	}
}

func TestFuseMainFactsInterfaceFeedback(t *testing.T) {
	row, ok, _ := FromWire(wire.MemoryEntry{ID: "a", Layer: "fact", Status: "active", SourceRef: "projects/alpha/summary.md", Text: "Orchard irrigation schedule"})
	if !ok {
		t.Fatal("invalid fixture")
	}
	semantic := []Entry{row.AtSource("hindsight-memory", true, true)}
	for _, query := range []string{"check it yourself, nothing there", "Watering", "看下图", "这里不对", "你自己点开看看 根本没有？？"} {
		if got := FuseMainFacts(query, nil, semantic); len(got) != 0 {
			t.Errorf("%q admitted unrelated facts", query)
		}
	}
	if got := FuseMainFacts("Orchard", nil, semantic); len(got) != 1 || got[0].source != "hindsight-memory" {
		t.Fatalf("lost semantic match or provider: %+v", got)
	}
}

func TestFuseMainFactsShortAnchors(t *testing.T) {
	for _, tc := range []struct {
		query, text, subject string
		want                 int
	}{
		{"[图片] 图里这个呢？", "图片压缩流程", "", 0}, // i18n-ignore
		{"check it yourself, nothing there", "Check the orchard schedule", "", 0},
		{"Persona?", "Persona release schedule", "", 1},
		{"Atlas?", "Orchard schedule", "Atlas", 1},
		{"订单怎么退款", "订单退款流程", "", 1},       // i18n-ignore
		{"看下图，支付按钮在哪", "支付按钮在右侧", "", 1},  // i18n-ignore
		{"記録", "Orchard schedule", "", 0}, // i18n-ignore
	} {
		w := wire.MemoryEntry{ID: "row", Layer: "fact", Status: "active", SourceRef: "projects/example/summary.md", Text: tc.text}
		if tc.subject != "" {
			w.Subjects = []string{tc.subject}
		}
		row, ok, _ := FromWire(w)
		if !ok {
			t.Fatal("invalid fixture")
		}
		if got := FuseMainFacts(tc.query, nil, []Entry{row}); len(got) != tc.want {
			t.Errorf("%q: got %d, want %d", tc.query, len(got), tc.want)
		}
	}
}
