// A Persona chat comes back with the page last chosen in its side panel (#41275): a file picked in the tree beside the one
// a message opened, and a link, also when the next chat opened a panel of its own. With the right-hand workspace on and off.
import type { Page } from "@playwright/test";
import { AT, expect, MACHINE, MAIN_ID, MAIN_SESSION, test, type OpenAppFn } from "./fixtures/mock-hub";

const FOLDER = "/demo/project";
const FILES: Record<string, string> = { "map.md": "# Map of the plan\n", "page.md": "# The chosen page\n", "other.md": "# Notes of the second chat\n" };
const FIRST = { ...MAIN_SESSION, session_id: "chat-first", title: "First chat", cwd: FOLDER };
const SECOND = { ...MAIN_SESSION, session_id: "chat-second", title: "Second chat", cwd: FOLDER };
const reply = (id: string, text: string) => ({ items: [{ id: `${id}#0`, seq: 1, role: "assistant", kind: "text", text, ts: AT }], has_more: false });

const open = (openApp: OpenAppFn, workspace: boolean, theme: "light" | "dark" = "light") => openApp({
  theme,
  path: `/persona/${FIRST.session_id}`,
  storage: { "persona.labs.side_workspace": workspace ? "1" : "0" },
  api: ({ path, search }) => {
    if (path === "/sessions") return { body: { sessions: [MAIN_SESSION, FIRST, SECOND] } };
    if (path === "/assistant") return { body: { machine_id: MACHINE.id, main: MAIN_ID, conversations: [MAIN_SESSION, FIRST, SECOND], tasks: [], memory: [] } };
    if (path === `/sessions/${MACHINE.id}/${FIRST.session_id}/items`) return { body: reply("first", `The plan: [map.md](${FOLDER}/map.md)\n\nThe document: [Plan document](https://example.feishu.cn/docx/AbC)`) };
    if (path === `/sessions/${MACHINE.id}/${SECOND.session_id}/items`) return { body: reply("second", `The notes: [other.md](${FOLDER}/other.md)\n\nThe same plan: [map.md](${FOLDER}/map.md)`) };
    const at = new URLSearchParams(search).get("path") ?? "";
    if (path === `/machines/${MACHINE.id}/fs`) {
      return { body: { path: at, entries: at === FOLDER ? Object.entries(FILES).map(([name, text]) => ({ name, dir: false, size: text.length })) : [], truncated: false } };
    }
    const name = at.slice(FOLDER.length + 1);
    if (path === `/machines/${MACHINE.id}/file` && FILES[name]) {
      return { body: { path: at, name, size: FILES[name].length, mime: "text/markdown", text: FILES[name], next: 0, revision: "r1", truncated: false } };
    }
    return undefined;
  },
});

const panel = (page: Page) => page.locator("aside[data-side-panel]");
const inMessage = (page: Page, name: string) => page.locator("main").getByText(name, { exact: true }).first().click();
const heading = (page: Page, name: string) => expect(panel(page).getByRole("heading", { name, exact: true })).toBeVisible();
async function goTo(page: Page, title: string) {
  await page.getByText(title, { exact: true }).first().click();
  await expect(page.locator("[data-chat-header]").first()).toContainText(title);
}

for (const workspace of [false, true]) {
  test.describe(`the right-hand workspace ${workspace ? "on" : "off"}`, () => {
    test("brings back the file picked in the tree, not the one first opened", async ({ openApp }) => {
      const page = await open(openApp, workspace);
      await inMessage(page, "map.md");
      await heading(page, "Map of the plan");
      await panel(page).getByRole("button", { name: "Show file tree", exact: true }).click();
      await panel(page).getByTestId("file-workbench-tree").getByRole("button", { name: /^page\.md/ }).first().click();
      await heading(page, "The chosen page");

      await goTo(page, "Second chat");
      await expect(panel(page)).toHaveCount(0);
      await inMessage(page, "other.md");
      await heading(page, "Notes of the second chat");

      await goTo(page, "First chat");
      await heading(page, "The chosen page");
      await goTo(page, "Second chat");
      await heading(page, "Notes of the second chat");
    });

    test("shows each chat its own file when both opened the same one", async ({ openApp }) => {
      const page = await open(openApp, workspace);
      await goTo(page, "Second chat");
      await inMessage(page, "map.md");
      await heading(page, "Map of the plan");

      await goTo(page, "First chat");
      await inMessage(page, "map.md");
      await heading(page, "Map of the plan");
      await panel(page).getByRole("button", { name: "Show file tree", exact: true }).click();
      await panel(page).getByTestId("file-workbench-tree").getByRole("button", { name: /^page\.md/ }).first().click();
      await heading(page, "The chosen page");

      await goTo(page, "Second chat");
      await heading(page, "Map of the plan");
      await goTo(page, "First chat");
      await heading(page, "The chosen page");
    });

    test("brings back a link after the next chat opened its own panel", async ({ openApp }) => {
      const page = await open(openApp, workspace);
      await inMessage(page, "map.md");
      await heading(page, "Map of the plan");
      await inMessage(page, "Plan document");
      await expect(panel(page)).toHaveAttribute("data-panel-kind", "link");

      await goTo(page, "Second chat");
      await expect(panel(page)).toHaveAttribute("data-panel-kind", "link"); // it stays where there is no other panel
      await inMessage(page, "other.md");
      await heading(page, "Notes of the second chat");

      await goTo(page, "First chat");
      await expect(panel(page)).toHaveAttribute("data-panel-kind", "link");
      await expect(panel(page)).toContainText("Plan document");
      await goTo(page, "Second chat");
      await heading(page, "Notes of the second chat");
    });

    test("brings back an open side question when switching between Agents, and stays closed once dismissed", async ({ openApp }) => {
      const agentA = {
        machine_id: MACHINE.id,
        session_id: "agent-a",
        title: "Agent Alpha",
        name: "Agent Alpha",
        state: "idle",
        status: "idle",
        agent: "claude",
        online: true,
        cwd: FOLDER,
        updated_at: AT,
        children: { total: 1, sides: 1 },
        capabilities: { send: true, interrupt: true, approve: true },
      };
      const agentB = {
        ...agentA,
        session_id: "agent-b",
        title: "Agent Beta",
        name: "Agent Beta",
        children: undefined,
      };
      const sideA = {
        ...agentA,
        session_id: "side-a1",
        title: "Saved side question",
        name: "Saved side question",
        folded_under: "agent-a",
        folded_as: "side",
        children: undefined,
      };
      const page = await openApp({
        path: `/s/${MACHINE.id}/agent-a`,
        features: ["sessions_side_fold", "session_side"],
        storage: { "persona.labs.side_workspace": workspace ? "1" : "0" },
        api: ({ path }) => {
          if (path === "/sessions") return { body: { sessions: [MAIN_SESSION, agentA, agentB, sideA] } };
          if (path === "/assistant") return { body: { machine_id: MACHINE.id, main: MAIN_ID, conversations: [MAIN_SESSION], tasks: [], memory: [] } };
          if (path === `/sessions/${MACHINE.id}/agent-a`) return { body: { session: agentA } };
          if (path === `/sessions/${MACHINE.id}/agent-b`) return { body: { session: agentB } };
          if (path === `/sessions/${MACHINE.id}/side-a1`) return { body: { session: sideA } };
          if (path === `/sessions/${MACHINE.id}/agent-a/items`) return { body: reply("agent-a", "Alpha transcript.") };
          if (path === `/sessions/${MACHINE.id}/agent-b/items`) return { body: reply("agent-b", "Beta transcript.") };
          if (path === `/sessions/${MACHINE.id}/side-a1/items`) return { body: reply("side-a1", "Saved side answer.") };
          return undefined;
        },
      });

      const sideButton = page.locator("button[data-side-sessions]").first();
      await expect(sideButton).toBeVisible();
      await sideButton.click();
      await expect(panel(page)).toHaveAttribute("data-panel-kind", "sides");
      await expect(panel(page)).toContainText("Saved side answer.");

      await goTo(page, "Agent Beta");
      await expect(panel(page)).toHaveCount(0);

      await goTo(page, "Agent Alpha");
      await expect(panel(page)).toHaveAttribute("data-panel-kind", "sides");
      await expect(panel(page)).toContainText("Saved side answer.");

      await panel(page).getByRole("button", { name: "Close panel", exact: true }).click();
      await expect(panel(page)).toHaveCount(0);

      await goTo(page, "Agent Beta");
      await expect(panel(page)).toHaveCount(0);
      await goTo(page, "Agent Alpha");
      await expect(panel(page)).toHaveCount(0);
    });
  });
}
