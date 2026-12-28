package main

import "strings"

type texts struct {
	noteAccount, noteMismatch                                                           string
	noteLong, noteOrder, noteExpired, noteHeader, noteIntermediate, noteFinal, noteNext string
	folderArgs, folderListing, folderLimit, folderChanged                               string
	files, search, searchHint, noFiles, missingConfig                                   string
	create, review, path, text, noOverwrite, back                                       string
}

var locales = map[string]*texts{
	"en": {
		noteMismatch:     "Use the exact original path and full text at every step. Prepare a new review to change either.",
		noteAccount:      "The connection changed while uploading. Check the previous account before trying again.",
		noteLong:         "This note needs more than one confirmation. Use nextcloud_prepare_note to review the entire note first.",
		noteOrder:        "Use the review ID and next part shown for this draft.",
		noteExpired:      "The draft is no longer available. Prepare the note again.",
		noteHeader:       "Part %d of %d · Characters %d–%d of %d · %s",
		noteIntermediate: "Review this section? Nothing will be uploaded at this step.",
		noteFinal:        "Create the complete note after reviewing this final section? An existing file will not be overwritten.",
		noteNext:         "Section reviewed. No upload yet. Review the next part before creating the note.",
		folderArgs:       errFolderArgs.Error(), folderListing: errFolderListing.Error(), folderLimit: errFolderLimit.Error(), folderChanged: errFolderChanged.Error(),
		files: "Nextcloud files", search: "Search your files by filename", searchHint: "Search for a file, or create a new Markdown note.", noFiles: "No files matched.", missingConfig: "Set the Nextcloud instance URL, username and app password in Settings › Extensions first.",
		create: "Create Markdown note", review: "Review", path: "New relative path (for example Notes/reading.md)", text: "Markdown content", noOverwrite: "The target must be new. If-None-Match:* prevents overwriting an existing file.", back: "Back",
	},
	"ja": {
		noteAccount:      "アップロード中に接続が変わりました。再試行する前に以前のアカウントを確認してください。",
		noteLong:         "このメモは分けて確認する必要があります。まず nextcloud_prepare_note でメモ全体を準備してください。",
		noteMismatch:     "各段階で元のパスと全文をそのまま指定してください。変更する場合は最初から確認してください。",
		noteOrder:        "この下書きの確認 ID と次の部分の番号を指定してください。",
		noteExpired:      "下書きが無効になりました。もう一度メモを準備してください。",
		noteHeader:       "%d / %d · %d〜%d 文字目、全 %d 文字 · %s",
		noteIntermediate: "この部分を確認しますか？この段階ではアップロードしません。",
		noteFinal:        "最後の部分を確認してメモ全体を作成しますか？既存のファイルは上書きしません。",
		noteNext:         "この部分を確認しました。まだアップロードしていません。次の部分を確認してください。",
		folderArgs:       "Nextcloud の個人ファイルから互いに含まれないフォルダーを 2 つ選び、1〜4 階層と有効な表示項目を指定してください。",
		folderListing:    "Nextcloud の一覧が不完全か不明確です。両方のフォルダーのアクセス権を確認して、もう一度お試しください。",
		folderLimit:      "フォルダーまたはファイルが多すぎます。小さなフォルダーを選ぶか、調べる階層を減らしてください。",
		folderChanged:    "フォルダーの内容、アカウントまたは比較条件が変わりました。もう一度比較してください。",
		files:            "Nextcloud ファイル", search: "ファイル名で検索", searchHint: "ファイルを検索するか、新しい Markdown ノートを作成します。", noFiles: "一致するファイルはありません。", missingConfig: "設定 › 拡張機能で Nextcloud のインスタンス URL、ユーザー名、アプリパスワードを設定してください。",
		create: "Markdown ノートを作成", review: "確認", path: "新しい相対パス（例 Notes/reading.md）", text: "Markdown 本文", noOverwrite: "新しいパスが必要です。If-None-Match:* により既存ファイルを上書きしません。", back: "戻る",
	},
	"zh-Hans": {
		noteAccount:      "上传期间连接已变化，请先核对之前的账号再重试。",
		noteLong:         "这份笔记需要分段确认。请先用 nextcloud_prepare_note 准备完整笔记。",
		noteMismatch:     "每一步都要使用原路径和完整原文。更改后请重新核对。",
		noteOrder:        "请使用这份草稿对应的核对编号和下一段序号。",
		noteExpired:      "草稿已失效，请重新准备笔记。",
		noteHeader:       "第 %d 段，共 %d 段 · 第 %d 至 %d 个字符，共 %d 个 · %s",
		noteIntermediate: "确认这一段内容吗？这一步不会上传文件。",
		noteFinal:        "核对最后一段后，创建整份笔记吗？不会覆盖同名文件。",
		noteNext:         "本段已确认，尚未上传。请继续核对下一段。",
		folderArgs:       "请在 Nextcloud 个人文件中选择两个互不包含的文件夹，指定 1 至 4 层和有效的核对范围。",
		folderListing:    "Nextcloud 返回的目录信息不完整或有歧义，请检查两个文件夹的访问权限后重试。",
		folderLimit:      "文件夹或文件过多，请缩小文件夹或减少核对层数。",
		folderChanged:    "文件夹内容、账号或核对条件已变化，请重新比较。",
		files:            "Nextcloud 文件", search: "按文件名搜索自己的文件", searchHint: "搜索文件，或新建 Markdown 笔记。", noFiles: "没有匹配的文件。", missingConfig: "先在「设置 › 扩展」中填写 Nextcloud 实例地址、用户名和应用密码。",
		create: "新建 Markdown 笔记", review: "预览", path: "新的相对路径（例如 Notes/reading.md）", text: "Markdown 正文", noOverwrite: "目标必须是新文件。If-None-Match:* 会阻止覆盖已有文件。", back: "返回",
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
