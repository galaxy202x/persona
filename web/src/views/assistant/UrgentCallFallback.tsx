// Walkie-talkie fallback card shown when an answered outbound call cannot enter realtime
// duplex voice within 2 seconds: reads the opening line aloud when browser speech synthesis
// is available, lets the owner send a quick reply into the conversation, and reports call end.
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { api, ApiError, errorText } from "../../lib/api";
import { useComposition } from "../../lib/ime";
import { Icon } from "../../ui/icons";
import { isConfirmedUndeliveredError } from "../inbox/outbound-senders";
import type { IncomingCallView } from "./IncomingCall";

function openingLines(call: IncomingCallView): { who: "persona" | "owner"; text: string }[] {
  const opener = call.context_packet?.opening_line || call.happening || call.body || call.title;
  return opener ? [{ who: "persona", text: opener }] : [];
}

export function UrgentCallFallback({ call, onDone }: { call: IncomingCallView; onDone: () => void }) {
  const [renderedCallId, setRenderedCallId] = useState(call.id);
  const [reply, setReply] = useState("");
  const [lines, setLines] = useState<{ who: "persona" | "owner"; text: string }[]>(() => openingLines(call));
  const [sending, setSending] = useState(false);
  const [closing, setClosing] = useState(false);
  const [failure, setFailure] = useState("");
  const startedAt = useRef(Date.now());
  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const activeCallIdRef = useRef(call.id);
  const sendingRef = useRef(false);
  const closingRef = useRef(false);
  const onDoneRef = useRef(onDone);
  const ime = useComposition();

  if (renderedCallId !== call.id) {
    setRenderedCallId(call.id);
    setReply("");
    setLines(openingLines(call));
    setSending(false);
    setClosing(false);
    setFailure("");
  }

  useLayoutEffect(() => {
    onDoneRef.current = onDone;
  }, [onDone]);

  useLayoutEffect(() => {
    if (activeCallIdRef.current !== call.id) {
      activeCallIdRef.current = call.id;
      scopeEpochRef.current += 1;
      sendingRef.current = false;
      closingRef.current = false;
      startedAt.current = Date.now();
    }
  }, [call.id]);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      sendingRef.current = false;
      closingRef.current = false;
    };
  }, []);

  useEffect(() => {
    const opener = call.context_packet?.opening_line || call.happening || call.body || call.title;
    if (!opener || typeof window === "undefined" || !("speechSynthesis" in window)) return;
    try {
      const utter = new SpeechSynthesisUtterance(opener);
      window.speechSynthesis.cancel();
      window.speechSynthesis.speak(utter);
    } catch {
      // Speech synthesis is optional; text stays visible in the fallback card.
    }
    return () => {
      try {
        window.speechSynthesis?.cancel();
      } catch {
        // Ignore cleanup errors in non-browser test environments.
      }
    };
  }, [call]);

  const sendMessage = async () => {
    const text = reply.trim();
    if (!text || sendingRef.current || closingRef.current || !mountedRef.current) return;
    const epoch = scopeEpochRef.current;
    sendingRef.current = true;
    setSending(true);
    setFailure("");
    try {
      if (call.machine_id && call.conversation_id) {
        await api(`/machines/${encodeURIComponent(call.machine_id)}/sessions/${encodeURIComponent(call.conversation_id)}/send`, {
          method: "POST",
          json: { text },
        });
      }
      if (!mountedRef.current || scopeEpochRef.current !== epoch || closingRef.current) return;
      setLines((prev) => [...prev, { who: "owner", text }]);
      setReply((now) => (now.trim() === text ? "" : now));
    } catch (e) {
      if (!mountedRef.current || scopeEpochRef.current !== epoch || closingRef.current) return;
      // The draft stays in the field. A reply that may have arrived (no answer in time) is not called unsent.
      const unsent = isConfirmedUndeliveredError(e) && !(e instanceof ApiError && e.status === 408);
      setFailure(unsent
        ? t("assistant-urgentcall.fallback_send_failed", { error: errorText(e) })
        : t("assistant-urgentcall.fallback_send_unconfirmed"));
    } finally {
      if (mountedRef.current && scopeEpochRef.current === epoch) {
        sendingRef.current = false;
        setSending(false);
      }
    }
  };

  const close = async () => {
    if (closingRef.current || !mountedRef.current) return;
    const epoch = scopeEpochRef.current;
    closingRef.current = true;
    setClosing(true);
    const seconds = Math.max(1, Math.round((Date.now() - startedAt.current) / 1000));
    const transcript = lines.map((l) => `${l.who === "persona" ? "Persona" : "You"}: ${l.text}`).join("\n");
    const lastOwner = [...lines].reverse().find((l) => l.who === "owner")?.text ?? "";
    try {
      await api(`/assistant/calls/${encodeURIComponent(call.id)}/state`, {
        method: "POST",
        json: { state: "ended", seconds, outcome: lastOwner, transcript },
      });
    } catch {
      // Best-effort end report.
    }
    if (!mountedRef.current || scopeEpochRef.current !== epoch) return;
    onDoneRef.current();
  };

  return (
    <div
      role="dialog"
      aria-label={call.title}
      data-testid="urgent-call-walkie-talkie"
      className="fixed inset-x-3 top-3 z-50 mx-auto flex max-w-sm flex-col gap-3 rounded-2xl bg-surface p-3.5 shadow-overlay"
    >
      <div className="flex min-w-0 items-center gap-2.5">
        <span className="flex size-9 shrink-0 items-center justify-center rounded-full bg-ai text-surface">
          <Icon name="call" size={16} stroke={2} />
        </span>
        <div className="min-w-0 flex-1">
          <div className="truncate text-card-title font-semibold text-ink">{call.title}</div>
          <div className="text-submeta text-ink-3">{t("assistant-urgentcall.fallback_badge")}</div>
        </div>
      </div>

      <div className="flex max-h-40 flex-col gap-1.5 overflow-y-auto rounded-card bg-field p-2.5 text-meta text-ink">
        {lines.map((line, i) => (
          <div key={i} className={line.who === "owner" ? "text-right text-ink-2" : "text-left text-ink"}>
            {line.text}
          </div>
        ))}
      </div>

      <div className="flex gap-2">
        <input
          type="text"
          value={reply}
          disabled={closing}
          onChange={(e) => setReply(e.target.value)}
          {...ime.handlers}
          onBlur={ime.onBlur}
          onKeyDown={(e) => {
            if (e.key === "Enter" && !ime.busy(e.nativeEvent)) void sendMessage();
          }}
          placeholder={t("assistant-urgentcall.fallback_reply_placeholder")}
          aria-label={t("assistant-urgentcall.fallback_reply_placeholder")}
          data-testid="walkie-talkie-input"
          className="min-w-0 flex-1 rounded-control bg-field px-2.5 py-1.5 text-meta text-ink outline-none disabled:opacity-50"
        />
        <button
          type="button"
          disabled={sending || closing || !reply.trim()}
          data-testid="walkie-talkie-send"
          onClick={() => void sendMessage()}
          className="flex h-8 shrink-0 items-center justify-center rounded-control bg-field px-3 text-meta font-medium text-ink disabled:opacity-50"
        >
          {t("assistant-urgentcall.fallback_send")}
        </button>
      </div>
      {failure && (
        <p role="alert" data-testid="walkie-talkie-error" className="max-h-20 overflow-y-auto text-label text-red [overflow-wrap:anywhere]">
          {failure}
        </p>
      )}

      <button
        type="button"
        disabled={closing}
        data-testid="walkie-talkie-hangup"
        onClick={() => void close()}
        className="flex h-9 w-full items-center justify-center gap-1.5 rounded-control bg-field text-meta font-medium text-red disabled:opacity-50"
      >
        <Icon name="hangUp" size={15} stroke={2} />
        {t("assistant-urgentcall.fallback_hangup")}
      </button>
    </div>
  );
}
