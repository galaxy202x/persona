// Rewinding a Persona conversation to any point: the confirmation, the list it leads to, a turn nobody typed, a refused last turn, a
// running one, the entries that are off until Interface Layout turns them on, and a conversation that offers only the owner's
// messages. PERSONA_REWIND_SHOTS=<directory> keeps the screenshots.
import { mkdirSync } from "node:fs";
import type { Page } from "@playwright/test";
import { expect, MACHINE, MAIN_ID, MAIN_SESSION, test } from "./fixtures/mock-hub";

const OUT = process.env.PERSONA_REWIND_SHOTS;
const DESKTOP = { width: 1280, height: 860 };
const PHONE = { width: 390, height: 844 };
const SUPERVISED = { kind: "supervision", title: "Fix the flaky retry loop" };
const at = (minute: number) => new Date(Date.UTC(2026, 10, 28, 7, minute)).toISOString();

type Row = Record<string, unknown> & { id: string; seq: number };
const turn = (seq: number, id: string, text: string, reply: string, extra: Record<string, unknown> = {}): Row[] => [
  { id: `${id}#0`, seq, role: "user", kind: "text", text, ts: at(seq), ...extra },
  { id: `${id}A#0`, seq: seq + 1, role: "assistant", kind: "text", text: reply, ts: at(seq + 1), ...(extra.before_compact ? { before_compact: true } : {}) },
];

const EARLIER: Row[] = [
  ...turn(1, "trip", "Plan a weekend trip to the coast.", "Two quiet towns fit the dates.", { before_compact: true }),
  ...turn(3, "budget", "Keep it under 300.", "Both stay under 300.", { before_compact: true }),
];
const LATEST: Row[] = [
  { id: "compact#0", seq: 9, role: "system", kind: "notice", text: "Conversation summarized", ts: at(9), compact: { trigger: "auto" } },
  ...turn(10, "news", "Daily news: anything about rail strikes?", "No strikes announced for that weekend.", { source: { kind: "patrol", title: "Morning news check" } }),
  ...turn(20, "relay", "The hotel moved the check-in to 16:00.", "Noted, I will plan the first afternoon around it.", { source: { kind: "conversation", conversation_id: "other-chat", title: "Hotel booking" } }),
  ...turn(30, "sup", "Two tasks need a look.", "I checked the first one and sent it back.", { source: SUPERVISED }),
  ...turn(40, "ask", "Book the second hotel, please.", "I can book it once you confirm the dates."),
];
const REFUSED: Row[] = [
  { id: "bad#0", seq: 50, role: "user", kind: "text", text: "And check the ferry times.", ts: at(50) },
  { id: "badA#0", seq: 51, role: "assistant", kind: "text", is_error: true, ts: at(51), text: "API Error: The model can't help with this. Start a new session to continue.\n\nMessage ID: msg_1" },
];

interface Hub {
  posts: Record<string, unknown>[]; pages: string[];
  /** The conversation after its pages: turns that came later, and the transcript's token. */
  added: Row[]; history: string;
  send?: (message: Record<string, unknown>) => void;
}

function hubFor({ capabilities = {}, session = {}, refused = false, preview = {}, latest: recent = LATEST, earlier = EARLIER }: {
  latest?: Row[]; earlier?: Row[];
  capabilities?: Record<string, unknown>; session?: Record<string, unknown>; refused?: boolean; preview?: Record<string, unknown>;
}) {
  const state: Hub = { posts: [], pages: [], added: [], history: "h1" };
  const row = {
    ...MAIN_SESSION, agent: "claude", can_fork: true, ...session,
    capabilities: { read: true, send: true, interrupt: true, approve: true, rewind: true, rewind_code: false, edit_in_place: true, rewind_any_point: true, ...capabilities },
  };
  let gone: string | undefined;
  const latest = () => {
    const all = [...recent, ...(refused ? REFUSED : []), ...state.added];
    const cut = gone ? all.findIndex((it) => it.id === gone) : -1;
    return cut < 0 ? all : all.slice(0, cut);
  };
  // What the server says goes: the turns that start at the target or after it, and the rest of the turn a reply is in.
  const previewOf = (target: string) => {
    const all = latest();
    const going = all.slice(all.findIndex((it) => it.id === target));
    const started = going.filter((it) => it.role === "user");
    const by = (kind: string) => started.filter((it) => (it.source as { kind?: string } | undefined)?.kind === kind).length || undefined;
    return { target_item_id: target, mid_turn: going[0].role === "assistant" || undefined, turns: started.length, supervision: by("supervision"), relayed: by("conversation"), told_again: true, boundary: all.at(-1)!.id.split("#")[0] };
  };
  const items = `/sessions/${MACHINE.id}/${MAIN_ID}`;
  const api = ({ path, method, body, search }: { path: string; method: string; body: unknown; search: string }) => {
    if (path === "/assistant") return { body: { machine_id: MACHINE.id, main: MAIN_ID, conversations: [row], tasks: [], memory: [] } };
    if (path === "/navigation/placements") return { body: PLACEMENTS };
    if (path === "/sessions") return { body: { sessions: [row] } };
    if (path === items) return { body: { session: row } };
    if (path === `${items}/items`) {
      const query = new URLSearchParams(search);
      if (query.get("turns") === "20") state.pages.push(search);
      if (query.get("user_inputs")) return { body: { total: 0, inputs: [], history: gone ? "h2" : state.history } };
      return query.get("before_seq")
        ? { body: { items: earlier, has_more: false, history: gone ? "h2" : state.history, from_seq: 0, to_seq: (recent[0]?.seq ?? 1) - 1 } }
        : { body: { items: latest(), has_more: true, history: gone ? "h2" : state.history, from_seq: recent[0]?.seq ?? 0, to_seq: latest().at(-1)?.seq ?? 0 } };
    }
    if (path === `${items}/rewind` && method === "POST") {
      const b = body as Record<string, unknown>;
      state.posts.push(b);
      if (b.restore === "preview") return { body: { ...previewOf(String(b.target_item_id)), ...preview } };
      gone = String(b.target_item_id);
      return { body: { prompt: "", restore: "conversation", code_restored: false, input_cleared: true, history: "h2" } };
    }
    return undefined;
  };
  const onSocketMessage = (message: Record<string, unknown>, send: (m: Record<string, unknown>) => void) => { if (message.type === "subscribe") state.send = send; };
  /** A turn arrives while the page is open: `history` other than now when the transcript was rewritten, not only added to. */
  const arrive = (rows: Row[], history = state.history) => {
    const rewritten = history !== state.history;
    state.added.push(...rows);
    state.history = history;
    const items = rewritten ? latest() : rows;
    state.send?.({ type: "items", machine_id: MACHINE.id, session_id: MAIN_ID, items, from_seq: items[0].seq, to_seq: items.at(-1)!.seq, ...(rewritten ? { history, has_more: false } : {}) });
  };
  return { state, api, onSocketMessage, arrive };
}

async function shot(page: Page, name: string) {
  if (!OUT) return;
  mkdirSync(OUT, { recursive: true });
  await page.evaluate(() => document.fonts.ready);
  await page.screenshot({ path: `${OUT}/${name}.png` });
}

const OWNER = { kind: "hub_public", hub_scope: "mock", manager_id: "mock" };
const region = (scope: string, region_id: string, id: string, visibility: string) => ({ scope, region_id, entries: [{ id, visibility, binding: { hosts: ["web"] } }] });
const REGIONS = [["core/conversation.header", "core/conversation.rewind-list", "more"], ["core/conversation.rewind", "core/conversation.rewind-turn", "pinned"]] as const;
/** The hub's answer once the owner turned both rewind entries on in Interface Layout. */
const TURNED_ON = ["web:regular", "web:compact"].flatMap((scope) => REGIONS.map(([at_, id, on]) => region(scope, at_, id, on)));
const PLACEMENTS = {
  layout: { owner: OWNER, revision: "mock-1", baseline: [], overrides: TURNED_ON },
  recommendation: { digest: "mock", baseline: REGIONS.map(([at_, id]) => region("global", at_, id, "hidden")) },
  effective: TURNED_ON,
};
const ON = { features: ["ui_placements_v1", "ui_placements_entry_presentation_v1"], hello: { ui_placements_owner: OWNER } };

/** "Rewind to here" in a message's own menu, as it is before anything is turned on. */
async function rewindTo(page: Page, words: string) {
  await page.getByText(words).click({ button: "right" });
  await page.getByRole("menuitem", { name: "Rewind to here", exact: true }).click(); // straight to the confirmation, no submenu
}

async function openList(page: Page) {
  await rewindTo(page, "Book the second hotel, please.");
  await page.getByTestId("rewind-choose").click();
  await expect(page.locator("[data-rewind-list]")).toBeVisible();
}

async function openListFromHeader(page: Page) {
  await page.locator("[data-chat-header]").getByRole("button", { name: "More actions", exact: true }).click();
  await page.getByRole("menuitem", { name: "Rewind…", exact: true }).click();
  await expect(page.locator("[data-rewind-list]")).toBeVisible();
}

for (const v of [
  { mode: "desktop-light", viewport: DESKTOP, theme: "light" }, { mode: "desktop-dark", viewport: DESKTOP, theme: "dark" },
  { mode: "phone-light", viewport: PHONE, theme: "light" }, { mode: "phone-dark", viewport: PHONE, theme: "dark" },
] as const) {
  test(`the list, its older turns and the confirmation, ${v.mode}`, async ({ openApp }) => {
    const { state, api } = hubFor({ preview: { turns: 2, supervision: 1 } });
    const page = await openApp({ theme: v.theme, viewport: v.viewport, api });
    await expect(page.getByText("Book the second hotel, please.")).toBeVisible();
    await openList(page);
    const rows = page.locator("[data-rewind-row]");
    await expect(rows).toHaveCount(6); // the older page came by itself: its end was in view
    expect(await rows.evaluateAll((all) => all.map((el) => `${el.getAttribute("data-source")}:${el.getAttribute("data-blocked") ?? ""}`)))
      .toEqual(["you:", "supervision:", "conversation:", "scheduled:", "you:before_compact", "you:before_compact"]);
    await shot(page, `list-${v.mode}`);
    await rows.last().scrollIntoViewIfNeeded();
    await expect(rows.nth(4).getByRole("button", { name: "Branch to new chat from here" })).toBeVisible();
    await expect(rows.nth(5).getByRole("button")).toHaveCount(0);
    await shot(page, `list-before-summary-${v.mode}`);
    // the dialog stays within the screen
    const box = await page.getByRole("dialog").boundingBox();
    expect(box!.x).toBeGreaterThanOrEqual(0);
    expect(box!.x + box!.width).toBeLessThanOrEqual(v.viewport.width);
    // by keyboard: down to the supervision turn, and in
    await page.keyboard.press("Home");
    await page.keyboard.press("ArrowDown");
    await page.keyboard.press("Enter");
    const confirm = page.locator("[data-rewind-confirm]");
    await expect(confirm.locator("[data-rewind-count]")).toHaveText("Removes 2 turns, this one included.");
    await expect(confirm.locator("[data-rewind-delivered]")).toHaveText("That includes 1 task supervision message. Nothing is sent again as it was. Tasks that still need attention are brought up once more, in short, and other chats see that their message was rewound.");
    await expect(confirm).toContainText("messages sent, task decisions and file changes stay");
    await shot(page, `confirm-${v.mode}`);
    await page.getByTestId("rewind-confirm").click();
    await expect(page.getByRole("dialog")).toHaveCount(0);
    await expect(page.getByText("Chat rewound")).toBeVisible();
    expect(state.posts).toEqual([
      { target_item_id: "ask#0", restore: "preview" },
      { target_item_id: "sup#0", restore: "preview" },
      { target_item_id: "sup#0", restore: "conversation", reason: "rewind", expected_history: "h1", expected_boundary: LATEST.at(-1)!.id.split("#")[0] },
    ]);
    expect(state.pages[1]).toContain("before_seq=9");
    // somebody else's words never land in the composer
    await expect(page.getByText("Book the second hotel, please.")).toHaveCount(0);
    await expect(page.getByText("Noted, I will plan the first afternoon around it.")).toBeVisible();
    if (v.viewport === PHONE) return; // an empty composer is a button there
    const composer = page.getByRole("textbox", { name: "Message" });
    await expect(composer).toBeVisible();
    expect(await composer.evaluate((el) => (el as HTMLTextAreaElement).value ?? el.textContent)).toBe("");
  });

  test(`a refused last turn offers the way out, ${v.mode}`, async ({ openApp }) => {
    const { state, api } = hubFor({ refused: true, preview: { target_item_id: "bad#0", moved: true } }); // the server cuts where the turn starts
    const page = await openApp({ theme: v.theme, viewport: v.viewport, api });
    const back = page.getByTestId("rewind-refused").last();
    await expect(back).toBeVisible();
    await shot(page, `refused-${v.mode}`);
    await back.click();
    await expect(page.getByTestId("rewind-confirm")).toBeEnabled();
    expect(state.posts[0]).toEqual({ target_item_id: "badA#0", restore: "preview" });
    await expect(page.locator("[data-rewind-point]")).toHaveAttribute("data-rewind-point", "bad#0");
    await shot(page, `refused-confirm-${v.mode}`);
    // the cause may be an earlier turn: the confirmation leads further back
    await page.getByTestId("rewind-choose").click();
    await expect(page.locator("[data-rewind-row]").first()).toBeVisible();
  });
}

for (const v of [{ mode: "desktop", viewport: DESKTOP }, { mode: "phone-390", viewport: PHONE }] as const) {
  test(`by default a supervision turn goes in four steps, from its reply, ${v.mode}`, async ({ openApp }) => {
    const { state, api } = hubFor({ preview: {} });
    const page = await openApp({ viewport: v.viewport, api });
    await page.getByText("I checked the first one and sent it back.").click({ button: "right" }); // 1
    await expect(page.getByRole("menuitem", { name: "Rewind to here", exact: true })).toBeVisible();
    await shot(page, `supervision-reply-menu-${v.mode}`);
    await page.getByRole("menuitem", { name: "Rewind to here", exact: true }).click(); // 2
    await expect(page.getByTestId("rewind-whole-turn")).toHaveText("Rewind the whole turn (Task supervision)");
    await shot(page, `supervision-reply-confirm-${v.mode}`);
    await page.getByTestId("rewind-whole-turn").click(); // 3
    await expect(page.locator("[data-rewind-point]")).toHaveAttribute("data-rewind-point", "sup#0");
    await shot(page, `supervision-whole-turn-${v.mode}`);
    await page.getByTestId("rewind-confirm").click(); // 4
    await expect.poll(() => state.posts.at(-1)).toMatchObject({ target_item_id: "sup#0", restore: "conversation" });
  });

  test(`turned on, a supervision message has Rewind to here itself, ${v.mode}`, async ({ openApp }) => {
    const { state, api } = hubFor({});
    const page = await openApp({ viewport: v.viewport, api, ...ON });
    const message = page.locator('[data-items~="sup#0"]').first();
    await message.hover();
    await shot(page, `supervision-message-turned-on-${v.mode}`);
    await page.locator("[data-segment]", { has: message }).getByTestId("rewind-here").click(); // 1
    await page.getByTestId("rewind-confirm").click(); // 2
    await expect.poll(() => state.posts.at(-1)).toMatchObject({ target_item_id: "sup#0", restore: "conversation" });
  });
}

for (const rewritten of [false, true]) {
  test(`a turn that comes while the confirmation is open is shown before it can go, ${rewritten ? "transcript rewritten" : "only added"}`, async ({ openApp }) => {
    const { state, api, onSocketMessage, arrive } = hubFor({});
    const page = await openApp({ viewport: DESKTOP, api, onSocketMessage });
    await rewindTo(page, "Book the second hotel, please.");
    const count = page.locator("[data-rewind-count]");
    await expect(count).toHaveText("Removes 1 turn, this one included.");
    await expect(page.locator("[data-rewind-changed]")).toHaveCount(0);
    arrive(turn(50, "late", "One more task needs a look.", "Handed on.", { source: SUPERVISED }), rewritten ? "h1b" : undefined);
    await expect(count).toHaveText("Removes 2 turns, this one included.");
    await expect(page.locator("[data-rewind-changed]")).toHaveText("The chat changed while this was open, so it was checked again.");
    if (!rewritten) await shot(page, "chat-changed-desktop-light");
    await page.getByTestId("rewind-confirm").click();
    await expect(page.getByRole("dialog")).toHaveCount(0);
    expect(state.posts.map((p) => [p.restore, p.expected_history])).toEqual([["preview", undefined], ["preview", undefined], ["conversation", rewritten ? "h1b" : "h1"]]);
  });
}

for (const agent of ["codex", "agy"]) {
  test(`an earlier page's own message is counted and rewound right without the capability, ${agent}`, async ({ openApp }) => {
    const recent = Array.from({ length: 25 }, (_, i) => turn(2 * i + 21, `new${i}`, `Recent message ${i}, long enough to fill the height of the window with the others.`, `Recent reply ${i}, also with enough words to need some room of its own.`, i % 2 ? { source: SUPERVISED } : {})).flat();
    const early = Array.from({ length: 5 }, (_, i) => turn(2 * i + 1, `old${i}`, `Early message ${i}`, `Early reply ${i}`)).flat();
    const { state, api } = hubFor({ session: { agent, can_fork: false }, capabilities: { rewind_any_point: undefined }, latest: recent, earlier: early });
    const page = await openApp({ viewport: DESKTOP, api, ...ON });
    await expect(page.getByText("Recent reply 24,")).toBeVisible();
    await expect(page.getByText("Early message 2")).toHaveCount(0); // the chat itself has not loaded it
    await openListFromHeader(page);
    const row = page.locator('[data-rewind-row="old2#0"] button');
    await expect.poll(async () => {
      await page.locator("[data-rewind-list]").evaluate((el) => { el.scrollTop = el.scrollHeight; });
      return row.count();
    }).toBe(1);
    await row.click();
    await expect(page.locator("[data-rewind-count]")).toHaveText("Removes 28 turns, this one included.");
    await page.getByTestId("rewind-confirm").click();
    await expect(page.getByRole("dialog")).toHaveCount(0);
    expect(state.posts).toMatchObject([{ target_item_id: "old2#0", prompt: "Early message 2", occurrence: 1, prompts_after: 27, expected_history: "h1" }]);
  });
}

test("a running turn is stopped by the rewind, and what waits is named", async ({ openApp }) => {
  const { state, api } = hubFor({ session: { state: "working", status: "working" }, preview: { working: true, waiting: 1 } });
  const page = await openApp({ viewport: DESKTOP, api });
  await openList(page);
  await page.locator('[data-rewind-row="relay#0"] button').click();
  await expect(page.getByTestId("rewind-confirm")).toHaveText("Stop and rewind");
  await expect(page.locator("[data-rewind-confirm]")).toContainText("1 waiting message stays queued");
  await shot(page, "stop-and-rewind-desktop-light");
  await page.getByTestId("rewind-confirm").click();
  await expect.poll(() => state.posts.at(-1)).toEqual({ target_item_id: "relay#0", restore: "conversation", reason: "rewind", stop: true, expected_history: "h1", expected_boundary: LATEST.at(-1)!.id.split("#")[0] });
});

test("nothing new shows until it is turned on in Interface Layout", async ({ openApp }) => {
  const { api } = hubFor({});
  const page = await openApp({ viewport: DESKTOP, api });
  await page.locator('[data-items~="relay#0"]').first().hover();
  await expect(page.getByTestId("rewind-here")).toHaveCount(0);
  await page.locator("[data-chat-header]").getByRole("button", { name: "More actions", exact: true }).click();
  await expect(page.getByRole("menuitem").first()).toBeVisible();
  await expect(page.getByRole("menuitem", { name: "Rewind…", exact: true })).toHaveCount(0);
});

test("turned on, the list is in the chat's menu and a relayed message has Rewind to here; a reply always has it", async ({ openApp }) => {
  const { state, api } = hubFor({});
  const page = await openApp({ viewport: DESKTOP, api, ...ON });
  await openListFromHeader(page);
  await page.getByRole("button", { name: "Close", exact: true }).click();
  const relayed = page.locator('[data-items~="relay#0"]').first();
  await relayed.hover();
  await shot(page, "relayed-message-hover-desktop-light");
  await page.locator("[data-segment]", { has: relayed }).getByTestId("rewind-here").click();
  await expect(page.getByTestId("rewind-confirm")).toBeEnabled();
  await page.getByRole("button", { name: "Close", exact: true }).click();
  await rewindTo(page, "I can book it once you confirm the dates.");
  await expect.poll(() => state.posts.map((p) => p.target_item_id)).toEqual(["relay#0", "askA#0"]);
});

test("without the capability only the owner's messages can be chosen, and the rest say why", async ({ openApp }) => {
  const { state, api } = hubFor({ session: { agent: "codex", can_fork: false }, capabilities: { rewind_any_point: undefined } });
  const page = await openApp({ viewport: PHONE, api, ...ON });
  await openListFromHeader(page);
  await expect(page.locator('[data-rewind-row="sup#0"]')).toHaveAttribute("data-blocked", "not_yours");
  await expect(page.locator('[data-rewind-row="sup#0"]')).toContainText("Only your own messages can be rewound in this chat. Pick one before this.");
  await shot(page, "older-or-codex-phone-light");
  await page.locator('[data-rewind-row="ask#0"] button').click();
  await expect(page.getByTestId("rewind-confirm")).toBeEnabled();
  expect(state.posts).toEqual([]);
  await expect(page.getByTestId("rewind-here")).toHaveCount(0);
});
