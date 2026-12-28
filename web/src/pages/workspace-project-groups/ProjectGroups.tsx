import { useCallback, useEffect, useId, useRef, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import type { ProjectGroupID, ProjectGroupsResult, WorkspaceProjectID } from "../../lib/project-groups-wire";
import { Button, cx, Dialog, Loading } from "../../ui/atoms";
import { SearchableSelect, SEARCHABLE_SELECT_THRESHOLD } from "../../ui/SearchableSelect";
import { onSegmentKey, SegmentedTrack } from "../../ui/Segmented";
import { groupOptions, requestGroups, type GroupChange, type ProjectGroupTarget } from "./project-groups";

interface Props {
  target: ProjectGroupTarget;
  machineName?: string;
  projectId?: WorkspaceProjectID;
  enabled: boolean;
  isCurrent: () => boolean;
  onChanged: () => void | Promise<unknown>;
  onClose: () => void;
}
const modes = ["move", "create", "rename", "delete"] as const;
type Mode = (typeof modes)[number];
const modeLabels = {
  move: "worktree-actions.group_move", create: "worktree-actions.group_create",
  rename: "worktree-actions.group_rename", delete: "worktree-actions.group_delete",
};
const field = "w-full min-w-0 rounded-control border border-line bg-inset px-3 py-2 text-ink outline-none focus:border-ink-3 pointer-coarse:min-h-11";

export function ProjectGroups(props: Props) {
  const { enabled, machineName, onClose } = props;
  const [catalog, setCatalog] = useState<ProjectGroupsResult>();
  const [mode, setMode] = useState<Mode>("move");
  const [projectId, setProjectId] = useState<WorkspaceProjectID | "">("");
  const [groupId, setGroupId] = useState<ProjectGroupID | "">("");
  const [destination, setDestination] = useState<ProjectGroupID | "">("");
  const [parent, setParent] = useState<ProjectGroupID | "">("");
  const [newName, setNewName] = useState("");
  const [rename, setRename] = useState<string>();
  const [confirm, setConfirm] = useState(false);
  const [busy, setBusy] = useState<"loading" | "writing" | undefined>(enabled ? "loading" : undefined);
  const [error, setError] = useState("");
  const [saved, setSaved] = useState(false);
  const pending = useRef<AbortController>(null);
  const initialized = useRef(false);
  const mounted = useRef(true);
  const scopeEpoch = useRef(0);
  const targetKey = `${props.target.manager}\0${props.target.machineId}\0${props.target.workspaceId}`;
  const lastTargetKey = useRef(targetKey);
  const live = useRef(props);
  live.current = props;

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      scopeEpoch.current += 1;
      pending.current?.abort();
      pending.current = null;
    };
  }, []);

  const request = useCallback(async (write?: { change: GroupChange; revision: ProjectGroupsResult["revision"] }) => {
    if (pending.current) return;
    if (!mounted.current || !live.current.enabled || !live.current.isCurrent()) {
      if (mounted.current) setBusy(undefined);
      return;
    }
    const epoch = scopeEpoch.current;
    const targetSnapshot = live.current.target;
    const controller = new AbortController();
    pending.current = controller;
    const current = () =>
      mounted.current && scopeEpoch.current === epoch && !controller.signal.aborted && live.current.enabled && live.current.isCurrent();
    setBusy(write ? "writing" : "loading");
    setSaved(false);
    setConfirm(false);
    try {
      const result = await requestGroups(targetSnapshot, write
        ? { ...write.change, revision: write.revision } : { op: "list" }, controller.signal, current);
      if (!current()) return;
      setCatalog(result);
      setError("");
      if (write) {
        setSaved(true);
        if (write.change.op === "create") setNewName("");
        if (write.change.op === "rename") setRename(undefined);
        if (write.change.op === "delete") { setGroupId(""); setRename(undefined); }
        if (result.changed_group_id && write.change.op === "create") {
          setGroupId(result.changed_group_id);
          setRename(undefined);
        }
      } else if (!initialized.current) {
        const initial = result.projects.find((p) => p.id === live.current.projectId);
        setProjectId(initial?.id ?? "");
        setGroupId(initial?.group_id ?? "");
        setDestination(initial?.group_id ?? "");
        if (!result.groups.length) setMode("create");
      }
      // A user refresh after an uncertain change also reconciles the sidebar, without reissuing a write.
      if (initialized.current) void Promise.resolve().then(() => current() && live.current.onChanged()).catch(() => {});
      initialized.current = true;
    } catch (failure) {
      if (current()) setError(errorText(failure));
    } finally {
      if (pending.current === controller) {
        pending.current = null;
        if (mounted.current && scopeEpoch.current === epoch) setBusy(undefined);
      }
    }
  }, []);
  useEffect(() => {
    scopeEpoch.current += 1;
    pending.current?.abort();
    pending.current = null;
    if (lastTargetKey.current !== targetKey) {
      lastTargetKey.current = targetKey;
      initialized.current = false;
      setCatalog(undefined);
      setMode("move");
      setProjectId("");
      setGroupId("");
      setDestination("");
      setParent("");
      setNewName("");
      setRename(undefined);
      setConfirm(false);
      setError("");
      setSaved(false);
    }
    if (!enabled) {
      setBusy(undefined);
      setConfirm(false);
    } else {
      void request();
    }
    return () => {
      scopeEpoch.current += 1;
      pending.current?.abort();
      pending.current = null;
    };
  }, [enabled, targetKey, request]);

  const groups = catalog?.groups ?? [];
  const projects = catalog?.projects ?? [];
  const group = groups.find((g) => g.id === groupId);
  const project = projects.find((p) => p.id === projectId);
  const choices = groupOptions(groups);
  const projectOptions = projects.map((p) => ({ value: p.id, label: p.path ? `${p.name} · ${p.path}` : p.name }));
  const name = mode === "create" ? newName : rename ?? group?.name ?? "";
  const locked = Boolean(busy || error) || !enabled;
  const action = (): GroupChange | undefined => {
    if (!catalog || locked) return;
    switch (mode) {
      case "move":
        if (!project || (project.group_id ?? "") === destination || (destination && !groups.some((g) => g.id === destination))) return;
        return destination ? { op: "move", project_id: project.id, group_id: destination } : { op: "ungroup", project_id: project.id };
      case "create":
        if (!name.trim() || (parent && !groups.some((g) => g.id === parent))) return;
        return { op: "create", name: name.trim(), ...(parent ? { parent_id: parent } : {}) };
      case "rename":
        if (group && name.trim() && name.trim() !== group.name) return { op: "rename", group_id: group.id, name: name.trim() };
        return;
      case "delete":
        if (group?.can_delete) return { op: "delete", group_id: group.id, confirm: true };
    }
  };
  const change = action();
  const submit = () => {
    if (mode === "delete" && !confirm) { setConfirm(true); return; }
    if (change && catalog) void request({ change, revision: catalog.revision });
  };
  const confirmActive = enabled && confirm;
  const writingActive = enabled && busy === "writing";
  const cancel = () => {
    if (writingActive) return;
    if (confirmActive) setConfirm(false);
    else onClose();
  };
  const count = t("worktree-actions.group_count", { count: group?.project_count ?? 0 });
  return <Dialog open title={t(confirmActive ? "worktree-actions.group_confirm" : "worktree-actions.group_title")} onClose={cancel}
    footer={<>
      <Button tone="quiet" onClick={cancel} disabled={writingActive}>{t(confirmActive ? "worktree-actions.cancel" : "worktree-actions.close")}</Button>
      {enabled && (error
        ? <Button onClick={() => void request()} busy={Boolean(busy)}>{t("worktree-actions.group_refresh")}</Button>
        : <Button onClick={submit} tone={mode === "delete" ? "danger" : "primary"} busy={busy === "writing"} disabled={!change}>
          {t(mode === "delete" ? "worktree-actions.group_delete_button" : "worktree-actions.save")}
        </Button>)}
    </>}>
    <div className="flex min-w-0 flex-col gap-3 text-meta text-ink">
      {machineName && <p className="break-words text-ink-2">{machineName}</p>}
      {!enabled ? <p role="alert">{t("worktree-actions.invalidated")}</p> : confirm && group ? <>
        <p className="break-words font-semibold">{choices.find((item) => item.value === group.id)?.label}</p>
        <p>{count}</p>
        <p className="text-ink-2">{t("worktree-actions.group_loss")}</p>
      </> : <>
        {busy === "loading" && <Loading />}
        {catalog && <fieldset disabled={locked} className="flex min-w-0 flex-col gap-3">
          <SegmentedTrack role="radiogroup" label={t("worktree-actions.group_title")} className="flex rounded-control p-1" thumbClassName="rounded-chip">
            {modes.map((m, index) => <button key={m} type="button" role="radio" aria-checked={mode === m} data-selected={mode === m}
              tabIndex={mode === m ? 0 : -1} onClick={() => { setMode(m); setSaved(false); }}
              onKeyDown={(event) => onSegmentKey(event, index, modes.length, (i) => { setMode(modes[i]); setSaved(false); })}
              className={cx("relative z-[1] min-h-8 min-w-0 flex-1 truncate rounded-chip text-label pointer-coarse:min-h-11", mode === m ? "font-semibold text-ink" : "text-ink-2")}>
              {t(modeLabels[m])}
            </button>)}
          </SegmentedTrack>
          {mode === "move" ? <>
            <Picker title={t("worktree-actions.group_project")} placeholder={t("worktree-actions.group_pick_project")}
              options={projectOptions} value={projectId} disabled={locked} onChange={(id) => {
                setProjectId(id); setDestination(projects.find((p) => p.id === id)?.group_id ?? ""); setSaved(false);
              }} />
            <Picker title={t("worktree-actions.group_destination")} placeholder={t("worktree-actions.group_none")}
              options={choices} value={destination} disabled={locked} onChange={(id) => { setDestination(id); setSaved(false); }} />
            <p className="text-ink-2">{t("worktree-actions.group_effect")}</p>
          </> : mode === "create" ? (
            <Picker title={t("worktree-actions.group_parent")} placeholder={t("worktree-actions.group_top")}
              options={choices} value={parent} disabled={locked} onChange={(id) => { setParent(id); setSaved(false); }} />
          ) : (
            <Picker title={t("worktree-actions.group_selection")} placeholder={t("worktree-actions.group_pick")}
              options={choices} value={groupId} disabled={locked} onChange={(id) => { setGroupId(id); setRename(undefined); setSaved(false); }} />
          )}
          {(mode === "create" || mode === "rename") && <label className="flex flex-col gap-1">
            {t("worktree-actions.group_name")}
            <input className={field} value={name} disabled={mode === "rename" && !group}
              onChange={(e) => { (mode === "create" ? setNewName : setRename)(e.target.value); setSaved(false); }} />
          </label>}
          {mode === "delete" && group && <p className="text-ink-2">{group.can_delete ? count : t("worktree-actions.group_protected")}</p>}
        </fieldset>}
        {saved && <p role="status" className="text-ink-2">{t("worktree-actions.group_saved")}</p>}
        {error && <p role="alert" className="break-words text-red">{error} {t("worktree-actions.group_review")}</p>}
      </>}
    </div>
  </Dialog>;
}

function Picker<ID extends ProjectGroupID | WorkspaceProjectID>({ title, placeholder, value, options, disabled, onChange }: {
  title: string; placeholder: string; value: NoInfer<ID> | ""; options: { value: ID; label: string }[];
  disabled: boolean; onChange: (id: NoInfer<ID> | "") => void;
}) {
  const id = useId();
  const missing = value && !options.some((o) => o.value === value);
  return <div className="flex min-w-0 flex-col gap-1">
    <label htmlFor={id}>{title}</label>
    {options.length > SEARCHABLE_SELECT_THRESHOLD ? (
      <SearchableSelect<ID> id={id} title={title} placeholder={placeholder} disabled={disabled}
        options={options.map((o) => ({ ...o, rawValue: "" }))} value={value || undefined} onChange={(v) => onChange(v ?? "")} />
    ) : <select id={id} className={field} value={value} disabled={disabled} onChange={(e) => {
      const raw = e.currentTarget.value;
      if (!raw) return onChange("");
      const selected = options.find((o) => o.value === raw);
      if (selected) onChange(selected.value);
    }}>
      <option value="">{placeholder}</option>
      {missing && <option value={value} disabled>{t("worktree-actions.group_missing")}</option>}
      {options.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
    </select>}
    {missing && <p role="alert" className="text-red">{t("worktree-actions.group_missing")}</p>}
  </div>;
}
