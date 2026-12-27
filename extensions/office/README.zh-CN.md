# Office 文件

[English](README.md) · [扩展开发](../../docs/development.md) · [安装](../../docs/installation.md)

官方扩展提供 `persona-office` 技能，可将 Markdown、JSON 和 CSV 生成为 Word、PowerPoint 和 Excel 文件，也能检查已有的 Office 文件。程序随技能提供，在本机运行，无需安装 Office、Python 或 Node。

| 扩展点 | 贡献 | 行为 |
| --- | --- | --- |
| `skills` | `persona-office` | skill（`skills/persona-office/SKILL.md`）和它的程序 `office`，每个平台一份；`agents: true`。 |

## 谁能用

- **助手**，在运行助手的那台电脑上。
- **Persona 在每台电脑上启动的 Claude Code Agent**（`skills[].agents`）：每个 node 把 skill 写进给这些 Agent 加载的插件。
- Codex 和其他运行时不包括：Persona 还没有给它们按会话加 skills 目录的办法。你自己打开的会话也不受影响：不会写进你自己的 Claude Code 或 Codex skills 目录。

## 要求

- Persona hub 包含 nwverse/persona#20936，构建号 `202612021428` 或更新（`engines.persona`）；更老的 hub 看不到这个包。
- **从官方市场安装**时，本包的 skill 替代内置 `persona-office` 给助手和 Agent 使用，它的程序运行时不弹审批卡，但只限于 node 写入的那个确切路径，并且只在那份副本仍与 hub 授予的摘要一致时（`Bash(<skill>/bin/office *)`，直接运行程序，中间不经过 shell）。改过、挪过或经链接访问的副本，和其他命令一样要审批。
- **从别处安装**（本地上传、私有市场）或在 `personad extension dev` 下，本包不获授予：内置 skill 继续叫 `persona-office`，本包的 skill 不进去（这个名字是保留的）。
- 关掉本包或它的 skill、或卸载本包，授予就结束，下次同步时内置的回来。过渡期间 `personad office` 仍留在 hub 里，所以授予还没到的地方内置 skill 照常可用。
- 已有的 hub 不会自动安装本包，要从市场安装。

## 命令

程序是 `<skill 目录>/bin/office`（Windows 上是 `bin/office.exe`；那里的路径用 / 分隔，比如 `C:/…`，Git Bash 会吃掉反斜杠），命令和参数与 `personad office` 相同：

| 命令 | 做什么 |
| --- | --- |
| `office docx <file.md> [-o out.docx] [--title T]` | Word 文档，A4 |
| `office pptx <file.md> [-o out.pptx] [--title T]` | 16:9 演示文稿 |
| `office xlsx <file.json\|file.csv> [-o out.xlsx]` | Excel 工作簿；公式的值算好写进文件，预览能直接看到 |
| `office check <file.docx\|.xlsx\|.pptx>` | 读回结构：标题、工作表、每页标题、表格、公式数 |

不写 `-o` 时输出放在输入文件旁边。写完打印 JSON：`file`（绝对路径）、`bytes` 和 `check`。它从不覆盖输入，`-o` 只能是同类文件，写失败时原来的文件保持不变。退出码：0 成功，1 失败（stderr 一行原因），2 用法错误。Markdown、JSON、CSV 能写什么见 `SKILL.md`。

## 检查 Excel 文件中已保存的错误

从 Office 扩展 1.1.0 起，`office xlsx` 会在 `check.sheets` 中报告保存的错误。对工作簿运行 `office check`，也能在 `sheets` 里看到相同的信息。假设一张工作表只有 B2 出现除零错误，报告会多出以下字段。

```json
{"error_count": 1, "error_samples": [{"cell": "B2", "code": "#DIV/0!"}]}
```

只统计 Excel 标记为错误且保存了非空结果的单元格，即使它没有公式。每张表按文件顺序最多列出 5 个示例，遇到未知错误码只列地址。普通文本 `#N/A` 不计入。未发现错误的工作表省略这两个字段。

检查不会重新计算公式或修改工作簿。文件保存的结果可能已过时或缺失。命令执行成功也不能保证所有公式都正确。旧版程序和内置命令可能没有这两个字段。

## 大小和平台

每个平台的程序约 4.5 MB。包里有六份（macOS、Linux、Windows，各有 amd64 和 arm64），每台电脑只拿到自己平台的那份，放在 skill 的 `bin/office`。Windows 版是交叉编译的，还没在 Windows 上运行过；如果 Claude Code 匹配不上 Windows 的放行规则，这条命令会和其他命令一样弹审批卡。

## 网络和数据

没有。程序只读给它的文件（以及 Markdown 里写到的图片），只写输出文件，不发任何网络请求：网上的图片不下载，只留说明文字。本包没有密钥、没有设置，也没有 hub 程序（没有 `runtime`），在 hub 上什么都不运行。

## 移植保真

`port.json` 记录了最初移植时的版本。`testdata/parity` 中的样例用于检查与当时 `personad office` 的兼容性。独立扩展还会报告 Excel 文件中已保存的错误。

## 开发

```sh
go -C extensions/office test -race ./...
scripts/package.sh office
```
