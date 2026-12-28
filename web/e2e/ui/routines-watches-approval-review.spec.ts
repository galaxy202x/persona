import { createHash } from "node:crypto";
import { readFile, stat } from "node:fs/promises";
import { createServer, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import type { AddressInfo, Socket } from "node:net";
import { dirname, extname, normalize, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { test as base, expect, type BrowserContext, type Locator, type Page, type Worker } from "@playwright/test";
import { expectInsideViewport, expectNoHorizontalOverflow } from "./fixtures/assertions";

const DIST_DIR = resolve(dirname(fileURLToPath(import.meta.url)), "../../dist");
const WS_GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11";
const WAIT_TIMEOUT_MS = 10_000;

const AT = "2026-11-28T08:00:00Z";
const AT_SECOND = "2026-11-28T08:01:00Z";
const AT_REUSED_V1 = "2026-11-28T08:02:00Z";
const AT_REUSED_V2 = "2026-11-28T08:07:00Z";
const AT_DENY = "2026-11-28T08:08:00Z";

const MACHINE = { id: "demo", name: "Demo Mac", online: true, os: "darwin", host: "herdr" } as const;
const MAIN_ID = "main-chat";
const AGENT_ID = "agent-review";
const PLAIN_AGENT_ID = "agent-ordinary";
const REUSED_AGENT_ID = "agent-reused";
const DENY_AGENT_ID = "agent-deny";

const MIME_TYPES: Readonly<Record<string, string>> = {
  ".css": "text/css; charset=utf-8",
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".json": "application/json; charset=utf-8",
  ".mjs": "text/javascript; charset=utf-8",
  ".png": "image/png",
  ".svg": "image/svg+xml",
  ".txt": "text/plain; charset=utf-8",
  ".wasm": "application/wasm",
  ".webmanifest": "application/manifest+json; charset=utf-8",
  ".webp": "image/webp",
  ".woff2": "font/woff2",
  ".zip": "application/zip",
};

const VARIANTS = [
  { label: "1440x900 light", theme: "light", viewport: { width: 1440, height: 900 } },
  { label: "1440x900 dark", theme: "dark", viewport: { width: 1440, height: 900 } },
  { label: "390x844 light", theme: "light", viewport: { width: 390, height: 844 } },
  { label: "390x844 dark", theme: "dark", viewport: { width: 390, height: 844 } },
] as const;

type Variant = (typeof VARIANTS)[number];

interface ManagedGate {
  readonly label: string;
  readonly promise: Promise<void>;
  resolve: () => void;
  wait: (timeoutMs?: number) => Promise<void>;
}

function waitWithTimeout<T>(promise: Promise<T>, label: string, timeoutMs = WAIT_TIMEOUT_MS): Promise<T> {
  return new Promise<T>((resolveWait, rejectWait) => {
    let settled = false;
    const timer = setTimeout(() => {
      if (settled) return;
      settled = true;
      rejectWait(new Error(`Timed out after ${timeoutMs}ms waiting for ${label}`));
    }, timeoutMs);
    timer.unref?.();
    promise.then(
      (value) => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        resolveWait(value);
      },
      (err) => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        rejectWait(err);
      },
    );
  });
}

interface ApiRequestContext {
  req: IncomingMessage;
  res: ServerResponse;
  method: string;
  apiPath: string;
  search: string;
  body: unknown;
}

type ApiHandler = (ctx: ApiRequestContext) => Promise<boolean> | boolean;

interface LocalHubOptions {
  sessions?: Record<string, unknown>[];
  interactions?: Record<string, unknown>[];
  handleApi?: ApiHandler;
}

interface LocalHub {
  baseURL: string;
  setSessions: (sessions: Record<string, unknown>[]) => void;
  setInteractions: (interactions: Record<string, unknown>[]) => void;
  broadcast: (message: Record<string, unknown>) => void;
  onlineEpoch: () => number;
  waitForOnline: (afterEpoch?: number, timeoutMs?: number) => Promise<number>;
  assertHealthy: () => void;
  close: () => Promise<void>;
}

interface HubRig {
  startHub: (options?: LocalHubOptions) => Promise<LocalHub>;
  createGate: (label: string) => ManagedGate;
  releaseAllGates: () => void;
  assertAllHealthy: () => void;
}

const test = base.extend<{ hubRig: HubRig }>({
  hubRig: async ({}, use, testInfo) => {
    const hubs: LocalHub[] = [];
    const gateReleases: Array<() => void> = [];

    const rig: HubRig = {
      async startHub(options = {}) {
        const hub = await startLocalHub(options);
        hubs.push(hub);
        return hub;
      },
      createGate(label: string) {
        let resolved = false;
        let resolvePromise!: () => void;
        const promise = new Promise<void>((res) => {
          resolvePromise = res;
        });
        const resolveGate = () => {
          if (resolved) return;
          resolved = true;
          resolvePromise();
        };
        gateReleases.push(resolveGate);
        return {
          label,
          promise,
          resolve: resolveGate,
          wait: (timeoutMs = WAIT_TIMEOUT_MS) => waitWithTimeout(promise, label, timeoutMs),
        };
      },
      releaseAllGates() {
        for (const release of gateReleases) release();
      },
      assertAllHealthy() {
        for (const hub of hubs) hub.assertHealthy();
      },
    };

    try {
      await use(rig);
    } finally {
      rig.releaseAllGates();
      await Promise.allSettled(hubs.map((hub) => hub.close()));
      if (testInfo.status === testInfo.expectedStatus) {
        rig.assertAllHealthy();
      }
    }
  },
});

function makeMainSession(): Record<string, unknown> {
  return {
    machine_id: MACHINE.id,
    session_id: MAIN_ID,
    title: "Persona",
    state: "idle",
    status: "idle",
    cwd: "/demo",
    updated_at: AT,
    started_by_persona: true,
    assistant: true,
    capabilities: { send: true, interrupt: true, approve: true },
  };
}

function makeAgentSession(
  id: string,
  title: string,
  state: "working" | "needs_you" | "idle" = "working",
  pendingInteractions = state === "needs_you" ? 1 : 0,
): Record<string, unknown> {
  return {
    machine_id: MACHINE.id,
    session_id: id,
    title,
    name: title,
    state,
    status: state,
    agent: "claude",
    online: true,
    cwd: "/demo/project",
    updated_at: AT,
    state_since: AT,
    pending_interactions: pendingInteractions,
    capabilities: { send: true, interrupt: true, approve: true },
  };
}

function encodeWsFrame(opcode: number, payload: Buffer): Buffer {
  const len = payload.length;
  let header: Buffer;
  if (len < 126) {
    header = Buffer.from([0x80 | opcode, len]);
  } else if (len < 65536) {
    header = Buffer.alloc(4);
    header[0] = 0x80 | opcode;
    header[1] = 126;
    header.writeUInt16BE(len, 2);
  } else {
    header = Buffer.alloc(10);
    header[0] = 0x80 | opcode;
    header[1] = 127;
    header.writeBigUInt64BE(BigInt(len), 2);
  }
  return Buffer.concat([header, payload]);
}

function sendWsJson(socket: Socket, payload: Record<string, unknown>): void {
  if (socket.destroyed || !socket.writable) return;
  socket.write(encodeWsFrame(0x1, Buffer.from(JSON.stringify(payload), "utf8")));
}

function sendJson(
  res: ServerResponse,
  status: number,
  body: unknown,
  extraHeaders: Record<string, string> = {},
): void {
  if (res.writableEnded || res.destroyed) return;
  const payload = Buffer.from(JSON.stringify(body), "utf8");
  res.writeHead(status, {
    "Content-Type": "application/json; charset=utf-8",
    "Content-Length": String(payload.length),
    "Cache-Control": "no-store",
    Connection: "close",
    ...extraHeaders,
  });
  res.end(payload);
}

function sendPlainText(
  res: ServerResponse,
  status: number,
  body: string,
  extraHeaders: Record<string, string> = {},
): void {
  if (res.writableEnded || res.destroyed) return;
  const payload = Buffer.from(body, "utf8");
  res.writeHead(status, {
    "Content-Type": "text/plain; charset=utf-8",
    "Content-Length": String(payload.length),
    "Cache-Control": "no-store",
    Connection: "close",
    ...extraHeaders,
  });
  res.end(payload);
}

async function readJsonBody(req: IncomingMessage): Promise<unknown> {
  const chunks: Buffer[] = [];
  for await (const chunk of req) {
    chunks.push(typeof chunk === "string" ? Buffer.from(chunk) : chunk);
  }
  if (chunks.length === 0) return undefined;
  const text = Buffer.concat(chunks).toString("utf8").trim();
  if (!text) return undefined;
  try {
    return JSON.parse(text);
  } catch {
    return text;
  }
}

async function serveDistAsset(pathname: string, res: ServerResponse): Promise<void> {
  const safeRelative = normalize(decodeURIComponent(pathname)).replace(/^(\.\.(\/|\\|$))+/, "").replace(/^\/+/, "");
  const candidate = resolve(DIST_DIR, safeRelative || "index.html");
  const insideDist = candidate === DIST_DIR || candidate.startsWith(`${DIST_DIR}/`);
  let filePath = insideDist ? candidate : resolve(DIST_DIR, "index.html");
  try {
    const info = await stat(filePath);
    if (!info.isFile()) filePath = resolve(DIST_DIR, "index.html");
  } catch {
    filePath = resolve(DIST_DIR, "index.html");
  }
  const content = await readFile(filePath);
  const contentType = MIME_TYPES[extname(filePath).toLowerCase()] ?? "application/octet-stream";
  if (res.writableEnded || res.destroyed) return;
  res.writeHead(200, {
    "Content-Type": contentType,
    "Content-Length": String(content.length),
    "Cache-Control": "no-store",
  });
  res.end(content);
}

const DISCONNECT_ERROR_CODES = new Set([
  "ECONNRESET",
  "EPIPE",
  "ERR_STREAM_PREMATURE_CLOSE",
  "ERR_HTTP_REQUEST_TIMEOUT",
  "ABORT_ERR",
]);

function isSocketDisconnectError(err: unknown, socket: Socket, closing: boolean): boolean {
  if (closing || socket.destroyed) return true;
  if (err && typeof err === "object" && "code" in err) {
    const code = String((err as NodeJS.ErrnoException).code ?? "");
    if (DISCONNECT_ERROR_CODES.has(code)) return true;
  }
  return err instanceof Error && /aborted|premature close/i.test(err.message);
}

function isConnectionAbortError(err: unknown, req: IncomingMessage, res: ServerResponse, closing: boolean): boolean {
  if (closing || req.destroyed || res.destroyed) return true;
  if (err && typeof err === "object" && "code" in err) {
    const code = String((err as NodeJS.ErrnoException).code ?? "");
    if (DISCONNECT_ERROR_CODES.has(code)) return true;
  }
  return err instanceof Error && /aborted|premature close/i.test(err.message);
}

async function startLocalHub(options: LocalHubOptions = {}): Promise<LocalHub> {
  let sessions = options.sessions ? [...options.sessions] : [makeMainSession()];
  let interactions = options.interactions ? [...options.interactions] : [];
  const sockets = new Set<Socket>();
  const wsClients = new Set<Socket>();
  const onlineWaiters: Array<{ targetEpoch: number; resolve: (epoch: number) => void }> = [];
  const hubErrors: string[] = [];
  let closing = false;
  let wsUpgradedCount = 0;
  let onlineEpoch = 0;

  const advanceOnlineEpoch = () => {
    if (wsUpgradedCount <= 0) return;
    onlineEpoch += 1;
    for (let i = onlineWaiters.length - 1; i >= 0; i--) {
      const waiter = onlineWaiters[i];
      if (onlineEpoch > waiter.targetEpoch) {
        onlineWaiters.splice(i, 1);
        waiter.resolve(onlineEpoch);
      }
    }
  };

  const handleHttpRequest = async (req: IncomingMessage, res: ServerResponse): Promise<void> => {
    const reqUrl = new URL(req.url ?? "/", "http://127.0.0.1");
    if (!reqUrl.pathname.startsWith("/api/v1/")) {
      await serveDistAsset(reqUrl.pathname, res);
      return;
    }

    const method = req.method ?? "GET";
    const apiPath = reqUrl.pathname.slice("/api/v1".length);
    const body = method === "GET" || method === "HEAD" ? undefined : await readJsonBody(req);
    if (options.handleApi) {
      const handled = await options.handleApi({ req, res, method, apiPath, search: reqUrl.search, body });
      if (handled) return;
    }

    if (method !== "GET") {
      sendJson(res, 200, { ok: true });
      return;
    }

    if (apiPath === "/machines") {
      sendJson(res, 200, { machines: [MACHINE] });
    } else if (apiPath === "/sessions") {
      sendJson(res, 200, { sessions });
    } else if (apiPath === "/interactions") {
      sendJson(res, 200, { interactions });
      advanceOnlineEpoch();
    } else if (apiPath === "/mutes") {
      sendJson(res, 200, { spaces: [], sessions: [], allowed: [] });
    } else if (apiPath === "/pins") {
      sendJson(res, 200, {});
    } else if (apiPath === "/assistant") {
      sendJson(res, 200, {
        machine_id: MACHINE.id,
        main: MAIN_ID,
        manager: "assistant",
        conversations: [makeMainSession()],
        tasks: [],
        memory: [],
      });
    } else if (apiPath === "/managers") {
      sendJson(res, 200, {
        default: "assistant",
        managers: [{ id: "assistant", name: "Persona", online: true, default: true, builtin: true }],
      });
    } else if (apiPath === "/todos") {
      sendJson(res, 200, { todos: [] });
    } else if (apiPath === "/extensions") {
      sendJson(res, 200, { extensions: [] });
    } else if (apiPath === "/extensions/ui") {
      sendJson(res, 200, { slots: [] });
    } else if (apiPath === "/mail/accounts") {
      sendJson(res, 200, { accounts: [{ id: "acc1", email: "me@example.com" }] });
    } else if (apiPath === "/weekly-review/settings") {
      sendJson(res, 200, {
        enabled: false,
        weekday: 5,
        time: "17:00",
        call: "ring",
        sources: { todos: true, assistant: true, conversations: true, agents: true, chats: true, knowledge: true },
      });
    } else if (apiPath.startsWith("/inbox/done/days")) {
      sendJson(res, 200, { days: [] });
    } else if (apiPath.startsWith("/inbox")) {
      sendJson(res, 200, { items: [] });
    } else if (apiPath === `/machines/${MACHINE.id}/claude-dirs`) {
      sendJson(res, 200, { dirs: [], blocked: [], home: "/demo", live: false });
    } else if (apiPath === `/machines/${MACHINE.id}/metrics`) {
      sendJson(res, 200, { metrics: { points: [] } });
    } else if (apiPath === "/metrics") {
      sendJson(res, 200, { machines: [] });
    } else if (apiPath === "/usage/days") {
      sendJson(res, 200, { usage: { days: [] } });
    } else if (apiPath === "/usage/day") {
      sendJson(res, 200, { usage: { hours: [], points: [] } });
    } else if (apiPath.startsWith("/model-config/purposes/")) {
      const id = decodeURIComponent(apiPath.slice("/model-config/purposes/".length));
      sendJson(res, 200, { purpose: { id, name: id, group: "assistant", kind: "api" }, providers: [] });
    } else if (apiPath.startsWith("/devices/") && apiPath.endsWith("/prefs")) {
      sendJson(res, 200, { input: true, done: "long" });
    } else if (apiPath === "/assistant/tasks") {
      sendJson(res, 200, { tasks: [] });
    } else if (apiPath === "/assistant/runs") {
      sendJson(res, 200, { runs: [] });
    } else if (apiPath === "/assistant/watches") {
      sendJson(res, 200, { watches: [], counts: { active: 0, paused: 0, completed: 0, total: 0 } });
    } else if (apiPath.endsWith("/feed")) {
      sendJson(res, 200, { items: [], plans: {}, task_cards: [] });
    } else if (apiPath.endsWith("/items")) {
      sendJson(res, 200, {
        items: [
          { id: "u1", seq: 1, role: "user", kind: "text", text: "Please review this update.", ts: AT },
          { id: "a1", seq: 2, role: "assistant", kind: "text", text: "Waiting for your review.", ts: AT },
        ],
        has_more: false,
      });
    } else if (apiPath.startsWith(`/sessions/${MACHINE.id}/`)) {
      const sid = decodeURIComponent(apiPath.slice(`/sessions/${MACHINE.id}/`.length));
      const matched = sessions.find((s) => s.session_id === sid) ?? makeMainSession();
      sendJson(res, 200, { session: matched });
    } else {
      sendJson(res, 200, {});
    }
  };

  const server: Server = createServer((req, res) => {
    const recordUnexpectedStreamError = (err: Error) => {
      if (isConnectionAbortError(err, req, res, closing)) return;
      hubErrors.push(`stream ${req.method ?? "GET"} ${req.url ?? "/"}: ${err.stack ?? err.message}`);
    };
    req.on("error", recordUnexpectedStreamError);
    res.on("error", recordUnexpectedStreamError);

    void handleHttpRequest(req, res).catch((err) => {
      if (isConnectionAbortError(err, req, res, closing)) return;
      const detail = err instanceof Error ? err.stack ?? err.message : String(err);
      hubErrors.push(`handler ${req.method ?? "GET"} ${req.url ?? "/"}: ${detail}`);
      if (!res.headersSent && !res.writableEnded && !res.destroyed) {
        res.writeHead(500, { "Content-Type": "text/plain; charset=utf-8", Connection: "close" });
        res.end("Local test hub error");
      } else if (!res.destroyed) {
        res.destroy();
      }
    });
  });

  const recordHubError = (contextLabel: string, err: unknown) => {
    const detail = err instanceof Error ? err.stack ?? err.message : String(err);
    hubErrors.push(`${contextLabel}: ${detail}`);
  };

  server.on("connection", (socket) => {
    sockets.add(socket);
    socket.on("close", () => sockets.delete(socket));
    socket.on("error", (err) => {
      if (isSocketDisconnectError(err, socket, closing)) return;
      recordHubError("tcp socket", err);
    });
  });

  server.on("upgrade", (req, socket: Socket) => {
    const wsPath = req.url ?? "/";
    try {
      const reqUrl = new URL(wsPath, "http://127.0.0.1");
      const wsKey = req.headers["sec-websocket-key"];
      if (!reqUrl.pathname.startsWith("/api/v1/ws") || typeof wsKey !== "string") {
        socket.write("HTTP/1.1 404 Not Found\r\nConnection: close\r\n\r\n");
        socket.destroy();
        return;
      }
      const accept = createHash("sha1").update(wsKey + WS_GUID).digest("base64");
      const rawProtocols = req.headers["sec-websocket-protocol"];
      const selectedProtocol = typeof rawProtocols === "string"
        ? rawProtocols.split(",").map((entry) => entry.trim()).find(Boolean)
        : undefined;
      socket.write(
        [
          "HTTP/1.1 101 Switching Protocols",
          "Upgrade: websocket",
          "Connection: Upgrade",
          `Sec-WebSocket-Accept: ${accept}`,
          ...(selectedProtocol ? [`Sec-WebSocket-Protocol: ${selectedProtocol}`] : []),
          "",
          "",
        ].join("\r\n"),
      );

      wsClients.add(socket);
      sockets.add(socket);
      wsUpgradedCount += 1;

      const cleanup = () => {
        wsClients.delete(socket);
        sockets.delete(socket);
      };

      let rx = Buffer.alloc(0);
      socket.on("data", (chunk) => {
        try {
          rx = Buffer.concat([rx, chunk]);
          while (rx.length >= 2) {
            const opcode = rx[0] & 0x0f;
            const masked = (rx[1] & 0x80) !== 0;
            let payloadLen = rx[1] & 0x7f;
            let offset = 2;
            if (payloadLen === 126) {
              if (rx.length < 4) return;
              payloadLen = rx.readUInt16BE(2);
              offset = 4;
            } else if (payloadLen === 127) {
              if (rx.length < 10) return;
              payloadLen = Number(rx.readBigUInt64BE(2));
              offset = 10;
            }
            const maskOffset = offset;
            if (masked) offset += 4;
            if (rx.length < offset + payloadLen) return;
            const payload = Buffer.from(rx.subarray(offset, offset + payloadLen));
            if (masked) {
              const mask = rx.subarray(maskOffset, maskOffset + 4);
              for (let i = 0; i < payload.length; i++) payload[i] ^= mask[i % 4];
            }
            rx = rx.subarray(offset + payloadLen);

            if (opcode === 0x8) {
              socket.write(encodeWsFrame(0x8, Buffer.alloc(0)));
              socket.end();
              return;
            }
            if (opcode === 0x9) {
              socket.write(encodeWsFrame(0xa, payload));
              continue;
            }
            if (opcode === 0x1) {
              let parsed: Record<string, unknown>;
              try {
                parsed = JSON.parse(payload.toString("utf8")) as Record<string, unknown>;
              } catch (parseErr) {
                recordHubError(`ws frame json parse ${wsPath}`, parseErr);
                continue;
              }
              try {
                if (parsed.type === "app_ping") sendWsJson(socket, { type: "pong" });
              } catch (handleErr) {
                if (!isSocketDisconnectError(handleErr, socket, closing)) {
                  recordHubError(`ws frame handler ${wsPath}`, handleErr);
                }
              }
            }
          }
        } catch (frameErr) {
          if (!isSocketDisconnectError(frameErr, socket, closing)) {
            recordHubError(`ws data callback ${wsPath}`, frameErr);
          }
        }
      });

      socket.on("close", cleanup);
      socket.on("error", (err) => {
        cleanup();
        if (!isSocketDisconnectError(err, socket, closing)) {
          recordHubError(`ws socket ${wsPath}`, err);
        }
      });

      sendWsJson(socket, { type: "hello", server_version: "e2e", hub_name: "Local test hub", features: [] });
    } catch (err) {
      if (!isSocketDisconnectError(err, socket, closing)) {
        recordHubError(`upgrade ${wsPath}`, err);
      }
      if (!socket.destroyed) socket.destroy();
    }
  });

  await new Promise<void>((resolveListen, rejectListen) => {
    server.once("error", rejectListen);
    server.listen(0, "127.0.0.1", () => {
      server.off("error", rejectListen);
      resolveListen();
    });
  });

  const { port } = server.address() as AddressInfo;
  const baseURL = `http://127.0.0.1:${port}`;

  return {
    baseURL,
    setSessions(next) {
      sessions = [...next];
    },
    setInteractions(next) {
      interactions = [...next];
    },
    broadcast(message) {
      for (const client of wsClients) sendWsJson(client, message);
    },
    onlineEpoch() {
      return onlineEpoch;
    },
    waitForOnline(afterEpoch = 0, timeoutMs = WAIT_TIMEOUT_MS) {
      if (onlineEpoch > afterEpoch) return Promise.resolve(onlineEpoch);
      const pending = new Promise<number>((resolveOnline) => {
        onlineWaiters.push({ targetEpoch: afterEpoch, resolve: resolveOnline });
      });
      return waitWithTimeout(pending, `WebSocket upgrade + GET /api/v1/interactions (after epoch ${afterEpoch})`, timeoutMs);
    },
    assertHealthy() {
      expect(hubErrors, "Unexpected local test hub fixture error").toEqual([]);
    },
    async close() {
      closing = true;
      for (const client of wsClients) {
        if (!client.destroyed) client.destroy();
      }
      wsClients.clear();
      for (const socket of sockets) {
        if (!socket.destroyed) socket.destroy();
      }
      sockets.clear();
      await new Promise<void>((resolveClose) => server.close(() => resolveClose()));
    },
  };
}

interface AllowedFailureSpec {
  method: string;
  path: string;
  status?: number;
  networkFailure?: boolean;
  label: string;
  maxConsoleErrors?: number;
}

interface ObservedHttpError {
  method: string;
  path: string;
  status: number;
}

interface ObservedRequestFailure {
  method: string;
  path: string;
  errorText: string;
}

interface ObservedConsoleError {
  text: string;
  url: string;
  lineNumber: number;
  columnNumber: number;
}

interface DiagnosticsGuard {
  expectFailure: (entry: AllowedFailureSpec) => void;
  observedHttpErrors: () => ObservedHttpError[];
  observedRequestFailures: () => ObservedRequestFailure[];
  assertClean: () => void;
}

function attachDiagnostics(page: Page, baseURL: string): DiagnosticsGuard {
  const origin = new URL(baseURL).origin;
  const pageErrors: string[] = [];
  const rawConsoleErrors: ObservedConsoleError[] = [];
  const unexpectedHttpErrors: ObservedHttpError[] = [];
  const unexpectedRequestFailures: ObservedRequestFailure[] = [];
  const observedHttpErrors: ObservedHttpError[] = [];
  const observedRequestFailures: ObservedRequestFailure[] = [];
  const claimedFailureUrlCounts = new Map<string, number>();

  const allowedHttp: Array<{ method: string; path: string; status: number; label: string; matched: boolean }> = [];
  const allowedNetwork: Array<{ method: string; path: string; label: string; count: number; max: number }> = [];

  const claimFailureUrl = (fullUrl: string) => {
    claimedFailureUrlCounts.set(fullUrl, (claimedFailureUrlCounts.get(fullUrl) ?? 0) + 1);
  };

  page.on("pageerror", (err) => {
    pageErrors.push(String(err));
  });

  page.on("response", (response) => {
    const status = response.status();
    if (status < 400) return;
    const url = new URL(response.url());
    if (url.origin !== origin) return;
    const entry: ObservedHttpError = {
      method: response.request().method(),
      path: url.pathname,
      status,
    };
    observedHttpErrors.push(entry);
    const rule = allowedHttp.find((item) => !item.matched && item.method === entry.method && item.path === entry.path && item.status === entry.status);
    if (rule) {
      rule.matched = true;
      claimFailureUrl(url.href);
      return;
    }
    unexpectedHttpErrors.push(entry);
  });

  page.on("requestfailed", (request) => {
    const url = new URL(request.url());
    if (url.origin !== origin) return;
    const errorText = request.failure()?.errorText ?? "unknown";
    // Navigating away from a view cancels in-flight background GETs (AbortController unmount cleanup) and lazy asset loads with net::ERR_ABORTED.
    if (errorText === "net::ERR_ABORTED" && request.method() === "GET") return;
    const entry: ObservedRequestFailure = {
      method: request.method(),
      path: url.pathname,
      errorText,
    };
    observedRequestFailures.push(entry);
    const rule = allowedNetwork.find((item) => item.method === entry.method && item.path === entry.path && item.count < item.max);
    if (rule) {
      rule.count += 1;
      claimFailureUrl(url.href);
      return;
    }
    unexpectedRequestFailures.push(entry);
  });

  page.on("console", (msg) => {
    if (msg.type() !== "error") return;
    const loc = msg.location();
    rawConsoleErrors.push({
      text: msg.text(),
      url: loc.url,
      lineNumber: loc.lineNumber,
      columnNumber: loc.columnNumber,
    });
  });

  return {
    expectFailure(entry) {
      if (entry.status !== undefined) {
        allowedHttp.push({ method: entry.method, path: entry.path, status: entry.status, label: entry.label, matched: false });
      }
      if (entry.networkFailure) {
        const cap = entry.maxConsoleErrors ?? 3;
        allowedNetwork.push({ method: entry.method, path: entry.path, label: entry.label, count: 0, max: cap });
      }
    },
    observedHttpErrors() {
      return [...observedHttpErrors];
    },
    observedRequestFailures() {
      return [...observedRequestFailures];
    },
    assertClean() {
      // Attribute native browser network diagnostics strictly by claimed request URL and zero source coordinates,
      // without depending on Chromium's console message wording; all application console.error calls stay blocked.
      const remainingClaimed = new Map(claimedFailureUrlCounts);
      const unexpectedConsoleErrors: string[] = [];
      for (const entry of rawConsoleErrors) {
        const budget = entry.lineNumber === 0 && entry.columnNumber === 0 ? (remainingClaimed.get(entry.url) ?? 0) : 0;
        if (budget > 0) {
          remainingClaimed.set(entry.url, budget - 1);
          continue;
        }
        unexpectedConsoleErrors.push(`${entry.text} (url=${entry.url || "unknown"}:${entry.lineNumber}:${entry.columnNumber})`);
      }

      expect(pageErrors, "Unexpected pageerror during browser E2E test").toEqual([]);
      expect(unexpectedConsoleErrors, "Unexpected console.error during browser E2E test").toEqual([]);
      expect(unexpectedHttpErrors, "Unexpected HTTP >= 400 responses during browser E2E test").toEqual([]);
      expect(unexpectedRequestFailures, "Unexpected requestfailed events during browser E2E test").toEqual([]);
      const unmetHttp = allowedHttp.filter((item) => !item.matched).map((item) => `${item.label} (${item.method} ${item.path} -> ${item.status})`);
      expect(unmetHttp, "Expected HTTP failure responses were not observed").toEqual([]);
      const unmetNet = allowedNetwork.filter((item) => item.count === 0).map((item) => `${item.label} (${item.method} ${item.path})`);
      expect(unmetNet, "Expected requestfailed network events were not observed").toEqual([]);
    },
  };
}

async function preparePage(
  page: Page,
  variant: Variant,
  extraStorage: Record<string, string> = {},
): Promise<void> {
  await page.setViewportSize({ ...variant.viewport });
  await page.emulateMedia({ colorScheme: variant.theme, reducedMotion: "reduce" });
  await page.addInitScript(
    ({ themeArg, storageArg }) => {
      if (window.origin === "null") return;
      localStorage.setItem("persona.token", "local-e2e-token");
      localStorage.setItem("persona.language", "en");
      localStorage.setItem("persona.theme", themeArg);
      localStorage.removeItem("persona.surface-style");
      for (const [key, value] of Object.entries(storageArg)) {
        localStorage.setItem(key, value);
      }
      delete (window as { personaDesktop?: unknown }).personaDesktop;
    },
    { themeArg: variant.theme, storageArg: extraStorage },
  );
}

async function gotoApp(page: Page, hub: LocalHub, path: string, theme: "light" | "dark"): Promise<void> {
  await page.goto(new URL(path, hub.baseURL).href);
  await page.locator("[data-app-shell] > main").locator("header, [data-settings-v2]").first().waitFor({ state: "visible" });
  await page.evaluate(() => document.fonts.ready);
  await expect
    .poll(() => page.locator("html").evaluate((el) => el.classList.contains("dark")))
    .toBe(theme === "dark");
}

async function waitForTapGuardClear(button: Locator): Promise<void> {
  await expect(button).toBeVisible();
  await expect(button).toBeEnabled();
  await expect(button).not.toHaveAttribute("data-tap-guard", "");
}

async function waitNextPaint(page: Page): Promise<void> {
  await page.evaluate(
    () => new Promise<void>((resolveFrame) => requestAnimationFrame(() => requestAnimationFrame(() => resolveFrame()))),
  );
}

function normalizeWhitespace(value: string): string {
  return value.replace(/\s+/g, " ").trim();
}

async function assertExactErrorSurface(locator: Locator, expectedNormalizedText: string): Promise<void> {
  await expect(locator).toBeVisible();
  const visibleText = normalizeWhitespace(await locator.innerText());
  expect(visibleText).toBe(expectedNormalizedText);
  const rawText = (await locator.textContent()) ?? "";
  expect(rawText.replace(/\s+/g, "")).toBe(expectedNormalizedText.replace(/\s+/g, ""));
}

interface ProposalReviewExpectation {
  heading: string;
  fullText: string;
  trailingRule: string;
  example: string;
}

async function assertFullProposalReviewed(
  page: Page,
  card: Locator,
  expected: ProposalReviewExpectation,
): Promise<void> {
  await expect(card).toBeVisible();
  await expect(card).toContainText(expected.heading);

  const foldedPreview = card.locator('[data-card-text-folded="true"]');
  await expect(foldedPreview).toBeVisible();

  const overlayBefore = await page.evaluate(() => {
    const state = history.state as { personaOverlay?: unknown } | null;
    return typeof state?.personaOverlay === "string" ? state.personaOverlay : null;
  });

  const detailsBtn = card.locator('button[aria-expanded="false"]', { hasText: "Details" }).first();
  await expect(detailsBtn).toBeVisible();
  await detailsBtn.click();

  const wholeText = page.locator("[data-card-details] [data-card-whole-text]").first();
  await expect(wholeText).toBeVisible();

  const expectedLines = expected.fullText.split("\n");
  const layout = await wholeText.evaluate((el, lines) => {
    const textContent = (el.textContent ?? "").replace(/\r\n/g, "\n");
    const innerText = (el as HTMLElement).innerText.replace(/\r\n/g, "\n").trim();
    const style = getComputedStyle(el);
    const clamped = el.scrollHeight > el.clientHeight + 2;
    const textNodes: Text[] = [];
    const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
    let node = walker.nextNode();
    while (node) {
      textNodes.push(node as Text);
      node = walker.nextNode();
    }
    const findLineTop = (needle: string): number | null => {
      for (const tn of textNodes) {
        const idx = (tn.nodeValue ?? "").indexOf(needle);
        if (idx >= 0) {
          const range = document.createRange();
          range.setStart(tn, idx);
          range.setEnd(tn, idx + needle.length);
          const rect = range.getBoundingClientRect();
          return rect.height > 0 ? rect.top : null;
        }
      }
      return null;
    };
    const lineTops = lines.map(findLineTop);
    return {
      textContent,
      innerText,
      whiteSpace: style.whiteSpace,
      clamped,
      lineTops,
    };
  }, expectedLines);

  expect(layout.textContent).toBe(expected.fullText);
  expect(layout.innerText).toBe(expected.fullText);
  expect(["pre-wrap", "pre", "break-spaces"]).toContain(layout.whiteSpace);
  expect(layout.clamped, "Full proposal Details text must render unclamped so trailing rules and examples are visible").toBe(false);
  for (let i = 1; i < layout.lineTops.length; i++) {
    const prevTop = layout.lineTops[i - 1];
    const currTop = layout.lineTops[i];
    expect(prevTop, `Expected rendered box for proposal line ${i}`).not.toBeNull();
    expect(currTop, `Expected rendered box for proposal line ${i + 1}`).not.toBeNull();
    expect(currTop!, `Expected proposal line ${i + 1} to render on a new line below line ${i}`).toBeGreaterThan(prevTop! + 1);
  }

  const dialog = page.locator('[role="dialog"]').filter({ has: wholeText });
  if ((await dialog.count()) > 0 && (await dialog.first().isVisible())) {
    await dialog.first().getByRole("button", { name: "Close" }).click();
    await expect(dialog.first()).toBeHidden();
    // Mobile sheets push a history overlay entry and pop it asynchronously via back-close.ts; wait until it returns to the prior overlay entry.
    await expect
      .poll(() =>
        page.evaluate(() => {
          const state = history.state as { personaOverlay?: unknown } | null;
          return typeof state?.personaOverlay === "string" ? state.personaOverlay : null;
        }),
      )
      .toBe(overlayBefore);
  } else {
    const hideBtn = card.locator('button[aria-expanded="true"]').first();
    if ((await hideBtn.count()) > 0 && (await hideBtn.isVisible())) {
      await hideBtn.click();
    }
  }
}

const SAMPLE_TASK = {
  id: "task-morning-brief",
  title: "Morning brief",
  prompt: "Summarize today's open priorities",
  repeat: "daily",
  time: "09:00",
  enabled: true,
};

const SAMPLE_RUN = {
  id: "run-morning-1",
  kind: "task",
  ref_id: SAMPLE_TASK.id,
  title: "Completed morning brief",
  due: "2026-11-28T09:00:00Z",
  at: "2026-11-28T09:00:00Z",
  status: "ok",
};

const SAMPLE_WATCH = {
  id: "watch-alice-mail",
  title: "Alice emails",
  source: "mail",
  status: "active",
  match: { from: ["alice@example.com"] },
  action: "notify",
  lifecycle: "standing",
  match_count: 1,
  last_matched_at: AT,
};

const FIRST_PROPOSAL_SUMMARY = [
  "Tone card: Release digest",
  "Rule 1: Group release highlights by user impact.",
  "Rule 2: Keep numbers factual without hype adjectives.",
  "Final rule: Keep first draft bullet points under twelve words.",
  'Example: "Digest 1.9 is ready; Bob checks notes at 11:00."',
].join("\n");

const SECOND_PROPOSAL_LINES = [
  "Tone card: Calm release",
  "Rule 1: Open with the current release status in one factual sentence.",
  "Rule 2: Keep metrics exact and avoid exclamation marks.",
  "Final rule: End every update with one named owner and the next checkpoint.",
  'Example: "Canary 2.4 passed checks; Alice owns the 10% rollout at 14:00."',
] as const;
const SECOND_PROPOSAL_SUMMARY = SECOND_PROPOSAL_LINES.join("\n");
const SECOND_PROPOSAL: ProposalReviewExpectation = {
  heading: SECOND_PROPOSAL_LINES[0],
  fullText: SECOND_PROPOSAL_SUMMARY,
  trailingRule: SECOND_PROPOSAL_LINES[3],
  example: SECOND_PROPOSAL_LINES[4],
};

const MIRRORED_PROPOSAL_LINES = [
  "Tone card: Steady voice",
  "Rule 1: State the outcome first, then supporting facts.",
  "Rule 2: Keep sentences concise for incident updates.",
  "Final rule: Close with an explicit rollback trigger and contact person.",
  'Example: "Error rate stayed at 0.1%; rollback if p99 crosses 400ms (contact Dana)."',
] as const;
const MIRRORED_PROPOSAL_SUMMARY = MIRRORED_PROPOSAL_LINES.join("\n");
const MIRRORED_PROPOSAL: ProposalReviewExpectation = {
  heading: MIRRORED_PROPOSAL_LINES[0],
  fullText: MIRRORED_PROPOSAL_SUMMARY,
  trailingRule: MIRRORED_PROPOSAL_LINES[3],
  example: MIRRORED_PROPOSAL_LINES[4],
};

test.describe("Routines and external watches error recovery (PR #45303)", () => {
  test.describe.configure({ mode: "default" });

  for (const variant of VARIANTS) {
    test(`plain-language 502/network errors, split-gate retries, pre-refetch rollback, and leak-free copies at ${variant.label}`, async ({ page, hubRig }) => {
      type RoutinesPhase = "settings-idle" | "fail-initial" | "hold-recover" | "hold-toggle-refetch" | "ok";
      type WatchesPhase = "fail-network" | "hold-502" | "hold-recover" | "hold-pause-refetch" | "ok";

      let routinesPhase: RoutinesPhase = "settings-idle";
      let watchesPhase: WatchesPhase = "fail-network";
      let tasksReadsOnRoutines = 0;
      let runsReads = 0;
      let watchesReads = 0;
      let watchesNetworkDrops = 0;
      let watchPauseCalls = 0;
      let taskToggleCalls = 0;

      const settingsTasksDone = hubRig.createGate("GET /api/v1/assistant/tasks (settings baseline)");
      const watches502Arrived = hubRig.createGate("GET /api/v1/assistant/watches (502 retry arrival)");
      const watches502Gate = hubRig.createGate("GET /api/v1/assistant/watches (502 retry release)");
      const watchesRecoverArrived = hubRig.createGate("GET /api/v1/assistant/watches (recovery retry arrival)");
      const watchesRecoverGate = hubRig.createGate("GET /api/v1/assistant/watches (recovery retry release)");
      const tasksRetryArrived = hubRig.createGate("GET /api/v1/assistant/tasks (routines retry arrival)");
      const tasksRecoverGate = hubRig.createGate("GET /api/v1/assistant/tasks (routines retry release)");
      const runsRetryArrived = hubRig.createGate("GET /api/v1/assistant/runs (routines retry arrival)");
      const runsRecoverGate = hubRig.createGate("GET /api/v1/assistant/runs (routines retry release)");
      const watchPauseArrived = hubRig.createGate(`POST /api/v1/assistant/watches/${SAMPLE_WATCH.id}/pause (arrival)`);
      const watchPauseGate = hubRig.createGate(`POST /api/v1/assistant/watches/${SAMPLE_WATCH.id}/pause (release)`);
      const watchPauseRefetchArrived = hubRig.createGate("GET /api/v1/assistant/watches (post-pause refetch arrival)");
      const watchPauseRefetchGate = hubRig.createGate("GET /api/v1/assistant/watches (post-pause refetch release)");
      const taskToggleArrived = hubRig.createGate(`PUT /api/v1/assistant/tasks/${SAMPLE_TASK.id} (arrival)`);
      const taskToggleGate = hubRig.createGate(`PUT /api/v1/assistant/tasks/${SAMPLE_TASK.id} (release)`);
      const taskToggleRefetchTasksArrived = hubRig.createGate("GET /api/v1/assistant/tasks (post-toggle refetch arrival)");
      const taskToggleRefetchRunsArrived = hubRig.createGate("GET /api/v1/assistant/runs (post-toggle refetch arrival)");
      const taskToggleRefetchGate = hubRig.createGate("GET /api/v1/assistant/tasks+runs (post-toggle refetch release)");

      const hub = await hubRig.startHub({
        handleApi: async ({ req, res, method, apiPath }) => {
          if (method === "GET" && apiPath === "/assistant/tasks") {
            if (routinesPhase === "settings-idle") {
              sendJson(res, 200, { tasks: [] });
              settingsTasksDone.resolve();
              return true;
            }
            tasksReadsOnRoutines += 1;
            if (routinesPhase === "fail-initial") {
              sendJson(
                res,
                502,
                {
                  code: "internal",
                  user_message: "The schedule store is temporarily unavailable.",
                  error: [
                    "502 Bad Gateway",
                    "pq: dial tcp 127.0.0.1:5432 connection refused",
                    "  at scheduleStore.list(store.go:88)",
                    "LEAK_TASKS_STACK_719",
                  ].join("\n"),
                },
                { "X-Request-Id": "req-tasks-502" },
              );
              return true;
            }
            if (routinesPhase === "hold-recover") {
              tasksRetryArrived.resolve();
              await tasksRecoverGate.promise;
              sendJson(res, 200, { tasks: [SAMPLE_TASK] });
              return true;
            }
            if (routinesPhase === "hold-toggle-refetch") {
              taskToggleRefetchTasksArrived.resolve();
              await taskToggleRefetchGate.promise;
              sendJson(res, 200, { tasks: [SAMPLE_TASK] });
              return true;
            }
            sendJson(res, 200, { tasks: [SAMPLE_TASK] });
            return true;
          }

          if (method === "GET" && apiPath === "/assistant/runs") {
            runsReads += 1;
            if (routinesPhase === "fail-initial") {
              sendJson(
                res,
                502,
                {
                  code: "internal",
                  error: [
                    "502 Bad Gateway",
                    "runtime panic: nil pointer dereference in runStore",
                    "goroutine 42 [running]:",
                    "  runStore.list(runs.go:91)",
                    "LEAK_RUNS_STACK_823",
                  ].join("\n"),
                },
                { "X-Request-Id": "req-runs-502" },
              );
              return true;
            }
            if (routinesPhase === "hold-recover") {
              runsRetryArrived.resolve();
              await runsRecoverGate.promise;
              sendJson(res, 200, { runs: [SAMPLE_RUN] });
              return true;
            }
            if (routinesPhase === "hold-toggle-refetch") {
              taskToggleRefetchRunsArrived.resolve();
              await taskToggleRefetchGate.promise;
              sendJson(res, 200, { runs: [SAMPLE_RUN] });
              return true;
            }
            sendJson(res, 200, { runs: [SAMPLE_RUN] });
            return true;
          }

          if (method === "GET" && apiPath === "/assistant/watches") {
            watchesReads += 1;
            if (watchesPhase === "fail-network") {
              watchesNetworkDrops += 1;
              req.socket.destroy();
              return true;
            }
            if (watchesPhase === "hold-502") {
              watches502Arrived.resolve();
              await watches502Gate.promise;
              sendJson(
                res,
                502,
                {
                  code: "internal",
                  user_message: "Watch sync gateway is restarting.",
                  error: [
                    "502 Bad Gateway",
                    "grpc code Unavailable detail=14",
                    "  at watchSync.poll(sync.go:203)",
                    "LEAK_WATCH_STACK_514",
                  ].join("\n"),
                },
                { "X-Request-Id": "req-watches-502" },
              );
              return true;
            }
            if (watchesPhase === "hold-recover") {
              watchesRecoverArrived.resolve();
              await watchesRecoverGate.promise;
              sendJson(res, 200, {
                watches: [SAMPLE_WATCH],
                counts: { active: 1, paused: 0, completed: 0, total: 1 },
              });
              return true;
            }
            if (watchesPhase === "hold-pause-refetch") {
              watchPauseRefetchArrived.resolve();
              await watchPauseRefetchGate.promise;
              sendJson(res, 200, {
                watches: [SAMPLE_WATCH],
                counts: { active: 1, paused: 0, completed: 0, total: 1 },
              });
              return true;
            }
            sendJson(res, 200, {
              watches: [SAMPLE_WATCH],
              counts: { active: 1, paused: 0, completed: 0, total: 1 },
            });
            return true;
          }

          if (method === "POST" && apiPath === `/assistant/watches/${SAMPLE_WATCH.id}/pause`) {
            watchPauseCalls += 1;
            watchPauseArrived.resolve();
            await watchPauseGate.promise;
            sendJson(
              res,
              502,
              {
                code: "internal",
                user_message: "Could not pause this watch right now.",
                error: [
                  "502 Bad Gateway",
                  "sqlite SQLITE_BUSY table=watches",
                  "  at watchStore.pause(db.go:77)",
                  "LEAK_PAUSE_STACK_618",
                ].join("\n"),
              },
              { "X-Request-Id": "req-watch-pause-502" },
            );
            return true;
          }

          if (method === "PUT" && apiPath === `/assistant/tasks/${SAMPLE_TASK.id}`) {
            taskToggleCalls += 1;
            taskToggleArrived.resolve();
            await taskToggleGate.promise;
            // Send a raw non-JSON 502 Bad Gateway with multiline stack to verify proxy error sanitization.
            sendPlainText(
              res,
              502,
              [
                "502 Bad Gateway",
                "upstream proxy timeout while calling taskUpdate",
                "  at edge_proxy/router.go:412",
                "LEAK_TASK_RAW_502_STACK_904",
              ].join("\n"),
              { "X-Request-Id": "req-task-toggle-502" },
            );
            return true;
          }

          return false;
        },
      });

      const diagnostics = attachDiagnostics(page, hub.baseURL);
      page.on("close", () => hubRig.releaseAllGates());

      await preparePage(page, variant);
      await gotoApp(page, hub, "/settings?tab=automation", variant.theme);
      await hub.waitForOnline();

      // Wait until Settings -> Automation has completely finished its initial GET /assistant/tasks before arming failures.
      await settingsTasksDone.wait();
      const routinesRow = page.locator('[data-settings-v2] [data-settings-row="routines"]');
      const watchesRow = page.locator('[data-settings-v2] [data-settings-row="watches"]');
      await expect(routinesRow).toBeVisible();
      await expect(routinesRow).toContainText("Nothing scheduled");
      await expect(routinesRow).toContainText("Off");
      await expect(watchesRow).toBeVisible();
      await expectNoHorizontalOverflow(page);

      // Arm initial /routines load failures right before navigating from Settings -> Automation.
      routinesPhase = "fail-initial";
      watchesPhase = "fail-network";
      diagnostics.expectFailure({ method: "GET", path: "/api/v1/assistant/tasks", status: 502, label: "initial tasks 502" });
      diagnostics.expectFailure({ method: "GET", path: "/api/v1/assistant/runs", status: 502, label: "initial runs 502" });
      // api.ts retries transient network errors twice (readRetryMs = [300, 1000]), yielding up to 3 requestfailed events.
      diagnostics.expectFailure({
        method: "GET",
        path: "/api/v1/assistant/watches",
        networkFailure: true,
        maxConsoleErrors: 3,
        label: "initial watches network drop",
      });

      await routinesRow.click();
      await expect(page).toHaveURL(/\/routines$/);

      // 1) Tasks 502 with user_message + multiline stack: full banner must match exact plain sentence with zero extra raw/proxy text.
      const tasksHeading = page.getByText("Couldn't load scheduled tasks", { exact: true });
      await expect(tasksHeading).toBeVisible();
      const tasksBanner = tasksHeading.locator("..");
      await expect(tasksBanner).toContainText("The schedule store is temporarily unavailable.");
      await assertExactErrorSurface(tasksBanner, "Couldn't load scheduled tasks The schedule store is temporarily unavailable.");

      // 2) Runs generic 502 + multiline stack: full banner container (including Retry button) must match exact expected copy.
      const runsAlert = page.locator('[role="alert"]', { hasText: "Couldn't load run history:" });
      await expect(runsAlert).toBeVisible();
      const runsBanner = runsAlert.locator("..");
      await expect(runsBanner).toContainText("The service couldn't complete this request. Try again later.");
      await assertExactErrorSurface(
        runsBanner,
        "Couldn't load run history: The service couldn't complete this request. Try again later. Retry",
      );

      // 3) External watches real TCP drop: verify real requestfailed events AND exact full banner text (including Retry button).
      const watchesSection = page.locator("[data-assistant-watches]");
      const watchesAlert = watchesSection.locator('[role="alert"]');
      await expect(watchesAlert).toBeVisible();
      const watchesBanner = watchesAlert.locator("..");
      await expect(watchesBanner).toContainText("Can't reach the Persona server");
      await assertExactErrorSurface(watchesBanner, "Couldn't load watches: Can't reach the Persona server Retry");
      expect(watchesNetworkDrops).toBeGreaterThanOrEqual(1);
      expect(
        diagnostics.observedRequestFailures().filter((item) => item.method === "GET" && item.path === "/api/v1/assistant/watches").length,
      ).toBeGreaterThanOrEqual(1);
      expect(
        diagnostics.observedHttpErrors().filter((item) => item.status === 502 && item.path === "/api/v1/assistant/tasks"),
      ).toHaveLength(1);
      expect(
        diagnostics.observedHttpErrors().filter((item) => item.status === 502 && item.path === "/api/v1/assistant/runs"),
      ).toHaveLength(1);
      await expectNoHorizontalOverflow(page);

      // 4) External watches retry: record all 3 endpoint baselines before click, verify busy/disabled lock, then verify 502 text & exact deltas.
      const beforeWatches502 = { tasks: tasksReadsOnRoutines, runs: runsReads, watches: watchesReads };
      watchesPhase = "hold-502";
      diagnostics.expectFailure({ method: "GET", path: "/api/v1/assistant/watches", status: 502, label: "watches retry 502" });
      const watchesRetryBtn = watchesSection.getByRole("button", { name: "Retry", exact: true });
      await expect(watchesRetryBtn).toBeEnabled();
      await watchesRetryBtn.click();
      await watches502Arrived.wait();

      await expect(watchesAlert).toBeVisible();
      await expect(watchesRetryBtn).toBeDisabled();
      await expect(watchesRetryBtn).toHaveAttribute("aria-busy", "true");
      await watchesRetryBtn.click({ force: true });
      await waitNextPaint(page);

      watches502Gate.resolve();
      await expect(watchesBanner).toContainText("Watch sync gateway is restarting.");
      await assertExactErrorSurface(watchesBanner, "Couldn't load watches: Watch sync gateway is restarting. Retry");
      await expect(watchesRetryBtn).toBeEnabled();
      expect({
        tasks: tasksReadsOnRoutines - beforeWatches502.tasks,
        runs: runsReads - beforeWatches502.runs,
        watches: watchesReads - beforeWatches502.watches,
      }).toEqual({ tasks: 0, runs: 0, watches: 1 });

      // 5) External watches second retry: record baselines before click, verify busy lock, recover cleanly & verify exact deltas.
      const beforeWatchesRecover = { tasks: tasksReadsOnRoutines, runs: runsReads, watches: watchesReads };
      watchesPhase = "hold-recover";
      await watchesRetryBtn.click();
      await watchesRecoverArrived.wait();
      await expect(watchesAlert).toBeVisible();
      await expect(watchesRetryBtn).toBeDisabled();
      await expect(watchesRetryBtn).toHaveAttribute("aria-busy", "true");
      await watchesRetryBtn.click({ force: true });
      await waitNextPaint(page);

      watchesRecoverGate.resolve();
      watchesPhase = "ok";
      await expect(watchesAlert).toBeHidden();
      await expect(watchesSection.locator("[data-watch-row]")).toContainText("Alice emails");
      expect({
        tasks: tasksReadsOnRoutines - beforeWatchesRecover.tasks,
        runs: runsReads - beforeWatchesRecover.runs,
        watches: watchesReads - beforeWatchesRecover.watches,
      }).toEqual({ tasks: 0, runs: 0, watches: 1 });

      // 6) Routines retry: record all 3 endpoint baselines BEFORE click, split /tasks and /runs gates, release /tasks first while asserting controls STAY locked until /runs finishes.
      const beforeRoutinesRetry = { tasks: tasksReadsOnRoutines, runs: runsReads, watches: watchesReads };
      routinesPhase = "hold-recover";
      const runsRetryBtn = runsBanner.getByRole("button", { name: "Retry", exact: true });
      const headerRefreshBtn = page.getByRole("button", { name: "Refresh", exact: true });
      await expect(runsRetryBtn).toBeEnabled();
      await expect(headerRefreshBtn).toBeEnabled();

      await runsRetryBtn.click();
      await Promise.all([tasksRetryArrived.wait(), runsRetryArrived.wait()]);

      await expect(tasksHeading).toBeVisible();
      await expect(runsAlert).toBeVisible();
      await expect(page.getByText("No runs yet", { exact: false })).toHaveCount(0);
      await expect(runsRetryBtn).toBeDisabled();
      await expect(runsRetryBtn).toHaveAttribute("aria-busy", "true");
      await expect(headerRefreshBtn).toBeDisabled();
      await runsRetryBtn.click({ force: true });
      await headerRefreshBtn.click({ force: true });
      await waitNextPaint(page);

      // Release ONLY /assistant/tasks while /assistant/runs remains held: Retry and Refresh must remain locked.
      tasksRecoverGate.resolve();
      await expect(tasksHeading).toBeHidden();
      await expect(page.getByText("Morning brief", { exact: true })).toBeVisible();
      await expect(runsAlert).toBeVisible();
      await expect(runsRetryBtn).toBeDisabled();
      await expect(runsRetryBtn).toHaveAttribute("aria-busy", "true");
      await expect(headerRefreshBtn).toBeDisabled();
      await runsRetryBtn.click({ force: true });
      await headerRefreshBtn.click({ force: true });
      await waitNextPaint(page);

      // Now release /assistant/runs and verify full recovery + exact 3-endpoint request deltas.
      runsRecoverGate.resolve();
      routinesPhase = "ok";

      await expect(runsAlert).toBeHidden();
      await expect(page.getByText("Completed morning brief", { exact: true })).toBeVisible();
      await expect(headerRefreshBtn).toBeEnabled();
      expect({
        tasks: tasksReadsOnRoutines - beforeRoutinesRetry.tasks,
        runs: runsReads - beforeRoutinesRetry.runs,
        watches: watchesReads - beforeRoutinesRetry.watches,
      }).toEqual({ tasks: 1, runs: 1, watches: 0 });
      await expectNoHorizontalOverflow(page);

      // 7) Watch pause 502: hold write to prove optimistic switch, return 502 while holding refetch GET to prove immediate local rollback + clean full toast.
      diagnostics.expectFailure({
        method: "POST",
        path: `/api/v1/assistant/watches/${SAMPLE_WATCH.id}/pause`,
        status: 502,
        label: "watch pause 502",
      });
      const watchRow = watchesSection.locator("[data-watch-row]").first();
      const pauseWatchBtn = watchesSection.getByRole("button", { name: `Pause “${SAMPLE_WATCH.title}”`, exact: true });
      await expect(watchRow).toContainText("Watching");
      await expect(pauseWatchBtn).toBeVisible();
      await pauseWatchBtn.click();
      await watchPauseArrived.wait();

      // While POST /pause is held, UI must already show the optimistic paused state.
      const optimisticResumeBtn = watchesSection.getByRole("button", { name: `Resume “${SAMPLE_WATCH.title}”`, exact: true });
      await expect(watchRow).toContainText("Paused");
      await expect(optimisticResumeBtn).toBeDisabled();
      await expect(optimisticResumeBtn).toHaveAttribute("aria-busy", "true");

      // Hold the subsequent refetch GET /assistant/watches, then release the 502 write response.
      watchesPhase = "hold-pause-refetch";
      watchPauseGate.resolve();
      await watchPauseRefetchArrived.wait();

      // While the refetch GET is STILL held, local rollback and the leak-free toast must already be rendered.
      expect(watchPauseCalls).toBe(1);
      const watchToastRow = page.locator('[aria-live="polite"] > div', { hasText: "Could not pause this watch right now." });
      await assertExactErrorSurface(watchToastRow, "Could not pause this watch right now.");
      await expect(watchRow).toContainText("Watching");
      await expect(watchRow).not.toContainText("Paused");
      await expect(pauseWatchBtn).toBeVisible();
      await expect(pauseWatchBtn).toBeEnabled();

      // Release the held refetch GET and verify steady watching state.
      watchesPhase = "ok";
      watchPauseRefetchGate.resolve();
      await expect(watchRow).toContainText("Watching");
      await expect(pauseWatchBtn).toBeEnabled();

      // 8) Task toggle raw 502 Bad Gateway: hold write to prove optimistic switch, return raw 502 while holding refetch GETs to prove immediate local rollback + clean full toast.
      diagnostics.expectFailure({
        method: "PUT",
        path: `/api/v1/assistant/tasks/${SAMPLE_TASK.id}`,
        status: 502,
        label: "task toggle raw 502",
      });
      const taskSwitchOff = page.getByRole("switch", { name: `Turn off "${SAMPLE_TASK.title}"`, exact: true });
      await expect(taskSwitchOff).toHaveAttribute("aria-checked", "true");
      await taskSwitchOff.click();
      await taskToggleArrived.wait();

      // While PUT is held, switch must already reflect the optimistic off state.
      const taskSwitchOn = page.getByRole("switch", { name: `Turn on "${SAMPLE_TASK.title}"`, exact: true });
      await expect(taskSwitchOn).toHaveAttribute("aria-checked", "false");

      // Hold the subsequent refetch GET /assistant/tasks and /assistant/runs, then release the raw 502 Bad Gateway response.
      routinesPhase = "hold-toggle-refetch";
      taskToggleGate.resolve();
      await Promise.all([taskToggleRefetchTasksArrived.wait(), taskToggleRefetchRunsArrived.wait()]);

      // While both refetch GETs are STILL held, local rollback and leak-free toast must already be rendered.
      expect(taskToggleCalls).toBe(1);
      const taskToastRow = page.locator('[aria-live="polite"] > div', {
        hasText: "The service couldn't complete this request. Try again later.",
      });
      await assertExactErrorSurface(taskToastRow, "The service couldn't complete this request. Try again later.");
      await expect(taskSwitchOff).toHaveAttribute("aria-checked", "true");

      // Release held refetch GETs and check final layout invariants.
      routinesPhase = "ok";
      taskToggleRefetchGate.resolve();
      await expect(taskSwitchOff).toHaveAttribute("aria-checked", "true");
      await expectInsideViewport(headerRefreshBtn);
      await expectNoHorizontalOverflow(page);

      hubRig.assertAllHealthy();
      diagnostics.assertClean();
    });
  }
});

test.describe("requires_review approval card flow (PR #44376) — Overview & Needs-you tray", () => {
  test.describe.configure({ mode: "default" });

  for (const variant of VARIANTS) {
    test(`routes to the second review card in a multi-card session, requires full multi-line review, and confirms approval at ${variant.label}`, async ({ page, hubRig }) => {
      const firstCard = {
        id: "ix_tone_review_first",
        machine_id: MACHINE.id,
        session_id: AGENT_ID,
        session_title: "Tone proposal check",
        kind: "permission",
        tool_name: "persona_settings",
        decision_class: "outward",
        summary: FIRST_PROPOSAL_SUMMARY,
        no_hand_back: true,
        requires_review: true,
        created_at: AT,
      };
      const secondCard = {
        id: "ix_tone_review_second",
        machine_id: MACHINE.id,
        session_id: AGENT_ID,
        session_title: "Tone proposal check",
        kind: "permission",
        tool_name: "persona_settings",
        decision_class: "outward",
        summary: SECOND_PROPOSAL_SUMMARY,
        no_hand_back: true,
        requires_review: true,
        created_at: AT_SECOND,
      };

      const resolveCalls: Array<{ id: string; body: unknown }> = [];
      let pending: Record<string, unknown>[] = [firstCard, secondCard];

      const hub = await hubRig.startHub({
        sessions: [
          makeMainSession(),
          makeAgentSession(AGENT_ID, "Tone proposal check", "needs_you", 2),
        ],
        interactions: pending,
        handleApi: ({ res, method, apiPath, body }) => {
          if (method === "POST" && apiPath.startsWith("/interactions/") && apiPath.endsWith("/resolve")) {
            const id = decodeURIComponent(apiPath.slice("/interactions/".length, -"/resolve".length));
            resolveCalls.push({ id, body });
            pending = pending.filter((item) => item.id !== id);
            hub.setInteractions(pending);
            const nextSession = makeAgentSession(
              AGENT_ID,
              "Tone proposal check",
              pending.length > 0 ? "needs_you" : "working",
              pending.length,
            );
            hub.setSessions([makeMainSession(), nextSession]);
            sendJson(res, 200, { ok: true });
            hub.broadcast({ type: "interaction_resolved", id, created_at: id === secondCard.id ? AT_SECOND : AT });
            hub.broadcast({ type: "session", session: nextSession });
            return true;
          }
          return false;
        },
      });

      const diagnostics = attachDiagnostics(page, hub.baseURL);

      await preparePage(page, variant);

      // 1) Overview list with two pending cards on the same session: verify order, zero quick-Allow, and clicking the SECOND opens the second (not default first).
      await gotoApp(page, hub, "/overview", variant.theme);
      await hub.waitForOnline();

      const overviewRequests = page.locator("[data-overview-request]");
      await expect(overviewRequests).toHaveCount(2);
      const renderedOrder = await overviewRequests.evaluateAll((els) =>
        els.map((el) => el.getAttribute("data-overview-request")),
      );
      expect(renderedOrder).toEqual([firstCard.id, secondCard.id]);

      const secondOverviewRow = page.locator(`[data-overview-request="${secondCard.id}"]`);
      await expect(secondOverviewRow).toBeVisible();
      await expect(secondOverviewRow).toContainText("Review permission");
      await expect(page.locator('[data-permission-action="allow"]')).toHaveCount(0);
      await expect(page.getByRole("button", { name: /^Allow$/i })).toHaveCount(0);
      await expect(page.getByText(SECOND_PROPOSAL.trailingRule, { exact: false })).toHaveCount(0);
      await expect(page.getByText(SECOND_PROPOSAL.example, { exact: false })).toHaveCount(0);
      expect(resolveCalls).toEqual([]);
      await expectInsideViewport(secondOverviewRow);
      await expectNoHorizontalOverflow(page);

      // Clicking the SECOND row opens the session with the SECOND card focused first and expanded (first card absent on desktop or inert/0px folded on mobile).
      await secondOverviewRow.click();
      await expect(page).toHaveURL(new RegExp(`/s/${MACHINE.id}/${AGENT_ID}\\?view=chat$`));
      const sessionSecondCard = page.locator(`[data-card="${secondCard.id}"]`);
      await expect(sessionSecondCard).toBeVisible();
      await expect(page.locator("[data-card]").first()).toHaveAttribute("data-card", secondCard.id);
      await expect(sessionSecondCard.locator("[data-chat-cards-position]")).toContainText("1 of 2 pending");
      await expect
        .poll(() =>
          page.locator(`[data-card="${firstCard.id}"]`).evaluateAll((els) => {
            if (els.length === 0) return true;
            return els.every((el) => {
              const collapse = el.closest<HTMLElement>("[inert]");
              if (!collapse) return false;
              const rect = collapse.getBoundingClientRect();
              return rect.height === 0 && getComputedStyle(collapse).opacity === "0";
            });
          }),
        )
        .toBe(true);
      await assertFullProposalReviewed(page, sessionSecondCard, SECOND_PROPOSAL);
      expect(resolveCalls).toEqual([]);
      await expectNoHorizontalOverflow(page);

      // 2) Main chat Needs-you tray: collapsed row forbids expand-free Allow and hides trailing rule/example until expanded.
      const beforeMainEpoch = hub.onlineEpoch();
      await gotoApp(page, hub, "/", variant.theme);
      await hub.waitForOnline(beforeMainEpoch);

      const needsTrayBtn = page.locator('[data-tray-entry="needs"]');
      await expect(needsTrayBtn).toBeVisible();
      if ((await needsTrayBtn.getAttribute("aria-expanded")) !== "true") {
        await needsTrayBtn.click();
      }

      const collapsedRow = page.locator('[data-needs-row][aria-expanded="false"]', { hasText: "Tone proposal check" });
      await expect(collapsedRow).toBeVisible();
      await expect(page.locator(`[data-card="${secondCard.id}"]`)).toHaveCount(0);
      await expect(page.locator('[data-permission-action="allow"]')).toHaveCount(0);
      await expect(page.getByText(SECOND_PROPOSAL.trailingRule, { exact: false })).toHaveCount(0);
      await expect(page.getByText(SECOND_PROPOSAL.example, { exact: false })).toHaveCount(0);
      expect(resolveCalls).toEqual([]);
      await expectNoHorizontalOverflow(page);

      // 3) Expand the tray row, inspect full multi-line proposal details (trailing rule + example), then confirm approval on the second card.
      await collapsedRow.click();
      const fullSecondCard = page.locator(`[data-card="${secondCard.id}"]`);
      await assertFullProposalReviewed(page, fullSecondCard, SECOND_PROPOSAL);

      const allowBtn = fullSecondCard.locator('[data-permission-action="allow"]');
      const denyBtn = fullSecondCard.locator('[data-permission-action="deny"]');
      await waitForTapGuardClear(allowBtn);
      await expect(denyBtn).toBeVisible();
      await expect(denyBtn).toBeEnabled();
      await expectInsideViewport(allowBtn);
      await expectNoHorizontalOverflow(page);

      // Outward confirmation is enabled by default: first click opens Confirm approval without resolving yet.
      await allowBtn.click();
      const confirmBtn = fullSecondCard.getByRole("button", { name: "Confirm approval", exact: true });
      await expect(confirmBtn).toBeVisible();
      expect(resolveCalls).toEqual([]);
      await expectInsideViewport(confirmBtn);
      await expectNoHorizontalOverflow(page);

      await confirmBtn.click();
      await expect.poll(() => resolveCalls).toEqual([{ id: secondCard.id, body: { allow: true } }]);
      await expect(fullSecondCard).toBeHidden();
      // When the pending ask list changes, Needs-you folds the remaining review card back so it still requires explicit expansion.
      await expect(page.locator('[data-needs-row][aria-expanded="false"]', { hasText: "Tone proposal check" })).toBeVisible();
      await expect(page.locator('[data-permission-action="allow"]')).toHaveCount(0);
      await expectNoHorizontalOverflow(page);

      hubRig.assertAllHealthy();
      diagnostics.assertClean();
    });
  }
});

interface CapturedNotification {
  title: string;
  body?: string;
  tag?: string;
  data?: { url?: string; ix?: string; created_at?: string };
  actions?: Array<{ action: string; title: string }>;
}

async function installNotificationObserver(page: Page): Promise<void> {
  // Keep native navigator.serviceWorker untouched so production /sw.js registers, claims the page, and handles
  // notificationclick. Only shim Notification permission (hardcoded "denied" in headless shell) and observe calls to
  // ServiceWorkerRegistration.prototype.showNotification without mutating any options or data fields.
  await page.addInitScript(() => {
    const shown: Array<{
      title: string;
      body?: string;
      tag?: string;
      data?: Record<string, unknown>;
      actions?: Array<{ action: string; title: string }>;
    }> = [];
    const activeByTag = new Map<string, { tag: string; data: unknown; close: () => void }>();
    let pageFallbackCount = 0;

    const NativeNotification = window.Notification;
    class ObservedNotification {
      static get permission(): NotificationPermission {
        return "granted";
      }
      static get maxActions(): number {
        return Math.max(2, (NativeNotification as unknown as { maxActions?: number } | undefined)?.maxActions ?? 2);
      }
      static requestPermission = async (): Promise<NotificationPermission> => "granted";
      onclick: (() => void) | null = null;
      onclose: (() => void) | null = null;
      close(): void {}
      constructor(_title: string, _options?: NotificationOptions) {
        pageFallbackCount += 1;
      }
    }

    Object.defineProperty(window, "Notification", {
      configurable: true,
      writable: true,
      value: ObservedNotification,
    });

    if (typeof ServiceWorkerRegistration !== "undefined") {
      ServiceWorkerRegistration.prototype.showNotification = async function (
        title: string,
        options?: NotificationOptions & { actions?: Array<{ action: string; title: string }> },
      ): Promise<void> {
        const record = {
          title,
          body: options?.body,
          tag: options?.tag,
          data: options?.data ? JSON.parse(JSON.stringify(options.data)) as Record<string, unknown> : undefined,
          actions: options?.actions ? options.actions.map((a) => ({ action: a.action, title: a.title })) : undefined,
        };
        shown.push(record);
        if (record.tag) {
          activeByTag.set(record.tag, {
            tag: record.tag,
            data: record.data,
            close: () => {
              activeByTag.delete(record.tag!);
            },
          });
        }
      };

      ServiceWorkerRegistration.prototype.getNotifications = async function (
        filter?: GetNotificationOptions,
      ): Promise<Notification[]> {
        const list = [...activeByTag.values()].filter((n) => !filter?.tag || n.tag === filter.tag);
        return list as unknown as Notification[];
      };
    }

    (window as unknown as Record<string, unknown>).__observedNotifications = {
      shown,
      pageFallbackCount: () => pageFallbackCount,
    };
  });
}

async function waitForControllingServiceWorker(page: Page, context: BrowserContext): Promise<Worker> {
  await expect
    .poll(async () => page.evaluate(() => Boolean(navigator.serviceWorker?.controller)), { timeout: WAIT_TIMEOUT_MS })
    .toBe(true);
  let worker: Worker | undefined;
  await expect
    .poll(() => {
      worker = context.serviceWorkers().find((sw) => new URL(sw.url()).pathname === "/sw.js");
      return Boolean(worker);
    }, { timeout: WAIT_TIMEOUT_MS })
    .toBe(true);
  return worker!;
}

async function readCapturedNotifications(page: Page): Promise<CapturedNotification[]> {
  return page.evaluate(
    () =>
      ((window as unknown as { __observedNotifications?: { shown: CapturedNotification[] } }).__observedNotifications?.shown ?? []),
  );
}

interface SwHandoverObservation {
  message: {
    type?: string;
    action?: string;
    ix?: string;
    created_at?: string;
    url?: string;
    until?: number;
  };
  replied: boolean;
  accepted: boolean | null;
  repliedAt: number | null;
  repliedBeforeDeadline: boolean;
}

async function dispatchRealSwNotificationClick(
  sw: Worker,
  data: CapturedNotification["data"],
  action: string,
): Promise<{ closed: boolean; waited: number; handovers: SwHandoverObservation[] }> {
  return waitWithTimeout(
    sw.evaluate(
      async ({ noteData, clickAction }) => {
        type Handover = {
          message: {
            type?: string;
            action?: string;
            ix?: string;
            created_at?: string;
            url?: string;
            until?: number;
          };
          replied: boolean;
          accepted: boolean | null;
          repliedAt: number | null;
          repliedBeforeDeadline: boolean;
        };

        const OrigMC = globalThis.MessageChannel;
        const clientProto =
          (globalThis as unknown as {
            Client?: { prototype: { postMessage: (msg: unknown, transfer?: Transferable[]) => void } };
            WindowClient?: { prototype: { postMessage: (msg: unknown, transfer?: Transferable[]) => void } };
          }).Client?.prototype ??
          (globalThis as unknown as {
            WindowClient?: { prototype: { postMessage: (msg: unknown, transfer?: Transferable[]) => void } };
          }).WindowClient?.prototype;
        const origPostMessage = clientProto?.postMessage;
        const handovers: Handover[] = [];
        const portToRecord = new WeakMap<MessagePort, Handover>();

        if (typeof OrigMC === "function" && clientProto && origPostMessage) {
          (globalThis as unknown as { MessageChannel: typeof MessageChannel }).MessageChannel = function ObservedMessageChannel() {
            const ch = new OrigMC();
            const record: Handover = {
              message: {},
              replied: false,
              accepted: null,
              repliedAt: null,
              repliedBeforeDeadline: false,
            };
            portToRecord.set(ch.port2, record);
            ch.port1.addEventListener("message", (ev: MessageEvent) => {
              const at = Date.now();
              record.replied = true;
              record.accepted = ev.data === true;
              record.repliedAt = at;
              record.repliedBeforeDeadline = typeof record.message.until === "number" && at <= record.message.until;
            });
            return ch;
          } as unknown as typeof MessageChannel;

          clientProto.postMessage = function observedPostMessage(message: unknown, transfer?: Transferable[]) {
            const firstPort = Array.isArray(transfer)
              ? transfer.find((item): item is MessagePort => item instanceof MessagePort)
              : undefined;
            const record = firstPort ? portToRecord.get(firstPort) : undefined;
            if (record && message && typeof message === "object") {
              const m = message as Handover["message"];
              record.message = {
                type: m.type,
                action: m.action,
                ix: m.ix,
                created_at: m.created_at,
                url: m.url,
                until: m.until,
              };
              handovers.push(record);
            }
            return transfer === undefined
              ? origPostMessage.call(this, message)
              : origPostMessage.call(this, message, transfer);
          };
        }

        try {
          let closed = false;
          const pending: Promise<unknown>[] = [];
          const event = new Event("notificationclick");
          Object.defineProperties(event, {
            notification: {
              value: {
                data: noteData,
                close() {
                  closed = true;
                },
              },
            },
            action: { value: clickAction },
            waitUntil: {
              value(promise: Promise<unknown>) {
                pending.push(Promise.resolve(promise));
              },
            },
          });
          self.dispatchEvent(event);
          await Promise.all(pending);
          return { closed, waited: pending.length, handovers };
        } finally {
          if (typeof OrigMC === "function") {
            (globalThis as unknown as { MessageChannel: typeof MessageChannel }).MessageChannel = OrigMC;
          }
          if (clientProto && origPostMessage) {
            clientProto.postMessage = origPostMessage;
          }
        }
      },
      { noteData: data, clickAction: action },
    ),
    `real Service Worker notificationclick (action=${action}, ix=${data?.ix ?? "none"})`,
  );
}

async function assertPageHoldsNeedsRow(page: Page, sessionTitle: string, expectedSnippet: string): Promise<void> {
  const needsTrayBtn = page.locator('[data-tray-entry="needs"]');
  await expect(needsTrayBtn).toBeVisible();
  const openedByTest = (await needsTrayBtn.getAttribute("aria-expanded")) !== "true";
  if (openedByTest) {
    await needsTrayBtn.click();
  }
  const row = page.locator('[data-needs-row][aria-expanded="false"]', { hasText: sessionTitle });
  await expect(row).toBeVisible();
  await expect(row).toContainText(expectedSnippet);
  if (openedByTest) {
    await needsTrayBtn.click();
    await expect(needsTrayBtn).toHaveAttribute("aria-expanded", "false");
    await expect
      .poll(() =>
        page.evaluate(() => {
          const state = history.state as { personaOverlay?: unknown } | null;
          return typeof state?.personaOverlay === "string" ? state.personaOverlay : null;
        }),
      )
      .toBeNull();
  }
}

test.describe("requires_review approval card flow (PR #44376) — Real Service Worker notificationclick (Allow & review gate)", () => {
  test.describe.configure({ mode: "default" });
  test.use({ serviceWorkers: "allow" });

  for (const variant of VARIANTS) {
    test(`runs production SW notificationclick for ordinary Allow, mirrored requires_review stale Allow fallback, and open-to-review approval at ${variant.label}`, async ({ page, context, hubRig }) => {
      const ordinaryCard = {
        id: "ix_plain_perm",
        machine_id: MACHINE.id,
        session_id: PLAIN_AGENT_ID,
        session_title: "Ordinary check",
        kind: "permission",
        tool_name: "read_file",
        summary: "Read project README",
        no_hand_back: true,
        created_at: AT,
      };
      const mirroredReviewCard = {
        id: "ix_mirrored_review",
        machine_id: MACHINE.id,
        session_id: AGENT_ID,
        session_title: "Mirrored tone proposal",
        kind: "permission",
        tool_name: "persona_settings",
        decision_class: "outward",
        summary: MIRRORED_PROPOSAL_SUMMARY,
        no_hand_back: true,
        card: { requires_review: true },
        created_at: AT_SECOND,
      };

      let sessions = [
        makeMainSession(),
        makeAgentSession(PLAIN_AGENT_ID, "Ordinary check", "working", 0),
        makeAgentSession(AGENT_ID, "Mirrored tone proposal", "working", 0),
      ];
      let interactions: Record<string, unknown>[] = [];
      const resolveCalls: Array<{ id: string; body: Record<string, unknown> }> = [];
      let prefsReads = 0;

      const hub = await hubRig.startHub({
        sessions,
        interactions,
        handleApi: ({ res, method, apiPath, body }) => {
          if (method === "GET" && apiPath.startsWith("/devices/") && apiPath.endsWith("/prefs")) {
            prefsReads += 1;
            sendJson(res, 200, { input: true, done: "long" });
            return true;
          }
          if (method === "POST" && apiPath.startsWith("/interactions/") && apiPath.endsWith("/resolve")) {
            const id = decodeURIComponent(apiPath.slice("/interactions/".length, -"/resolve".length));
            const target = interactions.find((item) => item.id === id);
            const targetCreatedAt = typeof target?.created_at === "string" ? target.created_at : AT;
            const targetSessionId = typeof target?.session_id === "string" ? target.session_id : undefined;
            const targetSessionTitle = typeof target?.session_title === "string" ? target.session_title : "Agent";
            resolveCalls.push({ id, body: (body ?? {}) as Record<string, unknown> });
            interactions = interactions.filter((item) => item.id !== id);
            hub.setInteractions(interactions);
            if (targetSessionId) {
              const updatedSession = makeAgentSession(targetSessionId, targetSessionTitle, "working", 0);
              sessions = sessions.map((row) => (row.session_id === targetSessionId ? updatedSession : row));
              hub.setSessions(sessions);
              sendJson(res, 200, { ok: true });
              hub.broadcast({ type: "interaction_resolved", id, created_at: targetCreatedAt });
              hub.broadcast({ type: "session", session: updatedSession });
              return true;
            }
            sendJson(res, 200, { ok: true });
            hub.broadcast({ type: "interaction_resolved", id, created_at: targetCreatedAt });
            return true;
          }
          return false;
        },
      });

      const diagnostics = attachDiagnostics(page, hub.baseURL);

      await preparePage(page, variant, {
        "persona.systemNotify": "1",
        "persona.systemNotifyAlways": "1",
        // Disable generic outward confirmation so requires_review alone gates quick-Allow.
        "persona.confirmOutwardActions": "0",
      });
      await installNotificationObserver(page);

      await gotoApp(page, hub, "/", variant.theme);
      await hub.waitForOnline();
      const sw = await waitForControllingServiceWorker(page, context);

      // Ensure attention-signals-runtime has loaded, synced prefs, and consumed EVERY initial working session before pushing cards.
      await expect.poll(() => prefsReads, { timeout: WAIT_TIMEOUT_MS }).toBeGreaterThanOrEqual(1);
      await expect
        .poll(() => page.evaluate(() => localStorage.getItem("persona.notifyPrefs") !== null), { timeout: WAIT_TIMEOUT_MS })
        .toBe(true);

      const runningTrayBtn = page.locator('[data-tray-entry="running"]');
      await expect(runningTrayBtn).toBeVisible();
      if ((await runningTrayBtn.getAttribute("aria-expanded")) !== "true") {
        await runningTrayBtn.click();
      }
      for (const sid of [PLAIN_AGENT_ID, AGENT_ID]) {
        await expect(page.locator(`[data-running-agent="${MACHINE.id}/${sid}"]`)).toBeVisible();
      }
      await runningTrayBtn.click();
      await waitNextPaint(page);

      const pushWaitingCard = (agentId: string, title: string, card: Record<string, unknown>) => {
        interactions = [...interactions.filter((item) => item.id !== card.id), card];
        const nextSession = makeAgentSession(agentId, title, "needs_you", 1);
        sessions = sessions.map((row) => (row.session_id === agentId ? nextSession : row));
        hub.setInteractions(interactions);
        hub.setSessions(sessions);
        hub.broadcast({ type: "interaction", interaction: card });
        hub.broadcast({ type: "session", session: nextSession });
      };

      const waitForRuntimeReadyAfterReload = async (prevPrefsReads: number, prevEpoch: number) => {
        await page.waitForLoadState("load");
        await hub.waitForOnline(prevEpoch);
        await expect.poll(() => prefsReads, { timeout: WAIT_TIMEOUT_MS }).toBeGreaterThan(prevPrefsReads);
        await waitForControllingServiceWorker(page, context);
        await waitNextPaint(page);
      };

      // 1) Positive baseline under identical settings: ordinary card gets ["allow", "deny"] AND real SW click on "allow" resolves { allow: true }.
      pushWaitingCard(PLAIN_AGENT_ID, "Ordinary check", ordinaryCard);
      let ordinaryNote: CapturedNotification | undefined;
      await expect
        .poll(async () => {
          ordinaryNote = (await readCapturedNotifications(page)).find((n) => n.data?.ix === ordinaryCard.id);
          return ordinaryNote?.actions;
        }, { timeout: WAIT_TIMEOUT_MS })
        .toEqual([
          { action: "allow", title: "Allow" },
          { action: "deny", title: "Deny" },
        ]);
      expect(ordinaryNote?.data?.created_at).toBe(ordinaryCard.created_at);

      const ordinaryClick = await dispatchRealSwNotificationClick(sw, ordinaryNote!.data, "allow");
      expect(ordinaryClick.closed).toBe(true);
      expect(ordinaryClick.handovers).toHaveLength(1);
      expect(ordinaryClick.handovers[0]).toMatchObject({
        message: { type: "persona.notification", action: "allow", ix: ordinaryCard.id, created_at: ordinaryCard.created_at },
        replied: true,
        accepted: true,
        repliedBeforeDeadline: true,
      });
      await expect.poll(() => resolveCalls).toEqual([{ id: ordinaryCard.id, body: { allow: true } }]);
      await expect(page).toHaveURL(/\/$/);

      // 2) Mirrored card.requires_review: notification renders "Review request" ("open") + "Deny".
      //    Verify the page holds the current card, then dispatch a stale "allow" through real production sw.js notificationclick:
      //    assert the page explicitly replies false BEFORE the handover deadline (not timeout), writes 0 resolves,
      //    and sw-click.ts openFromNotification genuinely navigates to the review page.
      pushWaitingCard(AGENT_ID, "Mirrored tone proposal", mirroredReviewCard);
      let mirroredNote: CapturedNotification | undefined;
      await expect
        .poll(async () => {
          mirroredNote = (await readCapturedNotifications(page)).find((n) => n.data?.ix === mirroredReviewCard.id);
          return mirroredNote?.actions;
        }, { timeout: WAIT_TIMEOUT_MS })
        .toEqual([
          { action: "open", title: "Review request" },
          { action: "deny", title: "Deny" },
        ]);
      expect(mirroredNote?.data?.created_at).toBe(mirroredReviewCard.created_at);
      expect(mirroredNote?.data?.url).toBeTruthy();
      await assertPageHoldsNeedsRow(page, "Mirrored tone proposal", MIRRORED_PROPOSAL.heading);

      const prefsBeforeStaleAllow = prefsReads;
      const epochBeforeStaleAllow = hub.onlineEpoch();
      const staleAllowClick = await dispatchRealSwNotificationClick(sw, mirroredNote!.data, "allow");
      expect(staleAllowClick.closed).toBe(true);
      expect(staleAllowClick.handovers).toHaveLength(1);
      expect(staleAllowClick.handovers[0]).toMatchObject({
        message: { type: "persona.notification", action: "allow", ix: mirroredReviewCard.id, created_at: mirroredReviewCard.created_at },
        replied: true,
        accepted: false,
        repliedBeforeDeadline: true,
      });
      await expect(page).toHaveURL(new RegExp(`/s/${MACHINE.id}/${AGENT_ID}\\?view=chat$`));
      await waitForRuntimeReadyAfterReload(prefsBeforeStaleAllow, epochBeforeStaleAllow);

      const reviewCardAfterStaleAllow = page.locator(`[data-card="${mirroredReviewCard.id}"]`);
      await assertFullProposalReviewed(page, reviewCardAfterStaleAllow, MIRRORED_PROPOSAL);
      expect(resolveCalls).toHaveLength(1);

      // 3) Return to / and click the real "open" ("Review request") notification action through production SW notificationclick,
      //    inspect full multi-line details again, then approve on the full card.
      const prefsBeforeReturnHome = prefsReads;
      const epochBeforeReturnHome = hub.onlineEpoch();
      await gotoApp(page, hub, "/", variant.theme);
      await waitForRuntimeReadyAfterReload(prefsBeforeReturnHome, epochBeforeReturnHome);

      const openClick = await dispatchRealSwNotificationClick(sw, mirroredNote!.data, "open");
      expect(openClick.closed).toBe(true);
      expect(openClick.handovers).toHaveLength(1);
      expect(openClick.handovers[0]).toMatchObject({
        message: { type: "persona.notification", action: "open", ix: mirroredReviewCard.id, created_at: mirroredReviewCard.created_at },
        replied: true,
        accepted: true,
        repliedBeforeDeadline: true,
      });
      await expect(page).toHaveURL(new RegExp(`/s/${MACHINE.id}/${AGENT_ID}\\?view=chat$`));

      const fullMirroredCard = page.locator(`[data-card="${mirroredReviewCard.id}"]`);
      await assertFullProposalReviewed(page, fullMirroredCard, MIRRORED_PROPOSAL);
      const allowBtn = fullMirroredCard.locator('[data-permission-action="allow"]');
      await waitForTapGuardClear(allowBtn);
      await expectInsideViewport(allowBtn);
      await expectNoHorizontalOverflow(page);

      await allowBtn.click();
      await expect.poll(() => resolveCalls).toEqual([
        { id: ordinaryCard.id, body: { allow: true } },
        { id: mirroredReviewCard.id, body: { allow: true } },
      ]);
      await expect(fullMirroredCard).toBeHidden();

      const pageFallbacks = await page.evaluate(
        () => (window as unknown as { __observedNotifications: { pageFallbackCount: () => number } }).__observedNotifications.pageFallbackCount(),
      );
      expect(pageFallbacks, "All notification tests should use the Service Worker registration path").toBe(0);
      await expectNoHorizontalOverflow(page);

      hubRig.assertAllHealthy();
      diagnostics.assertClean();
    });
  }
});

test.describe("requires_review approval card flow (PR #44376) — Real Service Worker notificationclick (created_at & quick Deny)", () => {
  test.describe.configure({ mode: "default" });
  test.use({ serviceWorkers: "allow" });

  for (const variant of VARIANTS) {
    test(`runs production SW notificationclick for same-ID created_at positive/negative guard and quick Deny full wire body at ${variant.label}`, async ({ page, context, hubRig }) => {
      const reusedCardV1 = {
        id: "ix_reused_occurrence",
        machine_id: MACHINE.id,
        session_id: REUSED_AGENT_ID,
        session_title: "Reused ID check",
        kind: "permission",
        tool_name: "read_file",
        summary: "Read older checklist occurrence",
        detachable: true,
        no_hand_back: true,
        created_at: AT_REUSED_V1,
      };
      const reusedCardV2 = {
        id: "ix_reused_occurrence",
        machine_id: MACHINE.id,
        session_id: REUSED_AGENT_ID,
        session_title: "Reused ID check",
        kind: "permission",
        tool_name: "read_file",
        summary: "Read newer checklist occurrence",
        detachable: true,
        no_hand_back: true,
        created_at: AT_REUSED_V2,
      };
      const reviewDenyCard = {
        id: "ix_review_quick_deny",
        machine_id: MACHINE.id,
        session_id: DENY_AGENT_ID,
        session_title: "Second review proposal",
        kind: "permission",
        tool_name: "persona_settings",
        decision_class: "outward",
        summary: SECOND_PROPOSAL_SUMMARY,
        no_hand_back: true,
        requires_review: true,
        created_at: AT_DENY,
      };

      let sessions = [
        makeMainSession(),
        makeAgentSession(REUSED_AGENT_ID, "Reused ID check", "working", 0),
        makeAgentSession(DENY_AGENT_ID, "Second review proposal", "working", 0),
      ];
      let interactions: Record<string, unknown>[] = [];
      const resolveCalls: Array<{ id: string; body: Record<string, unknown> }> = [];
      let prefsReads = 0;

      const hub = await hubRig.startHub({
        sessions,
        interactions,
        handleApi: ({ res, method, apiPath, body }) => {
          if (method === "GET" && apiPath.startsWith("/devices/") && apiPath.endsWith("/prefs")) {
            prefsReads += 1;
            sendJson(res, 200, { input: true, done: "long" });
            return true;
          }
          if (method === "POST" && apiPath.startsWith("/interactions/") && apiPath.endsWith("/resolve")) {
            const id = decodeURIComponent(apiPath.slice("/interactions/".length, -"/resolve".length));
            const target = interactions.find((item) => item.id === id);
            const targetCreatedAt = typeof target?.created_at === "string" ? target.created_at : AT;
            const targetSessionId = typeof target?.session_id === "string" ? target.session_id : undefined;
            const targetSessionTitle = typeof target?.session_title === "string" ? target.session_title : "Agent";
            resolveCalls.push({ id, body: (body ?? {}) as Record<string, unknown> });
            interactions = interactions.filter((item) => item.id !== id);
            hub.setInteractions(interactions);
            if (targetSessionId) {
              const updatedSession = makeAgentSession(targetSessionId, targetSessionTitle, "working", 0);
              sessions = sessions.map((row) => (row.session_id === targetSessionId ? updatedSession : row));
              hub.setSessions(sessions);
              sendJson(res, 200, { ok: true });
              hub.broadcast({ type: "interaction_resolved", id, created_at: targetCreatedAt });
              hub.broadcast({ type: "session", session: updatedSession });
              return true;
            }
            sendJson(res, 200, { ok: true });
            hub.broadcast({ type: "interaction_resolved", id, created_at: targetCreatedAt });
            return true;
          }
          return false;
        },
      });

      const diagnostics = attachDiagnostics(page, hub.baseURL);

      await preparePage(page, variant, {
        "persona.systemNotify": "1",
        "persona.systemNotifyAlways": "1",
        "persona.confirmOutwardActions": "0",
      });
      await installNotificationObserver(page);

      await gotoApp(page, hub, "/", variant.theme);
      await hub.waitForOnline();
      const sw = await waitForControllingServiceWorker(page, context);

      // Ensure attention-signals-runtime has loaded, synced prefs, and consumed EVERY initial working session before pushing cards.
      await expect.poll(() => prefsReads, { timeout: WAIT_TIMEOUT_MS }).toBeGreaterThanOrEqual(1);
      await expect
        .poll(() => page.evaluate(() => localStorage.getItem("persona.notifyPrefs") !== null), { timeout: WAIT_TIMEOUT_MS })
        .toBe(true);

      const runningTrayBtn = page.locator('[data-tray-entry="running"]');
      await expect(runningTrayBtn).toBeVisible();
      if ((await runningTrayBtn.getAttribute("aria-expanded")) !== "true") {
        await runningTrayBtn.click();
      }
      for (const sid of [REUSED_AGENT_ID, DENY_AGENT_ID]) {
        await expect(page.locator(`[data-running-agent="${MACHINE.id}/${sid}"]`)).toBeVisible();
      }
      await runningTrayBtn.click();
      await waitNextPaint(page);

      const pushWaitingCard = (agentId: string, title: string, card: Record<string, unknown>) => {
        interactions = [...interactions.filter((item) => item.id !== card.id), card];
        const nextSession = makeAgentSession(agentId, title, "needs_you", 1);
        sessions = sessions.map((row) => (row.session_id === agentId ? nextSession : row));
        hub.setInteractions(interactions);
        hub.setSessions(sessions);
        hub.broadcast({ type: "interaction", interaction: card });
        hub.broadcast({ type: "session", session: nextSession });
      };

      const withdrawCardToWorking = (agentId: string, title: string, id: string, createdAt: string) => {
        interactions = interactions.filter((item) => item.id !== id);
        const nextSession = makeAgentSession(agentId, title, "working", 0);
        sessions = sessions.map((row) => (row.session_id === agentId ? nextSession : row));
        hub.setInteractions(interactions);
        hub.setSessions(sessions);
        hub.broadcast({ type: "interaction_resolved", id, created_at: createdAt });
        hub.broadcast({ type: "session", session: nextSession });
      };

      const waitForRuntimeReadyAfterReload = async (prevPrefsReads: number, prevEpoch: number) => {
        await page.waitForLoadState("load");
        await hub.waitForOnline(prevEpoch);
        await expect.poll(() => prefsReads, { timeout: WAIT_TIMEOUT_MS }).toBeGreaterThan(prevPrefsReads);
        await waitForControllingServiceWorker(page, context);
        await waitNextPaint(page);
      };

      // 1) Same-ID, different created_at positive & negative control using ONLY verbatim captured notification.data.
      pushWaitingCard(REUSED_AGENT_ID, "Reused ID check", reusedCardV1);
      let reusedNoteV1: CapturedNotification | undefined;
      await expect
        .poll(async () => {
          reusedNoteV1 = (await readCapturedNotifications(page)).find(
            (n) => n.data?.ix === reusedCardV1.id && n.data?.created_at === AT_REUSED_V1,
          );
          return reusedNoteV1?.data?.created_at;
        }, { timeout: WAIT_TIMEOUT_MS })
        .toBe(AT_REUSED_V1);

      // Withdraw V1 so the session returns to working (clearing notification claim) and push V2 with the SAME ID and a newer created_at.
      withdrawCardToWorking(REUSED_AGENT_ID, "Reused ID check", reusedCardV1.id, AT_REUSED_V1);
      await waitNextPaint(page);
      pushWaitingCard(REUSED_AGENT_ID, "Reused ID check", reusedCardV2);
      let reusedNoteV2: CapturedNotification | undefined;
      await expect
        .poll(async () => {
          reusedNoteV2 = (await readCapturedNotifications(page)).find(
            (n) => n.data?.ix === reusedCardV2.id && n.data?.created_at === AT_REUSED_V2,
          );
          return reusedNoteV2?.data?.created_at;
        }, { timeout: WAIT_TIMEOUT_MS })
        .toBe(AT_REUSED_V2);

      // Confirm the page holds the newer V2 occurrence before dispatching the stale V1 notification click.
      await assertPageHoldsNeedsRow(page, "Reused ID check", reusedCardV2.summary);

      // Negative control: clicking "allow" on V1's real notification data MUST get an explicit false ack before the deadline
      // (not a timeout), write 0 resolves, and let SW open the review page showing V2.
      const prefsBeforeStaleTs = prefsReads;
      const epochBeforeStaleTs = hub.onlineEpoch();
      const staleTsClick = await dispatchRealSwNotificationClick(sw, reusedNoteV1!.data, "allow");
      expect(staleTsClick.closed).toBe(true);
      expect(staleTsClick.handovers).toHaveLength(1);
      expect(staleTsClick.handovers[0]).toMatchObject({
        message: { type: "persona.notification", action: "allow", ix: reusedCardV1.id, created_at: AT_REUSED_V1 },
        replied: true,
        accepted: false,
        repliedBeforeDeadline: true,
      });
      await expect(page).toHaveURL(new RegExp(`/s/${MACHINE.id}/${REUSED_AGENT_ID}\\?view=chat$`));
      await waitForRuntimeReadyAfterReload(prefsBeforeStaleTs, epochBeforeStaleTs);
      const reusedCardLocator = page.locator(`[data-card="${reusedCardV2.id}"]`);
      await expect(reusedCardLocator).toBeVisible();
      await expect(reusedCardLocator).toContainText(reusedCardV2.summary);
      await expect(reusedCardLocator.locator('[data-permission-action="allow"]')).toBeVisible();
      expect(resolveCalls).toEqual([]);

      // Positive control: clicking "allow" on V2's real notification data gets an explicit true ack before deadline and resolves { allow: true }.
      const freshTsClick = await dispatchRealSwNotificationClick(sw, reusedNoteV2!.data, "allow");
      expect(freshTsClick.closed).toBe(true);
      expect(freshTsClick.handovers).toHaveLength(1);
      expect(freshTsClick.handovers[0]).toMatchObject({
        message: { type: "persona.notification", action: "allow", ix: reusedCardV2.id, created_at: AT_REUSED_V2 },
        replied: true,
        accepted: true,
        repliedBeforeDeadline: true,
      });
      await expect.poll(() => resolveCalls).toEqual([{ id: reusedCardV2.id, body: { allow: true } }]);
      await expect(reusedCardLocator).toBeHidden();

      // 2) Quick notification Deny on a requires_review card remains allowed and sends the exact full wire payload.
      pushWaitingCard(DENY_AGENT_ID, "Second review proposal", reviewDenyCard);
      let denyNote: CapturedNotification | undefined;
      await expect
        .poll(async () => {
          denyNote = (await readCapturedNotifications(page)).find((n) => n.data?.ix === reviewDenyCard.id);
          return denyNote?.actions;
        }, { timeout: WAIT_TIMEOUT_MS })
        .toEqual([
          { action: "open", title: "Review request" },
          { action: "deny", title: "Deny" },
        ]);
      expect(denyNote?.data?.created_at).toBe(reviewDenyCard.created_at);

      const quickDenyClick = await dispatchRealSwNotificationClick(sw, denyNote!.data, "deny");
      expect(quickDenyClick.closed).toBe(true);
      expect(quickDenyClick.handovers).toHaveLength(1);
      expect(quickDenyClick.handovers[0]).toMatchObject({
        message: { type: "persona.notification", action: "deny", ix: reviewDenyCard.id, created_at: AT_DENY },
        replied: true,
        accepted: true,
        repliedBeforeDeadline: true,
      });
      await expect.poll(() => resolveCalls).toEqual([
        { id: reusedCardV2.id, body: { allow: true } },
        { id: reviewDenyCard.id, body: { allow: false, message: "The user denied this" } },
      ]);

      const pageFallbacks = await page.evaluate(
        () => (window as unknown as { __observedNotifications: { pageFallbackCount: () => number } }).__observedNotifications.pageFallbackCount(),
      );
      expect(pageFallbacks, "All notification tests should use the Service Worker registration path").toBe(0);
      await expectNoHorizontalOverflow(page);

      hubRig.assertAllHealthy();
      diagnostics.assertClean();
    });
  }
});
