// Settings › Assistant › Meeting Transcription (the web calls plan's M12; the hub's settings,
// docs/protocol/protocol.md "Meeting conversation (#3862)" phase 5, shared with the iPhone's Settings › Meetings): which
// speech service transcribes meetings on the hub (`meeting_transcription_extension`: Built-In, or an installed
// `transcription` contribution) and the glossary it is told to prefer (`meeting_glossary`: at most 200 terms of 40
// characters). Each row only where the hub's settings carry it; a change is the hub's once it answers with it.
import { useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { useChosenManager } from "../../lib/manager-choice";
import { Button, Dialog } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Row, settingsInputClass } from "./SettingsParts";

/** An installed extension and the transcription contributions it offers. */
export interface SpeechService {
  id: string;
  name: string;
  manager?: string;
  contributes?: { transcription?: string[] };
}

/** The glossary's limits, as the hub keeps them. */
export const GLOSSARY_MOST = 200;
export const TERM_MOST = 40;

export function MeetingServiceRow({ value, services, manager, disabled, onChange }: {
  value: string; services: readonly SpeechService[]; manager: string; disabled: boolean; onChange: (v: string) => void;
}) {
  const options = services
    .filter((ext) => !ext.manager || ext.manager === manager)
    .flatMap((ext) => (ext.contributes?.transcription ?? []).map((id) => ({ value: `${ext.id}/${id}`, label: (ext.contributes?.transcription?.length ?? 0) > 1 ? `${ext.name} · ${id}` : ext.name })));
  const missing = value !== "" && !options.some((o) => o.value === value);
  return (
    <Row label={t("settings-assistantsettings.meeting_service")}>
      <select aria-label={t("settings-assistantsettings.meeting_service")} data-testid="meeting-service" className={settingsInputClass} disabled={disabled} value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="">{t("settings-assistantsettings.meeting_service_built_in")}</option>
        {options.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
        {missing && <option value={value}>{t("settings-assistantsettings.dictation_service_missing")}</option>}
      </select>
    </Row>
  );
}

export function MeetingGlossaryRow({ terms, disabled, onSave }: { terms: readonly string[]; disabled: boolean; onSave: (terms: string[]) => Promise<boolean> }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const chosen = useChosenManager();
  const scopeKey = JSON.stringify([owner, chosen]);
  const [renderedScope, setRenderedScope] = useState(scopeKey);
  const [editing, setEditing] = useState<string[] | null>(null);
  const [draft, setDraft] = useState("");
  const [saving, setSaving] = useState(false);

  if (renderedScope !== scopeKey) {
    setRenderedScope(scopeKey);
    setEditing(null);
    setDraft("");
    setSaving(false);
  }
  const activeEditing = renderedScope === scopeKey ? editing : null;
  const activeDraft = renderedScope === scopeKey ? draft : "";
  const activeSaving = renderedScope === scopeKey ? saving : false;

  const mountedRef = useRef(false);
  const prevScopeRef = useRef(scopeKey);
  const scopeEpochRef = useRef(0);
  const dialogEpochRef = useRef(0);
  const savingRef = useRef(false);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useLayoutEffect(() => {
    if (prevScopeRef.current !== scopeKey) {
      prevScopeRef.current = scopeKey;
      scopeEpochRef.current++;
      dialogEpochRef.current++;
      savingRef.current = false;
    }
  }, [scopeKey]);

  const openEditor = () => {
    if (disabled || savingRef.current) return;
    dialogEpochRef.current++;
    setEditing([...terms]);
    setDraft("");
  };
  const closeEditor = () => {
    if (savingRef.current || activeSaving) return;
    dialogEpochRef.current++;
    setEditing(null);
    setDraft("");
  };
  const add = () => {
    if (savingRef.current || activeSaving) return;
    const term = activeDraft.trim();
    if (!term || !activeEditing) return;
    if (!activeEditing.some((x) => x.toLowerCase() === term.toLowerCase()) && activeEditing.length < GLOSSARY_MOST) {
      setEditing([...activeEditing, term.slice(0, TERM_MOST)]);
    }
    setDraft("");
  };
  const save = async () => {
    const saveOwner = credentialOwner();
    if (!activeEditing || disabled || savingRef.current || activeSaving || saveOwner !== owner) return;
    const saveScopeEpoch = scopeEpochRef.current;
    const saveDialogEpoch = dialogEpochRef.current;
    const snapshot = [...activeEditing];
    savingRef.current = true;
    setSaving(true);
    let ok = false;
    try {
      ok = await onSave(snapshot);
    } catch {
      ok = false;
    } finally {
      if (scopeEpochRef.current === saveScopeEpoch && credentialOwner() === saveOwner) {
        savingRef.current = false;
      }
      if (
        mountedRef.current
        && scopeEpochRef.current === saveScopeEpoch
        && dialogEpochRef.current === saveDialogEpoch
        && credentialOwner() === saveOwner
      ) {
        setSaving(false);
        if (ok) {
          setEditing(null);
          setDraft("");
        }
      }
    }
  };
  return (
    <>
      <Row label={t("settings-assistantsettings.meeting_glossary")}>
        <div className="flex min-w-0 items-center gap-2">
          <span className="truncate text-meta text-ink-2" data-testid="meeting-glossary-count">
            {terms.length ? t("settings-assistantsettings.meeting_glossary_count", { count: terms.length }) : t("settings-assistantsettings.meeting_glossary_none")}
          </span>
          <Button size="sm" testId="meeting-glossary-edit" disabled={disabled} onClick={openEditor}>
            {t("settings-assistantsettings.meeting_glossary_edit")}
          </Button>
        </div>
      </Row>
      <Dialog
        open={activeEditing !== null}
        onClose={closeEditor}
        title={t("settings-assistantsettings.meeting_glossary_title")}
        width={460}
        footer={
          <>
            <Button tone="quiet" disabled={activeSaving} onClick={closeEditor}>{t("settings-assistantsettings.meeting_glossary_cancel")}</Button>
            <Button tone="primary" testId="meeting-glossary-save" busy={activeSaving} disabled={disabled || activeSaving} onClick={() => void save()}>{t("settings-assistantsettings.meeting_glossary_save")}</Button>
          </>
        }
      >
        <p className="mb-3 text-meta leading-relaxed text-ink-2">{t("settings-assistantsettings.meeting_glossary_hint", { most: GLOSSARY_MOST, chars: TERM_MOST })}</p>
        <form className="mb-3 flex items-center gap-2" onSubmit={(e) => { e.preventDefault(); add(); }}>
          <input
            value={activeDraft}
            disabled={activeSaving}
            onChange={(e) => setDraft(e.target.value)}
            maxLength={TERM_MOST}
            placeholder={t("settings-assistantsettings.meeting_glossary_placeholder")}
            aria-label={t("settings-assistantsettings.meeting_glossary_placeholder")}
            data-testid="meeting-glossary-input"
            className={`${settingsInputClass} min-w-0 flex-1`}
          />
          <Button type="submit" disabled={activeSaving || !activeDraft.trim() || (activeEditing?.length ?? 0) >= GLOSSARY_MOST}>{t("settings-assistantsettings.meeting_glossary_add")}</Button>
        </form>
        <ul className="flex max-h-64 flex-wrap gap-1.5 overflow-y-auto" data-testid="meeting-glossary-terms">
          {(activeEditing ?? []).map((term) => (
            <li key={term} className="flex items-center gap-1 rounded-full bg-field py-1 pl-3 pr-1 text-meta text-ink">
              <span className="max-w-60 truncate">{term}</span>
              <button type="button" disabled={activeSaving} aria-label={t("settings-assistantsettings.meeting_glossary_remove", { term })} onClick={() => !savingRef.current && setEditing((e) => e?.filter((x) => x !== term) ?? null)}
                className="flex size-5 items-center justify-center rounded-full text-ink-3 hover:bg-hover disabled:opacity-50">
                <Icon name="x" size={11} stroke={2.2} />
              </button>
            </li>
          ))}
        </ul>
      </Dialog>
    </>
  );
}
