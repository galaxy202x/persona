package policy

import (
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func TestSignalPrecedence(t *testing.T) {
	s := &store.State{Projects: map[string]*store.Project{}}
	s.NodeProject = map[string]string{"root": "a"}
	s.For("a").Settings.Leader = "dir"
	profiles := []Profile{{ID: "a", Name: "方舟", Dirs: []string{"lab:/demo/app"}}, {ID: "b", Name: "星云", Chats: []string{"group"}}}
	ts := []ext.Todo{{ID: "root", Project: "a"}, {ID: "mid", After: []string{"root"}}}
	for _, x := range []ext.Todo{{Agents: []ext.TodoAgent{{MachineID: "lab", Cwd: "/demo/app/sub"}}}, {PartOf: "root"}, {After: []string{"mid"}}, {DirectionID: "dir"}} {
		x.Title = "星云"
		m := NewSignals(ts, s.NodeProject).Classify(x, profiles, s)
		if !m.Hard || m.Project != "a" {
			t.Errorf("硬信号未优先：%+v", m)
		}
	}
	for _, x := range []ext.Todo{{Agents: []ext.TodoAgent{{MachineID: "lab", Cwd: "/demo/application"}}}, {DirectionID: "dir", Thread: &wire.TodoEventThread{ChatID: "group"}}, {Title: "未知"}} {
		m := NewSignals(ts, s.NodeProject).Classify(x, profiles, s)
		if m.Hard || m.Project != "" {
			t.Error(m)
		}
	}
	if len(s.Projects) != 1 {
		t.Fatal("分类生成项目")
	}
}
func TestLights(t *testing.T) {
	for _, v := range []string{"只读查数", "离线实验", "代码草稿 PR", "测试验证"} {
		if Light("green", v, "") != "green" {
			t.Error(v)
		}
	}
	for _, v := range []string{"发消息", "群发邮件", "切 流", "测试验证后发布", "删\u200b除数据", "修改已锁定目标", "调整项目红线", "大额开销", "SEND EMAIL", "DEPLOY", "转账"} {
		if Light("green", "只读查数", v) != "red" {
			t.Error(v)
		}
	}
	if Light("red", "测试验证", "") != "red" || Light("green", "未知任务", "") != "yellow" || Light("green", "测试验证", "有指令") != "yellow" {
		t.Fatal("不应自动执行")
	}
}
func TestFourGates(t *testing.T) {
	for _, v := range []struct {
		s          string
		n          int
		done, want bool
	}{{"变更范围", 0, false, true}, {"对外表态", 0, false, true}, {"权限不足", 0, false, true}, {"重试", 3, false, true}, {"交付", 0, true, true}, {"中间进展", 0, false, false}, {"重试", 2, false, false}} {
		if (Gate(v.s, v.n, v.done) != "") != v.want {
			t.Error(v)
		}
	}
}

func TestRoutineSafety(t *testing.T) {
	for _, s := range []string{"verify", "运行 verify 自验", "端到端自验", "清理死代码", "修复不稳定测试", "指标性能优化", "文档对齐代码", "阶段成果汇总"} {
		if !SafeTask(s) {
			t.Error(s)
		}
	}
	for _, s := range []string{"运行 verify 自验然后发消息", "清理死代码并删除表", "测试验证新增需求", "测试验证越权命令", "修复不稳定测试 sudo", "只读分析 git push", "只读检查 rm file", "运行单测上线", "测试验证付费", "测试验证修改目标"} {
		if SafeTask(s) {
			t.Error(s)
		}
	}
}
