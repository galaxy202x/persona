// Settings › Model providers › Import (#2455, #5024): pick a computer, preview the providers its claude aliases add up to
// (~/.zshrc, ~/.bashrc, ~/.bash_aliases; GET /api/v1/launchers/import), tick some, choose for a group whose aliases differ in more than the
// model whether each alias becomes a provider of its own, and import them (POST), optionally hiding the imported aliases in
// Persona. The keys never come to the browser: the hub reads them again from that computer and keeps them sealed. Opened
// for one alias the wizard found (#5193), it starts on that alias's computer and reads only that alias (`alias` on both).
import { useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { api, credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import {
  importBrings,
  importCanSplit,
  importCount,
  importDiffers,
  importErrorText,
  importFrom,
  importLeftOut,
  importMerges,
  importOutcome,
  importRow,
  importSources,
  importStays,
  importSummary,
  type ImportedProvider,
  type ImportResult,
} from "../../lib/providers";
import { useStore } from "../../lib/store";
import { Button, cx, Dialog, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Pill } from "./SettingsParts";
import { CheckMark, ChoiceRows, INPUT, Labelled } from "./ProviderFields";
import { formatList, t } from "../../i18n";

const EMPTY_SET = new Set<string>();

export function ProviderImport({ open, onClose, onImported, machine: start, alias }: {
  open: boolean;
  onClose: () => void;
  onImported: () => void;
  /** The computer to start on (else the first online one). */
  machine?: string;
  /** Only this alias is read and imported. */
  alias?: string;
}) {
  const machines = useStore((s) => s.machines);
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [renderedOwner, setRenderedOwner] = useState(owner);
  const [machine, setMachine] = useState("");
  const [lastStart, setLastStart] = useState<{ open: boolean; start: string | undefined }>({ open, start });
  const [list, setList] = useState<ImportedProvider[] | null>(null);
  const [error, setError] = useState("");
  const [picked, setPicked] = useState<Set<string>>(() => new Set());
  // the groups left on "A provider for each alias" (all that offer the choice, at first)
  const [split, setSplit] = useState<Set<string>>(() => new Set());
  const [hide, setHide] = useState(true);
  const [busy, setBusy] = useState(false);

  if (renderedOwner !== owner) {
    setRenderedOwner(owner);
    setMachine("");
    setBusy(false);
  }
  if (lastStart.open !== open || lastStart.start !== start) {
    setLastStart({ open, start });
    if (open && start) setMachine(start);
  }

  const defaultMachine = machines.find((x) => x.online)?.id || machines[0]?.id || "";
  const activePickedMachine = renderedOwner === owner ? (lastStart.open === open && lastStart.start === start ? machine : (open && start ? start : machine)) : "";
  const resolvedMachine =
    activePickedMachine && machines.some((x) => x.id === activePickedMachine)
      ? activePickedMachine
      : start && (!machines.length || machines.some((x) => x.id === start))
        ? start
        : defaultMachine;

  const previewKey = JSON.stringify([open, resolvedMachine, alias ?? "", owner]);
  const [renderedPreview, setRenderedPreview] = useState(previewKey);
  if (renderedPreview !== previewKey) {
    setRenderedPreview(previewKey);
    setList(null);
    setError("");
    setPicked(new Set());
    setSplit(new Set());
    setHide(true);
  }

  const activeList = renderedPreview === previewKey ? list : null;
  const activeError = renderedPreview === previewKey ? error : "";
  const activePicked = renderedPreview === previewKey ? picked : EMPTY_SET;
  const activeSplit = renderedPreview === previewKey ? split : EMPTY_SET;
  const activeHide = renderedPreview === previewKey ? hide : true;
  const activeBusy = renderedOwner === owner ? busy : false;

  const pending = useRef(false);
  const ownerEpochRef = useRef(0);
  const view = useRef<{ open: boolean; owner: string } | null>(null);
  const getCtrlRef = useRef<AbortController | null>(null);
  const onCloseRef = useRef(onClose);
  const onImportedRef = useRef(onImported);
  const hideId = useId();

  useLayoutEffect(() => {
    onCloseRef.current = onClose;
    onImportedRef.current = onImported;
  });

  // Settings keeps this mounted across openings. Only the requesting view may close or show an inline error.
  useLayoutEffect(() => {
    view.current = { open, owner };
    return () => {
      view.current = null;
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    };
  }, [open, resolvedMachine, alias, start, owner]);

  useLayoutEffect(() => {
    ownerEpochRef.current++;
    pending.current = false;
    getCtrlRef.current?.abort();
    getCtrlRef.current = null;
    return () => {
      ownerEpochRef.current++;
      pending.current = false;
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    };
  }, [owner]);

  useEffect(() => {
    if (!open || !resolvedMachine || credentialOwner() !== owner) return;
    const ac = new AbortController();
    getCtrlRef.current = ac;
    const currentView = view.current;
    const isCurrent = () => !ac.signal.aborted && view.current === currentView && credentialOwner() === owner;

    api<{ providers?: ImportedProvider[] }>(
      `/launchers/import?machine=${encodeURIComponent(resolvedMachine)}${alias ? `&alias=${encodeURIComponent(alias)}` : ""}`,
      { signal: ac.signal },
    )
      .then((r) => {
        if (!isCurrent()) return;
        const ps = r.providers ?? [];
        setList(ps);
        setPicked(new Set(ps.map((p) => p.name)));
        setSplit(new Set(ps.filter(importCanSplit).map((p) => p.name)));
        setHide(true);
      })
      .catch((e) => {
        if (!isCurrent()) return;
        setError(importErrorText(e));
        setList([]);
      })
      .finally(() => {
        if (getCtrlRef.current === ac) getCtrlRef.current = null;
      });
    return () => {
      ac.abort();
      if (getCtrlRef.current === ac) getCtrlRef.current = null;
    };
  }, [open, resolvedMachine, alias, owner, previewKey]);

  const flip = (set: (f: (s: Set<string>) => Set<string>) => void, name: string, on?: boolean) =>
    set((s) => {
      const n = new Set(s);
      if (on ?? !n.has(name)) n.add(name);
      else n.delete(name);
      return n;
    });

  const items = activeList ?? [];
  const count = importCount(items, activePicked, activeSplit);
  const sources = importSources(items, activePicked, activeSplit).filter((s) => s.hide !== "none");
  const hiding = sources.filter((s) => s.hide === "ok").map((s) => s.alias);
  const staying = sources.filter((s) => s.hide !== "ok");
  // the note on merging only when this import will merge something, as picked and chosen
  const merges = importMerges(items, activePicked, activeSplit);

  const confirm = async () => {
    const from = view.current;
    if (pending.current || !from?.open || count === 0 || !resolvedMachine || credentialOwner() !== owner) return;
    const targetOwner = owner;
    const startedOwnerEpoch = ownerEpochRef.current;
    const targetMachine = resolvedMachine;
    const computer = machines.find((m) => m.id === targetMachine)?.name || targetMachine;
    const sameOwner = () => credentialOwner() === targetOwner;
    const sameOwnerInstance = () => startedOwnerEpoch === ownerEpochRef.current && sameOwner();
    // Closing or changing the preview does not cancel the POST. Keep one import in flight per owner until it settles.
    pending.current = true;
    setBusy(true);
    setError("");
    try {
      const chosen = items.filter((p) => activePicked.has(p.name));
      const r = await api<ImportResult>("/launchers/import", {
        method: "POST",
        json: {
          machine: targetMachine,
          providers: chosen.map((p) => p.name),
          split: chosen.filter((p) => activeSplit.has(p.name) && importCanSplit(p)).map((p) => p.name),
          hide_aliases: sources.length > 0 && activeHide,
          ...(alias ? { alias } : {}),
        },
      });
      if (!sameOwner()) return;
      toast(importSummary(r), "ok");
      if (view.current && sameOwnerInstance()) onImportedRef.current();
      if (view.current === from && sameOwnerInstance()) onCloseRef.current();
    } catch (e) {
      if (!sameOwner()) return;
      if (view.current === from && sameOwnerInstance()) setError(importErrorText(e));
      else toast(t("settings-providerimport.failed_from", { computer, error: importErrorText(e) }), "error");
    } finally {
      if (sameOwnerInstance()) {
        pending.current = false;
        if (view.current) setBusy(false);
      }
    }
  };

  return (
    <Dialog
      open={open}
      onClose={onClose}
      width={560}
      title={t("settings-providerimport.title")}
      footer={
        <>
          <Button tone="quiet" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <span className="flex-1" />
          <Button tone="primary" busy={activeBusy} disabled={!items.length || count === 0} onClick={() => void confirm()}>
            {count ? t("settings-providerimport.import_count", { count }) : t("settings-providerimport.import")}
          </Button>
        </>
      }
    >
      {machines.length === 0 ? (
        <p className="py-6 text-center text-[12.5px] leading-relaxed text-ink-3">{t("settings-providerimport.no_computers")}</p>
      ) : (
        <div className="flex flex-col gap-3">
          <Labelled label={t("settings-providerimport.computer")} hint={t("settings-providerimport.computer_hint")}>
            <select value={resolvedMachine} onChange={(e) => setMachine(e.target.value)} aria-label={t("settings-providerimport.computer")} className={INPUT}>
              {machines.map((m) => (
                <option key={m.id} value={m.id}>
                  {m.name}
                  {m.online ? "" : t("settings-providerimport.offline_suffix")}
                </option>
              ))}
            </select>
          </Labelled>
          {!activeList && !activeError && <Loading />}
          {activeError && (
            <p role="alert" className="flex items-start gap-1.5 text-[12.5px] text-red">
              <Icon name="warning" size={13} stroke={2.2} className="mt-0.5 shrink-0" />
              {activeError}
            </p>
          )}
          {activeList && !activeError && activeList.length === 0 && <p className="py-6 text-center text-[12.5px] text-ink-3">{t("settings-providerimport.empty")}</p>}
          {activeList && activeList.length > 0 && (
            <ul aria-label={t("settings-providerimport.list_label")} className="overflow-hidden rounded-card bg-surface shadow-btn">
              {activeList.map((p) => (
                <ImportItem key={p.name} p={p} on={activePicked.has(p.name)} split={activeSplit.has(p.name)}
                  onToggle={() => flip(setPicked, p.name)} onSplit={(on) => flip(setSplit, p.name, on)} />
              ))}
            </ul>
          )}
          {activeList && sources.length > 0 && (
            <div className="overflow-hidden rounded-card bg-surface shadow-btn">
              <button type="button" role="checkbox" aria-checked={activeHide} onClick={() => setHide((h) => !h)} data-import-hide
                aria-labelledby={`${hideId}-label`} aria-describedby={`${hideId}-hint`}
                className="touch-hit flex w-full items-start gap-3 px-3 py-2.5 text-left transition-colors hover:bg-hover">
                <CheckMark on={activeHide} className="mt-0.5" />
                <span className="min-w-0 flex-1">
                  <span id={`${hideId}-label`} className="block text-[13px] font-medium text-ink">{t("settings-providerimport.hide")}</span>
                  <span id={`${hideId}-hint`} className="mt-0.5 block text-[11.5px] leading-relaxed text-ink-3">{t("settings-providerimport.hide_hint")}</span>
                </span>
              </button>
              {activeHide && (
                <div className="flex flex-col gap-1 pr-3 pb-2.5 pl-10 text-[11.5px] leading-relaxed text-ink-3" data-import-stays>
                  {hiding.length > 0 && <p className="text-ink-2">{t("settings-providerimport.hide_which", { aliases: formatList(hiding) })}</p>}
                  {staying.map((s) => (
                    <p key={s.alias}>{importStays(s)}</p>
                  ))}
                </div>
              )}
            </div>
          )}
          {merges && <p className="text-[11.5px] text-ink-3">{t("settings-providerimport.merge_note")}</p>}
        </div>
      )}
    </Dialog>
  );
}

/** What one provider brings along and leaves out of its aliases' variables, a line each. */
function EnvLines({ p }: { p: ImportedProvider }) {
  const brings = importBrings(p);
  return (
    <>
      {brings && <p className="break-words">{brings}</p>}
      {importLeftOut(p).map((l) => (
        <p key={l} className="break-words">{l}</p>
      ))}
    </>
  );
}

const hasEnvLines = (p: ImportedProvider) => !!p.env_names?.length || !!p.skipped_env?.length;

/** One group of the preview: the tick and its summary, then what it brings and leaves out, and, when its aliases differ in
 *  more than the model, the choice between a provider for each alias (each listed with its own variables) and one
 *  provider (the first alias's settings). */
function ImportItem({ p, on, split, onToggle, onSplit }: { p: ImportedProvider; on: boolean; split: boolean; onToggle: () => void; onSplit: (on: boolean) => void }) {
  const choice = importCanSplit(p);
  const parts = choice && split;
  const r = importRow(p, split);
  const from = importFrom(p);
  const detail = choice || hasEnvLines(p);
  return (
    <li className="border-b border-line last:border-b-0">
      <button type="button" role="checkbox" aria-checked={on} onClick={onToggle} data-import={p.name}
        className="touch-hit flex w-full items-start gap-3 px-3 py-2.5 text-left transition-colors hover:bg-hover">
        <CheckMark on={on} className="mt-0.5" />
        <span className="min-w-0 flex-1">
          <span className="flex min-w-0 items-center gap-2">
            <span className="truncate font-mono text-[13px] font-medium text-ink">{r.name}</span>
            <Pill tone={r.merge ? undefined : "accent"}>{r.action}</Pill>
          </span>
          <span className="mt-0.5 flex min-w-0 flex-wrap gap-x-2 text-[11.5px] text-ink-3">
            <span className="truncate">{r.host}</span>
            <span className="tabular-nums">{r.models}</span>
            {from.map((f) => (
              <span key={f} className="truncate">{f}</span>
            ))}
          </span>
        </span>
      </button>
      {detail && (
        <div className={cx("flex flex-col gap-1.5 pr-3 pb-2.5 pl-10 text-[11.5px] leading-relaxed text-ink-3", !on && "opacity-60")} data-import-detail={p.name}>
          {choice && <p className="text-ink-2">{importDiffers(p)}</p>}
          {choice && <SplitChoice name={p.name} first={p.aliases[0] ?? p.name} split={split} onSplit={onSplit} />}
          {parts ? (
            <ul aria-label={t("settings-providerimport.variants_label", { name: p.name })} className="flex flex-col gap-1.5">
              {importOutcome(p, true).map((v) => {
                const vr = importRow(v);
                return (
                  <li key={v.name} className="min-w-0">
                    <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5">
                      <span className="max-w-full truncate font-mono text-ink-2">{vr.name}</span>
                      <Pill tone={vr.merge ? undefined : "accent"}>{vr.action}</Pill>
                      {v.model && <span className="max-w-full truncate font-mono">{v.model}</span>}
                    </span>
                    <EnvLines p={v} />
                  </li>
                );
              })}
            </ul>
          ) : (
            <EnvLines p={p} />
          )}
        </div>
      )}
    </li>
  );
}

/** "A provider for each alias" / "One provider": a radio group, arrow keys move between the two. */
function SplitChoice({ name, first, split, onSplit }: { name: string; first: string; split: boolean; onSplit: (on: boolean) => void }) {
  return (
    <ChoiceRows label={t("settings-providerimport.choice_label", { name })} at={split ? 0 : 1} onPick={(i) => onSplit(i === 0)} options={[
      { label: t("settings-providerimport.split"), hint: t("settings-providerimport.split_hint") },
      { label: t("settings-providerimport.merge"), hint: t("settings-providerimport.merge_hint", { alias: first }) },
    ]} />
  );
}
