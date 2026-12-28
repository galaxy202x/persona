// Settings › Knowledge › Knowledge points (docs/assistant/knowledge.md "Knowledge points"): whether the background curation
// pulls durable knowledge out of timelines and chats into topics (`kb_topics`, on unless turned off), and the way to the
// knowledge map that shows them.
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { navigate } from "../../lib/router";
import { toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Group, Row, Switch } from "./SettingsParts";

/** Shown above the selection in Settings › Knowledge, inside its manager picker (KnowledgeSelection), keyed by manager. */
export function KnowledgeTopicsSwitch({ manager }: { manager: string }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scopeKey = JSON.stringify([manager, owner]);
  const [renderedScope, setRenderedScope] = useState(scopeKey);
  const [on, setOn] = useState<boolean | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  if (renderedScope !== scopeKey) {
    setRenderedScope(scopeKey);
    setOn(null);
    setBusy(false);
    setError("");
  }
  const activeOn = renderedScope === scopeKey ? on : null;
  const activeBusy = renderedScope === scopeKey ? busy : false;
  const activeError = renderedScope === scopeKey ? error : "";

  const mountedRef = useRef(false);
  const prevScopeRef = useRef(scopeKey);
  const scopeEpochRef = useRef(0);
  const busyRef = useRef(false);
  const readCtrlRef = useRef<AbortController | null>(null);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    if (prevScopeRef.current !== scopeKey) {
      prevScopeRef.current = scopeKey;
      scopeEpochRef.current++;
      busyRef.current = false;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;
    }
  }, [scopeKey]);

  useEffect(() => {
    const readEpoch = scopeEpochRef.current;
    const readOwner = owner;
    const ac = new AbortController();
    readCtrlRef.current?.abort();
    readCtrlRef.current = ac;
    const isCurrent = () =>
      mountedRef.current
      && !ac.signal.aborted
      && scopeEpochRef.current === readEpoch
      && credentialOwner() === readOwner;
    api<{ kb_topics?: boolean }>("/assistant", { headers: { [MANAGER_HEADER]: manager }, signal: ac.signal }).then(
      (r) => {
        if (!isCurrent()) return;
        setOn(r.kb_topics ?? true);
        setError("");
      },
      (e) => {
        if (!isCurrent() || isAbort(e)) return;
        setError(errorText(e));
      },
    );
    return () => {
      ac.abort();
      if (readCtrlRef.current === ac) readCtrlRef.current = null;
    };
  }, [manager, owner]);

  const change = async (next: boolean) => {
    const saveOwner = credentialOwner();
    if (busyRef.current || activeOn === null || saveOwner !== owner) return;
    const saveEpoch = scopeEpochRef.current;
    const before = activeOn;
    busyRef.current = true;
    readCtrlRef.current?.abort();
    readCtrlRef.current = null;
    const isCurrent = () =>
      mountedRef.current
      && scopeEpochRef.current === saveEpoch
      && credentialOwner() === saveOwner;
    setBusy(true);
    setOn(next);
    try {
      const r = await api<{ kb_topics?: boolean }>("/assistant", {
        method: "PUT",
        json: { kb_topics: next },
        headers: { [MANAGER_HEADER]: manager },
      });
      if (!isCurrent()) return;
      setOn(r.kb_topics ?? next);
    } catch (e) {
      if (!isCurrent()) return;
      setOn(before);
      toast(t("settings-knowledgetopics.save_failed", { error: errorText(e) }), "error");
    } finally {
      if (scopeEpochRef.current === saveEpoch && credentialOwner() === saveOwner) {
        busyRef.current = false;
      }
      if (isCurrent()) setBusy(false);
    }
  };
  return (
    <Group title={t("settings-knowledge.topics_title")} anchor="knowledge-topics" footer={t("settings-knowledgetopics.footer")}>
      <Row label={t("settings-knowledge.topics_switch")} anchor="knowledge-topics-switch" hint={activeError ? t("settings-knowledgetopics.load_failed", { error: activeError }) : undefined}>
        <Switch on={activeOn ?? true} onChange={(v) => void change(v)} disabled={activeOn === null || activeBusy} label={t("settings-knowledge.topics_switch")} />
      </Row>
      <button type="button" onClick={() => navigate({ name: "kb", kind: "map" })} className="flex w-full items-center justify-between px-4 py-3 text-left text-[13px] text-ink hover:bg-hover">
        <span>{t("settings-knowledgetopics.open_map")}</span>
        <Icon name="chevronRight" size={12} className="text-ink-3" />
      </button>
    </Group>
  );
}
