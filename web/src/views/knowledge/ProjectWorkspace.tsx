import { useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { api, enc, isAbort } from "../../lib/api";
import { plainErrorText } from "./plain-error";
import { conversationPage } from "../../lib/conversation-page";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { openPanel } from "../../lib/panel";
import { href, onLinkClick } from "../../lib/router";
import { useStore } from "../../lib/store";
import { Button, Dialog, IconButton, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { DisclosureHeader } from "../../ui/DisclosureSection";
import { briefLines, materialGroups } from "./project-materials";

type Scope = { auth: { token: string; tokenOwner: string; headers: Record<string, string> }; current: () => boolean };
type Desk = { project: string; name: string; direction_id: string; folder: string; worker?: boolean };

// Only the assistant's own local index supplies folders. A KB link, tag or generated summary cannot name a file.
export function projectDesks(text: string, project: string): Desk[] {
  const index: unknown = JSON.parse(text);
  if (!Array.isArray(index)) throw new Error(t("knowledge-kbdetail.unavailable"));
  return index.filter((d): d is Desk => d?.project === project && typeof d.name === "string" && d.name.trim() &&
    typeof d.direction_id === "string" && /^[\w-]+$/.test(d.direction_id) &&
    typeof d.folder === "string" && /^[a-z0-9_-]+\/directions\/[a-z0-9_-]+$/.test(d.folder));
}

export function useProjectDesks(project: string, auth: Scope["auth"], current: Scope["current"]) {
  const assistant = useStore((s) => s.assistant);
  const mid = assistant?.machine_id;
  const cwd = assistant?.cwd;
  const [retry, setRetry] = useState(0);
  const [result, setResult] = useState<{ path: string; desks?: Desk[] }>();
  const path = project && cwd && mid && assistant?.manager === auth.headers[MANAGER_HEADER]
    ? `/machines/${enc(mid)}/file?path=${enc(cwd + "/workspaces/projects.json")}` : "";
  useEffect(() => {
    if (!path || !current()) return;
    const controller = new AbortController();
    const valid = () => !controller.signal.aborted && current();
    void api<{ text: string }>(path, { ...auth, signal: controller.signal }).then(({ text }) => {
      if (valid()) setResult({ path, desks: projectDesks(text, project) });
    }).catch((err) => {
      if (valid() && !isAbort(err)) setResult({ path });
    });
    return () => controller.abort();
  }, [auth, current, path, project, retry]);
  const desks = result?.path === path ? result.desks : undefined;
  return { desks, mid, cwd, auth, manager: assistant?.manager, loading: path && result?.path !== path,
    reload: () => { setResult(undefined); setRetry((n) => n + 1); } };
}

/** True once at least one direction workspace desk is loaded and renderable for the active project. */
export function hasProjectDesks(workspace: Pick<ReturnType<typeof useProjectDesks>, "desks" | "mid" | "cwd" | "loading">): boolean {
  return Boolean(!workspace.loading && workspace.desks?.length && workspace.mid && workspace.cwd);
}

type DeskScope = Scope & { root: string; mid: string; desk: Desk };
type DocumentName = "CURRENT.md" | "DECISIONS.md" | "FILES.md";

function useDeskFile({ root, mid, auth, current }: DeskScope, file: DocumentName) {
  const [value, setValue] = useState<string | null>();
  useEffect(() => {
    const controller = new AbortController();
    const valid = () => !controller.signal.aborted && current();
    if (valid()) void api<{ text?: string }>(`/machines/${enc(mid)}/file?path=${enc(root + "/" + file)}`,
      { ...auth, signal: controller.signal, dedupe: false }).then(({ text }) => {
      if (valid()) setValue(text ?? null);
    }).catch(() => { if (valid()) setValue(null); });
    return () => controller.abort();
  }, [root, mid, file, auth, current]);
  return value;
}

function openFile({ root, mid, current }: DeskScope, file: string) {
  if (current()) openPanel({ kind: "file", mid, path: root + "/" + file, readOnly: file.startsWith("topics/") });
}

function Overview({ scope }: { scope: DeskScope }) {
  const summary = useDeskFile(scope, "CURRENT.md");
  const decisions = useDeskFile(scope, "DECISIONS.md");
  const blocks = [
    { title: t("knowledge-kbdetail.progress"), file: "CURRENT.md", text: summary },
    { title: t("knowledge-kbdetail.decisions"), file: "DECISIONS.md", text: decisions },
  ];
  return <div className="space-y-5">
    {blocks.map(({ title, file, text }) => {
      const lines = briefLines(text ?? "", file === "DECISIONS.md");
      return <section key={file} className="space-y-2">
        <div className="flex items-center justify-between gap-3">
          <h3 className="text-sm font-semibold text-ink">{title}</h3>
          <button type="button" onClick={() => openFile(scope, file)}
            className="inline-flex items-center gap-1 rounded-control px-1 py-1 text-meta text-ink-2 hover:bg-hover hover:text-ink">
            {t("knowledge-kbdetail.original")}<Icon name="chevronRight" size={12} />
          </button>
        </div>
        {text === undefined ? <Loading /> : !lines.length ?
          <p className="text-sm text-ink-3">{t("knowledge-kbdetail.no_excerpt")}</p> :
          lines.map((line, i) => <div key={i} className="flex items-start gap-2 text-sm leading-relaxed text-ink-2">
            {file === "DECISIONS.md" && <span aria-hidden className="mt-2 size-1.5 shrink-0 rounded-full bg-ink-3" />}
            <p className="line-clamp-3 min-w-0 break-words select-text">{line}</p>
          </div>)}
      </section>;
    })}
  </div>;
}

function WorkspaceFiles({ scope }: { scope: DeskScope }) {
  const index = useDeskFile(scope, "FILES.md");
  const [query, setQuery] = useState("");
  const groups = useMemo(() => materialGroups(index ?? ""), [index]);
  const q = query.trim().toLowerCase();
  const matches = (title: string) => title.toLowerCase().includes(q);
  const refs = [
    ["CURRENT.md", "pin", t("knowledge-kbdetail.context")],
    ["DECISIONS.md", "list", t("knowledge-kbdetail.decisions")],
    ["INDEX.md", "book", t("knowledge-kbdetail.documents")],
    ["FILES.md", "folder", t("knowledge-kbdetail.outputs")],
  ];
  if (scope.desk.worker) refs.push(["WORKER.md", "file", t("knowledge-kbdetail.worker")]);
  const results = groups.map((g) => matches(g.name) ? g : {
    ...g, files: g.files.filter((f) => matches(f.title) || matches(f.type) || matches(f.date)),
  }).filter((g) => g.files.length);
  const total = results.reduce((sum, g) => sum + g.files.length, 0);
  const [open, setOpen] = useState<Set<string>>(new Set());
  return <div className="space-y-5">
    <div className="flex flex-wrap gap-x-2 gap-y-1">
      {refs.map(([file, icon, title]) => <button key={file} type="button" onClick={() => openFile(scope, file)}
        className="inline-flex items-center gap-1.5 rounded-control bg-field px-2.5 py-2 text-meta text-ink-2 hover:bg-hover hover:text-ink">
        <Icon name={icon} size={14} />{title}
      </button>)}
    </div>
    <div className="flex flex-wrap items-center justify-between gap-2">
      <h3 className="text-sm font-semibold text-ink">{t("knowledge-kbdetail.files")}
        {index && <span className="ml-2 font-normal text-ink-3 tabular-nums">{total}</span>}
      </h3>
      <Button tone="quiet" icon="folder" onClick={() => {
        if (scope.current()) openPanel({ kind: "files", mid: scope.mid, cwd: scope.root, sid: "" });
      }}>{t("knowledge-kbdetail.open_folder")}</Button>
    </div>
    {index === undefined ? <Loading /> : !groups.length ?
      <p className="text-sm text-ink-2">{t("knowledge-kbdetail.no_files")}</p> : <>
      <label className="flex items-center gap-2 rounded-control border border-line bg-field px-3 py-2 text-ink-3 focus-within:border-accent">
        <Icon name="search" size={15} />
        <input type="search" value={query} onChange={(event) => setQuery(event.target.value)}
          aria-label={t("knowledge-kbdetail.find_file")} placeholder={t("knowledge-kbdetail.find_file")}
          className="min-w-0 flex-1 bg-transparent text-sm text-ink outline-none placeholder:text-ink-3" />
      </label>
      {!total && <p className="text-sm text-ink-2">{t("knowledge-kbdetail.no_matches")}</p>}
      <div className="divide-y divide-line">
        {results.map(({ name, files }) => {
          const visible = !!q || open.has(name);
          return <div key={name}>
            {q ? <h4 className="py-3 text-sm font-medium text-ink">{name}</h4> :
              <DisclosureHeader open={visible} onToggle={() => setOpen((old) => {
                const next = new Set(old);
                if (visible) next.delete(name); else next.add(name);
                return next;
              })} className="flex w-full items-center gap-2 rounded-control px-1 py-3 text-sm text-ink hover:bg-hover">
                <Icon name="folder" size={16} className="text-ink-2" />
                <span className="min-w-0 flex-1 break-words font-medium">{name}</span>
                <span className="pr-2 text-xs tabular-nums text-ink-3">{files.length}</span>
              </DisclosureHeader>}
            {visible && files.map((file) => <button type="button" key={file.path} onClick={() => openFile(scope, file.path)}
              className="flex w-full items-center gap-2 rounded-control py-2 pr-2 pl-5 text-left hover:bg-hover">
              <Icon name="file" size={15} className="shrink-0 text-ink-3" />
              <span className="min-w-0 flex-1 break-words text-sm text-ink">{file.title}</span>
              <span className="text-xs text-ink-3">{file.type}</span>
              <time className="hidden shrink-0 text-xs tabular-nums text-ink-3 @lg:inline">{file.date}</time>
            </button>)}
          </div>;
        })}
      </div>
    </>}
  </div>;
}

export function ProjectWorkspace({ workspace, expanded, current }: {
  workspace: ReturnType<typeof useProjectDesks>; expanded: boolean; current: Scope["current"];
}) {
  const { desks, mid, cwd, manager, loading, reload, auth } = workspace;
  if (!expanded && !desks?.length) return null;
  if (loading) return <Loading />;
  if (!desks || !mid || !cwd) return <div className="text-sm text-ink-2">
    {t("knowledge-kbdetail.unavailable")}
    <Button tone="quiet" onClick={reload}>{t("knowledge-kbdetail.retry")}</Button>
  </div>;
  if (!desks.length) return <p className="text-sm leading-relaxed text-ink-2">{t("knowledge-kbdetail.no_workspace")}</p>;
  return <div className="space-y-6">
    {desks.map((desk) => {
      const route = conversationPage(desk.direction_id, mid, manager);
      const root = cwd + "/workspaces/" + desk.folder;
      const scope = { root, mid, desk, current, auth };
      return <section key={JSON.stringify([mid, root, desk.direction_id])} className="space-y-4">
        <a href={href(route)} onClick={(ev) => onLinkClick(ev, route)}
          className="flex items-center gap-2 rounded-control bg-field px-3 py-2.5 text-sm text-ink hover:bg-hover">
          <Icon name="chat" size={16} className="text-ink-2" />
          <span className="min-w-0 flex-1 truncate font-medium">{desk.name}</span>
          <span className="text-xs text-ink-2">{t("knowledge-kbdetail.open_chat")}</span>
          <Icon name="chevronRight" size={13} className="text-ink-3" />
        </a>
        {expanded ? <WorkspaceFiles scope={scope} /> : <Overview scope={scope} />}
      </section>;
    })}
    {expanded && <p className="text-xs leading-relaxed text-ink-2">{t("knowledge-kbdetail.scope")}</p>}
  </div>;
}

export function RenameProject({ project, name, auth, current, onSaved }: Scope & { project: string; name: string; onSaved: () => void }) {
  const [draft, setDraft] = useState<string>();
  const [busy, setBusy] = useState(false);
  const close = () => { if (!busy) setDraft(undefined); };
  const rename = async () => {
    if (!current() || busy || !draft?.trim() || draft.trim() === name) return;
    setBusy(true);
    try {
      await api(`/kb/projects/${enc(project)}`, { ...auth, method: "PUT", json: { name: draft.trim() } });
      if (current()) { setDraft(undefined); onSaved(); }
    } catch (err) {
      if (current()) toast(plainErrorText(err), "error");
    } finally { setBusy(false); }
  };
  const label = t("knowledge-projecttree.rename");
  return <>
    <IconButton icon="pencil" label={label} onClick={() => setDraft(name)} />
    <Dialog open={draft !== undefined} title={label} onClose={close}>
      <form onSubmit={(e) => { e.preventDefault(); void rename(); }}>
        <input autoFocus aria-label={label} value={draft ?? ""} disabled={busy} onChange={(e) => setDraft(e.target.value)}
          className="w-full rounded-control border border-line bg-field px-3 py-2 text-sm text-ink" />
        <div className="mt-4 flex justify-end gap-2">
          <Button tone="quiet" disabled={busy} onClick={close}>{t("common.cancel")}</Button>
          <Button type="submit" tone="accent" busy={busy} disabled={!draft?.trim() || draft.trim() === name}>{t("common.save")}</Button>
        </div>
      </form>
    </Dialog>
  </>;
}
