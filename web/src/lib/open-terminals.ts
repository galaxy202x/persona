// Which terminal is which, and which ones stay open: for the terminal pages, which load after the first screen.
import { KEEP_PER_MACHINE, type PanesResponse, type TermSpace, type OpenTerminal } from "./terminals";

/** The engine a computer's "New terminal" opens in when it has no workspace to put one in: the first host that opens
 *  tabs, where the node opens a new workspace in the home folder (`{kind, cwd: "~"}`). */
export function homeShellHost(resp?: PanesResponse): string | undefined {
  return resp?.hosts.find((h) => h.new_tab)?.kind;
}

/** The pane's title and owning workspace label for a compact terminal header breadcrumb. */
export function paneHeaderInfo(spaces: readonly TermSpace[], id: string): { title: string; workspace: string } {
  for (const sp of spaces)
    for (const t of sp.tabs) {
      const p = t.panes.find((x) => x.id === id);
      if (p) {
        const title = t.panes.length > 1 && t.label && t.label !== p.title && t.label !== sp.label ? `${t.label} · ${p.title}` : p.title || t.label;
        return { title, workspace: sp.label };
      }
    }
  return { title: "", workspace: "" };
}

export const sameTerminal = (a: OpenTerminal | undefined, b: OpenTerminal | undefined) => Boolean(a && b && a.mid === b.mid && a.id === b.id);

/** `open` goes first; of each machine only the most recent `keep` stay (the rest are closed, which gives the pane back). */
export function keepRecent(list: readonly OpenTerminal[], open: OpenTerminal, keep = KEEP_PER_MACHINE): OpenTerminal[] {
  const out: OpenTerminal[] = [open];
  const per = new Map<string, number>([[open.mid, 1]]);
  for (const t of list) {
    if (sameTerminal(t, open)) continue;
    const n = per.get(t.mid) ?? 0;
    if (n >= keep) continue;
    per.set(t.mid, n + 1);
    out.push(t);
  }
  return out;
}

/** The page went to the background: only what is on screen stays open. */
export function keepOnlyShown(list: readonly OpenTerminal[], shown: OpenTerminal | undefined): OpenTerminal[] {
  return list.filter((t) => sameTerminal(t, shown));
}
