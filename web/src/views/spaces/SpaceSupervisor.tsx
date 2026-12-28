// Audience: people choosing which conversation looks after the work in a space.
import { useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { refreshDirectionTree } from "../../lib/direction-tree";
import { onDefaultManager, onManagerChoice, shownManager } from "../../lib/manager-choice";
import { href, onLinkClick } from "../../lib/router";
import { refreshSpaceTrack, setSpaceSupervisor, type Track } from "../../lib/tracks";
import type { Session } from "../../lib/types";
import { Button } from "../../ui/atoms";
import { ListError } from "../../ui/ListError";
import { conversationTitle } from "../assistant/conversations";
import { SectionTitle } from "../assistant/parts";

const spaceAuthScope = () => JSON.stringify([credentialOwner(), shownManager()]);
const subscribeSpaceAuthScope = (listener: () => void) => {
  const stops = [subscribeCredentialOwner(listener), onManagerChoice(listener), onDefaultManager(listener)];
  return () => stops.forEach((stop) => stop());
};

export function SpaceSupervisor({ track, conversations, loadError, onReload }: {
  track: Track; conversations: Session[] | null; loadError: string; onReload: () => Promise<void>;
}) {
  const field = useId();
  const authScope = useSyncExternalStore(subscribeSpaceAuthScope, spaceAuthScope, spaceAuthScope);
  const viewScope = JSON.stringify([track.slug, authScope]);
  const [renderedScope, setRenderedScope] = useState(viewScope);
  const [selected, setSelected] = useState("");
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState<{ stage: "write" | "refresh"; id: string; original: string } | null>(null);

  const locked = useRef(false);
  const alive = useRef(true);
  const scopeEpochRef = useRef(0);
  const authScopeEpochRef = useRef(0);
  const activeScopeRef = useRef(viewScope);
  const activeAuthScopeRef = useRef(authScope);

  if (renderedScope !== viewScope) {
    setRenderedScope(viewScope);
    setSelected("");
    setBusy(false);
    setFailure(null);
  }

  useLayoutEffect(() => {
    if (activeAuthScopeRef.current !== authScope) {
      activeAuthScopeRef.current = authScope;
      authScopeEpochRef.current += 1;
    }
    if (activeScopeRef.current !== viewScope) {
      activeScopeRef.current = viewScope;
      scopeEpochRef.current += 1;
      locked.current = false;
    }
  }, [authScope, viewScope]);

  useLayoutEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
      scopeEpochRef.current += 1;
      locked.current = false;
    };
  }, []);

  const supervisor = track.supervisor;
  const current = conversations?.find((s) => s.session_id === supervisor?.conversation_id);
  const candidates = (conversations ?? []).filter((s) => !s.archived && s.session_id !== supervisor?.conversation_id);
  const route = supervisor ? { name: "track" as const, slug: track.slug, sid: supervisor.conversation_id } : undefined;

  const change = async (id: string, refreshOnly = false) => {
    if (!alive.current || locked.current) return;
    const targetSlug = track.slug;
    const targetAuthScope = spaceAuthScope();
    const scopeEpoch = scopeEpochRef.current;
    const authEpoch = authScopeEpochRef.current;
    locked.current = true;
    setBusy(true);
    setFailure(null);
    const sameAuthScope = () => spaceAuthScope() === targetAuthScope && (!alive.current || authScopeEpochRef.current === authEpoch);
    const sameView = () => alive.current && scopeEpochRef.current === scopeEpoch && spaceAuthScope() === targetAuthScope;
    let written = refreshOnly;
    try {
      if (!refreshOnly) await setSpaceSupervisor(targetSlug, id);
      written = true;
      if (!sameAuthScope()) return;
      await refreshSpaceTrack(targetSlug);
      if (!sameAuthScope()) return;
      // This cache owns global progress; it must not mix spaces into sidebar directions.
      if (!await refreshDirectionTree({ force: true })) throw new Error(t("spaces.supervisor_refresh_failed"));
      if (sameView()) setSelected("");
    } catch (e) {
      if (sameView()) setFailure({ stage: written ? "refresh" : "write", id, original: errorText(e) });
    } finally {
      if (alive.current && scopeEpochRef.current === scopeEpoch) {
        locked.current = false;
        setBusy(false);
      }
    }
  };

  return (
    <section className="mb-5" aria-label={t("spaces.supervisor")} data-space-supervisor aria-busy={busy}>
      <SectionTitle center>{t("spaces.supervisor")}</SectionTitle>
      <form className="flex flex-col gap-3 rounded-card bg-surface p-4 shadow-card" onSubmit={(event) => {
        event.preventDefault();
        if (selected && candidates.some((s) => s.session_id === selected) && failure?.stage !== "refresh") void change(selected);
      }}>
        <p className="text-meta text-ink-2" role="status">
          {busy ? t("spaces.supervisor_saving") : route ? (
            <a className="font-medium text-accent-ink hover:underline" href={href(route)} onClick={(e) => onLinkClick(e, route)}>
              {current ? conversationTitle(current) : supervisor?.name || t("spaces.supervisor_assigned")}
            </a>
          ) : t("spaces.supervisor_unset")}
        </p>
        <p className="text-label text-ink-3">{t("spaces.supervisor_hint")}</p>
        {loadError ? <ListError text={t("spaces.load_failed")} original={loadError} onRetry={() => void onReload()} /> : (
          <div className="flex flex-wrap items-end gap-2">
            <label className="flex min-w-0 flex-1 flex-col gap-1 text-label text-ink-2" htmlFor={field}>
              {t("spaces.supervisor_conversation")}
              <select id={field} value={selected} disabled={busy || failure?.stage === "refresh" || !conversations} onChange={(e) => setSelected(e.target.value)} className="w-full rounded-control bg-field px-3 py-2 text-meta text-ink shadow-hairline">
                <option value="">{t("spaces.supervisor_choose")}</option>
                {candidates.map((s) => <option key={s.session_id} value={s.session_id}>{conversationTitle(s)}</option>)}
              </select>
            </label>
            <Button type="submit" size="sm" busy={busy} disabled={!selected || !candidates.some((s) => s.session_id === selected) || failure?.stage === "refresh"}>
              {t(supervisor ? "spaces.supervisor_replace" : "spaces.supervisor_assign")}
            </Button>
          </div>
        )}
        {supervisor && (
          <div>
            <Button tone="quiet" size="sm" disabled={busy || failure?.stage === "refresh"} onClick={() => void change("")}>{t("spaces.supervisor_remove")}</Button>
          </div>
        )}
        {failure && <ListError text={t(failure.stage === "refresh" ? "spaces.supervisor_refresh_failed" : "spaces.supervisor_failed")} original={failure.original} onRetry={() => void change(failure.id, failure.stage === "refresh")} />}
      </form>
    </section>
  );
}
