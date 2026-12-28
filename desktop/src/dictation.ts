import { accessSync, constants } from "node:fs";
import { spawn, type ChildProcessWithoutNullStreams } from "node:child_process";
import { join } from "node:path";
import { createInterface } from "node:readline";
import type { DesktopDictationErrorCode, DesktopDictationEvent } from "../../spec/desktop-bridge.js";

const EXIT_DRAIN_MS = 200;
const KILL_ESCALATE_MS = 1500;
const VALID_ERRORS = new Set<DesktopDictationErrorCode>([
  "not-allowed",
  "speech-denied",
  "audio-capture",
  "unavailable",
  "failed",
]);

function sanitizeLang(lang?: string): string {
  return (lang ?? "").replace(/[\u0000-\u001f\u007f]+/g, " ").trim().slice(0, 80);
}

function parseEvent(raw: string): DesktopDictationEvent | null {
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return null;
  }
  if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return null;
  const e = parsed as Record<string, unknown>;
  switch (e.type) {
    case "ready":
      return { type: "ready" };
    case "level":
      if (typeof e.rms !== "number" || !Number.isFinite(e.rms)) return null;
      return { type: "level", rms: Math.max(0, Math.min(1, e.rms)) };
    case "transcript":
      if (typeof e.text !== "string" || typeof e.final !== "boolean") return null;
      return { type: "transcript", text: e.text, final: e.final };
    case "done":
      if (typeof e.text !== "string") return null;
      return { type: "done", text: e.text };
    case "error": {
      if (typeof e.code !== "string" || !VALID_ERRORS.has(e.code as DesktopDictationErrorCode)) return null;
      const message = typeof e.message === "string" && e.message.length > 0 ? e.message.slice(0, 500) : undefined;
      return message
        ? { type: "error", code: e.code as DesktopDictationErrorCode, message }
        : { type: "error", code: e.code as DesktopDictationErrorCode };
    }
    default:
      return null;
  }
}

export class DesktopDictation {
  private child: ChildProcessWithoutNullStreams | undefined;
  private timer: ReturnType<typeof setTimeout> | undefined;
  private disposeChild: (() => void) | undefined;
  private latest = "";
  private stopping = false;
  constructor(private readonly send: (event: DesktopDictationEvent) => void, private readonly helper: string,
    private readonly launch: (path: string, args: string[]) => ChildProcessWithoutNullStreams = (path, args) => spawn(path, args, { stdio: "pipe" }),
    private readonly canRun: () => boolean = () => {
      if (process.platform !== "darwin") return false;
      try { accessSync(helper, constants.X_OK); return true; } catch { return false; }
    }) {}
  supported(): boolean { return this.canRun(); }
  start(lang?: string): boolean {
    if (this.child || !this.supported()) return false;
    this.latest = "";
    this.stopping = false;
    const cleanLang = sanitizeLang(lang);
    let child: ChildProcessWithoutNullStreams;
    try { child = this.launch(this.helper, cleanLang ? ["--lang", cleanLang] : []); }
    catch { return false; }
    this.child = child;
    child.stdin.on("error", () => {});
    child.stdout.on("error", () => {});
    child.stderr.on("error", () => {});
    child.stderr.resume();
    let exited = false;
    let exitCode: number | null = null;
    let stdoutClosed = false;
    let drainTimer: ReturnType<typeof setTimeout> | undefined;
    const rl = createInterface({ input: child.stdout });
    this.disposeChild = () => {
      if (drainTimer) {
        clearTimeout(drainTimer);
        drainTimer = undefined;
      }
      rl.close();
    };
    const finishOnExit = () => {
      if (this.child !== child) return;
      const wasStopping = this.stopping;
      const text = this.latest;
      this.clear(child);
      if (wasStopping || exitCode === 0) {
        this.send({ type: "done", text });
      } else {
        this.send({ type: "error", code: "failed" });
      }
    };
    rl.on("line", line => {
      if (this.child !== child || line.length > 100_000) return;
      const event = parseEvent(line);
      if (!event) return;
      if (event.type === "transcript" || event.type === "done") this.latest = event.text;
      if (event.type === "done" || event.type === "error") {
        this.clear(child);
        this.terminateChild(child, exited);
        this.send(event);
        return;
      }
      this.send(event);
    });
    rl.on("close", () => {
      stdoutClosed = true;
      if (exited) finishOnExit();
    });
    child.on("error", () => {
      if (this.child !== child) return;
      this.clear(child);
      this.killNow(child, exited);
      this.send({ type: "error", code: "failed" });
    });
    child.on("close", code => {
      if (this.child !== child) return;
      exited = true;
      if (exitCode === null) exitCode = code;
      finishOnExit();
    });
    child.on("exit", code => {
      if (this.child !== child) return;
      exited = true;
      exitCode = code;
      if (stdoutClosed) {
        finishOnExit();
        return;
      }
      if (!drainTimer) {
        drainTimer = setTimeout(() => {
          drainTimer = undefined;
          finishOnExit();
        }, EXIT_DRAIN_MS);
        drainTimer.unref?.();
      }
    });
    return true;
  }
  stop(): void {
    const child = this.child;
    if (!child || this.timer) return;
    this.stopping = true;
    if (!child.stdin.destroyed && !child.stdin.writableEnded) {
      try { child.stdin.write("stop\n", () => {}); } catch {}
    }
    this.timer = setTimeout(() => {
      if (this.child !== child) return;
      const text = this.latest;
      this.clear(child);
      this.killNow(child, false);
      this.send({ type: "done", text });
    }, 1800);
    this.timer.unref?.();
  }
  cancel(): void {
    const child = this.child;
    if (!child) return;
    this.clear(child);
    this.killNow(child, false);
  }
  private killNow(child: ChildProcessWithoutNullStreams, alreadyExited: boolean): void {
    if (alreadyExited || child.exitCode != null || child.signalCode != null) return;
    try { child.kill("SIGKILL"); } catch {}
  }
  private terminateChild(child: ChildProcessWithoutNullStreams, alreadyExited: boolean): void {
    if (alreadyExited || child.exitCode != null || child.signalCode != null) return;
    let settled = false;
    let escalateTimer: ReturnType<typeof setTimeout> | undefined;
    const onDone = () => {
      if (settled) return;
      settled = true;
      if (escalateTimer) {
        clearTimeout(escalateTimer);
        escalateTimer = undefined;
      }
      child.off("exit", onDone);
      child.off("close", onDone);
    };
    child.once("exit", onDone);
    child.once("close", onDone);
    try {
      child.kill();
    } catch {
      onDone();
      return;
    }
    if (settled || child.exitCode != null || child.signalCode != null) {
      onDone();
      return;
    }
    escalateTimer = setTimeout(() => {
      onDone();
      this.killNow(child, false);
    }, KILL_ESCALATE_MS);
    escalateTimer.unref?.();
  }
  private clear(child: ChildProcessWithoutNullStreams): void {
    if (this.child !== child) return;
    this.child = undefined;
    this.stopping = false;
    if (this.timer) clearTimeout(this.timer);
    this.timer = undefined;
    const dispose = this.disposeChild;
    this.disposeChild = undefined;
    dispose?.();
  }
}
export function dictationHelperPath(appPath: string): string {
  return join(appPath.replace(/app\.asar$/, "app.asar.unpacked"), "dist", "native", "macos-dictation");
}
