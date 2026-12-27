// How this browser reaches a computer, in words: for the pages about computers, which load after the first screen.
import { t } from "../i18n";
import { hubCount } from "./mesh";
import type { Machine } from "./types";

const VIA: Record<string, string> = { local: t("lib-mesh.via_local"), ssh: "SSH", tailcat: "Tailcat", link: t("lib-mesh.via_link"), peer: t("lib-mesh.via_peer") };

/** How the hub reaches a computer: "via link · 1 hop · 24 ms" (only when hubs are worth naming). */
export function routeText(machine: Machine | undefined, machines: Machine[]): string {
  if (!machine?.route || hubCount(machines) < 2) return "";
  const r = machine.route;
  return [VIA[r.via] ?? r.via, r.hops > 0 ? t("lib-mesh.hops", { count: r.hops }) : "", r.rtt_ms !== undefined ? `${r.rtt_ms} ms` : ""].filter(Boolean).join(" · ");
}
