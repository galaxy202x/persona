// Package recordwire holds the shared JSON persistence shapes of a node session
// record: the third-party MCP policy and its deep copy. The merge rules and the
// record itself stay in the parent record package; these are the wire records.
//
//persona:layer contract
package recordwire

// MCPPolicy is one launch's exposure of third-party MCP configuration. A nil
// policy means the historical behavior (inherit), not persona-only.
type MCPPolicy struct {
	Mode       string   `json:"mode,omitempty"`
	Servers    []string `json:"servers,omitempty"`
	ConfigFile *string  `json:"config_file,omitempty"`
}

// CloneMCPPolicy returns a deep copy of p, or nil for nil.
func CloneMCPPolicy(p *MCPPolicy) *MCPPolicy {
	if p == nil {
		return nil
	}
	out := *p
	out.Servers = append([]string(nil), p.Servers...)
	if p.ConfigFile != nil {
		value := *p.ConfigFile
		out.ConfigFile = &value
	}
	return &out
}
