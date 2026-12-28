// Making an assistant and installing it (docs/assistant/managers.md "Install codes"): the dialog that asks for its name, and the
// one-time install code with its countdown (and the install commands when the hub gives them). Settings › Assistants
// and the sidebar's switcher both open them, so they live outside the settings chunk.
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { t } from "../i18n";
import { clock, secondsLeft } from "../lib/connect-device";
import type { InstallCode, Manager } from "../lib/managers";
import { createManager, managerError, NAME_MAX, renewCode, validName } from "../lib/managers-admin";
import { Button, copyText, cx, Dialog, IconButton, toast, useNow } from "../ui/atoms";
import { inputClass } from "./assistant/parts";

/** A code on screen: the manager it installs, and whether it replaces one already installed somewhere. */
export interface ShownCode {
  id: string;
  name: string;
  code: InstallCode;
  /** Never installed: once its code runs out the hub may have dropped it, and a new code makes it again (renewCode). */
  fresh?: boolean;
}

export function NewManager({ open, onClose, onMade }: { open: boolean; onClose: () => void; onMade: (m: Manager, code: InstallCode) => void }) {
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const mountedRef = useRef(true);
  const openRef = useRef(open);
  const scopeEpochRef = useRef(0);
  const busyRef = useRef(false);
  const onMadeRef = useRef(onMade);

  useLayoutEffect(() => {
    openRef.current = open;
    onMadeRef.current = onMade;
  });

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      busyRef.current = false;
    };
  }, []);

  useLayoutEffect(() => {
    scopeEpochRef.current += 1;
    busyRef.current = false;
    setBusy(false);
    if (open) {
      setName("");
      setError("");
    }
    return () => {
      scopeEpochRef.current += 1;
      busyRef.current = false;
    };
  }, [open]);

  const isCurrent = (epoch: number) => mountedRef.current && openRef.current && scopeEpochRef.current === epoch;
  const ok = validName(name);
  const make = async () => {
    if (!ok || busyRef.current || !openRef.current) return;
    const epoch = scopeEpochRef.current;
    busyRef.current = true;
    setBusy(true);
    setError("");
    try {
      const r = await createManager(name.trim());
      if (!isCurrent(epoch)) return;
      onMadeRef.current(r.manager, r);
    } catch (e) {
      if (isCurrent(epoch)) setError(managerError(e));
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
      width={400}
      title={t("settings-managers.new")}
      footer={
        <>
          <Button tone="quiet" disabled={busy} onClick={onClose}>{t("common.cancel")}</Button>
          <Button tone="primary" busy={busy} disabled={!ok || busy} onClick={() => void make()}>{t("settings-managers.create")}</Button>
        </>
      }
    >
      <form
        onSubmit={(e) => {
          e.preventDefault();
          void make();
        }}
      >
        <input
          autoFocus
          value={name}
          disabled={busy}
          maxLength={NAME_MAX * 2}
          onChange={(e) => setName(e.target.value)}
          placeholder={t("settings-managers.name_placeholder")}
          aria-label={t("settings-managers.name")}
          className={inputClass}
        />
      </form>
      <p className="mt-2 text-[11.5px] leading-relaxed text-ink-3">{t("settings-managers.new_hint")}</p>
      {error && <p role="alert" className="mt-2 text-[12.5px] text-red">{error}</p>}
    </Dialog>
  );
}

/** The install code (and commands), its countdown, and once it ran out New installation code. */
export function CodeDialog({ shown, onClose, onCode }: { shown: ShownCode | null; onClose: () => void; onCode: (c: InstallCode, id: string) => void }) {
  const now = useNow(1000);
  const [busy, setBusy] = useState(false);
  const [last, setLast] = useState<ShownCode | null>(null);
  const mountedRef = useRef(true);
  const shownRef = useRef(shown);
  const scopeEpochRef = useRef(0);
  const busyRef = useRef(false);
  const onCodeRef = useRef(onCode);

  useLayoutEffect(() => {
    shownRef.current = shown;
    onCodeRef.current = onCode;
  });

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      busyRef.current = false;
    };
  }, []);

  const scopeKey = shown ? JSON.stringify([shown.id, shown.name, shown.code.code, shown.code.expires_at, Boolean(shown.fresh)]) : "";
  useLayoutEffect(() => {
    scopeEpochRef.current += 1;
    busyRef.current = false;
    setBusy(false);
    return () => {
      scopeEpochRef.current += 1;
      busyRef.current = false;
    };
  }, [scopeKey]);

  useEffect(() => void (shown && setLast(shown)), [shown]);
  const s = shown ?? last;
  if (!s) return null;
  const left = secondsLeft(s.code.expires_at, now);
  const isCurrent = (epoch: number) => mountedRef.current && shownRef.current !== null && scopeEpochRef.current === epoch;
  const again = async () => {
    const active = shownRef.current;
    if (!active || busyRef.current) return;
    const epoch = scopeEpochRef.current;
    busyRef.current = true;
    setBusy(true);
    try {
      const r = await renewCode(active.id, active.name, !!active.fresh);
      if (!isCurrent(epoch)) return;
      onCodeRef.current(r.code, r.id);
    } catch (e) {
      if (isCurrent(epoch)) toast(managerError(e), "error");
    } finally {
      if (scopeEpochRef.current === epoch) {
        busyRef.current = false;
        if (mountedRef.current) setBusy(false);
      }
    }
  };
  const commands = [
    { label: t("settings-managers.install_service"), text: s.code.commands?.service },
    { label: t("settings-managers.install_docker"), text: s.code.commands?.docker },
  ].filter((c): c is { label: string; text: string } => !!c.text);
  return (
    <Dialog open={!!shown} onClose={onClose} width={480} title={t("settings-managers.code_for", { name: s.name })} footer={<Button tone="primary" onClick={onClose}>{t("settings-managers.done")}</Button>}>
      {left === 0 ? (
        <div className="flex flex-col items-center gap-3 py-6 text-center">
          <p className="text-[13px] text-ink-2">{t("settings-managers.expired")}</p>
          <Button tone="primary" busy={busy} disabled={busy} onClick={() => void again()}>{t("settings-managers.new_code")}</Button>
        </div>
      ) : (
        <div className="flex flex-col gap-3">
          <div>
            <div className="mb-1 flex items-center gap-2 text-[12px] text-ink-3">
              <span className="flex-1">{t("settings-managers.code_title")}</span>
              <span className="tabular-nums">{t("settings-managers.expires_in", { time: clock(left) })}</span>
            </div>
            <CopyLine text={s.code.code} big />
          </div>
          {commands.map((c) => (
            <div key={c.label}>
              <div className="mb-1 text-[12px] text-ink-3">{c.label}</div>
              <CopyLine text={c.text} />
            </div>
          ))}
          <p className="text-[12px] leading-relaxed text-ink-3">{t(commands.length ? "settings-managers.commands_note" : "settings-managers.code_note")}</p>
        </div>
      )}
    </Dialog>
  );
}

function CopyLine({ text, big }: { text: string; big?: boolean }) {
  return (
    <div className="flex items-center gap-2 rounded-control bg-inset px-2.5 py-1.5 shadow-hairline">
      {/* a command wraps so all of it can be read before it is pasted; the code is one short line */}
      <code className={cx("min-w-0 flex-1 font-mono text-ink select-all", big ? "truncate text-[14px]" : "break-all text-[12px] leading-relaxed")} title={text}>{text}</code>
      <IconButton
        icon="copy"
        label={t("settings-managers.copy")}
        size={24}
        iconSize={12}
        onClick={() => void copyText(text)}
      />
    </div>
  );
}
