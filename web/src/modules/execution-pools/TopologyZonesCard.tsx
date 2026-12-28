// Settings › Models › Computer groups: names computers by location without mixing in project routing rules.
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { ApiError, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { isRevisionConflict } from "../../lib/execution";
import {
  executionTopology,
  saveExecutionTopology,
  type ExecutionTopologyView,
  type TopologyZone,
} from "./api";
import { useStore } from "../../lib/store";
import { Button, Loading, toast } from "../../ui/atoms";
import { unusedId } from "./ids";
import { Group, SettingsHint } from "../../views/settings/SettingsParts";

const inputCls =
  "h-9 w-full rounded-control bg-field px-3 text-meta text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

interface TopologyState {
  owner: string;
  topo: ExecutionTopologyView | null;
  error: string;
  missing: boolean;
}

export function TopologyZonesCard() {
  const machines = useStore((s) => s.machines);
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [topoState, setTopoState] = useState<TopologyState>({
    owner,
    topo: null,
    error: "",
    missing: false,
  });
  const [draftState, setDraftState] = useState<{ owner: string; draft: { name: string; machines: string[] } | null }>({
    owner,
    draft: null,
  });
  const [busyState, setBusyState] = useState<{ owner: string; busy: boolean }>({
    owner,
    busy: false,
  });
  const [round, setRound] = useState(0);
  const mountedRef = useRef(true);
  const epochRef = useRef(0);
  const loadSeqRef = useRef(0);
  const busyEpochRef = useRef<number | null>(null);

  const topo = topoState.owner === owner ? topoState.topo : null;
  const error = topoState.owner === owner ? topoState.error : "";
  const missing = topoState.owner === owner ? topoState.missing : false;
  const zoneDraft = draftState.owner === owner ? draftState.draft : null;
  const setZoneDraft = (draft: { name: string; machines: string[] } | null) =>
    setDraftState({ owner, draft });
  const busy = busyState.owner === owner ? busyState.busy : false;

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      epochRef.current += 1;
      loadSeqRef.current += 1;
      busyEpochRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    epochRef.current += 1;
    loadSeqRef.current += 1;
    busyEpochRef.current = null;
    setTopoState({ owner, topo: null, error: "", missing: false });
    setDraftState({ owner, draft: null });
    setBusyState({ owner, busy: false });
  }, [owner]);

  const reload = (targetOwner: string) => {
    setTopoState({ owner: targetOwner, topo: null, error: "", missing: false });
    setRound((n) => n + 1);
  };

  useEffect(() => {
    const requestOwner = owner;
    const epoch = epochRef.current;
    const seq = ++loadSeqRef.current;
    const isCurrent = () =>
      mountedRef.current &&
      epochRef.current === epoch &&
      loadSeqRef.current === seq &&
      credentialOwner() === requestOwner;
    executionTopology()
      .then((tp) => {
        if (!isCurrent()) return;
        setTopoState({
          owner: requestOwner,
          topo: { revision: tp.revision ?? 0, zones: tp.zones ?? [], project_routes: tp.project_routes ?? [] },
          error: "",
          missing: false,
        });
      })
      .catch((e) => {
        if (!isCurrent()) return;
        if (e instanceof ApiError && e.status === 404) {
          setTopoState({ owner: requestOwner, topo: null, error: "", missing: true });
        } else {
          setTopoState({ owner: requestOwner, topo: null, error: errorText(e), missing: false });
        }
      });
    return () => {
      if (loadSeqRef.current === seq) loadSeqRef.current += 1;
    };
  }, [owner, round]);

  const handleSaveError = (e: unknown, requestOwner: string) => {
    if (isRevisionConflict(e)) {
      toast(t("execution-pools.pool_conflict"));
      reload(requestOwner);
    } else {
      toast(errorText(e));
    }
  };

  const handleAddZone = async () => {
    const requestOwner = owner;
    const epoch = epochRef.current;
    if (busyEpochRef.current === epoch || !zoneDraft || !zoneDraft.name.trim() || !topo) return;
    if (credentialOwner() !== requestOwner) return;
    const id = unusedId(zoneDraft.name, "zone", new Set(topo.zones.map((z) => z.id)));
    const nextZones: TopologyZone[] = [
      ...topo.zones,
      { id, name: zoneDraft.name.trim(), machines: zoneDraft.machines },
    ];
    const isCurrent = () =>
      mountedRef.current && epochRef.current === epoch && credentialOwner() === requestOwner;
    busyEpochRef.current = epoch;
    setBusyState({ owner: requestOwner, busy: true });
    try {
      const saved = await saveExecutionTopology(
        { zones: nextZones, project_routes: topo.project_routes },
        topo.revision,
      );
      if (!isCurrent()) return;
      loadSeqRef.current += 1;
      setTopoState({
        owner: requestOwner,
        topo: { revision: saved.revision, zones: saved.zones ?? [], project_routes: saved.project_routes ?? [] },
        error: "",
        missing: false,
      });
      setDraftState({ owner: requestOwner, draft: null });
      toast(t("execution-pools.pool_topology_saved"));
    } catch (e) {
      if (isCurrent()) handleSaveError(e, requestOwner);
    } finally {
      if (busyEpochRef.current === epoch) {
        busyEpochRef.current = null;
        if (isCurrent()) setBusyState({ owner: requestOwner, busy: false });
      }
    }
  };

  const handleDeleteZone = async (id: string) => {
    const requestOwner = owner;
    const epoch = epochRef.current;
    if (busyEpochRef.current === epoch || !topo) return;
    if (credentialOwner() !== requestOwner) return;
    const isCurrent = () =>
      mountedRef.current && epochRef.current === epoch && credentialOwner() === requestOwner;
    busyEpochRef.current = epoch;
    setBusyState({ owner: requestOwner, busy: true });
    try {
      const saved = await saveExecutionTopology(
        { zones: topo.zones.filter((z) => z.id !== id), project_routes: topo.project_routes },
        topo.revision,
      );
      if (!isCurrent()) return;
      loadSeqRef.current += 1;
      setTopoState({
        owner: requestOwner,
        topo: { revision: saved.revision, zones: saved.zones ?? [], project_routes: saved.project_routes ?? [] },
        error: "",
        missing: false,
      });
      toast(t("execution-pools.pool_topology_saved"));
    } catch (e) {
      if (isCurrent()) handleSaveError(e, requestOwner);
    } finally {
      if (busyEpochRef.current === epoch) {
        busyEpochRef.current = null;
        if (isCurrent()) setBusyState({ owner: requestOwner, busy: false });
      }
    }
  };

  if (missing) return null;
  if (error) {
    return (
      <Group title={t("execution-pools.zones_title")} footer={t("execution-pools.zones_footer")} anchor="execution-zones">
        <SettingsHint>{error}</SettingsHint>
      </Group>
    );
  }
  if (!topo) {
    return (
      <Group title={t("execution-pools.zones_title")} footer={t("execution-pools.zones_footer")} anchor="execution-zones">
        <div className="px-4 py-4">
          <Loading />
        </div>
      </Group>
    );
  }

  const machineName = (id: string) => machines.find((m) => m.id === id)?.name || id;

  return (
    <Group
      title={t("execution-pools.zones_title")}
      footer={t("execution-pools.zones_footer")}
      anchor="execution-zones"
      right={(
        <Button size="sm" tone="quiet" disabled={busy} onClick={() => setZoneDraft({ name: "", machines: [] })}>
          + {t("execution-pools.zones_add")}
        </Button>
      )}
    >
      <div className="flex flex-col gap-2 px-4 py-3">
        {topo.zones.map((z) => (
          <div key={z.id} className="flex items-center justify-between gap-2 rounded-control bg-inset px-3 py-2 text-submeta">
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-medium text-ink">{z.name || z.id}</span>
              <span className="text-submeta text-ink-3">
                {(z.machines ?? []).map(machineName).join(", ") || "-"}
              </span>
            </div>
            <Button size="sm" tone="quiet" disabled={busy} onClick={() => void handleDeleteZone(z.id)}>
              {t("execution-pools.pool_delete")}
            </Button>
          </div>
        ))}
        {topo.zones.length === 0 && !zoneDraft && (
          <div className="text-submeta text-ink-3">{t("execution-pools.zones_empty")}</div>
        )}
        {zoneDraft && (
          <div className="flex flex-col gap-2 rounded-control bg-inset p-2.5">
            <input
              className={inputCls}
              disabled={busy}
              value={zoneDraft.name}
              onChange={(e) => setZoneDraft({ ...zoneDraft, name: e.target.value })}
              placeholder={t("execution-pools.zones_name_placeholder")}
            />
            {machines.length > 0 && (
              <div className="flex flex-wrap gap-2">
                {machines.map((m) => (
                  <label key={m.id} className="inline-flex cursor-pointer items-center gap-1.5 text-submeta">
                    <input
                      type="checkbox"
                      disabled={busy}
                      checked={zoneDraft.machines.includes(m.id)}
                      onChange={(e) => {
                        const next = e.target.checked
                          ? [...zoneDraft.machines, m.id]
                          : zoneDraft.machines.filter((x) => x !== m.id);
                        setZoneDraft({ ...zoneDraft, machines: next });
                      }}
                    />
                    <span>{m.name || m.id}</span>
                  </label>
                ))}
              </div>
            )}
            <div className="flex gap-2">
              <Button size="sm" tone="primary" disabled={busy || !zoneDraft.name.trim()} onClick={() => void handleAddZone()}>
                {t("execution.channel_save")}
              </Button>
              <Button size="sm" tone="quiet" disabled={busy} onClick={() => setZoneDraft(null)}>
                {t("common.cancel")}
              </Button>
            </div>
          </div>
        )}
      </div>
    </Group>
  );
}
