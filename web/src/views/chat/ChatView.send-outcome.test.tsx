// @vitest-environment jsdom
// What a message sent from here shows once its send has an outcome, whatever else the chat holds (#41269). The answer
// and the hub's receipt decide; the same words in the chat, in a line the hub did not tie to it, only stand in for its
// bubble while it is on its way, and settle it once the hub says it went in.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";
import { FakeSocket, SyncHub } from "./sync/fake-hub";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (q: string) => ({ matches: /pointer: *fine|hover: *hover/.test(q), addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));

const store = await import("../../lib/store");
const { setToken } = await import("../../lib/api");
const outbox = await import("../../lib/outbox");
const outboxAsk = await import("../../lib/outbox-ask");
const { t } = await import("../../i18n");
const { ChatView } = await import("../shell/chat/ChatView");
const { resetStalePullsForTests } = await import("./useTranscript");
const { resetMessageFeedback } = await import("../../lib/message-send");
const { chooseManager } = await import("../../lib/manager-choice");
const { loadPages } = await import("../../lib/lazy-page");
await import("../../lib/outbox-receipts"); // loaded on demand by a receipt check
await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "m1", SID = "s1", WORDS = "Continue";
const NOW = Date.parse("2026-01-02T03:05:00Z");
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
const line = (seq: number, role: "user" | "assistant", text: string, secondsAgo = 0, more: Partial<Item> = {}): Item =>
  ({ id: `line-${seq}#0`, seq, role, kind: "text", text, ts: new Date(Date.now() - secondsAgo * 1000).toISOString(), ...more });

let host: HTMLDivElement;
let root: Root;
let hub: SyncHub;
let stopRechecks: () => void;
let receipt: (id: string) => Response | Promise<Response>;
let asked: string[];
let firstPage: Promise<void> | undefined;
let seq: number;

async function settled(ms = 0) {
  const tick = async (first: number) => { for (let i = 0; i < 4; i++) await act(async () => { await vi.advanceTimersByTimeAsync(i ? 17 : first); }); };
  await tick(ms);
  await act(async () => { await vi.dynamicImportSettled(); });
  await tick(0);
}
async function show() {
  root = createRoot(host);
  await act(async () => root.render(<ChatView mid={MID} sid={SID} />));
  await settled(100);
}
async function open(older = false) {
  const lines = [line(10, "user", "Summarize the logs", 60), line(11, "assistant", "All checks are green.", 50),
    ...(older ? [line(12, "user", WORDS, 20), line(13, "assistant", "Done.", 10)] : [])];
  hub = new SyncHub({
    name: "send_outcome", description: "", devices: ["a"], steps: [], end: {}, chat: { machine_id: MID, session_id: SID },
    start: { hub: { history: "h1", lines, to_seq: lines.at(-1)!.seq, interactions: [], session: { state: "idle" }, event_stream: "e1", event_seq: 0 } },
  }, "a");
  FakeSocket.hub = hub;
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const op = /\/ops\/([^/?]+)/.exec(String(input));
    if (op) { asked.push(op[1]); return receipt(op[1]); }
    if (/\/items\?/.test(String(input))) await firstPage;
    return hub.fetch(input, init);
  });
  await act(async () => { store.connect(); });
  await settled();
  await show();
}
/** The page starts again on what the browser kept. */
async function reload() {
  await act(async () => root.unmount());
  store.disconnect();
  store.reset();
  outbox.resetRestoredForTests();
  resetMessageFeedback();
  await act(async () => { store.connect(); });
  await settled();
  await show();
  await settled(1_000);
}
const onItsWay = () => hub.inFlight("messages", "send");
async function send() {
  hub.expectSend("send", WORDS);
  const box = host.querySelector<HTMLTextAreaElement>("[data-chat-dock] textarea")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, WORDS);
    box.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-composer.send")}"]`)!.click());
  await settled();
  expect(onItsWay()).toBe(true);
}
let went: Promise<boolean> | undefined;
async function sendFromAnotherPage() {
  hub.expectSend("send", WORDS);
  await act(async () => { went = outboxAsk.sendToSession(MID, SID, { text: WORDS }); });
  await settled();
}
const button = (label: string) => [...host.querySelectorAll<HTMLButtonElement>("[data-outbox] button")].find((b) => b.textContent === label)!;
async function press(label: string) {
  await act(async () => button(label).click());
  await settled();
}
async function write(item: Item) {
  hub.apply({ append: [item] });
  await act(async () => hub.push({ type: "items", machine_id: MID, session_id: SID, items: [item], history: hub.truth.history, from_seq: item.seq - 1, to_seq: hub.truth.toSeq }));
  await settled();
}
const words = (more: Partial<Item> = {}) => write(line(seq++, "user", WORDS, 0, more));
const sentId = () => [...hub.opsOf("send")].at(-1)!;

const ANSWERS = {
  taken: { status: 200 },
  refused: { status: 400, body: { error: "refused", delivered: "none" } },
  unsure: { status: 502, body: { error: "no answer in time", delivered: "unknown" } },
  held: { status: 409, body: { error: "held", delivered: "unknown", code: "peer_held" } },
  "waits for ultracode": { status: 409, body: { error: "ultracode queued", delivered: "none", code: "ultracode_pending" } },
  kept: { status: 202, body: { delivered: "later" } },
  "switch refused": { status: 409, body: { error: "the launcher is gone", delivered: "none", code: "switch_launcher_missing" } },
  queued: { status: 200, body: { queued: true } },
  dropped: { cut: true },
  down: { status: 503, body: { error: "restarting" } },
};
type Answer = keyof typeof ANSWERS;
/** Answers the send, and the tries the page makes by itself after no answer. */
async function answer(how: Answer) {
  for (let i = 0; i < 40 && onItsWay(); i++) {
    await act(async () => hub.reply({ device: "a", write: "send", ...ANSWERS[how] }));
    await settled(onItsWay() || how === "dropped" || how === "down" ? 4_000 : 0);
  }
  await settled(500);
}
const operation = (id: string, state: string, more: Record<string, unknown> = {}) =>
  json({ id, kind: "message", state, target: { path: `/api/v1/sessions/${MID}/${SID}/messages` }, created_at: new Date().toISOString(), ...more });
const RECEIPTS = {
  "went in": (id: string) => operation(id, "done"),
  read: (id: string) => operation(id, "unknown", { model_input: "read" }),
  "no such send": () => json({ code: "not_found", error: "no such operation" }, 404),
  "not sure": (id: string) => operation(id, "unknown", { terminal: true }), // as the hub marks one it will not change
  "cannot be read": () => json({ error: "bad gateway" }, 500),
};
type Receipt = keyof typeof RECEIPTS;

/** The bubbles of this page's own sends with these words, by what they say and offer. */
const LOST = "Not sent, Retry", UNSURE = "not sure, Check", HELD = "waits for approval, Check", WAITS = "delivered, Check";
function shown(): string[] {
  return [...host.querySelectorAll<HTMLElement>("[data-user-bubble]:not([data-items])")].filter((el) => el.textContent?.includes(WORDS)).map((el) => {
    const row = el.closest("[data-outbox]")?.querySelector('[role="alert"], [role="status"]');
    if (!row) return "sending";
    const offers = [...row.querySelectorAll("button")].map((b) => b.textContent);
    const says = row.getAttribute("role") === "alert" ? "Not sent" : row.textContent!.includes(t("lib-outbox.held_on_computer")) ? "waits for approval"
      : row.textContent!.includes(t("lib-outbox.delivery_unknown")) ? "not sure" : "delivered";
    return [says, ...["retry", "check"].filter((k) => offers.includes(t(`chat-outboxbubbles.${k as "retry" | "check"}`))).map((k) => k === "retry" ? "Retry" : "Check")].join(", ");
  });
}
const reason = () => host.querySelector('[data-outbox] [role="alert"]')?.textContent;

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "requestAnimationFrame", "cancelAnimationFrame"] });
  vi.setSystemTime(NOW);
  vi.stubGlobal("WebSocket", FakeSocket);
  localStorage.clear();
  sessionStorage.clear();
  setToken("tok");
  receipt = RECEIPTS["no such send"];
  asked = [];
  firstPage = went = undefined;
  seq = 14;
  stopRechecks = outbox.startOutboxRechecks();
  host = document.createElement("div");
  document.body.append(host);
});
afterEach(async () => {
  if (onItsWay()) await answer("taken"); // a chat's sends go in order: one left open would hold back the next case's
  await act(async () => root.unmount());
  host.remove();
  stopRechecks();
  chooseManager(null);
  store.disconnect();
  store.reset();
  outbox.resetRestoredForTests();
  resetMessageFeedback();
  resetStalePullsForTests();
  FakeSocket.hub = null;
  vi.unstubAllGlobals();
  vi.useRealTimers();
  localStorage.clear();
});

/** Where the chat has the same words, in a line the hub did not tie: nowhere, from just before the send, written while
 *  it was on its way, or only after its answer. */
type Where = "nowhere" | "before" | "during" | "after";
const PLACES: Where[] = ["nowhere", "before", "during", "after"];

describe("the answer and the receipt say what a sent message shows, not the same words in the chat", () => {
  const table: [Answer, Receipt, Partial<Record<Where, string>> | string][] = [
    ["refused", "no such send", LOST],
    ["unsure", "no such send", LOST],
    ["unsure", "not sure", UNSURE],
    ["unsure", "cannot be read", UNSURE],
    ["held", "not sure", HELD],
    ["dropped", "no such send", LOST],
    ["dropped", "cannot be read", LOST],
    ["down", "not sure", LOST],
    // it went in: the words can be its own, so its bubble goes with them, and without them it waits for its line
    ["unsure", "went in", { nowhere: WAITS, during: "", after: "" }],
    ["dropped", "went in", { nowhere: WAITS, during: "", after: "" }],
    ["taken", "went in", { nowhere: WAITS, during: "", after: "" }],
    ["unsure", "read", ""],
    ["down", "read", ""],
  ];
  const rows = table.flatMap(([a, r, want]) => PLACES.flatMap((w) => {
    const says = typeof want === "string" ? want : want[w];
    return says === undefined ? [] : [[a, r, w, says] as const];
  }));
  it.each(rows)("%s, receipt: %s, the same words: %s → %s", async (how, said, where, want) => {
    await open(where === "before");
    await send();
    receipt = RECEIPTS[said];
    if (where === "during") await words();
    else await write(line(seq++, "assistant", "One more line."));
    await answer(how);
    if (where === "after") await words();
    await settled(75_000);
    expect(shown()).toEqual(want ? [want] : []);
    await reload();
    expect(shown()).toEqual(want ? [want] : []);
  });
});

it("holds for any mix of when it was sent, its answer, its receipt and the words around it", async () => {
  let state = 41_269; // a fixed seed: the same mixes every run
  const pick = <T,>(of: readonly T[]) => of[(state = (state * 1_103_515_245 + 12_345) % 2_147_483_648) % of.length];
  for (let i = 0; i < 40; i++) {
    const how = pick((Object.keys(ANSWERS) as Answer[]).filter((a) => a !== "waits for ultracode" && a !== "queued")), said = pick(Object.keys(RECEIPTS) as Receipt[]), where = pick(PLACES);
    const when = pick(["caught up", "first page not read", "from another page", "by Retry", "an equal one before it"] as const);
    const mix = `${i}: ${when}, ${how}, receipt: ${said}, the same words: ${where}`;
    let arrive: (() => void) | undefined;
    if (when === "first page not read") firstPage = new Promise((ok) => { arrive = ok; });
    receipt = RECEIPTS["no such send"];
    await open(where === "before");
    if (when === "from another page") await sendFromAnotherPage();
    else await send();
    if (when === "by Retry") { await answer("refused"); await press(t("chat-outboxbubbles.retry")); }
    if (when === "an equal one before it") { await answer("taken"); await send(); await words(); }
    receipt = RECEIPTS[said];
    if (arrive) { firstPage = undefined; await act(async () => arrive!()); await settled(500); }
    if (where === "during") await words();
    await answer(how);
    if (where === "after") await words();
    const wentIn = how !== "refused" && (how === "taken" || said === "went in" || said === "read");
    const says = shown();
    if (wentIn) expect(says.every((s) => s === "sending" || s === WAITS), `${mix} → ${says}`).toBe(true);
    else expect(says, mix).toEqual([how === "held" ? HELD : how === "unsure" && said !== "no such send" ? UNSURE : LOST]);
    // a fresh browser for the next mix
    await act(async () => root.unmount());
    store.disconnect(); store.reset(); outbox.resetRestoredForTests(); resetMessageFeedback(); resetStalePullsForTests(); localStorage.clear(); sessionStorage.clear(); setToken("tok"); seq = 14;
  }
  await open();
}, 60_000);

describe("words found while a message was on its way", () => {
  it("give its line back when the hub says whose it is", async () => {
    await open();
    await send();
    await words();
    expect(shown()).toEqual([]);
    await write(line(14, "user", WORDS, 0, { client_msg_id: "somebody-else" }));
    receipt = RECEIPTS["not sure"];
    await answer("unsure");
    expect(shown()).toEqual([UNSURE]);
    await words({ client_msg_id: sentId() });
    expect(shown()).toEqual([]);
  });

  it("keep it in this browser until its answer, so a reload in between asks for its receipt", async () => {
    await open();
    await sendFromAnotherPage();
    await words();
    expect(shown()).toEqual([]);
    receipt = RECEIPTS["no such send"];
    await reload();
    expect(shown()).toEqual([LOST]);
  });

  it("stay its words through a Retry under the same id, which the hub answers without a new line", async () => {
    await open();
    await send();
    await words();
    receipt = RECEIPTS["not sure"];
    await answer("dropped");
    expect(shown()).toEqual([LOST]);
    await press(t("chat-outboxbubbles.retry"));
    await answer("taken");
    await settled(75_000);
    expect(shown()).toEqual([]);
  });

  it.each([["went in", true], ["not sure", true], ["no such send", false]] as const)("have the page that sent it told it failed only when the hub says so (receipt: %s)", async (said, ok) => {
    await open();
    await sendFromAnotherPage();
    await words();
    receipt = RECEIPTS[said];
    await answer("unsure");
    expect(await went).toBe(ok);
  });
});

describe("the hub ties the line a message stood behind to another one, sent elsewhere with the same words", () => {
  const FROM = { "the composer": () => send(), "another page": () => sendFromAnotherPage() };
  const tieToOther = () => write(line(14, "user", WORDS, 0, { client_msg_id: "somebody-else" }));
  /** What each send shows once the line is not its own any more: right away, and after what comes next. */
  const NEXT: [string, () => Promise<void>, string[]][] = [
    ["nothing yet", async () => {}, ["sending"]],
    ["it went in, and its line is still to come", async () => { await answer("taken"); }, ["sending"]],
    ["it went in, with its own line", async () => { await answer("taken"); await words({ client_msg_id: sentId() }); }, []],
    ["it went in, with a line the hub does not tie", async () => { await answer("taken"); await words(); }, []],
    ["it went in, and no line ever comes", async () => { receipt = RECEIPTS["not sure"]; await answer("taken"); await settled(75_000); }, [WAITS]],
    ["its own line comes before the answer", async () => { await words({ client_msg_id: sentId() }); await answer("taken"); }, []],
    ["another line with the words before the answer", async () => { await words(); await answer("taken"); }, []],
    ["it was refused", async () => { await answer("refused"); }, [LOST]],
    ["nobody can say", async () => { receipt = RECEIPTS["not sure"]; await answer("unsure"); }, [UNSURE]],
    ["the hub never had it", async () => { await answer("dropped"); await settled(5_000); }, [LOST]],
    ["the assistant keeps it for later", async () => { await answer("kept"); }, []],
    ["another assistant was chosen meanwhile", async () => { receipt = RECEIPTS["not sure"]; await act(async () => chooseManager("other")); await answer("taken"); await settled(5_000); }, [UNSURE]],
  ];
  it.each(Object.keys(FROM).flatMap((from) => NEXT.map(([name, next, want]) => [from, name, next, want] as const)))("sent from %s, %s", async (from, _, next, want) => {
    await open();
    await FROM[from as keyof typeof FROM]();
    await words();
    expect(shown()).toEqual([]);
    await tieToOther();
    await next();
    expect(shown()).toEqual(want);
  });
});

it("a send whose words go back to the box leaves no bubble, also once its line was another message's", async () => {
  await open();
  await send();
  await words();
  await write(line(14, "user", WORDS, 0, { client_msg_id: "somebody-else" }));
  expect(shown()).toEqual(["sending"]);
  await answer("switch refused");
  expect(shown()).toEqual([]);
  expect(host.querySelector<HTMLTextAreaElement>("[data-chat-dock] textarea")!.value).toBe(WORDS);
});

it("it stays free of the line in a view of the chat that has not heard whose it is", async () => {
  await open();
  await sendFromAnotherPage();
  await words();
  const [untied, tied] = [{}, { client_msg_id: "somebody-else" }].map((more) => [{ id: "line-14#0", text: WORDS, images: [], ts: new Date().toISOString(), ...more }]);
  const now = () => (store.getState().outbox[`${MID}/${SID}`] ?? []).map((e) => e.inChat);
  const seen = [];
  for (let i = 0; i < 4; i++) for (const view of [tied, untied]) { await act(async () => outbox.settleOutbox(MID, SID, view)); seen.push(now()); }
  expect(seen).toEqual(seen.map(() => [undefined]));
});

/** The same words from a phone and from this page within a second: two lines, in either order, each tied by the hub to its
 *  message as it is written, later, or never. */
describe("the same words sent here and on a phone at the same moment", () => {
  type Tie = "at once" | "before the answer" | "after the answer" | "never";
  const TIES: Tie[] = ["at once", "before the answer", "after the answer", "never"];
  const rows = (["the phone's", "this page's"] as const).flatMap((first) => TIES.flatMap((phone) => TIES.flatMap((own) =>
    (["taken", "refused", "unsure"] as const).filter((how) => how !== "refused" || own === "at once").map((how) => [first, phone, own, how] as const))));
  it.each(rows)("%s line first; the phone's tied %s, this page's %s; %s", async (first, phone, own, how) => {
    await open();
    await send();
    receipt = RECEIPTS["not sure"];
    const lines = { phone: { n: first === "the phone's" ? 14 : 15, id: "sent-from-the-phone", tie: phone }, own: { n: first === "the phone's" ? 15 : 14, id: sentId(), tie: own } };
    // a refused message has no line of its own
    const both = Object.values(lines).filter((l) => l !== lines.own || how !== "refused").sort((x, y) => x.n - y.n);
    const put = (l: typeof lines.own, tied: boolean) => write(line(l.n, "user", WORDS, 0, tied ? { client_msg_id: l.id } : {}));
    for (const l of both) await put(l, l.tie === "at once");
    for (const l of both) if (l.tie === "before the answer") await put(l, true);
    await answer(how);
    for (const l of both) if (l.tie === "after the answer") await put(l, true);
    await settled(75_000);
    // refused: it says so. The hub said it went in, or whose line is whose: its line is there and no bubble beside it.
    // Nobody can say, and the hub never tied a line to it: the words can be the phone's, so it stays unsure.
    const want = how === "refused" ? [LOST] : how === "taken" || own !== "never" ? [] : [UNSURE];
    expect(shown()).toEqual(want);
    await reload();
    expect(shown()).toEqual(want);
  });

  const late = (["at once", "before the answer", "after the answer", "never"] as Tie[]).flatMap((phone) => (["at once", "later", "never"] as const).flatMap((own) =>
    (["taken", "unsure"] as const).map((how) => [phone, own, how] as const)));
  it.each(late)("the phone's line, tied %s, long before this page's, tied %s; %s", async (phone, own, how) => {
    await open();
    await send();
    receipt = RECEIPTS["not sure"];
    const phones = (tied: boolean) => write(line(14, "user", WORDS, 0, tied ? { client_msg_id: "sent-from-the-phone" } : {}));
    const mine = (tied: boolean) => write(line(15, "user", WORDS, 0, tied ? { client_msg_id: sentId() } : {}));
    await phones(phone === "at once");
    if (phone === "before the answer") await phones(true);
    const known = phone === "at once" || phone === "before the answer";
    expect(shown()).toEqual(known ? ["sending"] : []);
    await answer(how);
    // taken, and the only line may be its own: no bubble beside it, as far as anybody can tell
    expect(shown()).toEqual(how === "unsure" ? [UNSURE] : known ? ["sending"] : []);
    if (phone === "after the answer") await phones(true);
    await mine(own === "at once");
    if (own === "later") await mine(true);
    const want = how === "taken" || own !== "never" ? [] : [UNSURE];
    expect(shown()).toEqual(want);
    await reload();
    expect(shown()).toEqual(want);
  });
});

describe("who keeps a message's id, a line or a page", () => {
  it("a Retry by its id sends nothing once its receipt said it went in", async () => {
    await open();
    let id = "";
    hub.expectSend("send", WORDS);
    await act(async () => { const kept = outboxAsk.queueToSession(MID, SID, { text: WORDS }); id = kept.id; went = kept.sent; });
    receipt = () => Promise.reject(new TypeError("Failed to fetch"));
    await answer("dropped");
    expect(await went).toBe(false);
    receipt = RECEIPTS.read;
    await act(async () => window.dispatchEvent(new Event("online")));
    await settled(500);
    expect(shown()).toEqual([]);
    const again = outbox.retryOutboxEntry(MID, SID, id);
    expect(again.id).toBe(id);
    expect(await again.sent).toBe(true);
    expect(onItsWay()).toBe(false);
    expect(hub.opsOf("send").size).toBe(1);
  });

  it("the older of two equal sends has the line, though the newer one is kept elsewhere and refused", async () => {
    await open();
    await send();
    await answer("taken");
    await settled(1_000);
    await sendFromAnotherPage();
    await words(); // the composer's
    expect(shown()).toEqual(["sending"]);
    await answer("refused");
    await settled(75_000);
    expect(shown()).toEqual([LOST]);
  });

  it("a refused send gives back the line it stood behind, to the equal one it answers", async () => {
    await open();
    await sendFromAnotherPage();
    await words(); // typed at the computer, or the next one's
    await answer("refused");
    expect(shown()).toEqual([LOST]);
    await send();
    await answer("taken");
    await write(line(seq++, "assistant", "On it."));
    expect(shown()).toEqual([LOST]);
  });

  it.each(["the composer", "another page"])("a send from %s shows how it ended though another assistant was chosen meanwhile", async (from) => {
    await open();
    if (from === "the composer") await send();
    else await sendFromAnotherPage();
    await words();
    expect(shown()).toEqual([]);
    await act(async () => chooseManager("other"));
    await settled();
    await answer("refused");
    expect(shown()).toEqual([LOST]);
  });

  it.each([["before", true], ["after", false]] as const)("nor is one left sending whose untied line comes %s the answer nobody here heard", async (_, early) => {
    await open();
    await send();
    await act(async () => chooseManager("other"));
    await settled();
    receipt = RECEIPTS["went in"];
    if (early) await words();
    await answer("taken");
    if (!early) await words();
    await settled(1_000);
    expect(shown()).toEqual([]);
  });

  describe("one that waits in the Agent's queue when nobody here hears its answer any more", () => {
    const row = (patch: Partial<Session>) => act(async () => {
      store.upsertSession({ ...store.getState().sessions[MID]!.find((x) => x.session_id === SID)!, status: "working", state: "working", ...patch });
    });
    async function queueIt(first = true, onItsWayNow = async () => {}) {
      if (first) await open();
      await row({});
      await settled(200);
      hub.expectSend("send", WORDS);
      const box = host.querySelector<HTMLTextAreaElement>("[data-chat-dock] textarea")!;
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box, WORDS);
        box.dispatchEvent(new Event("input", { bubbles: true }));
      });
      await act(async () => { box.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })); });
      await settled(100);
      expect(onItsWay()).toBe(true);
      await onItsWayNow();
      await row({ queued: [WORDS] });
      await settled(500);
      expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(1);
    }
    const leaves = async () => { await row({ queued: [] }); await settled(500); };

    it("hides the queued row as soon as its own id echoes in the transcript, before the queue snapshot clears", async () => {
      await queueIt();
      expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(1);
      // The items push arrives while Session.queued still names the same text (the observed 0.6–1.6 s overlap).
      await words({ client_msg_id: sentId() });
      expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(0);
      expect([...host.querySelectorAll("[data-user-bubble]")].some((el) => el.textContent?.includes(WORDS))).toBe(true);
      // The stale queue snapshot still arrives later; hiding again stays harmless.
      await row({ queued: [WORDS] });
      expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(0);
    });

    it("keeps the queued row when the transcript echo carries no message id, waiting for the queue snapshot", async () => {
      await queueIt();
      await words();
      expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(1);
      await row({ queued: [] });
      await settled(500);
      expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(0);
    });

    it.each(["unsure", "refused", "down", "queued"] as const)("is only in the queue, and gone with its own line (%s)", async (how) => {
      await queueIt();
      await act(async () => chooseManager("other"));
      receipt = RECEIPTS["not sure"];
      await answer(how);
      await settled(20_000);
      expect(shown()).toEqual([]);
      await words({ client_msg_id: sentId() });
      await leaves();
      expect(shown()).toEqual([]);
    });

    it.each((["unsure", "queued"] as const).flatMap((how) => ([["went in", WAITS], ["not sure", WAITS], ["no such send", LOST]] as const).flatMap(([said, want]) =>
      (["before", "after"] as const).map((when) => [how, said, when, want] as const))))("ends as its receipt says once it left without a line (%s, %s, left %s the answer)", async (how, said, when, want) => {
      await queueIt();
      await act(async () => chooseManager("other"));
      receipt = RECEIPTS[said];
      if (when === "before") await leaves();
      await answer(how);
      if (when === "after") await leaves();
      await settled(420_000);
      expect(shown()).toEqual([want]);
    });

    // The queue had it, so the hub has it: what the bubble says is the same whether this page still hears the answer or not.
    const here = ["stays", "another assistant is chosen"] as const;
    const maybeSwitch = async (who: (typeof here)[number]) => { if (who !== "stays") await act(async () => chooseManager("other")); };

    it.each(here.flatMap((who) => ([["read", []], ["no such send", [LOST]]] as const).map(([said, want]) => [who, said, want] as const)))(
      "has its receipt read by itself also when this page read one before (%s, %s)", async (who, said, want) => {
      await open();
      const earlier = crypto.randomUUID();
      receipt = RECEIPTS["not sure"];
      await act(async () => outbox.keepFailed(MID, SID, { id: earlier, text: "An earlier one", images: [], at: Date.now() }, new TypeError("Failed to fetch")));
      await settled(3_000);
      await act(async () => outbox.discardOutbox(MID, SID, earlier));
      await queueIt(false);
      await maybeSwitch(who);
      receipt = RECEIPTS[said];
      await answer("queued");
      await leaves();
      await settled(66_000); // it says so 60 s after it left the queue
      expect(shown()).toEqual(want);
    });

    // Whenever another assistant is chosen, and in whatever order the rest comes, the chat shows what it shows without that.
    const moments = ["never", "before the queue shows it", "while it waits", "once it left"] as const;
    const orders = moments.flatMap((when) => (["queued", "unsure"] as const).flatMap((how) => (["before", "after"] as const).flatMap((left) =>
      (["no line", "an untied line"] as const).flatMap((then) => (["not sure", "cannot be read", "no such send"] as const).map((said) => [when, how, left, then, said] as const)))));
    it.each(orders)("another assistant chosen %s; answer %s, left the queue %s it, then %s, receipt %s", async (when, how, left, then, said) => {
      const at = async (moment: (typeof moments)[number]) => { if (when === moment) await act(async () => chooseManager("other")); };
      await queueIt(true, () => at("before the queue shows it"));
      await at("while it waits");
      receipt = RECEIPTS[said];
      if (left === "after") await answer(how);
      expect(shown()).toEqual([]);
      expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(1);
      await leaves();
      await at("once it left");
      if (then !== "no line") await words();
      if (left === "before") await answer(how);
      const want = then !== "no line" ? [] : said === "no such send" ? [LOST] : [WAITS];
      await settled(66_000); // its receipt is asked 60 s after it left
      expect(shown()).toEqual(want);
      await row({ status: "idle", state: "idle", updated_at: new Date().toISOString() });
      await settled(5_000);
      expect(shown()).toEqual(want);
    });

    it("goes when another account signs in", async () => {
      await queueIt();
      await act(async () => setToken("another"));
      await settled();
      await answer("unsure");
      await leaves();
      await settled(20_000);
      expect(shown()).toEqual([]);
      expect(store.getState().outbox[`${MID}/${SID}`] ?? []).toEqual([]);
    });
  });

  it("one of the account that was signed in before goes from the chat, and is not kept as the new one's", async () => {
    await open();
    await send();
    await act(async () => setToken("another"));
    await settled();
    await words();
    await answer("refused");
    expect(shown()).toEqual([]);
    expect(store.getState().outbox[`${MID}/${SID}`] ?? []).toEqual([]);
  });

  it.each((["the composer", "another page"] as const).flatMap((from) => (["taken", "refused", "unsure"] as const).flatMap((how) => (["", ", and are another message's"] as const).map((then) => [from, how, then] as const))))(
    "signed in again while one sent from %s was on its way (%s), its words already there%s: only one known to have no line is kept, as unsent", async (from, how, then) => {
    await open();
    await (from === "the composer" ? send() : sendFromAnotherPage());
    await words();
    if (then) await write(line(14, "user", WORDS, 0, { client_msg_id: "somebody-else" }));
    await act(async () => setToken("another"));
    await settled();
    await answer(how);
    await settled(5_000);
    expect(shown()).toEqual(then ? [LOST] : []);
    expect(store.getState().outbox[`${MID}/${SID}`] ?? []).toHaveLength(then ? 1 : 0);
  });

  it("one settles in both views of its chat", async () => {
    await open();
    await send();
    await answer("taken");
    const side = document.createElement("div");
    document.body.append(side);
    const second = createRoot(side);
    await act(async () => second.render(<ChatView mid={MID} sid={SID} />));
    await settled(100);
    await write(line(seq++, "assistant", "On it."));
    await words();
    await settled(75_000);
    const left = [...document.querySelectorAll("[data-user-bubble]:not([data-items])")].filter((el) => el.textContent?.includes(WORDS));
    await act(async () => second.unmount());
    side.remove();
    expect(left).toHaveLength(0);
  });

  it("a cancelled one takes no line of the equal ones after it", async () => {
    await open();
    await send();
    receipt = (id) => operation(id, "done", { model_input: "cancelled" });
    await answer("unsure");
    receipt = RECEIPTS["went in"];
    for (let i = 0; i < 2; i++) { await send(); await answer("taken"); await words(); }
    await settled(75_000);
    expect(host.querySelectorAll("[data-outbox]")).toHaveLength(1);
    expect(host.querySelector("[data-outbox]")!.textContent).toContain(t("lib-outbox.cancelled"));
  });

  it("nothing is left of one the hub took while its chat was closed", async () => {
    await open();
    await send();
    await words();
    await act(async () => root.unmount());
    await answer("taken");
    expect(store.getState().outbox[`${MID}/${SID}`] ?? []).toEqual([]);
    expect(Object.keys(localStorage).filter((k) => k.startsWith("outbox-msg:"))).toEqual([]);
    await show();
    expect(shown()).toEqual([]);
  });

  it("one held back for an ultracode change is still there while it waits", async () => {
    await open();
    await send();
    await words();
    await answer("waits for ultracode");
    expect(shown()).toEqual(["sending"]);
    await words();
    expect(shown()).toEqual(["sending"]);
  });

  it("a line signed Persona settles one held for approval only on Check, and only when the hub could no longer tie it", async () => {
    await open();
    await send();
    receipt = RECEIPTS["not sure"];
    await answer("held");
    await words({ from: "Persona" }); // within the two hours: the hub would have tied its own
    await press(t("chat-outboxbubbles.check"));
    expect(shown()).toEqual([HELD]);
    await settled(3 * 3_600_000);
    await words({ from: "Persona" });
    await act(async () => window.dispatchEvent(new Event("focus")));
    await settled(500);
    expect(shown()).toEqual([HELD]);
    await press(t("chat-outboxbubbles.check"));
    expect(shown()).toEqual([]);
  });
});

// the four ways the version of 2026-12-25 was worse than what it replaced
describe("the same words in the chat take nothing from what a failed send says", () => {
  it("one held on the computer still says it waits for approval there", async () => {
    await open();
    await send();
    await words();
    receipt = RECEIPTS["not sure"];
    await answer("held");
    expect(shown()).toEqual([HELD]);
  });

  it.each([["no such send"], ["not sure"]] as const)("the second of two equal ones shows its failure at once, with Retry (receipt: %s)", async (said) => {
    await open();
    await send();
    await answer("taken");
    await send();
    await words(); // the first one's
    expect(shown()).toEqual(["sending"]);
    let say!: () => void;
    receipt = (id) => new Promise((done) => { say = () => done(RECEIPTS[said](id)); });
    await answer("dropped");
    expect(shown()).toEqual([LOST]); // while the receipt is on its way
    await act(async () => say());
    await settled();
    expect(shown()).toEqual([LOST]);
  });

  it("one in doubt stays below what was there before it when the computer's clock is ahead", async () => {
    await open();
    await write(line(seq++, "user", "Run the tests", -90));
    await write(line(seq++, "assistant", "They pass.", -90));
    await send();
    await words({ ts: new Date(Date.now() + 90_000).toISOString() });
    receipt = RECEIPTS["not sure"];
    await answer("unsure");
    const order = [...host.querySelectorAll("[data-user-bubble]")].map((el) => el.getAttribute("data-items") ?? "unsure");
    expect(order).toEqual(["line-10#0", "line-14#0", "line-16#0", "unsure"]);
  });
});

describe("a send the hub never answered", () => {
  it("says it could not connect, with Retry and nothing turning, until the hub says it has no such send", async () => {
    await open();
    await send();
    receipt = () => Promise.reject(new TypeError("Failed to fetch"));
    await answer("dropped");
    await settled(60_000);
    expect(shown()).toEqual([LOST]);
    expect(reason()).toContain(t("lib-api.cant_reach_hub"));
    expect(host.querySelector('[data-outbox] [aria-busy="true"]')).toBeNull();
    receipt = RECEIPTS["no such send"];
    await act(async () => window.dispatchEvent(new Event("online")));
    await settled(500);
    expect(shown()).toEqual([LOST]);
    expect(reason()).toContain(t("lib-outbox.delivery_not_recorded"));
  });

  it("is asked about once the hub answers, not again on every return to the page, and again after another try", async () => {
    await open();
    await send();
    receipt = RECEIPTS["not sure"];
    await answer("dropped");
    expect(asked).toHaveLength(1);
    for (let i = 0; i < 3; i++) { await act(async () => window.dispatchEvent(new Event("focus"))); await settled(500); }
    expect(asked).toHaveLength(1);
    await press(t("chat-outboxbubbles.retry"));
    await answer("dropped");
    expect(asked).toHaveLength(2);
  });

  it("is asked about less and less often while its receipt cannot be read, and at once when the link is back", async () => {
    await open();
    await send();
    receipt = () => Promise.reject(new TypeError("Failed to fetch"));
    await answer("dropped");
    const focus = async () => { await act(async () => window.dispatchEvent(new Event("focus"))); await settled(500); };
    await focus();
    expect(asked).toHaveLength(1); // five seconds' pause after the first, then ten
    await settled(5_000);
    for (let i = 0; i < 6; i++) await focus();
    expect(asked).toHaveLength(2);
    receipt = RECEIPTS["went in"];
    await act(async () => window.dispatchEvent(new Event("online")));
    await settled(500);
    expect(asked).toHaveLength(3);
    expect(shown()).toEqual([WAITS]);
  });

  it("is asked again while the hub still carries it out", async () => {
    await open();
    await send();
    receipt = (id) => operation(id, "pending");
    await answer("dropped");
    expect(shown()).toEqual([LOST]);
    receipt = RECEIPTS.read;
    await settled(5_000);
    await act(async () => window.dispatchEvent(new Event("focus")));
    await settled(500);
    expect(shown()).toEqual([]);
  });

  it("does not wait for the ones before it that the hub still carries out", async () => {
    await open();
    const [slow, slower, lost] = [crypto.randomUUID(), crypto.randomUUID(), crypto.randomUUID()];
    receipt = (id) => id === lost ? RECEIPTS["no such send"]() : operation(id, "pending");
    [slow, slower, lost].forEach((id, i) => localStorage.setItem(`outbox-msg:${MID}/${SID}/${id}`, JSON.stringify({ id, text: `${WORDS} ${i}`, at: Date.now() + i, images: 0 })));
    await reload();
    expect(shown().filter((s) => s === LOST)).toHaveLength(1);
  });

  it("does not keep a Check waiting behind the page's own reads", async () => {
    await open();
    await send();
    receipt = RECEIPTS["cannot be read"];
    await answer("unsure");
    expect(shown()).toEqual([UNSURE]);
    const mine = sentId();
    const held: (() => void)[] = [];
    receipt = (id) => id === mine ? RECEIPTS.read(id) : new Promise((done) => held.push(() => done(RECEIPTS["not sure"](id))));
    await act(async () => {
      for (let i = 0; i < 3; i++) outbox.keepFailed(MID, SID, { id: crypto.randomUUID(), text: `Another ${i}`, images: [], at: Date.now() + i }, new TypeError("Failed to fetch"));
    });
    await settled(500);
    expect(held).toHaveLength(2);
    await press(t("chat-outboxbubbles.check"));
    expect(shown()).toEqual([]);
    for (let i = 0; i < 3; i++) { await act(async () => held[i]?.()); await settled(100); }
  });

  it("waits its turn when many are, two receipts at a time", async () => {
    await open();
    const answers: (() => void)[] = [];
    receipt = (id) => new Promise((done) => answers.push(() => done(RECEIPTS["not sure"](id))));
    await act(async () => {
      for (let i = 0; i < 6; i++) {
        outbox.keepFailed(MID, SID, { id: crypto.randomUUID(), text: `${WORDS} ${i}`, images: [], at: Date.now() + i }, new TypeError("Failed to fetch"));
      }
    });
    await act(async () => window.dispatchEvent(new Event("online")));
    await settled(500);
    for (let done = 0; done < 6; done++) {
      expect(asked).toHaveLength(Math.min(6, done + 2));
      await act(async () => answers[done]());
      await settled(500);
    }
    expect(new Set(asked).size).toBe(6);
    expect(asked).toHaveLength(6);
  });
});
