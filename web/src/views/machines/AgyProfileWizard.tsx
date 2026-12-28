import { useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore, type FormEvent } from "react";
import { t } from "../../i18n";
import { addAgyProfile, isValidAgyProfileID, isValidAgyProfileName, loadAgyProfiles, type AgyProfilesResponse, type AgyProfileView } from "../../lib/agy-profiles";
import { credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { Button, copyText, Dialog, Switch } from "../../ui/atoms";

export function AgyProfileWizard({ mid, machineName = mid, initialProfile, onChange, onClose }: {
  machineName?: string;
  mid: string;
  initialProfile?: AgyProfileView;
  onChange: (profiles: AgyProfilesResponse) => void;
  onClose: () => void;
}) {
  const inputId = useId();
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scopeKey = JSON.stringify([mid, initialProfile?.id ?? "", owner]);
  const [renderedScope, setRenderedScope] = useState(scopeKey);
  const [id, setID] = useState("");
  const [name, setName] = useState("");
  const [profile, setProfile] = useState(initialProfile);
  const [busy, setBusy] = useState(false);
  const [headless, setHeadless] = useState(false);
  const [failure, setFailure] = useState("");

  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const activeScopeRef = useRef(scopeKey);
  const requestRef = useRef(0);
  const busyRef = useRef(false);
  const onChangeRef = useRef(onChange);

  if (renderedScope !== scopeKey) {
    setRenderedScope(scopeKey);
    setID("");
    setName("");
    setProfile(initialProfile);
    setBusy(false);
    setHeadless(false);
    setFailure("");
  }

  useLayoutEffect(() => {
    onChangeRef.current = onChange;
  }, [onChange]);

  useLayoutEffect(() => {
    if (activeScopeRef.current !== scopeKey) {
      activeScopeRef.current = scopeKey;
      scopeEpochRef.current += 1;
      requestRef.current += 1;
      busyRef.current = false;
    }
  }, [scopeKey]);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      requestRef.current += 1;
      busyRef.current = false;
    };
  }, []);

  const valid = isValidAgyProfileID(id) && isValidAgyProfileName(name.trim());
  const verified = profile?.signed_in === true;
  const command = headless ? profile?.headless_login_command : profile?.login_command;
  const pendingId = verified ? undefined : profile?.id;

  useEffect(() => {
    if (!pendingId) return;
    const epoch = scopeEpochRef.current;
    const targetOwner = owner;
    const controller = new AbortController();
    let timer: number | undefined;
    const isCurrent = () =>
      !controller.signal.aborted &&
      mountedRef.current &&
      scopeEpochRef.current === epoch &&
      credentialOwner() === targetOwner;
    const check = async () => {
      try {
        const profiles = await loadAgyProfiles(mid, controller.signal);
        if (!isCurrent()) return;
        const signedIn = profiles.profiles?.find((entry) => entry.id === pendingId && entry.signed_in);
        if (signedIn) {
          onChangeRef.current(profiles);
          setProfile(signedIn);
          return;
        }
      } catch {
        if (!isCurrent()) return;
      }
      if (isCurrent()) timer = window.setTimeout(check, 3000);
    };
    timer = window.setTimeout(check, 3000);
    return () => {
      controller.abort();
      if (timer !== undefined) window.clearTimeout(timer);
    };
  }, [mid, owner, pendingId]);

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (!valid || busyRef.current || !mountedRef.current) return;
    const epoch = scopeEpochRef.current;
    const targetOwner = owner;
    const token = ++requestRef.current;
    const submittedId = id;
    const submittedName = name.trim() || undefined;
    busyRef.current = true;
    setBusy(true);
    setFailure("");
    const isCurrent = () =>
      mountedRef.current &&
      scopeEpochRef.current === epoch &&
      requestRef.current === token &&
      credentialOwner() === targetOwner;
    try {
      const profiles = await addAgyProfile(mid, { id: submittedId, display_name: submittedName });
      if (!isCurrent()) return;
      const created = profiles.profiles?.find((entry) => entry.id === submittedId);
      if (!created) throw new Error(t("agy-profile-login.missing_profile"));
      setProfile(created);
      onChangeRef.current(profiles);
    } catch (error) {
      if (!isCurrent()) return;
      setFailure(errorText(error));
    } finally {
      if (scopeEpochRef.current === epoch && requestRef.current === token) {
        busyRef.current = false;
        if (mountedRef.current) setBusy(false);
      }
    }
  }

  const title = verified ? t("agy-profile-login.verify") : profile ? t("agy-profile-login.sign_in") : t("agy-profile-login.identify", { machine: machineName });
  return (
    <Dialog open onClose={() => { if (!busyRef.current && !busy) onClose(); }} title={title}>
      {!profile && <p className="mb-3 text-meta text-ink-2">{t("agy-profile-login.isolation")}</p>}
      {verified ? (
        <div className="space-y-3">
          <p role="status" className="text-meta text-green">{t("agy-profile-login.ready", { launcher: profile?.launcher || `agy@${id}` })}</p>
          <div className="flex justify-end"><Button tone="primary" onClick={onClose}>{t("agy-profile-login.done")}</Button></div>
        </div>
      ) : profile ? (
        <div className="space-y-3">
          <p className="text-meta text-ink-2">{t("agy-profile-login.run_command")}</p>
          <Switch on={headless} onChange={setHeadless} label={t("agy-profile-login.headless")} />
          {command && (
            <div className="flex flex-wrap items-center gap-2">
              <code className="min-w-0 flex-1 break-all rounded-control bg-inset p-2 text-meta text-ink">{command}</code>
              <Button onClick={() => void copyText(command, { done: t("agy-profile-login.copied"), failed: t("agy-profiles.copy_failed") })}>
                {t("agy-profile-login.copy")}
              </Button>
            </div>
          )}
          <p role="status" className="text-meta text-ink-2">{t("agy-profiles.poll_waiting")}</p>
        </div>
      ) : (
        <form onSubmit={submit} className="space-y-3">
          <div>
            <label htmlFor={inputId} className="mb-1 block text-meta text-ink-2">{t("agy-profiles.add_id_label")}</label>
            <input id={inputId} data-add-id value={id} onChange={(event) => setID(event.target.value)} required autoFocus
              disabled={busy} spellCheck={false}
              className="w-full rounded-control bg-inset px-3 py-2 text-sm outline-none focus-visible:ring-2 focus-visible:ring-accent" />
            <p className="mt-1 text-xs text-ink-3">{t("agy-profiles.add_id_hint")}</p>
            {id && <output htmlFor={inputId} className="mt-1 block break-all font-mono text-xs text-ink-2">{`agy@${id}`}</output>}
          </div>
          <label className="block text-meta text-ink-2">
            {t("agy-profiles.add_name_label")}
            <input data-add-name value={name} onChange={(event) => setName(event.target.value)} disabled={busy}
              className="mt-1 w-full rounded-control bg-inset px-3 py-2 text-sm outline-none focus-visible:ring-2 focus-visible:ring-accent" />
          </label>
          {failure && <p role="alert" className="text-meta text-red">{failure}</p>}
          <div className="flex justify-end gap-2">
            <Button type="button" onClick={onClose} disabled={busy}>{t("agy-profiles.cancel")}</Button>
            <Button type="submit" tone="primary" busy={busy} disabled={!valid}>{t("agy-profile-login.next")}</Button>
          </div>
        </form>
      )}
    </Dialog>
  );
}
