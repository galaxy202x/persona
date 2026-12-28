(() => {
  "use strict";

  const AUTO_REFRESH_MS = 120 * 1000;
  const INITIAL_MODEL_GROUPS = 6;
  const KNOWN_RUNTIMES = ["Codex", "Claude Code", "Antigravity"];

  const ADDITIVE_FIELDS = [
    "steps",
    "out_n",
    "out",
    "reason_n",
    "active",
    "reason",
    "long4",
    "long8",
    "visible_n",
    "visible",
    "tool_n",
    "tool_steps",
    "tools",
    "multi",
    "timed_multi",
    "overlap",
    "estimate_n",
    "estimate_tokens",
    "estimate_ms",
    "ttft_n",
    "ttft_ms",
  ];

  const EFFORT_ORDER = new Map([
    ["ultra", 0],
    ["max", 1],
    ["xhigh", 2],
    ["high", 3],
    ["medium", 4],
    ["low", 5],
    ["minimal", 6],
    ["off", 7],
    ["none", 8],
    ["unknown", 9],
  ]);

  const TOP_EFFORTS = new Set(["ultra", "max", "xhigh", "high"]);

  const TREND_METRIC_META = {
    steps: { unit: "", digits: 0 },
    ttft: { unit: "s", digits: 2 },
    estimateTps: { unit: "tok/s", digits: 1 },
    outputMean: { unit: "tok", digits: 0 },
    reasonTrigger: { unit: "%", digits: 1 },
    reasonMeanActive: { unit: "tok", digits: 1 },
    long4: { unit: "", digits: 0 },
    long8: { unit: "", digits: 0 },
    visibleRate: { unit: "%", digits: 1, proxy: true },
    multiToolRate: { unit: "%", digits: 1 },
    trueOverlapRate: { unit: "%", digits: 1 },
    toolsPerToolStep: { unit: "", digits: 2 },
    tools: { unit: "", digits: 0 },
    peak: { unit: "", digits: 0 },
  };

  const TREND_METRIC_ORDER = [
    "steps",
    "ttft",
    "estimateTps",
    "reasonTrigger",
    "reasonMeanActive",
    "visibleRate",
    "multiToolRate",
    "trueOverlapRate",
    "toolsPerToolStep",
    "tools",
    "peak",
    "outputMean",
    "long4",
    "long8",
  ];

  const I18N = {
    en: {
      htmlLang: "en",
      periods: { 1: "Today", 7: "7D", 30: "30D" },
      allRuntimes: "All runtimes",
      filterRuntimeAria: "Filter by runtime",
      sortLabel: "Sort:",
      sortAria: "Sort models",
      sortAsc: "Ascending",
      sortDesc: "Descending",
      sortAscTitle: "Sort ascending (click to reverse)",
      sortDescTitle: "Sort descending (click to reverse)",
      sortByTitle: (label) => `Sort by ${label}`,
      timeRangeAria: "Time range",
      viewGuideBtn: "About view",
      viewGuideAria: "Data collection and view guide",
      refreshAria: "Refresh",
      refreshingAria: "Refreshing",
      refreshTitle: "Refresh snapshot",
      loadingText: "Loading local model telemetry…",
      retryBtn: "Retry",
      noMachinesEmpty: "No computers selected yet. Choose one or more Linux or macOS computers in Model Vitals extension settings to start collecting read-only telemetry.",
      waitingFirstSyncEmpty: "Waiting for the first sync from selected computers. Only derived numeric aggregates are collected.",
      noRecordsEmpty: "No model calls recorded for this time range and runtime.",
      bannerRefreshFailed: "Refresh failed. Showing the previous snapshot.",
      bannerPartial: "Incremental history scan is still catching up; totals are partial.",
      bannerStale: "Snapshot is over 10 minutes old. Check that your selected computers are online.",
      modelsWord: (n) => (n === 1 ? "model" : "models"),
      variantsWord: (n) => (n === 1 ? "variant" : "variants"),
      stepsWord: (n) => (n === 1 ? "step" : "steps"),
      filesWord: (n) => (n === 1 ? "file" : "files"),
      turnsWord: (n) => (n === 1 ? "turn" : "turns"),
      showFewer: "Show fewer models",
      showMore: (m, v) => `Show ${m} more ${m === 1 ? "model" : "models"} (${v} ${v === 1 ? "variant" : "variants"})`,
      footerHint: "Click any variant row to inspect daily trends and breakdown",
      updatedAt: (ts) => `Updated ${ts}`,
      methodologySummary: "Methodology & sources",
      methodologyNotes: (start, end, zone) => [
        "Steps count recognizable model output events; a single step can invoke multiple tools, and a turn often spans several steps. — means no usable sample is available. Metrics are separated by runtime and effort and grouped under each model.",
        "TTFT is the mean time from request start to first token (seconds), counted per turn with explicit first-token timing. Est. TPS divides output tokens by total step elapsed time (including queueing and setup overhead) and is best compared within the same runtime.",
        "Reasoning shows token-counted trigger rate, active mean, and ≥4k / ≥8k counts whenever reliable reasoning token counts are reported. When providers omit reasoning tokens or return placeholder zeros alongside thinking blocks, Visible proxy is displayed separately and never mixed.",
        "Multi-tool is the share of tool-using steps that invoke ≥2 tools. Measured Overlap counts only multi-tool steps where every tool call has independent start and end timestamps whose intervals strictly overlap.",
        `Aggregated from user-selected computers over Persona Link (${start} to ${end}, timezone ${zone}, 30-day rolling retention). Only derived daily numeric rows leave each computer; no prompts, messages, or file paths are transmitted.`,
      ],
      skippedErrors: (n) => `Skipped ${n} malformed log records`,
      sourcesHeading: "Runtimes",
      computersHeading: "Computers",
      machineStatus: {
        online: "Online",
        cached: "Cached (offline)",
        unavailable: "Waiting for first sync",
      },
      cols: {
        model: "Model",
        steps: "Steps",
        ttft: "TTFT",
        tps: "TPS",
        reasoning: "Reasoning",
        tools: "Tools",
      },
      legendPrefix: "Glossary",
      legendAria: "Metric glossary",
      explainAria: (label) => `Explain ${label}`,
      explainTrendAria: (label) => `Explain trend metric ${label}`,
      explainSampleAria: (label, sample) => `Explain ${label} sample size ${sample}`,
      trendMetricAria: "Daily trend metric",
      dailyTrendAria: (label) => `${label} daily trend`,
      noData: "No data",
      todayLabel: (d) => `Today (${d})`,
      estSub: "est",
      zeroActiveSub: "0 active",
      visibleProxySub: "visible proxy",
      overlapSub: (pct) => `${pct}% overlap`,
      perStepSub: (v) => `${v} /step`,
      callsSub: (v) => `${v} calls`,
      zeroToolStepsSub: "0 tool steps",
      unreportedTag: "unreported",
      noTimingTag: "no timing",
      timedSuffix: "timed",
      visibleProxyNote: "Visible proxy reflects thinking text markers only, not token count.",
      groupTitles: {
        speed: "Speed & Output",
        reasoning: "Reasoning",
        tools: "Tools & Overlap",
      },
      factLabels: {
        ttft: "TTFT",
        estimateTps: "Est. TPS",
        outputMean: "Avg Output",
        reasonTrigger: "Token Trigger",
        reasonMeanActive: "Active Mean",
        reasonLong: "Long (≥4k / ≥8k)",
        reasonUnreported: "Reasoning Tokens",
        visibleRate: "Visible Proxy",
        toolSteps: "Tool Steps",
        totalPeak: "Total / Peak",
        multiToolRate: "Multi-tool",
        trueOverlapRate: "Measured Overlap",
      },
      trendLabels: {
        steps: "Steps",
        ttft: "TTFT",
        estimateTps: "Est. TPS",
        outputMean: "Avg Output",
        reasonTrigger: "Reasoning %",
        reasonMeanActive: "Reasoning Mean",
        long4: "Reasoning ≥4k",
        long8: "Reasoning ≥8k",
        visibleRate: "Visible Proxy %",
        multiToolRate: "Multi-tool %",
        trueOverlapRate: "Measured Overlap %",
        toolsPerToolStep: "Tools / step",
        tools: "Total Tools",
        peak: "Peak Tools",
      },
      toastUpdated: "Snapshot updated",
      toastRefreshFail: (msg) => `Refresh failed: ${msg}`,
      bridgeUnavailable: "Host data bridge unavailable (requires window.persona.data.query or ui.query).",
      invalidSnapshot: "Invalid snapshot payload returned by extension.",
      loadFailed: "Failed to load Model Vitals snapshot.",
      columnInfo: {
        steps: {
          title: "Steps · Model Output Events",
          body: "Total number of model output steps. A single step may invoke multiple tools, and a conversation turn often includes multiple steps.",
          note: "Separated by runtime and reasoning effort; — indicates no records.",
        },
        ttft: {
          title: "TTFT · Time to First Token",
          body: "Mean latency from request dispatch to first token (seconds).",
          note: "Measured over turns carrying explicit first-token timing (e.g. n=217 means 217 timed turns); — means no timing sample, not 0s.",
        },
        tps: {
          title: "TPS · Output Throughput (Estimated)",
          body: "Estimated output tokens per second: output tokens divided by the step's total elapsed time, including queueing and setup overhead. The transcripts do not provide a separate decode-only streaming timing sample.",
          note: "Compare within the same runtime; — means no timing sample.",
        },
        reasoning: {
          title: "Reasoning · Thinking Behavior",
          body: "Shows reasoning-token trigger rate and active mean when reliable counts exist; otherwise shows visible thinking text ratio (visible proxy).",
          note: "Token-counted and proxy metrics are never mixed; 0% means counted with zero triggers, — means unreported.",
        },
        tools: {
          title: "Tools · Multi-tool & Parallel Overlap",
          body: "multi is the share of tool-using steps calling ≥2 tools; overlap is the share of independently timed multi-tool steps with overlapping execution intervals.",
          note: "0% multi means at most one tool per step (or no tool calls); — means no tool telemetry.",
        },
      },
      hostInfo: {
        title: "About Model Vitals",
        wide: true,
        items: [
          {
            label: "Read-only nodes: ",
            text: "Runs a pure-Go collector on computers you select in extension settings over Persona Link, reading Codex, Claude Code, and Antigravity traces without modifying files.",
          },
          {
            label: "Derived numbers only: ",
            text: "Only daily numeric counters per (model, runtime, effort) are sent to the Hub. No prompts, replies, session IDs, or file paths leave your computer.",
          },
          {
            label: "Sandboxed view: ",
            text: "This page runs in Persona's privileged web sandbox with a single read-only snapshot query and zero write actions or external network access.",
          },
          {
            label: "Standard fallback: ",
            text: "Clients without custom web views render a declarative Today summary automatically.",
          },
        ],
      },
    },
    "zh-Hans": {
      htmlLang: "zh-Hans",
      periods: { 1: "今日", 7: "7 天", 30: "30 天" },
      allRuntimes: "全部运行环境",
      filterRuntimeAria: "按运行环境筛选",
      sortLabel: "排序：",
      sortAria: "排序方式",
      sortAsc: "升序",
      sortDesc: "降序",
      sortAscTitle: "当前升序（点击切换）",
      sortDescTitle: "当前降序（点击切换）",
      sortByTitle: (label) => `按 ${label} 排序`,
      timeRangeAria: "统计周期",
      viewGuideBtn: "页面说明",
      viewGuideAria: "数据采集与视图说明",
      refreshAria: "刷新",
      refreshingAria: "正在刷新",
      refreshTitle: "刷新汇总快照",
      loadingText: "正在读取模型体检统计…",
      retryBtn: "重试",
      noMachinesEmpty: "尚未选择电脑。请在「模型体检」扩展设置中选择一台或多台 Linux / macOS 电脑，以开始只读采集。",
      waitingFirstSyncEmpty: "正在等待已选电脑完成首次同步。仅汇总派生的数值统计，不上传原始对话内容。",
      noRecordsEmpty: "当前时间范围与运行环境下没有模型调用记录。",
      bannerRefreshFailed: "刷新失败，当前展示上一次汇总快照。",
      bannerPartial: "历史日志增量扫描仍在进行，当前统计尚不完整。",
      bannerStale: "汇总快照已超过 10 分钟未更新，请检查已选电脑是否在线。",
      modelsWord: () => "个模型",
      variantsWord: () => "个档位",
      stepsWord: () => "步",
      filesWord: () => "个文件",
      turnsWord: () => "轮",
      showFewer: "收起其余模型",
      showMore: (m, v) => `展开其余 ${m} 个模型（${v} 个档位）`,
      footerHint: "点击任意档位查看每日趋势与明细",
      updatedAt: (ts) => `更新于 ${ts}`,
      methodologySummary: "数据口径与日志来源",
      methodologyNotes: (start, end, zone) => [
        "Steps 为可识别的模型输出次数，单次输出可同时调用多个工具；— 表示暂无可用样本。不同 runtime 与 effort 分开统计、按模型聚拢。",
        "TTFT 为发出请求到收到第一个字的平均等待时间（秒），按带首字计时的对话轮次统计。Est. TPS 按整步耗时估算，含排队与准备开销，建议在同 runtime 内对比；日志未提供独立的吐字解码计时。",
        "Reasoning 有可靠思考 token 计数时统计触发率、触发均值及 ≥4k / ≥8k 次数；未上报计数或网关仅返回占位 0 时，单独显示 Visible proxy（日志里是否出现思考文字），两类统计不混算。",
        "Multi-tool 为调用过工具的输出中单次调用 ≥2 个工具的比例；Measured Overlap 仅在多工具具备独立起止计时时统计真正并行重叠的比例。",
        `由已选电脑通过 Persona Link 只读汇总（${start} 至 ${end}，时区 ${zone}，滚动保留近 30 天）。仅上传按天汇总的派生数值，不上传原始提示词、对话正文或文件路径。`,
      ],
      skippedErrors: (n) => `已跳过 ${n} 条异常日志记录`,
      sourcesHeading: "运行环境",
      computersHeading: "已选电脑",
      machineStatus: {
        online: "在线",
        cached: "离线（已缓存）",
        unavailable: "等待首次同步",
      },
      cols: {
        model: "模型",
        steps: "步数",
        ttft: "TTFT",
        tps: "TPS",
        reasoning: "思考",
        tools: "工具",
      },
      legendPrefix: "释义",
      legendAria: "指标释义",
      explainAria: (label) => `解释 ${label}`,
      explainTrendAria: (label) => `解释趋势指标 ${label}`,
      explainSampleAria: (label, sample) => `解释 ${label} 样本量 ${sample}`,
      trendMetricAria: "每日趋势指标",
      dailyTrendAria: (label) => `${label} 每日趋势`,
      noData: "无数据",
      todayLabel: (d) => `今日 (${d})`,
      estSub: "估算",
      zeroActiveSub: "0 触发",
      visibleProxySub: "可见思考",
      overlapSub: (pct) => `${pct}% 并行`,
      perStepSub: (v) => `${v} /步`,
      callsSub: (v) => `${v} 次调用`,
      zeroToolStepsSub: "0 次工具步",
      unreportedTag: "未上报",
      noTimingTag: "无独立计时",
      timedSuffix: "有计时",
      visibleProxyNote: "可见思考仅依据日志文本标记，不等于真实思考 token 量。",
      groupTitles: {
        speed: "速度与输出",
        reasoning: "思考行为",
        tools: "工具与并行",
      },
      factLabels: {
        ttft: "TTFT",
        estimateTps: "估算 TPS",
        outputMean: "平均输出",
        reasonTrigger: "思考触发率",
        reasonMeanActive: "触发均值",
        reasonLong: "长思考 (≥4k / ≥8k)",
        reasonUnreported: "思考 token",
        visibleRate: "可见思考",
        toolSteps: "含工具步",
        totalPeak: "总数 / 峰值",
        multiToolRate: "多工具步",
        trueOverlapRate: "实测并行率",
      },
      trendLabels: {
        steps: "步数",
        ttft: "TTFT",
        estimateTps: "估算 TPS",
        outputMean: "平均输出",
        reasonTrigger: "思考触发率 %",
        reasonMeanActive: "触发均值",
        long4: "长思考 ≥4k",
        long8: "超长思考 ≥8k",
        visibleRate: "可见思考 %",
        multiToolRate: "多工具步 %",
        trueOverlapRate: "实测并行率 %",
        toolsPerToolStep: "每工具步调用数",
        tools: "工具调用总数",
        peak: "单步工具峰值",
      },
      toastUpdated: "已更新汇总快照",
      toastRefreshFail: (msg) => `刷新失败：${msg}`,
      bridgeUnavailable: "当前宿主未提供模型体检数据桥接（需要 window.persona.data.query 或 ui.query）。",
      invalidSnapshot: "返回的快照格式无效。",
      loadFailed: "加载模型体检数据失败。",
      columnInfo: {
        steps: {
          title: "步数 · 模型输出次数",
          body: "模型输出的总次数。单次输出可以同时调用多个工具，一轮对话里常包含多次模型输出。",
          note: "不同运行环境与思考档位分开统计；— 表示暂无记录。",
        },
        ttft: {
          title: "TTFT · 首字等待时间",
          body: "发出请求到收到第一个字的平均耗时（秒）。",
          note: "按带首字计时的对话轮次统计（如 n=217 表示 217 个计时轮次）；— 表示暂无计时样本，不是 0 秒。",
        },
        tps: {
          title: "TPS · 输出速度（估算）",
          body: "估算每秒输出 token 数：输出 token 除以整步耗时，含排队和准备开销。日志未提供独立的吐字解码计时，因此没有实测 TPS。",
          note: "建议在同环境内对比；— 表示暂无计时样本。",
        },
        reasoning: {
          title: "思考 · 触发与用量",
          body: "有思考 token 计数时显示触发率和触发均值；没有计数时只显示日志里可见思考的比例（可见思考）。",
          note: "两类统计分开显示不混算；0% 表示已计数但未触发，— 表示未上报。",
        },
        tools: {
          title: "工具 · 多工具与并行",
          body: "多工具比例表示调用过工具的输出里单次调用 ≥2 个工具的占比；并行率表示有独立计时且执行时间真正重叠的比例。",
          note: "0% 可能是每次只调 1 个工具或未调用工具；— 表示无工具记录。",
        },
      },
      hostInfo: {
        title: "关于模型体检",
        wide: true,
        items: [
          {
            label: "只读节点采集：",
            text: "仅在你在扩展设置里勾选并确认的电脑上通过 Persona Link 运行纯 Go 采集程序，只读扫描 Codex、Claude Code 和 Antigravity 本地日志，不修改任何文件。",
          },
          {
            label: "仅上传派生数值：",
            text: "仅向 Hub 上报按（日期、模型、运行环境、档位）汇总的数值指标，原始提示词、对话正文和文件路径不会离开你的电脑。",
          },
          {
            label: "沙盒只读页面：",
            text: "页面运行在 Persona 隔离沙盒内，仅声明 snapshot 只读查询，无写操作也不访问外部网络。",
          },
          {
            label: "标准回退视图：",
            text: "不支持自定义网页的客户端会自动展示声明式「今日摘要」视图。",
          },
        ],
      },
    },
    ja: {
      htmlLang: "ja",
      periods: { 1: "今日", 7: "7日", 30: "30日" },
      allRuntimes: "すべてのランタイム",
      filterRuntimeAria: "ランタイムで絞り込み",
      sortLabel: "並び替え:",
      sortAria: "モデルの並び替え",
      sortAsc: "昇順",
      sortDesc: "降順",
      sortAscTitle: "昇順（クリックで反転）",
      sortDescTitle: "降順（クリックで反転）",
      sortByTitle: (label) => `${label} で並び替え`,
      timeRangeAria: "集計期間",
      viewGuideBtn: "表示ガイド",
      viewGuideAria: "データ収集と表示ガイド",
      refreshAria: "更新",
      refreshingAria: "更新中",
      refreshTitle: "スナップショットを更新",
      loadingText: "モデル統計を読み込み中…",
      retryBtn: "再試行",
      noMachinesEmpty: "コンピューターが未選択です。拡張機能の設定で 1 台以上の Linux / macOS コンピューターを選択してください。",
      waitingFirstSyncEmpty: "選択したコンピューターからの初回同期を待っています。派生数値のみを集計します。",
      noRecordsEmpty: "この期間・ランタイムではモデル呼び出し記録がありません。",
      bannerRefreshFailed: "更新に失敗しました。前回のスナップショットを表示しています。",
      bannerPartial: "履歴の増分スキャンが継続中のため、数値は暫定です。",
      bannerStale: "スナップショットの更新から 10 分以上経過しています。選択したコンピューターの接続を確認してください。",
      modelsWord: () => "モデル",
      variantsWord: () => "バリアント",
      stepsWord: () => "ステップ",
      filesWord: () => "ファイル",
      turnsWord: () => "ターン",
      showFewer: "表示を減らす",
      showMore: (m, v) => `他 ${m} モデルを表示（${v} バリアント）`,
      footerHint: "行をクリックすると日次推移と内訳を表示します",
      updatedAt: (ts) => `更新 ${ts}`,
      methodologySummary: "集計仕様とデータソース",
      methodologyNotes: (start, end, zone) => [
        "Steps は認識されたモデル出力回数です。1 回の出力で複数ツールを呼び出す場合があり、1 ターンは複数ステップを含むことがあります。— はサンプルなしを示します。",
        "TTFT はリクエスト開始から最初のトークンまでの平均遅延（秒）です。推定 TPS は出力トークン数をステップ全体の経過時間（待機・準備のオーバーヘッドを含む）で割って算出し、同一ランタイム内での比較を推奨します。ログに個別の生成時間サンプルはありません。",
        "推論トークン数が信頼できる場合は発動率・発動時平均・≥4k / ≥8k 回数を表示します。未報告またはプレースホルダー 0 の場合は可視推論（プロキシ）を分けて表示します。",
        "複数ツール率はツール呼び出しを含むステップのうち 2 個以上呼んだ割合です。実測並列率は独立した開始・終了時刻が重複した割合のみを数えます。",
        `Persona Link 経由で選択したコンピューターから集計しています（${start} 〜 ${end}、タイムゾーン ${zone}、30 日保持）。プロンプト本文やファイルパスは送信しません。`,
      ],
      skippedErrors: (n) => `不正なログ行 ${n} 件をスキップしました`,
      sourcesHeading: "ランタイム",
      computersHeading: "コンピューター",
      machineStatus: {
        online: "オンライン",
        cached: "キャッシュ（オフライン）",
        unavailable: "初回同期待ち",
      },
      cols: {
        model: "モデル",
        steps: "ステップ",
        ttft: "TTFT",
        tps: "TPS",
        reasoning: "推論",
        tools: "ツール",
      },
      legendPrefix: "用語",
      legendAria: "指標の説明",
      explainAria: (label) => `${label} の説明`,
      explainTrendAria: (label) => `推移指標 ${label} の説明`,
      explainSampleAria: (label, sample) => `${label} のサンプル数 ${sample} の説明`,
      trendMetricAria: "日次推移の指標",
      dailyTrendAria: (label) => `${label} の日次推移`,
      noData: "データなし",
      todayLabel: (d) => `今日 (${d})`,
      estSub: "推定",
      zeroActiveSub: "0 発動",
      visibleProxySub: "可視プロキシ",
      overlapSub: (pct) => `${pct}% 重複`,
      perStepSub: (v) => `${v} /ステップ`,
      callsSub: (v) => `${v} 回`,
      zeroToolStepsSub: "ツール 0 回",
      unreportedTag: "未報告",
      noTimingTag: "時刻なし",
      timedSuffix: "計測あり",
      visibleProxyNote: "可視プロキシはログ内の思考テキスト有無のみを示し、トークン数ではありません。",
      groupTitles: {
        speed: "速度・出力",
        reasoning: "推論",
        tools: "ツール・並列",
      },
      factLabels: {
        ttft: "TTFT",
        estimateTps: "推定 TPS",
        outputMean: "平均出力",
        reasonTrigger: "推論発動率",
        reasonMeanActive: "発動時平均",
        reasonLong: "長推論 (≥4k / ≥8k)",
        reasonUnreported: "推論トークン",
        visibleRate: "可視プロキシ",
        toolSteps: "ツールステップ",
        totalPeak: "合計 / 最大",
        multiToolRate: "複数ツール",
        trueOverlapRate: "実測並列率",
      },
      trendLabels: {
        steps: "ステップ",
        ttft: "TTFT",
        estimateTps: "推定 TPS",
        outputMean: "平均出力",
        reasonTrigger: "推論発動率 %",
        reasonMeanActive: "発動時平均",
        long4: "長推論 ≥4k",
        long8: "超長推論 ≥8k",
        visibleRate: "可視プロキシ %",
        multiToolRate: "複数ツール %",
        trueOverlapRate: "実測並列率 %",
        toolsPerToolStep: "ツール/ステップ",
        tools: "ツール合計",
        peak: "最大ツール数",
      },
      toastUpdated: "スナップショットを更新しました",
      toastRefreshFail: (msg) => `更新に失敗しました: ${msg}`,
      bridgeUnavailable: "ホストのデータブリッジが利用できません（window.persona.data.query または ui.query が必要です）。",
      invalidSnapshot: "スナップショットの形式が不正です。",
      loadFailed: "モデル統計の読み込みに失敗しました。",
      columnInfo: {
        steps: {
          title: "ステップ · モデル出力回数",
          body: "モデル出力の総回数です。1 回の出力で複数ツールを呼ぶことがあります。",
          note: "ランタイムと推論レベルごとに分けて集計します。— は記録なしを示します。",
        },
        ttft: {
          title: "TTFT · 初回トークン待ち時間",
          body: "リクエスト送信から最初のトークン受信までの平均時間（秒）です。",
          note: "計測があるターン数で算出します。— はサンプルなし（0 秒ではありません）。",
        },
        tps: {
          title: "TPS · 出力速度（推定）",
          body: "推定の毎秒出力トークン数です。出力トークン数をステップ全体の経過時間（待機・準備を含む）で割ります。ログに個別の生成時間サンプルはないため、実測 TPS は表示しません。",
          note: "同一ランタイム内での比較を推奨します。— は時間サンプルなしを示します。",
        },
        reasoning: {
          title: "推論 · 発動率と量",
          body: "推論トークン数がある場合は発動率と平均値を、ない場合は可視思考テキスト率（可視プロキシ）を表示します。",
          note: "2 種類は混在させません。0% は計測済みで発動なし、— は未報告です。",
        },
        tools: {
          title: "ツール · 複数呼び出しと並列",
          body: "複数ツールは 1 ステップで 2 個以上呼んだ割合、並列率は独立した時刻が実際に重複した割合です。",
          note: "0% は常に 1 ツール以下または未呼び出し、— は記録なしです。",
        },
      },
      hostInfo: {
        title: "モデルバイタルについて",
        wide: true,
        items: [
          {
            label: "読み取り専用収集: ",
            text: "拡張機能の設定で選択したコンピューター上で Persona Link 経由の読み取り専用コレクターが動作し、ファイルを変更せずログを集計します。",
          },
          {
            label: "派生数値のみ送信: ",
            text: "日次の集計数値のみを Hub へ送信します。プロンプト・応答本文・ファイルパスは送信されません。",
          },
          {
            label: "サンドボックス表示: ",
            text: "この画面は読み取り専用の snapshot クエリのみを使用し、書き込みや外部通信を行いません。",
          },
          {
            label: "標準フォールバック: ",
            text: "カスタム Web 表示に非対応のクライアントでは宣言的な今日の概要を表示します。",
          },
        ],
      },
    },
  };

  function detectLang() {
    const persona = getPersona();
    const raw =
      persona?.locale ||
      persona?.lang ||
      persona?.language ||
      (typeof navigator !== "undefined" ? navigator.language : "") ||
      "en";
    const norm = String(raw).trim().toLowerCase().replace("_", "-");
    if (norm.startsWith("zh")) return "zh-Hans";
    if (norm.startsWith("ja")) return "ja";
    return "en";
  }

  function getPersona() {
    return typeof window !== "undefined" && window.persona ? window.persona : null;
  }

  const langCode = detectLang();
  const T = I18N[langCode] || I18N.en;
  if (typeof document !== "undefined" && document.documentElement) {
    document.documentElement.lang = T.htmlLang;
  }

  const PERIOD_OPTIONS = [
    { days: 1, label: T.periods[1] },
    { days: 7, label: T.periods[7] },
    { days: 30, label: T.periods[30] },
  ];

  const SORT_COLUMNS = [
    { id: "model", label: T.cols.model, defaultAsc: true },
    { id: "steps", label: T.cols.steps, defaultAsc: false },
    { id: "ttft", label: T.cols.ttft, defaultAsc: false },
    { id: "tps", label: T.cols.tps, defaultAsc: false },
    { id: "reasoning", label: T.cols.reasoning, defaultAsc: false },
    { id: "tools", label: T.cols.tools, defaultAsc: false },
  ];

  const rootEl = document.getElementById("app");
  const popoverEl = document.getElementById("info-popover");
  const toastEl = document.getElementById("toast");

  const state = {
    loading: true,
    refreshing: false,
    error: "",
    snapshot: null,
    periodDays: 7,
    runtimeFilter: "ALL",
    sortBy: "steps",
    ascending: false,
    expandedKey: null,
    trendMetric: null,
    hoveredDayIndex: null,
    showAllModels: false,
    helpOpen: false,
    openMenuId: null,
    menuActiveIndex: -1,
    lastFetchAt: 0,
  };

  let toastTimer = null;
  let autoRefreshTimer = null;
  let activeMenuCleanup = null;
  let activeInfo = null;
  let hoverCloseTimer = null;
  let lastPointerDownType = "";

  // ── Persona Host Bridge (query + theme + invalidate only) ──

  function unwrapSnapshot(result) {
    if (result && typeof result === "object" && "data" in result && result.data && typeof result.data === "object") {
      return result.data;
    }
    return result;
  }

  function querySnapshot() {
    const persona = getPersona();
    if (persona?.data && typeof persona.data.query === "function") {
      return Promise.resolve(persona.data.query("snapshot", {})).then(unwrapSnapshot);
    }
    if (persona?.ui && typeof persona.ui.query === "function") {
      return Promise.resolve(persona.ui.query("snapshot", {})).then(unwrapSnapshot);
    }
    return Promise.reject(new Error(T.bridgeUnavailable));
  }

  function applyThemeSnapshot(theme) {
    if (!theme || typeof theme !== "object") return;
    const root = document.documentElement;
    root.classList.add("theme-switching");
    const dark = Boolean(theme.dark);
    root.dataset.scheme = dark ? "dark" : "light";
    root.style.colorScheme = dark ? "dark" : "light";
    const vars = theme.vars || theme.tokens;
    if (vars && typeof vars === "object") {
      for (const [key, value] of Object.entries(vars)) {
        if (typeof key === "string" && key.startsWith("--p-") && typeof value === "string" && value.trim()) {
          root.style.setProperty(key, value);
        }
      }
    }
    if (typeof requestAnimationFrame === "function") {
      requestAnimationFrame(() => root.classList.remove("theme-switching"));
    } else {
      root.classList.remove("theme-switching");
    }
  }

  function subscribeTheme(onChange) {
    const persona = getPersona();
    if (!persona?.theme) {
      const mq = typeof window !== "undefined" && window.matchMedia ? window.matchMedia("(prefers-color-scheme: dark)") : null;
      const emit = (dark) => {
        const snap = { dark: Boolean(dark), vars: {} };
        applyThemeSnapshot(snap);
        onChange(snap);
      };
      emit(mq ? mq.matches : false);
      if (mq && typeof mq.addEventListener === "function") {
        const handler = (ev) => emit(ev.matches);
        mq.addEventListener("change", handler);
        return () => mq.removeEventListener("change", handler);
      }
      return () => {};
    }
    const initial = {
      dark: Boolean(persona.theme.dark),
      vars: persona.theme.vars || persona.theme.tokens || {},
    };
    applyThemeSnapshot(initial);
    onChange(initial);
    if (typeof persona.theme.subscribe === "function") {
      return persona.theme.subscribe((next) => {
        const normalized = {
          dark: Boolean(next?.dark),
          vars: next?.vars || next?.tokens || {},
        };
        applyThemeSnapshot(normalized);
        onChange(normalized);
      });
    }
    return () => {};
  }

  function subscribeInvalidate(onInvalidate) {
    const persona = getPersona();
    if (persona?.events && typeof persona.events.subscribe === "function") {
      try {
        return persona.events.subscribe("ui.invalidate", () => onInvalidate());
      } catch {
        return () => {};
      }
    }
    return () => {};
  }

  // ── Timezone & Date Helpers (User/Browser Local Timezone, Zero Hardcoded Zone) ──

  function resolveDisplayZone(snap) {
    const raw = typeof snap?.zone === "string" ? snap.zone.trim() : "";
    if (raw && raw.toLowerCase() !== "local" && raw.toLowerCase() !== "auto") {
      const candidate = /^UTC([+-]\d{2}:\d{2})$/i.test(raw) ? raw.slice(3) : raw;
      try {
        new Intl.DateTimeFormat("en-US", { timeZone: candidate });
        return candidate;
      } catch {
        // Fallback to browser timezone below.
      }
    }
    try {
      const browserTz = Intl.DateTimeFormat().resolvedOptions().timeZone;
      if (browserTz) return browserTz;
    } catch {
      // Fallback to UTC.
    }
    return "UTC";
  }

  function parseYmdUtc(ymd) {
    if (typeof ymd !== "string") return null;
    const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(ymd.trim());
    if (!m) return null;
    const y = Number(m[1]);
    const mo = Number(m[2]);
    const d = Number(m[3]);
    if (mo < 1 || mo > 12 || d < 1 || d > 31) return null;
    return Date.UTC(y, mo - 1, d);
  }

  function formatYmdUtc(ms) {
    const dt = new Date(ms);
    const y = dt.getUTCFullYear();
    const m = String(dt.getUTCMonth() + 1).padStart(2, "0");
    const d = String(dt.getUTCDate()).padStart(2, "0");
    return `${y}-${m}-${d}`;
  }

  function resolveTodayYmd(snap) {
    if (snap && parseYmdUtc(snap.today) !== null) return snap.today.trim();
    const rows = Array.isArray(snap?.rows) ? snap.rows : [];
    let maxDate = "";
    for (const r of rows) {
      if (typeof r?.date === "string" && parseYmdUtc(r.date) !== null && r.date > maxDate) {
        maxDate = r.date;
      }
    }
    if (maxDate) return maxDate;
    const zone = resolveDisplayZone(snap);
    try {
      const parts = new Intl.DateTimeFormat("en-CA", {
        timeZone: zone,
        year: "numeric",
        month: "2-digit",
        day: "2-digit",
      }).formatToParts(new Date());
      const map = Object.fromEntries(parts.map((p) => [p.type, p.value]));
      return `${map.year}-${map.month}-${map.day}`;
    } catch {
      return formatYmdUtc(Date.now());
    }
  }

  function buildDateRange(todayYmd, periodDays) {
    const endMs = parseYmdUtc(todayYmd);
    if (endMs === null) return [];
    const out = [];
    for (let i = periodDays - 1; i >= 0; i -= 1) {
      out.push(formatYmdUtc(endMs - i * 86400000));
    }
    return out;
  }

  function fmtTimestamp(iso, snap, includeDate = false) {
    if (!iso || typeof iso !== "string") return "—";
    const dt = new Date(iso);
    if (Number.isNaN(dt.getTime())) return iso;
    const zone = resolveDisplayZone(snap);
    try {
      const opts = includeDate
        ? { timeZone: zone, month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hourCycle: "h23" }
        : { timeZone: zone, hour: "2-digit", minute: "2-digit", hourCycle: "h23" };
      const parts = Object.fromEntries(new Intl.DateTimeFormat("en-US", opts).formatToParts(dt).map((p) => [p.type, p.value]));
      if (includeDate && parts.month && parts.day) {
        return `${parts.month}/${parts.day} ${parts.hour}:${parts.minute}`;
      }
      return `${parts.hour}:${parts.minute}`;
    } catch {
      return iso.slice(5, 16).replace("T", " ").replace("-", "/") || iso;
    }
  }

  function shortDate(ymd) {
    if (typeof ymd !== "string" || ymd.length < 10) return String(ymd || "");
    return ymd.slice(5).replace("-", "/");
  }

  // ── Pure Aggregation & Metric Computation ──

  function nonNeg(value) {
    const n = Number(value);
    return Number.isFinite(n) && n > 0 ? n : 0;
  }

  function createEmptyAgg() {
    const acc = { peak: 0 };
    for (const f of ADDITIVE_FIELDS) acc[f] = 0;
    return acc;
  }

  function addRowToAgg(acc, row) {
    if (!row || typeof row !== "object") return acc;
    for (const f of ADDITIVE_FIELDS) {
      acc[f] += nonNeg(row[f]);
    }
    const pk = nonNeg(row.peak);
    if (pk > acc.peak) acc.peak = pk;
    return acc;
  }

  function computeMetrics(acc) {
    return {
      outputMean: acc.out_n > 0 ? acc.out / acc.out_n : null,
      reasonTrigger: acc.reason_n > 0 ? acc.active / acc.reason_n : null,
      reasonMeanActive: acc.active > 0 ? acc.reason / acc.active : null,
      visibleRate: acc.visible_n > 0 ? acc.visible / acc.visible_n : null,
      estimateTps: acc.estimate_n > 0 && acc.estimate_ms > 0 ? (1000 * acc.estimate_tokens) / acc.estimate_ms : null,
      ttft: acc.ttft_n > 0 ? acc.ttft_ms / acc.ttft_n / 1000 : null,
      multiToolRate: acc.tool_steps > 0 ? acc.multi / acc.tool_steps : null,
      toolsPerToolStep: acc.tool_steps > 0 ? acc.tools / acc.tool_steps : null,
      trueOverlapRate: acc.timed_multi > 0 ? acc.overlap / acc.timed_multi : null,
    };
  }

  function metricValue(agg, field) {
    if (!agg) return null;
    if (field === "steps") return agg.steps > 0 ? agg.steps : null;
    if (field === "long4" || field === "long8") return agg.reason_n > 0 ? agg[field] : null;
    if (field === "visible") return agg.visible_n > 0 ? agg.visible : null;
    if (field === "tools" || field === "peak") return agg.tool_n > 0 ? agg[field] : null;
    const m = computeMetrics(agg);
    return field in m ? m[field] : null;
  }

  function formatEffort(effort) {
    const raw = String(effort || "").trim();
    return raw || "unknown";
  }

  function effortRank(effort) {
    const key = String(effort || "unknown").toLowerCase();
    return EFFORT_ORDER.has(key) ? EFFORT_ORDER.get(key) : 50;
  }

  function modelDisplayName(model) {
    return String(model || "unknown").trim() || "unknown";
  }

  function variantKey(runtime, model, effort) {
    return `${runtime || "unknown"}::${model || "unknown"}::${effort || "unknown"}`;
  }

  function collectRuntimes(snap, datesSet) {
    const counts = new Map();
    for (const s of Array.isArray(snap?.sources) ? snap.sources : []) {
      if (s?.runtime) counts.set(String(s.runtime), counts.get(String(s.runtime)) || 0);
    }
    for (const r of Array.isArray(snap?.rows) ? snap.rows : []) {
      if (!r?.runtime) continue;
      const rt = String(r.runtime);
      if (!counts.has(rt)) counts.set(rt, 0);
      if (!datesSet || datesSet.has(r.date)) {
        counts.set(rt, counts.get(rt) + nonNeg(r.steps));
      }
    }
    const ordered = [];
    for (const rt of KNOWN_RUNTIMES) {
      if (counts.has(rt) || counts.size === 0) {
        ordered.push({ runtime: rt, steps: counts.get(rt) || 0 });
        counts.delete(rt);
      }
    }
    for (const rt of [...counts.keys()].sort()) {
      ordered.push({ runtime: rt, steps: counts.get(rt) || 0 });
    }
    return ordered;
  }

  function aggregateGrouped(snapshot) {
    const dates = buildDateRange(resolveTodayYmd(snapshot), state.periodDays);
    const datesSet = new Set(dates);
    const variantMap = new Map();

    for (const r of snapshot.rows || []) {
      if (!r || !datesSet.has(r.date)) continue;
      if (state.runtimeFilter !== "ALL" && r.runtime !== state.runtimeFilter) continue;
      const runtime = String(r.runtime || "unknown");
      const model = String(r.model || "unknown");
      const effort = formatEffort(r.effort);
      const key = variantKey(runtime, model, effort);
      let v = variantMap.get(key);
      if (!v) {
        v = {
          key,
          model,
          displayName: modelDisplayName(model),
          runtime,
          effort,
          total: createEmptyAgg(),
          days: new Map(),
        };
        variantMap.set(key, v);
      }
      addRowToAgg(v.total, r);
      let dayAgg = v.days.get(r.date);
      if (!dayAgg) {
        dayAgg = createEmptyAgg();
        v.days.set(r.date, dayAgg);
      }
      addRowToAgg(dayAgg, r);
    }

    const modelMap = new Map();
    let totalSteps = 0;
    let totalVariants = 0;

    for (const v of variantMap.values()) {
      if (v.total.steps <= 0) continue;
      totalSteps += v.total.steps;
      totalVariants += 1;
      let g = modelMap.get(v.model);
      if (!g) {
        g = {
          model: v.model,
          displayName: v.displayName,
          total: createEmptyAgg(),
          runtimes: new Set(),
          variants: [],
        };
        modelMap.set(v.model, g);
      }
      g.runtimes.add(v.runtime);
      g.variants.push(v);
      addRowToAgg(g.total, v.total);
    }

    const groups = [...modelMap.values()].map((g) => ({
      ...g,
      runtimes: [...g.runtimes].sort((a, b) => {
        const ia = KNOWN_RUNTIMES.indexOf(a);
        const ib = KNOWN_RUNTIMES.indexOf(b);
        if (ia !== -1 || ib !== -1) return (ia === -1 ? 99 : ia) - (ib === -1 ? 99 : ib);
        return a.localeCompare(b);
      }),
    }));

    sortModelGroups(groups, state.sortBy, state.ascending);

    return {
      dates,
      datesSet,
      groups,
      totalSteps,
      totalVariants,
    };
  }

  function sortTupleFor(agg, sortBy) {
    const m = computeMetrics(agg);
    switch (sortBy) {
      case "steps":
        return { tier: agg.steps > 0 ? 0 : 2, value: agg.steps > 0 ? agg.steps : null };
      case "ttft":
        return { tier: m.ttft !== null ? 0 : 2, value: m.ttft };
      case "tps":
        if (m.estimateTps !== null) return { tier: 0, value: m.estimateTps };
        return { tier: 2, value: null };
      case "reasoning":
        if (m.reasonTrigger !== null) return { tier: 0, value: m.reasonTrigger };
        if (m.visibleRate !== null) return { tier: 1, value: m.visibleRate };
        return { tier: 2, value: null };
      case "tools":
        if (m.multiToolRate !== null) return { tier: 0, value: m.multiToolRate };
        if (agg.tool_n > 0) return { tier: 1, value: 0 };
        return { tier: 2, value: null };
      default:
        return { tier: 0, value: agg.steps };
    }
  }

  function compareTuples(ta, tb, dir) {
    if (ta.value === null && tb.value === null) return 0;
    if (ta.value === null) return 1;
    if (tb.value === null) return -1;
    if (ta.tier !== tb.tier) return ta.tier - tb.tier;
    if (ta.value !== tb.value) return dir * (ta.value - tb.value);
    return 0;
  }

  function compareVariantsInGroup(a, b, sortBy, dir) {
    if (sortBy === "model") {
      const er = effortRank(a.effort) - effortRank(b.effort);
      if (er !== 0) return er;
      const rt = a.runtime.localeCompare(b.runtime);
      if (rt !== 0) return rt;
      return b.total.steps - a.total.steps;
    }
    const cmp = compareTuples(sortTupleFor(a.total, sortBy), sortTupleFor(b.total, sortBy), dir);
    if (cmp !== 0) return cmp;
    if (b.total.steps !== a.total.steps) return b.total.steps - a.total.steps;
    const er = effortRank(a.effort) - effortRank(b.effort);
    if (er !== 0) return er;
    return a.runtime.localeCompare(b.runtime);
  }

  function sortModelGroups(groups, sortBy, ascending) {
    const dir = ascending ? 1 : -1;
    for (const g of groups) {
      g.variants.sort((a, b) => compareVariantsInGroup(a, b, sortBy, dir));
    }
    groups.sort((a, b) => {
      if (sortBy === "model") {
        const nm = a.displayName.localeCompare(b.displayName, "en", { sensitivity: "base" });
        if (nm !== 0) return dir * nm;
        return b.total.steps - a.total.steps;
      }
      const cmp = compareTuples(sortTupleFor(a.total, sortBy), sortTupleFor(b.total, sortBy), dir);
      if (cmp !== 0) return cmp;
      if (b.total.steps !== a.total.steps) return b.total.steps - a.total.steps;
      return a.displayName.localeCompare(b.displayName, "en", { sensitivity: "base" });
    });
  }

  function fmtInt(n) {
    if (n === null || n === undefined || !Number.isFinite(n)) return "—";
    return Math.round(n).toLocaleString("en-US");
  }

  function fmtMetric(value, field, withUnit = true) {
    if (value === null || value === undefined || !Number.isFinite(value)) return "—";
    const meta = TREND_METRIC_META[field];
    if (!meta) return String(value);
    const scaled = meta.unit === "%" ? value * 100 : value;
    const numStr = meta.digits > 0 ? scaled.toFixed(meta.digits) : fmtInt(scaled);
    if (!withUnit || !meta.unit) return numStr;
    if (meta.unit === "%") return `${numStr}%`;
    if (meta.unit === "s") return `${numStr}s`;
    return `${numStr} ${meta.unit}`;
  }

  // ── Pure DOM & Namespace-Safe SVG Primitives ──

  const SVG_NS = document.getElementById("svg-ns-probe")?.namespaceURI || "";

  function el(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }

  const ICON_SHAPES = {
    chevronDown: [{ tag: "path", d: "M4 6l4 4 4-4" }],
    chevronRight: [{ tag: "path", d: "M6 4l4 4-4 4" }],
    check: [{ tag: "path", d: "M3.2 8.4l3 3 6.6-6.8" }],
    arrowUp: [
      { tag: "path", d: "M8 12.5V3.5" },
      { tag: "path", d: "M4.5 7L8 3.5 11.5 7" },
    ],
    arrowDown: [
      { tag: "path", d: "M8 3.5v9" },
      { tag: "path", d: "M4.5 9L8 12.5 11.5 9" },
    ],
    refresh: [
      { tag: "path", d: "M13 8a5 5 0 1 1-1.35-3.42" },
      { tag: "path", d: "M13 3v2.5h-2.5" },
    ],
    info: [
      { tag: "circle", cx: "8", cy: "8", r: "6.15" },
      { tag: "path", d: "M8 7.5v3.35" },
      { tag: "circle", cx: "8", cy: "5.05", r: "0.72", fill: "currentColor", stroke: "none" },
    ],
  };

  function svgIcon(name, size = 14, className = "", strokeWidth = 1.65) {
    const svg = document.createElementNS(SVG_NS, "svg");
    svg.setAttribute("width", String(size));
    svg.setAttribute("height", String(size));
    svg.setAttribute("viewBox", "0 0 16 16");
    svg.setAttribute("fill", "none");
    svg.setAttribute("stroke", "currentColor");
    svg.setAttribute("stroke-width", String(strokeWidth));
    svg.setAttribute("stroke-linecap", "round");
    svg.setAttribute("stroke-linejoin", "round");
    svg.setAttribute("aria-hidden", "true");
    if (className) svg.setAttribute("class", className);
    for (const shape of ICON_SHAPES[name] || []) {
      const node = document.createElementNS(SVG_NS, shape.tag);
      for (const [k, v] of Object.entries(shape)) {
        if (k !== "tag") node.setAttribute(k, v);
      }
      svg.append(node);
    }
    return svg;
  }

  // ── Viewport-Constrained Info Popover ──

  function clearHoverCloseTimer() {
    if (hoverCloseTimer) {
      clearTimeout(hoverCloseTimer);
      hoverCloseTimer = null;
    }
  }

  function positionPopover(triggerEl) {
    if (!popoverEl || popoverEl.hidden || !triggerEl?.isConnected) return;
    popoverEl.style.left = "0px";
    popoverEl.style.top = "0px";
    const rect = triggerEl.getBoundingClientRect();
    const popRect = popoverEl.getBoundingClientRect();
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    const margin = 12;
    const vMargin = 8;
    const gap = 6;

    let top = rect.bottom + gap;
    if (top + popRect.height > vh - vMargin && rect.top - gap - popRect.height >= vMargin) {
      top = rect.top - gap - popRect.height;
    } else if (top + popRect.height > vh - vMargin) {
      top = Math.max(vMargin, vh - popRect.height - vMargin);
    }

    let left = rect.left + rect.width / 2 - popRect.width / 2;
    left = Math.max(margin, Math.min(left, vw - popRect.width - margin));

    popoverEl.style.left = `${Math.round(left)}px`;
    popoverEl.style.top = `${Math.round(top)}px`;
  }

  function renderPopoverContent(payload) {
    if (!popoverEl || !payload) return;
    popoverEl.classList.toggle("is-wide", Boolean(payload.wide));
    const frag = document.createDocumentFragment();
    if (payload.title) frag.append(el("div", "mv-pop-title", payload.title));
    if (payload.body) frag.append(el("p", "mv-pop-body", payload.body));
    if (Array.isArray(payload.items) && payload.items.length) {
      const list = el("ul", "mv-pop-list");
      for (const item of payload.items) {
        const li = el("li", "mv-pop-item");
        li.append(el("span", "mv-pop-item-k", item.label), document.createTextNode(item.text));
        list.append(li);
      }
      frag.append(list);
    }
    if (payload.note) frag.append(el("p", "mv-pop-note", payload.note));
    popoverEl.replaceChildren(frag);
  }

  function closeInfoPopover({ restoreFocus = false } = {}) {
    clearHoverCloseTimer();
    if (!activeInfo) return;
    const prevTrigger = activeInfo.triggerEl;
    if (prevTrigger) {
      prevTrigger.setAttribute("aria-expanded", "false");
      prevTrigger.removeAttribute("aria-describedby");
    }
    if (popoverEl) {
      popoverEl.hidden = true;
      popoverEl.classList.remove("is-wide");
    }
    activeInfo = null;
    if (restoreFocus && prevTrigger?.isConnected) {
      prevTrigger.focus({ preventScroll: true });
    }
  }

  function openInfoPopover(id, triggerEl, payload, { pinned = false } = {}) {
    if (!popoverEl || !triggerEl || !payload) return;
    clearHoverCloseTimer();
    if (activeInfo && activeInfo.triggerEl && activeInfo.triggerEl !== triggerEl) {
      activeInfo.triggerEl.setAttribute("aria-expanded", "false");
      activeInfo.triggerEl.removeAttribute("aria-describedby");
    }
    renderPopoverContent(payload);
    popoverEl.hidden = false;
    triggerEl.setAttribute("aria-expanded", "true");
    triggerEl.setAttribute("aria-describedby", "info-popover");
    activeInfo = { id, triggerEl, pinned, payload };
    positionPopover(triggerEl);
  }

  function attachInfoTrigger(btn, id, getPayload) {
    btn.type = "button";
    btn.setAttribute("aria-expanded", "false");
    btn.dataset.infoId = id;

    btn.addEventListener("pointerenter", (ev) => {
      if (ev.pointerType === "touch") return;
      if (state.openMenuId !== null) return;
      if (activeInfo && activeInfo.pinned) return;
      clearHoverCloseTimer();
      openInfoPopover(id, btn, getPayload(), { pinned: false });
    });

    btn.addEventListener("pointerleave", (ev) => {
      if (ev.pointerType === "touch") return;
      if (activeInfo && activeInfo.id === id && !activeInfo.pinned) {
        clearHoverCloseTimer();
        hoverCloseTimer = setTimeout(() => {
          if (activeInfo && activeInfo.id === id && !activeInfo.pinned) closeInfoPopover();
        }, 140);
      }
    });

    btn.addEventListener("pointerdown", (ev) => {
      ev.stopPropagation();
      lastPointerDownType = ev.pointerType || "mouse";
    });

    btn.addEventListener("focus", () => {
      if (lastPointerDownType === "touch") return;
      if (state.openMenuId !== null) return;
      clearHoverCloseTimer();
      if (!activeInfo || activeInfo.id !== id) {
        openInfoPopover(id, btn, getPayload(), { pinned: false });
      }
    });

    btn.addEventListener("blur", () => {
      if (activeInfo && activeInfo.id === id && !activeInfo.pinned) closeInfoPopover();
    });

    btn.addEventListener("click", (ev) => {
      ev.stopPropagation();
      ev.preventDefault();
      lastPointerDownType = "";
      if (activeInfo && activeInfo.id === id && activeInfo.pinned) {
        closeInfoPopover();
      } else {
        openInfoPopover(id, btn, getPayload(), { pinned: true });
      }
    });

    btn.addEventListener("keydown", (ev) => {
      if (ev.key === "Enter" || ev.key === " ") ev.stopPropagation();
    });

    return btn;
  }

  function createInfoButton({ id, ariaLabel, getPayload, size = 13, className = "" }) {
    const btn = el("button", `mv-info-btn${className ? ` ${className}` : ""}`);
    btn.setAttribute("aria-label", ariaLabel);
    btn.append(svgIcon("info", size, "", 1.4));
    return attachInfoTrigger(btn, id, getPayload);
  }

  if (popoverEl) {
    popoverEl.addEventListener("pointerenter", () => clearHoverCloseTimer());
    popoverEl.addEventListener("pointerleave", (ev) => {
      if (ev.pointerType === "touch") return;
      if (activeInfo && !activeInfo.pinned) {
        clearHoverCloseTimer();
        hoverCloseTimer = setTimeout(() => {
          if (activeInfo && !activeInfo.pinned) closeInfoPopover();
        }, 120);
      }
    });
  }

  if (typeof document !== "undefined") {
    document.addEventListener(
      "pointerdown",
      (ev) => {
        if (!activeInfo) return;
        if (popoverEl?.contains(ev.target) || activeInfo.triggerEl?.contains(ev.target)) return;
        closeInfoPopover();
      },
      true
    );
    document.addEventListener(
      "keydown",
      (ev) => {
        if (ev.key === "Escape" && activeInfo) {
          ev.preventDefault();
          ev.stopPropagation();
          closeInfoPopover({ restoreFocus: true });
        }
      },
      true
    );
  }

  if (typeof window !== "undefined") {
    window.addEventListener("resize", () => {
      if (activeInfo && activeInfo.triggerEl?.isConnected) positionPopover(activeInfo.triggerEl);
      else closeInfoPopover();
    });
    window.addEventListener(
      "scroll",
      () => {
        if (!activeInfo) return;
        if (!activeInfo.triggerEl?.isConnected) {
          closeInfoPopover();
          return;
        }
        const rect = activeInfo.triggerEl.getBoundingClientRect();
        if (rect.bottom < 0 || rect.top > window.innerHeight) closeInfoPopover();
        else positionPopover(activeInfo.triggerEl);
      },
      { passive: true, capture: true }
    );
  }

  // ── Dynamic Point-of-Use Metric Explanations ──

  function buildFactInfo(factId, variant) {
    const a = variant.total;
    const m = computeMetrics(a);
    const label = T.factLabels[factId] || factId;
    switch (factId) {
      case "ttft":
        return {
          title: T.columnInfo.ttft.title,
          body: T.columnInfo.ttft.body,
          note: a.ttft_n > 0 ? `n=${fmtInt(a.ttft_n)} (${fmtInt(a.steps)} ${T.stepsWord(a.steps)})` : T.columnInfo.ttft.note,
        };
      case "estimateTps":
        return {
          title: label,
          body: T.columnInfo.tps.body,
          note: a.estimate_n > 0 && a.estimate_ms > 0 ? `n=${fmtInt(a.estimate_n)} (${variant.runtime})` : T.columnInfo.tps.note,
        };
      case "outputMean":
        return {
          title: label,
          body: T.columnInfo.steps.body,
          note: a.out_n > 0 ? `n=${fmtInt(a.out_n)}` : "—",
        };
      case "reasonTrigger":
        return {
          title: label,
          body: T.columnInfo.reasoning.body,
          note: `${fmtInt(a.active)} / ${fmtInt(a.reason_n)}`,
        };
      case "reasonMeanActive":
        return {
          title: label,
          body: T.columnInfo.reasoning.body,
          note: a.active > 0 ? `n=${fmtInt(a.active)}` : "—",
        };
      case "reasonLong":
        return {
          title: label,
          body: T.columnInfo.reasoning.body,
          note: `${fmtInt(a.long4)} / ${fmtInt(a.long8)} (n=${fmtInt(a.reason_n)})`,
        };
      case "reasonUnreported":
        return {
          title: label,
          body: T.columnInfo.reasoning.body,
          note: T.columnInfo.reasoning.note,
        };
      case "visibleRate":
        return {
          title: label,
          body: T.visibleProxyNote,
          note: `${fmtInt(a.visible)} / ${fmtInt(a.visible_n)}`,
        };
      case "toolSteps":
        return {
          title: label,
          body: T.columnInfo.tools.body,
          note: a.tool_n > 0 ? `${fmtInt(a.tool_steps)} / ${fmtInt(a.tool_n)}` : "—",
        };
      case "totalPeak":
        return {
          title: label,
          body: T.columnInfo.tools.body,
          note: m.toolsPerToolStep !== null ? `${m.toolsPerToolStep.toFixed(2)}/step` : `${fmtInt(a.tools)} / ${fmtInt(a.peak)}`,
        };
      case "multiToolRate":
        return {
          title: label,
          body: T.columnInfo.tools.body,
          note: a.tool_steps > 0 ? `${fmtInt(a.multi)} / ${fmtInt(a.tool_steps)}` : "—",
        };
      case "trueOverlapRate":
        return {
          title: label,
          body: T.columnInfo.tools.body,
          note: a.timed_multi > 0 ? `${fmtInt(a.overlap)} / ${fmtInt(a.timed_multi)}` : T.columnInfo.tools.note,
        };
      default:
        return null;
    }
  }

  function buildSampleInfo(kind, count, steps) {
    const nStr = fmtInt(count);
    const label = T.factLabels[kind] || kind;
    return {
      title: `${label} · n=${nStr}`,
      body: `${nStr} / ${fmtInt(steps)} ${T.stepsWord(steps)}`,
    };
  }

  function buildTrendMetricInfo(metricId, variant) {
    const val = metricValue(variant.total, metricId);
    const label = T.trendLabels[metricId] || metricId;
    const base = buildFactInfo(metricId, variant);
    if (base) return base;
    return {
      title: label,
      body: T.columnInfo.steps.body,
      note: fmtMetric(val, metricId),
    };
  }

  function showToast(message) {
    if (!message || !toastEl) return;
    toastEl.textContent = message;
    toastEl.classList.add("is-visible");
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      toastEl.classList.remove("is-visible");
    }, 2200);
  }

  // ── Persona-Native Custom Dropdown Menu ──

  function closeOpenMenu(restoreFocus = false) {
    const prevId = state.openMenuId;
    if (activeMenuCleanup) {
      activeMenuCleanup();
      activeMenuCleanup = null;
    }
    if (state.openMenuId !== null) {
      state.openMenuId = null;
      state.menuActiveIndex = -1;
      render();
      if (restoreFocus && prevId) {
        const trigger = rootEl.querySelector(`[data-menu-trigger="${CSS.escape(prevId)}"]`);
        trigger?.focus({ preventScroll: true });
      }
    }
  }

  function createDropdown({ id, ariaLabel, prefix, currentLabel, options, selectedValue, align = "left", small = false, onSelect }) {
    const wrap = el("div", "mv-dropdown");
    const isOpen = state.openMenuId === id;

    const trigger = el("button", `mv-select-btn${small ? " mv-select-btn-sm" : ""}`);
    trigger.type = "button";
    trigger.setAttribute("aria-label", ariaLabel);
    trigger.setAttribute("aria-haspopup", "listbox");
    trigger.setAttribute("aria-expanded", String(isOpen));
    trigger.dataset.menuTrigger = id;
    trigger.dataset.control = `menu:${id}`;

    if (prefix) trigger.append(el("span", "mv-select-prefix", prefix));
    trigger.append(el("span", "", currentLabel), svgIcon("chevronDown", 13, "mv-chevron"));

    trigger.addEventListener("click", (ev) => {
      ev.stopPropagation();
      if (isOpen) {
        closeOpenMenu(true);
      } else {
        const selectedIdx = Math.max(0, options.findIndex((o) => o.value === selectedValue));
        state.openMenuId = id;
        state.menuActiveIndex = selectedIdx;
        render();
      }
    });

    trigger.addEventListener("keydown", (ev) => {
      if (ev.key === "ArrowDown" || ev.key === "ArrowUp") {
        ev.preventDefault();
        if (!isOpen) {
          const selectedIdx = Math.max(0, options.findIndex((o) => o.value === selectedValue));
          state.openMenuId = id;
          state.menuActiveIndex = selectedIdx;
          render();
        }
      }
    });

    wrap.append(trigger);

    if (isOpen) {
      const menu = el("div", `mv-menu${align === "right" ? " mv-menu-right" : ""}`);
      menu.setAttribute("role", "listbox");
      menu.setAttribute("aria-label", ariaLabel);
      menu.tabIndex = -1;
      menu.dataset.menuPanel = id;

      options.forEach((opt, idx) => {
        if (opt.separatorBefore) menu.append(el("div", "mv-menu-sep"));
        const item = el("button", "mv-menu-item");
        item.type = "button";
        item.setAttribute("role", "option");
        const isSelected = opt.value === selectedValue;
        item.setAttribute("aria-selected", String(isSelected));
        if (idx === state.menuActiveIndex) item.dataset.active = "true";

        item.append(el("span", "mv-menu-label", opt.label));
        if (opt.meta !== undefined && opt.meta !== null && opt.meta !== "") {
          item.append(el("span", "mv-menu-meta", opt.meta));
        }
        const checkSlot = el("span", "mv-menu-check");
        if (isSelected) checkSlot.append(svgIcon("check", 13));
        item.append(checkSlot);

        item.addEventListener("pointerenter", () => {
          if (state.menuActiveIndex !== idx) {
            state.menuActiveIndex = idx;
            menu.querySelectorAll(".mv-menu-item").forEach((n, i) => {
              if (i === idx) n.dataset.active = "true";
              else delete n.dataset.active;
            });
          }
        });

        item.addEventListener("click", (ev) => {
          ev.stopPropagation();
          state.openMenuId = null;
          state.menuActiveIndex = -1;
          onSelect(opt.value);
          render();
          const tr = rootEl.querySelector(`[data-menu-trigger="${CSS.escape(id)}"]`);
          tr?.focus({ preventScroll: true });
        });

        menu.append(item);
      });

      wrap.append(menu);

      const onDocMouseDown = (ev) => {
        if (!wrap.contains(ev.target)) closeOpenMenu(false);
      };
      const onDocKeyDown = (ev) => {
        if (state.openMenuId !== id) return;
        if (ev.key === "Escape") {
          ev.preventDefault();
          closeOpenMenu(true);
        } else if (ev.key === "Tab") {
          closeOpenMenu(false);
        } else if (ev.key === "ArrowDown") {
          ev.preventDefault();
          state.menuActiveIndex = (state.menuActiveIndex + 1) % options.length;
          render();
        } else if (ev.key === "ArrowUp") {
          ev.preventDefault();
          state.menuActiveIndex = (state.menuActiveIndex - 1 + options.length) % options.length;
          render();
        } else if (ev.key === "Home") {
          ev.preventDefault();
          state.menuActiveIndex = 0;
          render();
        } else if (ev.key === "End") {
          ev.preventDefault();
          state.menuActiveIndex = options.length - 1;
          render();
        } else if (ev.key === "Enter" || ev.key === " ") {
          ev.preventDefault();
          const chosen = options[state.menuActiveIndex];
          if (chosen) {
            state.openMenuId = null;
            state.menuActiveIndex = -1;
            onSelect(chosen.value);
            render();
            const tr = rootEl.querySelector(`[data-menu-trigger="${CSS.escape(id)}"]`);
            tr?.focus({ preventScroll: true });
          }
        }
      };
      document.addEventListener("mousedown", onDocMouseDown);
      document.addEventListener("keydown", onDocKeyDown, true);
      activeMenuCleanup = () => {
        document.removeEventListener("mousedown", onDocMouseDown);
        document.removeEventListener("keydown", onDocKeyDown, true);
      };
    }

    return wrap;
  }

  // ── Toolbar ──

  function renderToolbar(snap, datesSet) {
    const bar = el("header", "mv-toolbar");
    const left = el("div", "mv-toolbar-left");
    const right = el("div", "mv-toolbar-right");

    const runtimeList = collectRuntimes(snap, datesSet);
    const allSteps = runtimeList.reduce((acc, item) => acc + item.steps, 0);
    const runtimeOptions = [
      { value: "ALL", label: T.allRuntimes, meta: fmtInt(allSteps) },
      ...runtimeList.map((item, i) => ({
        value: item.runtime,
        label: item.runtime,
        meta: fmtInt(item.steps),
        separatorBefore: i === 0,
      })),
    ];

    left.append(
      createDropdown({
        id: "runtime",
        ariaLabel: T.filterRuntimeAria,
        currentLabel: state.runtimeFilter === "ALL" ? T.allRuntimes : state.runtimeFilter,
        options: runtimeOptions,
        selectedValue: state.runtimeFilter,
        onSelect: (val) => {
          state.runtimeFilter = val;
          state.showAllModels = false;
          state.expandedKey = null;
          state.hoveredDayIndex = null;
        },
      })
    );

    const sortMobile = el("div", "mv-sort-mobile");
    const activeSortCol = SORT_COLUMNS.find((c) => c.id === state.sortBy) || SORT_COLUMNS[1];
    sortMobile.append(
      createDropdown({
        id: "sort",
        ariaLabel: T.sortAria,
        prefix: T.sortLabel,
        currentLabel: activeSortCol.label,
        options: SORT_COLUMNS.map((c) => ({ value: c.id, label: c.label })),
        selectedValue: state.sortBy,
        onSelect: (val) => {
          const col = SORT_COLUMNS.find((c) => c.id === val);
          state.sortBy = val;
          state.ascending = col ? col.defaultAsc : false;
        },
      })
    );
    const dirBtn = el("button", "mv-icon-btn");
    dirBtn.type = "button";
    dirBtn.setAttribute("aria-label", state.ascending ? T.sortAsc : T.sortDesc);
    dirBtn.title = state.ascending ? T.sortAscTitle : T.sortDescTitle;
    dirBtn.dataset.control = "sort-dir";
    dirBtn.append(svgIcon(state.ascending ? "arrowUp" : "arrowDown", 14));
    dirBtn.addEventListener("click", () => {
      state.ascending = !state.ascending;
      render();
    });
    sortMobile.append(dirBtn);
    left.append(sortMobile);

    const seg = el("div", "mv-segmented");
    seg.setAttribute("role", "radiogroup");
    seg.setAttribute("aria-label", T.timeRangeAria);
    for (const opt of PERIOD_OPTIONS) {
      const btn = el("button", "mv-seg-btn", opt.label);
      btn.type = "button";
      btn.setAttribute("role", "radio");
      const checked = state.periodDays === opt.days;
      btn.setAttribute("aria-checked", String(checked));
      btn.tabIndex = checked ? 0 : -1;
      btn.dataset.control = `period:${opt.days}`;
      btn.addEventListener("click", () => {
        if (state.periodDays !== opt.days) {
          state.periodDays = opt.days;
          state.hoveredDayIndex = null;
          render();
        }
      });
      btn.addEventListener("keydown", (ev) => {
        const idx = PERIOD_OPTIONS.findIndex((p) => p.days === opt.days);
        let next = -1;
        if (ev.key === "ArrowRight" || ev.key === "ArrowDown") next = (idx + 1) % PERIOD_OPTIONS.length;
        else if (ev.key === "ArrowLeft" || ev.key === "ArrowUp") next = (idx - 1 + PERIOD_OPTIONS.length) % PERIOD_OPTIONS.length;
        if (next >= 0) {
          ev.preventDefault();
          state.periodDays = PERIOD_OPTIONS[next].days;
          state.hoveredDayIndex = null;
          render();
          rootEl.querySelector(`[data-control="period:${state.periodDays}"]`)?.focus({ preventScroll: true });
        }
      });
      seg.append(btn);
    }
    right.append(seg);

    const hostInfoBtn = el("button", "mv-host-info-btn");
    hostInfoBtn.setAttribute("aria-label", T.viewGuideAria);
    hostInfoBtn.dataset.control = "host-info";
    hostInfoBtn.append(svgIcon("info", 13, "", 1.45), el("span", "", T.viewGuideBtn));
    attachInfoTrigger(hostInfoBtn, "host-banner", () => T.hostInfo);
    right.append(hostInfoBtn);

    const refreshBtn = el("button", `mv-icon-btn${state.refreshing ? " is-spinning" : ""}`);
    refreshBtn.type = "button";
    refreshBtn.disabled = state.refreshing;
    refreshBtn.setAttribute("aria-label", state.refreshing ? T.refreshingAria : T.refreshAria);
    refreshBtn.title = T.refreshTitle;
    refreshBtn.dataset.control = "refresh";
    refreshBtn.append(svgIcon("refresh", 14));
    refreshBtn.addEventListener("click", () => handleRefresh(true));
    right.append(refreshBtn);

    bar.append(left, right);
    return bar;
  }

  // ── Variant Cells ──

  function renderTpsCell(agg) {
    const m = computeMetrics(agg);
    const cell = el("div", "mv-cell mv-cell-tps");
    cell.append(el("span", "mv-cell-label", T.cols.tps));

    if (m.estimateTps !== null) {
      const val = el("span", "mv-val");
      val.append(document.createTextNode(m.estimateTps.toFixed(1)), el("span", "mv-unit mv-unit-spaced", "tok/s"));
      cell.append(val);
      cell.append(el("span", "mv-sub", T.estSub));
    } else {
      cell.append(el("span", "mv-val mv-val-missing", "—"));
    }
    return cell;
  }

  function renderReasoningCell(agg) {
    const m = computeMetrics(agg);
    const cell = el("div", "mv-cell mv-cell-reasoning");
    cell.append(el("span", "mv-cell-label", T.cols.reasoning));

    if (m.reasonTrigger !== null) {
      const val = el("span", "mv-val");
      val.append(document.createTextNode((m.reasonTrigger * 100).toFixed(1)), el("span", "mv-unit", "%"));
      cell.append(val);
      const subText = m.reasonMeanActive !== null ? `${m.reasonMeanActive.toFixed(1)} tok` : T.zeroActiveSub;
      cell.append(el("span", "mv-sub", subText));
    } else if (m.visibleRate !== null) {
      const val = el("span", "mv-val mv-val-proxy");
      val.append(document.createTextNode((m.visibleRate * 100).toFixed(1)), el("span", "mv-unit", "%"));
      cell.append(val);
      cell.append(el("span", "mv-sub", T.visibleProxySub));
    } else {
      cell.append(el("span", "mv-val mv-val-missing", "—"));
    }
    return cell;
  }

  function renderToolsCell(agg) {
    const m = computeMetrics(agg);
    const cell = el("div", "mv-cell mv-cell-tools");
    cell.append(el("span", "mv-cell-label", T.cols.tools));

    if (m.multiToolRate !== null) {
      const val = el("span", "mv-val");
      val.append(
        document.createTextNode((m.multiToolRate * 100).toFixed(1)),
        el("span", "mv-unit", "%"),
        el("span", "mv-unit mv-unit-spaced", "multi")
      );
      cell.append(val);
      if (m.trueOverlapRate !== null) {
        cell.append(el("span", "mv-sub", T.overlapSub((m.trueOverlapRate * 100).toFixed(1))));
      } else {
        const avg = m.toolsPerToolStep !== null ? T.perStepSub(m.toolsPerToolStep.toFixed(2)) : T.callsSub(fmtInt(agg.tools));
        cell.append(el("span", "mv-sub", avg));
      }
    } else if (agg.tool_n > 0) {
      cell.append(el("span", "mv-val mv-val-missing", "0%"));
      cell.append(el("span", "mv-sub", T.zeroToolStepsSub));
    } else {
      cell.append(el("span", "mv-val mv-val-missing", "—"));
    }
    return cell;
  }

  // ── Expanded Variant Inspector ──

  function availableTrendMetrics(variant) {
    return TREND_METRIC_ORDER.filter((id) => metricValue(variant.total, id) !== null);
  }

  function defaultTrendMetric(variant, choices) {
    const map = {
      steps: ["steps"],
      ttft: ["ttft", "estimateTps", "steps"],
      tps: ["estimateTps", "steps"],
      reasoning: ["reasonTrigger", "visibleRate", "steps"],
      tools: ["multiToolRate", "trueOverlapRate", "tools", "steps"],
      model: ["steps"],
    };
    const prefs = map[state.sortBy] || ["steps"];
    for (const p of prefs) {
      if (choices.includes(p)) return p;
    }
    return choices[0] || "steps";
  }

  function renderDetail(variant, dates) {
    const a = variant.total;
    const m = computeMetrics(a);
    const box = el("div", "mv-detail");
    box.dataset.detailFor = variant.key;

    const head = el("div", "mv-detail-head");
    const idRow = el("div", "mv-detail-id");
    idRow.append(
      el("code", "mv-raw-model", variant.model),
      el("span", "mv-tag", variant.effort),
      el("span", "mv-tag", variant.runtime)
    );
    head.append(idRow);

    const choices = availableTrendMetrics(variant);
    const activeMetric = choices.includes(state.trendMetric) ? state.trendMetric : defaultTrendMetric(variant, choices);
    const meta = TREND_METRIC_META[activeMetric] || TREND_METRIC_META.steps;
    const activeLabel = T.trendLabels[activeMetric] || activeMetric;

    const actions = el("div", "mv-detail-actions");
    const readout = el("span", "mv-chart-readout");
    if (dates.length > 1) {
      const values = dates.map((d) => metricValue(variant.days.get(d), activeMetric));
      const setReadout = (idx) => {
        if (idx === null || idx < 0 || idx >= dates.length) {
          readout.textContent = `${shortDate(dates[0])} – ${shortDate(dates[dates.length - 1])}`;
          return;
        }
        const v = values[idx];
        readout.textContent = `${shortDate(dates[idx])}  ${v === null ? T.noData : fmtMetric(v, activeMetric)}`;
      };
      setReadout(state.hoveredDayIndex);
      actions.append(readout);

      const metricControl = el("div", "mv-metric-control");
      metricControl.append(
        createDropdown({
          id: `metric:${variant.key}`,
          ariaLabel: T.trendMetricAria,
          currentLabel: activeLabel,
          align: "right",
          small: true,
          options: choices.map((id) => ({
            value: id,
            label: T.trendLabels[id] || id,
            meta: fmtMetric(metricValue(a, id), id),
          })),
          selectedValue: activeMetric,
          onSelect: (val) => {
            state.trendMetric = val;
            state.hoveredDayIndex = null;
          },
        }),
        createInfoButton({
          id: `trend-metric:${variant.key}:${activeMetric}`,
          ariaLabel: T.explainTrendAria(activeLabel),
          getPayload: () => buildTrendMetricInfo(activeMetric, variant),
          size: 13,
          className: "mv-info-btn-ctrl",
        })
      );
      actions.append(metricControl);
      head.append(actions);
      box.append(head);

      const is30d = dates.length > 7;
      const nonNull = values.filter((v) => v !== null);
      const maxVal = meta.unit === "%" ? 1 : Math.max(0.001, ...nonNull);

      const scrollWrap = el("div", "mv-chart-scroll");
      const chartWrap = el("div", "mv-chart-wrap");
      const chart = el("div", `mv-chart${is30d ? " is-30d" : ""}`);
      chart.style.gridTemplateColumns = `repeat(${dates.length}, minmax(0, 1fr))`;
      chart.setAttribute("role", "img");
      chart.setAttribute("aria-label", T.dailyTrendAria(activeLabel));

      const axis = el("div", `mv-chart-axis${is30d ? " is-30d" : ""}`);
      axis.style.gridTemplateColumns = `repeat(${dates.length}, minmax(0, 1fr))`;

      const maxBarPx = is30d ? 78 : 80;
      dates.forEach((date, i) => {
        const v = values[i];
        const col = el("div", "mv-bar-col");
        col.tabIndex = 0;
        col.title = `${date}: ${v === null ? T.noData : fmtMetric(v, activeMetric)}`;
        if (state.hoveredDayIndex === i) col.dataset.active = "true";

        if (!is30d) {
          col.append(el("span", `mv-bar-val${v === null ? " is-empty" : ""}`, v === null ? "—" : fmtMetric(v, activeMetric, false)));
        }

        const bar = el("div", `mv-bar${meta.proxy ? " is-proxy" : ""}`);
        if (v !== null && v > 0) {
          bar.style.height = `${Math.max(3, Math.round((maxBarPx * v) / maxVal))}px`;
        } else if (v === 0) {
          bar.style.height = "2px";
          bar.style.opacity = "0.28";
        } else {
          bar.style.height = "0px";
        }
        col.append(bar);

        const activate = () => {
          state.hoveredDayIndex = i;
          setReadout(i);
          chart.querySelectorAll(".mv-bar-col").forEach((n, idx) => {
            if (idx === i) n.dataset.active = "true";
            else delete n.dataset.active;
          });
        };
        col.addEventListener("pointerenter", activate);
        col.addEventListener("focus", activate);
        chart.append(col);

        let tickText = "";
        if (!is30d) {
          tickText = shortDate(date);
        } else if (i === 0 || i === dates.length - 1 || i % 5 === 0) {
          tickText = i === 0 || date.slice(-2) === "01" ? shortDate(date) : date.slice(-2);
        }
        axis.append(el("span", "mv-axis-tick", tickText));
      });

      chart.addEventListener("pointerleave", () => {
        state.hoveredDayIndex = null;
        setReadout(null);
        chart.querySelectorAll(".mv-bar-col").forEach((n) => delete n.dataset.active);
      });

      chartWrap.append(chart, axis);
      scrollWrap.append(chartWrap);
      box.append(scrollWrap);
    } else {
      actions.append(el("span", "mv-chart-readout", T.todayLabel(shortDate(dates[0]))));
      head.append(actions);
      box.append(head);
    }

    const facts = el("div", "mv-facts");

    const renderFactGroup = (title, rows, note = "") => {
      const groupEl = el("div", "mv-fact-group");
      groupEl.append(el("h4", "mv-fact-group-title", title));
      const hasMeta = rows.some((r) => Boolean(r.sampleText));
      const list = el("ul", `mv-fact-list${hasMeta ? " has-meta" : ""}`);

      for (const row of rows) {
        const li = el("li", "mv-fact-row");
        const kWrap = el("span", "mv-fact-k-wrap");
        kWrap.append(el("span", "mv-fact-k", row.label));
        if (row.factId) {
          kWrap.append(
            createInfoButton({
              id: `fact:${variant.key}:${row.factId}`,
              ariaLabel: T.explainAria(row.label),
              getPayload: () => buildFactInfo(row.factId, variant),
              size: 12,
              className: "mv-info-btn-sm",
            })
          );
        }
        li.append(kWrap);

        const isMissing = row.valueText === "—";
        li.append(el("span", `mv-fact-main${isMissing ? " is-missing" : ""}`, row.valueText));

        if (hasMeta) {
          const metaCell = el("span", "mv-fact-meta");
          if (row.sampleText) {
            if (row.sampleKind && row.sampleCount > 0) {
              const sampleBtn = el("button", "mv-sample-trigger", row.sampleText);
              sampleBtn.setAttribute("aria-label", T.explainSampleAria(row.label, row.sampleText));
              attachInfoTrigger(sampleBtn, `sample:${variant.key}:${row.sampleKind}`, () =>
                buildSampleInfo(row.sampleKind, row.sampleCount, a.steps)
              );
              metaCell.append(sampleBtn);
            } else {
              metaCell.textContent = row.sampleText;
            }
          } else {
            metaCell.setAttribute("aria-hidden", "true");
          }
          li.append(metaCell);
        }

        list.append(li);
      }

      groupEl.append(list);
      if (note) groupEl.append(el("div", "mv-fact-note", note));
      return groupEl;
    };

    const gSpeed = renderFactGroup(T.groupTitles.speed, [
      {
        label: T.factLabels.ttft,
        valueText: m.ttft !== null ? `${m.ttft.toFixed(2)}s` : "—",
        sampleText: a.ttft_n ? `n=${fmtInt(a.ttft_n)}` : "",
        factId: "ttft",
        sampleKind: "ttft",
        sampleCount: a.ttft_n,
      },
      {
        label: T.factLabels.estimateTps,
        valueText: m.estimateTps !== null ? `${m.estimateTps.toFixed(1)} tok/s` : "—",
        sampleText: a.estimate_n ? `n=${fmtInt(a.estimate_n)}` : "",
        factId: "estimateTps",
        sampleKind: "estimateTps",
        sampleCount: a.estimate_n,
      },
      {
        label: T.factLabels.outputMean,
        valueText: m.outputMean !== null ? `${fmtInt(m.outputMean)} tok` : "—",
        sampleText: a.out_n ? `n=${fmtInt(a.out_n)}` : "",
        factId: "outputMean",
        sampleKind: "outputMean",
        sampleCount: a.out_n,
      },
    ]);

    const reasonRows = [];
    if (a.reason_n > 0) {
      reasonRows.push(
        {
          label: T.factLabels.reasonTrigger,
          valueText: `${(m.reasonTrigger * 100).toFixed(1)}%`,
          sampleText: `${fmtInt(a.active)}/${fmtInt(a.reason_n)}`,
          factId: "reasonTrigger",
        },
        {
          label: T.factLabels.reasonMeanActive,
          valueText: m.reasonMeanActive !== null ? `${m.reasonMeanActive.toFixed(1)} tok` : "—",
          factId: "reasonMeanActive",
        },
        {
          label: T.factLabels.reasonLong,
          valueText: `${fmtInt(a.long4)} / ${fmtInt(a.long8)}`,
          factId: "reasonLong",
        }
      );
    } else {
      reasonRows.push({
        label: T.factLabels.reasonUnreported,
        valueText: "—",
        sampleText: T.unreportedTag,
        factId: "reasonUnreported",
      });
    }
    if (a.visible_n > 0) {
      reasonRows.push({
        label: T.factLabels.visibleRate,
        valueText: `${(m.visibleRate * 100).toFixed(1)}%`,
        sampleText: `${fmtInt(a.visible)}/${fmtInt(a.visible_n)}`,
        factId: "visibleRate",
      });
    }
    const gReason = renderFactGroup(
      T.groupTitles.reasoning,
      reasonRows,
      !a.reason_n && a.visible_n > 0 ? T.visibleProxyNote : ""
    );

    const toolStepPct = a.tool_n > 0 ? `${((100 * a.tool_steps) / a.tool_n).toFixed(1)}%` : "";
    const gTools = renderFactGroup(T.groupTitles.tools, [
      {
        label: T.factLabels.toolSteps,
        valueText: a.tool_n > 0 ? fmtInt(a.tool_steps) : "—",
        sampleText: toolStepPct,
        factId: "toolSteps",
      },
      {
        label: T.factLabels.totalPeak,
        valueText: a.tool_n > 0 ? `${fmtInt(a.tools)} / ${fmtInt(a.peak)}` : "—",
        sampleText: m.toolsPerToolStep !== null ? `${m.toolsPerToolStep.toFixed(2)}/step` : "",
        factId: "totalPeak",
      },
      {
        label: T.factLabels.multiToolRate,
        valueText: m.multiToolRate !== null ? `${(m.multiToolRate * 100).toFixed(1)}%` : "—",
        sampleText: a.tool_steps ? `${fmtInt(a.multi)}/${fmtInt(a.tool_steps)}` : "",
        factId: "multiToolRate",
      },
      {
        label: T.factLabels.trueOverlapRate,
        valueText: m.trueOverlapRate !== null ? `${(m.trueOverlapRate * 100).toFixed(1)}%` : "—",
        sampleText: a.timed_multi ? `${fmtInt(a.overlap)}/${fmtInt(a.timed_multi)} ${T.timedSuffix}` : a.multi > 0 ? T.noTimingTag : "",
        factId: "trueOverlapRate",
      },
    ]);

    facts.append(gSpeed, gReason, gTools);
    box.append(facts);
    return box;
  }

  // ── Model-Grouped Table Surface ──

  function renderTableSurface(snap, groups, dates) {
    const surface = el("section", "mv-surface");
    surface.setAttribute("aria-label", "Model vitals");

    if (!groups.length) {
      const configured = Number(snap?.configured_machines || 0);
      const hasAnySync = Array.isArray(snap?.machines) && snap.machines.some((m) => Boolean(m?.synced_at));
      const msg = configured === 0 && !(snap?.rows || []).length
        ? T.noMachinesEmpty
        : configured > 0 && !hasAnySync && !(snap?.rows || []).length
          ? T.waitingFirstSyncEmpty
          : T.noRecordsEmpty;
      surface.append(el("div", "mv-empty", msg));
      return surface;
    }

    if (
      state.expandedKey &&
      groups.slice(INITIAL_MODEL_GROUPS).some((g) => g.variants.some((v) => v.key === state.expandedKey))
    ) {
      state.showAllModels = true;
    }

    const visibleGroups = state.showAllModels ? groups : groups.slice(0, INITIAL_MODEL_GROUPS);
    if (state.expandedKey && !visibleGroups.some((g) => g.variants.some((v) => v.key === state.expandedKey))) {
      state.expandedKey = null;
    }

    const thead = el("div", "mv-grid mv-thead");
    for (const col of SORT_COLUMNS) {
      const th = el("div", "mv-th");
      const btn = el("button", "mv-sort-head");
      btn.type = "button";
      btn.dataset.control = `sort:${col.id}`;
      const isCurrent = state.sortBy === col.id;
      if (isCurrent) btn.setAttribute("aria-sort", state.ascending ? "ascending" : "descending");
      btn.title = T.sortByTitle(col.label);
      btn.append(document.createTextNode(col.label));
      if (isCurrent) btn.append(svgIcon(state.ascending ? "arrowUp" : "arrowDown", 11, "mv-sort-arrow"));
      btn.addEventListener("click", () => {
        if (state.sortBy === col.id) state.ascending = !state.ascending;
        else {
          state.sortBy = col.id;
          state.ascending = col.defaultAsc;
        }
        render();
      });
      th.append(btn);
      if (T.columnInfo[col.id]) {
        th.append(
          createInfoButton({
            id: `col:${col.id}`,
            ariaLabel: T.explainAria(col.label),
            getPayload: () => T.columnInfo[col.id],
            size: 12.5,
          })
        );
      }
      thead.append(th);
    }
    surface.append(thead);

    const compactLegend = el("div", "mv-compact-legend");
    compactLegend.setAttribute("aria-label", T.legendAria);
    compactLegend.append(el("span", "mv-legend-label", T.legendPrefix));
    for (const col of SORT_COLUMNS) {
      if (!T.columnInfo[col.id]) continue;
      const chip = el("button", "mv-legend-item");
      chip.setAttribute("aria-label", T.explainAria(col.label));
      chip.append(document.createTextNode(col.label), svgIcon("info", 11.5, "", 1.45));
      attachInfoTrigger(chip, `compact:${col.id}`, () => T.columnInfo[col.id]);
      compactLegend.append(chip);
    }
    surface.append(compactLegend);

    for (const group of visibleGroups) {
      const section = el("div", "mv-group");
      section.dataset.modelGroup = group.model;

      const multiRuntime = group.runtimes.length > 1;
      const gHead = el("div", "mv-grid mv-group-head");
      const titleCell = el("div", "mv-group-title-cell");
      const nameNode = el("span", "mv-model-name", group.displayName);
      titleCell.append(nameNode);
      if (group.runtimes.length) {
        titleCell.append(el("span", "mv-model-rt", group.runtimes.join(" / ")));
      }
      gHead.append(titleCell);
      gHead.append(el("span", "mv-group-steps", fmtInt(group.total.steps)));
      gHead.append(
        el("span", "mv-group-spacer"),
        el("span", "mv-group-spacer"),
        el("span", "mv-group-spacer"),
        el("span", "mv-group-spacer")
      );
      section.append(gHead);

      for (const variant of group.variants) {
        const isOpen = state.expandedKey === variant.key;
        const row = el("button", "mv-grid mv-row");
        row.type = "button";
        row.setAttribute("aria-expanded", String(isOpen));
        row.dataset.variantKey = variant.key;
        row.dataset.control = `row:${variant.key}`;
        row.addEventListener("click", () => {
          state.expandedKey = isOpen ? null : variant.key;
          state.trendMetric = null;
          state.hoveredDayIndex = null;
          render();
        });

        const effortCell = el("div", "mv-effort-cell");
        effortCell.append(svgIcon("chevronRight", 13, "mv-row-chevron"));
        const chip = el("span", "mv-effort-chip", variant.effort);
        if (TOP_EFFORTS.has(variant.effort.toLowerCase())) chip.dataset.tier = "top";
        effortCell.append(chip);
        if (multiRuntime) effortCell.append(el("span", "mv-row-rt", variant.runtime));
        row.append(effortCell);

        const stepsCell = el("div", "mv-cell mv-cell-steps");
        stepsCell.append(el("span", "mv-cell-label", T.cols.steps), el("span", "mv-val", fmtInt(variant.total.steps)));
        row.append(stepsCell);

        const m = computeMetrics(variant.total);
        const ttftCell = el("div", "mv-cell mv-cell-ttft");
        ttftCell.append(el("span", "mv-cell-label", T.cols.ttft));
        if (m.ttft !== null) {
          const val = el("span", "mv-val");
          val.append(document.createTextNode(m.ttft.toFixed(2)), el("span", "mv-unit", "s"));
          ttftCell.append(val);
          ttftCell.title = `TTFT: ${m.ttft.toFixed(2)}s (${fmtInt(variant.total.ttft_n)} ${T.turnsWord(variant.total.ttft_n)})`;
        } else {
          ttftCell.append(el("span", "mv-val mv-val-missing", "—"));
        }
        row.append(ttftCell);

        row.append(renderTpsCell(variant.total));
        row.append(renderReasoningCell(variant.total));
        row.append(renderToolsCell(variant.total));

        section.append(row);
        if (isOpen) section.append(renderDetail(variant, dates));
      }

      surface.append(section);
    }

    if (groups.length > INITIAL_MODEL_GROUPS) {
      const hiddenGroups = groups.slice(INITIAL_MODEL_GROUPS);
      const hiddenVariants = hiddenGroups.reduce((sum, g) => sum + g.variants.length, 0);
      const moreText = state.showAllModels ? T.showFewer : T.showMore(hiddenGroups.length, hiddenVariants);
      const moreBtn = el("button", "mv-more-btn", moreText);
      moreBtn.type = "button";
      moreBtn.dataset.control = "more";
      moreBtn.addEventListener("click", () => {
        state.showAllModels = !state.showAllModels;
        if (!state.showAllModels) {
          const kept = groups.slice(0, INITIAL_MODEL_GROUPS);
          if (state.expandedKey && !kept.some((g) => g.variants.some((v) => v.key === state.expandedKey))) {
            state.expandedKey = null;
          }
        }
        render();
      });
      surface.append(moreBtn);
    }

    return surface;
  }

  // ── Footer & Methodology Disclosure ──

  function renderMethodology(snap, dates) {
    const details = el("details", "mv-details");
    details.open = state.helpOpen;
    details.addEventListener("toggle", () => {
      if (details.isConnected) state.helpOpen = details.open;
    });
    const summary = el("summary");
    summary.append(svgIcon("chevronRight", 12, "mv-summary-chevron"), document.createTextNode(T.methodologySummary));
    details.append(summary);

    const body = el("div", "mv-help-body");
    const notes = el("div");
    const zone = resolveDisplayZone(snap);
    for (const p of T.methodologyNotes(dates[0] || "", dates[dates.length - 1] || "", zone)) {
      notes.append(el("p", "", p));
    }
    body.append(notes);

    const srcWrap = el("div", "mv-sources-list");
    for (const src of snap.sources || []) {
      const row = el("div", "mv-source-row");
      row.append(
        el("span", "", src.runtime || "unknown"),
        el("span", "mv-source-meta", `${fmtInt(src.files)} ${T.filesWord(src.files)}  ·  ${fmtTimestamp(src.last_at, snap, true)}`)
      );
      srcWrap.append(row);
    }
    if (Array.isArray(snap.machines) && snap.machines.length > 0) {
      for (const m of snap.machines) {
        const row = el("div", "mv-source-row");
        const stLabel = T.machineStatus[m.status] || m.status || "—";
        const metaText = m.synced_at ? `${stLabel}  ·  ${fmtTimestamp(m.synced_at, snap, true)}` : stLabel;
        row.append(el("span", "", m.name || "computer"), el("span", "mv-source-meta", metaText));
        srcWrap.append(row);
      }
    }
    if (snap.errors) {
      srcWrap.append(el("div", "mv-source-meta", T.skippedErrors(fmtInt(snap.errors))));
    }
    body.append(srcWrap);
    details.append(body);
    return details;
  }

  // ── Main Render ──

  function render() {
    closeInfoPopover();
    if (activeMenuCleanup) {
      activeMenuCleanup();
      activeMenuCleanup = null;
    }

    const priorControl = document.activeElement?.dataset?.control || null;
    const snap = state.snapshot;

    if (!snap) {
      const main = el("main", "mv-main");
      const empty = el("div", "mv-empty", state.error || T.loadingText);
      if (state.error) {
        const retry = el("button", "mv-retry-btn", T.retryBtn);
        retry.type = "button";
        retry.addEventListener("click", () => handleRefresh(true));
        empty.append(el("div"), retry);
      }
      main.append(empty);
      rootEl.replaceChildren(main);
      return;
    }

    const { dates, datesSet, groups, totalSteps, totalVariants } = aggregateGrouped(snap);
    const main = el("main", "mv-main");

    main.append(renderToolbar(snap, datesSet));

    const hasConfigured = Number(snap.configured_machines || 0) > 0;
    const isStale = hasConfigured && snap.generated_at && Date.now() - Date.parse(snap.generated_at) > 600000;
    if (state.error || snap.partial || isStale) {
      const banner = el("div", "mv-banner");
      banner.setAttribute("role", "status");
      banner.append(el("span", `mv-dot${state.error ? " mv-dot-error" : ""}`));
      const msg = state.error ? T.bannerRefreshFailed : snap.partial ? T.bannerPartial : T.bannerStale;
      banner.append(el("span", "", msg));
      main.append(banner);
    }

    const metaStrip = el("div", "mv-meta-strip");
    const stats = el("div", "mv-meta-stats");
    const sModels = el("span");
    sModels.append(el("strong", "mv-num", fmtInt(groups.length)), document.createTextNode(` ${T.modelsWord(groups.length)}`));
    const sVars = el("span");
    sVars.append(el("strong", "mv-num", fmtInt(totalVariants)), document.createTextNode(` ${T.variantsWord(totalVariants)}`));
    const sSteps = el("span");
    sSteps.append(el("strong", "mv-num", fmtInt(totalSteps)), document.createTextNode(` ${T.stepsWord(totalSteps)}`));
    stats.append(sModels, sVars, sSteps);

    const rangeLabel = dates.length > 1 ? `${shortDate(dates[0])} – ${shortDate(dates[dates.length - 1])}` : shortDate(dates[0]);
    metaStrip.append(stats, el("span", "mv-num", rangeLabel));
    main.append(metaStrip);

    main.append(renderTableSurface(snap, groups, dates));

    const footer = el("footer", "mv-footer");
    footer.append(
      el("span", "", T.footerHint),
      el("span", "mv-num", T.updatedAt(fmtTimestamp(snap.generated_at, snap, true)))
    );
    main.append(footer, renderMethodology(snap, dates));

    rootEl.replaceChildren(main);

    if (state.openMenuId) {
      const panel = rootEl.querySelector(`[data-menu-panel="${CSS.escape(state.openMenuId)}"]`);
      panel?.focus({ preventScroll: true });
    } else if (priorControl) {
      const prev = rootEl.querySelector(`[data-control="${CSS.escape(priorControl)}"]`);
      prev?.focus({ preventScroll: true });
    }
  }

  // ── Data Loading & 120s Visible Auto-Refresh ──

  async function loadSnapshot({ manual = false } = {}) {
    if (state.refreshing) return;
    state.refreshing = true;
    if (!state.snapshot) state.loading = true;
    render();
    try {
      const snap = await querySnapshot();
      if (!snap || !Array.isArray(snap.rows)) {
        throw new Error(T.invalidSnapshot);
      }
      state.snapshot = snap;
      state.error = "";
      state.lastFetchAt = Date.now();
      if (manual) showToast(T.toastUpdated);
    } catch (err) {
      const msg = err instanceof Error ? err.message : T.loadFailed;
      state.error = msg;
      if (state.snapshot && manual) showToast(T.toastRefreshFail(msg));
    } finally {
      state.loading = false;
      state.refreshing = false;
      render();
      scheduleAutoRefresh();
    }
  }

  function handleRefresh(manual = true) {
    void loadSnapshot({ manual });
  }

  function clearAutoRefresh() {
    if (autoRefreshTimer) {
      clearTimeout(autoRefreshTimer);
      autoRefreshTimer = null;
    }
  }

  function scheduleAutoRefresh() {
    clearAutoRefresh();
    if (typeof document !== "undefined" && document.visibilityState === "hidden") return;
    const elapsed = state.lastFetchAt > 0 ? Date.now() - state.lastFetchAt : 0;
    const wait = Math.max(5000, AUTO_REFRESH_MS - elapsed);
    autoRefreshTimer = setTimeout(() => {
      if (typeof document === "undefined" || document.visibilityState === "visible") {
        void loadSnapshot({ manual: false });
      }
    }, wait);
  }

  if (typeof document !== "undefined") {
    document.addEventListener("visibilitychange", () => {
      if (document.visibilityState === "hidden") {
        clearAutoRefresh();
      } else {
        const elapsed = Date.now() - state.lastFetchAt;
        if (state.lastFetchAt > 0 && elapsed >= AUTO_REFRESH_MS) void loadSnapshot({ manual: false });
        else scheduleAutoRefresh();
      }
    });
  }

  subscribeTheme(() => {});
  subscribeInvalidate(() => void loadSnapshot({ manual: false }));
  void loadSnapshot();
})();
