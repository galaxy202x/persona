import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { decisionKey, type DecisionCard } from "../../lib/decision-pager";
import { decisionPosition, shownDecisionKeys } from "../../lib/decision-pager-cards";
import { editorVersion, type EditorChange, type EditorDraft, type QuestionDraft } from "../chat/decision-card";

function findCardIndex(cards: readonly DecisionCard[], id: string): number {
  const exact = cards.findIndex(({ interaction }) => interaction.id === id);
  return exact >= 0 ? exact : cards.findIndex(({ interaction }) => interaction.mirror_of === id);
}

type PagerSelection = { key?: string; index: number };
type PagerFold = { key: string; reason: "manual" | "scroll"; known: ReadonlySet<string>; fromCache?: boolean };

/** On entry, show the first card this conversation has not been shown; only an entirely familiar run starts folded. */
function initialView(cards: readonly DecisionCard[], keys: readonly string[], targetId: string | undefined, focus: string | undefined, conversation: string): {
  selection: PagerSelection;
  fold?: PagerFold;
} {
  const index = targetId ? findCardIndex(cards, targetId) : -1;
  if (index >= 0) return { selection: { key: keys[index], index } };
  if (!focus && conversation && keys.length) {
    const shown = shownDecisionKeys(conversation);
    const unseen = keys.findIndex((key) => !shown.has(key));
    if (unseen >= 0) return { selection: { key: keys[unseen], index: unseen } };
    return {
      selection: { key: keys[0], index: 0 },
      fold: { key: keys[0], reason: "manual", known: new Set(keys), fromCache: true },
    };
  }
  return { selection: { index: 0 } };
}

export function useDecisionPager(cards: readonly DecisionCard[], focus?: string, onFocus?: () => void, conversation = "") {
  const keys = useMemo(() => cards.map(({ interaction }) => decisionKey(interaction)), [cards]);
  const targetId = focus?.split("\0")[0];
  const [initial] = useState(() => initialView(cards, keys, targetId, focus, conversation));
  const [selection, setSelection] = useState<PagerSelection>(initial.selection);
  const [fold, setFold] = useState<PagerFold | undefined>(initial.fold);
  const [scope, setScope] = useState(conversation);
  const drafts = useRef(new Map<string, QuestionDraft>()).current;
  const [editors, setEditors] = useState(() => new Map<string, EditorDraft>());
  const versions = useMemo(() => new Map(cards.map(({ interaction }, i) => [keys[i], editorVersion(interaction)])), [cards, keys]);
  const handledFocus = useRef(new Set<string>());
  if (scope !== conversation) {
    const next = initialView(cards, keys, targetId, focus, conversation);
    setScope(conversation);
    setSelection(next.selection);
    setFold(next.fold);
    handledFocus.current.clear();
  }
  const markHandled = (value: string | undefined) => {
    if (!value) return;
    const seen = handledFocus.current;
    if (seen.has(value)) return;
    if (seen.size >= 64) {
      const oldest = seen.values().next().value;
      if (oldest !== undefined) seen.delete(oldest);
    }
    seen.add(value);
  };
  const at = decisionPosition(keys, selection.key, selection.index);
  const rememberedIndex = Math.max(at, 0);
  const key = keys[at];
  const collapsedAt = fold ? keys.indexOf(fold.key) : -1;
  const collapsed = collapsedAt >= 0 ? fold?.reason : undefined;
  const open = useCallback(() => setFold(undefined), []);
  const collapseForScroll = useCallback(() => {
    if (key !== undefined) setFold((current) => current ?? { key, reason: "scroll", known: new Set(keys) });
  }, [key, keys]);
  useEffect(() => {
    setEditors((current) => {
      const valid = new Map([...current].filter(([id, draft]) => versions.get(id) === draft.version));
      return valid.size === current.size ? current : valid;
    });
  }, [versions]);
  const edit: EditorChange = (next, expected) => {
    if (!key || (next && versions.get(key) !== next.version)) return;
    setEditors((current) => {
      const before = current.get(key);
      if ((expected && before !== expected) || before === next) return current;
      const updated = new Map(current);
      if (next) updated.set(key, next);
      else updated.delete(key);
      return updated;
    });
  };

  useEffect(() => {
    if (selection.key !== key || selection.index !== rememberedIndex) setSelection({ key, index: rememberedIndex });
    if (collapsedAt < 0 && fold) open();
    for (const draft of drafts.keys()) if (!keys.includes(draft)) drafts.delete(draft);
  }, [collapsedAt, drafts, fold, key, keys, open, rememberedIndex, selection.index, selection.key]);

  useEffect(() => {
    if (!focus || !targetId || handledFocus.current.has(focus)) return;
    const index = findCardIndex(cards, targetId);
    if (index < 0) return;
    markHandled(focus);
    setSelection((prev) => (prev.key === keys[index] && prev.index === index ? prev : { key: keys[index], index }));
    open();
    onFocus?.();
  }, [cards, focus, keys, onFocus, open, targetId]);

  // Unlike a fold the owner chose, the initial cache fold only hides familiar cards. A new request still pops open.
  useEffect(() => {
    if (focus || fold?.fromCache !== true) return;
    const index = keys.findIndex((id) => !fold.known.has(id));
    if (index < 0) return;
    setFold(undefined);
    setSelection({ key: keys[index], index });
  }, [focus, fold, keys]);

  function go(index: number) {
    markHandled(focus);
    if (keys[index] !== undefined) setSelection({ key: keys[index], index });
  }

  function reveal(id: string) {
    const index = findCardIndex(cards, id);
    if (index < 0) return false;
    markHandled(focus);
    setSelection({ key: keys[index], index });
    open();
    return true;
  }

  return {
    at, key, card: cards[at], count: keys.length, collapsed, drafts, editor: editors.get(key), edit, go, reveal, open, collapseForScroll,
    arrived: collapsed && fold ? keys.filter((id) => !fold.known.has(id)).length : 0,
    collapse: () => {
      markHandled(focus);
      if (key !== undefined) setFold({ key, reason: "manual", known: new Set(keys) });
    },
  };
}

export type Pager = ReturnType<typeof useDecisionPager>;
