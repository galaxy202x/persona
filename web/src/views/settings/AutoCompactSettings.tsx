import { useEffect, useId, useRef, useState, type FormEvent } from "react";
import { currentLanguage, t } from "../../i18n";
import { ApiError, errorText } from "../../lib/api";
import { Button } from "../../ui/atoms";
import { Group, Row, settingsFieldClass, SettingsHint, Switch } from "./SettingsParts";
import { SettingsChapter } from "./SettingsToc";

// Match assistant/{profile,profile_write,idle_compact_settings,main_compact_window}.go and
// assistantwire/idle_compaction.go. The Hub validates writes and owns the effective policy.
const IDLE_MINUTES = { min: 1, max: 1_440 };
const IDLE_TOKENS = { min: 10_000, max: 10_000_000 };
const NUMBERS = {
  main_compact_window: { defaultValue: 400_000, min: 100_000, max: 10_000_000, range: "range_main" },
  idle_auto_compact_minutes: { defaultValue: 30, ...IDLE_MINUTES, range: "range_minutes" },
  idle_auto_compact_tokens: { defaultValue: 300_000, ...IDLE_TOKENS, range: "range_tokens" },
  agy_idle_auto_compact_minutes: { defaultValue: 10, ...IDLE_MINUTES, range: "range_minutes" },
  agy_idle_auto_compact_tokens: { defaultValue: 200_000, ...IDLE_TOKENS, range: "range_tokens" },
  idle_release_minutes: { defaultValue: 20, min: 5, max: 55, range: "range_minutes" },
};
type NumberField = keyof typeof NUMBERS;
const NUMBER_FIELDS = Object.keys(NUMBERS) as NumberField[];
const IDLE_FIELDS = {
  idle_auto_compact: { minutes: "idle_auto_compact_minutes", tokens: "idle_auto_compact_tokens" },
  agy_idle_auto_compact: { minutes: "agy_idle_auto_compact_minutes", tokens: "agy_idle_auto_compact_tokens" },
} as const;
type ToggleField = keyof typeof IDLE_FIELDS;
const TOGGLE_FIELDS = Object.keys(IDLE_FIELDS) as ToggleField[];
const ALL_FIELDS: readonly (NumberField | ToggleField)[] = [...TOGGLE_FIELDS, ...NUMBER_FIELDS];
export type AutoCompactProfile = Partial<Record<NumberField, number> & Record<ToggleField, boolean>>;
export type AutoCompactDraft = Partial<Record<NumberField, string> & Record<ToggleField, boolean>>;
export interface AutoCompactDraftStore {
  read: () => AutoCompactDraft | null;
  write: (draft: AutoCompactDraft) => void;
  clear: () => void;
  subscribe: (listener: () => void) => () => void;
  isWriteRefused?: () => boolean;
  isSaveInFlight?: () => boolean;
  beginSave?: (fields: readonly (keyof AutoCompactProfile)[]) => unknown | null;
  finishSave?: (
    lease: unknown,
    outcome: { confirmed?: AutoCompactProfile; profile?: AutoCompactProfile; mainUnsupported?: boolean; writeRefused?: boolean },
  ) => AutoCompactDraft;
}
type Feedback = { kind: "idle" | "saving" | "saved" } | { kind: "error"; text: string };

function equalDrafts(a: AutoCompactDraft, b: AutoCompactDraft): boolean {
  return ALL_FIELDS.every((field) => a[field] === b[field]);
}

function evaluateDraft(
  draft: AutoCompactDraft,
  profile: AutoCompactProfile,
  readOnly: boolean,
  mainUnsupported: boolean,
) {
  const toggleOn = (field: ToggleField) => draft[field] ?? profile[field] ?? true;
  const hasToggle = (field: ToggleField) => typeof profile[field] === "boolean";
  const hasNumber = (field: NumberField) => field === "main_compact_window" ? !mainUnsupported : typeof profile[field] === "number";
  const canEditNumber = (field: NumberField) => {
    const toggle = TOGGLE_FIELDS.find((key) => field === IDLE_FIELDS[key].minutes || field === IDLE_FIELDS[key].tokens);
    return !readOnly && hasNumber(field) && (!toggle || toggleOn(toggle));
  };
  const savedNumber = (field: NumberField) => profile[field] ?? NUMBERS[field].defaultValue;
  const invalid = new Set<NumberField>();
  const patch: AutoCompactProfile = {};
  let hasUnsavedInputs = false;
  for (const toggle of TOGGLE_FIELDS) {
    if (hasToggle(toggle) && draft[toggle] !== undefined && draft[toggle] !== profile[toggle]) {
      hasUnsavedInputs = true;
      if (!readOnly) patch[toggle] = draft[toggle];
    }
  }
  for (const field of NUMBER_FIELDS) {
    const value = draft[field];
    if (value === undefined || !hasNumber(field)) continue;
    const trimmed = value.trim();
    const parsed = Number(trimmed);
    const { min, max } = NUMBERS[field];
    const valid = trimmed !== "" && Number.isInteger(parsed)
      && ((parsed >= min && parsed <= max) || (field === "main_compact_window" && parsed === 0));
    if (!valid || parsed !== savedNumber(field)) hasUnsavedInputs = true;
    if (!canEditNumber(field)) continue;
    if (!valid) invalid.add(field);
    else if (parsed !== savedNumber(field)) patch[field] = parsed;
  }
  const fields = Object.keys(patch) as (keyof AutoCompactProfile)[];
  return { patch, invalid, fields, hasChangesOrErrors: fields.length > 0 || invalid.size > 0, hasUnsavedInputs };
}

function confirmedFields(patch: AutoCompactProfile, saved: AutoCompactProfile): AutoCompactProfile {
  const out: AutoCompactProfile = {};
  for (const field of Object.keys(patch) as (keyof AutoCompactProfile)[]) {
    if (!Object.prototype.hasOwnProperty.call(saved, field)) continue;
    const actual = saved[field];
    if (actual !== patch[field]) continue;
    if ((TOGGLE_FIELDS as readonly string[]).includes(field)) {
      if (typeof actual === "boolean") out[field as ToggleField] = actual;
    } else if (typeof actual === "number" && Number.isFinite(actual)) {
      out[field as NumberField] = actual;
    }
  }
  return out;
}

function NumericSetting({ field, label, value, invalid, disabled, onChange }: {
  field: NumberField; label: string; value: string; invalid: boolean; disabled: boolean; onChange: (value: string) => void;
}) {
  const hintId = useId();
  const { min, max, range } = NUMBERS[field];
  const locale = currentLanguage();
  const hint = t(`settings-autocompact.${range}`, { min: min.toLocaleString(locale), max: max.toLocaleString(locale) });
  return (
    <Row label={<span className="whitespace-normal">{label}</span>} wrapHint hint={
      <span id={hintId} className={invalid ? "text-red" : undefined}>
        {invalid ? t("settings-autocompact.number_invalid", { range: hint }) : hint}
      </span>
    }>
      <input type="number" inputMode="numeric" step={1} min={field === "main_compact_window" ? 0 : min} max={max}
        className={`w-28 ${settingsFieldClass}`} aria-label={label} aria-describedby={hintId} aria-invalid={invalid || undefined}
        value={value} disabled={disabled} onChange={(event) => onChange(event.target.value)} />
    </Row>
  );
}

export function AutoCompactSettings({ profile, readOnly, readOnlySession = false, onSave, draftStore, onRecoveredDraft }: {
  profile: AutoCompactProfile;
  readOnly: boolean;
  readOnlySession?: boolean;
  onSave: (patch: AutoCompactProfile) => Promise<AutoCompactProfile>;
  /** Optional isolated draft adapter for Settings v2; omitted by legacy AssistantSettings so its chunk stays standalone. */
  draftStore?: AutoCompactDraftStore;
  onRecoveredDraft?: (hasRecoveredDraft: boolean) => void;
}) {
  const [initialDraft] = useState(() => {
    if (!draftStore) return { draft: {} as AutoCompactDraft, recovered: false };
    const stored = draftStore.read();
    if (!stored) return { draft: {} as AutoCompactDraft, recovered: false };
    if (!draftStore.isSaveInFlight?.() && !evaluateDraft(stored, profile, false, false).hasUnsavedInputs) {
      draftStore.clear();
      return { draft: {} as AutoCompactDraft, recovered: false };
    }
    return { draft: stored, recovered: true };
  });
  const [draft, setDraft] = useState<AutoCompactDraft>(initialDraft.draft);
  const [recovered, setRecovered] = useState(initialDraft.recovered);
  const [feedback, setFeedback] = useState<Feedback>({ kind: "idle" });
  const [mainUnsupported, setMainUnsupported] = useState(false);
  const [writeRefused, setWriteRefused] = useState(() => draftStore?.isWriteRefused?.() ?? false);
  const [remoteInFlight, setRemoteInFlight] = useState(() => draftStore?.isSaveInFlight?.() ?? false);
  const draftRef = useRef<AutoCompactDraft>(initialDraft.draft);
  const profileRef = useRef(profile);
  profileRef.current = profile;
  const mainUnsupportedRef = useRef(mainUnsupported);
  mainUnsupportedRef.current = mainUnsupported;
  const mountedRef = useRef(true);
  const savingRef = useRef(false);
  const selfWritingRef = useRef(false);
  const formRef = useRef<HTMLFormElement>(null);
  const localSaving = feedback.kind === "saving";
  const anySaving = localSaving || remoteInFlight;
  const effectiveReadOnly = readOnly || writeRefused;
  const showDraftValues = !readOnly || writeRefused;

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    if (!draftStore) return;
    return draftStore.subscribe(() => {
      if (!mountedRef.current) return;
      if (draftStore.isWriteRefused) setWriteRefused(draftStore.isWriteRefused());
      const inFlight = draftStore.isSaveInFlight?.() ?? false;
      setRemoteInFlight(!savingRef.current && inFlight);
      if (selfWritingRef.current || savingRef.current) return;
      const latest = draftStore.read();
      if (!latest) {
        draftRef.current = {};
        setDraft({});
        setRecovered(false);
      } else {
        const prev = draftRef.current;
        const changed = !equalDrafts(prev, latest);
        draftRef.current = latest;
        setDraft(latest);
        if (changed) {
          const addedOrEdited = Object.entries(latest).some(([k, v]) => prev[k as keyof AutoCompactDraft] !== v);
          if (addedOrEdited) setRecovered(true);
        }
      }
    });
  }, [draftStore]);

  const toggleOn = (field: ToggleField) => (showDraftValues ? draft[field] : undefined) ?? profile[field] ?? true;
  const hasToggle = (field: ToggleField) => typeof profile[field] === "boolean";
  // Even a current Hub omits the main window until it is set. The other seven are always effective values.
  const hasNumber = (field: NumberField) => field === "main_compact_window" ? !mainUnsupported : typeof profile[field] === "number";
  const canEditNumber = (field: NumberField) => {
    const toggle = TOGGLE_FIELDS.find((key) => field === IDLE_FIELDS[key].minutes || field === IDLE_FIELDS[key].tokens);
    return !effectiveReadOnly && hasNumber(field) && (!toggle || toggleOn(toggle));
  };
  const savedNumber = (field: NumberField) => profile[field] ?? NUMBERS[field].defaultValue;
  const displayedNumber = (field: NumberField) => {
    const toggle = TOGGLE_FIELDS.find((key) => field === IDLE_FIELDS[key].minutes || field === IDLE_FIELDS[key].tokens);
    const keepDraftValue = hasNumber(field) && (!toggle || toggleOn(toggle)) && showDraftValues;
    return keepDraftValue ? (draft[field] ?? String(savedNumber(field))) : String(savedNumber(field));
  };

  const { patch, invalid, fields, hasUnsavedInputs } = evaluateDraft(draft, profile, effectiveReadOnly, mainUnsupported);
  const hasRetainedDraft = hasUnsavedInputs;
  const canSave = !effectiveReadOnly && !anySaving && fields.length > 0 && invalid.size === 0;
  const permissionLocked = readOnlySession || writeRefused;
  const legacy = !permissionLocked && (readOnly || NUMBER_FIELDS.some((field) => !hasNumber(field)) || TOGGLE_FIELDS.some((toggle) => !hasToggle(toggle)));

  useEffect(() => {
    onRecoveredDraft?.(recovered && hasRetainedDraft);
  }, [onRecoveredDraft, recovered, hasRetainedDraft]);

  const persistDraftStore = (next: AutoCompactDraft, nextProfile = profile, nextUnsupported = mainUnsupported): AutoCompactDraft => {
    if (!draftStore) return next;
    selfWritingRef.current = true;
    try {
      if (draftStore.isSaveInFlight?.() || evaluateDraft(next, nextProfile, false, nextUnsupported).hasUnsavedInputs) {
        draftStore.write(next);
        return next;
      }
      draftStore.clear();
      return {};
    } finally {
      selfWritingRef.current = false;
    }
  };

  const edit = (change: AutoCompactDraft) => {
    if (effectiveReadOnly || savingRef.current) return;
    const merged = { ...draftRef.current, ...change };
    const stored = persistDraftStore(merged);
    draftRef.current = stored;
    setDraft(stored);
    if (draftStore && !Object.keys(stored).length) setRecovered(false);
    setFeedback({ kind: "idle" });
  };

  const discard = () => {
    if (savingRef.current || draftStore?.isSaveInFlight?.()) return;
    draftRef.current = {};
    setDraft({});
    setRecovered(false);
    setFeedback({ kind: "idle" });
    if (draftStore) {
      selfWritingRef.current = true;
      try {
        draftStore.clear();
      } finally {
        selfWritingRef.current = false;
      }
    }
  };

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (effectiveReadOnly || !canSave || savingRef.current) return;
    const submittedPatch = { ...patch };
    const submittedFields = [...fields];
    let lease: unknown = null;
    if (draftStore?.beginSave) {
      lease = draftStore.beginSave(submittedFields);
      if (!lease) {
        setRemoteInFlight(true);
        return;
      }
    }
    savingRef.current = true;
    setRemoteInFlight(false);
    setFeedback({ kind: "saving" });
    let settled = false;
    try {
      const result = await onSave(submittedPatch);
      const validReply = !!result && typeof result === "object" && !Array.isArray(result);
      const confirmed = validReply ? confirmedFields(submittedPatch, result) : {};
      const allConfirmed = validReply && submittedFields.every((field) => Object.prototype.hasOwnProperty.call(confirmed, field));
      const nextUnsupported = mainUnsupportedRef.current
        || (validReply
          && typeof profileRef.current.main_compact_window !== "number"
          && submittedPatch.main_compact_window !== undefined
          && result.main_compact_window == null);
      let remaining: AutoCompactDraft = allConfirmed ? {} : draftRef.current;
      if (draftStore?.finishSave && lease) {
        selfWritingRef.current = true;
        try {
          remaining = draftStore.finishSave(lease, {
            confirmed,
            profile: profileRef.current,
            mainUnsupported: nextUnsupported,
          });
          settled = true;
        } finally {
          selfWritingRef.current = false;
        }
      } else if (draftStore && allConfirmed) {
        selfWritingRef.current = true;
        try {
          draftStore.clear();
        } finally {
          selfWritingRef.current = false;
        }
      }
      if (!mountedRef.current) return;
      if (nextUnsupported && !mainUnsupportedRef.current) setMainUnsupported(true);
      if (draftStore || allConfirmed) {
        draftRef.current = remaining;
        setDraft(remaining);
        if (!Object.keys(remaining).length) setRecovered(false);
      }
      if (!allConfirmed) {
        setFeedback({ kind: "error", text: t("settings-autocompact.unconfirmed") });
        return;
      }
      setFeedback({ kind: "saved" });
    } catch (error) {
      const forbidden = error instanceof ApiError && error.status === 403;
      if (draftStore?.finishSave && lease) {
        selfWritingRef.current = true;
        try {
          draftStore.finishSave(lease, { writeRefused: forbidden });
          settled = true;
        } finally {
          selfWritingRef.current = false;
        }
      }
      if (!mountedRef.current) return;
      if (draftStore && forbidden) setWriteRefused(true);
      setFeedback({ kind: "error", text: t("settings-autocompact.save_error", { error: errorText(error) }) });
    } finally {
      if (!settled && draftStore?.finishSave && lease) {
        selfWritingRef.current = true;
        try {
          draftStore.finishSave(lease, {});
        } finally {
          selfWritingRef.current = false;
        }
      }
      savingRef.current = false;
      if (mountedRef.current && draftStore?.isSaveInFlight) {
        setRemoteInFlight(draftStore.isSaveInFlight());
      }
    }
  }

  function numberRow(field: NumberField, label: string) {
    const editable = canEditNumber(field);
    return <NumericSetting field={field} label={label} value={displayedNumber(field)}
      invalid={invalid.has(field)} disabled={!editable || localSaving} onChange={(value) => edit({ [field]: value })} />;
  }

  function idleRows(toggle: ToggleField, label: string) {
    const { minutes, tokens } = IDLE_FIELDS[toggle];
    return <>
      <Row label={<span className="whitespace-normal">{label}</span>}>
        <Switch on={toggleOn(toggle)} onChange={(on) => edit({ [toggle]: on })} label={label}
          disabled={effectiveReadOnly || !hasToggle(toggle) || localSaving} />
      </Row>
      {numberRow(minutes, t("settings-autocompact.idle_minutes"))}
      {numberRow(tokens, t("settings-autocompact.context_tokens"))}
    </>;
  }

  return (
    <SettingsChapter id="auto-compaction" title={t("settings-autocompact.title")}>
      <form ref={formRef} noValidate onSubmit={(event) => void submit(event)}>
        {recovered && hasRetainedDraft && (
          <div data-compaction-draft-recovered="" className="mb-3 flex flex-wrap items-center justify-between gap-2 rounded-control border border-line bg-inset px-3 py-2 text-submeta text-ink-2">
            <span>{t("settings-autocompact.draft_recovered")}</span>
            <div className="flex shrink-0 items-center gap-1.5">
              {!effectiveReadOnly && (
                <Button size="sm" tone="secondary" className="pointer-coarse:min-h-11" data-compaction-draft-continue="" disabled={localSaving} onClick={() => {
                  setRecovered(false);
                  formRef.current?.querySelector<HTMLElement>('[aria-invalid="true"], input:not([disabled]), [role="switch"]:not([disabled])')?.focus();
                }}>{t("settings-autocompact.draft_continue")}</Button>
              )}
              <Button size="sm" tone="quiet" className="pointer-coarse:min-h-11" data-compaction-draft-discard="" disabled={anySaving} onClick={discard}>
                {t("settings-autocompact.draft_discard")}
              </Button>
            </div>
          </div>
        )}
        {permissionLocked && <SettingsHint caution>{t("settings-autocompact.read_only")}</SettingsHint>}
        {legacy && <SettingsHint caution>{t("settings-autocompact.legacy")}</SettingsHint>}
        <Group anchor="main-compact-window" title={t("settings-autocompact.main_title")} footer={t("settings-autocompact.main_hint")}>
          {numberRow("main_compact_window", t("settings-autocompact.main_window"))}
        </Group>
        <Group anchor="idle-auto-compact" title={t("settings-autocompact.idle_title")} footer={t("settings-autocompact.idle_hint")}>
          {idleRows("idle_auto_compact", t("settings-autocompact.idle_enabled"))}
        </Group>
        <Group anchor="agy-idle-auto-compact" title={t("settings-autocompact.agy_title")} footer={t("settings-autocompact.agy_hint")}>
          {idleRows("agy_idle_auto_compact", t("settings-autocompact.agy_enabled"))}
        </Group>
        <Group anchor="idle-release" title={t("settings-autocompact.release_title")} footer={t("settings-autocompact.release_hint")}>
          {numberRow("idle_release_minutes", t("settings-autocompact.release_minutes"))}
        </Group>
        {(!draftStore || !effectiveReadOnly || hasRetainedDraft || anySaving || feedback.kind === "saved") && (
          <div className="flex flex-wrap items-center justify-end gap-2">
            <span role="status" className="text-submeta text-ink-3">
              {anySaving ? t("settings-autocompact.saving") : feedback.kind === "saved" ? t("settings-autocompact.saved") : ""}
            </span>
            {hasRetainedDraft && <Button tone="quiet" className="min-h-11" disabled={anySaving} onClick={discard}>{t("common.cancel")}</Button>}
            {(!draftStore || !effectiveReadOnly) && (
              <Button type="submit" tone="primary" className="min-h-11" busy={anySaving} disabled={!canSave}>{t("settings-autocompact.save")}</Button>
            )}
          </div>
        )}
        {feedback.kind === "error" && <SettingsHint alert>{feedback.text}</SettingsHint>}
      </form>
    </SettingsChapter>
  );
}
