// Renaming a meeting or note from its page (#8877, docs/assistant/meeting-minutes.md "Titles (#8873)"): the hub keeps
// the name until the phone renames it again; an empty name gives it back to the phone, the calendar or the title written
// from what was said.
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, enc, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { composing } from "../../lib/send-history";
import { Button, Dialog, toast } from "../../ui/atoms";
import { inputClass } from "../../views/assistant/parts";

/** The most of a name the hub takes. */
const TITLE_MAX = 200;

function managerHeader(headers: Record<string, string>): string {
  for (const [k, v] of Object.entries(headers)) {
    if (k.toLowerCase() === "x-persona-manager") return v;
  }
  return "";
}

/** Whether the shown name is someone's or written from what was said (the hub says where it comes from); absent, the
 *  recording is named only by when it started, and the field starts empty. */
export function namedBy(meta?: Record<string, unknown> | null): string {
  return typeof meta?.name_source === "string" ? meta.name_source : "";
}

export function RecordingRenameDialog({
  id,
  name,
  source,
  auth,
  onClose,
  onDone,
}: {
  id: string;
  /** The name shown now. */
  name: string;
  /** Where it comes from (`name_source`): "" while it is named only by when it started. */
  source: string;
  /** The page's credentials and manager. */
  auth: { headers: Record<string, string> } & Record<string, unknown>;
  onClose: () => void;
  /** Saved: the page reads the recording again. */
  onDone: () => void;
}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const explicitToken = typeof auth.token === "string" ? auth.token : undefined;
  const authOwner = explicitToken !== undefined && typeof auth.tokenOwner === "string" ? auth.tokenOwner : owner;
  const manager = managerHeader(auth.headers);
  const scope = JSON.stringify([id, authOwner, manager]);
  const initial = source ? name : "";
  const [draft, setDraft] = useState<{ scope: string; value: string }>(() => ({ scope, value: initial }));
  const [busyScope, setBusyScope] = useState<string | null>(null);
  const title = draft.scope === scope ? draft.value : initial;
  const busy = busyScope === scope;
  const busyRef = useRef(false);
  const mountedRef = useRef(true);
  const epochRef = useRef(0);
  const activeScopeRef = useRef(scope);
  activeScopeRef.current = scope;
  const activeTokenRef = useRef(explicitToken);
  activeTokenRef.current = explicitToken;
  const abortRef = useRef<AbortController | null>(null);

  useEffect(() => {
    mountedRef.current = true;
    const epoch = ++epochRef.current;
    busyRef.current = false;
    abortRef.current?.abort();
    abortRef.current = null;
    setDraft((prev) => (prev.scope === scope ? prev : { scope, value: initial }));
    setBusyScope((prev) => (prev === scope ? prev : null));
    return () => {
      if (epochRef.current === epoch) epochRef.current += 1;
      busyRef.current = false;
      abortRef.current?.abort();
      abortRef.current = null;
    };
    // Reset only when recording/manager/credential identity changes, not when name refreshes in place.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [scope, explicitToken]);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const trimmed = title.trim();
  const changed = trimmed !== initial.trim() && trimmed.length <= TITLE_MAX;
  const save = async () => {
    if (!changed || busyRef.current) return;
    if (explicitToken === undefined && credentialOwner() !== owner) return;
    const epoch = epochRef.current;
    const targetId = id;
    const requestScope = scope;
    const requestToken = explicitToken;
    const requestOwner = owner;
    const isCurrent = () =>
      mountedRef.current &&
      epochRef.current === epoch &&
      activeScopeRef.current === requestScope &&
      activeTokenRef.current === requestToken &&
      (requestToken !== undefined || credentialOwner() === requestOwner);
    busyRef.current = true;
    setBusyScope(requestScope);
    const ac = new AbortController();
    abortRef.current = ac;
    try {
      await api(`/recordings/${enc(targetId)}/title`, { method: "PUT", json: { title: trimmed }, ...auth, signal: ac.signal });
      if (!isCurrent()) return;
      toast(trimmed ? t("recording.renamed") : t("recording.rename_cleared"), "ok");
      onDone();
      onClose();
    } catch (e) {
      if (!isCurrent() || isAbort(e)) return;
      toast(t("recording.rename_failed", { error: errorText(e) }), "error");
      busyRef.current = false;
      setBusyScope((prev) => (prev === requestScope ? null : prev));
    } finally {
      if (abortRef.current === ac) abortRef.current = null;
    }
  };
  const close = () => {
    if (!busy && !busyRef.current) onClose();
  };
  return (
    <Dialog
      open
      onClose={close}
      title={t("recording.rename_title")}
      width={420}
      footer={
        <>
          <Button tone="quiet" disabled={busy} onClick={close}>{t("common.cancel")}</Button>
          <Button tone="primary" busy={busy} disabled={!changed} onClick={() => void save()}>{t("common.save")}</Button>
        </>
      }
    >
      <input
        className={inputClass}
        value={title}
        maxLength={TITLE_MAX}
        autoFocus
        onFocus={(e) => e.currentTarget.select()}
        onChange={(e) => setDraft({ scope, value: e.target.value.replace(/[\r\n]+/g, " ") })}
        onKeyDown={(e) => e.key === "Enter" && !composing(e.nativeEvent) && void save()}
        placeholder={t("recording.rename_placeholder")}
        aria-label={t("recording.rename_title")}
      />
      <p className="mt-1.5 text-submeta leading-relaxed text-ink-3">{t("recording.rename_hint")}</p>
    </Dialog>
  );
}
