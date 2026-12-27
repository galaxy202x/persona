package main

import "strings"

type texts struct {
	title, radar, open, summary, noPRs, chooseRepo, missingConfig string
	activeChanges, overlaps, hotspots, noOverlaps                 string
	overlapTag, conflictTag                                       string
	author, mergeable, gate, proof, blastModules                  string
	openPR, comment, back, comments, noComments                   string
	review, body, save                                            string
}

var locales = map[string]*texts{
	"en": {
		title: "Graft Conflict Radar", radar: "Conflict Radar", open: "Open PRs", summary: "Pull request proof",
		noPRs: "No open pull requests in this repository.", chooseRepo: "Enter owner/repo in search to inspect conflict radar and deterministic PR merge proofs.",
		missingConfig: "Set the Graft instance URL and access token in Settings › Extensions first.",
		activeChanges: "Active PRs", overlaps: "Pair overlaps", hotspots: "Hotspots", noOverlaps: "No pairwise file overlaps detected.",
		overlapTag: "overlap", conflictTag: "CONFLICT",
		author: "Author", mergeable: "Mergeable", gate: "Delivery gate", proof: "Merge proof", blastModules: "Blast modules",
		openPR: "Open canonical PR", comment: "Add comment", back: "Back", comments: "Discussion", noComments: "No comments.",
		review: "Review", body: "Comment", save: "Post comment",
	},
	"ja": {
		title: "Graft 競合レーダー", radar: "競合レーダー", open: "オープン PR", summary: "プルリクエスト証明",
		noPRs: "このリポジトリにオープンなプルリクエストはありません。", chooseRepo: "検索欄に owner/repo を入力して競合レーダーとマージ証明を確認します。",
		missingConfig: "設定 › 拡張機能で Graft インスタンス URL とアクセストークンを設定してください。",
		activeChanges: "対象 PR", overlaps: "重複ペア", hotspots: "ホットスポット", noOverlaps: "重複ファイルは検出されませんでした。",
		overlapTag: "重複", conflictTag: "競合",
		author: "作成者", mergeable: "マージ可否", gate: "配信ゲート", proof: "マージ証明", blastModules: "影響モジュール",
		openPR: "元の PR を開く", comment: "コメントを追加", back: "戻る", comments: "ディスカッション", noComments: "コメントはありません。",
		review: "確認", body: "コメント", save: "コメントを投稿",
	},
	"zh-Hans": {
		title: "Graft 冲突雷达", radar: "冲突雷达", open: "打开的 PR", summary: "PR 合并证明",
		noPRs: "这个仓库里没有打开的 PR。", chooseRepo: "在搜索框输入 owner/repo 查看跨 PR 冲突雷达与确定性合并证明。",
		missingConfig: "先在「设置 › 扩展」中填写 Graft 实例地址和访问令牌。",
		activeChanges: "活跃 PR", overlaps: "交叉重叠", hotspots: "热点文件", noOverlaps: "当前未检测到跨 PR 文件重叠。",
		overlapTag: "重叠", conflictTag: "冲突",
		author: "作者", mergeable: "可合并性", gate: "交付门禁", proof: "合并证明", blastModules: "影响模块",
		openPR: "打开原始 PR", comment: "添加评论", back: "返回", comments: "讨论", noComments: "暂无评论。",
		review: "预览", body: "评论", save: "发表评论",
	},
}

func textsFor(locale string) *texts {
	if t := locales[locale]; t != nil {
		return t
	}
	if i := strings.IndexAny(locale, "-_"); i > 0 {
		if t := locales[locale[:i]]; t != nil {
			return t
		}
	}
	return locales["en"]
}
