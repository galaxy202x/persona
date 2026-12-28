import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { access, mkdir, mkdtemp, rm, utimes, writeFile } from "node:fs/promises";
import { registerHooks } from "node:module";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { CURRENT, line, metricsFields, PREVIOUS, readerAllowed, ShellDiagnostics, word, type DiagnosticsFiles } from "../src/dev-diagnostics-core.js";

function memoryFiles(): DiagnosticsFiles & { data: Map<string, string> } {
  const data = new Map<string, string>();
  return {
    data,
    async append(name, text) { data.set(name, (data.get(name) ?? "") + text); },
    async size(name) { return (data.get(name) ?? "").length; },
    async read(name) {
      const v = data.get(name);
      if (v === undefined) throw new Error("missing");
      return v;
    },
    async rename(from, to) {
      data.set(to, data.get(from) ?? "");
      data.delete(from);
    },
    async removeAll() { data.clear(); },
  };
}

const T0 = Date.parse("2027-01-15T08:00:00Z");

test("lines are JSON with t, kind and the fields, keys sorted, as the page writes them", () => {
  assert.equal(line(T0, "power", { on_battery: true, event: "suspend" }), '{"event":"suspend","kind":"power","on_battery":true,"t":"2027-01-15T08:00:00.000Z"}');
});

test("only code-chosen words are kept", () => {
  assert.equal(word("crashed"), "crashed");
  assert.equal(word("Utility: Network Service"), "Utility: Network Service");
  assert.equal(word("/Users/someone/x"), "other");
  assert.equal(word(undefined), "other");
  assert.equal(word("x".repeat(49)), "other");
});

test("a minute sums each process type's CPU, wakeups and memory", () => {
  const fields = metricsFields([
    { type: "Browser", cpu: { percentCPUUsage: 1.24, idleWakeupsPerSecond: 10 }, memory: { workingSetSize: 102400 } },
    { type: "Tab", cpu: { percentCPUUsage: 3.0, idleWakeupsPerSecond: 40.4 }, memory: { workingSetSize: 204800 } },
    { type: "Tab", cpu: { percentCPUUsage: 0.5 }, memory: { workingSetSize: 51200 } },
  ], true);
  assert.deepEqual(fields, {
    processes: { Browser: { n: 1, cpu: 1.2, wakeups: 10, memory_mb: 100 }, Tab: { n: 2, cpu: 3.5, wakeups: 40, memory_mb: 250 } },
    on_battery: true,
  });
});

test("only the hub page's main frame may turn it on or read it", () => {
  assert.equal(readerAllowed("https://hub.example/settings", true), true);
  assert.equal(readerAllowed("http://127.0.0.1:8080/", true), true);
  assert.equal(readerAllowed("https://hub.example/", false), false);
  assert.equal(readerAllowed("file:///app/setup.html", true), false);
  assert.equal(readerAllowed("persona-setup://app/setup.html", true), false);
  assert.equal(readerAllowed("persona-island://app/island.html", true), false);
  assert.equal(readerAllowed(undefined, true), false);
  assert.equal(readerAllowed("not a url", true), false);
});

test("lines are kept in order, the full file moved aside, and all of it read back", async () => {
  const files = memoryFiles();
  let now = T0;
  const record = new ShellDiagnostics(files, () => now, 200);
  for (let i = 0; i < 6; i++) {
    now += 1000;
    await record.note("window", { event: "unresponsive", i });
  }
  assert.ok(files.data.has(PREVIOUS), "the first file was moved aside");
  assert.ok((files.data.get(CURRENT) ?? "").length <= 200);
  const lines = await record.read();
  const order = lines.map((l) => (JSON.parse(l) as { i: number }).i);
  assert.deepEqual(order, [...order].sort((a, b) => a - b), "oldest first");
  assert.equal(order[order.length - 1], 5);
});

test("clearing deletes everything kept, and reading nothing is empty", async () => {
  const files = memoryFiles();
  const record = new ShellDiagnostics(files, () => T0);
  await record.note("shell", { event: "recording" });
  await record.clear();
  assert.equal(files.data.size, 0);
  assert.deepEqual(await record.read(), []);
});

test("oversized line on empty CURRENT writes without ENOENT rename, and rotation measures UTF-8 bytes", async () => {
  const data = new Map<string, string>();
  let renames = 0;
  const strictFiles: DiagnosticsFiles = {
    async append(name, text) { data.set(name, (data.get(name) ?? "") + text); },
    async size(name) { return Buffer.byteLength(data.get(name) ?? "", "utf8"); },
    async read(name) {
      const v = data.get(name);
      if (v === undefined) throw Object.assign(new Error("ENOENT"), { code: "ENOENT" });
      return v;
    },
    async rename(from, to) {
      renames += 1;
      if (!data.has(from)) throw Object.assign(new Error("ENOENT"), { code: "ENOENT" });
      data.set(to, data.get(from)!);
      data.delete(from);
    },
    async removeAll() { data.clear(); },
  };

  // Single line larger than maxBytes when CURRENT does not exist yet must not fail rename(ENOENT) and drop the line.
  const tiny = new ShellDiagnostics(strictFiles, () => T0, 20);
  await tiny.note("shell", { event: "recording" });
  assert.equal(renames, 0, "empty CURRENT must not be renamed");
  assert.equal((await tiny.read()).length, 1, "oversized first line must still be appended");

  // Multi-byte UTF-8 line whose UTF-16 length fits in maxBytes but whose UTF-8 byte length exceeds maxBytes must rotate.
  data.clear();
  const firstLine = line(T0, "shell", { event: "recording" }) + "\n";
  const multiByte = line(T0 + 1000, "shell", { note: "中".repeat(15) }) + "\n";
  const firstBytes = Buffer.byteLength(firstLine, "utf8");
  const maxBytes = firstBytes + multiByte.length + 5;
  assert.ok(firstBytes + Buffer.byteLength(multiByte, "utf8") > maxBytes, "UTF-8 total exceeds maxBytes");
  assert.ok(firstBytes + multiByte.length <= maxBytes, "UTF-16 length alone fits in maxBytes");

  let now = T0;
  const utf8Record = new ShellDiagnostics(strictFiles, () => now, maxBytes);
  await utf8Record.note("shell", { event: "recording" });
  now = T0 + 1000;
  await utf8Record.note("shell", { note: "中".repeat(15) });
  assert.ok(data.has(PREVIOUS), "rotation must trigger on UTF-8 byte length");
  assert.equal(data.get(PREVIOUS), firstLine);
  assert.equal(data.get(CURRENT), multiByte);
});

test("clear() and read() serialize against concurrent note() calls", async () => {
  const data = new Map<string, string>();
  let releaseRemove!: () => void;
  let removeStarted!: () => void;
  const removeInFlight = new Promise<void>((resolve) => { removeStarted = resolve; });
  let releaseReadPrev!: () => void;
  let readPrevStarted!: () => void;
  const readPrevInFlight = new Promise<void>((resolve) => { readPrevStarted = resolve; });
  let appendDuringRemove = false;
  let removing = false;
  let gateRemove = false;
  let gateReadPrev = false;

  const files: DiagnosticsFiles = {
    async append(name, text) {
      if (removing) appendDuringRemove = true;
      data.set(name, (data.get(name) ?? "") + text);
    },
    async size(name) { return Buffer.byteLength(data.get(name) ?? "", "utf8"); },
    async read(name) {
      if (gateReadPrev && name === PREVIOUS) {
        gateReadPrev = false;
        readPrevStarted();
        await new Promise<void>((resolve) => { releaseReadPrev = resolve; });
      }
      const v = data.get(name);
      if (v === undefined) throw new Error("missing");
      return v;
    },
    async rename(from, to) {
      data.set(to, data.get(from) ?? "");
      data.delete(from);
    },
    async removeAll() {
      if (gateRemove) {
        gateRemove = false;
        removing = true;
        removeStarted();
        await new Promise<void>((resolve) => { releaseRemove = resolve; });
        removing = false;
      }
      data.clear();
    },
  };

  const record = new ShellDiagnostics(files, () => T0, 120);
  await record.note("shell", { event: "before" });
  gateRemove = true;
  const clearing = record.clear();
  await removeInFlight;

  // A note() arriving while removeAll() is in flight must wait for removeAll() to finish rather than racing with it.
  const trailingNote = record.note("window", { event: "after" });
  for (let i = 0; i < 5; i++) await Promise.resolve();
  assert.equal(appendDuringRemove, false, "note() must not append while removeAll() is still running");
  releaseRemove();
  await Promise.all([clearing, trailingNote]);
  const lines = await record.read();
  assert.equal(lines.length, 1, "note() queued after clear() must survive rather than being wiped by in-flight removeAll()");
  assert.ok(lines[0] !== undefined);
  assert.equal((JSON.parse(lines[0]) as { event: string }).event, "after");

  // A rotating note() arriving while read() is mid-flight between PREVIOUS and CURRENT must wait so read() is not torn.
  gateReadPrev = true;
  const reading = record.read();
  await readPrevInFlight;
  const rotating = record.note("window", { event: "rotates-current" });
  for (let i = 0; i < 5; i++) await Promise.resolve();
  releaseReadPrev();
  const [snapshot] = await Promise.all([reading, rotating]);
  assert.deepEqual(
    snapshot.map((l) => (JSON.parse(l) as { event: string }).event),
    ["after"],
    "read() must observe a consistent snapshot without a concurrent rotation hiding CURRENT",
  );
});

interface ElectronHarness {
  userData: string;
  crashDumps: string;
  windows: EventEmitter[];
  app: EventEmitter & {
    getPath(name: string): string;
    getVersion(): string;
    getAppMetrics(): unknown[];
    whenReady(): Promise<void>;
  };
  powerMonitor: EventEmitter & { isOnBatteryPower(): boolean };
  crashStarts: number;
  invoke(channel: string, ...args: unknown[]): Promise<unknown>;
  invokeRaw(channel: string, event: unknown, ...args: unknown[]): Promise<unknown>;
  resolveReady(): void;
}

const ELECTRON_STUB_KEY = "__personaDevDiagElectronStub";
let stubSeq = 0;

async function installWithStubElectron(t: test.TestContext, opts: { preEnable?: boolean } = {}): Promise<ElectronHarness> {
  const root = await mkdtemp(join(tmpdir(), "persona-dev-diag-"));
  const userData = join(root, "user-data");
  const crashDumps = join(root, "crash-dumps");
  await mkdir(userData, { recursive: true });
  await mkdir(crashDumps, { recursive: true });
  if (opts.preEnable) {
    await mkdir(join(userData, "dev-diagnostics"), { recursive: true });
    await writeFile(join(userData, "dev-diagnostics", "on"), new Date(T0).toISOString(), "utf8");
  }

  let resolveReady!: () => void;
  const readyPromise = new Promise<void>((resolve) => { resolveReady = resolve; });
  const windows: EventEmitter[] = [new EventEmitter()];
  const handlers = new Map<string, (event: unknown, ...args: unknown[]) => unknown>();
  const appEmitter = new EventEmitter();
  const app = Object.assign(appEmitter, {
    getPath: (name: string) => (name === "crashDumps" ? crashDumps : userData),
    getVersion: () => "1.0.0-test",
    getAppMetrics: () => [],
    whenReady: () => readyPromise,
  });
  const powerMonitor = Object.assign(new EventEmitter(), { isOnBatteryPower: () => false });
  const harness: ElectronHarness = {
    userData,
    crashDumps,
    windows,
    app,
    powerMonitor,
    crashStarts: 0,
    resolveReady,
    async invoke(channel, ...args) {
      const fn = handlers.get(channel);
      assert.ok(fn, `handler registered for ${channel}`);
      const mainFrame = { url: "https://hub.example/settings" };
      return fn({ senderFrame: mainFrame, sender: { mainFrame } }, ...args);
    },
    async invokeRaw(channel, event, ...args) {
      const fn = handlers.get(channel);
      assert.ok(fn, `handler registered for ${channel}`);
      return fn(event, ...args);
    },
  };

  const electronStub = {
    app,
    BrowserWindow: { getAllWindows: () => windows },
    crashReporter: { start: () => { harness.crashStarts += 1; } },
    ipcMain: { handle: (channel: string, fn: (event: unknown, ...args: unknown[]) => unknown) => { handlers.set(channel, fn); } },
    powerMonitor,
  };
  (globalThis as Record<string, unknown>)[ELECTRON_STUB_KEY] = electronStub;

  const caseId = ++stubSeq;
  const virtualUrl = `virtual:electron-dev-diag-stub?case=${caseId}`;
  const hooks = registerHooks({
    resolve(specifier, context, nextResolve) {
      if (specifier === "electron") return { url: virtualUrl, shortCircuit: true };
      return nextResolve(specifier, context);
    },
    load(url, context, nextLoad) {
      if (url === virtualUrl) {
        return {
          format: "module",
          shortCircuit: true,
          source: `const s = globalThis[${JSON.stringify(ELECTRON_STUB_KEY)}];
export const app = s.app;
export const BaseWindow = s.BrowserWindow;
export const webContents = { getAllWebContents: () => [] };
export const crashReporter = s.crashReporter;
export const ipcMain = s.ipcMain;
export const powerMonitor = s.powerMonitor;`,
        };
      }
      return nextLoad(url, context);
    },
  });

  t.after(async () => {
    await harness.invoke("desktop:dev-diagnostics-set", false).catch(() => {});
    hooks.deregister();
    delete (globalThis as Record<string, unknown>)[ELECTRON_STUB_KEY];
    await rm(root, { recursive: true, force: true });
  });

  const mod = await import(`../src/dev-diagnostics.js?case=${caseId}`);
  (mod.installDevDiagnostics as () => void)();
  return harness;
}

test("dev diagnostics removes BrowserWindow listeners on stop, never writes while off, and avoids duplicate listeners across toggles", async (t) => {
  const h = await installWithStubElectron(t);
  const win1 = h.windows[0];
  assert.ok(win1);

  // Turn ON and verify window event is recorded.
  await h.invoke("desktop:dev-diagnostics-set", true);
  win1.emit("unresponsive");
  const onRead = await h.invoke("desktop:dev-diagnostics-read") as { lines: string[] };
  assert.equal(onRead.lines.filter((l) => (JSON.parse(l) as { kind: string }).kind === "window").length, 1);

  // Turn OFF: window listeners must be removed and later window events must not recreate dev-diagnostics on disk.
  await h.invoke("desktop:dev-diagnostics-set", false);
  assert.equal(win1.listenerCount("unresponsive"), 0, "stop() must remove unresponsive listener");
  assert.equal(win1.listenerCount("responsive"), 0, "stop() must remove responsive listener");

  win1.emit("unresponsive");
  win1.emit("responsive");
  const offRead = await h.invoke("desktop:dev-diagnostics-read") as { lines: string[] };
  assert.deepEqual(offRead.lines, [], "window events while OFF must not write diagnostics");
  await assert.rejects(access(join(h.userData, "dev-diagnostics")), "dev-diagnostics directory must stay deleted while OFF");

  // Toggle ON again: must attach only one listener per event (no duplicates across toggles).
  await h.invoke("desktop:dev-diagnostics-set", true);
  win1.emit("unresponsive");
  const secondOn = await h.invoke("desktop:dev-diagnostics-read") as { lines: string[] };
  assert.equal(secondOn.lines.filter((l) => (JSON.parse(l) as { kind: string }).kind === "window").length, 1);

  // A window created while ON and then closed must detach its listeners.
  const win2 = new EventEmitter();
  h.windows.push(win2);
  h.app.emit("browser-window-created", {}, win2);
  assert.equal(win2.listenerCount("unresponsive"), 1);
  win2.emit("closed");
  assert.equal(win2.listenerCount("unresponsive"), 0, "closed window must detach unresponsive listener");
  assert.equal(win2.listenerCount("responsive"), 0, "closed window must detach responsive listener");
});

test("dev diagnostics cancels pending startup auto-start on disable and serializes overlapping toggles", async (t) => {
  const h = await installWithStubElectron(t, { preEnable: true });
  const win = h.windows[0];
  assert.ok(win);

  // User turns diagnostics OFF before app.whenReady() resolves: auto-start must not re-enable it.
  await h.invoke("desktop:dev-diagnostics-set", false);
  h.resolveReady();
  for (let i = 0; i < 10; i++) await Promise.resolve();
  assert.equal(h.crashStarts, 0, "startup auto-start must not run after explicit disable");
  assert.equal(win.listenerCount("unresponsive"), 0, "startup auto-start must not attach listeners after disable");
  assert.deepEqual((await h.invoke("desktop:dev-diagnostics-read") as { lines: string[] }).lines, []);

  // Overlapping set(true) followed immediately by set(false) must end cleanly OFF with no residual files or listeners.
  await Promise.all([
    h.invoke("desktop:dev-diagnostics-set", true),
    h.invoke("desktop:dev-diagnostics-set", false),
  ]);
  assert.equal(win.listenerCount("unresponsive"), 0, "overlapping true then false must end with listeners removed");
  assert.deepEqual((await h.invoke("desktop:dev-diagnostics-read") as { lines: string[] }).lines, []);
  await assert.rejects(access(join(h.userData, "dev-diagnostics")), "overlapping true then false must leave dev-diagnostics deleted");
});


test("diagnostics observes view responsiveness without browser-window-created", async (t) => {
  const h = await installWithStubElectron(t);
  await h.invoke("desktop:dev-diagnostics-set", true);
  const contents = new EventEmitter();
  h.app.emit("web-contents-created", {}, contents);
  assert.equal(contents.listenerCount("unresponsive"), 1);
  contents.emit("unresponsive");
  contents.emit("responsive");
  const read = await h.invoke("desktop:dev-diagnostics-read") as { lines: string[] };
  const windows = read.lines.map(line => JSON.parse(line) as { kind: string; event: string }).filter(line => line.kind === "window");
  assert.deepEqual(windows.map(line => line.event), ["unresponsive", "responsive"]);
  contents.emit("destroyed");
  assert.equal(contents.listenerCount("unresponsive"), 0);
  await h.invoke("desktop:dev-diagnostics-set", false);
  assert.equal(h.app.listenerCount("web-contents-created"), 0);
});

test("dev diagnostics preserves ON_FILE across reloads for crash dump counting and returns 0 crashDumps when off", async (t) => {
  const h = await installWithStubElectron(t);
  const now = Date.now();
  const olderDumpAt = now - 120_000;
  const enabledAt = now - 60_000;
  const crashAt = now - 30_000;
  const afterReenableAt = now + 10_000;

  const olderDump = join(h.crashDumps, "older.dmp");
  const crashDump = join(h.crashDumps, "crash.dmp");
  await writeFile(olderDump, "old", "utf8");
  await utimes(olderDump, new Date(olderDumpAt), new Date(olderDumpAt));
  await writeFile(crashDump, "crash", "utf8");
  await utimes(crashDump, new Date(crashAt), new Date(crashAt));

  // While diagnostics are OFF, read must report 0 crash dumps rather than counting historical .dmp files.
  const initialOff = await h.invoke("desktop:dev-diagnostics-read") as { lines: string[]; crashDumps: number };
  assert.equal(initialOff.crashDumps, 0, "crashDumps must be 0 when diagnostics have not been enabled");

  // Simulate an app relaunch or page reload after a crash: ON_FILE already exists from before the crash,
  // and startDevMode() calls setDevDiagnostics(true) again when the page loads.
  await mkdir(join(h.userData, "dev-diagnostics"), { recursive: true });
  await writeFile(join(h.userData, "dev-diagnostics", "on"), new Date(enabledAt).toISOString(), "utf8");
  await h.invoke("desktop:dev-diagnostics-set", true);

  const afterReload = await h.invoke("desktop:dev-diagnostics-read") as { lines: string[]; crashDumps: number };
  assert.equal(afterReload.crashDumps, 1, "re-enabling while already on must preserve ON_FILE so crash dumps from before reload remain counted");

  // Turning diagnostics OFF clears ON_FILE, and reading while OFF must return 0 crash dumps.
  await h.invoke("desktop:dev-diagnostics-set", false);
  const afterOff = await h.invoke("desktop:dev-diagnostics-read") as { lines: string[]; crashDumps: number };
  assert.equal(afterOff.crashDumps, 0, "crashDumps must be 0 after diagnostics are turned off");

  // Re-enabling after turning OFF starts a fresh window that excludes prior crash dumps and counts new ones.
  await h.invoke("desktop:dev-diagnostics-set", true);
  const freshOn = await h.invoke("desktop:dev-diagnostics-read") as { lines: string[]; crashDumps: number };
  assert.equal(freshOn.crashDumps, 0, "freshly enabling after turning off must not count dumps from before the new window");

  const newDump = join(h.crashDumps, "after-reenable.dmp");
  await writeFile(newDump, "new", "utf8");
  await utimes(newDump, new Date(afterReenableAt), new Date(afterReenableAt));
  const withNewDump = await h.invoke("desktop:dev-diagnostics-read") as { lines: string[]; crashDumps: number };
  assert.equal(withNewDump.crashDumps, 1, "dumps written after the new start time must be counted");
});

test("dev diagnostics rejects destroyed senders and detached frames without throwing", async (t) => {
  const h = await installWithStubElectron(t);
  await h.invoke("desktop:dev-diagnostics-set", true);

  const destroyedFrame = { url: "https://hub.example/settings", detached: false };
  const destroyedEvent = {
    senderFrame: destroyedFrame,
    sender: {
      isDestroyed: () => true,
      get mainFrame() { throw new TypeError("Object has been destroyed"); },
    },
  };
  assert.deepEqual(await h.invokeRaw("desktop:dev-diagnostics-set", destroyedEvent, false), { on: false });
  assert.deepEqual(await h.invokeRaw("desktop:dev-diagnostics-read", destroyedEvent), { lines: [], crashDumps: 0 });

  const detachedFrame = { url: "https://hub.example/settings", detached: true };
  const detachedEvent = {
    senderFrame: detachedFrame,
    sender: { isDestroyed: () => false, mainFrame: detachedFrame },
  };
  assert.deepEqual(await h.invokeRaw("desktop:dev-diagnostics-set", detachedEvent, false), { on: false });
  assert.deepEqual(await h.invokeRaw("desktop:dev-diagnostics-read", detachedEvent), { lines: [], crashDumps: 0 });

  // Diagnostics must still be ON after rejected IPC calls.
  const stillOn = await h.invoke("desktop:dev-diagnostics-read") as { lines: string[] };
  assert.ok(stillOn.lines.length >= 1, "rejected IPC calls must not disable active diagnostics");
});

test("dev diagnostics stop() finishes listener and disk cleanup when a tracked WebContents is already destroyed", async (t) => {
  const h = await installWithStubElectron(t);
  await h.invoke("desktop:dev-diagnostics-set", true);

  let zombieDestroyed = false;
  const zombie = Object.assign(new EventEmitter(), {
    isDestroyed: () => zombieDestroyed,
  });
  const origRemove = zombie.removeListener.bind(zombie);
  zombie.removeListener = ((event: string | symbol, listener: (...args: unknown[]) => void) => {
    if (zombieDestroyed) throw new TypeError("Object has been destroyed");
    return origRemove(event, listener);
  }) as typeof zombie.removeListener;

  const live = new EventEmitter();
  h.app.emit("web-contents-created", {}, zombie);
  h.app.emit("web-contents-created", {}, live);
  assert.equal(live.listenerCount("unresponsive"), 1);

  // Electron destroys the native WebContents before stop() runs without having cleared the map entry.
  zombieDestroyed = true;
  await h.invoke("desktop:dev-diagnostics-set", false);

  assert.equal(live.listenerCount("unresponsive"), 0, "stop() must continue detaching subsequent WebContents");
  assert.equal(h.app.listenerCount("browser-window-created"), 0, "stop() must remove app listeners");
  assert.equal(h.app.listenerCount("web-contents-created"), 0, "stop() must remove web-contents-created listener");
  assert.equal(h.powerMonitor.listenerCount("suspend"), 0, "stop() must remove powerMonitor listeners");
  await assert.rejects(access(join(h.userData, "dev-diagnostics")), "stop() must still clear diagnostics directory");

  // Re-enabling after a destroyed-window stop must attach cleanly again.
  await h.invoke("desktop:dev-diagnostics-set", true);
  assert.equal(h.app.listenerCount("web-contents-created"), 1);
  assert.equal(h.powerMonitor.listenerCount("suspend"), 1);
});
