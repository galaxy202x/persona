// Settings › Claude Code › Blocked config directories (iOS ClaudeDirsSection; docs/integrations/claude-integration.md "Blocking configuration directories"): the
// computer's Claude Code config directories (CLAUDE_CONFIG_DIR), each with "Block" / "Unblock", and rules typed by hand
// (a path or a glob such as ~/.automation/*). A blocked directory is not scanned or remembered and its sessions leave
// Agents; the files are not touched. Each change is one PUT of the whole list; the answer is the new state.
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import {
  dirMeta,
  looseRules,
  patternError,
  shortPath,
  toggledPatterns,
  withPattern,
  type ClaudeDir,
  type ClaudeDirsState,
} from "../../lib/agent-settings";
import { api, credentialOwner, enc, errorText, subscribeCredentialOwner } from "../../lib/api";
import { composing } from "../../lib/send-history";
import { t } from "../../i18n";
import { Button, cx, EASE, Loading, toast } from "../../ui/atoms";
import { Group } from "./SettingsParts";

export function ClaudeDirs({ mid, name }: { mid: string; name: string }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [reload, setReload] = useState(0);
  const scopeKey = JSON.stringify([mid, owner]);
  const loadKey = JSON.stringify([mid, owner, reload]);

  const [renderedScope, setRenderedScope] = useState(scopeKey);
  const [renderedLoad, setRenderedLoad] = useState(loadKey);
  const [state, setState] = useState<ClaudeDirsState | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState("");
  const [input, setInput] = useState("");

  if (renderedScope !== scopeKey) {
    setRenderedScope(scopeKey);
    setInput("");
  }
  if (renderedLoad !== loadKey) {
    setRenderedLoad(loadKey);
    setState(null);
    setError("");
    setBusy("");
  }

  const activeState = renderedLoad === loadKey ? state : null;
  const activeError = renderedLoad === loadKey ? error : "";
  const activeBusy = renderedLoad === loadKey ? busy : "";
  const activeInput = renderedScope === scopeKey ? input : "";

  const mountedRef = useRef(false);
  const viewEpochRef = useRef(0);
  const saveSeqRef = useRef(0);
  const busyRef = useRef("");
  const getCtrlRef = useRef<AbortController | null>(null);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      viewEpochRef.current += 1;
      saveSeqRef.current += 1;
      busyRef.current = "";
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    viewEpochRef.current += 1;
    saveSeqRef.current += 1;
    busyRef.current = "";
    getCtrlRef.current?.abort();
    getCtrlRef.current = null;
    return () => {
      viewEpochRef.current += 1;
      saveSeqRef.current += 1;
      busyRef.current = "";
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    };
  }, [loadKey, owner]);

  useEffect(() => {
    if (!mid || credentialOwner() !== owner) return;
    const started = viewEpochRef.current;
    const ac = new AbortController();
    getCtrlRef.current = ac;
    const current = () =>
      !ac.signal.aborted &&
      mountedRef.current &&
      started === viewEpochRef.current &&
      credentialOwner() === owner;

    api<ClaudeDirsState>(`/machines/${enc(mid)}/claude-dirs`, { signal: ac.signal })
      .then((r) => {
        if (current()) setState(r);
      })
      .catch((e) => {
        if (current()) setError(errorText(e));
      })
      .finally(() => {
        if (getCtrlRef.current === ac) getCtrlRef.current = null;
      });
    return () => {
      ac.abort();
      if (getCtrlRef.current === ac) getCtrlRef.current = null;
    };
  }, [mid, owner, loadKey]);

  const save = async (blocked: string[], key: string, done: string, submittedInput?: string) => {
    if (!mid || busyRef.current || credentialOwner() !== owner) return false;
    const targetMid = mid;
    const targetOwner = owner;
    const started = viewEpochRef.current;
    const seq = ++saveSeqRef.current;
    const current = () =>
      mountedRef.current &&
      started === viewEpochRef.current &&
      seq === saveSeqRef.current &&
      credentialOwner() === targetOwner;

    busyRef.current = key;
    getCtrlRef.current?.abort();
    getCtrlRef.current = null;
    setBusy(key);
    try {
      const next = await api<ClaudeDirsState>(`/machines/${enc(targetMid)}/claude-dirs/blocked`, { method: "PUT", json: { blocked } });
      if (!current()) return false;
      setState(next);
      if (submittedInput !== undefined) {
        setInput((cur) => (cur === submittedInput ? "" : cur));
      }
      toast(done, "ok");
      return true;
    } catch (e) {
      if (!current()) return false;
      toast(t("settings-claudedirs.save_failed", { error: errorText(e) }), "error");
      return false;
    } finally {
      if (started === viewEpochRef.current && seq === saveSeqRef.current && credentialOwner() === targetOwner) {
        busyRef.current = "";
        if (mountedRef.current) setBusy("");
      }
    }
  };

  // Every save sends the whole list, so a second one sent while the first is in flight would be built from the old
  // list and could undo it on the hub: wait until it lands (the buttons are disabled, the input's Enter is not).
  const toggle = (d: ClaudeDir) => {
    if (!activeState || activeBusy || busyRef.current) return;
    const label = shortPath(d.path, activeState.home);
    void save(toggledPatterns(activeState, d), d.path, d.blocked ? t("settings-claudedirs.unblocked", { name: d.blocked_by ?? label }) : t("settings-claudedirs.blocked", { name: label }));
  };

  const typed = activeState ? patternError(activeInput, activeState.blocked) : "";
  const add = () => {
    if (!activeState || typed || activeBusy || busyRef.current) return;
    const submitted = activeInput;
    void save(withPattern(activeState.blocked, submitted), "+", t("settings-claudedirs.blocked", { name: submitted.trim() }), submitted);
  };

  return (
    <Group title={t("settings-claudedirs.title", { name })} footer={t("settings-claudedirs.footer")}>
      {activeError ? (
        <div className="flex items-center gap-3 px-4 py-3">
          <p className="min-w-0 flex-1 text-[12.5px] text-red">{t("settings-claudedirs.load_failed", { error: activeError })}</p>
          <Button tone="secondary" icon="retry" onClick={() => setReload((n) => n + 1)}>
            {t("settings-claudedirs.retry")}
          </Button>
        </div>
      ) : !activeState ? (
        <div className="px-4 py-3">
          <Loading />
        </div>
      ) : (
        <>
          {activeState.dirs.map((d, i) => (
            <Row key={d.path} i={i} title={shortPath(d.path, activeState.home)} meta={dirMeta(d, activeState.home)} dim={!!d.blocked}>
              {!d.default && (
                <Button tone={d.blocked ? "secondary" : "quiet"} busy={activeBusy === d.path} disabled={!!activeBusy} onClick={() => toggle(d)}>
                  {d.blocked ? t("settings-claudedirs.unblock") : t("settings-claudedirs.block")}
                </Button>
              )}
            </Row>
          ))}
          {looseRules(activeState).map((p, i) => (
            <Row key={`rule:${p}`} i={activeState.dirs.length + i} title={p} meta={t("settings-claudedirs.rule")} dim>
              <Button tone="secondary" busy={activeBusy === p} disabled={!!activeBusy} onClick={() => void save(activeState.blocked.filter((x) => x !== p), p, t("settings-claudedirs.rule_deleted", { rule: p }))}>
                {t("settings-claudedirs.delete")}
              </Button>
            </Row>
          ))}
          <div className="flex items-start gap-2 px-4 py-2.5">
            <div className="min-w-0 flex-1">
              <input
                value={activeInput}
                onChange={(e) => setInput(e.target.value)}
                onKeyDown={(e) => !composing(e.nativeEvent) && e.key === "Enter" && add()}
                placeholder={t("settings-claudedirs.input_placeholder")}
                spellCheck={false}
                autoComplete="off"
                aria-label={t("settings-claudedirs.input_label")}
                className="h-8 w-full rounded-control bg-field px-2.5 font-mono text-[12px] text-ink shadow-inset-field outline-none placeholder:font-sans placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)]"
              />
              {activeInput && typed && <p className="mt-1 text-[11.5px] text-ink-3">{typed}</p>}
            </div>
            <Button tone="secondary" icon="plus" busy={activeBusy === "+"} disabled={!activeInput || !!typed || !!activeBusy} onClick={add}>
              {t("settings-claudedirs.block")}
            </Button>
          </div>
          {!activeState.live && <p className="px-4 py-2 text-[11.5px] text-ink-3">{t("settings-claudedirs.offline_note")}</p>}
        </>
      )}
    </Group>
  );
}

function Row({ i, title, meta, dim, children }: { i: number; title: string; meta: string; dim: boolean; children?: React.ReactNode }) {
  return (
    <div className="flex items-center gap-3 px-4 py-2.5" style={{ animation: `fade-up 320ms ${EASE} ${Math.min(i, 8) * 30}ms both` }}>
      <div className="min-w-0 flex-1">
        <div className={cx("truncate font-mono text-[12.5px]", dim ? "text-ink-3 line-through decoration-ink-3/50" : "text-ink")}>{title}</div>
        {meta && <div className="mt-0.5 truncate text-[11.5px] text-ink-3">{meta}</div>}
      </div>
      {children}
    </div>
  );
}
