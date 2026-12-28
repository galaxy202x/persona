import { spawnSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import assert from "node:assert/strict";
import { PassThrough, Writable } from "node:stream";
import { EventEmitter } from "node:events";
import type { ChildProcessWithoutNullStreams } from "node:child_process";
import { DesktopDictation, dictationHelperPath } from "../src/dictation.js";

class FakeChild extends EventEmitter {
  stdin = new PassThrough(); stdout = new PassThrough(); stderr = new PassThrough(); killed = false;
  signals: (NodeJS.Signals | number | undefined)[] = [];
  kill(signal?: NodeJS.Signals | number) { this.killed = true; this.signals.push(signal); return true; }
  emitEvent(event: object) { this.stdout.write(JSON.stringify(event) + "\n"); }
}
test("helper events, exclusivity, stop and cleanup", () => {
  const child = new FakeChild(), events: object[] = [];
  const controller = new DesktopDictation(e => events.push(e), "helper", () => child as unknown as ChildProcessWithoutNullStreams, () => true);
  assert.equal(controller.start("en-US"), true);
  assert.equal(controller.start(), false);
  child.emitEvent({ type: "ready" }); child.emitEvent({ type: "level", rms: 0.4 });
  child.emitEvent({ type: "transcript", text: "hello", final: false });
  controller.stop(); assert.equal(child.stdin.read()?.toString(), "stop\n");
  child.emitEvent({ type: "done", text: "hello" });
  assert.deepEqual(events.map(e => (e as { type: string }).type), ["ready", "level", "transcript", "done"]);
  assert.equal(child.killed, true);
});
test("cancellation silences later events and unavailable helpers stay hidden", () => {
  const child = new FakeChild(), events: object[] = [];
  const controller = new DesktopDictation(e => events.push(e), "helper", () => child as unknown as ChildProcessWithoutNullStreams, () => true);
  controller.start(); controller.cancel(); child.emitEvent({ type: "done", text: "late" });
  assert.equal(child.killed, true); assert.deepEqual(events, []);
  assert.equal(new DesktopDictation(() => {}, "missing", undefined, () => false).start(), false);
});
test("packaged helpers live outside asar", () => {
  assert.equal(dictationHelperPath("/app/app.asar"), join("/app", "app.asar.unpacked", "dist", "native", "macos-dictation"));
});
test("timeout retains the latest interim text and kills the helper", async () => {
  const child = new FakeChild(), events: object[] = [];
  const controller = new DesktopDictation(e => events.push(e), "helper", () => child as unknown as ChildProcessWithoutNullStreams, () => true);
  controller.start(); child.emitEvent({ type: "transcript", text: "unfinished", final: false }); controller.stop();
  await new Promise(resolve => setTimeout(resolve, 1900));
  assert.deepEqual(events.at(-1), { type: "done", text: "unfinished" }); assert.equal(child.killed, true);
});
test("helper errors are forwarded once", () => {
  const child = new FakeChild(), events: object[] = [];
  const controller = new DesktopDictation(e => events.push(e), "helper", () => child as unknown as ChildProcessWithoutNullStreams, () => true);
  controller.start(); child.emitEvent({ type: "error", code: "speech-denied" }); child.emit("exit");
  assert.deepEqual(events, [{ type: "error", code: "speech-denied" }]);
});
test("exit waits for buffered final stdout done and error lines before synthesizing done", async () => {
  const doneChild = new FakeChild(), doneEvents: object[] = [];
  const doneController = new DesktopDictation(e => doneEvents.push(e), "helper", () => doneChild as unknown as ChildProcessWithoutNullStreams, () => true);
  doneController.start();
  doneChild.emitEvent({ type: "transcript", text: "draft", final: false });
  doneChild.emit("exit", 0, null);
  doneChild.emitEvent({ type: "done", text: "final words" });
  doneChild.stdout.end();
  await new Promise(resolve => setTimeout(resolve, 20));
  assert.deepEqual(doneEvents, [
    { type: "transcript", text: "draft", final: false },
    { type: "done", text: "final words" },
  ]);

  const errChild = new FakeChild(), errEvents: object[] = [];
  const errController = new DesktopDictation(e => errEvents.push(e), "helper", () => errChild as unknown as ChildProcessWithoutNullStreams, () => true);
  errController.start();
  errChild.emit("exit", 1, null);
  errChild.emitEvent({ type: "error", code: "not-allowed" });
  errChild.stdout.end();
  await new Promise(resolve => setTimeout(resolve, 20));
  assert.deepEqual(errEvents, [{ type: "error", code: "not-allowed" }]);

  const silentChild = new FakeChild(), silentEvents: object[] = [];
  const silentController = new DesktopDictation(e => silentEvents.push(e), "helper", () => silentChild as unknown as ChildProcessWithoutNullStreams, () => true);
  silentController.start();
  silentChild.emitEvent({ type: "transcript", text: "kept", final: false });
  silentChild.emit("exit", 0, null);
  await new Promise(resolve => setTimeout(resolve, 260));
  assert.deepEqual(silentEvents, [
    { type: "transcript", text: "kept", final: false },
    { type: "done", text: "kept" },
  ]);
});
test("stop absorbs broken or destroyed child stdin without unhandled stream errors", () => {
  const brokenChild = new FakeChild(), events: object[] = [];
  brokenChild.stdin = new Writable({
    write(_chunk, _encoding, callback) {
      callback(Object.assign(new Error("write EPIPE"), { code: "EPIPE" }));
    },
  }) as unknown as PassThrough;
  const controller = new DesktopDictation(e => events.push(e), "helper", () => brokenChild as unknown as ChildProcessWithoutNullStreams, () => true);
  controller.start();
  assert.doesNotThrow(() => controller.stop());
  controller.cancel();

  const closedChild = new FakeChild();
  const second = new DesktopDictation(() => {}, "helper", () => closedChild as unknown as ChildProcessWithoutNullStreams, () => true);
  second.start();
  closedChild.stdin.destroy();
  assert.doesNotThrow(() => second.stop());
  second.cancel();
});
test("terminal events clear the active child before invoking send so restarts and throwing listeners cannot wedge dictation", () => {
  const children: FakeChild[] = [];
  let restarted = false;
  const controller = new DesktopDictation(
    event => {
      if (event.type === "done" && children.length === 1) {
        restarted = controller.start();
      }
    },
    "helper",
    () => {
      const child = new FakeChild();
      children.push(child);
      return child as unknown as ChildProcessWithoutNullStreams;
    },
    () => true,
  );
  assert.equal(controller.start(), true);
  children[0]!.emitEvent({ type: "done", text: "first" });
  assert.equal(restarted, true, "done listener must be able to synchronously restart dictation");
  assert.equal(children[0]!.killed, true);
  assert.equal(children.length, 2);
  controller.cancel();

  let failSend = true;
  const throwingChildren: FakeChild[] = [];
  const resilient = new DesktopDictation(
    () => { if (failSend) throw new Error("renderer gone"); },
    "helper",
    () => {
      const child = new FakeChild();
      throwingChildren.push(child);
      return child as unknown as ChildProcessWithoutNullStreams;
    },
    () => true,
  );
  assert.equal(resilient.start(), true);
  assert.throws(() => throwingChildren[0]!.emitEvent({ type: "error", code: "failed" }), /renderer gone/);
  assert.equal(throwingChildren[0]!.killed, true);
  failSend = false;
  assert.equal(resilient.start(), true, "a throwing terminal listener must not wedge dictation");
  resilient.cancel();
});

test("unexpected helper crash reports failed error while stop or exit 0 emits done", async () => {
  const crashChild = new FakeChild(), crashEvents: object[] = [];
  const crashController = new DesktopDictation(
    e => crashEvents.push(e),
    "helper",
    () => crashChild as unknown as ChildProcessWithoutNullStreams,
    () => true,
  );
  assert.equal(crashController.start("en-US"), true);
  crashChild.emit("exit", 1, null);
  crashChild.stdout.end();
  await new Promise(resolve => setTimeout(resolve, 20));
  assert.deepEqual(crashEvents, [{ type: "error", code: "failed" }]);

  const signalChild = new FakeChild(), signalEvents: object[] = [];
  const signalController = new DesktopDictation(
    e => signalEvents.push(e),
    "helper",
    () => signalChild as unknown as ChildProcessWithoutNullStreams,
    () => true,
  );
  assert.equal(signalController.start("en-US"), true);
  signalChild.emit("close", null, "SIGABRT");
  assert.deepEqual(signalEvents, [{ type: "error", code: "failed" }]);

  const stoppedChild = new FakeChild(), stoppedEvents: object[] = [];
  const stoppedController = new DesktopDictation(
    e => stoppedEvents.push(e),
    "helper",
    () => stoppedChild as unknown as ChildProcessWithoutNullStreams,
    () => true,
  );
  assert.equal(stoppedController.start("en-US"), true);
  stoppedChild.emitEvent({ type: "transcript", text: "spoken", final: false });
  stoppedController.stop();
  stoppedChild.emit("exit", 1, null);
  stoppedChild.stdout.end();
  await new Promise(resolve => setTimeout(resolve, 20));
  assert.deepEqual(stoppedEvents, [
    { type: "transcript", text: "spoken", final: false },
    { type: "done", text: "spoken" },
  ]);
});

test("start sanitizes --lang and normalizes helper events", () => {
  const launches: string[][] = [];
  const children: FakeChild[] = [];
  const events: object[] = [];
  const controller = new DesktopDictation(
    e => events.push(e),
    "helper",
    (_path, args) => {
      launches.push(args);
      const child = new FakeChild();
      children.push(child);
      return child as unknown as ChildProcessWithoutNullStreams;
    },
    () => true,
  );
  assert.equal(controller.start("   \t\n  "), true);
  controller.cancel();
  assert.equal(controller.start("  en-US\r\n  "), true);
  children[1]!.emitEvent({ type: "ready", extra: "ignored" });
  children[1]!.emitEvent({ type: "level", rms: 2.5, extra: 1 });
  children[1]!.emitEvent({ type: "level", rms: -0.5 });
  children[1]!.emitEvent({ type: "transcript", text: "hi", final: true, extra: true });
  children[1]!.emitEvent({ type: "done", text: "hi", extra: "drop" });
  assert.deepEqual(launches, [[], ["--lang", "en-US"]]);
  assert.deepEqual(events, [
    { type: "ready" },
    { type: "level", rms: 1 },
    { type: "level", rms: 0 },
    { type: "transcript", text: "hi", final: true },
    { type: "done", text: "hi" },
  ]);
});

test("bounded state-machine interleavings preserve single-terminal and crash-vs-stop invariants", () => {
  let seed = 0x51a7e123;
  const nextInt = (max: number): number => {
    seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
    return seed % max;
  };
  let completedSessions = 0;
  let crashTerminals = 0;
  let stopDoneTerminals = 0;
  let explicitTerminals = 0;
  let cancelledSessions = 0;

  for (let run = 0; run < 60; run++) {
    let activeChild: FakeChild | undefined;
    let modelActive = false;
    let modelStopping = false;
    let modelLatest = "";
    let sessionTerminals = 0;
    const emitted: { type: string; code?: string; text?: string }[] = [];

    const controller = new DesktopDictation(
      event => {
        emitted.push(event);
        if (event.type === "done" || event.type === "error") {
          sessionTerminals += 1;
          assert.equal(sessionTerminals, 1, `duplicate terminal event on run ${run}`);
          assert.equal(modelActive, true, `unexpected terminal event while idle on run ${run}`);
          modelActive = false;
          modelStopping = false;
        }
      },
      "helper",
      () => {
        const child = new FakeChild();
        activeChild = child;
        return child as unknown as ChildProcessWithoutNullStreams;
      },
      () => true,
    );

    for (let step = 0; step < 12; step++) {
      const op = nextInt(9);
      if (op === 0) {
        const started = controller.start(step % 2 === 0 ? "en-US" : "   ");
        assert.equal(started, !modelActive);
        if (started) {
          modelActive = true;
          modelStopping = false;
          modelLatest = "";
          sessionTerminals = 0;
        }
      } else if (op === 1 && activeChild) {
        activeChild.emitEvent({ type: "transcript", text: `w${step}`, final: false });
        if (modelActive) modelLatest = `w${step}`;
      } else if (op === 2 && activeChild) {
        activeChild.emitEvent({ type: "level", rms: (step - 5) / 2 });
      } else if (op === 3) {
        controller.stop();
        if (modelActive) modelStopping = true;
      } else if (op === 4) {
        if (modelActive) {
          cancelledSessions += 1;
          modelActive = false;
          modelStopping = false;
        }
        controller.cancel();
      } else if (op === 5 && activeChild) {
        const wasActive = modelActive;
        activeChild.emitEvent({ type: "done", text: `done-${step}` });
        if (wasActive) {
          explicitTerminals += 1;
          completedSessions += 1;
          assert.deepEqual(emitted.at(-1), { type: "done", text: `done-${step}` });
        }
      } else if (op === 6 && activeChild) {
        const wasActive = modelActive;
        activeChild.emitEvent({ type: "error", code: "audio-capture" });
        if (wasActive) {
          explicitTerminals += 1;
          completedSessions += 1;
          assert.deepEqual(emitted.at(-1), { type: "error", code: "audio-capture" });
        }
      } else if (op === 7 && activeChild) {
        const wasActive = modelActive;
        const wasStopping = modelStopping;
        const expectedText = modelLatest;
        activeChild.emit("close", 1, null);
        if (wasActive) {
          completedSessions += 1;
          if (wasStopping) {
            stopDoneTerminals += 1;
            assert.deepEqual(emitted.at(-1), { type: "done", text: expectedText });
          } else {
            crashTerminals += 1;
            assert.deepEqual(emitted.at(-1), { type: "error", code: "failed" });
          }
        }
      } else if (op === 8 && activeChild) {
        const wasActive = modelActive;
        const expectedText = modelLatest;
        activeChild.emit("close", 0, null);
        if (wasActive) {
          completedSessions += 1;
          stopDoneTerminals += 1;
          assert.deepEqual(emitted.at(-1), { type: "done", text: expectedText });
        }
      }
    }
    controller.cancel();
  }

  assert.ok(completedSessions >= 40, `expected >=40 completed sessions, got ${completedSessions}`);
  assert.ok(crashTerminals >= 5, `expected >=5 crash terminals, got ${crashTerminals}`);
  assert.ok(stopDoneTerminals >= 5, `expected >=5 stop/exit-0 terminals, got ${stopDoneTerminals}`);
  assert.ok(explicitTerminals >= 10, `expected >=10 explicit terminals, got ${explicitTerminals}`);
  assert.ok(cancelledSessions >= 5, `expected >=5 cancelled sessions, got ${cancelledSessions}`);
});

test("terminal done/error events escalate hung helpers from SIGTERM to SIGKILL and skip SIGKILL after clean exit", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const children: FakeChild[] = [];
  const events: object[] = [];
  const controller = new DesktopDictation(
    e => events.push(e),
    "helper",
    () => {
      const c = new FakeChild();
      children.push(c);
      return c as unknown as ChildProcessWithoutNullStreams;
    },
    () => true,
  );

  // 1. Helper emits "done" then hangs ignoring SIGTERM -> must escalate to SIGKILL.
  assert.equal(controller.start("en-US"), true);
  const hungDone = children[0]!;
  hungDone.emitEvent({ type: "done", text: "finished" });
  assert.deepEqual(hungDone.signals, [undefined]);
  t.mock.timers.tick(2000);
  assert.deepEqual(hungDone.signals, [undefined, "SIGKILL"]);

  // 2. Helper emits "error" and exits cleanly on SIGTERM -> must NOT send SIGKILL.
  assert.equal(controller.start("en-US"), true);
  const cleanErr = children[1]!;
  cleanErr.emitEvent({ type: "error", code: "audio-capture" });
  assert.deepEqual(cleanErr.signals, [undefined]);
  cleanErr.emit("exit", 0, "SIGTERM");
  t.mock.timers.tick(2000);
  assert.deepEqual(cleanErr.signals, [undefined]);

  // 3. Spawned child emitting "error" event must be terminated rather than orphaned.
  assert.equal(controller.start("en-US"), true);
  const errored = children[2]!;
  errored.emit("error", new Error("pipe broken"));
  assert.equal(errored.killed, true);
  assert.deepEqual(errored.signals, ["SIGKILL"]);
});

test("seeded interleavings: every retired dictation helper either exits cleanly or receives SIGKILL with no lingering listeners", (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  for (let seed = 1; seed <= 40; seed++) {
    let state = (seed * 2654435761) >>> 0;
    const rand = () => {
      state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
      return state;
    };
    const tracked: { child: FakeChild; exited: boolean }[] = [];
    const controller = new DesktopDictation(
      () => {},
      "helper",
      () => {
        const child = new FakeChild();
        tracked.push({ child, exited: false });
        return child as unknown as ChildProcessWithoutNullStreams;
      },
      () => true,
    );

    for (let step = 0; step < 10; step++) {
      const op = rand() % 7;
      const latest = tracked.at(-1);
      if (op === 0) {
        controller.start("en-US");
      } else if (op === 1 && latest) {
        latest.child.emitEvent({ type: "done", text: `d-${step}` });
      } else if (op === 2 && latest) {
        latest.child.emitEvent({ type: "error", code: "failed" });
      } else if (op === 3 && latest) {
        latest.child.emit("error", new Error("io"));
      } else if (op === 4) {
        controller.stop();
      } else if (op === 5) {
        controller.cancel();
      } else if (op === 6 && latest && !latest.exited) {
        latest.exited = true;
        latest.child.emit("exit", 0, null);
      }
      if ((rand() & 1) === 1) t.mock.timers.tick(500);
    }
    controller.cancel();
    t.mock.timers.tick(3000);

    for (const item of tracked) {
      if (!item.exited) {
        assert.equal(
          item.child.signals.includes("SIGKILL"),
          true,
          `seed=${seed}: non-exited helper must eventually receive SIGKILL, saw ${JSON.stringify(item.child.signals)}`,
        );
      }
    }
  }
});

const hasSwift = process.platform === "darwin" && spawnSync("xcrun", ["--find", "swiftc"], { stdio: "ignore" }).status === 0;

// Stands in for a Mac without a microphone: CoreAudio answers that there is no default input device.
const NO_INPUT_DEVICE = `
#include <CoreAudio/CoreAudio.h>
static OSStatus get(AudioObjectID object, const AudioObjectPropertyAddress *address, UInt32 qualifierSize,
                    const void *qualifier, UInt32 *size, void *data) {
  if (address->mSelector == kAudioHardwarePropertyDefaultInputDevice) {
    *(AudioDeviceID *)data = kAudioObjectUnknown;
    return noErr;
  }
  return AudioObjectGetPropertyData(object, address, qualifierSize, qualifier, size, data);
}
__attribute__((used, section("__DATA,__interpose"))) static const void *interpose[] = { get, AudioObjectGetPropertyData };
`;

test("the native helper reports audio-capture on a Mac without a microphone", { skip: !hasSwift }, () => {
  const dir = mkdtempSync(join(tmpdir(), "persona-dictation-helper-"));
  try {
    const helper = join(dir, "helper"), stub = join(dir, "no-input.c"), library = join(dir, "no-input.dylib");
    writeFileSync(stub, NO_INPUT_DEVICE);
    for (const args of [
      ["swiftc", "-Onone", join(import.meta.dirname, "..", "..", "native", "macos-dictation.swift"), "-o", helper],
      ["clang", "-dynamiclib", "-framework", "CoreAudio", stub, "-o", library],
    ]) {
      const build = spawnSync("xcrun", args, { encoding: "utf8" });
      assert.equal(build.status, 0, build.stderr);
    }
    const result = spawnSync(helper, [], { encoding: "utf8", timeout: 20_000, stdio: ["pipe", "pipe", "pipe"], env: { ...process.env, DYLD_INSERT_LIBRARIES: library } });
    const events = result.stdout.trim().split("\n").filter(Boolean).map(line => JSON.parse(line) as object);
    assert.deepEqual({ status: result.status, signal: result.signal, events },
      { status: 0, signal: null, events: [{ type: "error", code: "audio-capture" }] });
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
