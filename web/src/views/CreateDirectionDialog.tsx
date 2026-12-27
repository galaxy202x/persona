// Lazy one-step Create Direction dialog for the sidebar Directions/Pinned heading:
// Creates a conversation via startConversation (with optional first message) and atomically promotes,
// names, and pins it via POST /api/v1/assistant/directions/{id}/make. Includes active direction quota
// visibility, in-place cleanup when at capacity, single-flight submission fencing, and semi-failure
// recovery that retries only /make without creating duplicate orphan conversations.
import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from "react";
import { t } from "../i18n";
import { api, enc, errorText } from "../lib/api";
import { conversationPinIds } from "../lib/assistant-conversation-pins";
import { startConversation } from "../lib/assistant-start";
import { conversationPage } from "../lib/conversation-page";
import {
  DEFAULT_DIRECTION_LIMIT,
  DIRECTION_NAME_MAX_LENGTH,
  parseDirectionLimitError,
  resolveActiveDirections,
  resolveDirectionLimit,
} from "../lib/direction-quota";
import {
  directionTitle,
  refreshDirectionTree,
  useDirectionTree,
  type Direction,
} from "../lib/direction-tree";
import { uuid } from "../lib/format";
import {
  chosenManager,
  noteConversation,
  ownerHeaders,
  shownManager,
  useChosenManager,
  useShownManager,
} from "../lib/manager-choice";
import { noteSent } from "../lib/outbox-ask";
import { navigate, type Route } from "../lib/router";
import { refreshAssistant, upsertSession, useStore } from "../lib/store";
import type { Session } from "../lib/types";
import { Button, cx, Dialog, toast } from "../ui/atoms";
import { Icon } from "../ui/icons";

export interface CreateDirectionDialogDeps {
  startConversation?: (body: { prompt: string }, headers?: HeadersInit, opId?: string) => Promise<{ session: Session }>;
  makeDirection?: (sessionId: string, body: { title: string }, headers?: HeadersInit) => Promise<unknown>;
  endDirection?: (directionId: string, headers?: HeadersInit) => Promise<unknown>;
  noteConversation?: (id: string, manager: string | undefined) => void;
  upsertSession?: (session: Session) => void;
  noteSent?: (mid: string, sid: string, out: { text: string }) => void;
  refresh?: () => Promise<unknown> | void;
  navigate?: (to: Route) => void;
  notify?: (text: string, tone: "ok" | "error") => void;
}

export interface CreateDirectionDialogProps {
  open: boolean;
  onClose: () => void;
  /** Optional callback after navigating to the created direction (e.g. closing the narrow sidebar drawer). */
  onNavigate?: () => void;
  /** Controlled active directions (skips global store in tests). */
  directions?: readonly Direction[];
  /** Controlled active direction cap (defaults to server `direction_limit` or 100). */
  directionLimit?: number;
  /** Controlled pinned conversation IDs for sorting/labeling active directions in cleanup view. */
  pinnedIds?: readonly string[];
  /** Controlled manager selection for X-Persona-Manager headers and scope fencing. */
  manager?: string | null;
  /** Injectable dependencies for tests. */
  deps?: CreateDirectionDialogDeps;
}

export function CreateDirectionDialog(props: CreateDirectionDialogProps) {
  if (props.directions !== undefined && props.directionLimit !== undefined && props.pinnedIds !== undefined && props.manager !== undefined) {
    return (
      <CreateDirectionDialogView
        {...props}
        directions={props.directions}
        directionLimit={props.directionLimit}
        pinnedIds={props.pinnedIds}
        chosen={props.manager ?? undefined}
        shown={props.manager ?? ""}
        controlledManager
      />
    );
  }
  return <StoreCreateDirectionDialog {...props} />;
}

function StoreCreateDirectionDialog(props: CreateDirectionDialogProps) {
  const tree = useDirectionTree();
  const assistant = useStore((s) => s.assistant);
  const storeChosen = useChosenManager();
  const storeShown = useShownManager();
  const directions = useMemo(
    () => props.directions ?? resolveActiveDirections(tree, assistant),
    [props.directions, tree, assistant],
  );
  const directionLimit = props.directionLimit ?? resolveDirectionLimit(assistant);
  const pinnedIds = useMemo(
    () => props.pinnedIds ?? conversationPinIds(assistant),
    [props.pinnedIds, assistant],
  );
  const chosen = props.manager !== undefined ? (props.manager ?? undefined) : (storeChosen ?? undefined);
  const shown = props.manager !== undefined ? (props.manager ?? "") : storeShown;
  return (
    <CreateDirectionDialogView
      {...props}
      directions={directions}
      directionLimit={directionLimit || DEFAULT_DIRECTION_LIMIT}
      pinnedIds={pinnedIds}
      chosen={chosen}
      shown={shown}
      controlledManager={props.manager !== undefined}
    />
  );
}

interface CreateDirectionDialogViewProps
  extends Omit<CreateDirectionDialogProps, "directions" | "directionLimit" | "pinnedIds" | "manager"> {
  directions: readonly Direction[];
  directionLimit: number;
  pinnedIds: readonly string[];
  chosen: string | undefined;
  shown: string;
  controlledManager: boolean;
}

async function defaultRefresh(): Promise<void> {
  await Promise.allSettled([refreshAssistant(), refreshDirectionTree({ force: true })]);
}

function CreateDirectionDialogView({
  open,
  onClose,
  onNavigate,
  directions,
  directionLimit,
  pinnedIds,
  chosen,
  shown,
  controlledManager,
  deps,
}: CreateDirectionDialogViewProps) {
  const nameInputId = useId();
  const promptInputId = useId();
  const nameInputRef = useRef<HTMLInputElement>(null);

  const effectiveScope = JSON.stringify([chosen ?? "", shown]);
  const [instance, setInstance] = useState<{ scope: string; open: boolean; epoch: number }>(() => ({
    scope: effectiveScope,
    open,
    epoch: 1,
  }));
  const scopeChanged = instance.scope !== effectiveScope;
  const openedFresh = open && !instance.open;
  const effectiveEpoch = scopeChanged || openedFresh ? instance.epoch + 1 : instance.epoch;
  if (scopeChanged || instance.open !== open) {
    setInstance({ scope: effectiveScope, open, epoch: effectiveEpoch });
  }

  const [name, setName] = useState("");
  const [prompt, setPrompt] = useState("");
  const [nameError, setNameError] = useState("");
  const [busyEpoch, setBusyEpoch] = useState<number | null>(null);
  const [errorState, setErrorState] = useState<{ epoch: number; message: string } | null>(null);
  const [createdState, setCreatedState] = useState<{ epoch: number; session: Session; manager: string | undefined } | null>(null);
  const [endedInDialog, setEndedInDialog] = useState<readonly string[]>([]);
  const [confirmCleanupId, setConfirmCleanupId] = useState<string | null>(null);
  const [endingCleanupId, setEndingCleanupId] = useState<string | null>(null);
  const [serverLimitHit, setServerLimitHit] = useState<number | null>(null);

  const busy = busyEpoch === effectiveEpoch;
  const error = errorState?.epoch === effectiveEpoch ? errorState.message : "";
  const createdSession = createdState?.epoch === effectiveEpoch ? createdState : null;

  const mountedRef = useRef(true);
  const openRef = useRef(open);
  const activeEpochRef = useRef(effectiveEpoch);
  const busyLockRef = useRef(false);
  const onCloseRef = useRef(onClose);
  const onNavigateRef = useRef(onNavigate);
  const depsRef = useRef(deps);

  useLayoutEffect(() => {
    openRef.current = open;
    activeEpochRef.current = effectiveEpoch;
    onCloseRef.current = onClose;
    onNavigateRef.current = onNavigate;
    depsRef.current = deps;
  });

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      activeEpochRef.current = 0;
    };
  }, []);

  useEffect(() => {
    busyLockRef.current = false;
    setName("");
    setPrompt("");
    setNameError("");
    setErrorState(null);
    setCreatedState(null);
    setEndedInDialog([]);
    setConfirmCleanupId(null);
    setEndingCleanupId(null);
    setServerLimitHit(null);
    if (open) {
      queueMicrotask(() => {
        if (mountedRef.current && openRef.current) nameInputRef.current?.focus();
      });
    }
  }, [effectiveEpoch, open]);

  const activeDirections = useMemo(
    () => directions.filter((d) => !endedInDialog.includes(d.id)),
    [directions, endedInDialog],
  );
  const pinnedSet = useMemo(() => new Set(pinnedIds), [pinnedIds]);
  const effectiveLimit = serverLimitHit ?? directionLimit;
  const activeCount = activeDirections.length;
  const isAtLimit = activeCount >= effectiveLimit;
  const showCleanupList = isAtLimit || serverLimitHit !== null;

  // Unpinned directions appear first so stale legacy directions are easiest to spot and end.
  const cleanupDirections = useMemo(
    () => [...activeDirections].sort((a, b) => Number(pinnedSet.has(a.id)) - Number(pinnedSet.has(b.id))),
    [activeDirections, pinnedSet],
  );

  const isCurrent = (epoch: number, expectedChosen?: string | null) => {
    if (!mountedRef.current || !openRef.current || activeEpochRef.current !== epoch) return false;
    if (!controlledManager && expectedChosen !== undefined && chosenManager() !== expectedChosen) return false;
    return true;
  };

  const doRefresh = async () => {
    const actions = depsRef.current;
    if (actions?.refresh) {
      await Promise.resolve(actions.refresh()).catch(() => {});
      return;
    }
    await defaultRefresh();
  };

  const handleEndCleanupDirection = async (d: Direction) => {
    const epoch = activeEpochRef.current;
    const expectedChosen = controlledManager ? undefined : chosenManager();
    if (busy || busyLockRef.current || endingCleanupId || !isCurrent(epoch, expectedChosen)) return;
    setEndingCleanupId(d.id);
    setErrorState(null);
    try {
      const actions = depsRef.current;
      const headers = ownerHeaders(chosen);
      if (actions?.endDirection) {
        await actions.endDirection(d.id, headers);
      } else {
        await api(`/assistant/directions/${enc(d.id)}/end`, { method: "POST", json: {}, headers });
      }
      if (!isCurrent(epoch, expectedChosen)) return;
      setEndedInDialog((prev) => (prev.includes(d.id) ? prev : [...prev, d.id]));
      setConfirmCleanupId(null);
      (actions?.notify ?? toast)(t("conversation-menu.leader_ended", { title: directionTitle(d) }), "ok");
      await doRefresh();
      if (!isCurrent(epoch, expectedChosen)) return;
      if (activeCount - 1 < effectiveLimit) {
        setServerLimitHit(null);
      }
    } catch (err) {
      if (!isCurrent(epoch, expectedChosen)) return;
      setErrorState({ epoch, message: t("conversation-menu.leader_failed", { error: errorText(err) }) });
    } finally {
      if (mountedRef.current) setEndingCleanupId(null);
    }
  };

  const onCancel = () => setConfirmCleanupId(null);
  const onConfirm = (d: Direction) => () => void handleEndCleanupDirection(d);
  const onExpand = (id: string) => () => {
    setConfirmCleanupId(id);
    setErrorState(null);
  };

  const promoteSession = async (
    epoch: number,
    expectedChosen: string | null | undefined,
    session: Session,
    targetManager: string | undefined,
    trimmedName: string,
  ) => {
    const actions = depsRef.current;
    const headers = ownerHeaders(targetManager);
    try {
      if (actions?.makeDirection) {
        await actions.makeDirection(session.session_id, { title: trimmedName }, headers);
      } else {
        await api(`/assistant/directions/${enc(session.session_id)}/make`, {
          method: "POST",
          json: { title: trimmedName },
          headers,
        });
      }
    } catch (err) {
      if (!isCurrent(epoch, expectedChosen)) return;
      const msg = errorText(err);
      setCreatedState({ epoch, session, manager: targetManager });
      const hitLimit = parseDirectionLimitError(msg);
      if (hitLimit !== null) {
        setServerLimitHit(hitLimit);
        setErrorState({
          epoch,
          message: t("direction-sessions.create_limit_reached", {
            used: Math.max(activeCount, hitLimit),
            limit: hitLimit,
          }),
        });
      } else {
        setErrorState({
          epoch,
          message: t("direction-sessions.create_make_failed", { error: msg }),
        });
      }
      return;
    }

    await doRefresh();
    if (!isCurrent(epoch, expectedChosen)) return;
    setCreatedState(null);
    setErrorState(null);
    onCloseRef.current();
    (actions?.notify ?? toast)(t("direction-sessions.create_done", { name: trimmedName }), "ok");
    const routeManager = targetManager ?? (controlledManager ? shown : shownManager());
    (actions?.navigate ?? navigate)(
      conversationPage(session.session_id, session.machine_id, routeManager || undefined),
    );
    onNavigateRef.current?.();
  };

  const handleConfirm = async () => {
    const epoch = activeEpochRef.current;
    const expectedChosen = controlledManager ? undefined : chosenManager();
    if (busyLockRef.current || endingCleanupId || !isCurrent(epoch, expectedChosen)) return;
    const trimmedName = name.trim();
    if (!trimmedName) {
      setNameError(t("direction-sessions.create_name_required"));
      nameInputRef.current?.focus();
      return;
    }
    if (isAtLimit) {
      setErrorState({
        epoch,
        message: t("direction-sessions.create_limit_reached", { used: activeCount, limit: effectiveLimit }),
      });
      return;
    }

    busyLockRef.current = true;
    setBusyEpoch(epoch);
    setNameError("");
    setErrorState(null);

    try {
      const actions = depsRef.current;
      const targetManager = chosen;
      const headers = ownerHeaders(targetManager);
      const trimmedPrompt = prompt.trim();
      const opId = uuid();

      let session: Session;
      try {
        const started = await (actions?.startConversation ?? startConversation)(
          { prompt: trimmedPrompt },
          headers,
          opId,
        );
        session = started.session;
      } catch (err) {
        if (!isCurrent(epoch, expectedChosen)) return;
        setErrorState({
          epoch,
          message: t("direction-sessions.create_start_failed", { error: errorText(err) }),
        });
        return;
      }

      // Record the newly created conversation immediately so even a step-2 /make failure leaves
      // local routing, session cache, and optimistic first-message outbox consistent.
      (actions?.noteConversation ?? noteConversation)(session.session_id, targetManager);
      if (session.machine_id && session.session_id) {
        (actions?.upsertSession ?? upsertSession)(
          targetManager && !session.manager ? { ...session, manager: targetManager } : session,
        );
      }
      if (trimmedPrompt && session.machine_id && session.session_id) {
        (actions?.noteSent ?? noteSent)(session.machine_id, session.session_id, { text: trimmedPrompt });
      }

      if (!isCurrent(epoch, expectedChosen)) return;
      await promoteSession(epoch, expectedChosen, session, targetManager, trimmedName);
    } finally {
      if (activeEpochRef.current === epoch) {
        busyLockRef.current = false;
        if (mountedRef.current) setBusyEpoch(null);
      }
    }
  };

  const retry = async () => {
    const epoch = activeEpochRef.current;
    const expectedChosen = controlledManager ? undefined : chosenManager();
    if (!createdSession || busyLockRef.current || endingCleanupId || !isCurrent(epoch, expectedChosen)) return;
    const trimmedName = name.trim();
    if (!trimmedName) {
      setNameError(t("direction-sessions.create_name_required"));
      nameInputRef.current?.focus();
      return;
    }
    if (isAtLimit) {
      setErrorState({
        epoch,
        message: t("direction-sessions.create_limit_reached", { used: activeCount, limit: effectiveLimit }),
      });
      return;
    }

    busyLockRef.current = true;
    setBusyEpoch(epoch);
    setNameError("");
    setErrorState(null);
    try {
      await promoteSession(epoch, expectedChosen, createdSession.session, createdSession.manager, trimmedName);
    } finally {
      if (activeEpochRef.current === epoch) {
        busyLockRef.current = false;
        if (mountedRef.current) setBusyEpoch(null);
      }
    }
  };

  const handleRecover = () => {
    if (!createdSession || busy) return;
    const { session, manager: targetManager } = createdSession;
    const actions = depsRef.current;
    void doRefresh();
    onCloseRef.current();
    const routeManager = targetManager ?? (controlledManager ? shown : shownManager());
    (actions?.navigate ?? navigate)(
      conversationPage(session.session_id, session.machine_id, routeManager || undefined),
    );
    onNavigateRef.current?.();
  };

  const handleClose = () => {
    if (!busy) onClose();
  };

  const canSubmit = !busy && !endingCleanupId && !isAtLimit && Boolean(name.trim());

  return (
    <Dialog
      open={open}
      onClose={handleClose}
      title={t("direction-sessions.create_title")}
      width={440}
      footer={
        <>
          <Button tone="secondary" disabled={busy} onClick={onClose} className="whitespace-nowrap">
            {t("common.cancel")}
          </Button>
          {createdSession ? (
            <>
              <Button
                tone="secondary"
                disabled={busy}
                data-create-direction-open-chat=""
                onClick={handleRecover}
                className="whitespace-nowrap"
              >
                {t("direction-sessions.create_open_chat")}
              </Button>
              <Button
                tone="primary"
                busy={busy}
                disabled={!canSubmit}
                data-create-direction-retry=""
                onClick={retry}
                className="whitespace-nowrap"
              >
                {t("personaassistant.retry")}
              </Button>
            </>
          ) : (
            <Button
              tone="primary"
              busy={busy}
              disabled={!canSubmit}
              data-create-direction-submit=""
              onClick={handleConfirm}
              className="whitespace-nowrap"
            >
              {t("direction-sessions.create_submit")}
            </Button>
          )}
        </>
      }
    >
      <div className="flex flex-col gap-3" data-create-direction-dialog="">
        <div className="flex items-center justify-between gap-2">
          <label htmlFor={nameInputId} className="text-meta font-medium text-ink">
            {t("direction-sessions.create_name_label")}
          </label>
          <span
            data-direction-quota=""
            className={cx(
              "shrink-0 rounded-full px-2 py-0.5 text-label font-medium tabular-nums",
              isAtLimit ? "bg-red-tint text-red" : "bg-field text-ink-2",
            )}
          >
            {isAtLimit
              ? t("direction-sessions.assign_quota_full", { used: activeCount, limit: effectiveLimit })
              : t("direction-sessions.assign_quota", { used: activeCount, limit: effectiveLimit })}
          </span>
        </div>

        <div className="flex flex-col gap-1">
          <input
            ref={nameInputRef}
            id={nameInputId}
            type="text"
            value={name}
            maxLength={DIRECTION_NAME_MAX_LENGTH}
            disabled={busy}
            placeholder={t("direction-sessions.create_name_placeholder")}
            aria-invalid={Boolean(nameError) || undefined}
            data-create-direction-name=""
            onChange={(e) => {
              setName(e.target.value);
              if (nameError) setNameError("");
              if (error) setErrorState(null);
            }}
            onKeyDown={(e) => {
              if (e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229) return;
              if (e.key === "Enter") {
                e.preventDefault();
                if (createdSession) void retry();
                else void handleConfirm();
              }
            }}
            className="w-full rounded-control border border-line bg-inset px-3 py-2 text-meta text-ink placeholder:text-ink-3 focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-60"
          />
          <div className="flex items-center justify-between gap-2">
            {nameError ? (
              <p role="alert" data-create-direction-name-error="" className="text-label text-red">
                {nameError}
              </p>
            ) : (
              <span />
            )}
            <span className="shrink-0 text-submeta text-ink-3 tabular-nums">
              {name.length}/{DIRECTION_NAME_MAX_LENGTH}
            </span>
          </div>
        </div>

        <div className="flex flex-col gap-1">
          <label htmlFor={promptInputId} className="text-meta font-medium text-ink">
            {t("direction-sessions.create_prompt_label")}
          </label>
          <textarea
            id={promptInputId}
            rows={3}
            value={prompt}
            disabled={busy || Boolean(createdSession)}
            placeholder={t("direction-sessions.create_prompt_placeholder")}
            data-create-direction-prompt=""
            onChange={(e) => {
              setPrompt(e.target.value);
              if (error) setErrorState(null);
            }}
            className="w-full resize-y rounded-control border border-line bg-inset px-3 py-2 text-meta text-ink placeholder:text-ink-3 focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-60"
          />
          <p className="text-label text-ink-3">
            {t("direction-sessions.create_prompt_hint")}
          </p>
        </div>

        {showCleanupList && (
          <div
            data-direction-cleanup-panel=""
            className="flex flex-col gap-2 rounded-control border border-line bg-field px-3 py-2.5"
          >
            <p className="text-label font-medium text-red" data-direction-limit-notice="">
              {t("direction-sessions.create_limit_reached", { used: activeCount, limit: effectiveLimit })}
            </p>
            <div className="text-label text-ink-3">
              {t("direction-sessions.assign_cleanup_title")}
            </div>
            {cleanupDirections.length === 0 ? (
              <p className="py-1 text-label text-ink-3">{t("direction-sessions.assign_cleanup_empty")}</p>
            ) : (
              <div role="list" className="flex max-h-56 flex-col gap-1 overflow-y-auto">
                {cleanupDirections.map((d) => {
                  const dirName = directionTitle(d);
                  const isPinned = pinnedSet.has(d.id);
                  const isConfirming = confirmCleanupId === d.id;
                  const isEnding = endingCleanupId === d.id;
                  return (
                    <div
                      key={d.id}
                      role="listitem"
                      data-direction-cleanup-item={d.id}
                      data-direction-cleanup-pinned={isPinned ? "true" : "false"}
                      className="flex items-center gap-2 rounded-control border border-line bg-surface px-2.5 py-1.5"
                    >
                      <Icon name="target" size={12} stroke={1.9} className="shrink-0 text-ink-3" />
                      <span className="min-w-0 flex-1 truncate text-meta text-ink" title={dirName}>
                        {dirName}
                      </span>
                      <span className="shrink-0 rounded-full bg-field px-1.5 py-0.5 text-label text-ink-3">
                        {isPinned ? t("direction-sessions.assign_cleanup_pinned") : t("direction-sessions.assign_cleanup_unpinned")}
                      </span>
                      {isConfirming ? (
                        <div className="flex shrink-0 items-center gap-1">
                          <Button
                            size="sm"
                            tone="quiet"
                            disabled={Boolean(endingCleanupId)}
                            onClick={onCancel}
                            className="whitespace-nowrap"
                          >
                            {t("common.cancel")}
                          </Button>
                          <Button
                            size="sm"
                            tone="danger"
                            busy={isEnding}
                            disabled={Boolean(endingCleanupId)}
                            data-direction-cleanup-confirm={d.id}
                            onClick={onConfirm(d)}
                            className="whitespace-nowrap"
                          >
                            {t("direction-sessions.assign_cleanup_confirm")}
                          </Button>
                        </div>
                      ) : (
                        <Button
                          size="sm"
                          tone="quiet"
                          disabled={busy || Boolean(endingCleanupId)}
                          data-direction-cleanup-end={d.id}
                          onClick={onExpand(d.id)}
                          className="shrink-0 whitespace-nowrap text-red"
                        >
                          {t("direction-sessions.assign_cleanup_end")}
                        </Button>
                      )}
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        )}

        {error && !showCleanupList && (
          <p role="alert" data-create-direction-error="" className="text-label text-red">
            {error}
          </p>
        )}
      </div>
    </Dialog>
  );
}
