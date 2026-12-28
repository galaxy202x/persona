import type { DesktopLive, DesktopRing, DesktopHubRosterEntry, DesktopHubRosterReport, DesktopHubAssistant } from "../../spec/desktop-bridge.js";
import { EMPTY_ISLAND, ISLAND_ROWS, islandState, type IslandLiveAction, type IslandState } from "./island-model.js";
import { busy, parseLive } from "./live.js";
import type { HubAddress } from "./urls.js";

const MAX_COUNT = 1_000_000;
const urgency = { needs_you: 0, working: 1, unread: 2 };
const cleanText = (value: unknown, max = 256): string => typeof value === "string" ? value.replace(/[\u0000-\u001f\u007f]/g, "").trim().slice(0, max) : "";
const count = (value: unknown): number => typeof value === "number" && Number.isSafeInteger(value) ? Math.max(0, Math.min(MAX_COUNT, value)) : 0;

export function formatHubPrefix(label: string | undefined, text: string, maxLen: number): string {
  if (!label?.trim()) return text;
  const prefix = `[${label.trim()}] `;
  const result = (text.startsWith(prefix) ? text : prefix + text).slice(0, maxLen);
  return result.replace(/[\uD800-\uDBFF]$/, "");
}

export function deriveHubLabel(
  owner: HubAddress,
  knownLabels: ReadonlyMap<string, string>,
  allOwners: readonly HubAddress[] = [],
  primaryKey?: string,
  hubName?: string,
): string {
  const { href, host, pathname } = owner.url;
  const primaryLabel = primaryKey && knownLabels.get(primaryKey.replace(/\/$/, ""))?.trim();
  return primaryLabel || knownLabels.get(href.replace(/\/$/, ""))?.trim() || hubName?.trim() ||
    (allOwners.some(other => other.url.host === host && other.url.pathname !== pathname)
      ? host + pathname.replace(/\/$/, "") : host);
}

interface HubState {
  readonly id: number;
  label: string;
  badge: number;
  island: IslandState;
  live: DesktopLive;
  callSeq: number;
  recordingSeq: number;
  rings: Map<string, { ring: DesktopRing; seq: number }>;
  aliases: string[];
  roster?: DesktopHubRosterReport;
}

type IslandCounts = Pick<IslandState, "needsYou" | "working" | "unread">;
type IslandTarget = { hubKey: string; route: string };
type RingTarget = { hubKey: string; ringId: string };

export class MultiHubShellAggregator {
  private readonly hubs = new Map<string, HubState>();
  private islandRoutes = new Map<string, IslandTarget>();
  private ringTargets = new Map<string, RingTarget>();
  private foregroundKey: string | undefined;
  private seq = 0;

  constructor(private readonly summarizeIsland: (counts: IslandCounts) => string = counts =>
    `${counts.needsYou} · ${counts.working} · ${counts.unread}`) {}

  get multiHub(): boolean { return this.hubs.size > 1; }

  setHubLabel(key: string, label: string): void {
    const state = this.hubs.get(key);
    if (state) state.label = label;
    else this.hubs.set(key, { id: ++this.seq, label, badge: 0, island: EMPTY_ISLAND, live: parseLive(undefined), callSeq: 0, recordingSeq: 0, rings: new Map(), aliases: [key.replace(/\/+$/, "")] });
  }

  setHubAliases(key: string, aliases: readonly string[]): void {
    const hub = this.hubs.get(key); if (!hub) return;
    hub.aliases = [...new Set([key, ...aliases].map(value => cleanText(value, 2048).replace(/\/+$/, "")).filter(Boolean))];
  }

  setRoster(key: string, raw: unknown): void {
    const hub = this.hubs.get(key); if (!hub || !raw || typeof raw !== "object") return;
    const value = raw as Partial<DesktopHubRosterReport>;
    const phase = value.phase === "online" || value.phase === "connecting" || value.phase === "offline" ? value.phase : "offline";
    const assistants: DesktopHubAssistant[] = Array.isArray(value.assistants) ? value.assistants.slice(0, 64).flatMap(item => {
      if (!item || typeof item !== "object") return [];
      const a = item as Partial<DesktopHubAssistant>;
      const tone = a.tone === "green" || a.tone === "grey" || a.tone === "accent" ? a.tone : "grey";
      const id = cleanText(a.id, 128); if (!id) return [];
      return [{ id, name: cleanText(a.name, 256), isDefault: a.isDefault === true, online: a.online === true,
        ...(cleanText(a.installing, 256) ? { installing: cleanText(a.installing, 256) } : {}), statusLine: cleanText(a.statusLine, 512),
        ...(cleanText(a.host, 256) ? { host: cleanText(a.host, 256) } : {}), tone, badge: count(a.badge), ...(a.current === true ? { current: true } : {}) }];
    }) : [];
    const hubName = cleanText(value.hubName, 256);
    hub.roster = { ...(hubName ? { hubName } : {}), phase, hasRoster: value.hasRoster === true,
      ...(cleanText(value.defaultId, 128) ? { defaultId: cleanText(value.defaultId, 128) } : {}), assistants, totalBadge: count(value.totalBadge) };
  }
  clearRoster(key: string): void { const hub = this.hubs.get(key); if (hub) delete hub.roster; }
  rosterSnapshot(): readonly DesktopHubRosterEntry[] { return [...this.hubs].map(([url, hub]) => ({ url, aliases: hub.aliases, label: hub.label, ...(hub.roster ?? { phase: "offline" as const, hasRoster: false, assistants: [], totalBadge: 0 }) })); }

  labelFor(key: string): string | undefined { return this.hubs.get(key)?.label; }

  setForeground(key: string | undefined): void {
    this.foregroundKey = key && this.hubs.has(key) ? key : undefined;
  }

  removeHub(key: string): void {
    this.hubs.delete(key);
    if (this.foregroundKey === key) this.foregroundKey = undefined;
    for (const [route, target] of this.islandRoutes) if (target.hubKey === key) this.islandRoutes.delete(route);
    for (const [id, target] of this.ringTargets) if (target.hubKey === key) this.ringTargets.delete(id);
  }

  setBadge(key: string, value: number): void {
    const hub = this.hubs.get(key);
    if (hub) hub.badge = Number.isSafeInteger(value) && value >= 0 ? Math.min(value, MAX_COUNT) : 0;
  }

  resetBadge(key: string): void { this.setBadge(key, 0); }

  totalBadge(): number {
    if (!this.multiHub) return this.hubs.values().next().value?.badge ?? 0;
    return Math.min(MAX_COUNT, [...this.hubs.values()].reduce((sum, hub) => sum + (hub.roster?.totalBadge ?? hub.badge), 0));
  }

  badgeSnapshot(): Readonly<Record<string, number>> {
    const badges: Record<string, number> = {};
    for (const hub of this.hubs.values()) {
      const badge = hub.roster?.totalBadge ?? hub.badge;
      if (badge > 0) for (const alias of hub.aliases) badges[alias] = Math.min(MAX_COUNT, Math.max(1, badge));
    }
    return badges;
  }

  setIsland(key: string, value: unknown): void {
    const hub = this.hubs.get(key);
    const state = islandState(value);
    if (hub && state) hub.island = state;
  }

  islandSnapshot(): IslandState {
    const hubs = [...this.hubs];
    const ranked = hubs.flatMap(([hubKey, hub]) => hub.island.rows.map(row => ({ hubKey, hub, row })));
    if (this.multiHub) ranked.sort((a, b) => urgency[a.row.state] - urgency[b.row.state] ||
      Number(b.hubKey === this.foregroundKey) - Number(a.hubKey === this.foregroundKey));
    const selected = ranked.slice(0, ISLAND_ROWS);
    const reserved = new Set(selected.map(({ row }) => row.route));
    this.islandRoutes = new Map();
    const rows = selected.map(({ hubKey, hub, row }) => {
      let route = row.route;
      if (selected.some(other => other.row.route === route && other.hubKey !== hubKey)) {
        const separator = route.includes("?") ? "&" : "?";
        let suffix = 0;
        do { route = `${row.route}${separator}_persona_hub=${hub.id}-${suffix++}`; }
        while (reserved.has(route));
        reserved.add(route);
      }
      this.islandRoutes.set(route, { hubKey, route: row.route });
      return this.multiHub ? { ...row, route, title: formatHubPrefix(hub.label, row.title, 200) } : row;
    });
    if (!this.multiHub) return hubs[0]?.[1].island ?? EMPTY_ISLAND;
    const sum = (field: "needsYou" | "working" | "unread") =>
      Math.min(MAX_COUNT, hubs.reduce((total, [, hub]) => total + hub.island[field], 0));
    const counts = { needsYou: sum("needsYou"), working: sum("working"), unread: sum("unread") };
    return { ...counts, rows, summary: this.summarizeIsland(counts) };
  }

  resolveIslandRoute(route: string): IslandTarget | undefined { return this.islandRoutes.get(route); }

  hubBusy(key: string): boolean {
    const hub = this.hubs.get(key);
    return hub !== undefined && busy(hub.live);
  }

  setLive(key: string, value: unknown): void {
    const hub = this.hubs.get(key);
    if (!hub) return;
    const next = parseLive(value);
    if (next.call) hub.callSeq = ++this.seq;
    if (next.recording) hub.recordingSeq = ++this.seq;
    hub.live = next;
  }

  liveSnapshot(): DesktopLive & { callOwnerKey?: string; recordingOwnerKey?: string } {
    const hubs = [...this.hubs];
    const foreground = this.foregroundKey === undefined ? undefined : this.hubs.get(this.foregroundKey);
    const latest = (kind: "call" | "recording", seq: "callSeq" | "recordingSeq") =>
      hubs.filter(([, hub]) => hub.live[kind]).sort((a, b) =>
        Number(b[0] === this.foregroundKey) - Number(a[0] === this.foregroundKey) || b[1][seq] - a[1][seq])[0];
    const callOwner = latest("call", "callSeq");
    const recordingOwner = latest("recording", "recordingSeq");
    const call = callOwner?.[1].live.call, recording = recordingOwner?.[1].live.recording;
    return {
      offers: foreground?.live.offers ?? parseLive(undefined).offers,
      ...(call && callOwner ? { call: { ...call, name: formatHubPrefix(this.multiHub ? callOwner[1].label : undefined, call.name, 80) }, callOwnerKey: callOwner[0] } : {}),
      ...(recording && recordingOwner ? { recording: { ...recording, name: formatHubPrefix(this.multiHub ? recordingOwner[1].label : undefined, recording.name, 80) }, recordingOwnerKey: recordingOwner[0] } : {}),
    };
  }

  liveActionTarget(action: IslandLiveAction | "call" | "start-meeting", target?: string): string | undefined {
    const { callOwnerKey, recordingOwnerKey } = this.liveSnapshot();
    switch (action) {
      case "mute": case "unmute": case "hang-up": return callOwnerKey;
      case "pause-recording": case "resume-recording": case "stop-recording": return recordingOwnerKey;
      case "call": case "start-meeting": return this.foregroundKey;
      case "open":
        if (target === "ring") return this.orderedRings().at(-1)?.hubKey;
        if (target === "call") return callOwnerKey;
        if (target === "recording") return recordingOwnerKey;
        return this.orderedRings().at(-1)?.hubKey ?? callOwnerKey ?? recordingOwnerKey ?? this.foregroundKey;
      case "answer": case "decline": return undefined;
    }
  }

  setRings(key: string, rings: readonly DesktopRing[]): void {
    const hub = this.hubs.get(key);
    if (!hub) return;
    hub.rings = new Map(rings.map(ring => [ring.id, { ring, seq: hub.rings.get(ring.id)?.seq ?? ++this.seq }]));
  }

  private orderedRings() {
    return [...this.hubs].flatMap(([hubKey, hub]) =>
      [...hub.rings.values()].map(entry => ({ ...entry, hubKey, label: hub.label }))).sort((a, b) => a.seq - b.seq);
  }

  ringsSnapshot(): readonly DesktopRing[] {
    this.ringTargets = new Map();
    return this.orderedRings().map(({ ring, seq, hubKey, label }) => {
      const id = this.multiHub ? `ring-${seq}` : ring.id;
      this.ringTargets.set(id, { hubKey, ringId: ring.id });
      return { ...ring, id, title: formatHubPrefix(this.multiHub ? label : undefined, ring.title, 200) };
    });
  }

  resolveRingTarget(id: string): RingTarget | undefined {
    const target = this.ringTargets.get(id);
    return target && this.hubs.get(target.hubKey)?.rings.has(target.ringId) ? target : undefined;
  }
}
