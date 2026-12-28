package assistantwire

import "slices"

// ManagerFeatureDecl declares one Hub feature the default manager can promise in its hello. The Hub derives the
// advertised feature list from the manager's capabilities once per feature assembly; features an extension report
// carries are never added for a ManagerOnly declaration.
type ManagerFeatureDecl struct {
	// Feature is the feature name the Hub advertises to clients (usually the manager capability of the same name).
	Feature string
	// Capabilities are the hello capabilities that must all be present.
	Capabilities []string
	// RequiresFeatures names other declared features that must be derived first (transitive dependencies).
	RequiresFeatures []string
	// ManagerOnly marks a feature only the default manager's hello may promise; extension reports cannot add it.
	ManagerOnly bool
}

// managerFeatureDecls is the ordered source of the manager-derived feature list. The order is the order the Hub
// appends the features to its own list. A feature's RequiresFeatures must be declared earlier.
var managerFeatureDecls = []ManagerFeatureDecl{
	{
		Feature:      CapabilityHealthIntake,
		Capabilities: []string{CapabilityHealthIntake},
		ManagerOnly:  true,
	},
	{
		Feature:      CapabilityHealthTell,
		Capabilities: []string{CapabilityHealthTell},
		ManagerOnly:  true,
	},
	{
		Feature:      CapabilityHealthStrength,
		Capabilities: []string{CapabilityHealthStrength},
		ManagerOnly:  true,
	},
	{
		Feature:      CapabilityHealthItems,
		Capabilities: []string{CapabilityHealthItems},
		ManagerOnly:  true,
	},
}

// ManagerFeatures derives the declared features available to clients from the default manager's hello. With no
// connected manager (connected false) nothing is derived.
func ManagerFeatures(connected bool, capabilities []string) []string {
	return deriveManagerFeatures(connected, capabilities, managerFeatureDecls)
}

// ManagerOnlyFeature reports whether feature is reserved for the default manager's hello.
func ManagerOnlyFeature(feature string) bool {
	for _, decl := range managerFeatureDecls {
		if decl.ManagerOnly && decl.Feature == feature {
			return true
		}
	}
	return false
}

// deriveManagerFeatures evaluates decls in order: a feature is ready when every required capability is present and
// every required earlier feature was derived. It returns ready features in declaration order.
func deriveManagerFeatures(connected bool, capabilities []string, decls []ManagerFeatureDecl) []string {
	if !connected {
		return nil
	}
	ready := make(map[string]bool, len(decls))
	for _, decl := range decls {
		ok := true
		for _, capability := range decl.Capabilities {
			if !slices.Contains(capabilities, capability) {
				ok = false
				break
			}
		}
		if ok {
			for _, required := range decl.RequiresFeatures {
				if !ready[required] {
					ok = false
					break
				}
			}
		}
		ready[decl.Feature] = ok
	}
	out := make([]string, 0, len(decls))
	for _, decl := range decls {
		if ready[decl.Feature] {
			out = append(out, decl.Feature)
		}
	}
	return out
}
