// New Agent's execution pool choice (docs/assistant/execution-pools.md, #19426):
// rendered inside New Agent's Advanced options slot when the execution-pools module is enabled and the hub has
// at least one node pool; Manual computer & model remains the default.
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import type { NewAgentSlotProps } from "../../core/module-host";
import { t } from "../../i18n";
import { credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { executionPools, type ExecutionPoolView } from "./api";

export function NewAgentPoolChoice({ open, machineId, offer }: NewAgentSlotProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [poolState, setPoolState] = useState<{ owner: string; pools: ExecutionPoolView[] }>({
    owner,
    pools: [],
  });
  const [selectionState, setSelectionState] = useState<{ owner: string; pool: string }>({
    owner,
    pool: "",
  });
  const loadSeqRef = useRef(0);
  const offerRef = useRef(offer);
  offerRef.current = offer;

  const nodePools = open && poolState.owner === owner ? poolState.pools : [];
  const rawSelected = open && selectionState.owner === owner ? selectionState.pool : "";
  const selectedPool = rawSelected && nodePools.some((p) => p.id === rawSelected) ? rawSelected : "";

  useEffect(() => {
    const seq = ++loadSeqRef.current;
    if (!open) {
      setPoolState({ owner, pools: [] });
      setSelectionState({ owner, pool: "" });
      return;
    }
    const requestOwner = owner;
    setPoolState((prev) => (prev.owner === requestOwner ? prev : { owner: requestOwner, pools: [] }));
    setSelectionState((prev) => (prev.owner === requestOwner ? prev : { owner: requestOwner, pool: "" }));
    executionPools()
      .then((v) => {
        if (loadSeqRef.current !== seq || credentialOwner() !== requestOwner) return;
        const nextPools = (v?.pools ?? []).filter((p) => (p.kind || "node") === "node");
        setPoolState({ owner: requestOwner, pools: nextPools });
        setSelectionState((prev) =>
          prev.owner === requestOwner && prev.pool && nextPools.some((p) => p.id === prev.pool)
            ? prev
            : { owner: requestOwner, pool: "" },
        );
      })
      .catch(() => {
        if (loadSeqRef.current !== seq || credentialOwner() !== requestOwner) return;
        setPoolState({ owner: requestOwner, pools: [] });
        setSelectionState({ owner: requestOwner, pool: "" });
      });
    return () => {
      if (loadSeqRef.current === seq) loadSeqRef.current += 1;
    };
  }, [open, owner]);

  useEffect(() => {
    if (!open || !selectedPool) {
      offer(undefined);
      return;
    }
    offer({ pool: selectedPool, stickyMachine: machineId || undefined, launcher: "" });
  }, [open, selectedPool, machineId, offer]);

  useEffect(() => () => offerRef.current(undefined), []);

  if (nodePools.length === 0) return null;

  return (
    <div>
      <div className="mb-1.5 text-xs font-medium text-ink-2">{t("execution-pools.pool_new_agent_label")}</div>
      <select
        aria-label={t("execution-pools.pool_new_agent_label")}
        data-testid="new-agent-execution-pool"
        value={selectedPool}
        onChange={(e) => setSelectionState({ owner, pool: e.target.value })}
        className="h-9 w-full rounded-control bg-field px-3 text-meta text-ink shadow-inset-field outline-none focus:shadow-[inset_0_0_0_1px_var(--accent)]"
      >
        <option value="">{t("execution-pools.pool_new_agent_manual")}</option>
        {nodePools.map((p) => (
          <option key={p.id} value={p.id}>
            {p.name || p.id} ({p.ready_machines.length > 0 ? t("execution-pools.pool_short_ready", { count: p.ready_machines.length }) : t("execution-pools.pool_short_auto")})
          </option>
        ))}
      </select>
    </div>
  );
}
