// Changing a file's or folder's permissions in the Files panel (#5831; iOS FilePermissionsSheet): read, write and run
// for the owner, the group and everyone else; Save asks first and says what changes. Not for a Windows computer, nor
// where the computer takes no changes. docs/protocol/protocol.md "Changing files" (`files/chmod`).
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { t } from "../../../i18n";
import { api, enc, errorText, isAbort } from "../../../lib/api";
import { opErrorText } from "../../../lib/file-ops";
import { fileName, type FileInfo } from "../../../lib/files";
import { modeOctal, modeSymbolic } from "../../../lib/files-nav";
import { Button, Dialog, Loading, toast } from "../../../ui/atoms";
import { accessWords } from "./FileInfo";

export const FILE_CHMOD_FEATURE = "file_chmod";

/** What changes between two modes, for whom: "Everyone else: Read only → Read & run". */
export function modeChangeWords(from: number, to: number): string {
  const who = [t("files-info.owner"), t("files-perm.group"), t("files-perm.others")];
  return [6, 3, 0]
    .map((shift, i) => (((from >> shift) & 7) === ((to >> shift) & 7) ? "" : `${who[i]}: ${accessWords((from >> shift) & 7)} → ${accessWords((to >> shift) & 7)}`))
    .filter(Boolean)
    .join(" · ");
}

export function PermissionsDialog({ mid, cwd, path, mode, onClose, onChanged }: {
  mid: string;
  cwd: string;
  path: string;
  /** The bits now, when known; else read here. */
  mode?: number;
  onClose: () => void;
  onChanged: (mode: number) => void;
}) {
  const scopeKey = JSON.stringify([mid, cwd, path]);
  const initialMode = mode === undefined ? null : mode & 0o777;
  const [old, setOld] = useState<number | null>(initialMode);
  const [bits, setBits] = useState(initialMode ?? 0);
  const [names, setNames] = useState<{ owner?: string; group?: string }>({});
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const mountedRef = useRef(true);
  const epochRef = useRef(0);
  const busyRef = useRef(false);
  const prevScopeRef = useRef(scopeKey);
  const onCloseRef = useRef(onClose);
  const onChangedRef = useRef(onChanged);
  useLayoutEffect(() => {
    onCloseRef.current = onClose;
    onChangedRef.current = onChanged;
  });
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      epochRef.current += 1;
      busyRef.current = false;
    };
  }, []);
  useEffect(() => {
    if (prevScopeRef.current !== scopeKey) {
      prevScopeRef.current = scopeKey;
      epochRef.current += 1;
      busyRef.current = false;
      setOld(initialMode);
      setBits(initialMode ?? 0);
      setNames({});
      setAsking(false);
      setBusy(false);
      setError("");
    }
    const epoch = epochRef.current;
    const ac = new AbortController();
    api<{ stats: FileInfo[] }>(`/machines/${enc(mid)}/stat?path=${enc(path)}&cwd=${enc(cwd)}&detail=1`, { signal: ac.signal })
      .then((r) => {
        if (ac.signal.aborted || !mountedRef.current || epochRef.current !== epoch) return;
        const info = r.stats[0];
        setNames({ owner: info?.owner, group: info?.group });
        if (initialMode === null && info?.mode !== undefined) {
          setOld(info.mode & 0o777);
          setBits(info.mode & 0o777);
        }
      })
      // An abort is this effect cleaning up (a closed dialog, or React mounting it twice in development): not an error.
      .catch((e) => {
        if (!ac.signal.aborted && !isAbort(e) && mountedRef.current && epochRef.current === epoch && initialMode === null) {
          setError(errorText(e));
        }
      });
    return () => ac.abort();
    // read once per target path
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [scopeKey, mid, cwd, path]);

  const save = async () => {
    if (busyRef.current || !mountedRef.current) return;
    const epoch = epochRef.current;
    busyRef.current = true;
    setBusy(true);
    try {
      const r = await api<{ mode: number }>(`/machines/${enc(mid)}/files/chmod`, { method: "POST", json: { path, cwd, mode: bits } });
      if (!mountedRef.current || epochRef.current !== epoch) return;
      toast(t("files-perm.changed"), "ok");
      onChangedRef.current(r.mode);
      onCloseRef.current();
    } catch (e) {
      if (mountedRef.current && epochRef.current === epoch) {
        setAsking(false);
        setError(opErrorText(e));
      }
    } finally {
      if (epochRef.current === epoch) {
        busyRef.current = false;
        if (mountedRef.current) setBusy(false);
      }
    }
  };

  const rows = [
    { title: t("files-info.owner"), detail: names.owner, shift: 6 },
    { title: t("files-perm.group"), detail: names.group, shift: 3 },
    { title: t("files-perm.others"), detail: undefined, shift: 0 },
  ];
  const cols = [t("files-perm.read"), t("files-perm.write"), t("files-perm.run")];
  return (
    <>
      <Dialog
        open={!asking}
        onClose={onClose}
        title={t("files-perm.title", { name: fileName(path) })}
        width={420}
        footer={
          <>
            <Button onClick={onClose}>{t("files-editor.cancel")}</Button>
            <Button tone="primary" disabled={old === null || old === bits} onClick={() => setAsking(true)}>{t("files-perm.change")}</Button>
          </>
        }
      >
        {old === null ? (
          error ? <p className="text-xs text-red">{error}</p> : <div className="flex h-24 items-center justify-center"><Loading label={t("files-info.loading")} /></div>
        ) : (
          <div className="flex flex-col gap-3" data-testid="permissions">
            <table className="w-full text-xs">
              <thead>
                <tr className="text-submeta text-ink-3">
                  <th />
                  {cols.map((c) => <th key={c} className="pb-1 font-medium">{c}</th>)}
                </tr>
              </thead>
              <tbody>
                {rows.map((r) => (
                  <tr key={r.shift} className="border-t border-line">
                    <td className="py-2 pr-2 text-ink">
                      {r.title}
                      {r.detail && <span className="block text-submeta text-ink-3">{r.detail}</span>}
                    </td>
                    {[4, 2, 1].map((bit, i) => {
                      const mask = bit << r.shift;
                      return (
                        <td key={bit} className="text-center">
                          <input
                            type="checkbox"
                            aria-label={`${r.title}: ${cols[i]}`}
                            checked={(bits & mask) !== 0}
                            onChange={(e) => setBits((b) => (e.target.checked ? b | mask : b & ~mask))}
                            className="size-4 accent-[var(--accent)]"
                          />
                        </td>
                      );
                    })}
                  </tr>
                ))}
              </tbody>
            </table>
            <p className="font-mono text-xs text-ink">{modeSymbolic(bits)} · {modeOctal(bits)}{old !== bits && <span className="text-ink-3"> ({t("files-perm.before", { code: `${modeSymbolic(old)} · ${modeOctal(old)}` })})</span>}</p>
            <p className="text-xs text-ink-3">{t("files-perm.run_hint")}</p>
            {error && <p role="alert" className="text-xs text-red">{error}</p>}
          </div>
        )}
      </Dialog>
      <Dialog
        open={asking}
        onClose={() => { if (!busyRef.current) setAsking(false); }}
        title={t("files-perm.confirm_title", { name: fileName(path) })}
        footer={
          <>
            <Button disabled={busy} onClick={() => setAsking(false)}>{t("files-editor.cancel")}</Button>
            <Button tone="primary" busy={busy} disabled={busy} onClick={() => void save()}>{t("files-perm.change")}</Button>
          </>
        }
      >
        <p className="text-xs text-ink-2">{old !== null && modeChangeWords(old, bits)}</p>
        <p className="mt-2 font-mono text-xs text-ink-2">{old !== null && `${modeSymbolic(old)} (${modeOctal(old)}) → ${modeSymbolic(bits)} (${modeOctal(bits)})`}</p>
      </Dialog>
    </>
  );
}
