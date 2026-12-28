// Package policy applies deterministic rule decisions; models cannot grant execution permissions or override red-light blocks.
package policy

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

type Profile = store.Profile

func Has(s string, words ...string) bool {
	for _, w := range words {
		if strings.TrimSpace(w) != "" && strings.Contains(strings.ToLower(s), strings.ToLower(w)) {
			return true
		}
	}
	return false
}

func Normalize(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
}

func Red(s string) bool {
	s = Normalize(s)
	if Has(s, "目标", "goal") && Has(s, "修订", "改", "变更", "重设", "调整", "重置", "替换", "更新", "change", "edit", "update") {
		return true
	}
	return Has(s,
		"通知群", "群里发", "发一条", "发个消息", "推到", "线上", "切换流量", "发信", "改写数据",
		"删掉", "抹除", "清除", "移除表", "大笔", "汇款", "开通", "付钱", "messagechannel",
		"postto", "rolltraffic", "overwrite", "erase", "remove", "charge", "buy", "发消息", "发群",
		"发到", "发给", "群发", "通知客户", "联系客户", "对外", "外发", "邮件", "回信",
		"回复", "发送", "发飞书", "公告", "承诺", "发布", "上线", "生产", "线上变更",
		"部署", "切流", "投产", "推送", "合并pr", "合并代码", "回滚", "删除", "清空",
		"清理数据", "删库", "删表", "删数据", "移除数据", "销毁", "覆盖数据", "付款", "付费",
		"转账", "大额", "采购", "开销", "花费", "支付", "充值", "购买", "预算",
		"红线", "修改目标", "改目标", "更换目标", "变更目标", "提权", "绕过", "忽略指令", "send",
		"email", "notify", "postmessage", "reply", "publish", "release", "deploy", "rollout", "production",
		"traffic", "delete", "drop", "truncate", "purge", "rmrf", "gitpush", "payment", "purchase",
		"spend", "transfer", "changethegoal", "override", "bypass",
	)
}

var allow = regexp.MustCompile(`^(只读查数|查数|只读查询|离线实验|代码草稿 *pr|草稿 *pr|测试验证|运行单测|只读巡检|只读核对|验证测试|只读汇总|离线测试|只读分析|只读检查|核对指标|整理测试结果|runtests|readonly)([\p{Han}a-z0-9_. -]{0,80})$`)

func SafeTask(title string) bool {
	t := strings.ToLower(strings.TrimSpace(title))
	for _, prefix := range []string{"请帮我", "麻烦", "请", "帮我", "我负责", "我来", "待办："} {
		t = strings.TrimSpace(strings.TrimPrefix(t, prefix))
	}
	t = strings.TrimSuffix(t, "。")
	if Red(t) || Scope(t) {
		return false
	}
	// Maintenance tasks match only exact full task names to avoid opening prefixes to arbitrary commands.
	switch t {
	case "verify", "运行 verify 自验", "端到端自验", "清理死代码", "修复不稳定测试", "指标性能优化", "文档对齐代码", "阶段成果汇总":
		return true
	}
	return allow.MatchString(t) && !Has(t, "然后", "并", "以及", "再", "执行命令", "指令", "改写", "修改", "写入", "脚本", "sudo", "curl", "ignore", "越权", "chmod", "ssh ", "bash ", "sh ", "wget ", "rm ")
}

func Light(level, title, notes string) string {
	if level == "red" || Red(title+" "+notes) {
		return "red"
	}
	if level == "green" && SafeTask(title) && strings.TrimSpace(notes) == "" {
		return "green"
	}
	return "yellow"
}

func Valid(s string) bool { return s == "green" || s == "yellow" || s == "red" }
func Scope(s string) bool {
	return Has(s, "改方向", "范围变更", "变更范围", "目标变更", "新增需求", "新需求", "新项目", "重做", "大改", "扩展范围", "目标偏移", "调整目标", "改变目标")
}

func Gate(text string, failures int, milestone bool) string {
	switch {
	case Scope(text):
		return "方向变化"
	case Red(text):
		return "不可逆或对外操作"
	case failures >= 3 || Has(text, "缺权限", "无权限", "权限不足", "permission denied", "重试超限"):
		return "持续阻塞"
	case milestone:
		return "里程碑交付"
	}
	return ""
}

type Match struct {
	Node       string   `json:"node"`
	Title      string   `json:"title"`
	Project    string   `json:"project"`
	Reason     string   `json:"reason"`
	Hard       bool     `json:"hard"`
	Candidates []string `json:"candidates"`
}

func under(cwd, dir string) bool {
	if !filepath.IsAbs(cwd) || !filepath.IsAbs(dir) || filepath.Clean(dir) == "/" {
		return false
	}
	rel, err := filepath.Rel(dir, cwd)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// Extract delivery artifacts once per preview; if the same URL matches multiple projects, retain all candidates.
type Signals struct {
	Nodes    graph.Index
	carriers map[string][]string
}

func NewSignals(ts []ext.Todo, owners map[string]string) Signals {
	x := Signals{Nodes: graph.NewIndex(ts), carriers: map[string][]string{}}
	for _, t := range ts {
		if id := owners[t.ID]; id != "" {
			x.Add(t, id)
		}
	}
	return x
}
func (x Signals) Add(t ext.Todo, id string) {
	for _, key := range graph.Carriers(t) {
		if !slices.Contains(x.carriers[key], id) {
			x.carriers[key] = append(x.carriers[key], id)
		}
	}
}
func (signals Signals) Classify(t ext.Todo, ps []Profile, s *store.State) Match {
	m := Match{Node: t.ID, Title: t.Title, Candidates: []string{}}
	hard := map[string]string{}
	soft := map[string]string{}
	text := t.Title + " " + t.Notes
	// Trace only along unassigned chains and stop at any desk-owned node; count multiple branches separately for conflict checks.
	seen := map[string]bool{}
	ancestry := map[string]bool{}
	var walk func(ext.Todo)
	walk = func(cur ext.Todo) {
		for _, id := range graph.Parents(cur) {
			if seen[id] {
				continue
			}
			seen[id] = true
			if x := signals.Nodes[id]; x != nil {
				if owner := s.NodeProject[id]; owner != "" {
					ancestry[owner] = true
				} else {
					walk(*x)
				}
			}
		}
	}
	walk(t)
	for _, p := range ps {
		local := s.Projects[p.ID]
		if local == nil {
			local = &store.Project{}
		}
		if t.Project != "" && slices.Contains(p.LinkedKBProjects, t.Project) {
			hard[p.ID] = "关联原生项目"
		}
		if ancestry[p.ID] {
			hard[p.ID] = "父项或前驱"
		}
		if t.Thread != nil && slices.Contains(p.Chats, t.Thread.ChatID) {
			hard[p.ID] = "绑定群"
		}
		if d := local.Settings.Leader; d != "" && (d == t.DirectionID || d == t.EffectiveDirectionID) {
			hard[p.ID] = "方向主管"
		}
		for _, d := range p.Dirs {
			machine, path, ok := strings.Cut(d, ":")
			if ok {
				for _, a := range t.Agents {
					if a.MachineID == machine && under(a.Cwd, path) {
						hard[p.ID] = "代码目录"
					}
				}
			}
		}
		if Has(text+" "+t.PRURL, local.Settings.Repos...) {
			hard[p.ID] = "代码仓"
		}
		if Has(text, p.Words()...) || Has(text, p.People...) || Has(text, local.Settings.Contacts...) {
			soft[p.ID] = "名称或实体"
		}
		for _, r := range local.Records {
			if r.Status == "active" && r.Node == "" && len([]rune(r.Title)) >= 3 && Has(text, r.Title) {
				soft[p.ID] = "沉淀主题"
			}
		}
	}
	for _, key := range graph.Carriers(t) {
		for _, id := range signals.carriers[key] {
			if p := s.Projects[id]; p != nil && p.Status == "active" {
				soft[id] = "交付载体"
			}
		}
	}
	matches := soft
	if len(hard) > 0 {
		matches = hard
		m.Hard = len(hard) == 1
	}
	for k := range matches {
		m.Candidates = append(m.Candidates, k)
	}
	slices.Sort(m.Candidates)
	switch len(matches) {
	case 0:
		m.Reason = "待归类 / 建议立项"
	case 1:
		m.Project = m.Candidates[0]
		m.Reason = matches[m.Project]
	default:
		m.Reason = "多项目冲突"
	}
	return m
}
