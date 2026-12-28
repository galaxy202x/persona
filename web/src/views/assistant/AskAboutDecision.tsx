import { structuredQuestion } from "./FindingDropScope";
import { useLayoutEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, errorText, isAbort } from "../../lib/api";
import { cardAction } from "../../lib/card-actions";
import { conversationPage } from "../../lib/conversation-page";
import { addQuote } from "../../lib/drafts";
import { mainConversationMachine } from "../../lib/feed-cache";
import { setRoute } from "../../lib/feed";
import { whenComposer } from "../../lib/link-more";
import { ownerHeaders, sameManager, shownManager } from "../../lib/manager-choice";
import { adoptedConversation } from "../../lib/outbox";
import { adoptConversation } from "../../lib/outbox-ask";
import { navigate } from "../../lib/router";
import { getState } from "../../lib/store";
import { askOptions, type Todo, type TodoAsk } from "../../lib/todos";
import { taskReviewDecisionAsk } from "../../lib/todo-lines";
import type { AssistantInfo } from "../../lib/types";
import { hasFinePointer } from "../../lib/viewport";
import { toast } from "../../ui/atoms";

/** The decision text quoted into a discussion composer: question, every option with its consequence, the
 *  recommendation and the standing instruction to keep the decision open. Shared by Ask in main chat and
 *  Ask in direction chat. */
export function decisionDiscussionText(ask: TodoAsk): string {
  const options = askOptions(ask);
  return [
    structuredQuestion(ask.question || ask.verdict, options),
    "",
    ...options.map(({ label, leads_to }) => leads_to ? `- ${label}: ${leads_to}` : `- ${label}`),
    "",
    t("assistant-brief.recommend", { option: ask.recommend || options[0]?.label }),
    "",
    t("assistant-decisionrow.ask_discussion_context"),
  ].join("\n");
}

function useAskLifecycle(scope: string, onOpenChat?: () => void) {
  const [renderedScope, setRenderedScope] = useState(scope);
  const [busy, setBusy] = useState(false);
  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const activeScopeRef = useRef(scope);
  const openingRef = useRef(false);
  const ctrlRef = useRef<AbortController | null>(null);
  const onOpenChatRef = useRef(onOpenChat);

  if (renderedScope !== scope) {
    setRenderedScope(scope);
    setBusy(false);
  }

  useLayoutEffect(() => {
    onOpenChatRef.current = onOpenChat;
  }, [onOpenChat]);

  useLayoutEffect(() => {
    if (activeScopeRef.current !== scope) {
      activeScopeRef.current = scope;
      scopeEpochRef.current += 1;
      openingRef.current = false;
      ctrlRef.current?.abort();
      ctrlRef.current = null;
    }
  }, [scope]);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      openingRef.current = false;
      ctrlRef.current?.abort();
      ctrlRef.current = null;
    };
  }, []);

  return { busy, setBusy, mountedRef, scopeEpochRef, openingRef, ctrlRef, onOpenChatRef };
}

/** "Ask in main chat" for a task decision (#14880): quotes the decision into the main conversation's composer and opens it.
 *  A hook, so the decision card puts it in its ⋯ menu (#23314); `available` is false for decisions it does not apply to. */
export function useAskAboutDecision({ todo, ask, disabled, onOpenChat }: { todo: Todo; ask?: TodoAsk; disabled: boolean; onOpenChat?: () => void }) {
  const scope = JSON.stringify([todo.id, todo.manager ?? ""]);
  const { busy, setBusy, mountedRef, scopeEpochRef, openingRef, ctrlRef, onOpenChatRef } = useAskLifecycle(scope, onOpenChat);

  const open = async () => {
    if (!ask || disabled || !mountedRef.current || openingRef.current) return;
    const epoch = scopeEpochRef.current;
    const owner = credentialOwner();
    const ctrl = new AbortController();
    ctrlRef.current?.abort();
    ctrlRef.current = ctrl;
    openingRef.current = true;
    setBusy(true);
    const isCurrent = () =>
      mountedRef.current &&
      !ctrl.signal.aborted &&
      ctrlRef.current === ctrl &&
      scopeEpochRef.current === epoch &&
      credentialOwner() === owner;
    try {
      const assistant = await api<AssistantInfo>("/assistant", { headers: ownerHeaders(todo.manager), signal: ctrl.signal });
      if (!isCurrent()) return;
      const sid = assistant.main;
      const mid = mainConversationMachine(assistant);
      if (sid ? !mid : !sameManager(todo.manager, shownManager())) throw new Error(t("chat-chatview.session_gone"));

      const key = sid ? `${mid}/${sid}` : "persona-new";
      addQuote(key, {
        task: { id: todo.id, title: todo.title.replace(/[\r\n]+/g, " ") },
        text: decisionDiscussionText(ask),
      });
      if (sid && mid) {
        adoptConversation(todo.manager, sid, mid);
        // The owner is switching the composer from an earlier task reply to a main-chat discussion.
        setRoute(sid, null);
        navigate(conversationPage(sid, mid, todo.manager));
      } else {
        navigate({ name: "persona" });
      }
      onOpenChatRef.current?.();
      if (hasFinePointer()) whenComposer(key, (composer) => requestAnimationFrame(() => composer.focus()));
    } catch (e) {
      if (isCurrent() && !isAbort(e)) toast(t("assistant-decisionrow.ask_in_main_failed", { error: errorText(e) }), "error");
    } finally {
      if (ctrlRef.current === ctrl) ctrlRef.current = null;
      if (mountedRef.current && scopeEpochRef.current === epoch) {
        openingRef.current = false;
        setBusy(false);
      }
    }
  };

  return { available: Boolean(ask && askOptions(ask).length && taskReviewDecisionAsk(todo)), busy, run: () => void open() };
}

/** The direction conversation a decision's `ask_in_direction` card action names (the hub resolves it to a current
 *  leader conversation); undefined when the hub offers no such destination. */
export function directionAskTarget(ask?: TodoAsk): string {
  const target = cardAction(ask?.card, "ask_in_direction")?.target?.trim();
  return target || "";
}

/** "Ask in direction chat" for a direction-owned task decision: the same quote-and-stay-open behavior as
 *  {@link useAskAboutDecision}, but the quote goes into the direction leader conversation the hub names. The card
 *  keeps waiting; nothing is answered or sent. */
export function useAskAboutDirection({ todo, ask, disabled, onOpenChat }: { todo: Todo; ask?: TodoAsk; disabled: boolean; onOpenChat?: () => void }) {
  const target = directionAskTarget(ask);
  const scope = JSON.stringify([todo.id, todo.manager ?? "", target]);
  const { busy, setBusy, mountedRef, scopeEpochRef, openingRef, ctrlRef, onOpenChatRef } = useAskLifecycle(scope, onOpenChat);

  const open = async () => {
    const sid = directionAskTarget(ask);
    if (!ask || !sid || disabled || !mountedRef.current || openingRef.current) return;
    const epoch = scopeEpochRef.current;
    const owner = credentialOwner();
    const ctrl = new AbortController();
    ctrlRef.current?.abort();
    ctrlRef.current = ctrl;
    openingRef.current = true;
    setBusy(true);
    const isCurrent = () =>
      mountedRef.current &&
      !ctrl.signal.aborted &&
      ctrlRef.current === ctrl &&
      scopeEpochRef.current === epoch &&
      credentialOwner() === owner;
    try {
      const assistant = await api<AssistantInfo>("/assistant", { headers: ownerHeaders(todo.manager), signal: ctrl.signal });
      if (!isCurrent()) return;
      // Resolve the leader conversation's computer exactly as PersonaAssistant.conversationHome does: the assistant's
      // own conversation row, a loaded session row, a hand-off this tab adopted, then the assistant machine.
      const rowMachine = assistant.conversations.find((c) => c.session_id === sid)?.machine_id?.trim();
      const knownMachine = Object.values(getState().sessions).flat().find((s) => s.session_id === sid)?.machine_id?.trim();
      const adoptedMachine = adoptedConversation(sid)?.machine?.trim();
      const mid = rowMachine || knownMachine || adoptedMachine || assistant.machine_id || mainConversationMachine(assistant);
      if (!mid) throw new Error(t("chat-chatview.session_gone"));

      adoptConversation(todo.manager, sid, mid);
      const key = `${mid}/${sid}`;
      addQuote(key, {
        task: { id: todo.id, title: todo.title.replace(/[\r\n]+/g, " ") },
        text: decisionDiscussionText(ask),
      });
      // The owner is switching the composer from an earlier task reply to the direction discussion.
      setRoute(sid, null);
      navigate(conversationPage(sid, mid, todo.manager));
      onOpenChatRef.current?.();
      if (hasFinePointer()) whenComposer(key, (composer) => requestAnimationFrame(() => composer.focus()));
    } catch (e) {
      if (isCurrent() && !isAbort(e)) toast(t("assistant-decisionrow.ask_in_direction_failed", { error: errorText(e) }), "error");
    } finally {
      if (ctrlRef.current === ctrl) ctrlRef.current = null;
      if (mountedRef.current && scopeEpochRef.current === epoch) {
        openingRef.current = false;
        setBusy(false);
      }
    }
  };

  return { available: Boolean(target && ask && askOptions(ask).length && taskReviewDecisionAsk(todo)), busy, target, run: () => void open() };
}
