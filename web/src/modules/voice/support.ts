// What the hub says about voice, kept a minute (docs/assistant/voice.md 6.3 "/info cached per group for 60 seconds"): its
// extensions and the voice extension's /info, asked again after that, after a reconnect (a new hello) and when the
// page comes back into view; the last answer stays until the new one comes, so the voice button does not blink.
// Also the model a call starts with (the use `plugin.<id>`, as iOS's VoiceModelPick and Android's resolveVoiceModel).
import { useSyncExternalStore } from "react";
import { api, ApiError, credentialOwner, enc, onCredentialChange, subscribeCredentialOwner } from "../../lib/api";
import { listOf, extRoot } from "../../lib/extension-api";
import type { HubExtension } from "../../lib/extensions";
import { itemHeaders, onDefaultManager, ownedSub } from "../../lib/manager-choice";
import { onHubEvent } from "../../lib/store";
import { pickVoice, readInfo, type VoiceInfoState } from "./availability";
import type { ModelPick } from "./conversation";

export interface VoiceProbe {
  extensions?: readonly HubExtension[];
  info?: VoiceInfoState;
}

export const PROBE_TTL = 60_000;

let probe: VoiceProbe = {};
let askedAt = 0;
let activeGen: number | null = null;
let activeController: AbortController | null = null;
let probeGeneration = 0;
let hello: { public_url?: unknown; endpoints?: unknown } = {};
const listeners = new Set<() => void>();

function publish(next: VoiceProbe) {
  if (JSON.stringify(next) === JSON.stringify(probe)) return;
  probe = next;
  listeners.forEach((l) => l());
}

function invalidateProbe(clearState = false) {
  probeGeneration++;
  askedAt = 0;
  activeGen = null;
  activeController?.abort();
  activeController = null;
  if (clearState) {
    hello = {};
    publish({});
  }
}

onHubEvent("hello", (msg) => {
  hello = { public_url: msg.public_url, endpoints: msg.endpoints };
  invalidateProbe(false); // a new connection (a hub restart, an upgrade): abort stale probe and ask again
  if (listeners.size) void refreshVoice();
});
onDefaultManager(() => {
  invalidateProbe(false);
  if (listeners.size) void refreshVoice();
});
const onCredentialSwitch = () => {
  invalidateProbe(true);
  if (listeners.size) void refreshVoice();
};
if (typeof window !== "undefined") subscribeCredentialOwner(onCredentialSwitch);
else onCredentialChange(onCredentialSwitch);
if (typeof document !== "undefined") {
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "visible") askedAt = 0;
  });
}

/** The hub's last hello's addresses (for the HTTPS offer). */
export function helloAddresses() {
  return hello;
}

/** Asks the hub unless its answer is younger than a minute (a failed /info is asked again at once next time). */
export async function refreshVoice(now = Date.now()): Promise<void> {
  const gen = probeGeneration;
  if (activeGen === gen) return;
  if (probe.extensions && now - askedAt < PROBE_TTL && probe.info?.kind !== "failed") return;
  activeController?.abort();
  const ac = new AbortController();
  const owner = credentialOwner();
  activeGen = gen;
  activeController = ac;
  const isCurrent = () =>
    gen === probeGeneration && !ac.signal.aborted && credentialOwner() === owner;
  try {
    let extensions: HubExtension[];
    try {
      extensions = listOf(
        await api<{ extensions?: HubExtension[] }>(extRoot(), {
          signal: ac.signal,
          dedupe: false,
        }),
      );
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) extensions = [];
      else return;
    }
    if (!isCurrent()) return;
    const voice = pickVoice(extensions);
    const info = voice ? await askInfo(voice.id, voice.manager, ac.signal) : undefined;
    if (!isCurrent()) return;
    askedAt = Date.now();
    publish({ extensions, info });
  } finally {
    if (activeController === ac) {
      activeController = null;
      if (activeGen === gen) activeGen = null;
    }
  }
}

/** For tests: clear cached voice probe state so each test starts fresh. */
export function resetVoiceProbe() {
  probeGeneration++;
  activeController?.abort();
  activeController = null;
  activeGen = null;
  probe = {};
  askedAt = 0;
  hello = {};
}

async function askInfo(id: string, manager?: string, signal?: AbortSignal): Promise<VoiceInfoState> {
  try {
    return {
      kind: "info",
      info: readInfo(
        await api<unknown>(`${extRoot()}/${encodeURIComponent(id)}/info`, {
          headers: itemHeaders(manager),
          signal,
          dedupe: false,
        }),
      ),
    };
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return { kind: "missing" };
    if (e instanceof ApiError && e.status === 403) return { kind: "forbidden" };
    return { kind: "failed" };
  }
}

/** What the hub said last; asks again when it is old. */
export function useVoiceProbe(): VoiceProbe {
  const p = useSyncExternalStore(subscribe, () => probe, () => probe);
  return p;
}

function subscribe(l: () => void) {
  listeners.add(l);
  void refreshVoice();
  return () => {
    listeners.delete(l);
  };
}

/** The use's status for a usable model nobody has tried yet: not a problem. Matched against what the hub sends. */
const UNVERIFIED = "未验证"; // i18n-ignore: the hub's own status word, compared, never shown

/**
 * The model to send: no configuration (an older hub) or none chosen takes the extension's default; a use whose status
 * says it is not usable stops the call; so does a chosen model the extension no longer lists (only when it lists any).
 */
export function pickModel(choice: { model?: string; status?: string } | null, models: { models?: { id: string }[] } | null): ModelPick {
  if (!choice) return { ok: true };
  const status = choice.status?.trim();
  if (status && status !== UNVERIFIED) return { ok: false, why: status };
  const model = choice.model?.trim();
  if (!model) return { ok: true };
  const listed = models?.models ?? [];
  if (listed.length && !listed.some((m) => m.id === model)) return { ok: false, why: model };
  return { ok: true, model };
}

/** The use `plugin.<id>` and the extension's models, as the call starts. A request that fails here does not stop it
 *  (the extension's default applies, and the socket will say what is wrong). */
export async function resolveModel(extensionID: string, manager?: string): Promise<ModelPick> {
  const headers = itemHeaders(manager);
  const [choice, models] = await Promise.all([
    // The request itself, not model-config's helper: keep lib/model-config off the first screen (FIRST_SCREEN_BUDGET).
    api<{ purpose?: { effective?: { model?: string }; status?: string } }>(`/model-config/purposes/${enc(`plugin.${extensionID}`)}`, { headers })
      .then((r) => ({ model: r.purpose?.effective?.model, status: r.purpose?.status }), () => null),
    api<{ models?: { id: string }[] }>(`${extRoot()}/${encodeURIComponent(extensionID)}/models`, { headers }).catch(() => null),
  ]);
  return pickModel(choice, models);
}

/** The voices of `model` (none: the extension's default). */
export async function listVoices(extensionID: string, model?: string, manager?: string): Promise<{ voices: { id: string; name?: string }[]; default?: string }> {
  try {
    const r = await api<{ voices?: { id: string; name?: string }[]; default?: string }>(
      `${extRoot()}/${encodeURIComponent(extensionID)}/voices?model=${encodeURIComponent(model ?? "")}`,
      { headers: itemHeaders(manager) },
    );
    return { voices: Array.isArray(r.voices) ? r.voices.filter((v) => v && typeof v.id === "string") : [], default: r.default };
  } catch {
    return { voices: [] };
  }
}

const VOICE_KEY = "persona.voice.timbre.";

/** The voice picked in this browser for an extension. */
export function chosenVoice(extensionID: string, manager?: string): string | undefined {
  try {
    return localStorage.getItem(VOICE_KEY + ownedSub(extensionID, manager)) || undefined;
  } catch {
    return undefined;
  }
}

export function chooseVoice(extensionID: string, voice: string | undefined, manager?: string) {
  try {
    const key = VOICE_KEY + ownedSub(extensionID, manager);
    if (voice) localStorage.setItem(key, voice);
    else localStorage.removeItem(key);
  } catch {
    // private mode: the call still uses it, it is just not remembered
  }
}
