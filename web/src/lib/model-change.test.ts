import { describe, expect, it } from "vitest";
import { bareModel, effectiveRequestedModel, expectedReportedModel, markModelChanges, modelIdentity, replyModel, replyModelName, resolveAgyEffortVariant } from "./model-change";
import { chatLines, type ChatLine } from "./turns";
import type { Item } from "./types";

const OPUS = "claude-opus-5-5";
const SONNET = "claude-sonnet-4-5-20250929";

const user = (seq: number, text = "next", extra: Partial<Item> = {}): Item => ({ id: `u${seq}#0`, seq, role: "user", kind: "text", text, ...extra });
const said = (seq: number, model?: string, text = "an answer"): Item => ({ id: `a${seq}#0`, seq, role: "assistant", kind: "text", text, ...(model ? { model } : {}) });
const call = (seq: number, model?: string): Item => ({ id: `t${seq}#0`, seq, role: "assistant", kind: "tool_use", tool_use_id: `call${seq}`, tool_name: "Bash", tool_input: { command: "ls" }, ...(model ? { model } : {}) });
const result = (seq: number): Item => ({ id: `r${seq}#0`, seq, role: "user", kind: "tool_result", tool_use_id: `call${seq - 1}`, text: "ok" });

/** Each line as the test reads it: a segment's user text (or "-") and its mark, other lines by kind. */
function marks(lines: ChatLine[]): string[] {
  return lines.map((l) => (l.kind === "segment" ? `${l.seg.user?.text ?? "-"}${l.seg.modelChange ? ` [${l.seg.modelChange.from} → ${l.seg.modelChange.to}]` : ""}` : l.kind));
}

describe("replyModelName", () => {
  it("names every model for people, without its context-window marker (#26534)", () => {
    expect(replyModelName(OPUS)).toBe("Opus 5.5");
    expect(replyModelName(SONNET)).toBe("Sonnet 4.5");
    expect(replyModelName("claude-opus-5-5[1m]")).toBe("Opus 5.5");
    expect(replyModelName("gpt-6.1-sol")).toBe("GPT-6.1 Sol"); // as the model lists name a raw GPT id
    expect(replyModelName("glm-5.1")).toBe("GLM 5.1");
    expect(replyModelName("model_api/seed-serving-dev-test-20261128")).toBe("Seed Serving Dev Test");
  });

  it("reads through a gateway's, Bedrock's and Vertex's way of writing an id", () => {
    expect(replyModelName("us.anthropic.claude-sonnet-4-5-20250929-v1:0")).toBe("Sonnet 4.5");
    expect(replyModelName("claude-sonnet-4-5@20250929")).toBe("Sonnet 4.5");
    expect(replyModelName("vendor/glm-5.1")).toBe("GLM 5.1");
    expect(replyModelName("openrouter/anthropic/claude-opus-5-5")).toBe("Opus 5.5");
  });
});

describe("bareModel", () => {
  it.each([
    ["claude-sonnet-4-5", "claude-sonnet-4-5"],
    ["claude-sonnet-4-5-20250929", "claude-sonnet-4-5"],
    ["us.anthropic.claude-sonnet-4-5-20250929-v1:0", "claude-sonnet-4-5"],
    ["eu.anthropic.claude-sonnet-4-5-20250929-v1:0", "claude-sonnet-4-5"],
    ["global.anthropic.claude-sonnet-4-5-20250929-v1:0", "claude-sonnet-4-5"],
    ["anthropic.claude-sonnet-4-5-20250929-v2:0", "claude-sonnet-4-5"],
    ["claude-sonnet-4-5@20250929", "claude-sonnet-4-5"],
    ["publishers/anthropic/models/claude-sonnet-4-5@20250929", "claude-sonnet-4-5"],
    ["vendor/GLM-5.1", "GLM-5.1"],
    ["claude-opus-5-5-20260101[1m]", "claude-opus-5-5[1m]"],
    ["gemini-4-neon-261118", "gemini-4-neon"],
    ["gemini-4-neon-261118[1m]", "gemini-4-neon[1m]"],
    ["vendor/seed-lite-261124-1", "seed-lite"],
    ["vendor/model-alpha-261124-1[1m]", "model-alpha[1m]"],
    ["model-999999", "model-999999"],
    ["model-123456", "model-123456"],
    ["model-260015", "model-260015"],
    ["model-261301", "model-261301"],
    ["261118", "261118"],
    ["-261118", "-261118"],
    ["deepseek-v3", "deepseek-v3"], // a version in the name is the model's, not Bedrock's suffix
    ["gpt-6.1-sol", "gpt-6.1-sol"],
  ])("%s → %s", (id, bare) => expect(bareModel(id)).toBe(bare));
});

describe("modelIdentity", () => {
  it("gives every spelling of one model the same canonical id, and another model another", () => {
    const sonnet = ["claude-sonnet-4-5", "claude-sonnet-4-5-20250929", "us.anthropic.claude-sonnet-4-5-20250929-v1:0", "claude-sonnet-4-5@20250929", "CLAUDE-SONNET-4-5"];
    expect(new Set(sonnet.map((id) => modelIdentity(id).canonical))).toEqual(new Set(["claude-sonnet-4-5"]));
    expect(modelIdentity("claude-opus-5-5").canonical).not.toBe(modelIdentity("claude-sonnet-4-5").canonical);
    expect(modelIdentity("claude-opus-5-5[1m]").canonical).not.toBe(modelIdentity("claude-opus-5-5").canonical); // modelShort names it "1M"
  });

  it("works each id out once, and keeps no more than 256 of them", () => {
    const first = modelIdentity("memo-probe-0");
    expect(modelIdentity("memo-probe-0")).toBe(first);
    for (let i = 1; i <= 300; i++) modelIdentity(`memo-probe-${i}`);
    expect(modelIdentity("memo-probe-300")).toBe(modelIdentity("memo-probe-300"));
    expect(modelIdentity("memo-probe-0")).not.toBe(first); // the oldest went to make room
    expect(modelIdentity("memo-probe-0")).toEqual(first);
  });
});

describe("replyModel", () => {
  it("is the model of the exchange's latest assistant item that names one", () => {
    const [withAnswer, steps] = chatLines([user(1, "a"), call(2, OPUS), result(3), said(4, SONNET), user(5, "b"), call(6, OPUS), result(7), call(8)]);
    expect(withAnswer.kind === "segment" && replyModel(withAnswer.seg)).toBe(SONNET);
    expect(steps.kind === "segment" && replyModel(steps.seg)).toBe(OPUS);
  });

  it("counts work done after the last words: a fallback's tool calls make the exchange that model's", () => {
    const [line] = chatLines([user(1, "a"), said(2, OPUS, "Looking."), call(3, SONNET), result(4), call(5, SONNET), result(6)]);
    expect(line.kind === "segment" && line.seg.answer?.model).toBe(OPUS); // the words on screen are still Opus's
    expect(line.kind === "segment" && replyModel(line.seg)).toBe(SONNET);
  });

  it("orders blocks of one line by their index", () => {
    const blocks: Item[] = [user(1, "a"), { ...call(2, OPUS), id: "t2#0" }, { ...call(2, SONNET), id: "t2#1", tool_use_id: "call2b" }];
    const [line] = chatLines(blocks);
    expect(line.kind === "segment" && replyModel(line.seg)).toBe(SONNET);
  });
});

describe("model change divider placement", () => {
  it("marks the exchange whose reply came from another model than the previous visible reply", () => {
    const lines = chatLines([user(1, "first"), said(2, OPUS), user(3, "second"), said(4, OPUS), user(5, "third"), said(6, SONNET), user(7, "fourth"), said(8, SONNET)]);
    expect(marks(lines)).toEqual(["first", "second", `third [${OPUS} → ${SONNET}]`, "fourth"]);
  });

  it("puts nothing where a model is unknown, and compares across it with the last known one", () => {
    // older nodes send no model; Claude Code's own lines (an API error) name none
    const lines = chatLines([user(1, "first"), said(2, OPUS), user(3, "second"), said(4), user(5, "third"), said(6, SONNET)]);
    expect(marks(lines)).toEqual(["first", "second", `third [${OPUS} → ${SONNET}]`]);
    expect(marks(chatLines([user(1, "first"), said(2), user(3, "second"), said(4, SONNET)]))).toEqual(["first", "second"]);
  });

  it("never marks inside an exchange: one mark at most, before the reply, and no new lines", () => {
    // a refusal fallback moves the turn to another model halfway: the exchange is marked once, by its answer's model
    const items = [user(1, "first"), said(2, OPUS), user(3, "second"), call(4, OPUS), result(5), call(6, SONNET), result(7), said(8, SONNET)];
    const lines = chatLines(items);
    expect(marks(lines)).toEqual(["first", `second [${OPUS} → ${SONNET}]`]);
    expect(lines).toHaveLength(chatLines(items.map(({ model: _, ...it }) => it)).length);
  });

  it("treats a dated id and its alias as one model", () => {
    expect(marks(chatLines([user(1, "first"), said(2, OPUS), user(3, "second"), said(4, `${OPUS}-20260101`)]))).toEqual(["first", "second"]);
  });

  it("draws nothing between spellings of one model (alias, pinned, Bedrock, Vertex, a gateway's), and one at a real change", () => {
    const spellings = ["claude-sonnet-4-5", SONNET, "us.anthropic.claude-sonnet-4-5-20250929-v1:0", "claude-sonnet-4-5@20250929", "anthropic/claude-sonnet-4-5"];
    const items = spellings.flatMap((model, k) => [user(k * 2 + 1, `q${k}`), said(k * 2 + 2, model)]);
    expect(marks(chatLines(items))).toEqual(["q0", "q1", "q2", "q3", "q4"]);
    const changed = chatLines([...items, user(20, "q5"), said(21, "us.anthropic.claude-opus-5-5-v1:0")]);
    expect(marks(changed).at(-1)).toBe("q5 [anthropic/claude-sonnet-4-5 → us.anthropic.claude-opus-5-5-v1:0]");
    expect(marks(chatLines([user(1, "a"), said(2, "vendor/glm-5.1"), user(3, "b"), said(4, "glm-5.1"), user(5, "c"), said(6, "vendor/glm-5.2")])))
      .toEqual(["a", "b", "c [glm-5.1 → vendor/glm-5.2]"]);
    // the names keep the id's case, so only the canonical id says these are one model
    expect(marks(chatLines([user(1, "a"), said(2, "GLM-5.1"), user(3, "b"), said(4, "glm-5.1")]))).toEqual(["a", "b"]);
  });

  it("marks an exchange by the model of its latest work, not its earlier words", () => {
    const lines = chatLines([user(1, "first"), said(2, OPUS), user(3, "second"), said(4, OPUS, "Looking."), call(5, SONNET), result(6)]);
    expect(marks(lines)).toEqual(["first", `second [${OPUS} → ${SONNET}]`]);
  });

  it("skips folded rounds: they are no visible reply", () => {
    const supervise = { injected: { kind: "system", state: "supervise", line: "Review a task" } } as Partial<Item>;
    const lines = chatLines([user(1, "first"), said(2, OPUS), user(3, "check", supervise),
      { ...said(4, "claude-haiku-4-5"), narration: true }, user(5, "second"), said(6, OPUS)]);
    expect(marks(lines)).toEqual(["first", "supervision", "second"]);
  });

  it("marks the live exchange as soon as the new model's first step is in", () => {
    const lines = chatLines([user(1, "first"), said(2, OPUS), user(3, "second"), call(4, SONNET)], { live: true });
    expect(marks(lines)).toEqual(["first", `second [${OPUS} → ${SONNET}]`]);
  });

  it("puts none on the first exchange on another engine (its switch divider names the model) and compares the next with it", () => {
    const handoff = '<persona-context kind="engine-switch" title="Handoff" from="claude" to="codex" model="gpt-5.5">summary</persona-context>\n\n';
    const lines = chatLines([user(1, "first"), said(2, OPUS), user(3, `${handoff}second`), said(4, "gpt-5.5"), user(5, "third"), said(6, "gpt-5.5"), user(7, "fourth"), said(8, "gpt-5.4")]);
    expect(marks(lines)).toEqual(["first", "second", "third", "fourth [gpt-5.5 → gpt-5.4]"]);
  });

  it("leaves the lines as they are when no model changes", () => {
    const lines = chatLines([user(1, "first"), said(2, OPUS), user(3, "second"), said(4, OPUS)]);
    const again = markModelChanges(lines);
    expect(again.every((l, i) => l === lines[i])).toBe(true);
  });
});

describe("an upstream refusal's fallback and the model divider (#23233)", () => {
  const FALLBACK = "claude-opus-5";
  const refused = (seq: number, extra: Record<string, unknown> = {}): Item =>
    ({ id: `n${seq}#0`, seq, role: "system", kind: "notice", text: "refused", model_refusal: { subtype: "model_refusal_fallback", original_model: OPUS, fallback_model: FALLBACK, category: "frontier_llm", scope: "session", ...extra } }) as Item;
  const notice = (lines: ChatLine[]) => lines.find((l) => l.kind === "notice") as Extract<ChatLine, { kind: "notice" }>;

  it("puts the refusal's reason on the exchange's divider when it names the same switch, and marks the notice drawn there", () => {
    const lines = markModelChanges(chatLines([user(1, "first"), said(2, OPUS), user(3, "second"), refused(4), said(5, FALLBACK)]));
    const seg = lines.filter((l) => l.kind === "segment")[1];
    expect(seg.kind === "segment" && seg.seg.modelChange).toEqual({ from: OPUS, to: FALLBACK, refusal: { category: "frontier_llm" } });
    expect(notice(lines).onDivider).toBe(true);
  });

  it("without such a divider the notice is the switch's mark: the next reply on its model gets none", () => {
    // the fallback's own reply names no model (an error the runtime wrote), so the exchange has no divider of its own
    const lines = markModelChanges(chatLines([user(1, "first"), said(2, OPUS), user(3, "second"), refused(4), said(5), user(6, "third"), said(7, FALLBACK)]));
    expect(notice(lines).onDivider).toBeUndefined();
    expect(marks(lines)).toEqual(["first", "second", "notice", "third"]);
  });

  it("keeps a divider whose switch is another than the refusal's, with no reason, and the notice its own line", () => {
    const lines = markModelChanges(chatLines([user(1, "first"), said(2, OPUS), user(3, "second"), refused(4, { fallback_model: "claude-haiku-5-5" }), said(5, SONNET)]));
    const seg = lines.filter((l) => l.kind === "segment")[1];
    expect(seg.kind === "segment" && seg.seg.modelChange).toEqual({ from: OPUS, to: SONNET });
    expect(notice(lines).onDivider).toBeUndefined();
  });

  it("leaves a refusal without a switch alone", () => {
    const lines = markModelChanges(chatLines([user(1, "first"), said(2, OPUS), refused(3, { subtype: "model_refusal", fallback_model: undefined })]));
    expect(notice(lines).onDivider).toBeUndefined();
    expect(marks(lines)).toEqual(["first", "notice"]);
  });
});

describe("Antigravity folded variant effort resolution", () => {
  it("resolveAgyEffortVariant rewrites suffixed variants and preserves [1m], while skipping orchestrators and invalid efforts", () => {
    expect(resolveAgyEffortVariant("gemini-test-neon-medium", "xhigh")).toBe("gemini-test-neon-xhigh");
    expect(resolveAgyEffortVariant("gemini-test-neon-medium[1m]", "xhigh")).toBe("gemini-test-neon-xhigh[1m]");
    expect(resolveAgyEffortVariant("GEMINI-TEST-NEON-MEDIUM", "XHIGH")).toBe("GEMINI-TEST-NEON-xhigh");
    expect(resolveAgyEffortVariant("gemini-test-neon-xhigh", "xhigh")).toBe("gemini-test-neon-xhigh");
    expect(resolveAgyEffortVariant("gemini-test-neon-medium", "auto")).toBeUndefined();
    expect(resolveAgyEffortVariant("gemini-test-neon-medium", "")).toBeUndefined();
    expect(resolveAgyEffortVariant("gemini-test-neon-medium", "minimal")).toBeUndefined();
    expect(resolveAgyEffortVariant("gemini-pro-orchestrator-neon", "xhigh")).toBeUndefined();
    expect(resolveAgyEffortVariant("gemini-test-neon", "xhigh")).toBeUndefined();
  });

  it("effectiveRequestedModel resolves legacy misaligned agy picks while strictly preserving real downgrades", () => {
    // Legacy persisted misaligned pick (medium + xhigh) answering with xhigh -> effective asked is xhigh.
    expect(effectiveRequestedModel({
      agent: "agy",
      launcher: "agy",
      model: "gemini-test-neon-xhigh",
      requested_model: "gemini-test-neon-medium",
      model_pick: { launcher: "agy", model: "gemini-test-neon-medium", effort: "xhigh" },
    })).toBe("gemini-test-neon-xhigh");

    // Real downgrade on a legacy misaligned row (asked xhigh via pick.effort, answered medium) -> STILL resolves to xhigh!
    expect(effectiveRequestedModel({
      agent: "agy",
      launcher: "agy",
      model: "gemini-test-neon-medium",
      requested_model: "gemini-test-neon-medium",
      model_pick: { launcher: "agy", model: "gemini-test-neon-medium", effort: "xhigh" },
    })).toBe("gemini-test-neon-xhigh");

    // Real downgrade on a clean variant pick (asked xhigh, answered medium with no pick.effort) -> stays xhigh!
    expect(effectiveRequestedModel({
      agent: "agy",
      launcher: "agy",
      model: "gemini-test-neon-medium",
      requested_model: "gemini-test-neon-xhigh",
      model_pick: { launcher: "agy", model: "gemini-test-neon-xhigh" },
    })).toBe("gemini-test-neon-xhigh");

    // Pick already changed for the next turn (different from requested_model) -> must not rewrite prior requested_model.
    expect(effectiveRequestedModel({
      agent: "agy",
      launcher: "agy",
      model: "gemini-test-carbon-high",
      requested_model: "gemini-test-carbon-high",
      model_pick: { launcher: "agy", model: "gemini-test-neon-medium", effort: "xhigh" },
    })).toBe("gemini-test-carbon-high");

    // Folded canonical base pick ("gemini-test-neon" + "xhigh") resolves for both match and downgrade.
    expect(effectiveRequestedModel({
      agent: "claude",
      model: "gemini-test-neon-xhigh",
      requested_model: "gemini-test-neon",
      model_pick: { launcher: "", runtime: "claude", channel: "gw", model: "gemini-test-neon", effort: "xhigh" },
    })).toBe("gemini-test-neon-xhigh");
    expect(effectiveRequestedModel({
      agent: "claude",
      model: "gemini-test-neon-medium",
      requested_model: "gemini-test-neon",
      model_pick: { launcher: "", runtime: "claude", channel: "gw", model: "gemini-test-neon", effort: "xhigh" },
    })).toBe("gemini-test-neon-xhigh");

    // Empty requested_model (launcher default) stays empty; non-variant Claude stays untouched.
    expect(effectiveRequestedModel({
      agent: "agy",
      model: "gemini-test-neon-xhigh",
      requested_model: "",
      model_pick: { launcher: "agy", model: "gemini-test-neon-medium", effort: "xhigh" },
    })).toBe("");
    expect(effectiveRequestedModel({
      agent: "claude",
      model: OPUS,
      requested_model: OPUS,
      model_pick: { launcher: "claude", model: OPUS, effort: "high" },
    })).toBe(OPUS);
  });
});

describe("reply attribution across a zero-turn segment switch (#41644)", () => {
  const AGY = "gemini-4-neon-medium";
  const CODEX = "gpt-6.3-astra";
  const retiredAnswer = (seq: number, model = AGY): Item => ({ ...said(seq, model), retired_segment: true });
  const switchNotice = (seq: number, model: string): Item =>
    ({ id: `n${seq}#0`, seq, role: "system", kind: "notice", text: `Set model to ${model}`, model_switch: model });

  const replyModels = (items: Item[], asked?: string) =>
    chatLines(items, { asked }).flatMap((l) => (l.kind === "segment" && l.seg.replyModel ? [l.seg.replyModel] : []));

  it("does not attach the new segment's asked model to retired replies when the active segment has no turn yet", () => {
    const items = [user(1, "q1"), retiredAnswer(2), user(3, "q2"), retiredAnswer(4), user(5, "q3"), retiredAnswer(6)];
    expect(replyModels(items, CODEX)).toEqual([
      { answered: AGY },
      { answered: AGY },
      { answered: AGY },
    ]);
  });

  it("keeps every retired era quiet even when the trailing replies used different models", () => {
    const items = [user(1, "q1"), retiredAnswer(2, OPUS), user(3, "q2"), retiredAnswer(4, SONNET)];
    expect(replyModels(items, CODEX)).toEqual([
      { answered: OPUS },
      { answered: SONNET },
    ]);
  });

  it("preserves an explicit turn_model on retired replies without comparing it to the new pick", () => {
    const items = [user(1, "q1"), { ...retiredAnswer(2), turn_model: AGY }];
    expect(replyModels(items, CODEX)).toEqual([{ answered: AGY, picked: AGY }]);
  });

  it("still warns when the active segment's own reply mismatches the asked model", () => {
    const items = [user(1, "q1"), said(2, AGY)];
    expect(replyModels(items, CODEX)).toEqual([{ answered: AGY, picked: CODEX, off: true }]);
  });

  it("keeps retired history quiet and warns only on the active segment's reply after the switch", () => {
    const items = [
      user(1, "old q1"), retiredAnswer(2),
      user(3, "old q2"), retiredAnswer(4),
      user(5, "new q"), said(6, AGY),
    ];
    expect(replyModels(items, CODEX)).toEqual([
      { answered: AGY },
      { answered: AGY },
      { answered: AGY, picked: CODEX, off: true },
    ]);
  });

  it("does not stamp history while a model switch notice is pending with no new reply", () => {
    const items = [user(1, "q1"), said(2, AGY), switchNotice(3, CODEX)];
    expect(replyModels(items, CODEX)).toEqual([{ answered: AGY }]);
  });

  it("leaves retired replies unattributed when no live asked model is known", () => {
    const items = [user(1, "q1"), retiredAnswer(2), user(3, "q2"), retiredAnswer(4)];
    expect(replyModels(items)).toEqual([{ answered: AGY }, { answered: AGY }]);
  });
});

describe("provider reported_model matching (#43195)", () => {
  const ALIAS = "gateway/team-model-alpha-cc";
  const ALIAS_1M = "gateway/team-model-alpha-cc[1m]";
  const BETA = "gateway/team-model-beta-cc";
  const UPSTREAM_ALPHA = "model-alpha-20261118";
  const UPSTREAM_BETA = "model-beta-20261118";
  const switchNotice = (seq: number, model: string): Item =>
    ({ id: `n${seq}#0`, seq, role: "system", kind: "notice", text: `Set model to ${model}`, model_switch: model });
  const reportedModels = { [ALIAS]: UPSTREAM_ALPHA };

  it("resolves expectedReportedModel strictly by configured pick ID (with optional window suffix)", () => {
    expect(expectedReportedModel(ALIAS, reportedModels)).toBe(UPSTREAM_ALPHA);
    expect(expectedReportedModel(ALIAS_1M, reportedModels)).toBe(UPSTREAM_ALPHA);
    expect(expectedReportedModel(BETA, reportedModels)).toBeUndefined();
  });

  it("suppresses false-positive mismatch when answered matches configured reported_model while keeping raw IDs", () => {
    const lines = chatLines([user(1, "q1"), said(2, UPSTREAM_ALPHA)], { asked: ALIAS_1M, reportedModels });
    const models = lines.flatMap((l) => (l.kind === "segment" && l.seg.replyModel ? [l.seg.replyModel] : []));
    expect(models).toEqual([{ answered: UPSTREAM_ALPHA, picked: ALIAS_1M }]);

    // Even when upstream echoes the bare model without date suffix, sameModelId(expected, answered) matches.
    const bareLines = chatLines([user(1, "q1"), said(2, "model-alpha")], { asked: ALIAS_1M, reportedModels });
    const bareModels = bareLines.flatMap((l) => (l.kind === "segment" && l.seg.replyModel ? [l.seg.replyModel] : []));
    expect(bareModels).toEqual([{ answered: "model-alpha", picked: ALIAS_1M }]);
  });

  it("still warns on a real gateway downgrade or silent swap", () => {
    const lines = chatLines([user(1, "q1"), said(2, UPSTREAM_BETA)], { asked: ALIAS_1M, reportedModels });
    const models = lines.flatMap((l) => (l.kind === "segment" && l.seg.replyModel ? [l.seg.replyModel] : []));
    expect(models).toEqual([{ answered: UPSTREAM_BETA, picked: ALIAS_1M, off: true }]);
  });

  it("never carries an earlier model's reported_model across a model_switch to another model", () => {
    const items = [
      user(1, "q1"), said(2, UPSTREAM_ALPHA),
      switchNotice(3, BETA),
      user(4, "q2"), said(5, UPSTREAM_ALPHA),
    ];
    const lines = chatLines(items, { asked: BETA, reportedModels });
    const models = lines.flatMap((l) => (l.kind === "segment" && l.seg.replyModel ? [l.seg.replyModel] : []));
    expect(models).toEqual([
      { answered: UPSTREAM_ALPHA },
      { answered: UPSTREAM_ALPHA, picked: BETA, switched: BETA, off: true },
    ]);
  });

  it("ignores inherited Object.prototype property names and non-string runtime values without crashing (#44111)", () => {
    const inheritedPicks = ["constructor", "toString", "valueOf", "__proto__", "constructor[1m]"];
    for (const pick of inheritedPicks) {
      expect(expectedReportedModel(pick, reportedModels)).toBeUndefined();
      const lines = chatLines([user(1, "q1"), said(2, UPSTREAM_ALPHA)], { asked: pick, reportedModels });
      const models = lines.flatMap((l) => (l.kind === "segment" && l.seg.replyModel ? [l.seg.replyModel] : []));
      expect(models).toEqual([{ answered: UPSTREAM_ALPHA, picked: pick, off: true }]);
    }

    // Even when an inherited string property exists on a prototype, only own properties may match.
    const protoWithString = Object.assign(Object.create({ inheritedAlias: UPSTREAM_ALPHA }), { [ALIAS]: UPSTREAM_ALPHA }) as Record<string, string>;
    expect(expectedReportedModel("inheritedAlias", protoWithString)).toBeUndefined();
    expect(expectedReportedModel(ALIAS, protoWithString)).toBe(UPSTREAM_ALPHA);

    // Malformed non-string entries at runtime must not throw in direct or case-insensitive fallback lookups.
    const malformed = { [ALIAS]: 123, "Gateway/Mixed-Case": { bad: true } } as unknown as Record<string, string>;
    expect(expectedReportedModel(ALIAS, malformed)).toBeUndefined();
    expect(expectedReportedModel("gateway/mixed-case", malformed)).toBeUndefined();

    // Whitespace-only own exact key must fall back cleanly to valid base key.
    expect(expectedReportedModel(ALIAS_1M, { [ALIAS_1M]: "   ", [ALIAS]: UPSTREAM_ALPHA })).toBe(UPSTREAM_ALPHA);
  });
});

