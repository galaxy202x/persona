import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import test from "node:test";
import { SETUP_SCHEME, SETUP_URL, setupAsset, setupFile } from "../src/setup-page.js";

const source = (name: string) => readFile(join(import.meta.dirname, "..", "..", "src", name), "utf8");

test("the setup scheme serves its page's allowlisted files with fixed content types and nothing else", () => {
  assert.equal(SETUP_SCHEME, "persona-setup");
  assert.equal(SETUP_URL, "persona-setup://app/setup.html");
  const expected: ReadonlyArray<readonly [string, string]> = [
    ["setup.html", "text/html; charset=utf-8"],
    ["setup.css", "text/css; charset=utf-8"],
    ["setup.cjs", "text/javascript; charset=utf-8"],
    ["app-icon.png", "image/png"],
    ["app-icon-dark.png", "image/png"],
  ];
  for (const [name, contentType] of expected) {
    const url = `persona-setup://app/${name}`;
    const asset = setupAsset(url);
    assert.ok(asset?.file.startsWith("file://") && asset.file.endsWith(`/setup/${name}`), `${name}: ${asset?.file}`);
    assert.equal(asset?.contentType, contentType);
    assert.equal(setupFile(url), asset?.file);
    assert.deepEqual(setupAsset(url, "HEAD"), asset);
  }
  assert.equal(setupAsset(SETUP_URL, "POST"), undefined);
  assert.equal(setupFile(SETUP_URL, "PUT"), undefined);
  for (const raw of [
    "persona-setup://app/setup-preload.cjs", "persona-setup://app/main.js", "persona-setup://app/locales/en.json",
    "persona-setup://app/", "persona-setup://app/setup/setup.html", "persona-setup://app/../main.js",
    "persona-setup://app/%2e%2e/main.js", "persona-setup://app/setup%2Ehtml", "persona-setup://app/..\\main.js",
    "persona-setup://other/setup.html", "persona-setup://app:1/setup.html", "persona-setup://someone@app/setup.html",
    "persona-setup://app/setup.html?x=1", "persona-setup://app/setup.html#top", "persona-island://app/setup.html",
    "file:///setup.html", "https://app/setup.html", "not a url",
  ]) assert.equal(setupAsset(raw), undefined, raw);
});

test("packaged setup loads through the registered persona-setup scheme without relaxing fuses", async () => {
  const main = await source("main.ts");
  const registerMatches = main.match(/protocol\.registerSchemesAsPrivileged\(/g) ?? [];
  assert.equal(registerMatches.length, 1, "Electron accepts only one registerSchemesAsPrivileged call");
  assert.match(main, /scheme:\s*ISLAND_SCHEME[\s\S]*scheme:\s*SETUP_SCHEME/);
  assert.match(main, /installSetupProtocol\(\);/);
  assert.match(main, /await setup\.loadURL\(SETUP_URL\);/);
  assert.ok(!main.includes("setup.loadFile("), "setup must not load from file:// inside app.asar");

  const setupIPC = await source("setup-ipc.ts");
  assert.match(setupIPC, /sender\.getURL\(\)\s*===\s*SETUP_URL/);
  assert.ok(!setupIPC.includes("pathToFileURL"), "setup IPC must authorize only the persona-setup URL");

  const builder = await readFile(join(import.meta.dirname, "..", "..", "electron-builder.yml"), "utf8");
  assert.match(builder, /grantFileProtocolExtraPrivileges:\s*false/);
  assert.match(builder, /onlyLoadAppFromAsar:\s*true/);
  assert.match(builder, /enableEmbeddedAsarIntegrityValidation:\s*true/);
});

test("connection recovery keeps diagnostics behind the closed disclosure in all three languages", async () => {
  const { runInNewContext } = await import("node:vm");
  const html = await source("setup.html");
  assert.match(html, /<details id="error-tech-wrap"[^>]*>[\s\S]*id="error-tech-guidance"[\s\S]*id="error-tech-code"[\s\S]*<\/details>/);
  const js = await source("setup.js");
  const render = js.slice(js.indexOf("function showError("), js.indexOf("function syncLayout("));
  for (const locale of ["en", "zh-Hans", "ja"]) {
    const words: Record<string, string> = JSON.parse(await source(`locales/${locale}.json`));
    const errorTitle = { textContent: "" };
    const errorBody = { textContent: "" };
    const errorTechWrap = { open: true, hidden: true };
    const errorTechGuidance = { textContent: "", hidden: true };
    const errorTechCode = { textContent: "", hidden: true };
    const scope = {
      response: { errorCode: "", technical: "ERR_SSL_PROTOCOL_ERROR", error: "personad TLS on 18660 or 18662" },
      t: (key: string) => words[key] ?? key, errorTitle, errorBody, errorTechWrap, errorTechGuidance, errorTechCode,
      errorCard: { hidden: true },
    };
    for (const code of ["invalid_url", "tls_protocol", "connection_refused", "cert_untrusted", "unknown", "retry_failed"]) {
      scope.response.errorCode = code;
      errorTechWrap.open = true;
      runInNewContext(render + "\nshowError(response);", scope);
      assert.doesNotMatch(errorTitle.textContent + errorBody.textContent, /\b(?:personad|TLS|18660|18662|ERR_SSL_PROTOCOL_ERROR)\b/);
      assert.equal(errorTechWrap.open, false);
      assert.equal(errorTechWrap.hidden, false);
      assert.equal(errorTechCode.textContent, "ERR_SSL_PROTOCOL_ERROR");
      if (code === "tls_protocol") assert.match(errorTechGuidance.textContent, /18660.*18662/);
      if (code === "connection_refused" || code === "invalid_url") assert.match(errorTechGuidance.textContent, /personad/);
    }
    scope.response = { errorCode: "unknown", technical: "https://example.com/?token=fixture", error: "personad TLS on 18660" };
    runInNewContext(render + "\nshowError(response);", scope);
    assert.equal(errorTechWrap.hidden, true);
    assert.equal(errorBody.textContent, words.err_unknown_body);
  }
});

test("setup input detection preserves subpaths, gates HTTP-to-TLS upgrade on valid pin/port, and recognizes trailing-slash links", async () => {
  const { runInNewContext } = await import("node:vm");
  const js = await source("setup.js");
  const helpers = js.slice(js.indexOf("function stripQuotes("), js.indexOf("function updateInputDetection("));
  const scope = { URL, URLSearchParams };
  const detect = runInNewContext(`${helpers}\ndetectInputKind;`, scope) as (raw: string) => {
    kind: string;
    linkURL?: string;
    suggestedHub?: string;
    hasPin?: boolean;
  };
  const validFP = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA";

  // Direct-TLS link with subpath preserves /persona/ on the upgraded HTTPS hub address.
  const subpathTLS = detect(
    `persona-link pair 'persona://link?url=http%3A%2F%2F192.0.2.10%3A18660%2Fpersona&tls=18662&fp=${validFP}&token=jp_1'`,
  );
  assert.equal(subpathTLS.kind, "link");
  assert.equal(subpathTLS.suggestedHub, "https://192.0.2.10:18662/persona/");

  // Without a valid SPKI pin or with an out-of-range tls port, HTTP stays HTTP instead of upgrading to broken HTTPS.
  const noPin = detect("persona://link?url=http%3A%2F%2F192.0.2.10%3A18660%2Fpersona&tls=18662&token=jp_1");
  assert.equal(noPin.kind, "link");
  assert.equal(noPin.suggestedHub, "http://192.0.2.10:18660/persona/");

  const badPort = detect(`persona://link?url=http%3A%2F%2F192.0.2.10%3A18660%2Fpersona&tls=70000&fp=${validFP}&token=jp_1`);
  assert.equal(badPort.kind, "link");
  assert.equal(badPort.suggestedHub, "http://192.0.2.10:18660/persona/");

  // Non-HTTP(S) or credentialed url parameters must not be suggested as a Hub address.
  assert.equal(detect("persona://link?url=javascript%3Aalert(1)&token=jp_1").suggestedHub, "");
  assert.equal(detect("persona://link?url=https%3A%2F%2Fuser%3Apass%40hub.example&token=jp_1").suggestedHub, "");

  // Trailing-slash persona://link/? and persona://pair/? match link-contract.cts and connect-input.ts; fragments on link are rejected.
  const trailingLink = detect("persona://link/?url=https%3A%2F%2Fhub.example%2Fpersona&token=jp_1");
  assert.equal(trailingLink.kind, "link");
  assert.equal(trailingLink.suggestedHub, "https://hub.example/persona/");
  assert.equal(detect("persona://link?url=https%3A%2F%2Fhub.example&token=jp_1#frag").kind, "hub");

  const trailingPair = detect(`persona://pair/?url=https%3A%2F%2Fhub.example%2Fpersona&token=jp_1&fp=${validFP}`);
  assert.equal(trailingPair.kind, "pair");
  assert.equal(trailingPair.hasPin, true);

  // Pasted POST /api/v1/auth/pair-codes JSON replies are detected as pair (with fallback to pair_url), while
  // computer-pairing JSON replies stay link (or non-pair when machine is set without pair_url).
  const pairJSON = detect(JSON.stringify({
    token: "",
    url: "",
    fp: "",
    pair_url: `persona://pair?url=http%3A%2F%2F192.0.2.10%3A18660&token=jp_json&fp=${validFP}&tls=18662`,
  }));
  assert.equal(pairJSON.kind, "pair");
  assert.equal(pairJSON.hasPin, true);

  const directPairJSON = detect(`'${JSON.stringify({ token: "jp_plain", url: "https://hub.example.com" })}'`);
  assert.equal(directPairJSON.kind, "pair");
  assert.equal(directPairJSON.hasPin, false);

  const machineJSON = detect(JSON.stringify({ token: "jp_machine", url: "https://hub.example.com", machine: "laptop" }));
  assert.equal(machineJSON.kind, "hub");

  const escapedLinkJSON = detect(
    `{"pair_url":"persona:\\/\\/link?url=http%3A%2F%2F192.0.2.10%3A18660&tls=18662&fp=${validFP}&token=jp_1"}`,
  );
  assert.equal(escapedLinkJSON.kind, "link");
  assert.equal(escapedLinkJSON.suggestedHub, "https://192.0.2.10:18662/");
});

test("first-run onboarding keeps the no-hub guidance inside the collapsed help region with keyboard-accessible disclosure", async () => {
  const { runInNewContext } = await import("node:vm");
  const html = await source("setup.html");
  assert.match(
    html,
    /<button id="toggle-help"[^>]*aria-expanded="false"[^>]*aria-controls="onboarding-help"/,
    "help toggle must start collapsed with aria-expanded and aria-controls",
  );
  const helpMatch = html.match(/<div id="onboarding-help"([^>]*)>([\s\S]*?)<\/div>\s*<\/div>\s*<!-- Persona Link section -->/);
  assert.ok(helpMatch, "setup.html must define #onboarding-help");
  const helpAttrs = helpMatch[1] ?? "";
  const helpInner = helpMatch[2] ?? "";
  assert.match(helpAttrs, /\bhidden\b/, "#onboarding-help must start hidden so default first-screen layout stays clean");
  assert.match(helpAttrs, /role="region"/, "#onboarding-help must expose a region landmark");
  assert.match(helpAttrs, /aria-labelledby="toggle-help"/, "#onboarding-help must be labelled by #toggle-help");

  const disclosureMatch = helpInner.match(/<details id="onboarding-no-hub"([^>]*)>([\s\S]*?)<\/details>/);
  assert.ok(disclosureMatch, "#onboarding-no-hub disclosure must live inside #onboarding-help");
  const disclosureAttrs = disclosureMatch[1] ?? "";
  const disclosureInner = disclosureMatch[2] ?? "";
  assert.doesNotMatch(disclosureAttrs, /\bopen\b/, "#onboarding-no-hub must start closed");
  assert.match(disclosureInner, /<summary[^>]*>[\s\S]*<svg[\s\S]*<span data-i18n="help_no_hub_toggle"><\/span>[\s\S]*<\/summary>/);
  for (const key of ["help_no_hub_what", "help_no_hub_others", "help_no_hub_yours"]) {
    assert.match(disclosureInner, new RegExp(`data-i18n="${key}"`), `#onboarding-no-hub must render ${key}`);
  }

  const js = await source("setup.js");
  const start = js.indexOf('toggleHelpButton.addEventListener("click"');
  const end = js.indexOf('openLinkViewButton.addEventListener("click"', start);
  assert.notEqual(start, -1, "setup.js must wire toggleHelpButton");
  assert.notEqual(end, -1, "setup.js must keep openLinkViewButton after help handlers");
  const snippet = js.slice(start, end);

  let clickHandler: (() => void) | undefined;
  let toggleHandler: (() => void) | undefined;
  let helpScrolled = 0;
  let noHubScrolled = 0;
  const attrs = new Map<string, string>([["aria-expanded", "false"]]);
  const onboardingHelp = {
    hidden: true,
    scrollIntoView() { helpScrolled += 1; },
  };
  const onboardingNoHub = {
    open: false,
    addEventListener(event: string, fn: () => void) {
      if (event === "toggle") toggleHandler = fn;
    },
    scrollIntoView() { noHubScrolled += 1; },
  };
  const toggleHelpButton = {
    addEventListener(event: string, fn: () => void) {
      if (event === "click") clickHandler = fn;
    },
    setAttribute(name: string, value: string) {
      attrs.set(name, value);
    },
  };
  runInNewContext(snippet, { toggleHelpButton, onboardingHelp, onboardingNoHub });
  assert.ok(clickHandler, "toggleHelpButton must register a click listener");
  assert.ok(toggleHandler, "onboardingNoHub must register a toggle listener");

  clickHandler();
  assert.equal(onboardingHelp.hidden, false);
  assert.equal(attrs.get("aria-expanded"), "true");
  assert.equal(helpScrolled, 1);

  onboardingNoHub.open = true;
  toggleHandler();
  assert.equal(noHubScrolled, 1);

  clickHandler();
  assert.equal(onboardingHelp.hidden, true);
  assert.equal(attrs.get("aria-expanded"), "false");
  assert.equal(onboardingNoHub.open, false, "collapsing help resets the nested no-hub disclosure");
});

test("beginner onboarding and connection-failure copy are complete, aligned with current paths, and free of CLI walls in all locales", async () => {
  const expectedPaths: Record<"en" | "zh-Hans" | "ja", readonly string[]> = {
    en: [
      "Settings › Devices",
      "Settings › Devices & Persona Server › Devices & Pairing › Devices",
      "Settings › Advanced › Devices",
    ],
    "zh-Hans": [
      "设置 › 设备",
      "设置 › 设备与 Persona 服务器 › 设备与配对 › 设备",
      "设置 › 高级 › 设备",
    ],
    ja: [
      "設定 › デバイス",
      "設定 › デバイスと Persona サーバー › デバイスとペアリング › デバイス",
      "設定 › 詳細 › デバイス",
    ],
  };
  const cliWall = /\b(?:personad|persona-link|curl|docker|brew|npm|ssh)\b|`|\$\s/;
  const techLeak = /\b(?:personad|TLS|18660|18662|ERR_[A-Z0-9_]+)\b/;
  const requiredHelpKeys = [
    "hub_hint",
    "help_toggle",
    "help_step_1",
    "help_step_2",
    "help_no_hub_toggle",
    "help_no_hub_what",
    "help_no_hub_others",
    "help_no_hub_yours",
  ] as const;
  const recoveryErrorBodies = [
    "err_invalid_url_body",
    "err_cert_untrusted_body",
    "err_cert_pin_mismatch_body",
    "err_cert_expired_body",
    "err_tls_protocol_body",
    "err_connection_refused_body",
    "err_dns_failed_body",
    "err_timeout_body",
    "err_offline_body",
    "err_unknown_body",
    "hub_connection_failed",
    "hub_connection_retry_failed",
  ] as const;

  for (const locale of ["en", "zh-Hans", "ja"] as const) {
    const words: Record<string, string> = JSON.parse(await source(`locales/${locale}.json`));
    for (const key of requiredHelpKeys) {
      const value = words[key];
      assert.ok(typeof value === "string" && value.trim().length > 0, `${locale}.${key} must be non-empty`);
      assert.doesNotMatch(value, cliWall, `${locale}.${key} must not contain raw CLI commands`);
      assert.doesNotMatch(value, techLeak, `${locale}.${key} must stay plain-language`);
    }
    for (const path of expectedPaths[locale]) {
      assert.ok((words.help_step_1 ?? "").includes(path), `${locale}.help_step_1 must include current Settings path: ${path}`);
    }
    for (const key of recoveryErrorBodies) {
      const value = words[key];
      assert.ok(typeof value === "string" && value.trim().length > 0, `${locale}.${key} must be non-empty`);
      assert.doesNotMatch(value, techLeak, `${locale}.${key} must keep technical details behind disclosure`);
    }
  }
});
