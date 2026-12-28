import { useCallback, useState, useSyncExternalStore, type ReactNode } from "react";
import { t } from "../../i18n";
import { credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { Button, Dialog, Loading, toast } from "../../ui/atoms";
import { Group, Row, RowFailed } from "../../views/settings/SettingsParts";
import { deleteExternalBinding, isExternalSourcesUnsupported, listExternalBindings, type ExternalBinding, type TargetKind } from "./api";
import { BindingDialog } from "./BindingDialog";
import { externalRefLabel } from "./ReferenceFields";
import { useExternalRead } from "./useExternalRead";
import { useExternalWrite } from "./useExternalWrite";

export interface ExternalSourceConnectionsProps {
  manager: string;
  kind: TargetKind;
  id: string;
  title: string;
  /** Under todos_v2 work goals, collapse empty external bindings into a single lightweight link trigger. */
  compactEmpty?: boolean;
  /** Under todos_v2 personal todos, hide completely while empty and render on demand only when historical bindings exist. */
  hideWhenEmpty?: boolean;
  /** While empty, no section: what to draw instead, given its Add action (the classic to-do page's "+" chip); nothing
   *  until the list has answered. */
  emptyAs?: (add: () => void) => ReactNode;
}

export function ExternalSourceConnections({ manager, kind, id, title, compactEmpty = false, hideWhenEmpty = false, emptyAs }: ExternalSourceConnectionsProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const targetScope = `${owner}\0${manager}\0${kind}\0${id}`;
  const [editState, setEditState] = useState<{ scope: string; value: ExternalBinding | "new" }>();
  const [disconnectState, setDisconnectState] = useState<{ scope: string; value: ExternalBinding }>();
  const edit = editState?.scope === targetScope ? editState.value : undefined;
  const disconnect = disconnectState?.scope === targetScope ? disconnectState.value : undefined;
  const setEdit = (value: ExternalBinding | "new" | undefined) =>
    setEditState(value === undefined ? undefined : { scope: targetScope, value });
  const { busy, error, write, clearError } = useExternalWrite(`${targetScope}\0${disconnect?.id ?? ""}`);
  const setDisconnect = (value: ExternalBinding | undefined) => {
    clearError();
    setDisconnectState(value === undefined ? undefined : { scope: targetScope, value });
  };
  const list = useExternalRead(useCallback((signal: AbortSignal) =>
    listExternalBindings(manager, { target_kind: kind, target_id: id }, signal), [manager, kind, id]));
  if (isExternalSourcesUnsupported(list.error)) return null;
  const rows = list.data?.bindings ?? [];
  if (hideWhenEmpty && rows.length === 0 && !edit && !disconnect) return null;
  const compactEmptyView = compactEmpty && !list.error && (!list.data || rows.length === 0);
  const emptyView = emptyAs && !list.error && rows.length === 0;

  return (
    <>
      {emptyView ? (
        list.data && emptyAs(() => setEdit("new"))
      ) : compactEmptyView ? (
        list.data ? (
          <div className="mt-2 flex flex-wrap items-center gap-2" data-testid="external-sources-compact-entry">
            <Button
              tone="quiet"
              size="sm"
              icon="plus"
              onClick={() => setEdit("new")}
              className="h-7 px-2 text-label whitespace-nowrap text-ink-3 hover:text-ink"
            >
              {t("external-sources.add_binding")}
            </Button>
          </div>
        ) : null
      ) : (
        <Group title={t("external-sources.section")} right={list.data && (
          <Button tone="quiet" className="min-h-11" icon="plus" onClick={() => setEdit("new")}>{t("external-sources.add_binding")}</Button>
        )}>
          {list.loading && <div className="px-4 py-3"><Loading /></div>}
          {list.error !== undefined && <RowFailed text={errorText(list.error)} retry={t("todos.retry")} onRetry={list.retry} />}
          {list.data && !rows.length && <Row label={t("external-sources.no_bindings")} />}
          {rows.map((binding) => {
            const label = externalRefLabel(binding.external_ref);
            return (
              <div key={binding.id} className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 px-4 py-2">
                <span className="min-w-0 flex-1 text-meta text-ink [overflow-wrap:anywhere]">{label}</span>
                <div className="ml-auto flex flex-wrap justify-end gap-1">
                  <Button tone="quiet" className="min-h-11" onClick={() => setEdit(binding)}>{t("external-sources.edit")}</Button>
                  <Button tone="quiet" className="min-h-11" onClick={() => setDisconnect(binding)}>{t("external-sources.disconnect")}</Button>
                </div>
              </div>
            );
          })}
        </Group>
      )}
      {edit && (
        <BindingDialog manager={manager} binding={edit === "new" ? undefined : edit}
          target={{ target_kind: kind, target_id: id, title }} onClose={() => setEdit(undefined)} onSaved={list.retry} />
      )}
      {disconnect && (
        <Dialog open title={t("external-sources.disconnect_title")}
          onClose={() => { if (!busy) setDisconnect(undefined); }}
          footer={<>
            <Button tone="quiet" className="min-h-11" disabled={busy} onClick={() => setDisconnect(undefined)}>{t("common.cancel")}</Button>
            <Button tone="danger" className="min-h-11" busy={busy} onClick={() => {
              const targetManager = manager;
              const bindingId = disconnect.id;
              void write(
                () => deleteExternalBinding(targetManager, bindingId),
                () => { setDisconnect(undefined); list.retry(); toast(t("external-sources.disconnected"), "ok"); },
              );
            }}>{t("external-sources.disconnect")}</Button>
          </>}>
          <p className="mb-2 font-medium text-ink [overflow-wrap:anywhere]">{externalRefLabel(disconnect.external_ref)}</p>
          <p className="text-meta text-ink-2">{t("external-sources.disconnect_body")}</p>
          {error && <p className="mt-2 text-meta text-red" role="alert">{error}</p>}
        </Dialog>
      )}
    </>
  );
}
