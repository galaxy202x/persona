// Choose Agents first. Optional assignments keep their existing @ handles. Peers use local, non-identifying handles.
// The hub adds the owner. A new group receives neither conversation history nor permission to start work.
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { botRowKeys, omitListedBotHomes } from "../../lib/agent-bot";
import { providerLabel, refreshAgentSessions, useAgentList, type AgentSession } from "../../lib/agents";
import { errorText } from "../../lib/api";
import { COLLAB_SEATS, createCollabGroup, type CollabMemberInput, type CollabSeatId } from "../../lib/collab";
import { sessionTitle } from "../../lib/format";
import { useStore } from "../../lib/store";
import type { Session } from "../../lib/types";
import { Button, cx, Dialog, IconButton } from "../../ui/atoms";
import { CheckMark } from "../../ui/CheckMark";
import { Icon } from "../../ui/icons";
import { useHubAgentSearch } from "../palette/hub-agent-search";
import { HubSearchStatus, hubSettled } from "../palette/HubSearchStatus";
import { collectCodingSessions, eligibleCodingSessions } from "./mixed-feed";

/** A relay uses the source-qualified personal Agent id, never its raw session key. */
export type SeatCandidate = { key: string; label: string; session: string } & (
  | { kind: "persona" | "coding"; machine: string }
  | { kind: "ensemble" }
);

const SEAT_LABEL: Record<CollabSeatId, () => string> = {
  architect: () => t("messages.collab_seat_architect"),
  implementer: () => t("messages.collab_seat_implementer"),
  reviewer: () => t("messages.collab_seat_reviewer"),
  verifier: () => t("messages.collab_seat_verifier"),
};

/** An Agent the hub's search found, as a seat candidate (the same as seatCandidates makes for one the page holds). */
export function seatCandidate(s: Session, kind: "persona" | "coding"): SeatCandidate {
  return { key: `${kind}:${s.machine_id}/${s.session_id}`, kind, label: sessionTitle({ ...s, cwd: "" }), machine: s.machine_id, session: s.session_id };
}

function omitBotHomeKeysFor(personal: readonly AgentSession[], keepKey?: string): ReadonlySet<string> {
  return botRowKeys(personal.filter((s) => {
    if (!s.id || !s.canSend) return false;
    if (keepKey && s.bot?.machineId && s.bot.sessionId && `coding:${s.bot.machineId}/${s.bot.sessionId}` === keepKey) return false;
    return true;
  }));
}

export function seatCandidates(
  conversations: readonly Session[],
  sessions: Record<string, Session[]>,
  personal: readonly AgentSession[] = [],
  summaries: readonly Session[] = [],
  keepKey?: string,
): SeatCandidate[] {
  const out: SeatCandidate[] = [];
  const seen = new Set<string>();
  const add = (s: Session, kind: "persona" | "coding") => {
    const key = `${kind}:${s.machine_id}/${s.session_id}`;
    if (!s.session_id || seen.has(key)) return;
    seen.add(key);
    out.push({ key, kind, label: sessionTitle({ ...s, cwd: "" }), machine: s.machine_id, session: s.session_id });
  };
  for (const s of conversations) if (!s.deleted && !s.archived) add(s, "persona");
  const persona = new Set(conversations.map((s) => `${s.machine_id}/${s.session_id}`));
  const ensembleBotKeys = omitBotHomeKeysFor(personal, keepKey);
  for (const s of omitListedBotHomes(collectCodingSessions(sessions, summaries), ensembleBotKeys)) {
    if (s.machine_id && !persona.has(`${s.machine_id}/${s.session_id}`)) add(s, "coding");
  }
  for (const s of personal) {
    const key = `ensemble:${s.id}`;
    if (!s.id || !s.canSend || seen.has(key)) continue;
    const codingHomeKey = s.bot?.machineId && s.bot.sessionId ? `coding:${s.bot.machineId}/${s.bot.sessionId}` : "";
    if (codingHomeKey && codingHomeKey === keepKey && seen.has(codingHomeKey)) continue;
    seen.add(key);
    const provider = providerLabel(s.provider);
    const label = s.title && s.title !== provider ? `${provider} · ${s.title}` : provider;
    out.push({ key, kind: "ensemble", label, session: s.id });
  }
  return out;
}

function candidateType(c: SeatCandidate) {
  if (c.kind === "persona") return t("messages.collab_candidate_persona");
  if (c.kind === "ensemble") return t("messages.collab_candidate_ensemble");
  return t("messages.collab_candidate_coding");
}

/** A writable personal chat does not imply permission to send automatically. */
export function seatMember(seat: (typeof COLLAB_SEATS)[number] | undefined, c: SeatCandidate, position = 1): CollabMemberInput {
  const displayName = seat ? `${SEAT_LABEL[seat.id]()} · ${c.label}` : c.label;
  const common = {
    participant_id: seat?.id ?? `member${position}`,
    display_name: [...displayName].slice(0, 200).join(""),
    role: seat?.role ?? "member",
  };
  switch (c.kind) {
    case "persona":
      return { ...common, kind: "persona_agent", binding: { endpoint_kind: "persona_conversation", conversation_id: c.session } };
    case "ensemble":
      return { ...common, kind: "personal_agent", binding: { endpoint_kind: "ensemble_relay", conversation_id: c.session } };
    case "coding":
      return { ...common, kind: "coding_agent", binding: { endpoint_kind: "coding_a2a", agent_ref: { machine: c.machine, session: c.session } } };
  }
}

const EMPTY: Session[] = [];
const NO_SESSIONS: Record<string, Session[]> = {};

type Selection = { key: string; seat?: CollabSeatId };
const MAX_MEMBERS = 32; // POST /collab/groups excludes the owner from this limit.

function AgentMark({ kind }: { kind: SeatCandidate["kind"] }) {
  return (
    <span className={cx("flex size-8 shrink-0 items-center justify-center rounded-full",
      kind === "persona" ? "bg-accent-tint text-accent" : kind === "coding" ? "bg-green/10 text-green" : "bg-orange/10 text-orange")}>
      <Icon name={kind === "persona" ? "spark" : kind === "coding" ? "run" : "agent"} size={16} />
    </span>
  );
}

export function CollabGroupModal({ open, initialMemberKey, onClose, onCreated }: {
  open: boolean;
  initialMemberKey?: string;
  onClose: () => void;
  onCreated: (groupId: string) => void;
}) {
  const conversations = useStore((s) => s.assistant?.conversations ?? EMPTY);
  const sessions = useStore((s) => s.sessions ?? NO_SESSIONS);
  const summaries = useStore((s) => s.sessionSummaries ?? EMPTY);
  const personal = useAgentList();
  useEffect(() => {
    if (open && !personal.loaded) void refreshAgentSessions(false);
  }, [open, personal.loaded]);
  const candidates = useMemo(() => seatCandidates(conversations, sessions, personal.sessions, summaries, initialMemberKey),
    [conversations, sessions, personal.sessions, summaries, initialMemberKey]);
  const [name, setName] = useState("");
  const [topic, setTopic] = useState("");
  const [search, setSearch] = useState("");
  const [selected, setSelected] = useState<Selection[]>(() => initialMemberKey ? [{ key: initialMemberKey }] : []);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const mountedRef = useRef(true);
  const openRef = useRef(open);
  const scopeEpochRef = useRef(0);
  const busyRef = useRef(false);
  const onCreatedRef = useRef(onCreated);

  useLayoutEffect(() => {
    openRef.current = open;
    onCreatedRef.current = onCreated;
  });

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      busyRef.current = false;
    };
  }, []);

  // What is typed also asks the hub for the Agents the page does not hold (#39431): its finds come after the matches
  // shown, and one picked stays a candidate when the search changes.
  const hub = useHubAgentSearch({ query: search, on: open });
  const [kept, setKept] = useState<SeatCandidate[]>([]);

  useLayoutEffect(() => {
    scopeEpochRef.current += 1;
    busyRef.current = false;
    setBusy(false);
    setError("");
    setName("");
    setTopic("");
    setSearch("");
    setKept([]);
    setSelected(open && initialMemberKey ? [{ key: initialMemberKey }] : []);
    return () => {
      scopeEpochRef.current += 1;
      busyRef.current = false;
    };
  }, [open, initialMemberKey]);
  const listed = useMemo(() => {
    const keys = new Set(candidates.map((c) => c.key));
    return [...candidates, ...kept.filter((c) => !keys.has(c.key))];
  }, [candidates, kept]);
  const found = useMemo(() => {
    const persona = new Set(conversations.map((s) => `${s.machine_id}/${s.session_id}`));
    const ensembleBotKeys = omitBotHomeKeysFor(personal.sessions, initialMemberKey);
    return omitListedBotHomes(eligibleCodingSessions(hub.finds.map((f) => f.s)), ensembleBotKeys)
      .filter((s) => s.machine_id && !persona.has(`${s.machine_id}/${s.session_id}`))
      .map((s) => seatCandidate(s, "coding"));
  }, [hub.finds, conversations, personal.sessions, initialMemberKey]);
  const byKey = useMemo(() => new Map([...found, ...listed].map((c) => [c.key, c])), [found, listed]);
  const query = search.trim().toLowerCase();
  const visible = useMemo(() => {
    if (!query) return listed;
    const local = listed.filter((c) => `${c.label} ${candidateType(c)}`.toLowerCase().includes(query));
    const shown = new Set(local.map((c) => c.key));
    return [...local, ...found.filter((c) => !shown.has(c.key))];
  }, [query, listed, found]);
  // Checkbox values are the owner's local choices. Reconfirming one cannot drop its assigned role.
  const cancel = (key: string) => setSelected((prev) => prev.filter((s) => s.key !== key));
  const confirm = (e: React.ChangeEvent<HTMLInputElement>) => {
    const { checked, value: key } = e.currentTarget;
    if (!checked) return cancel(key);
    const picked = byKey.get(key);
    if (!picked) return;
    if (!candidates.some((c) => c.key === key)) setKept((prev) => prev.some((c) => c.key === key) ? prev : [...prev, picked]);
    setSelected((prev) => prev.length >= MAX_MEMBERS || prev.some((s) => s.key === key)
      ? prev : [...prev, { key }]);
  };
  const assign = (key: string, seatId: string) => {
    const seat = COLLAB_SEATS.find((s) => s.id === seatId);
    setSelected((prev) => {
      if (seat && (prev.some((s) => s.seat === seat.id) || (seat.role === "chair" && byKey.get(key)?.kind === "ensemble"))) return prev;
      return prev.map((s) => s.key === key ? { key, seat: seat?.id } : s);
    });
  };
  const members = selected.flatMap(({ key, seat }, i) => {
    const candidate = byKey.get(key);
    return candidate ? [seatMember(COLLAB_SEATS.find((s) => s.id === seat), candidate, i + 1)] : [];
  });
  // Keep an unavailable selection visible until explicitly removed, even if a list refresh races the dialog.
  const stale = selected.length !== members.length;
  const canCreate = name.trim() !== "" && members.length > 0 && !stale && !busy;

  const isCurrent = (epoch: number) => mountedRef.current && openRef.current && scopeEpochRef.current === epoch;

  const create = async () => {
    if (!canCreate || !openRef.current || busyRef.current) return;
    const epoch = scopeEpochRef.current;
    busyRef.current = true;
    setBusy(true);
    setError("");
    try {
      const d = await createCollabGroup({ name: name.trim(), topic: topic.trim() || undefined, members });
      if (!isCurrent(epoch)) return;
      setName("");
      setTopic("");
      setSelected([]);
      setKept([]);
      setSearch("");
      onCreatedRef.current(d.group.id);
    } catch (e) {
      if (isCurrent(epoch)) setError(errorText(e));
    } finally {
      if (scopeEpochRef.current === epoch) {
        busyRef.current = false;
        if (mountedRef.current) setBusy(false);
      }
    }
  };

  return (
    <Dialog
      open={open}
      onClose={() => { if (!busyRef.current && !busy) onClose(); }}
      title={t("messages.collab_new_group")}
      width={740}
      footer={(
        <div className="flex justify-end gap-2">
          <Button tone="secondary" disabled={busy} onClick={onClose}>{t("messages.collab_cancel")}</Button>
          <Button tone="accent" busy={busy} disabled={!canCreate} onClick={() => void create()}>{t("messages.collab_create")}</Button>
        </div>
      )}
    >
      <fieldset disabled={busy} className="flex min-w-0 flex-col gap-3">
        <div className="grid min-w-0 gap-3 sm:grid-cols-2">
          <label className="flex min-w-0 flex-col gap-1">
            <span className="text-submeta text-ink-2">{t("messages.collab_group_name")}</span>
            <input value={name} onChange={(e) => setName(e.target.value)}
              className="min-w-0 rounded-control bg-field px-3 py-2 text-tree-row text-ink placeholder:text-ink-3"
              placeholder={t("messages.collab_group_name_placeholder")} />
          </label>
          <label className="flex min-w-0 flex-col gap-1">
            <span className="text-submeta text-ink-2">{t("messages.collab_group_topic")}</span>
            <input value={topic} onChange={(e) => setTopic(e.target.value)}
              className="min-w-0 rounded-control bg-field px-3 py-2 text-tree-row text-ink placeholder:text-ink-3" />
          </label>
        </div>
        <div className="grid min-w-0 divide-y divide-line rounded-card border border-line sm:grid-cols-2 sm:divide-x sm:divide-y-0">
          <div className="flex min-w-0 flex-col gap-2 p-3">
            <label className="flex h-8 shrink-0 items-center gap-2 rounded-control bg-field px-2.5 focus-within:ring-1 focus-within:ring-accent">
              <Icon name="search" size={14} className="shrink-0 text-ink-3" />
              <input type="search" value={search} onChange={(e) => setSearch(e.target.value)}
                aria-label={t("messages.collab_search")} placeholder={t("messages.collab_search")}
                className="min-w-0 flex-1 bg-transparent text-tree-row text-ink outline-none placeholder:text-ink-3" />
            </label>
            <div role="group" aria-label={t("messages.collab_seats")} className="max-h-40 space-y-1 overflow-y-auto sm:h-64 sm:max-h-64">
              {visible.map((c) => {
                const checked = selected.some((s) => s.key === c.key);
                return (
                  <label key={c.key} data-collab-candidate={c.key}
                    className={cx("flex w-full cursor-pointer items-center gap-2.5 rounded-control p-2 text-left focus-within:ring-1 focus-within:ring-inset focus-within:ring-accent has-disabled:cursor-default has-disabled:opacity-50",
                      checked ? "bg-accent/10" : "hover:bg-hover")}>
                    <input type="checkbox" name="member" value={c.key} checked={checked} className="sr-only"
                      disabled={!checked && selected.length >= MAX_MEMBERS} onChange={confirm} />
                    <AgentMark kind={c.kind} />
                    <span className="min-w-0 flex-1">
                      <span className="block truncate text-tree-row font-medium text-ink" title={c.label}>{c.label}</span>
                      <span className="block truncate text-submeta text-ink-2">{candidateType(c)}</span>
                    </span>
                    <CheckMark on={checked} round />
                  </label>
                );
              })}
              {query && <HubSearchStatus search={hub} className="text-center" />}
              {query && !visible.length && hubSettled(hub) && <p role="status" className="p-3 text-center text-submeta text-ink-2">{t("messages.empty_no_match")}</p>}
              {personal.error && <p role="status" className="text-submeta text-ink-2">{t("messages.collab_personal_unavailable")}</p>}
              {personal.loaded && !candidates.length && !query && <p role="status" className="text-submeta text-ink-2">{t("messages.collab_no_candidates")}</p>}
            </div>
          </div>
          <div className="flex min-w-0 flex-col gap-2 p-3">
            <div className="flex items-center justify-between gap-2 sm:h-8">
              <span className="text-tree-row font-semibold text-ink" aria-live="polite">{t("messages.collab_selected", { count: selected.length })}</span>
              <span className="text-submeta text-ink-2">{t("messages.collab_optional_roles")}</span>
            </div>
            <div className="max-h-40 overflow-y-auto sm:h-64 sm:max-h-64">
              {!selected.length && (
                <div className="flex h-full flex-col items-center justify-center gap-2 p-2 text-center text-submeta text-ink-3">
                  <Icon name="users" size={24} />
                  {t("messages.collab_pick_members")}
                </div>
              )}
              {selected.map(({ key, seat }, i) => {
                const c = byKey.get(key);
                const label = c?.label ?? t("messages.collab_member_unavailable");
                const roles = COLLAB_SEATS.map(({ id, role }) => ({
                  key: id,
                  label: SEAT_LABEL[id](),
                  disabled: (role === "chair" && c?.kind === "ensemble")
                    || selected.some((other) => other.key !== key && other.seat === id),
                }));
                return (
                  <div key={key} data-collab-selected={key} className="flex min-w-0 items-center gap-2 border-b border-line py-2 last:border-0">
                    <div className="min-w-0 flex-1">
                      <p className="truncate text-tree-row font-medium text-ink" title={label}>{label}</p>
                      <p className="truncate text-submeta text-ink-3">@{seat ?? `member${i + 1}`}</p>
                    </div>
                    <select value={seat ?? ""} disabled={!c} onChange={(e) => assign(key, e.target.value)}
                      aria-label={t("messages.collab_assign_role", { name: label })}
                      className="max-w-1/2 rounded-control bg-field px-2 py-1.5 text-submeta text-ink">
                      <option value="">{t("messages.collab_peer")}</option>
                      {roles.map((c) => (
                        <option key={c.key} value={c.key} disabled={c.disabled}>{c.label}</option>
                      ))}
                    </select>
                    <IconButton icon="x" label={t("messages.collab_remove_member", { name: label })} size={24} iconSize={13} onClick={() => cancel(key)} />
                  </div>
                );
              })}
            </div>
          </div>
        </div>
        <div className="space-y-1 text-submeta text-ink-2">
          <p>{t("messages.collab_seats_hint")}</p>
          {members.some((m) => m.kind === "personal_agent") && <p>{t("messages.collab_relay_hint")}</p>}
          {selected.length >= MAX_MEMBERS && <p role="status">{t("messages.collab_member_limit", { count: MAX_MEMBERS })}</p>}
          {stale && <p role="alert" className="text-red">{t("messages.collab_member_unavailable")}</p>}
        </div>
        {error && <p role="alert" className="text-submeta text-red">{error}</p>}
      </fieldset>
    </Dialog>
  );
}
