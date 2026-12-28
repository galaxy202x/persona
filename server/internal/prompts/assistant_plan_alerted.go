package prompts

// RenderPlanAlerted follows a plan that the user is pushed although its task is quiet (assistant/plan_alerted).
func RenderPlanAlerted() string { return render("assistant/plan_alerted", nil) }
