// Settings › Agents › Named herdr sessions (#14898): per computer, named herdr sessions (`herdr --session <name>`)
// kept out of Persona. Reuses the per-computer pattern of HiddenAgentDirs.tsx and ClaudeDirs.tsx: GET loads detected
// sessions and stored blocks, PUT replaces the computer's blocked list and returns the updated state.
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { api, credentialOwner, enc, errorText, subscribeCredentialOwner } from "../../lib/api";
import { useScopedMachines } from "../../lib/current-assistant";
import { machineWithHub } from "../../lib/mesh";
import { composing } from "../../lib/send-history";
import { t } from "../../i18n";
import { Button, Loading } from "../../ui/atoms";
import { Group, Row, RowFailed, SettingsHint, settingsInputClass } from "./SettingsParts";

export interface HerdrNamedSession { name: string; running: boolean; blocked: boolean }
export interface HerdrSessionsState { sessions: HerdrNamedSession[]; blocked: string[]; live: boolean }

const NAME_RE = /^[A-Za-z0-9._-]+$/;

/** Why a typed session name cannot be added ("" = valid): mirrors server proto.CleanHerdrSessionName. */
export function herdrSessionNameError(input: string, blocked: readonly string[]): string {
  const name = input.trim();
  if (!name) return "";
  if (name === "default" || name.startsWith("persona-")) return t("herdr-sessions.name_reserved");
  if (name === "." || name === ".." || name.length > 128 || !NAME_RE.test(name)) return t("herdr-sessions.name_invalid");
  if (blocked.includes(name)) return t("herdr-sessions.name_exists");
  return "";
}

function sessionHint(s: HerdrNamedSession): string {
  if (s.blocked) return t(s.running ? "herdr-sessions.running_blocked" : "herdr-sessions.stopped_blocked");
  return t(s.running ? "herdr-sessions.running_visible" : "herdr-sessions.stopped_visible");
}

function normalizeState(v: unknown): HerdrSessionsState {
  if (!v || typeof v !== "object" || Array.isArray(v)) throw new TypeError("invalid response");
  const obj = v as Partial<HerdrSessionsState>;
  if ((obj.sessions != null && !Array.isArray(obj.sessions)) || (obj.blocked != null && !Array.isArray(obj.blocked))) {
    throw new TypeError("invalid response");
  }
  return { sessions: obj.sessions ?? [], blocked: obj.blocked ?? [], live: !!obj.live };
}

export function HerdrSessions() {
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
  const [state, setState] = useState<HerdrSessionsState | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [input, setInput] = useState("");

  if (renderedScope !== scopeKey) {
    setRenderedScope(scopeKey);
    setInput("");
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

  const getEndpoint = `/machines/${enc(machine)}/herdr/sessions`;
  const putEndpoint = `/machines/${enc(machine)}/herdr/sessions/blocked`;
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

    api<HerdrSessionsState>(getEndpoint, { signal: ac.signal })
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
  }, [getEndpoint, loadKey, machine, owner]);

  const save = async (blocked: string[]) => {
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
    setState({
      ...targetState,
      blocked,
      sessions: targetState.sessions.map((s) => ({ ...s, blocked: blocked.includes(s.name) })),
    });
    try {
      const v = await api<HerdrSessionsState>(putEndpoint, { method: "PUT", json: { blocked } });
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

  const typed = activeState ? herdrSessionNameError(activeInput, activeState.blocked) : "";
  const add = async () => {
    const submitted = activeInput;
    const name = submitted.trim();
    if (!activeState || !name || typed || saving.current) return;
    const started = view.current;
    const targetOwner = owner;
    if (await save([...activeState.blocked, name])) {
      if (mountedRef.current && started === view.current && credentialOwner() === targetOwner) {
        setInput((cur) => (cur === submitted ? "" : cur));
      }
    }
  };

  if (!machines.length) return null;
  const detectedNames = new Set(activeState?.sessions.map((s) => s.name) ?? []);
  const looseBlocked = (activeState?.blocked ?? []).filter((name) => !detectedNames.has(name));
  // A detected session or any stored block is real configuration, so the fold opens on arrival.
  const hasActiveConfiguration = (activeState?.sessions.length ?? 0) > 0 || (activeState?.blocked.length ?? 0) > 0;

  return (
    <Group
      title={t("settings-v2.section_named_sessions")}
      anchor="herdr-sessions"
      collapsible
      reveal={hasActiveConfiguration}
      footer={t("herdr-sessions.footer")}
    >
      {/* The id stays as the Settings search/deep-link target (search.ts anchors here); the Group above is the one fold. */}
      <div id="settings-herdr-sessions" className="sv2-flat-groups divide-y divide-line scroll-mt-4" data-sv2-flat-groups="">
        <Row label={t("herdr-sessions.machine")}>
          <select aria-label={t("herdr-sessions.machine")} value={machine} onChange={(e) => setMid(e.target.value)} disabled={activeBusy} className={settingsInputClass}>
            {machines.map((m) => <option key={m.id} value={m.id}>{machineWithHub(m.id, machines)}</option>)}
          </select>
        </Row>
        {activeError && <RowFailed text={t("herdr-sessions.failed", { error: activeError })} retry={t("herdr-sessions.retry")} onRetry={() => setReload((n) => n + 1)} />}
        {!activeState ? (!activeError && <Row label={<Loading />} />) : <>
          {activeState.sessions.map((s) => (
            <Row key={s.name} label={s.name} mono hint={sessionHint(s)}>
              <Button
                tone={s.blocked ? "secondary" : "quiet"}
                disabled={activeBusy}
                onClick={() => void save(s.blocked ? activeState.blocked.filter((x) => x !== s.name) : [...activeState.blocked, s.name])}
              >
                {s.blocked ? t("herdr-sessions.unblock") : t("herdr-sessions.block")}
              </Button>
            </Row>
          ))}
          {looseBlocked.map((name) => (
            <Row key={`blocked:${name}`} label={name} mono hint={t("herdr-sessions.not_detected_blocked")}>
              <Button tone="quiet" disabled={activeBusy} onClick={() => void save(activeState.blocked.filter((x) => x !== name))}>
                {t("herdr-sessions.remove")}
              </Button>
            </Row>
          ))}
          {activeState.sessions.length === 0 && looseBlocked.length === 0 && <SettingsHint>{t("herdr-sessions.empty")}</SettingsHint>}
          {!activeState.live && <SettingsHint>{t("herdr-sessions.offline_note")}</SettingsHint>}
          <Row label={t("herdr-sessions.session")} hint={activeInput && typed ? typed : undefined} stackOnNarrow>
            <input
              className={settingsInputClass}
              aria-label={t("herdr-sessions.session")}
              placeholder={t("herdr-sessions.placeholder")}
              value={activeInput}
              onChange={(e) => setInput(e.target.value)}
              onKeyDown={(e) => { if (e.key === "Enter" && !composing(e.nativeEvent)) void add(); }}
              spellCheck={false}
              autoComplete="off"
            />
            <Button tone="secondary" disabled={activeBusy || !activeInput.trim() || !!typed} busy={activeBusy} onClick={() => void add()}>
              {t("herdr-sessions.block")}
            </Button>
          </Row>
        </>}
      </div>
    </Group>
  );
}
