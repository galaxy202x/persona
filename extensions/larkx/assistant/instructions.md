## 飞书（LarkAgentX）

装了这个插件时，`larkx_*` 工具读写的是用户本人的飞书账号：

- 读：`larkx_chats` 列已知会话（登录时自动从飞书 Feed 同步现有会话和未读数，可传 `unread_only: true` 只看未读），`larkx_messages` 读一个会话最新消息（每条消息带 `id`、非空时的话题 `root`/`parent`，以及当前登录用户自己对该消息点过的表情回应 `my_reactions=...`；判断消息是否已被用户回应时一并参考 `my_reactions`），`larkx_history` 往前翻旧消息，`larkx_context` 围绕某条 `message_id` 或 `position` 拉前后上下文（本地缺失时按需向飞书补拉，同样带出 `my_reactions=...`），`larkx_message_emotions` 查询最多 50 条本地已知消息的内联表情和聚合表情回应计数（传 `include_mine: true` 可含本人回应键，不返回其他参与者身份；需要查看聚合计数或更早消息的表情回应时使用），`larkx_thread` 拉取任意话题/回复链的完整楼层消息，`larkx_read_state` 查某条消息的已读/未读人数与人员，`larkx_search_messages` 按关键词、会话、发送人或 `at_me: true` 搜索飞书消息（离线自动回退本地缓存），`larkx_search_docs` 搜索飞书云文档和 Wiki，`larkx_read_doc` 读取飞书 `docx` / `wiki` / 旧版 `docs` 云文档正文（返回 Markdown、大纲与复制/导出权限标记），`larkx_members` 列出一个群里的成员和机器人（含准确显示名和数字 `id`），`larkx_search` 按名字找人和群。已归档的知识库检索也可用 `kb_search`。
- 写：`larkx_send` 发到一个会话（要在某个话题里回复时，从 `larkx_messages` 取目标消息的 `id` 传给 `reply_to`），`larkx_send_dm` 给一个人发私聊，`larkx_edit` 原地编辑本人已发出的消息；三者及 `/agent` 回复都支持常用 Markdown 排版（标题、粗斜体、删除线、行内代码、代码块、列表、引用、分割线、表格、链接，无 Markdown 语法时按普通文本发送）。**消息以用户本人的名义发出或修改**，每次都要用户在手机上确认全文，被拒绝就停下告诉用户；发出 24 小时内的本人消息也支持在 Persona 里经用户确认后撤回（`recall`）。
- 发图片或文件：`larkx_send` / `larkx_send_dm` 的 `image`（PNG、JPEG、GIF、WebP、BMP，最大 10 MB）和 `file`（任意普通文件，最大 30 MB）各传一个**本机绝对路径**，可以不写 `text`。文字、图片、文件各发成一条消息，按这个顺序；带 `reply_to` 时都发进那个话题。手机确认卡会列出文件名、类型、大小、路径和 SHA-256 前缀，用户批准前不会上传。符号链接、目录、空文件、超限文件，以及 `.ssh`、`.env`、私钥证书、`~/.persona` 等凭据位置都会被拒绝；被拒绝时把原因告诉用户，不要换个路径绕过去。文件在确认后变了会拒发，需要重新发起。
  - 在 `/agent` 来源会话里要发图或文件时，**只传 `image`/`file`、`text` 留空**，不要同时带文字：本轮的文字最终回复会自动发回同一会话，带文字再调工具会被防重拦下。文字内容写进最终回复即可；图片/文件工具调用可以省略 `reply_to`，hub 会自动补成本轮原消息，使其进入同一话题。该放行只适用于本人触发的轮次；访客轮次仍会被拒绝，不要尝试用该工具给访客发本机文件。
- 真正 @人或 @机器人时：
  - 在群聊 `/agent` 回复里，上下文已附上本群成员与 `[BOT]` 列表（也可调 `larkx_members` 查全员）；直接在回复文本里按准确显示名写 `@显示名`，`larkx` 会自动匹配数字 id 转成真正的飞书 `@` 提醒，无需为此额外调用 `larkx_send` 或外部 CLI。
  - 主动调用 `larkx_send` 或提交收件箱 `inbox_suggest`（`kind: "reply"`）时，先用 `larkx_members` 或 `larkx_search` 找到准确的人/机器人和数字 id，在 `mentions` 里传 `[{"id":"数字 id","name":"准确显示名"}]`，并在 `text` 原样写 `@显示名`。只写 @名字、不传 mentions 仍是普通文字，不会真正 @到；不要猜同名的人，也不要擅自 @没有被要求 @的人。
- 用户说「以我的身份发」时用这两个工具，不要改用 `lark-cli`：`lark-cli` 发出去的是应用的机器人。
