import type { Page } from "@playwright/test";
import { expect, test, type OpenAppFn } from "./fixtures/mock-hub";
import {
  FILES, FILES_REFUSED, ID, ONLY_ID, ONLY_SECRET, REFUSED, SAVED, SECRET, SPLIT,
} from "../../src/test/aws-credential-cases";

// Settings › Integrations › Cloud Hosts › AWS credentials, pasted into with the browser's own copy and paste: the
// clipboard's text reaches the field as it was copied, line breaks and all, which jsdom cannot show.
const detail = {
  id: "cloud-hosts", name: "Cloud Hosts", kind: "process", status: "running", source: "installed", enabled: true, version: "0.3.2", config: {},
  secrets: [{ name: "aws_credentials", title: "AWS credentials", description: "The text of an AWS credentials file.", set: false }],
};

async function openDialog(openApp: OpenAppFn, options: Parameters<OpenAppFn>[0] = {}) {
  const sent: { method: string; body: unknown }[] = [];
  const page = await openApp({
    path: "/settings?tab=integrations&integration=extension:cloud-hosts",
    features: ["extensions"],
    apiOverride: (path, request) => {
      if (path === "/managers") return { default: "assistant", managers: [{ id: "assistant", name: "Default", builtin: true, online: true }] };
      if (path === "/auth/tokens") return { current: "", tokens: [] };
      if (!/^\/(extensions|plugins)\/cloud-hosts\/-\//.test(path)) return;
      if (request.method() === "GET") return detail;
      sent.push({ method: request.method(), body: request.postDataJSON() });
      return { ...detail, secrets: [{ ...detail.secrets[0], set: true }] };
    },
    ...options,
  });
  const row = page.getByRole("button", { name: /AWS credentials/ });
  const dialog = page.getByRole("dialog");
  const clipboard = await page.context().newPage();
  await clipboard.goto("about:blank");
  const open = async () => {
    await page.bringToFront();
    await row.click();
    await expect(dialog).toBeVisible();
  };
  const copy = async (text: string) => {
    await clipboard.bringToFront();
    await clipboard.setContent("<p id=text>text</p>");
    await clipboard.evaluate((value) => {
      document.addEventListener("copy", (e) => {
        e.clipboardData!.setData("text/plain", value);
        e.preventDefault();
      }, { once: true });
      getSelection()!.selectAllChildren(document.getElementById("text")!);
    }, text);
    await clipboard.keyboard.press("ControlOrMeta+c");
    await page.bringToFront();
  };
  const paste = async (field: ReturnType<Page["locator"]>, text: string) => {
    await copy(text);
    await field.click();
    await page.keyboard.press("ControlOrMeta+v");
  };
  await open();
  return {
    page, dialog, sent, open, paste,
    id: dialog.getByLabel("Access key ID", { exact: true }),
    secret: dialog.getByLabel("Secret access key", { exact: true }),
    file: dialog.getByLabel("AWS credentials", { exact: true }),
    save: dialog.getByRole("button", { name: "Save", exact: true }),
    alert: dialog.getByRole("alert"),
  };
}

test.describe("AWS credentials of Cloud Hosts", () => {
  test.setTimeout(120_000);

  for (const into of ["id", "secret"] as const) {
    test(`a whole paste into the ${into} field fills both and is sent as an account`, async ({ openApp }) => {
      const d = await openDialog(openApp);
      for (const [name, text] of Object.entries(SPLIT)) {
        await test.step(name, async () => {
          await d.paste(d[into], text);
          await expect(d.id).toHaveValue(ID);
          await expect(d.secret).toHaveValue(SECRET);
          await expect(d.secret).toHaveAttribute("type", "password");
          await expect(d.alert).toHaveCount(0);
          d.sent.length = 0;
          await d.save.click();
          await expect(d.dialog).toHaveCount(0);
          expect(d.sent).toEqual([{ method: "PUT", body: { value: SAVED } }]);
          await d.open();
        });
      }
    });
  }

  test("a paste without exactly one key id and one secret is refused, and nothing is sent", async ({ openApp }) => {
    const d = await openDialog(openApp);
    for (const [name, { text }] of Object.entries(REFUSED)) {
      await test.step(name, async () => {
        await d.paste(d.id, text);
        await expect(d.alert).toBeVisible();
        await expect(d.id).toHaveValue("");
        await expect(d.secret).toHaveValue("");
        await expect(d.save).toBeDisabled();
        await d.page.keyboard.press("Enter");
        for (const part of text.match(/[A-Za-z0-9/+=]{12,}/g) ?? []) expect(await d.alert.textContent()).not.toContain(part);
      });
      // a fresh dialog has no message left over from the one before
      await d.dialog.getByRole("button", { name: "Cancel" }).click();
      await expect(d.dialog).toHaveCount(0);
      await d.open();
    }
    expect(d.sent).toEqual([]);
  });

  test("one key without the other names the missing one, and nothing is sent", async ({ openApp }) => {
    const d = await openDialog(openApp);
    for (const [field, texts, missing] of [
      [d.id, [ID, ...Object.values(ONLY_ID)], "The Secret access key is missing."],
      [d.secret, [SECRET, ...Object.values(ONLY_SECRET)], "The Access key ID is missing."],
    ] as const) {
      for (const text of texts) {
        await d.paste(field, text);
        await expect(field).toHaveValue(text.includes(ID) ? ID : SECRET);
        await d.save.click();
        await expect(d.alert).toContainText(missing);
        await field.fill("");
      }
    }
    // a secret stays out of the field that shows what it holds
    await d.paste(d.id, SECRET);
    await expect(d.alert).toContainText("This looks like a Secret access key.");
    await expect(d.id).toHaveValue("");
    expect(d.sent).toEqual([]);
  });

  test("the text of a credentials file is sent as it is, or refused", async ({ openApp }) => {
    const d = await openDialog(openApp);
    const useFile = () => d.dialog.getByRole("button", { name: "Paste a credentials file (INI) instead" }).click();
    for (const [name, { text }] of Object.entries(FILES)) {
      await test.step(name, async () => {
        await useFile();
        d.sent.length = 0;
        await d.paste(d.file, text.replaceAll("\n", "\r\n"));
        await d.save.click();
        await expect(d.dialog).toHaveCount(0);
        expect(d.sent).toEqual([{ method: "PUT", body: { value: text } }]);
        await d.open();
      });
    }
    d.sent.length = 0;
    for (const [name, { text }] of Object.entries(FILES_REFUSED)) {
      await test.step(name, async () => {
        await useFile();
        await d.paste(d.file, text);
        await d.save.click();
        await expect(d.alert).toContainText("Not saved");
        await d.dialog.getByRole("button", { name: "Cancel" }).click();
        await expect(d.dialog).toHaveCount(0);
        await d.open();
      });
    }
    expect(d.sent).toEqual([]);
  });

  test("typed by hand, the secret is hidden until shown", async ({ openApp }) => {
    const d = await openDialog(openApp);
    await d.id.click();
    await d.page.keyboard.type(ID);
    await d.secret.click();
    await d.page.keyboard.type(SECRET);
    await expect(d.secret).toHaveAttribute("type", "password");
    await d.dialog.getByRole("button", { name: "Show" }).click();
    await expect(d.secret).toHaveAttribute("type", "text");
    await expect(d.secret).toHaveValue(SECRET);
    await d.secret.press("Enter");
    await expect(d.dialog).toHaveCount(0);
    expect(d.sent).toEqual([{ method: "PUT", body: { value: SAVED } }]);
  });

  for (const theme of ["light", "dark"] as const) {
    test(`fits a phone's width (${theme})`, async ({ openApp }, info) => {
      const d = await openDialog(openApp, { theme, viewport: { width: 390, height: 844 } });
      const shot = async (name: string) => {
        const path = info.outputPath(`${name}.png`);
        await d.page.screenshot({ path, animations: "disabled" });
        await info.attach(name, { path, contentType: "image/png" });
      };
      const fits = async () => {
        expect(await d.page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
        for (const part of [d.id, d.secret, d.save]) {
          const box = (await part.boundingBox())!;
          expect(box.x).toBeGreaterThanOrEqual(0);
          expect(box.x + box.width).toBeLessThanOrEqual(390);
          expect(box.y + box.height).toBeLessThanOrEqual(844);
        }
      };
      await fits();
      await shot("empty");
      await d.paste(d.id, SPLIT["a CSV"]);
      await expect(d.dialog.getByRole("status")).toBeVisible();
      await fits();
      await shot("split");
      await d.paste(d.id, REFUSED["two INI accounts"].text);
      await expect(d.alert).toBeVisible();
      await fits();
      await shot("refused");
      await d.dialog.getByRole("button", { name: "Paste a credentials file (INI) instead" }).click();
      await d.dialog.getByRole("button", { name: "Show" }).click();
      await d.paste(d.file, FILES_REFUSED["a second account without a secret"].text);
      await d.save.click();
      await expect(d.alert).toContainText("Account 2 is missing aws_secret_access_key.");
      await shot("file");
    });
  }
});
