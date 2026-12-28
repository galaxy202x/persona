// Settings › Meetings: real-time auto-explanations (off by default, with optional default context/filter guidance)
// and in-meeting private questions (enabled by default, independent direct model by default with main-chat fallback).
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { useChosenManager } from "../../lib/manager-choice";
import { Button } from "../../ui/atoms";
import { Row, settingsFieldClass, settingsInputClass, Switch } from "./SettingsParts";

export const MEETING_EXPLAINER_CONTEXT_MAX = 600;

export type PrivateAskMode = "direct" | "main_chat";

export interface MeetingCompanionPatch {
  meeting_live_explainer?: boolean;
  meeting_live_explainer_context?: string;
  meeting_private_ask_enabled?: boolean;
  meeting_private_ask_mode?: PrivateAskMode;
}

export function hasMeetingCompanionFields(info: {
  meeting_live_explainer?: unknown;
  meeting_live_explainer_context?: unknown;
  meeting_private_ask_enabled?: unknown;
  meeting_private_ask_mode?: unknown;
} | null | undefined): boolean {
  if (!info) return false;
  return (
    typeof info.meeting_live_explainer === "boolean"
    || typeof info.meeting_live_explainer_context === "string"
    || typeof info.meeting_private_ask_enabled === "boolean"
    || typeof info.meeting_private_ask_mode === "string"
  );
}

export function MeetingCompanionRows({
  liveExplainer,
  liveExplainerContext,
  privateAskEnabled,
  privateAskMode,
  disabled,
  onSave,
}: {
  liveExplainer?: boolean;
  liveExplainerContext?: string;
  privateAskEnabled?: boolean;
  privateAskMode?: string;
  disabled: boolean;
  onSave: (patch: MeetingCompanionPatch) => Promise<boolean>;
}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const chosen = useChosenManager();
  const scopeKey = JSON.stringify([owner, chosen]);
  const savedContext = liveExplainerContext ?? "";
  const [renderedScope, setRenderedScope] = useState(scopeKey);
  const [draft, setDraft] = useState(savedContext);
  const [savingContext, setSavingContext] = useState(false);
  const [savedNotice, setSavedNotice] = useState(false);

  if (renderedScope !== scopeKey) {
    setRenderedScope(scopeKey);
    setDraft(savedContext);
    setSavingContext(false);
    setSavedNotice(false);
  }
  const activeDraft = renderedScope === scopeKey ? draft : savedContext;
  const activeSavingContext = renderedScope === scopeKey ? savingContext : false;
  const activeSavedNotice = renderedScope === scopeKey ? savedNotice : false;

  const mountedRef = useRef(false);
  const prevScopeRef = useRef(scopeKey);
  const scopeEpochRef = useRef(0);
  const savingRef = useRef(false);
  const noticeTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const clearNoticeTimer = () => {
    if (noticeTimerRef.current !== null) {
      clearTimeout(noticeTimerRef.current);
      noticeTimerRef.current = null;
    }
  };

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      clearNoticeTimer();
    };
  }, []);

  useLayoutEffect(() => {
    if (prevScopeRef.current !== scopeKey) {
      prevScopeRef.current = scopeKey;
      scopeEpochRef.current++;
      savingRef.current = false;
      clearNoticeTimer();
    }
  }, [scopeKey]);

  useEffect(() => {
    setDraft(savedContext);
  }, [savedContext]);

  const trimmedDraft = activeDraft.trim();
  const trimmedSaved = savedContext.trim();
  const dirty = trimmedDraft !== trimmedSaved;
  const effectiveMode: PrivateAskMode = privateAskMode === "main_chat" ? "main_chat" : "direct";
  const askOn = privateAskEnabled !== false;

  const commitContext = async () => {
    const saveOwner = credentialOwner();
    if (disabled || activeSavingContext || savingRef.current || !dirty || saveOwner !== owner) return;
    const saveEpoch = scopeEpochRef.current;
    savingRef.current = true;
    clearNoticeTimer();
    setSavingContext(true);
    setSavedNotice(false);
    let ok = false;
    try {
      ok = await onSave({ meeting_live_explainer_context: trimmedDraft });
    } catch {
      ok = false;
    } finally {
      if (scopeEpochRef.current === saveEpoch && credentialOwner() === saveOwner) {
        savingRef.current = false;
      }
      if (mountedRef.current && scopeEpochRef.current === saveEpoch && credentialOwner() === saveOwner) {
        setSavingContext(false);
        if (ok) {
          setSavedNotice(true);
          clearNoticeTimer();
          noticeTimerRef.current = setTimeout(() => {
            noticeTimerRef.current = null;
            if (mountedRef.current && scopeEpochRef.current === saveEpoch && credentialOwner() === saveOwner) {
              setSavedNotice(false);
            }
          }, 2000);
        }
      }
    }
  };

  return (
    <>
      {typeof liveExplainer === "boolean" && (
        <Row
          label={t("settings-assistantsettings.meeting_live_explainer")}
          hint={t("settings-assistantsettings.meeting_live_explainer_hint")}
          wrapHint
          wrapLabel
        >
          <Switch
            on={liveExplainer}
            disabled={disabled}
            onChange={(on) => void onSave({ meeting_live_explainer: on })}
            label={t("settings-assistantsettings.meeting_live_explainer")}
          />
        </Row>
      )}
      {(typeof liveExplainer === "boolean" || typeof liveExplainerContext === "string") && (
        <Row
          label={t("settings-assistantsettings.meeting_live_explainer_context")}
          hint={t("settings-assistantsettings.meeting_live_explainer_context_hint")}
          wrapHint
          wrapLabel
          stackOnNarrow
        >
          <div className="flex w-full max-w-md flex-col gap-2">
            <textarea
              rows={2}
              maxLength={MEETING_EXPLAINER_CONTEXT_MAX}
              value={activeDraft}
              disabled={disabled || activeSavingContext}
              aria-label={t("settings-assistantsettings.meeting_live_explainer_context")}
              placeholder={t("settings-assistantsettings.meeting_live_explainer_context_placeholder")}
              data-testid="meeting-live-explainer-context-input"
              onChange={(e) => {
                setDraft(e.target.value);
                if (activeSavedNotice) {
                  clearNoticeTimer();
                  setSavedNotice(false);
                }
              }}
              onKeyDown={(e) => {
                if ((e.metaKey || e.ctrlKey) && e.key === "Enter") {
                  e.preventDefault();
                  void commitContext();
                }
              }}
              className={`${settingsInputClass} h-auto min-h-14 w-full resize-y py-2 leading-relaxed`}
            />
            <div className="flex items-center justify-between gap-2">
              <span className="text-label text-ink-3 tabular-nums">
                {activeDraft.length}/{MEETING_EXPLAINER_CONTEXT_MAX}
              </span>
              <div className="flex items-center gap-2">
                {activeSavedNotice && (
                  <span className="text-label text-green" data-testid="meeting-live-explainer-context-saved">
                    {t("settings-assistantsettings.meeting_live_explainer_context_saved")}
                  </span>
                )}
                <Button
                  size="sm"
                  tone="secondary"
                  testId="meeting-live-explainer-context-save"
                  disabled={disabled || !dirty || activeSavingContext}
                  busy={activeSavingContext}
                  onClick={() => void commitContext()}
                >
                  {t("settings-assistantsettings.meeting_live_explainer_context_save")}
                </Button>
              </div>
            </div>
          </div>
        </Row>
      )}
      {typeof privateAskEnabled === "boolean" && (
        <Row
          label={t("settings-assistantsettings.meeting_private_ask_enabled")}
          hint={t("settings-assistantsettings.meeting_private_ask_enabled_hint")}
          wrapHint
          wrapLabel
        >
          <Switch
            on={askOn}
            disabled={disabled}
            onChange={(on) => void onSave({ meeting_private_ask_enabled: on })}
            label={t("settings-assistantsettings.meeting_private_ask_enabled")}
          />
        </Row>
      )}
      {askOn && (typeof privateAskMode === "string" || typeof privateAskEnabled === "boolean") && (
        <Row
          label={t("settings-assistantsettings.meeting_private_ask_mode")}
          hint={t("settings-assistantsettings.meeting_private_ask_mode_hint")}
          wrapHint
          wrapLabel
          stackOnNarrow
        >
          <select
            aria-label={t("settings-assistantsettings.meeting_private_ask_mode")}
            data-testid="meeting-private-ask-mode"
            className={`${settingsFieldClass} max-sm:w-full`}
            disabled={disabled}
            value={effectiveMode}
            onChange={(e) => void onSave({ meeting_private_ask_mode: e.target.value === "main_chat" ? "main_chat" : "direct" })}
          >
            <option value="direct">{t("settings-assistantsettings.meeting_private_ask_mode_direct")}</option>
            <option value="main_chat">{t("settings-assistantsettings.meeting_private_ask_mode_main_chat")}</option>
          </select>
        </Row>
      )}
    </>
  );
}
