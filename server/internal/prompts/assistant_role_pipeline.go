package prompts

// RoleStagePrompt is what a multi-role pipeline's stage sends to the agent already working the task: the stage, its
// role and the contract its receipt must satisfy (assistantwire.RolePipelineStageContract).
type RoleStagePrompt struct {
	Language                                string
	Index, Total                            int
	Role, Kind                              string
	Turn, Title, Notes, Previous, Reference string
	ReadOnly                                bool
	Prompt                                  string
	Rework                                  bool
	Round                                   int
	Findings, Head                          string
	Commit, Artifact                        bool
	Verdict                                 bool
}

func RenderRoleStage(p RoleStagePrompt) string { return render("assistant/role_stage", p) }

// RoleHotSwapPrompt is the in-task handoff message when a stage's role changes without a new session: the compact
// handoff of what the previous role concluded, with the workspace and permission ceiling kept.
type RoleHotSwapPrompt struct {
	Language         string
	Index, Total     int
	FromRole, ToRole string
	Summary          string
	Findings         string
	Reason           string
	Prompt           string
}

func RenderRoleHotSwap(p RoleHotSwapPrompt) string { return render("assistant/role_hot_swap", p) }

// RoleVerifySeatPrompt is one seat's prompt in a parallel verification stage: its @role and the exact locked commit.
type RoleVerifySeatPrompt struct {
	Language     string
	Index, Total int
	Role, Kind   string
	Head, Prompt string
}

func RenderRoleVerifySeat(p RoleVerifySeatPrompt) string {
	return render("assistant/role_verify_seat", p)
}

// RoleReceiptNudgePrompt is the bounded reminder sent to a stage agent that stopped without reporting its receipt.
type RoleReceiptNudgePrompt struct {
	Language         string
	Index, Total     int
	Role, Kind       string
	Attempt, Max     int
	Commit, Artifact bool
	Verdict, Summary bool
}

func RenderRoleReceiptNudge(p RoleReceiptNudgePrompt) string {
	return render("assistant/role_receipt_nudge", p)
}

// RoleSupervisorHandoffPrompt identifies the task and current stage independently of the owner's optional note.
type RoleSupervisorHandoffPrompt struct {
	Language, TaskID, Title string
	Index, Number, Total    int
	StageID, Role, Note     string
	// Round and what the stage's contract asks for, with the commit a review has to name (task_review's stage).
	Round                     int
	Verdict, Commit, Artifact bool
	Head                      string
	// NotStarted: no Agent could be started on the stage, and the manager hands it over by itself. Why: what was refused.
	NotStarted bool
	Why        string
}

func RenderRoleSupervisorHandoff(p RoleSupervisorHandoffPrompt) string {
	return render("assistant/role_supervisor_handoff", p)
}
