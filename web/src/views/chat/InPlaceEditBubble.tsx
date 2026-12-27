// In-place user message bubble editor (#18238).
// Loaded lazily off the first screen on Edit / ↑ / Esc Esc so FIRST_SCREEN_BUDGET adds zero bytes.
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { useComposition } from "../../lib/ime";
import { hasFinePointer } from "../../lib/viewport";
import { Button, Spinner } from "../../ui/atoms";
import { QuoteStack } from "./Quote";

const EDITOR_MAX_HEIGHT = 260;

export interface InPlaceEditBubbleProps {
  mid: string;
  sid: string;
  initialText: string;
  quotes?: string[];
  assistant?: boolean;
  hasImages?: boolean;
  turnsAfter: number;
  backgroundTurnsAfter: number;
  submitting: boolean;
  error?: string;
  branchChanged?: boolean;
  onSubmit: (nextText: string) => void;
  onCancel: () => void;
  onClearError?: () => void;
}

/** Replaces the user message bubble in place with an inline editor, leaving the bottom composer draft untouched. */
export function InPlaceEditBubble({
  mid,
  sid,
  initialText,
  quotes,
  assistant,
  hasImages,
  turnsAfter,
  backgroundTurnsAfter,
  submitting,
  error,
  branchChanged,
  onSubmit,
  onCancel,
  onClearError,
}: InPlaceEditBubbleProps) {
  const [value, setValue] = useState(initialText);
  const inputRef = useRef<HTMLTextAreaElement>(null);
  const ime = useComposition();
  // The value the box was last sized for, and its element: growing text is measured without collapsing.
  const sizedFor = useRef({ value: initialText, el: null as HTMLTextAreaElement | null });

  useEffect(() => {
    const el = inputRef.current;
    if (!el || submitting) return;
    el.focus({ preventScroll: true });
    const end = el.value.length;
    el.setSelectionRange(end, end);
  }, [submitting]);

  useLayoutEffect(() => {
    const el = inputRef.current;
    if (!el) return;
    const was = sizedFor.current;
    // While an IME composition is open, never collapse the box: the composition text already drives scrollHeight, and
    // the chat scroll clamps when the box shrinks for the measuring layout (#42536). Composition end remeasures below.
    if (ime.tracker.current.active) {
      sizedFor.current = { value, el };
      const h = el.scrollHeight;
      if (h > el.clientHeight) el.style.height = `${Math.min(h, EDITOR_MAX_HEIGHT)}px`;
      return;
    }
    // Only text appended at the end can only grow the box, so it is measured without collapsing. Equal-length
    // replacements can change wrapping (e.g. wide CJK glyphs to narrow Latin ones) and must take the full measure.
    const appending = was.el === el && value.length > was.value.length && value.startsWith(was.value);
    if (appending) {
      sizedFor.current = { value, el };
      const h = el.scrollHeight;
      if (h > el.clientHeight) el.style.height = `${Math.min(h, EDITOR_MAX_HEIGHT)}px`;
      return;
    }
    // Any other change needs the collapse to read the true content height. Hold the card's height meanwhile so the
    // chat scroll offset is not clamped during the one measuring layout, and put the box's own scroll offset back.
    const card = el.parentElement;
    const heldHeight = card?.getBoundingClientRect().height ?? 0;
    const heldMinHeight = card?.style.minHeight ?? "";
    const boxScrollTop = el.scrollTop;
    if (card && heldHeight > 0) card.style.minHeight = `${heldHeight}px`;
    el.style.height = "auto";
    const nextHeight = Math.min(el.scrollHeight, EDITOR_MAX_HEIGHT);
    el.style.height = `${nextHeight}px`;
    if (boxScrollTop) el.scrollTop = boxScrollTop;
    if (card) card.style.minHeight = heldMinHeight;
    sizedFor.current = { value, el };
  }, [value, submitting, ime.composing]);

  const trimmed = value.trim();
  const canSubmit = !submitting && trimmed.length > 0 && value !== initialText;

  const baseNotice = assistant
    ? turnsAfter > 0
      ? t("chat-rewind-edit.notice_assistant_turns", { count: turnsAfter })
      : t("chat-rewind-edit.notice_assistant_tail")
    : turnsAfter > 0
      ? t("chat-rewind-edit.notice_agent_turns", { count: turnsAfter })
      : t("chat-rewind-edit.notice_agent_tail");

  const extraNotes = [
    backgroundTurnsAfter > 0 ? t("chat-rewind-edit.notice_background", { count: backgroundTurnsAfter }) : "",
    hasImages ? t("chat-rewind-edit.notice_images_kept") : "",
  ].filter(Boolean);

  if (submitting) {
    return (
      <div data-in-place-edit="submitting" className="flex w-full max-w-[min(100%,488px)] flex-col items-end gap-1.5">
        <div className="flex max-w-full flex-col gap-1.5 rounded-[12px] bg-user-bubble px-4 py-2.5 text-ink opacity-80">
          {quotes && quotes.length > 0 && <QuoteStack blocks={quotes} mid={mid} sid={sid} />}
          <div className="text-[length:var(--chat-body)] leading-[1.6] whitespace-pre-wrap [overflow-wrap:anywhere]">{value}</div>
        </div>
        <div role="status" className="flex items-center gap-1.5 text-xs text-ink-3">
          <Spinner size={12} />
          <span>{t("chat-rewind-edit.updating")}</span>
        </div>
      </div>
    );
  }

  return (
    <div data-in-place-edit="editing" className="flex w-full max-w-[min(100%,488px)] flex-col gap-2">
      <div className="flex flex-col gap-2 rounded-[14px] border border-accent/45 bg-surface px-3.5 py-2.5 shadow-hairline transition-colors focus-within:border-accent">
        {quotes && quotes.length > 0 && <QuoteStack blocks={quotes} mid={mid} sid={sid} />}
        <textarea
          ref={inputRef}
          value={value}
          rows={1}
          aria-label={t("chat-rewind-edit.editor_label")}
          data-in-place-edit-input
          {...ime.handlers}
          onBlur={ime.onBlur}
          onChange={(e) => {
            setValue(e.target.value);
            if (error) onClearError?.();
          }}
          onKeyDown={(e) => {
            if (ime.busy(e.nativeEvent)) {
              if (e.key === "Escape") e.stopPropagation();
              return;
            }
            if (e.key === "Escape") {
              e.preventDefault();
              e.stopPropagation();
              onCancel();
              return;
            }
            const isModEnter = e.key === "Enter" && (e.ctrlKey || e.metaKey);
            const isPlainEnter = e.key === "Enter" && !e.shiftKey && !e.altKey && !e.ctrlKey && !e.metaKey && hasFinePointer();
            if (isModEnter || isPlainEnter) {
              e.preventDefault();
              e.stopPropagation();
              if (canSubmit) onSubmit(value);
            }
          }}
          className="max-h-[260px] min-h-[1.6em] w-full resize-none overflow-y-auto bg-transparent text-[length:var(--chat-body)] leading-[1.6] text-ink outline-none [overflow-wrap:anywhere] placeholder:text-ink-3 [@media(pointer:coarse)]:text-base"
        />
        {branchChanged && (
          <p role="status" data-branch-changed className="rounded-[8px] bg-inset px-2.5 py-1.5 text-xs leading-snug text-orange">
            {t("chat-rewind-edit.branch_changed")}
          </p>
        )}
        {error && (
          <p role="alert" data-in-place-edit-error className="rounded-[8px] bg-inset px-2.5 py-1.5 text-xs leading-snug text-red">
            {error}
          </p>
        )}
        <div className="flex flex-col gap-2 border-t border-line/70 pt-2 sm:flex-row sm:items-center sm:justify-between">
          <p className="min-w-0 flex-1 text-xs leading-snug text-ink-3">
            {baseNotice}
            {extraNotes.length > 0 && ` ${extraNotes.join(" ")}`}
          </p>
          <div className="flex shrink-0 items-center justify-end gap-1.5">
            <Button tone="quiet" size="sm" onClick={onCancel} className="touch-hit whitespace-nowrap">
              {t("chat-rewind-edit.cancel")}
            </Button>
            <Button tone="primary" size="sm" disabled={!canSubmit} onClick={() => onSubmit(value)} className="touch-hit whitespace-nowrap">
              {t(branchChanged ? "chat-rewind-edit.confirm_send" : "chat-rewind-edit.send")}
            </Button>
          </div>
        </div>
      </div>
    </div>
  );
}
