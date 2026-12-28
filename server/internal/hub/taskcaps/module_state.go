package taskcaps

import "slices"

// ModuleState is the default manager's live hello facts the module gates read: its connection state, capabilities
// and effective module features. Fields stay unexported for the library layer; construct it with NewModuleState.
type ModuleState struct {
	connected      bool
	capabilities   []string
	moduleFeatures []string
}

// NewModuleState captures one hello read for gate evaluation.
func NewModuleState(connected bool, capabilities, moduleFeatures []string) ModuleState {
	return ModuleState{connected: connected, capabilities: capabilities, moduleFeatures: moduleFeatures}
}

// Allowed evaluates a phone-tool policy against the hello. A policy without a module gate is always allowed.
func (s ModuleState) Allowed(policy PhoneToolPolicy) bool {
	if policy.module == "" && policy.switchCapability == "" {
		return true
	}
	return ModuleSwitchAllowed(s.connected, s.capabilities, s.moduleFeatures, policy.module, policy.switchCapability)
}

// ModuleSwitchAllowed reports whether the live default manager announced the module's switch capability or its
// module.<id> flag. A missing hello (not connected) is never allowed: the phone-tool gates stay fail-closed.
func ModuleSwitchAllowed(connected bool, capabilities, moduleFeatures []string, moduleID, switchCapability string) bool {
	if !connected {
		return false
	}
	if switchCapability != "" && slices.Contains(capabilities, switchCapability) {
		return true
	}
	return moduleID != "" && slices.Contains(moduleFeatures, "module."+moduleID)
}
