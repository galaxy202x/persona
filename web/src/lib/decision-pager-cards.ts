// The cards whose decision dock this browser has shown, and where the pager stands in a run. Only the pager
// (views/assistant/DecisionPager.tsx, decision-dock.tsx) reads them, so they load with it, after the first screen;
// lib/decision-pager.ts keeps what the chat and the sidebar read.

// Cards whose dock was actually shown in this browser, newest first. Re-entering a conversation keeps a run whose
// keys are all here folded instead of popping it open again. This is presentation memory, never decision state.
export const DECISION_SHOWN_STORAGE_KEY = "persona.decisionShown.v1";
export const DECISION_SHOWN_LIMIT = 200;

type ShownDecision = { conversation: string; key: string };

function decisionStorage(): Storage | null {
  try {
    return typeof localStorage === "undefined" ? null : localStorage;
  } catch {
    return null;
  }
}

function shownEntries(store?: Storage): ShownDecision[] {
  try {
    const raw = (store ?? decisionStorage())?.getItem(DECISION_SHOWN_STORAGE_KEY);
    if (!raw) return [];
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed.flatMap((entry) => {
      if (!entry || typeof entry !== "object") return [];
      const { conversation, key } = entry as Record<string, unknown>;
      return typeof conversation === "string" && conversation && typeof key === "string" && key
        ? [{ conversation, key }]
        : [];
    });
  } catch {
    return [];
  }
}

export function shownDecisionKeys(conversation: string, store?: Storage): ReadonlySet<string> {
  if (!conversation) return new Set();
  return new Set(shownEntries(store).filter((entry) => entry.conversation === conversation).map((entry) => entry.key));
}

export function rememberDecisionShown(conversation: string, key: string, store?: Storage): void {
  if (!conversation || !key) return;
  const target = store ?? decisionStorage();
  if (!target) return;
  const entries = shownEntries(target);
  const next = [{ conversation, key },
    ...entries.filter((entry) => entry.conversation !== conversation || entry.key !== key)].slice(0, DECISION_SHOWN_LIMIT);
  try {
    target.setItem(DECISION_SHOWN_STORAGE_KEY, JSON.stringify(next));
  } catch {
    // Private mode, a full quota or blocked storage only loses this convenience memory.
  }
}

export function decisionPosition(keys: readonly string[], current: string | undefined, previous: number): number {
  const stillThere = current === undefined ? -1 : keys.indexOf(current);
  return stillThere >= 0 ? stillThere : Math.min(Math.max(previous, 0), keys.length - 1);
}
