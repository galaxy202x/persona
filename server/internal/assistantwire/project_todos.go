package assistantwire

import (
	"strconv"

	"github.com/nwverse/persona/server/internal/buswire"
)

// Project-scoped integration to-do routes. The manager answers them; the hub only relays them, for a ptc_ credential
// the owning manager vouched for, with the relay headers below rebuilt by the hub.

// ProjectTodoRole is the RoleHeader value of a request the hub authenticated with a ptc_ credential.
const ProjectTodoRole = "project_todo"

// The relay headers a ptc_ request carries, set only by the hub (clients' copies are dropped).
const (
	ProjectTodoCredentialHeader = "X-Persona-Ptc-Credential"
	ProjectTodoGenerationHeader = "X-Persona-Ptc-Generation"
	ProjectTodoRoleHeader       = "X-Persona-Ptc-Role"
	ProjectTodoBindingHeader    = "X-Persona-Ptc-Binding"
	ProjectTodoManagerHeader    = "X-Persona-Ptc-Manager"
)

// ProjectTodoHeaders are every relay header of a ptc_ request.
var ProjectTodoHeaders = []string{ProjectTodoCredentialHeader, ProjectTodoGenerationHeader, ProjectTodoRoleHeader,
	ProjectTodoBindingHeader, ProjectTodoManagerHeader}

// The integration routes: scope, create, update, get, operation query, list and preview.
const (
	RouteProjectTodoScope   = "GET /api/v1/project-todos/{binding}/scope"
	RouteProjectTodoCreate  = "POST /api/v1/project-todos/{binding}/todos"
	RouteProjectTodoUpdate  = "PATCH /api/v1/project-todos/{binding}/todos/{todo_id}"
	RouteProjectTodoGet     = "GET /api/v1/project-todos/{binding}/todos/{todo_id}"
	RouteProjectTodoOp      = "GET /api/v1/project-todos/{binding}/ops/{op_id}"
	RouteProjectTodoList    = "GET /api/v1/project-todos/{binding}/todos"
	RouteProjectTodoPreview = "GET /api/v1/project-todos/{binding}/preview"
)

// ProjectTodoRoutes are the integration routes: the only routes a ptc_ credential may reach.
var ProjectTodoRoutes = []string{RouteProjectTodoScope, RouteProjectTodoCreate, RouteProjectTodoUpdate, RouteProjectTodoGet,
	RouteProjectTodoOp, RouteProjectTodoList, RouteProjectTodoPreview}

// MethodProjectTodoAuthorize is the bus method the hub asks a manager whose ptc_ credential a token hash is.
const MethodProjectTodoAuthorize = "assistant.project_todo_authorize"

// ProjectTodoAuthorizeMethod is MethodProjectTodoAuthorize typed: ProjectTodoAuthorize → ProjectTodoAuthorized.
var ProjectTodoAuthorizeMethod = buswire.Method[ProjectTodoAuthorize, ProjectTodoAuthorized]{Name: MethodProjectTodoAuthorize}

// ProjectTodoAuthorize is the hub's question: the sha256 hex of the presented token.
type ProjectTodoAuthorize struct {
	Hash string `json:"hash"`
}

// ProjectTodoCredentialID is a ptc_ credential's id (ptk_…), never the token.
type ProjectTodoCredentialID string

// ProjectTodoBindingID is a scope binding's id (ptb_…).
type ProjectTodoBindingID string

// ProjectTodoCredentialRole is what a ptc_ credential may do: the closed set below.
type ProjectTodoCredentialRole string

const (
	ProjectTodoCredentialWriter ProjectTodoCredentialRole = "writer"
	ProjectTodoCredentialReader ProjectTodoCredentialRole = "reader"
)

// ProjectTodoAuthorized is the manager's verdict: OK false when the hash is not one of its live credentials.
type ProjectTodoAuthorized struct {
	OK           bool                      `json:"ok"`
	CredentialID ProjectTodoCredentialID   `json:"credential_id,omitempty"`
	Generation   int64                     `json:"generation,omitempty"`
	Role         ProjectTodoCredentialRole `json:"role,omitempty"`
	BindingID    ProjectTodoBindingID      `json:"binding_id,omitempty"`
}

// ProjectTodoAdminRoutes are the owner's admin commands (a full device only; never a ptc_ credential).
var ProjectTodoAdminRoutes = []string{
	"POST /api/v1/project-todos-admin/scopes",
	"GET /api/v1/project-todos-admin/scopes/{scope}",
	"POST /api/v1/project-todos-admin/scopes/{scope}/credentials",
	"POST /api/v1/project-todos-admin/scopes/{scope}/credentials/{credential}/revoke",
	"POST /api/v1/project-todos-admin/scopes/{scope}/freeze",
	"POST /api/v1/project-todos-admin/scopes/{scope}/adopt",
	"GET /api/v1/project-todos-admin/scopes/{scope}/adopt-evidence",
	"POST /api/v1/project-todos-admin/scopes/{scope}/verify",
	"POST /api/v1/project-todos-admin/scopes/{scope}/verify/{seq}/approve",
	"POST /api/v1/project-todos-admin/scopes/{scope}/enable",
	"POST /api/v1/project-todos-admin/scopes/{scope}/open-delivery",
	"POST /api/v1/project-todos-admin/scopes/{scope}/stop",
	"POST /api/v1/project-todos-admin/scopes/{scope}/mark-stopped",
	"POST /api/v1/project-todos-admin/scopes/{scope}/finalizations",
	"POST /api/v1/project-todos-admin/scopes/{scope}/finalizations/check",
	"POST /api/v1/project-todos-admin/scopes/{scope}/handover-export",
	"POST /api/v1/project-todos-admin/scopes/{scope}/approvals",
	"GET /api/v1/project-todos-admin/scopes/{scope}/approvals/{digest}",
	"POST /api/v1/project-todos-admin/scopes/{scope}/owner",
	"POST /api/v1/project-todos-admin/scopes/{scope}/release",
	"POST /api/v1/project-todos-admin/scopes/{scope}/release-verify",
	"GET /api/v1/project-todos-admin/scopes/{scope}/integrity",
	"POST /api/v1/project-todos-admin/scopes/{scope}/integrity/decide",
	"GET /api/v1/project-todos-admin/scopes/{scope}/export",
	"POST /api/v1/project-todos-admin/scopes/{scope}/catchup-window/open",
	"POST /api/v1/project-todos-admin/scopes/{scope}/catchup-window/resume",
	"POST /api/v1/project-todos-admin/scopes/{scope}/catchup-window/close",
	"GET /api/v1/project-todos-admin/scopes/{scope}/catchup-window",
	"GET /api/v1/project-todos-admin/scopes/{scope}/catchup-window/{claim}",
}

// RelayHeaders writes the rebuilt relay headers of the verdict v from manager (the hub dropped clients' copies first);
// nothing for a nil or refusing verdict.
func (v *ProjectTodoAuthorized) RelayHeaders(manager string, set func(key, value string)) {
	if v == nil || !v.OK {
		return
	}
	set(ProjectTodoCredentialHeader, string(v.CredentialID))
	set(ProjectTodoGenerationHeader, strconv.FormatInt(v.Generation, 10))
	set(ProjectTodoRoleHeader, string(v.Role))
	set(ProjectTodoBindingHeader, string(v.BindingID))
	set(ProjectTodoManagerHeader, manager)
}

func init() { Routes = append(Routes, append(ProjectTodoRoutes, ProjectTodoAdminRoutes...)...) }
