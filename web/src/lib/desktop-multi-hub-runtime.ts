// Loaded only in the desktop shell. This projection keeps the browser implementation out of the first screen bundle.
import { useEffect, useMemo, useRef } from "react";
import type { DesktopHubRosterReport, DesktopKnownHubEntry } from "../../../spec/desktop-bridge";
import { connPhase } from "./connection";
import { chooseManager, shownManager, useShownManager } from "./manager-choice";
import { managerHostName, switcherLine, switcherManagers, switcherShowsSeveral, statusLine, useRoster } from "./managers";
import { personaConversationCards, useManagerBadges } from "./manager-attention";
import { refreshReadiness } from "./readiness";
import { navigate, useRoute, type Route } from "./router";
import { routeAfterSwitch } from "./persona-nav";
import { switchAssistant } from "../views/AssistantSwitcher";
import { directoryVisibleCards, useAgentSessions, useCounts } from "./sessions";
import { useStore } from "./store";
import type { AgentMutes } from "./agent-groups";
import { loadHubs, loadRemoved, onHubsChange } from "./hubs";

function knownHubEntries(): DesktopKnownHubEntry[] {
  return [
    ...loadHubs(),
    ...loadRemoved().map(({ url, at }) => ({ removed: url, at })),
  ];
}

function phaseOf(value: ReturnType<typeof connPhase>): "online" | "connecting" | "offline" {
  return value === "online" ? "online" : value === "connecting" || value === "restarting" ? "connecting" : "offline";
}

export function DesktopMultiHubRuntime({ route }: { route?: Route }): null {
  const bridge = window.personaDesktop;
  const roster = useRoster();
  const rosterRef = useRef(roster);
  rosterRef.current = roster;
  const current = useShownManager();
  const several = switcherShowsSeveral(roster);
  const multiBadges = useManagerBadges();
  const counts = useCounts();
  const sessions = useAgentSessions();
  const interactions = useStore((s) => directoryVisibleCards(s.interactions));
  const mutes = useStore((s) => s.mutes) as AgentMutes;
  const machines = useStore((s) => s.machines);
  const conn = useStore((s) => s.conn);
  const link = useStore((s) => s.link);
  const hubName = useStore((s) => s.hubName);
  const currentRoute = useRoute();
  const routeRef = useRef(route ?? currentRoute);
  routeRef.current = route ?? currentRoute;

  const report = useMemo<DesktopHubRosterReport>(() => {
    const managerCounts = roster
      ? (several ? multiBadges : (() => {
          const persona = personaConversationCards(roster, sessions, interactions, mutes);
          return Object.fromEntries(switcherManagers(roster).map((m) => [m.id, Math.max(0, counts.badge) + (persona[m.id] ?? 0) + Math.max(0, m.inbox_needs_you ?? 0)]));
        })())
      : {};
    const assistants = roster ? [...switcherManagers(roster), ...roster.managers.filter((m) => m.installing)] : [];
    return {
      ...(hubName ? { hubName } : {}),
      phase: phaseOf(connPhase(conn, link)),
      hasRoster: Boolean(roster),
      ...(roster?.default ? { defaultId: roster.default } : {}),
      assistants: assistants.map((m) => ({
        id: m.id,
        name: m.name,
        isDefault: m.id === roster?.default,
        online: m.online,
        ...(m.installing ? { installing: m.installing } : {}),
        statusLine: switcherLine(m, Date.now(), managerHostName(m, machines)),
        ...(m.host ? { host: m.host } : {}),
        tone: statusLine(m).tone,
        badge: Math.max(0, managerCounts[m.id] ?? 0),
        ...(m.id === current ? { current: true } : {}),
      })),
      totalBadge: roster ? Object.values(managerCounts).reduce((sum, value) => sum + Math.max(0, value), 0) : Math.max(0, counts.badge),
    };
  }, [roster, several, multiBadges, counts, sessions, interactions, mutes, machines, conn, link, current, hubName]);
  const reportJSON = JSON.stringify(report);
  const sent = useRef("");
  useEffect(() => {
    if (!bridge?.setHubRoster || sent.current === reportJSON) return;
    sent.current = reportJSON;
    bridge.setHubRoster(report);
  }, [bridge, report, reportJSON]);

  useEffect(() => {
    if (!bridge?.syncKnownHubs) return;
    const sync = () => bridge.syncKnownHubs?.(knownHubEntries());
    sync();
    const unsubscribe = onHubsChange(sync);
    const storage = (event: StorageEvent) => {
      if (event.key === null || event.key === "persona.hubs" || event.key === "persona.hubs.removed") sync();
    };
    window.addEventListener("storage", storage);
    return () => { unsubscribe(); window.removeEventListener("storage", storage); };
  }, [bridge]);

  useEffect(() => {
    if (!bridge?.onSelectManager) return;
    return bridge.onSelectManager((managerId: string) => {
      if (managerId === shownManager()) return;
      const currentRoster = rosterRef.current;
      const manager = currentRoster && switcherManagers(currentRoster).find((m) => m.id === managerId);
      if (manager) { switchAssistant(manager, routeRef.current); return; }
      chooseManager(managerId);
      const target = routeRef.current ? routeAfterSwitch(routeRef.current) : null;
      if (target) navigate(target);
      void refreshReadiness({ force: true });
    });
  }, [bridge]);

  useEffect(() => () => {
    sent.current = "";
    bridge?.setHubRoster?.({ phase: "offline", hasRoster: false, assistants: [], totalBadge: 0 });
  }, [bridge]);
  return null;
}
