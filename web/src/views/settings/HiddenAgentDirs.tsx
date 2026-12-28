// Settings › Agents › Agent folders: per computer, folders whose Agent sessions (every runtime) are blocked (that
// computer stops collecting them) or hidden (recorded, left out of Agents and the assistant's view). The parallel list
// to Claude Code's Blocked config folders (ClaudeDirs.tsx, further down this page): same per-computer rules and pattern
// syntax, and each rule has an action and can be switched off. A new rule blocks unless Hide is chosen (#10053). Each
// change is one PUT of the computer's whole list.
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { api, credentialOwner, enc, errorText, subscribeCredentialOwner } from "../../lib/api";
import { useScopedMachines } from "../../lib/current-assistant";
import { machineWithHub } from "../../lib/mesh";
import { composing } from "../../lib/send-history";
import { t } from "../../i18n";
import { Button, Loading } from "../../ui/atoms";
import { Group, Row, RowFailed, SettingsHint, Switch, settingsInputClass } from "./SettingsParts";

export type AgentDirAction = "block" | "hide";
/** A rule from a hub before blocking has no action: it hides. */
export interface HiddenAgentDirRule { pattern: string; enabled: boolean; action?: AgentDirAction }
export const ruleAction = (r: HiddenAgentDirRule): AgentDirAction => r.action ?? "hide";
export interface HiddenAgentDirsState { rules: HiddenAgentDirRule[]; home?: string }

/** The pattern as saved: trimmed, without trailing slashes, but never less than one character ("//" is "/", not blank). */
const cleanPattern = (input: string) => input.trim().replace(/(.)\/+$/, "$1");

function normalizeState(v: unknown): HiddenAgentDirsState {
  if (!v || typeof v !== "object" || Array.isArray(v)) throw new TypeError("invalid response");
  const obj = v as Partial<HiddenAgentDirsState>;
  if (obj.rules != null && !Array.isArray(obj.rules)) throw new TypeError("invalid response");
  return { rules: obj.rules ?? [], home: typeof obj.home === "string" ? obj.home : undefined };
}

/** Why a typed folder cannot be added ("" = it can): the server's rules, said before the round trip. */
export function hiddenPatternError(input: string, rules: HiddenAgentDirRule[]): string {
  const p = cleanPattern(input);
  if (!p) return "";
  // the home folder, the root, or a pattern matching every folder (as the hub refuses them)
  if (p === "~" || /^\/*\**$/.test(p)) return t("hidden-agent-dirs.pattern_root");
  if (!p.startsWith("/") && !p.startsWith("~/") && !p.startsWith("*")) return t("hidden-agent-dirs.pattern_prefix");
  if (rules.some((r) => r.pattern === p)) return t("hidden-agent-dirs.pattern_exists");
  return "";
}

export function HiddenAgentDirs() {
  const machines = useScopedMachines();
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [renderedOwner, setRenderedOwner] = useState(owner);
  const [mid, setMid] = useState("");
  if (renderedOwner !== owner) {
    setRenderedOwner(owner);
    setMid("");
  }
  const activeMid = renderedOwner === owner ? mid : "";
  const machine = machines.some((m) => m.id === activeMid) ? activeMid : machines[0]?.id ?? "";

  const [reload, setReload] = useState(0);
  const scopeKey = JSON.stringify([machine, owner]);
  const loadKey = JSON.stringify([machine, owner, reload]);

  const [renderedScope, setRenderedScope] = useState(scopeKey);
  const [renderedLoad, setRenderedLoad] = useState(loadKey);
  const [state, setState] = useState<HiddenAgentDirsState | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [input, setInput] = useState("");
  const [action, setAction] = useState<AgentDirAction>("block");

  if (renderedScope !== scopeKey) {
    setRenderedScope(scopeKey);
    setInput("");
    setAction("block");
  }
  if (renderedLoad !== loadKey) {
    setRenderedLoad(loadKey);
    setState(null);
    setError("");
    setBusy(false);
  }

  const activeState = renderedLoad === loadKey ? state : null;
  const activeError = renderedLoad === loadKey ? error : "";
  const activeBusy = renderedLoad === loadKey ? busy : false;
  const activeInput = renderedScope === scopeKey ? input : "";
  const activeAction = renderedScope === scopeKey ? action : "block";

  const endpoint = `/machines/${enc(machine)}/agent-dirs/hidden`;
  // Each load (another computer, owner switch, Retry) starts a new view: a save still out from the last one no longer
  // belongs to it, so its answer or rollback is dropped and it does not keep this view locked.
  const mountedRef = useRef(false);
  const saving = useRef(false);
  const view = useRef(0);
  const loadKeyRef = useRef(loadKey);
  const ownerRef = useRef(owner);
  const getCtrlRef = useRef<AbortController | null>(null);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      view.current++;
      saving.current = false;
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    view.current++;
    saving.current = false;
    getCtrlRef.current?.abort();
    getCtrlRef.current = null;
    loadKeyRef.current = loadKey;
    ownerRef.current = owner;
    return () => {
      view.current++;
      saving.current = false;
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    };
  }, [loadKey, owner]);

  useEffect(() => {
    if (!machine) return;
    if (credentialOwner() !== owner) return;
    const started = view.current;
    const ac = new AbortController();
    getCtrlRef.current = ac;
    const current = () =>
      !ac.signal.aborted &&
      mountedRef.current &&
      started === view.current &&
      credentialOwner() === owner;

    api<HiddenAgentDirsState>(endpoint, { signal: ac.signal })
      .then((v) => {
        if (!current()) return;
        setState(normalizeState(v));
      })
      .catch((e) => {
        if (!current()) return;
        setError(errorText(e));
      })
      .finally(() => {
        if (getCtrlRef.current === ac) getCtrlRef.current = null;
      });
    return () => {
      ac.abort();
      if (getCtrlRef.current === ac) getCtrlRef.current = null;
    };
  }, [endpoint, loadKey, machine, owner]);

  // Every save sends the whole list: a second one sent before the first lands would be built from the old list.
  const save = async (rules: HiddenAgentDirRule[]) => {
    const targetState = activeState;
    if (
      !targetState ||
      saving.current ||
      !mountedRef.current ||
      loadKeyRef.current !== loadKey ||
      ownerRef.current !== owner ||
      credentialOwner() !== owner
    ) {
      return false;
    }
    const previous = targetState;
    const started = view.current;
    const targetOwner = owner;
    const current = () =>
      mountedRef.current &&
      started === view.current &&
      credentialOwner() === targetOwner;

    saving.current = true;
    setBusy(true);
    setError("");
    setState({ ...targetState, rules });
    try {
      const v = await api<HiddenAgentDirsState>(endpoint, { method: "PUT", json: { rules } });
      if (!current()) return false;
      setState(normalizeState(v));
      return true;
    } catch (e) {
      if (!current()) return false;
      setState(previous);
      setError(errorText(e));
      return false;
    } finally {
      if (current()) {
        saving.current = false;
        setBusy(false);
      }
    }
  };

  const typed = activeState ? hiddenPatternError(activeInput, activeState.rules) : "";
  const add = async () => {
    const submitted = activeInput;
    const pattern = cleanPattern(submitted);
    if (!activeState || !pattern || typed || saving.current) return;
    const started = view.current;
    const targetOwner = owner;
    if (await save([...activeState.rules, { pattern, enabled: true, action: activeAction }])) {
      if (mountedRef.current && started === view.current && credentialOwner() === targetOwner) {
        setInput((cur) => (cur === submitted ? "" : cur));
      }
    }
  };
  if (!machines.length) return null;
  return <Group title={t("hidden-agent-dirs.title")} anchor="agent-folders" footer={t("hidden-agent-dirs.footer")} collapsible>
    <Row label={t("hidden-agent-dirs.machine")}>
      <select aria-label={t("hidden-agent-dirs.machine")} value={machine} onChange={(e) => setMid(e.target.value)} disabled={activeBusy} className={settingsInputClass}>
        {machines.map((m) => <option key={m.id} value={m.id}>{machineWithHub(m.id, machines)}</option>)}
      </select>
    </Row>
    {activeError && <RowFailed text={t("hidden-agent-dirs.failed", { error: activeError })} retry={t("hidden-agent-dirs.retry")} onRetry={() => setReload((n) => n + 1)} />}
    {!activeState ? (!activeError && <Row label={<Loading />} />) : <>
      {activeState.rules.map((rule, i) => <Row key={rule.pattern} label={rule.pattern} mono hint={t(!rule.enabled ? "hidden-agent-dirs.disabled" : ruleAction(rule) === "block" ? "hidden-agent-dirs.enabled_block" : "hidden-agent-dirs.enabled")}>
        <ActionPicker label={`${t("hidden-agent-dirs.action")}: ${rule.pattern}`} value={ruleAction(rule)} disabled={activeBusy} onChange={(a) => void save(activeState.rules.map((r, n) => n === i ? { ...r, action: a } : r))} />
        <Switch label={rule.pattern} on={rule.enabled} disabled={activeBusy} onChange={(enabled) => void save(activeState.rules.map((r, n) => n === i ? { ...r, enabled } : r))} />
        <Button tone="quiet" disabled={activeBusy} onClick={() => void save(activeState.rules.filter((_, n) => n !== i))}>{t("hidden-agent-dirs.remove")}</Button>
      </Row>)}
      {activeState.rules.length === 0 && <SettingsHint>{t("hidden-agent-dirs.empty")}</SettingsHint>}
      <Row label={t("hidden-agent-dirs.pattern")} hint={activeInput && typed ? typed : undefined} stackOnNarrow>
        <ActionPicker label={t("hidden-agent-dirs.action")} value={activeAction} disabled={activeBusy} onChange={setAction} />
        <input className={settingsInputClass} aria-label={t("hidden-agent-dirs.pattern")} placeholder={t("hidden-agent-dirs.placeholder")} value={activeInput} onChange={(e) => setInput(e.target.value)} onKeyDown={(e) => { if (e.key === "Enter" && !composing(e.nativeEvent)) void add(); }} spellCheck={false} autoComplete="off" />
        <Button tone="secondary" disabled={activeBusy || !activeInput.trim() || !!typed} busy={activeBusy} onClick={() => void add()}>{t("hidden-agent-dirs.add")}</Button>
      </Row>
    </>}
  </Group>;
}

function ActionPicker({ label, value, disabled, onChange }: { label: string; value: AgentDirAction; disabled: boolean; onChange: (a: AgentDirAction) => void }) {
  return <select aria-label={label} value={value} disabled={disabled} onChange={(e) => onChange(e.target.value as AgentDirAction)} className={settingsInputClass}>
    <option value="block">{t("hidden-agent-dirs.action_block")}</option>
    <option value="hide">{t("hidden-agent-dirs.action_hide")}</option>
  </select>;
}
