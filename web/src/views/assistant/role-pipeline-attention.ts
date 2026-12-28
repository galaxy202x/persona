// Compatibility re-export: the pure pipeline attention rules live in lib/role-pipeline-attention.ts so the headless
// needs-you projections can share them with the dock and the tray.
export {
  rolePipelineAttention,
  rolePipelineAutoProcessing,
  rolePipelineDockOwnsCount,
  rolePipelineHasLiveDirectAsk,
  rolePipelineHasScopeHome,
  rolePipelineNeedsOwner,
  rolePipelineParked,
} from "../../lib/role-pipeline-attention";
