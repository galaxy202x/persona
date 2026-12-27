// The built-in features that move to the marketplace once the owner confirms, and the update confirmation that lists
// what a newer release leaves out (#42544). Run against a loopback web client whose API is scripts/mock/mock_hub.py:
//   PORT=18790 MOCK_EXTENSIONS=1 MOCK_HUB_UPDATE=available python3 scripts/mock/mock_hub.py
//   PERSONA_HUB_URL=http://127.0.0.1:18790 npm run dev -- --port 5190
//   node web/e2e/handoff-review.mjs http://127.0.0.1:5190/ [screenshot-directory]
import assert from "node:assert/strict";
import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { expect } from "@playwright/test";
import { chromium } from "playwright-core";

const [address, shots] = process.argv.slice(2);
const base = new URL(address);
assert.ok(base.protocol === "http:" && ["127.0.0.1", "[::1]"].includes(base.hostname));
const health = await fetch(new URL("/api/v1/health", base), { signal: AbortSignal.timeout(5000), redirect: "error" });
assert.equal((await health.json()).version, "mock");
if (shots) await mkdir(shots, { recursive: true });

const TEXT = {
  en: { briefing: "Daily briefing", github: "GitHub", second: "Second opinion", code: "Run programs on the Persona server", network: "Connect to the network", unavailable: "The extension marketplace can’t be read right now. This feature keeps working; try again later", update: "Update Persona server", anyway: "Update anyway", retry: "Try again" },
  "zh-Hans": { briefing: "每日简报", github: "GitHub", second: "第二意见", code: "在 Persona 服务器上运行程序", network: "访问网络", unavailable: "暂时读不到扩展市场。这个功能照常使用，请稍后重试", update: "更新 Persona 服务器", anyway: "仍要更新", retry: "重试" },
  ja: { briefing: "デイリーブリーフィング", github: "GitHub", second: "セカンドオピニオン", code: "Persona サーバーでプログラムを実行", network: "ネットワークに接続", unavailable: "拡張機能マーケットを読み込めません。この機能は引き続き使えます。しばらくしてからもう一度お試しください", update: "Persona サーバーをアップデート", anyway: "このままアップデート", retry: "再試行" },
};

async function scenario(browser, width, theme, language) {
  const words = TEXT[language];
  const name = `${width}-${theme}-${language}`;
  const context = await browser.newContext({
    baseURL: base.origin, viewport: { width, height: 844 }, hasTouch: width < 768, colorScheme: theme, reducedMotion: "reduce", serviceWorkers: "block",
  });
  const code = { key: "runs_code", title: words.code };
  const line = (id, title, more) => ({ id, name: title, reason: "not_saved", ready: true, market: "official", version: "1.4.0", permissions_digest: `digest-${id}`, permissions: [code], ...more });
  let waiting = [
    line("briefing", words.briefing),
    line("github", words.github, { reason: "needs_permission", permissions: [code, { key: "network", title: words.network, detail: "api.github.com" }], added_permissions: [{ key: "network", title: words.network, detail: "logs.example.com" }] }),
    line("second-opinion", words.second),
  ];
  let marketDown = false;
  const writes = [];
  const asked = [];
  try {
    await context.addInitScript(({ appearance, lang }) => {
      localStorage.setItem("persona.token", "mock");
      localStorage.setItem("persona.language", lang);
      localStorage.setItem("persona.theme", appearance);
    }, { appearance: theme, lang: language });
    await context.route("**/api/v1/**", async (route) => {
      const url = new URL(route.request().url());
      const method = route.request().method();
      const path = url.pathname.replace("/api/v1/plugins", "/api/v1/extensions");
      if (path === "/api/v1/extensions/-/upgrades" && method === "GET") {
        const carried = url.searchParams.get("carried");
        if (carried !== null) asked.push(carried);
        return route.fulfill({ json: {
          auto: true, upgrades: [], off: [], last: {}, market_handoffs: {},
          handoff_review: marketDown ? waiting.map(({ id, name: title, reason }) => ({ id, name: title, reason, ready: false, detail: words.unavailable })) : waiting,
          ...(carried === null ? {} : { pauses: waiting.filter((w) => !carried.split(",").includes(w.id)).map((w) => ({ id: w.id, name: w.name })) }),
        } });
      }
      if (path === "/api/v1/extensions/-/catalog/preview" && method === "POST") {
        const { extension: id } = route.request().postDataJSON();
        writes.push(`preview ${id}`);
        if (id === "second-opinion") return route.fulfill({ status: 400, json: { error: "offline", code: "invalid_plugin" } });
        return route.fulfill({ json: { preview_id: `pv-${id}`, permissions_digest: `digest-${id}`, manifest: { id, name: id, version: "1.4.0" }, permissions: [], upgrade: true, expires_at: "2099-01-01T00:00:00Z" } });
      }
      const upgraded = /^\/api\/v1\/extensions\/([^/]+)\/-\/upgrade$/.exec(path)?.[1];
      if (upgraded && method === "POST") {
        writes.push(`upgrade ${upgraded} ${route.request().postDataJSON().permissions_digest}`);
        waiting = waiting.filter((w) => w.id !== upgraded);
        return route.fulfill({ json: { id: upgraded, name: upgraded, kind: "", status: "running" } });
      }
      if (path === "/api/v1/hub/update") {
        const response = await route.fetch({ method: "GET", postData: undefined });
        const status = await response.json();
        const latest = { ...status.latest, version: "0.9.0", notes: undefined, builtin_extensions: ["github"] };
        if (method === "POST") writes.push("update"); // answered here: the mock's own state stays the same for the next run
        return route.fulfill({ response, json: { ...status, latest, ...(method === "POST" ? { state: "downloading" } : {}) } });
      }
      return route.continue();
    });
    const page = await context.newPage();
    const pageErrors = [];
    page.on("pageerror", (error) => pageErrors.push(error.message));
    const shot = async (what) => shots && page.screenshot({ path: join(shots, `${what}-${name}.png`) });
    const fits = async (locator) => assert.ok(await locator.evaluate((el) => el.scrollWidth <= el.clientWidth), `${name}: overflows sideways`);
    const card = page.getByTestId("handoff-review-card");
    const dialog = page.getByRole("dialog").last();

    // Settings › Integrations: one card, one list, one confirmation.
    await page.goto("/settings?tab=integrations");
    await expect(card).toBeVisible({ timeout: 30_000 });
    await fits(card);
    await shot("extensions-card");
    await card.getByRole("button").click();
    await expect(dialog.locator("[data-handoff-item]")).toHaveCount(3);
    await expect(dialog.getByText("logs.example.com")).toBeVisible();
    await fits(dialog);
    await shot("list");
    assert.deepEqual(writes, [], "Opening the list changed the hub");
    await dialog.getByTestId("handoff-review-confirm").click();
    await expect(dialog.getByTestId("handoff-review-confirm")).toHaveCount(0);
    assert.deepEqual(writes, ["preview briefing", "upgrade briefing digest-briefing", "preview github", "upgrade github digest-github", "preview second-opinion"]);
    await expect(dialog.locator("[data-handoff-item='second-opinion'] .text-red").first()).toBeVisible();
    await shot("results");

    // The marketplace cannot be read: nothing to confirm, try again later.
    marketDown = true;
    await dialog.getByRole("button", { name: words.retry }).click();
    await expect(dialog.getByText(words.unavailable)).toBeVisible();
    await expect(dialog.getByTestId("handoff-review-confirm")).toHaveCount(0);
    await shot("marketplace-unavailable");

    // The update's confirmation names what pauses, and the update still starts.
    marketDown = false;
    writes.length = 0;
    await page.goto("/settings?tab=hub");
    await expect(card).toBeVisible({ timeout: 30_000 });
    await card.scrollIntoViewIfNeeded();
    await shot("update-page");
    await page.locator('[data-settings-group="hub-update"]').getByRole("button", { name: words.update }).click();
    await expect(dialog.getByTestId("paused-features")).toContainText(words.second);
    assert.deepEqual([asked.at(-1), writes], ["github", []]);
    await fits(dialog);
    await shot("update-confirmation");
    await dialog.getByRole("button", { name: words.anyway }).click();
    await expect(page.getByTestId("paused-features")).toHaveCount(0);
    assert.deepEqual(writes, ["update"]);
    assert.deepEqual(pageErrors, []);
  } finally {
    await context.close();
  }
}

const browser = await chromium.launch({ executablePath: process.env.CHROME_BIN, ...(process.env.CHROME_BIN ? {} : { channel: "chrome" }) });
try {
  const languages = (process.env.LANGUAGES ?? "en,zh-Hans,ja").split(",");
  for (const language of languages) {
    for (const [width, theme] of [[1280, "light"], [1280, "dark"], [390, "light"], [390, "dark"]]) await scenario(browser, width, theme, language);
  }
  console.log("Handoff list, one confirmation, unreadable marketplace and update reminder passed.");
} finally {
  await browser.close();
}
