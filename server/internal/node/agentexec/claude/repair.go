package claude

// UpdateCommand is the fixed CLI command the node runs to repair a Claude
// Code launcher. The node owns the shell, stdin handling, timeout and output
// filtering; the command word itself belongs to the Claude driver.
const UpdateCommand = "claude update"
