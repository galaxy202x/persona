import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import {
  CI_MODES, connectorLogout, deleteConnectorData, deletedLine, feedsFooter, githubAuth, githubInboxFooter, githubOptions,
  githubMachineLine, githubMachineWarns, githubScopeAdvice, hasBoundAccount, isEnabled, isSignedIn, logoutMessage,
  mutableRepo, setConnector, setGitHubAuth, signsInHere, storesData, switchFooter, switchLabel, undescribed,
  type GitHubAuth, type GitHubInboxOptions, type HubConnector, type LarkCLIInboxOptions, type RepoMuteChange,
} from "../../../lib/connectors";
import type { ScopedAssistantClient } from "../../../lib/scoped-assistant-api";
import { Button, cx, Dialog, IconButton, Spinner, toast } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { Group, Row, settingsFieldClass, Switch } from "../SettingsParts";
import { connectorInputClass, SignInSteps } from "./ConnectorSignIn";

/** Optional host context from an owning extension view, used as fallback when an older hub omits `config_source` / `auth_mode`. */
export interface ConnectorPresentationContext {
  authManagedByHost?: boolean;
  hostHasAuth?: boolean;
  hostExtensionSource?: string;
  hostReadOnly?: boolean;
}

function normalizePresentationContext(ctx?: boolean | ConnectorPresentationContext): ConnectorPresentationContext {
  if (typeof ctx === "boolean") return { authManagedByHost: ctx };
  return ctx ?? {};
}

/** Whether `c` has an account/sign-in authentication model (versus running accountless). */
export function connectorHasAccountAuth(c: HubConnector, ctx?: boolean | ConnectorPresentationContext): boolean {
  const host = normalizePresentationContext(ctx);
  if (c.account?.trim()) return true;
  if (signsInHere(c)) return true;
  if (host.authManagedByHost || host.hostHasAuth) return true;
  if (c.status === "not_signed_in") return true;
  if (c.auth_mode === "account") return true;
  if (c.auth_mode === "none") return false;
  return false;
}

/** Row label for `c.via`: "Signed in via" in an account/sign-in context, else a neutral connection label. */
export function connectorViaLabel(c: HubConnector, ctx?: boolean | ConnectorPresentationContext): string {
  return connectorHasAccountAuth(c, ctx)
    ? t("settings-hubconnector.signed_in_via")
    : t("settings-hubconnector.connection_via");
}

/** Whether to show the hub-side `manager.json` sign-in hint (`settings-hubconnector.hub_side_note`). */
export function showConnectorHubSideNote(c: HubConnector, ctx?: boolean | ConnectorPresentationContext): boolean {
  const host = normalizePresentationContext(ctx);
  if (host.authManagedByHost || c.id === "imessage" || signsInHere(c) || undescribed(c)) {
    return false;
  }
  if (c.config_source) {
    if (c.config_source !== "hub_config") return false;
  } else if ((host.hostExtensionSource === "installed" || host.hostExtensionSource === "builtin") && !host.hostReadOnly) {
    return false;
  }
  return connectorHasAccountAuth(c, host);
}

/** What a page's actions share: busy while one runs, the hub's errors as toasts. */
export function useActions(reload: () => Promise<void>, client: ScopedAssistantClient) {
  const [busy, setBusy] = useState("");
  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const busyRef = useRef(false);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      busyRef.current = false;
    };
  }, []);

  useEffect(() => {
    scopeEpochRef.current += 1;
    busyRef.current = false;
    setBusy("");
    return () => {
      scopeEpochRef.current += 1;
      busyRef.current = false;
    };
  }, [client]);

  const run = async (what: string, fn: () => Promise<unknown>, done?: (r: unknown) => void) => {
    if (busyRef.current) return;
    const epoch = scopeEpochRef.current;
    busyRef.current = true;
    setBusy(what);
    try {
      const r = await fn();
      if (!mountedRef.current || scopeEpochRef.current !== epoch) return;
      done?.(r);
      await reload();
    } catch (e) {
      if (!mountedRef.current || scopeEpochRef.current !== epoch) return;
      toast(errorText(e), "error");
    } finally {
      if (scopeEpochRef.current === epoch) {
        busyRef.current = false;
        if (mountedRef.current) setBusy("");
      }
    }
  };
  return { busy, run, client };
}
type Actions = ReturnType<typeof useActions>;

export function SwitchGroup({ c, a }: { c: HubConnector; a: Actions }) {
  return (
    <Group footer={switchFooter(c)}>
      <div className="flex items-center gap-3 px-4 py-2.5">
        <span className="min-w-0 flex-1 truncate text-meta text-ink">{switchLabel(c)}</span>
        {a.busy === "enabled" && <Spinner />}
        <Switch on={isEnabled(c)} disabled={!!a.busy} label={switchLabel(c)} onChange={(on) => void a.run("enabled", () => setConnector(c.id, { enabled: on }, c.manager, a.client))} />
      </div>
    </Group>
  );
}

export function FeedsGroup({ c, a }: { c: HubConnector; a: Actions }) {
  if (c.archive === undefined && c.inbox === undefined) return null;
  const toggle = (title: string, on: boolean, feed: "archive" | "inbox") => (
    <div className="flex items-center gap-3 px-4 py-2.5">
      <span className="min-w-0 flex-1 truncate text-meta text-ink">{title}</span>
      {a.busy === feed && <Spinner />}
      <Switch on={on} disabled={!!a.busy} label={title} onChange={(v) => void a.run(feed, () => setConnector(c.id, { [feed]: v }, c.manager, a.client))} />
    </div>
  );
  return (
    <Group footer={<span className="whitespace-pre-line">{feedsFooter(c)}</span>}>
      {c.archive !== undefined && toggle(t("settings-hubconnector.to_knowledge"), c.archive, "archive")}
      {c.inbox !== undefined && toggle(t("settings-hubconnector.to_inbox"), c.inbox, "inbox")}
    </Group>
  );
}

export function DataGroup({ c, a, logout }: { c: HubConnector; a: Actions; logout: boolean }) {
  const [confirm, setConfirm] = useState<"" | "logout" | "delete">("");
  const [deleted, setDeleted] = useState("");
  useEffect(() => {
    setConfirm("");
    setDeleted("");
  }, [a.client, c.id]);
  // A bound account is a session the user may still want to forget (to re-sign manually) even while the coarse
  // status is a transient `error` from a restarting upstream; the sign-out action must not vanish with green status.
  const showsLogout = logout && (isSignedIn(c) || !!c.via || hasBoundAccount(c));
  const stores = storesData(c); // a chat bot (WeChat) keeps nothing to delete
  if (!showsLogout && !stores) return null;
  return (
    <Group footer={deleted || (stores ? t("settings-hubconnector.data_footer") : undefined)}>
      {showsLogout && (
        <div className="px-4 py-2.5">
          <button type="button" disabled={!!a.busy} onClick={() => setConfirm("logout")} className="text-meta whitespace-nowrap text-red hover:underline disabled:opacity-50">{t("settings-hubconnector.sign_out")}</button>
        </div>
      )}
      {stores && (
        <div className="px-4 py-2.5">
          <button type="button" disabled={!!a.busy} onClick={() => setConfirm("delete")} className="text-meta whitespace-nowrap text-red hover:underline disabled:opacity-50">{t("settings-hubconnector.delete_data")}</button>
        </div>
      )}
      <Confirm
        open={confirm === "logout"}
        title={t("settings-hubconnector.sign_out_title", { name: c.name })}
        message={logoutMessage(c)}
        action={t("settings-hubconnector.sign_out")}
        busy={a.busy === "logout"}
        onClose={() => setConfirm("")}
        onConfirm={() => void a.run("logout", () => connectorLogout(c.id, a.client), () => setConfirm(""))}
      />
      <Confirm
        open={confirm === "delete"}
        title={t("settings-hubconnector.delete_data_title", { name: c.name })}
        message={t("settings-hubconnector.delete_data_message", { name: c.name })}
        action={t("settings-hubconnector.delete")}
        busy={a.busy === "delete"}
        onClose={() => setConfirm("")}
        onConfirm={() => void a.run("delete", () => deleteConnectorData(c.id, a.client), (r) => (setDeleted(deletedLine(r as object)), setConfirm("")))}
      />
    </Group>
  );
}

function Confirm({ open, title, message, action, busy, onClose, onConfirm }: {
  open: boolean;
  title: string;
  message: string;
  action: string;
  busy: boolean;
  onClose: () => void;
  onConfirm: () => void;
}) {
  return (
    <Dialog
      open={open}
      onClose={() => !busy && onClose()}
      title={title}
      width={420}
      footer={
        <>
          <Button tone="quiet" onClick={onClose} disabled={busy}>{t("common.cancel")}</Button>
          <Button tone="danger" busy={busy} onClick={onConfirm}>{action}</Button>
        </>
      }
    >
      <p className="text-tree-row leading-relaxed text-ink-2">{message}</p>
    </Dialog>
  );
}

export function GitHubSections({ c, reload, client }: { c: HubConnector; reload: () => Promise<void>; client: ScopedAssistantClient }) {
  const a = useActions(reload, client);
  const [auth, setAuth] = useState<GitHubAuth | null>(null);
  const [authError, setAuthError] = useState("");
  const [choosing, setChoosing] = useState<string | null>(null);
  const [signIn, setSignIn] = useState(0); // remounts the sign-in when the source changes
  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const authSeqRef = useRef(0);
  const choosingRef = useRef(false);

  const isScopeCurrent = useCallback(
    (epoch: number) => mountedRef.current && scopeEpochRef.current === epoch,
    [],
  );

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      authSeqRef.current += 1;
      choosingRef.current = false;
    };
  }, []);

  const loadAuth = useCallback(() => {
    const epoch = scopeEpochRef.current;
    const seq = ++authSeqRef.current;
    githubAuth(client).then(
      (x) => {
        if (!isScopeCurrent(epoch) || authSeqRef.current !== seq) return;
        setAuth(x);
        setAuthError("");
      },
      (e) => {
        if (!isScopeCurrent(epoch) || authSeqRef.current !== seq) return;
        setAuthError(errorText(e));
      },
    );
  }, [client, isScopeCurrent]);

  useEffect(() => {
    scopeEpochRef.current += 1;
    authSeqRef.current += 1;
    choosingRef.current = false;
    setChoosing(null);
    setAuth(null);
    setAuthError("");
    loadAuth();
    return () => {
      scopeEpochRef.current += 1;
      authSeqRef.current += 1;
      choosingRef.current = false;
    };
  }, [loadAuth]);

  const choose = async (machine: string | null) => {
    if (choosingRef.current) return;
    const epoch = scopeEpochRef.current;
    choosingRef.current = true;
    authSeqRef.current += 1;
    setChoosing(machine ?? "device");
    try {
      const next = await setGitHubAuth(machine, client);
      if (!isScopeCurrent(epoch)) return;
      setAuth(next);
      setAuthError("");
      setSignIn((n) => n + 1);
      await reload();
    } catch (e) {
      if (!isScopeCurrent(epoch)) return;
      toast(errorText(e), "error");
    } finally {
      if (scopeEpochRef.current === epoch) {
        choosingRef.current = false;
        if (mountedRef.current) setChoosing(null);
      }
    }
  };

  const row = (key: string, icon: "machine" | "key", title: string, sub: string, warn: boolean, selected: boolean, onPick: () => void) => (
    <button
      key={key}
      type="button"
      role="radio"
      aria-checked={selected}
      disabled={choosing !== null}
      onClick={onPick}
      className="flex w-full items-center gap-3 px-4 py-2.5 text-left transition-colors enabled:hover:bg-hover disabled:cursor-default"
    >
      <Icon name={icon} size={15} className="shrink-0 text-ink-3" />
      <span className="min-w-0 flex-1">
        <span className="block truncate text-meta text-ink">{title}</span>
        <span className={cx("mt-0.5 block truncate text-submeta", warn ? "text-orange" : "text-ink-3")}>{sub}</span>
      </span>
      {choosing === key ? <Spinner /> : selected ? <Icon name="check" size={14} stroke={2.6} className="shrink-0 text-accent-ink" /> : null}
    </button>
  );

  const missing = auth?.missing ?? [];
  return (
    <>
      <SwitchGroup c={c} a={a} />
      <Group title={t("settings-hubconnector.source_title")} footer={t("settings-hubconnector.source_footer")}>
        <div role="radiogroup" aria-label={t("settings-hubconnector.source_title")} className="divide-y divide-line">
          {!auth && !authError && <p className="flex items-center gap-2 px-4 py-3 text-tree-row text-ink-3"><Spinner size={11} />{t("settings-hubconnector.source_loading")}</p>}
          {authError && <p className="px-4 py-3 text-tree-row text-red">{t("settings-hubconnector.source_failed", { error: authError })}</p>}
          {auth?.machines.map((m) => row(m.id, "machine", m.name, githubMachineLine(m), githubMachineWarns(m), auth.source === "machine" && auth.machine === m.id, () => void choose(m.id)))}
          {auth && row("device", "key", t("settings-hubconnector.device_flow"), t("settings-hubconnector.device_flow_detail"), false, auth.source === "device", () => void choose(null))}
        </div>
      </Group>
      {auth?.source === "device" && isEnabled(c) && !isSignedIn(c) && (
        <SignInSteps key={signIn} c={c} client={client} reload={async () => (await reload(), loadAuth())} footer={t("settings-hubconnector.device_flow_footer")} />
      )}
      {auth && missing.length > 0 && isSignedIn(c) && (
        <Group title={t("settings-hubconnector.missing_scopes")}>
          <div className="flex items-start gap-2.5 px-4 py-3">
            <Icon name="info" size={14} className="mt-0.5 shrink-0 text-orange" />
            <p className="min-w-0 text-meta leading-relaxed text-ink select-text">{githubScopeAdvice(auth, missing)}</p>
          </div>
          {missing.flatMap((m) => m.affects).map((x) => <p key={x} className="px-4 py-2 text-tree-row text-ink-2">{x}</p>)}
        </Group>
      )}
      <DataGroup c={c} a={a} logout={false} />
    </>
  );
}

/** CI settings belong to the connector. Each repository change edits one Inbox mute. */
export function GitHubInbox({
  options,
  onSaved,
  client,
  title,
  extraRows,
}: {
  client: ScopedAssistantClient;
  options: GitHubInboxOptions;
  onSaved: (c: HubConnector) => void;
  /** Optional Group title override (defaults to `settings-hubconnector.inbox`). */
  title?: string;
  /** Optional extra rows appended inside the same Group (e.g. Saved repositories). */
  extraRows?: ReactNode;
}) {
  const [o, setO] = useState(options);
  const [repo, setRepo] = useState("");
  const [error, setError] = useState("");
  const [saving, setSaving] = useState(false);
  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const savingRef = useRef(false);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      savingRef.current = false;
    };
  }, []);

  useEffect(() => {
    scopeEpochRef.current += 1;
    savingRef.current = false;
    setO(options);
    setRepo("");
    setError("");
    setSaving(false);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [client]);

  useEffect(() => {
    if (!savingRef.current) setO(options);
  }, [options]);

  const save = async (change: { ci: string } | RepoMuteChange) => {
    if (savingRef.current) return;
    const epoch = scopeEpochRef.current;
    const before = o;
    const patch = "ci" in change
      ? { options: { ci: change.ci, ignore_branches: o.ignore_branches } }
      : { repo_mute: change };
    const next = "ci" in change
      ? { ...o, ci: change.ci }
      : { ...o, muted_repos: change.muted ? [...o.muted_repos, change.repo] : o.muted_repos.filter((r) => r !== change.repo) };
    savingRef.current = true;
    setO(next);
    setSaving(true);
    try {
      const saved = await setConnector("github", patch, undefined, client);
      if (scopeEpochRef.current !== epoch) return;
      onSaved(saved);
      if (mountedRef.current) {
        setO(githubOptions(saved.options) ?? next);
        setError("");
      }
    } catch (e) {
      if (!mountedRef.current || scopeEpochRef.current !== epoch) return;
      setO(before);
      setError(t("settings-hubconnector.save_failed", { error: errorText(e) }));
    } finally {
      if (scopeEpochRef.current === epoch) {
        savingRef.current = false;
        if (mountedRef.current) setSaving(false);
      }
    }
  };
  const add = () => {
    if (savingRef.current) return;
    const r = mutableRepo(repo, o.muted_repos);
    if (!r) return;
    setRepo("");
    void save({ repo: r, muted: true });
  };
  return (
    <Group title={title ?? t("settings-hubconnector.inbox")} footer={githubInboxFooter(o)}>
      <Row label={t("settings-hubconnector.ci_failures")}>
        {saving && <Spinner />}
        <select value={o.ci} disabled={saving} onChange={(e) => void save({ ci: e.target.value })} aria-label={t("settings-hubconnector.ci_failures")} className={cx(settingsFieldClass, "w-auto min-w-[140px]")}>
          {CI_MODES.map((m) => <option key={m.value} value={m.value}>{m.label}</option>)}
        </select>
      </Row>
      {o.muted_repos.map((r) => (
        <div key={r} className="flex items-center gap-3 px-4 py-2">
          <Icon name="bellOff" size={14} className="shrink-0 text-ink-3" />
          <span className="min-w-0 flex-1 truncate font-mono text-tree-row text-ink">{r}</span>
          <IconButton icon="trash" label={t("settings-hubconnector.unmute", { repo: r })} disabled={saving} onClick={() => void save({ repo: r, muted: false })} />
        </div>
      ))}
      <form
        className="flex items-center gap-2 px-4 py-2.5"
        onSubmit={(e) => {
          e.preventDefault();
          add();
        }}
      >
        <input value={repo} onChange={(e) => setRepo(e.target.value)} placeholder={t("settings-hubconnector.mute_placeholder")} aria-label={t("settings-hubconnector.mute_repo")} spellCheck={false} autoCapitalize="off" className={cx(connectorInputClass, "font-mono")} />
        <Button type="submit" tone="secondary" icon="plus" disabled={!mutableRepo(repo, o.muted_repos) || saving}>{t("settings-hubconnector.add")}</Button>
      </form>
      {extraRows}
      {error && <p className="px-4 py-2.5 text-label text-red">{error}</p>}
    </Group>
  );
}

/** lark-cli's watched documents (PUT …/larkcli/settings {options}, sent whole so the chat options stay): links and Wiki
 * spaces whose comments that mention you come in, and whether every comment on a document you own does. */
export function LarkCLIDocuments({ options, onSaved, client, embedded = false }: {
  client: ScopedAssistantClient;
  options: LarkCLIInboxOptions;
  onSaved: (c: HubConnector) => void;
  embedded?: boolean;
}) {
  const [o, setO] = useState(options);
  const [error, setError] = useState("");
  const [saving, setSaving] = useState(false);
  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const savingRef = useRef(false);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      savingRef.current = false;
    };
  }, []);

  useEffect(() => {
    scopeEpochRef.current += 1;
    savingRef.current = false;
    setO(options);
    setError("");
    setSaving(false);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [client]);

  useEffect(() => {
    if (!savingRef.current) setO(options);
  }, [options]);

  const save = async (next: LarkCLIInboxOptions) => {
    if (savingRef.current) return;
    const epoch = scopeEpochRef.current;
    const before = o;
    savingRef.current = true;
    setO(next);
    setSaving(true);
    try {
      const saved = await setConnector("larkcli", { options: next }, undefined, client);
      if (scopeEpochRef.current !== epoch) return;
      onSaved(saved);
      if (mountedRef.current) setError("");
    } catch (e) {
      if (!mountedRef.current || scopeEpochRef.current !== epoch) return;
      setO(before);
      setError(t("settings-hubconnector.save_failed", { error: errorText(e) }));
    } finally {
      if (scopeEpochRef.current === epoch) {
        savingRef.current = false;
        if (mountedRef.current) setSaving(false);
      }
    }
  };
  const body = (
    <>
      <LinkList label={t("settings-hubconnector.lark_docs_links")} placeholder={t("settings-hubconnector.lark_docs_link_placeholder")} values={o.documents} disabled={saving} onChange={(documents) => void save({ ...o, documents })} />
      <LinkList label={t("settings-hubconnector.lark_docs_spaces")} placeholder={t("settings-hubconnector.lark_docs_space_placeholder")} values={o.wiki_spaces} disabled={saving} onChange={(wiki_spaces) => void save({ ...o, wiki_spaces })} />
      {error && <p className="px-4 py-2.5 text-label text-red">{error}</p>}
    </>
  );
  if (embedded) {
    return (
      <div className="divide-y divide-line">
        <div className="px-4 pt-2.5 pb-1 text-label font-medium text-ink-3">{t("settings-hubconnector.lark_docs")}</div>
        {body}
        <p className="px-4 py-2 text-submeta leading-relaxed text-ink-3">{t("settings-hubconnector.lark_docs_footer")}</p>
      </div>
    );
  }
  return (
    <Group title={t("settings-hubconnector.lark_docs")} footer={t("settings-hubconnector.lark_docs_footer")}>
      {body}
    </Group>
  );
}

/** A list of links with a remove button each and a field to add one. */
function LinkList({ label, placeholder, values, disabled, onChange }: { label: string; placeholder: string; values: string[]; disabled: boolean; onChange: (next: string[]) => void }) {
  const [value, setValue] = useState("");
  const link = value.trim();
  const canAdd = link !== "" && !values.includes(link);
  return (
    <>
      {values.map((v) => (
        <div key={v} className="flex items-center gap-3 px-4 py-2">
          <Icon name="link" size={14} className="shrink-0 text-ink-3" />
          <span className="min-w-0 flex-1 truncate font-mono text-tree-row text-ink">{v}</span>
          <IconButton icon="trash" label={t("settings-hubconnector.lark_docs_remove", { link: v })} disabled={disabled} onClick={() => onChange(values.filter((x) => x !== v))} />
        </div>
      ))}
      <form
        className="flex items-center gap-2 px-4 py-2.5"
        onSubmit={(e) => {
          e.preventDefault();
          if (!canAdd) return;
          setValue("");
          onChange([...values, link]);
        }}
      >
        <input value={value} onChange={(e) => setValue(e.target.value)} placeholder={placeholder} aria-label={label} spellCheck={false} autoCapitalize="off" className={cx(connectorInputClass, "font-mono")} />
        <Button type="submit" tone="secondary" icon="plus" disabled={!canAdd || disabled}>{t("settings-hubconnector.add")}</Button>
      </form>
    </>
  );
}

/** lark-cli's triage rules: what counts as Needs you for its items, in the user's words (sent with the other options). */
export function LarkCLITriage({ options, onSaved, client, embedded = false }: {
  client: ScopedAssistantClient;
  options: LarkCLIInboxOptions;
  onSaved: (c: HubConnector) => void;
  embedded?: boolean;
}) {
  const [text, setText] = useState(options.triage_rules);
  const [error, setError] = useState("");
  const [saving, setSaving] = useState(false);
  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const savingRef = useRef(false);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      savingRef.current = false;
    };
  }, []);

  useEffect(() => {
    scopeEpochRef.current += 1;
    savingRef.current = false;
    setText(options.triage_rules);
    setError("");
    setSaving(false);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [client]);

  useEffect(() => {
    if (!savingRef.current) setText(options.triage_rules);
  }, [options.triage_rules]);

  const changed = text.trim() !== options.triage_rules.trim();
  const save = async () => {
    if (savingRef.current || !changed) return;
    const epoch = scopeEpochRef.current;
    savingRef.current = true;
    setSaving(true);
    try {
      const saved = await setConnector("larkcli", { options: { ...options, triage_rules: text } }, undefined, client);
      if (scopeEpochRef.current !== epoch) return;
      onSaved(saved);
      if (mountedRef.current) setError("");
    } catch (e) {
      if (!mountedRef.current || scopeEpochRef.current !== epoch) return;
      setError(t("settings-hubconnector.save_failed", { error: errorText(e) }));
    } finally {
      if (scopeEpochRef.current === epoch) {
        savingRef.current = false;
        if (mountedRef.current) setSaving(false);
      }
    }
  };
  const body = (
    <div className="flex flex-col gap-2 px-4 py-3">
      <textarea value={text} onChange={(e) => setText(e.target.value)} maxLength={4000} rows={4} placeholder={t("settings-hubconnector.lark_triage_placeholder")} aria-label={t("settings-hubconnector.lark_triage")} disabled={saving} className={cx(connectorInputClass, "min-h-24 resize-y py-2")} />
      <div className="flex justify-end">
        <Button tone="primary" busy={saving} disabled={!changed || saving} onClick={() => void save()}>{t("settings-hubconnector.lark_triage_save")}</Button>
      </div>
      {error && <p className="text-label text-red">{error}</p>}
    </div>
  );
  if (embedded) {
    return (
      <div>
        <div className="px-4 pt-2.5 pb-1 text-label font-medium text-ink-3">{t("settings-hubconnector.lark_triage")}</div>
        {body}
        <p className="px-4 pb-2.5 text-submeta leading-relaxed text-ink-3">{t("settings-hubconnector.lark_triage_footer")}</p>
      </div>
    );
  }
  return (
    <Group title={t("settings-hubconnector.lark_triage")} footer={t("settings-hubconnector.lark_triage_footer")}>
      {body}
    </Group>
  );
}
