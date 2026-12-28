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

程序是 `<skill 目录>/bin/office`（Windows 上是 `bin/office.exe`；那里的路径用 / 分隔，比如 `C:/…`，Git Bash 会吃掉反斜杠）。以下功能请使用扩展自带的程序，旧版 `personad office` 可能缺少部分选项。

| 命令 | 做什么 |
| --- | --- |
| `office docx <file.md> [-o out.docx] [--title T]` | Word 文档，A4 |
| `office pptx <file.md> [-o out.pptx] [--title T]` | 16:9 演示文稿 |
| `office xlsx <file.json\|file.csv> [-o out.xlsx]` | Excel 工作簿；公式的值算好写进文件，预览能直接看到 |
| `office check <file.docx\|.xlsx\|.pptx>` | 读回结构：标题、工作表、每页标题、表格、公式数 |
| `office notes-template talk.md` | 按实际页码输出空白的 JSON 讲稿模板 |
| `office pptx talk.md --speaker-notes talk.notes.json` | 生成新演示文稿并加入选定页面的备注 |
| `office notes deck.pptx` | 定位演讲者备注，默认不显示原文 |
| `office word-diff old.docx new.docx` | 对比两份 Word 文件的正文和表格段落 |
| `office compare old.xlsx new.xlsx` | 对比工作表中保存的数据、公式和可见性 |

不写 `-o` 时输出放在输入文件旁边。写完打印 JSON：`file`（绝对路径）、`bytes` 和 `check`。它从不覆盖输入，`-o` 只能是同类文件，写失败时原来的文件保持不变。退出码：0 成功，1 失败（stderr 一行原因），2 用法错误。Markdown、JSON、CSV 能写什么见 `SKILL.md`。

## 分享前检查 Word 文件

从 Office 1.4 起，可以问“这份文档里还留着批注或者改掉的原文吗？”，也可以运行
`office review report.docx`。程序在本地读取文件，不修改原件。默认报告只列类别、
数量、部件序号和段落位置，不输出文档文字、审阅者姓名、日期、路径或链接目标。

- `tracking` 表示今后编辑时是否开启修订。关闭修订不会删除已有记录。
  只有开关打开时，检查结果不会因此增加一项。
- 插入、删除、移出、移入和属性变化按文件中保存的修订标记计数。
  在 Word 中的一次编辑可能对应多个标记。删除或移出标记之外仍保存的删除文字会单独列出。
- 每条批注按数字编号汇总正文、文中引用和范围标记。请核对没有引用的正文、
  缺少正文的编号、重复引用，以及不完整或重复的范围。没有单独引用的批注也可能是回复。
  程序不判断讨论是否已解决。
- 隐藏文字按直接设置隐藏属性且含文字的文本段计数。同一段有多个隐藏属性只算一次。
  此检查不判断继承的样式或某个阅读器的实际显示效果。

扫描覆盖正文、页眉、页脚、脚注、尾注、批注和设置。即使正文未引用标准部件，
也会检查这些部件。程序还会检查内容类型或正文关系中声明的受支持内部部件。
每个部件的段落按 XML 顺序从 1 开始计数，包含文本框。段落外的记录没有段落编号。

用 `--section comments`、`--section changes` 或 `--section hidden` 筛选列表。
`has_findings` 和汇总数字仍覆盖全部扫描范围。需要查看原文时才加 `--excerpts`。
摘录最多显示 120 个字符，可能包含隐私内容。翻页时将 `next_offset` 传给 `--offset`，
将版本标识传给 `--revision`，保持文件、筛选和摘录选项一致。默认每页 20 条，
可用 `--limit` 指定 1 至 100 条。

沿用原有压缩包和 XML 限制，最多检查 256 个受支持部件、记录 1 万项结果。
检查失败不会输出部分报告。即使未发现问题，分享前仍需单独检查元数据、嵌入文件、
图片、不支持的标记和最终显示效果。

### 检查保存的域指令

从 Office 1.5 起，Word 检查默认包含域。用
`office review report.docx --section fields` 可以单独查看。域可能显示页码、
日期、链接或从其他来源取得的值。程序只读取保存的指令，不访问目标，也不更新显示结果。

简单域的指令保存在一个元素中。复杂域可以跨越多个文字片段或段落，指令到显示结果前的
分隔符或域结束标记为止。嵌套域各自列出。没有对应边界的指令文字按不完整域计数，
无法配对的标记另行统计。已删除的域指令可能同时被计入域和修订。隐藏指令也可能属于
隐藏文字。这些数字描述不同特征，不能直接相加。

报告默认只显示页码、日期、引用、外部内容等大类。普通页码也可能被列出。
分类仅供核对，不代表安全判断。使用 `--excerpts` 可能显示地址、属性名或其他私密内容，
只在需要核对原文时使用。如果同一段隐藏文字还有其他内容，删除摘录也会在对应删除标记处结束。

## 制作带演讲者备注的演示文稿

从 Office 1.8 开始，给观众看的内容放在 Markdown 里，演讲提示单独放进 JSON 文件。
直接使用普通的 `pptx` 命令仍会生成不带备注的演示文稿。

1. 确定 Markdown 和本地配图后，运行 `office notes-template talk.md`。
   将打印出的 JSON 保存为新的私密文件，例如 `talk.notes.json`。命令本身不写文件。
   模板按实际幻灯片分页列出空白行，不含标题或正文。
2. 只修改 `slides` 中各行的 `text`，例如
   `{"slide":2,"text":"停下来听听大家的问题。\n展示样品。"}`。
   页码从 1 开始。其他页面可留空或省略。每个换行开始一个段落，链接和 Markdown
   都按纯文本保留。
3. 运行 `office pptx talk.md --speaker-notes talk.notes.json -o speaker.pptx`。
   程序先检查源稿版本，生成原生备注页，再逐页回读全部讲稿，确认一致后才替换输出。
   结果用 `speaker_note_pages` 显示有备注的页数，不回显讲稿。可用
   `office notes speaker.pptx` 核对备注所在页码。

**备注会随文件一起分享。** 拿到文件的人都能查看。需要另做一份观众版时，
运行 `office pptx talk.md -o audience.pptx`。在支持 Unix 权限的系统上，
新建的带讲稿文件只有所有者可读写。替换已有的可写普通文件时沿用原权限。

Markdown 或已使用的图片发生变化，旧模板就会失效。请重新生成模板，核对每页内容
再复制讲稿。只换输出文件名不影响模板。JSON 文件需要至少一条非空备注，最大 2 MiB。
每页最多 8,000 个 Unicode 码点、200 个段落，整份讲稿最多 128,000 个码点、4,096 个段落。
页码重复、包含 XML 不支持的字符或出现未知字段时，程序会停止写入。

## 查找 PowerPoint 演讲者备注

从 Office 1.7 开始，可以问“哪些幻灯片还留有演讲者备注？”扩展自带的
`office notes deck.pptx` 在本地读取演示文稿，不修改文件，也不打开外部链接。
默认返回的 JSON 不含标题、备注原文、链接目标或文件路径。

报告按演示文稿的幻灯片顺序列出每页，包括隐藏页。
[备注页](https://learn.microsoft.com/en-us/office/open-xml/presentation/working-with-notes-slides)
独立存储，内部文件编号可能和实际页码不同。

- `slides_with_notes_part` 包括空白备注页和只有模板内容的备注页。
  `slides_with_text` 统计备注形状中有非空段落的幻灯片，包括组合内的文本框。
  每页列出从 1 开始的页码、是否隐藏、段落数和去除空白后的 Unicode 码点数。
- `hidden_slides_with_text` 统计默认放映时会跳过的有文字备注的页面。
  `unlinked_notes_parts` 和 `unlinked_parts_with_text` 分别统计在常规备注目录中
  或通过备注内容类型声明找到的未关联备注页数、其中有文字的页数。
  未关联的备注没有可靠的页码，预览始终排除这类文字。
- `template_paragraphs` 统计页眉、页脚、日期、页码和幻灯片图像占位符中的文字段落。
  `other_text_nodes` 统计常规备注文字之外的其他非空 DrawingML 文本节点，包括表格。
  `pictures` 统计图片元素。这三项总数包括未关联的备注页。工具不解码图片，也不识别图片中的文字。

用 `office notes deck.pptx --slide 3` 可以单独查看第 3 页的统计，总数仍覆盖整份文件。
如需查看该页原文，运行 `office notes deck.pptx --slide 3 --text --revision ID`，
将 ID 替换为清单中的 `revision`。可选的版本校验会在文件变化时拒绝读取。
`--text` 必须指定单页。预览合并因格式变化而分开的文字，整理空白，按段落换行，
最多显示 1,024 个码点。`clipped` 表示还有省略的文字。统计始终覆盖整页。

此命令沿用 Office 文件和 XML 的读取上限。遇到指向不明、回指矛盾或损坏的文件内容时，
会终止检查。这份文字清单无法排除图片、批注、备注母版或嵌入文件中留有私密信息的可能。

## 检查 PowerPoint 隐藏幻灯片

从 Office 1.6.0 开始，`office check deck.pptx` 会给默认放映时隐藏的幻灯片标上 `"hidden": true`。
例如，一份三页的演示文稿隐藏了第二页，报告仍按文件顺序列出三页，只有第二页带有标记。

隐藏页及其标题仍保存在文件里，原始报告也会列出标题。检查不会修改演示文稿，也无法推断
自定义放映会播放哪些页面。普通页面和旧版工具会省略这个标记。

## 对比两版 Word 文档

即使没有启用修订，或已经接受了修订，也可以直接比较两份文件。旧版在前，新版在后。
命令只在本地读取文件，不修改、渲染或发送文档。

```sh
office word-diff earlier.docx revised.docx
office word-diff earlier.docx revised.docx --section tables --limit 5
office word-diff earlier.docx revised.docx --section replaced --excerpts
```

- `before` 和 `after` 分别统计两份文件。`totals` 统计保留、新增、删除、可能移动和替换的段落，
  以及待核对的范围。`different` 针对全文，`matches` 统计当前筛选命中的改动。
  `--section` 可选 `all`（默认）、`body`、`tables`、`added`、`removed`、`moved`、`replaced` 或 `unresolved`。
- 段落从 1 开始编号，包含空段。表格、行、实际单元格和格内段落也从 1 开始编号。
  嵌套表格按文档顺序独立编号，合并单元格不会展开成多列。
- 默认不显示原文和文件名。`--excerpts` 每侧最多显示 120 个 Unicode 码点，替换时优先展示第一处差异附近的内容。
  `excerpt_start` 和 `changed.start` 从 1 开始。`changed.length` 是公共前缀和后缀之间的长度，0 表示插入位置。
  `clipped` 表示省略了部分上下文。
- 默认每页 20 项，可通过 `--limit` 指定 1 到 100 项。将上一页的 `next_offset` 作为 `--offset`，
  同时传入上一页的 `--revision`。文件、顺序、筛选或摘录开关变化后需要从第一页重新开始。

比较时会拼接被格式拆开的文字，保留空格、制表符和显式换行。范围包括正文和表格的非空段落、
插入和移入的文字、保存的域结果。跳过域指令、删除和移出容器、直接标为隐藏的文字、
页眉和批注等其他部件、绘图及数学公式。不判断样式隐藏、自动编号、排版、表格结构，也不会接受修订。
保存的域结果可能已过期。需要检查各文件中保留的修订和域时，请分别使用 `review`。
正文含文本框、备用内容或嵌入文档引用时停止比较。

[标为删除的行](https://learn.microsoft.com/en-us/dotnet/api/documentformat.openxml.wordprocessing.deleted?view=openxml-3.0.1)
和[标为删除的单元格](https://learn.microsoft.com/en-us/dotnet/api/documentformat.openxml.wordprocessing.celldeletion?view=openxml-3.0.1)
中仍可能有普通文字。比较时会跳过其中的段落和嵌套表格。`excluded_deleted_rows` 和
`excluded_deleted_cells` 统计当前的删除标记。`excluded_deleted_table_paragraphs` 统计由此跳过的段落，
也计入 `empty_or_excluded_paragraphs`。仅删除段落标记不会排除段落文字。历史属性快照不影响当前行。

报告中的位置和结构数量取自原文档。匹配时按排除删除项之后的表格、行和单元格顺序计算。
例如接受前一格的删除后，同一段文字即使在新版中向前移动一列也能匹配。
删除标记出现过晚或互相矛盾时停止比较。同一表格保留列的原文可在插入行后继续匹配。仅出现一次的段落跨过保留文字时可推断为移动。
前后各有一个段落且位置在同一正文区域或同一表格位置时可推断为替换。
小范围使用有计算上限的公共子序列匹配，大范围按顺序寻找两版都只出现一次的段落。
仍无法可靠配对时显示 `alignment_limited`。请通过 `--section unresolved` 查看两侧范围并人工核对，
包括其中可能同时出现的正文和表格。工具不会为这些范围猜测一一对应关系。

每份文件遵循已有的压缩包和 XML 限制，另限正文 20,000 段、收集文字 8 MiB、每段 256 KiB。
文件无效或超过限制时，命令失败且不会输出部分对比结果。

## 对比两份 Excel 文件

从 Office 1.3 起，可以问“新版预算表改了哪些地方？”，也可以运行
`office compare previous.xlsx revised.xlsx`。程序在本地读取两份文件，不重新计算公式，也不打开外部链接。

先看汇总。默认只列工作表名和单元格地址，不输出单元格内容、公式或文件路径。
工作表名也可能涉及隐私。用 `--sheet "年度预算"` 按完整名称指定工作表。
需要核对原文或公式时再加 `--values`。预览最多保留 160 个字符，截短时会标注
`clipped`。对比时仍使用完整内容。

- 工作表改名会显示为删除旧表、新增新表。即使单元格没有变化，也请检查工作表顺序、隐藏状态和工作簿的日期系统。
- 每个变化的地址只计一次。`added` 和 `removed` 表示只在一侧出现的单元格，
  包括新增或删除工作表里的非空单元格。`formula` 表示公式有变，也包括公式与常量互换。
  `cache` 表示公式文本相同，但文件里保存的结果不同。`value` 表示其余数值或类型变化。
- 文本与数字分开判断。`1.00` 和 `1e0` 视为同一个数字。
  只有样式的空单元格、格式、图表、批注和显示方式不参与对比。按坐标比较时，插入一整行可能导致大量地址发生变化。

每页默认列 20 条，可用 `--limit` 指定 1 至 100 条。若结果含 `next_offset`，
将它作为 `--offset`，并用 `--revision` 传入该页的版本标识。文件顺序、工作表选择和是否显示内容保持一致。
汇总覆盖选定范围内的全部变化。替换任一文件后需从第一页重新开始。

每份工作簿沿用 `check` 的压缩包和 XML 限制，另限 10 万个单元格元素、
10 万个共享字符串和 32 MiB 的单元格内容与公式。共享字符串每引用一次就计一次。
遇到共享公式、数组公式、数据表公式、含义不明确的地址或缺失的工作表部件时会停止对比。
命令成功表示对比已完成。查看 `different` 即可知道支持的内容中是否有变化。

### 按标识核对重新排序后的记录

从 Office 1.9 起，如果行或列移动过，可以按固定标识匹配记录。
例如，原文件的 A 列是订单号，C 列是行号，可以运行以下命令。

```sh
office compare original.xlsx update.xlsx --sheet Orders --key A,C
```

列字母以**第一份文件**为准。第二份文件按完全相同且唯一的文本列名匹配，
即使新版把行号移到了 F 列，也能找到。只用一个编号时写 `--key A`。
可指定一至四个不同的列标，例如 `A` 或 `AA`，用英文逗号分隔，中间不加空格。
两份文件都要有同名工作表。

- 默认第 1 行是表头。`--header 3` 表示两份文件都使用第 3 行。
  如果新版表头移到了第 4 行，再加 `--after-header 4`。表头上方已保存的单元格
  只计数，不参与对账。表头下方有内容的行都视为记录，合计行也在内。
- 标识的每一项都必须是非空常量。标识重复、含公式或错误值、列名不明确、
  有数据但缺少表头时，对账会停止。提示会给出文件顺序和出错位置，
  不会引用私密内容。请选择可靠的标识，没有合适标识时可按地址比较。
- 文本区分大小写并保留空格。文本 `001` 和数字 `1` 不同，数字 `1.00` 和
  `1e0` 相同。组合标识逐项比较类型和值。更改标识会记作删除一条记录并新增一条。
  非标识列改名会记作删除一列并新增一列。

先看 `rows` 和 `columns`。一条匹配记录可以同时计入 `moved` 和 `edited`。
只要行号变化就算移动，包括因插入其他记录而顺延。`unchanged` 统计字段没变的
匹配记录。`content_changed` 包含表头增删，空列也在内。`layout_changed`
覆盖行列移动、表头位置以及工作表的位置和可见性。`different` 还会考虑
`date_system_changed`。数字日期按保存的数字比较，解读前请核对日期系统。

`totals` 统计发生变化的数据单元格。`entry_count` 还包括表头增删，
加上 `--moves` 时也包括每条移动明细。结果先列出表头变化，再按原表行序列出差异，
最后列出新增记录。只要两边有对应的位置，字段就会给出新旧地址，即使之前是空白。
报告也会标明所属记录是已匹配、新增还是删除。排序后公式引用被改写仍算公式文本变化。
工具不会推断两条公式是否等价。

获得查看内容的授权后再加 `--values`，这会显示当页的列名、标识各项和变化的值或公式。
已匹配的标识沿用第一份文件的写法，预览长度限制与按地址比较相同。
用 `--offset` 和 `--revision` 翻页时，请保持标识列的顺序、表头行号和 `--moves` 设置不变。

## 检查 Excel 隐藏工作表

分享工作簿前可运行 `office check report.xlsx`。从 Office 1.2.0 开始，`sheets` 中的隐藏工作表会标有
`"visibility": "hidden"` 或 `"visibility": "veryHidden"`。两种隐藏方式都会把数据保留在文件里。
深度隐藏的工作表也不会出现在 Excel 的“取消隐藏”对话框中。

检查不会改动工作簿。JSON 报告仍包含工作表名称、首行和已保存的错误摘要，转发报告前也请检查内容。
可见工作表、无法识别的状态和旧版工具都会省略 `visibility`。仅靠这项检查无法判断文件能否安全分享。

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
