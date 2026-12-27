// A call's length, kind and server in words: for the cards and panels that load after the first screen.
import { isPersonaMcpServer } from "./persona-tool-call";
import { toolDisplayName } from "./turns";

/** 1:05, 12:00:03 */
export function formatDuration(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds)); // down, as players show it (2.5 s is 0:02)
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const pad = (n: number) => String(n).padStart(2, "0");
  return h ? `${h}:${pad(m)}:${pad(s % 60)}` : `${m}:${pad(s % 60)}`;
}

/** The MCP server's name as shown: Persona's own server keeps its old id `persona` (allow lists and hooks match it). */
export function mcpServerLabel(server: string): string {
  const s = server.replace(/^plugin_/, "");
  return isPersonaMcpServer(server) ? "Persona" : s;
}

/** The tool a card asks about, for its title: the manager's name for its own tools when it gave one (tool_title). */
export function cardToolName(ix: { tool_name?: string; tool_title?: string }): string {
  return ix.tool_title || toolDisplayName(ix.tool_name);
}
