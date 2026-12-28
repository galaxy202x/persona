package prompts

// RenderTaskSavedState keeps the quoted cursor separate from instructions and the run key.
func RenderTaskSavedState(encoded string, canStage bool) string {
	return render("assistant/task_saved_state", struct {
		Encoded  string
		CanStage bool
	}{encoded, canStage})
}
