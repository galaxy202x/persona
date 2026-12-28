package assistantwire

// Wave 0 PR S2 (#34278) adds the /api/v1/tasks twins of the execution, supervision, workspace and artifact routes
// that previously existed only under /api/v1/todos. A legacy path that is still served shares its twin's handler.
//
// The patterns are listed here once and appended to the relayed Routes table from this file's init (the frozen
// bus.go Routes literal is not edited).

const (
	// backend-workspace (6): the activity-isolated workspace lifecycle stays Core even when the task-workspace
	// module is switched off.
	RouteTaskBackendWorkspace          = "GET /api/v1/tasks/{id}/backend-workspace"
	RouteTaskBackendWorkspaceOperation = "GET /api/v1/tasks/{id}/backend-workspace/operations/{operation_id}"
	RouteTaskBackendWorkspacePrepare   = "POST /api/v1/tasks/{id}/backend-workspace/prepare"
	RouteTaskBackendWorkspaceStart     = "POST /api/v1/tasks/{id}/backend-workspace/start"
	RouteTaskBackendWorkspaceCancel    = "POST /api/v1/tasks/{id}/backend-workspace/cancel"
	RouteTaskBackendWorkspaceCleanup   = "POST /api/v1/tasks/{id}/backend-workspace/cleanup"

	// condition (3): the stored prerequisite condition and its evaluation.
	RouteTaskConditionRead     = "GET /api/v1/tasks/{id}/condition"
	RouteTaskConditionWrite    = "PUT /api/v1/tasks/{id}/condition"
	RouteTaskConditionEvaluate = "POST /api/v1/tasks/{id}/condition/evaluate"

	// role pipeline (6): the multi-role stage pipeline and its actions.
	RouteTaskRolePipeline         = "GET /api/v1/tasks/{id}/pipeline"
	RouteTaskRolePipelineStart    = "POST /api/v1/tasks/{id}/pipeline"
	RouteTaskRolePipelineCancel   = "POST /api/v1/tasks/{id}/pipeline/cancel"
	RouteTaskRolePipelineDispatch = "POST /api/v1/tasks/{id}/pipeline/dispatch"
	RouteTaskRolePipelineResume   = "POST /api/v1/tasks/{id}/pipeline/resume"
	RouteTaskRolePipelineHotSwap  = "POST /api/v1/tasks/{id}/pipeline/hot-swap"
	RouteTaskRolePipelineReceipt  = "POST /api/v1/tasks/{id}/pipeline/receipt"
	RouteTaskRolePipelineRecover  = "POST /api/v1/tasks/{id}/pipeline/recover"

	// task plans (2): extension-proposable plans; mirrored under the tasks.plan extension scope.
	RouteTaskPlans = "POST /api/v1/tasks/{id}/plans"
	RouteTaskPlan  = "GET /api/v1/tasks/{id}/plans/{plan_id}"

	// reports (1): the card report artifact.
	RouteTaskReport = "GET /api/v1/tasks/{id}/reports/{report}"
)

// Wave0S2TaskRoutes are the eighteen twin patterns this batch registers and relays.
var Wave0S2TaskRoutes = []string{
	RouteTaskBackendWorkspace,
	RouteTaskBackendWorkspaceOperation,
	RouteTaskBackendWorkspacePrepare,
	RouteTaskBackendWorkspaceStart,
	RouteTaskBackendWorkspaceCancel,
	RouteTaskBackendWorkspaceCleanup,
	RouteTaskConditionRead,
	RouteTaskConditionWrite,
	RouteTaskConditionEvaluate,
	RouteTaskRolePipeline,
	RouteTaskRolePipelineStart,
	RouteTaskRolePipelineCancel,
	RouteTaskRolePipelineDispatch,
	RouteTaskRolePipelineResume,
	RouteTaskRolePipelineHotSwap,
	RouteTaskRolePipelineReceipt,
	RouteTaskRolePipelineRecover,
	RouteTaskPlans,
	RouteTaskPlan,
	RouteTaskReport,
}

// Wave0S2TaskWriteRoutes are the commands and their companion record reads of the batch, coordinated by one
// Manager, so the hub relays them through taskWriteRelay and applies the tasks_write_routes_v1 capability gate, as
// it does for the rest of the Task item family.
var Wave0S2TaskWriteRoutes = []string{
	RouteTaskBackendWorkspace,
	RouteTaskBackendWorkspaceOperation,
	RouteTaskBackendWorkspacePrepare,
	RouteTaskBackendWorkspaceStart,
	RouteTaskBackendWorkspaceCancel,
	RouteTaskBackendWorkspaceCleanup,
	RouteTaskConditionRead,
	RouteTaskConditionWrite,
	RouteTaskConditionEvaluate,
	RouteTaskRolePipeline,
	RouteTaskRolePipelineStart,
	RouteTaskRolePipelineCancel,
	RouteTaskRolePipelineDispatch,
	RouteTaskRolePipelineResume,
	RouteTaskRolePipelineHotSwap,
	RouteTaskRolePipelineReceipt,
	RouteTaskRolePipelineRecover,
	RouteTaskPlans,
	RouteTaskPlan,
	// RouteTaskReport stays a plain relayed artifact read, like the Task image/timeline reads.
}

func init() {
	// The roster init in task_writes.go also appends TaskWriteRoutes to Routes; the deduping append keeps every
	// pattern registered exactly once regardless of init order.
	Routes = appendRoutesUnique(Routes, Wave0S2TaskRoutes...)
	TaskWriteRoutes = appendRoutesUnique(TaskWriteRoutes, Wave0S2TaskWriteRoutes...)
}
