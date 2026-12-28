import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { api, ApiError } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { Button, Loading, Switch } from "../../ui/atoms";
import { Group, SettingsHint, settingsInputClass } from "./SettingsParts";

type Identity = "bot" | "user";
const privacyModes = ["rules_and_model", "rules_only", "model_only"] as const;
type Privacy = typeof privacyModes[number];
type Scope = { channel: "larkcli"; target: string; scenario: "inbox_reply" | "assistant_message"; identity: Identity };
type Registry = { revision: number; authorizations: { id: string; messages?: Scope }[] };
type OutboundState = { identity: Identity; privacy?: Privacy; agent_communication?: boolean; approval_id?: string };
type Change = { agent_communication: boolean } | { identity: Identity } | { privacy: Privacy } | { revision: number; scope: Scope };
type Approval = { approval_id?: string; status: "pending" | "approved" | "declined" | "failed" | "unchanged" };
const path = "/assistant/outbound-messages";

export function OutboundMessages({ manager, changed }: { manager: string; changed: () => void }) {
  const [agentCommunication, setAgentCommunication] = useState(false);
  const [identity, setIdentity] = useState<Identity | null>(null);
  const [choice, setChoice] = useState<Identity>("bot");
  const [privacy, setPrivacy] = useState<Privacy | null>(null);
  const [privacyChoice, setPrivacyChoice] = useState<Privacy>("rules_and_model");
  const [registry, setRegistry] = useState<Registry | null>(null);
  const [target, setTarget] = useState("");
  const [all, setAll] = useState(false);
  const [scenario, setScenario] = useState<Scope["scenario"]>("inbox_reply");
  const [renderedManager, setRenderedManager] = useState(manager);
  const [submitting, setSubmitting] = useState(false);
  const [approval, setApproval] = useState<{ manager: string; id: string } | null>(null);
  const [notice, setNotice] = useState("");
  const [reload, setReload] = useState(0);

  if (renderedManager !== manager) {
    setRenderedManager(manager);
    setIdentity(null);
    setPrivacy(null);
    setRegistry(null);
    setSubmitting(false);
    setApproval(null);
    setNotice("");
  }

  const activeApprovalID = approval?.manager === manager ? approval.id : "";
  const busy = submitting || activeApprovalID !== "";

  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const submittingRef = useRef(false);
  const requestAbortRef = useRef<AbortController | null>(null);
  const changedRef = useRef(changed);
  useLayoutEffect(() => {
    changedRef.current = changed;
  });
  useLayoutEffect(() => {
    mountedRef.current = true;
    const epoch = ++scopeEpochRef.current;
    submittingRef.current = false;
    return () => {
      mountedRef.current = false;
      if (scopeEpochRef.current === epoch) scopeEpochRef.current++;
      submittingRef.current = false;
      requestAbortRef.current?.abort();
      requestAbortRef.current = null;
    };
  }, [manager]);

  useEffect(() => {
    const controller = new AbortController();
    const options = { headers: { [MANAGER_HEADER]: manager }, signal: controller.signal };
    setIdentity(null);
    setPrivacy(null);
    setRegistry(null);
    Promise.all([api<OutboundState>(path, options), api<Registry>("/assistant/standing-authorizations", options)]).then(
      ([current, grants]) => {
        if (controller.signal.aborted) return;
        if (!["bot", "user"].includes(current.identity) || !Array.isArray(grants.authorizations)) throw new Error("Invalid settings");
        setIdentity(current.identity);
        setChoice(current.identity);
        setAgentCommunication(current.agent_communication === true);
        setPrivacy(current.privacy ?? null);
        setPrivacyChoice(current.privacy ?? "rules_and_model");
        setRegistry(grants);
        if (current.approval_id) {
          setApproval({ manager, id: current.approval_id });
          setNotice(t("settings-outbound.pending"));
        }
      },
    ).catch(() => { if (!controller.signal.aborted) setNotice(t("settings-outbound.failed")); });
    return () => controller.abort();
  }, [manager, reload]);

  useEffect(() => {
    if (!activeApprovalID) return;
    const controller = new AbortController();
    const options = { headers: { [MANAGER_HEADER]: manager }, signal: controller.signal };
    let timer: ReturnType<typeof setTimeout>;
    const check = async () => {
      try {
        const { status } = await api<Approval>(`${path}?approval=${encodeURIComponent(activeApprovalID)}`, options);
        if (controller.signal.aborted) return;
        if (status !== "pending") {
          const [current, grants] = await Promise.all([
            api<OutboundState>(path, options), api<Registry>("/assistant/standing-authorizations", options),
          ]);
          if (controller.signal.aborted) return;
          setIdentity(current.identity);
          setChoice(current.identity);
          setAgentCommunication(current.agent_communication === true);
          setPrivacy(current.privacy ?? null);
          setPrivacyChoice(current.privacy ?? "rules_and_model");
          setRegistry(grants);
          setApproval(null);
          setNotice(t(status === "approved" ? "settings-outbound.saved" :
            status === "declined" ? "settings-outbound.declined" : "settings-outbound.failed"));
          if (status === "approved") changedRef.current();
          return;
        }
      } catch (err) {
        if (!controller.signal.aborted && err instanceof ApiError && err.status === 404) {
          setApproval(null);
          setNotice(t("settings-outbound.failed"));
          return;
        }
        // A hub or manager may be reconnecting. The stored approval is still authoritative.
      }
      if (!controller.signal.aborted) timer = setTimeout(check, 2000);
    };
    void check();
    return () => { controller.abort(); clearTimeout(timer); };
  }, [activeApprovalID, manager]);

  const request = async (change: Change) => {
    if (submittingRef.current || busy || !registry || !mountedRef.current) return;
    const epoch = scopeEpochRef.current;
    const reqManager = manager;
    const controller = new AbortController();
    requestAbortRef.current = controller;
    submittingRef.current = true;
    setSubmitting(true);
    setNotice(t("settings-outbound.pending"));
    try {
      const approvalRes = await api<Approval>(path, {
        method: "POST", headers: { [MANAGER_HEADER]: reqManager },
        body: JSON.stringify(change),
        signal: controller.signal,
      });
      if (!mountedRef.current || epoch !== scopeEpochRef.current) return;
      if (approvalRes.status === "pending" && approvalRes.approval_id) {
        setApproval({ manager: reqManager, id: approvalRes.approval_id });
      } else if (approvalRes.status === "unchanged") {
        setNotice("");
        setReload(n => n + 1);
      } else {
        throw new Error("Invalid approval receipt");
      }
    } catch {
      if (!mountedRef.current || epoch !== scopeEpochRef.current) return;
      setNotice(t("settings-outbound.failed"));
      setReload(n => n + 1);
    } finally {
      if (requestAbortRef.current === controller) requestAbortRef.current = null;
      if (epoch === scopeEpochRef.current) {
        submittingRef.current = false;
        if (mountedRef.current) setSubmitting(false);
      }
    }
  };
  const scope: Scope = { channel: "larkcli", target: all ? "" : target.trim(), scenario, identity: identity ?? "bot" };
  return <Group anchor="outbound-messages" title={t("settings-outbound.title")} footer={t("settings-outbound.footer")}>
    <SettingsHint>{t("settings-outbound.description")}</SettingsHint>
    {!identity && !notice ? <div className="p-4"><Loading /></div> : <>
      <div className="space-y-3 p-4">
        <label className="block space-y-2 text-meta text-ink">
          <span>{t("settings-outbound.identity")}</span>
          <select aria-label={t("settings-outbound.identity")} className={settingsInputClass} value={choice} disabled={busy || !identity} onChange={e => setChoice(e.target.value as Identity)}>
            <option value="bot">{t("settings-outbound.bot")}</option>
            <option value="user">{t("settings-outbound.user")}</option>
          </select>
        </label>
        <Button className="min-h-11" disabled={busy || !identity || identity === choice} onClick={() => void request({ identity: choice })}>{t("settings-outbound.save_identity")}</Button>
      </div>
      <div className="space-y-3 p-4">
        <div className="flex min-h-11 items-center justify-between gap-3 text-meta text-ink">
          <span>{t("settings-outbound.agent_communication")}</span>
          <Switch on={agentCommunication} label={t("settings-outbound.agent_communication")}
            disabled={busy || !identity || !registry} describedBy="outbound-agent-hint"
            onChange={on => void request({ agent_communication: on })} />
        </div>
        <p id="outbound-agent-hint" className="text-meta text-ink-3">{t("settings-outbound.agent_communication_hint")}</p>
      </div>
      {privacy && <div className="space-y-3 p-4">
        <label className="block space-y-2 text-meta text-ink">
          <span>{t("settings-outbound.privacy")}</span>
          <select aria-label={t("settings-outbound.privacy")} className={settingsInputClass} value={privacyChoice} disabled={busy} aria-describedby="outbound-privacy-hint" onChange={e => setPrivacyChoice(e.target.value as Privacy)}>
            {privacyModes.map(mode => <option key={mode} value={mode}>{t(`settings-outbound.${mode}`)}</option>)}
          </select>
        </label>
        <p id="outbound-privacy-hint" className="text-meta text-ink-3">{t("settings-outbound.privacy_hint")}</p>
        <Button className="min-h-11" disabled={busy || privacy === privacyChoice} onClick={() => void request({ privacy: privacyChoice })}>{t("settings-outbound.save_privacy")}</Button>
      </div>}
      <div className="space-y-3 p-4">
        <h3 className="text-meta font-medium text-ink">{t("settings-outbound.automatic")}</h3>
        <p className="text-meta text-ink-3">{t("settings-outbound.channel")}: {t("settings-outbound.lark")}</p>
        <label className="block space-y-2 text-meta text-ink">
          <span>{t("settings-outbound.target")}</span>
          <input aria-label={t("settings-outbound.target")} className={settingsInputClass} value={target} placeholder="oc_example" disabled={busy || all} onChange={e => setTarget(e.target.value)} />
        </label>
        <label className="flex min-h-11 items-center gap-3 text-meta text-ink">
          <input type="checkbox" className="accent-[var(--accent)]" checked={all} disabled={busy} onChange={e => setAll(e.target.checked)} />
          {t("settings-outbound.all_chats")}
        </label>
        <label className="block space-y-2 text-meta text-ink">
          <span>{t("settings-outbound.scenario")}</span>
          <select aria-label={t("settings-outbound.scenario")} className={settingsInputClass} value={scenario} disabled={busy} onChange={e => setScenario(e.target.value as Scope["scenario"])}>
            <option value="inbox_reply">{t("settings-outbound.inbox_reply")}</option>
            <option value="assistant_message">{t("settings-outbound.assistant_message")}</option>
          </select>
        </label>
        <p className="text-meta text-ink-3">{t("settings-outbound.bound_identity")}: {t(`settings-outbound.${identity ?? "bot"}`)}</p>
        <Button className="min-h-11" disabled={busy || !identity || !registry || (!all && !/^oc_[A-Za-z0-9_]+$/.test(scope.target))} onClick={() => { if (registry) void request({ revision: registry.revision, scope }); }}>{t("settings-outbound.request")}</Button>
      </div>
    </>}
    {notice && <SettingsHint alert={notice === t("settings-outbound.failed")}>{notice}</SettingsHint>}
    {notice === t("settings-outbound.failed") && <div className="p-4"><Button className="min-h-11" disabled={busy} onClick={() => { setNotice(""); setReload(n => n + 1); }}>{t("settings-standing.refresh")}</Button></div>}
  </Group>;
}
