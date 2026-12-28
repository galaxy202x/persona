package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDataDirDiscoveryPriorityAndBwrapRemember(t *testing.T) {
	origLoc := Locator
	origDef := DefaultHostDataDir
	defer func() {
		Locator = origLoc
		DefaultHostDataDir = origDef
	}()

	tmp := t.TempDir()
	locFile := filepath.Join(tmp, "config", "persona-project-hub", "data-dir")
	hostDefault := filepath.Join(tmp, "home", ".persona", "extensions", "data", "project-hub")
	recordedDir := filepath.Join(tmp, "recorded-data")
	if err := os.MkdirAll(recordedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	Locator = func() string { return locFile }
	DefaultHostDataDir = func() (string, error) { return hostDefault, nil }

	// 1. Highest priority: --data
	t.Setenv(EnvDataDir, filepath.Join(tmp, "env-dir"))
	if got, err := DataDir(filepath.Join(tmp, "flag-dir")); err != nil || got != filepath.Join(tmp, "flag-dir") {
		t.Fatalf("--data 优先级错误：got=%q err=%v", got, err)
	}

	// 2. Second priority: PERSONA_PROJECT_HUB_DATA
	if got, err := DataDir(""); err != nil || got != filepath.Join(tmp, "env-dir") {
		t.Fatalf("环境变量优先级错误：got=%q err=%v", got, err)
	}

	// 3. locator file (used if the directory exists; otherwise falls back to host default directory)
	t.Setenv(EnvDataDir, "")
	Remember(recordedDir)
	if got, err := DataDir(""); err != nil || got != recordedDir {
		t.Fatalf("locator 发现失败：got=%q want=%q err=%v", got, recordedDir, err)
	}
	if err := os.RemoveAll(recordedDir); err != nil {
		t.Fatal(err)
	}
	if got, err := DataDir(""); err != nil || got != hostDefault {
		t.Fatalf("locator 目录失效后应回退宿主机默认目录：got=%q want=%q err=%v", got, hostDefault, err)
	}

	// 4. Linux bwrap sandbox case: when HOME maps to dataDir and Locator falls inside dataDir, Remember must not pollute the data directory.
	bwrapData := filepath.Join(tmp, "bwrap-data")
	if err := os.MkdirAll(bwrapData, 0o700); err != nil {
		t.Fatal(err)
	}
	bwrapLoc := filepath.Join(bwrapData, ".config", "persona-project-hub", "data-dir")
	Locator = func() string { return bwrapLoc }
	Remember(bwrapData)
	if _, err := os.Stat(filepath.Join(bwrapData, ".config")); !os.IsNotExist(err) {
		t.Fatalf("bwrap 沙箱下 Remember 不应在 dataDir 内部创建 .config 目录")
	}

	// 5. Host PERSONA_HOME default directory detection.
	Locator = func() string { return filepath.Join(tmp, "missing-loc") }
	DefaultHostDataDir = origDef
	customPersonaHome := filepath.Join(tmp, "custom-persona-home")
	t.Setenv("PERSONA_HOME", customPersonaHome)
	wantPersonaDir := filepath.Join(customPersonaHome, "extensions", "data", "project-hub")
	if got, err := DataDir(""); err != nil || got != wantPersonaDir {
		t.Fatalf("PERSONA_HOME 自动发现错误：got=%q want=%q err=%v", got, wantPersonaDir, err)
	}
}

func TestCommitMergesConcurrentExternalWrites(t *testing.T) {
	dir := t.TempDir()
	base, baseStamp, err := Update(dir, func(s *State) error {
		p := s.For("p1")
		p.Name = "初始项目"
		p.Agents = map[string]*AgentMeta{
			"m/a": {Key: "m/a", Machine: "m", Session: "a", Title: "节点A"},
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate Desk modifying an in-memory clone of base (e.g. writing a Receipt and project Note).
	ours, err := base.Clone()
	if err != nil {
		t.Fatal(err)
	}
	ours.Receipts["desk-op"] = "ok"
	ours.Projects["p1"].Note = "Desk 写入备注"

	// Before Desk Commit, an external process (project-hub mcp) writes canvas links, local records, targets, and a new project to the same state.json.
	_, _, err = Update(dir, func(s *State) error {
		p := s.Projects["p1"]
		p.Agents["m/b"] = &AgentMeta{Key: "m/b", Machine: "m", Session: "b", ParentKey: "m/a", Title: "外部补连线"}
		p.Records = append(p.Records, &Record{ID: "ext-rec", Column: "facts", Title: "外部沉淀", Content: "内容", Status: "active"})
		p.Targets = append(p.Targets, MetricTarget{ID: "ext-tgt", Name: "外部指标", Target: "100", Status: "improving"})
		s.For("p2").Name = "外部新建项目"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Desk runs Commit: saves its own changes while losslessly preserving all concurrent external writes.
	merged, _, err := Commit(dir, baseStamp, base, ours)
	if err != nil {
		t.Fatal(err)
	}
	if merged.Receipts["desk-op"] != "ok" || merged.Projects["p1"].Note != "Desk 写入备注" {
		t.Fatalf("Desk 自身写入丢失：%+v", merged.Projects["p1"])
	}
	if merged.Projects["p1"].Agents["m/b"] == nil || merged.Projects["p1"].Agents["m/b"].ParentKey != "m/a" {
		t.Fatalf("外部进程写入的画布连线被覆盖丢失：%+v", merged.Projects["p1"].Agents)
	}
	if len(merged.Projects["p1"].Records) != 1 || merged.Projects["p1"].Records[0].ID != "ext-rec" {
		t.Fatalf("外部进程写入的本地沉淀被覆盖丢失：%+v", merged.Projects["p1"].Records)
	}
	if len(merged.Projects["p1"].Targets) != 1 || merged.Projects["p1"].Targets[0].ID != "ext-tgt" {
		t.Fatalf("外部进程写入的指标被覆盖丢失：%+v", merged.Projects["p1"].Targets)
	}
	if merged.Projects["p2"] == nil || merged.Projects["p2"].Name != "外部新建项目" {
		t.Fatalf("外部进程新建项目被覆盖丢失")
	}
}

func TestUsageStoreCrossProcessHotReloadAndChanged(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	deskUsage := NewUsageStore(dir)
	// Telemetry written by this process itself must not trigger a false external Changed().
	if _, err := deskUsage.Record(now, []UsageEvent{{Kind: "view_enter", Target: "topology", SessionStart: true}}); err != nil {
		t.Fatal(err)
	}
	if deskUsage.Changed() {
		t.Fatal("本进程自己写入不应触发外部 Changed()")
	}

	// Another process (project-hub mcp) writes view preferences via an independent UsageStore instance.
	extUsage := NewUsageStore(dir)
	sub := "charter"
	mode := "list"
	if _, err := extUsage.PatchUIPrefs(now.Add(time.Second), &sub, &mode, nil, nil); err != nil {
		t.Fatal(err)
	}

	// The extension process immediately sees the update via UIPrefs() hot reload, and Changed() reports the external change once before going quiet.
	if got := deskUsage.UIPrefs(); got.LastSubview != "charter" || got.TopologyMode != "list" {
		t.Fatalf("未热重载外部写入的 UIPrefs：%+v", got)
	}
	if !deskUsage.Changed() {
		t.Fatal("外部进程修改 usage.json 后 Changed() 应返回 true")
	}
	if deskUsage.Changed() {
		t.Fatal("Changed() 报告一次后在下次外部写入前应返回 false")
	}
}
