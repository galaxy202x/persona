package persona.spacepro.state

import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionKey
import persona.core.contracts.WorkState
import persona.core.contracts.api.ItemsQuery

/**
 * Web shell demo fixtures that are not part of the shared `core/demo` roster.
 *
 * The native demo intentionally keeps its own phone-oriented seeds, while the Mac Web shell demonstrates
 * the Space Pro workbench sessions. Keeping this roster local to `spacepro` prevents the shared asset and
 * its unit tests from changing.
 */
internal object SpaceProWebDemoSeed {
    val machineIds = setOf("macbook-16", "studio-m2", "office-mini")

    val machines: List<Machine> = listOf(
        Machine(
            id = "macbook-16",
            name = "MacBook Pro 16",
            kind = "mac",
            online = true,
            hostname = "alex-macbook-pro.local",
            os = "macOS 26.1",
            arch = "arm64",
            engine = "herdr",
            engineDefault = "herdr",
            claudeVersion = "1.0.118",
            herdrVersion = "0.42.0",
            nodeVersion = "22.13.0",
            lastSeen = "2026-12-26T11:30:00Z",
            manager = "assistant",
        ),
        Machine(
            id = "studio-m2",
            name = "Studio 开发机",
            kind = "mac",
            online = true,
            hostname = "studio-dev.local",
            os = "macOS 26.0",
            arch = "arm64",
            engine = "herdr",
            engineDefault = "herdr",
            claudeVersion = "1.0.118",
            herdrVersion = "0.42.0",
            nodeVersion = "22.13.0",
            lastSeen = "2026-12-26T11:29:00Z",
            manager = "assistant",
        ),
        Machine(
            id = "office-mini",
            name = "Office Mac mini",
            kind = "mac",
            online = true,
            hostname = "office-mini.local",
            os = "macOS 15.7",
            arch = "arm64",
            engine = "herdr",
            engineDefault = "herdr",
            herdrVersion = "0.41.6",
            nodeVersion = "22.11.0",
            lastSeen = "2026-12-26T11:28:00Z",
            manager = "assistant",
        ),
    )

    val sessions: List<Session> = listOf(
        agentSession(
            machineId = "macbook-16",
            sessionId = "sess-claude-ui",
            title = "修复 WebView 滚动与触控热区",
            cwd = "/home/demo/Projects/spacepro",
            repoRoot = "/home/demo/Projects/spacepro",
            branch = "feat/webview-polish",
            agent = "claude",
            agentName = "Claude Code",
            launcher = "claude-opus",
            model = "claude-opus-4-7",
            status = "blocked",
            state = "needs_you",
            updatedAt = "2026-12-26T11:28:00Z",
            stateSince = "2026-12-26T11:25:00Z",
            lastText = "我准备修改滚动条和触控命中区域，是否允许执行构建？",
            activity = "等待批准 npm run build",
            pendingInteractions = 1,
            paneId = "w1:p1",
            permissionMode = "default",
            effort = "high",
            work = WorkState(
                phase = "blocked",
                on = "user",
                needsYou = 1,
                line = "等待批准构建",
                wait = "允许运行 npm run build",
            ),
        ),
        agentSession(
            machineId = "macbook-16",
            sessionId = "sess-codex-build",
            title = "核对 PICO Space Pro 构建与安装脚本",
            cwd = "/home/demo/Projects/spacepro",
            repoRoot = "/home/demo/Projects/spacepro",
            branch = "feat/pico-space-pro",
            agent = "codex",
            agentName = "Codex",
            launcher = "codex-gpt5",
            model = "gpt-5-codex",
            status = "working",
            state = "working",
            updatedAt = "2026-12-26T11:27:00Z",
            stateSince = "2026-12-26T11:24:00Z",
            lastText = "正在核对 Gradle 任务、SDK 路径和安装脚本参数。",
            activity = "运行构建脚本静态检查",
            pendingInteractions = 0,
            paneId = "w1:p2",
            permissionMode = "workspace-write",
            effort = "medium",
            work = WorkState(phase = "working", running = 1),
        ),
        agentSession(
            machineId = "studio-m2",
            sessionId = "sess-claude-perf",
            title = "检查头显端长列表滚动性能",
            cwd = "/home/demo-dev/work/spacepro-release",
            repoRoot = "/home/demo-dev/work/spacepro-release",
            branch = "release/2026-12",
            agent = "claude",
            agentName = "Claude Code",
            launcher = "claude-sonnet",
            model = "claude-sonnet-4-6",
            status = "working",
            state = "working",
            updatedAt = "2026-12-26T11:26:00Z",
            stateSince = "2026-12-26T11:22:00Z",
            lastText = "正在比对 WebView 惯性滚动和空间窗口的触控坐标。",
            activity = "采集滚动帧耗时",
            pendingInteractions = 0,
            paneId = "w2:p1",
            permissionMode = "acceptEdits",
            effort = "medium",
            work = WorkState(phase = "working", running = 1),
        ),
    )

    val interactions: List<Interaction> = listOf(
        Interaction(
            id = "ix-approve-webview-build",
            machineId = "macbook-16",
            sessionId = "sess-claude-ui",
            sessionTitle = "修复 WebView 滚动与触控热区",
            cwd = "/home/demo/Projects/spacepro",
            kind = "permission",
            createdAt = "2026-12-26T11:26:30Z",
            toolName = "Bash",
            toolTitle = "运行构建验证",
            toolUseId = "tool-webview-build",
            summary = "Claude Code 请求运行 npm run build",
            reason = "构建 Web 资源并检查 TypeScript 输出。",
            toolInput = buildJsonObject {
                put("command", "npm run build")
                put("description", "Build web bundle")
            },
            agent = "claude",
        ),
    )

    val itemsBySession: Map<SessionKey, List<Item>> = mapOf(
        SessionKey("macbook-16", "sess-claude-ui") to listOf(
            textItem(
                id = "webview-user-1",
                seq = 1,
                ts = "2026-12-26T11:20:00Z",
                role = "user",
                text = "请排查 PICO 头显 WebView 滚动回弹与按钮触控热区偏小的问题，并跑一遍前端构建验证。",
            ),
            textItem(
                id = "webview-assistant-1",
                seq = 2,
                ts = "2026-12-26T11:21:00Z",
                role = "assistant",
                text = "我会先检查 `overflow`、惯性滚动和 44dp 命中区域，再补空间窗内的验证步骤。",
            ),
            toolItem(
                id = "webview-tool-read",
                seq = 3,
                ts = "2026-12-26T11:22:00Z",
                toolName = "Read",
                toolUseId = "tool-read-webview-css",
                command = null,
                text = "读取 WebView 样式与触控事件处理代码",
            ),
            toolResultItem(
                id = "webview-tool-result",
                seq = 4,
                ts = "2026-12-26T11:23:00Z",
                toolUseId = "tool-read-webview-css",
                text = "已定位：滚动容器缺少 overscroll 配置，底部操作区的点击热区只有 32dp。",
            ),
            textItem(
                id = "webview-assistant-2",
                seq = 5,
                ts = "2026-12-26T11:24:00Z",
                role = "assistant",
                text = "已排查并修复 WebView 滚动与触控热区：为容器增加 overscroll-behavior: contain，并将操作按钮热区扩至 44×44dp，准备执行 npm run build 验证。",
            ),
            toolItem(
                id = "webview-tool-build",
                seq = 6,
                ts = "2026-12-26T11:25:00Z",
                toolName = "Bash",
                toolUseId = "tool-webview-build",
                command = "npm run build",
                text = "准备构建 Web 资源",
            ),
        ),
        SessionKey("macbook-16", "sess-codex-build") to listOf(
            textItem(
                id = "build-user-1",
                seq = 1,
                ts = "2026-12-26T11:21:00Z",
                role = "user",
                text = "核对 PICO Space Pro 的构建与安装脚本，避免本机 SDK 路径污染验收环境。",
            ),
            textItem(
                id = "build-assistant-1",
                seq = 2,
                ts = "2026-12-26T11:24:00Z",
                role = "assistant",
                text = "正在逐项检查 Gradle 参数、APK 输出目录和 adb 安装命令。",
            ),
        ),
        SessionKey("studio-m2", "sess-claude-perf") to listOf(
            textItem(
                id = "perf-user-1",
                seq = 1,
                ts = "2026-12-26T11:22:00Z",
                role = "user",
                text = "长会话列表滚动时观察掉帧，重点看 WebView 与空间窗口合成层。",
            ),
            textItem(
                id = "perf-assistant-1",
                seq = 2,
                ts = "2026-12-26T11:25:00Z",
                role = "assistant",
                text = "先采集滚动帧耗时，再对比触控热区调整前后的输入延迟。",
            ),
        ),
    )

    val terminalOutputBySession: Map<SessionKey, String> = mapOf(
        SessionKey("macbook-16", "sess-claude-ui") to """
            $ npm run build
            > persona-web@1.0.0 build
            > tsc --noEmit && vite build

            vite v6.0.7 building for production...
            ✓ 128 modules transformed.
            dist/index.html                   1.42 kB
            dist/assets/spacepro-web.css     38.76 kB
            dist/assets/app-Cq8k2Z9m.js      421.08 kB
            ✓ built in 3.42s

            WebView scroll: overscroll-behavior: contain
            Touch target: 44 x 44 dp
            Verification: scroll gestures and edge taps pass
        """.trimIndent(),
        SessionKey("macbook-16", "sess-codex-build") to """
            $ ./gradlew :spacepro:assembleDebug
            > Configure project :spacepro
            PICO Spatial SDK 6.3.4
            > Task :spacepro:packageDebug
            BUILD SUCCESSFUL in 18s
            APK: spacepro/build/outputs/apk/debug/spacepro-debug.apk
            Install script: adb -s emulator-5554 install -r spacepro-debug.apk
        """.trimIndent(),
        SessionKey("studio-m2", "sess-claude-perf") to """
            $ python3 tools/scroll_trace.py --session sess-claude-perf
            frame count: 480
            p50: 11.8ms
            p95: 17.4ms
            dropped frames: 3
            touch hit-test misses: 0
        """.trimIndent(),
    )

    val sessionKeys: Set<SessionKey> = sessions.mapTo(HashSet()) { it.key }

    fun mergedMachines(existing: List<Machine>): List<Machine> =
        (machines + existing).distinctBy { it.id }

    fun mergedSessions(existing: List<Session>): List<Session> {
        val byKey = LinkedHashMap<SessionKey, Session>()
        existing.forEach { session -> byKey[session.key] = session }
        sessions.forEach { byKey[it.key] = it }
        return byKey.values.toList()
    }

    fun mergedInteractions(existing: List<Interaction>): List<Interaction> {
        val byId = LinkedHashMap<String, Interaction>()
        existing.forEach { interaction -> byId[interaction.id] = interaction }
        interactions.forEach { byId[it.id] = it }
        return byId.values.toList()
    }

    fun mergedItems(existing: Map<SessionKey, List<Item>>): Map<SessionKey, List<Item>> {
        val merged = LinkedHashMap(existing)
        itemsBySession.forEach { (key, items) ->
            val existingItems = merged[key].orEmpty()
            val byId = LinkedHashMap<String, Item>()
            existingItems.forEach { byId[it.id] = it }
            items.forEach { item ->
                if (item.id !in byId) byId[item.id] = item
            }
            merged[key] = byId.values.sortedBy { it.seq }
        }
        return merged
    }

    fun itemsFor(sessionKey: SessionKey, query: ItemsQuery): List<Item> {
        val all = itemsBySession[sessionKey].orEmpty().sortedBy { it.seq }
        val beforeSeq = query.beforeSeq
        val afterSeq = query.afterSeq
        val fromSeq = query.fromSeq
        val throughSeq = query.throughSeq
        val matches = all.filter {
            (beforeSeq == null || it.seq < beforeSeq) &&
                (afterSeq == null || it.seq > afterSeq) &&
                (fromSeq == null || (throughSeq != null && it.seq in fromSeq..throughSeq))
        }
        val forward = afterSeq != null || fromSeq != null
        return if (forward) matches.take(50) else matches.takeLast(50)
    }

    /** VT grids treat LF as line feed without carriage return; normalize all fixtures to CRLF before feeding. */
    fun normalizeTerminalOutput(text: String): String =
        text.replace("\r\n", "\n").replace('\r', '\n').replace("\n", "\r\n")

    private fun agentSession(
        machineId: String,
        sessionId: String,
        title: String,
        cwd: String,
        repoRoot: String,
        branch: String,
        agent: String,
        agentName: String,
        launcher: String,
        model: String,
        status: String,
        state: String,
        updatedAt: String,
        stateSince: String,
        lastText: String,
        activity: String,
        pendingInteractions: Int,
        paneId: String,
        permissionMode: String,
        effort: String,
        work: WorkState,
    ): Session = Session(
        machineId = machineId,
        sessionId = sessionId,
        title = title,
        cwd = cwd,
        repoRoot = repoRoot,
        branch = branch,
        agent = agent,
        agentName = agentName,
        launcher = launcher,
        model = model,
        status = status,
        state = state,
        updatedAt = updatedAt,
        stateSince = stateSince,
        lastText = lastText,
        activity = activity,
        pendingInteractions = pendingInteractions,
        paneId = paneId,
        permissionMode = permissionMode,
        effort = effort,
        work = work,
        capabilities = SessionCapabilities(
            read = true,
            send = true,
            interrupt = true,
            approve = true,
            terminal = true,
            modes = true,
            rename = true,
            model = true,
        ),
    )

    private fun textItem(
        id: String,
        seq: Int,
        ts: String,
        role: String,
        text: String,
    ): Item = Item(
        id = id,
        seq = seq,
        ts = ts,
        role = role,
        kind = "text",
        text = text,
    )

    private fun toolItem(
        id: String,
        seq: Int,
        ts: String,
        toolName: String,
        toolUseId: String,
        command: String?,
        text: String,
    ): Item = Item(
        id = id,
        seq = seq,
        ts = ts,
        role = "assistant",
        kind = "tool_use",
        toolName = toolName,
        toolUseId = toolUseId,
        toolInput = buildJsonObject {
            if (command != null) put("command", command)
        },
        text = text,
    )

    private fun toolResultItem(
        id: String,
        seq: Int,
        ts: String,
        toolUseId: String,
        text: String,
    ): Item = Item(
        id = id,
        seq = seq,
        ts = ts,
        role = "user",
        kind = "tool_result",
        toolUseId = toolUseId,
        text = text,
    )
}
