package assistantwire

import "time"

// TodosConfig is manager.json's "todos" section (Hello.Todos): optional switches controlling todo session binding,
// multi-agent reuse, and external decision callbacks. Every switch defaults to false so existing behavior and iOS
// clients stay unchanged when omitted.
type TodosConfig struct {
	SoftBinding          *bool                 `json:"soft_binding,omitempty"`
	AllowMultiAgentReuse *bool                 `json:"allow_multi_agent_reuse,omitempty"`
	DecisionBridge       *DecisionBridgeConfig `json:"decision_bridge,omitempty"`
}

// DecisionBridgeConfig configures optional non-blocking HTTP callbacks for resolved interactions and todo decisions.
// Disabled by default.
type DecisionBridgeConfig struct {
	Enabled           *bool  `json:"enabled,omitempty"`
	Endpoint          string `json:"endpoint,omitempty"`   // HTTP callback URL, e.g. http://127.0.0.1:8790/api/cockpit/decision/approve
	TokenFile         string `json:"token_file,omitempty"` // path to a 0600 regular file carrying the X-Lead-Token value
	TimeoutMS         int    `json:"timeout_ms,omitempty"` // request timeout in milliseconds (default 5000)
	SyncApprovals     *bool  `json:"sync_approvals,omitempty"`
	SyncTodoDecisions *bool  `json:"sync_todo_decisions,omitempty"`
}

// DefaultDecisionBridgeTimeout is the default timeout for decision bridge HTTP callbacks.
const DefaultDecisionBridgeTimeout = 5 * time.Second

// SoftBindingOn reports whether soft binding is enabled (default false).
func (c *TodosConfig) SoftBindingOn() bool {
	return c != nil && c.SoftBinding != nil && *c.SoftBinding
}

// AllowMultiAgentReuseOn reports whether a todo with active agents may be reused for concurrent tasks (default false).
func (c *TodosConfig) AllowMultiAgentReuseOn() bool {
	return c != nil && c.AllowMultiAgentReuse != nil && *c.AllowMultiAgentReuse
}

// Clone returns a deep copy of c (nil when c is nil).
func (c *TodosConfig) Clone() *TodosConfig {
	if c == nil {
		return nil
	}
	out := &TodosConfig{}
	if c.SoftBinding != nil {
		v := *c.SoftBinding
		out.SoftBinding = &v
	}
	if c.AllowMultiAgentReuse != nil {
		v := *c.AllowMultiAgentReuse
		out.AllowMultiAgentReuse = &v
	}
	if c.DecisionBridge != nil {
		out.DecisionBridge = c.DecisionBridge.Clone()
	}
	return out
}

// On reports whether the decision bridge is enabled (default false).
func (c *DecisionBridgeConfig) On() bool {
	return c != nil && c.Enabled != nil && *c.Enabled
}

// SyncApprovalsOn reports whether interaction resolutions should be forwarded (default false).
func (c *DecisionBridgeConfig) SyncApprovalsOn() bool {
	return c.On() && c.SyncApprovals != nil && *c.SyncApprovals
}

// SyncTodoDecisionsOn reports whether todo decision writes should be forwarded (default false).
func (c *DecisionBridgeConfig) SyncTodoDecisionsOn() bool {
	return c.On() && c.SyncTodoDecisions != nil && *c.SyncTodoDecisions
}

// Timeout returns the configured HTTP timeout, defaulting to DefaultDecisionBridgeTimeout.
func (c *DecisionBridgeConfig) Timeout() time.Duration {
	if c == nil || c.TimeoutMS <= 0 {
		return DefaultDecisionBridgeTimeout
	}
	return time.Duration(c.TimeoutMS) * time.Millisecond
}

// Clone returns a deep copy of c (nil when c is nil).
func (c *DecisionBridgeConfig) Clone() *DecisionBridgeConfig {
	if c == nil {
		return nil
	}
	out := &DecisionBridgeConfig{
		Endpoint:  c.Endpoint,
		TokenFile: c.TokenFile,
		TimeoutMS: c.TimeoutMS,
	}
	if c.Enabled != nil {
		v := *c.Enabled
		out.Enabled = &v
	}
	if c.SyncApprovals != nil {
		v := *c.SyncApprovals
		out.SyncApprovals = &v
	}
	if c.SyncTodoDecisions != nil {
		v := *c.SyncTodoDecisions
		out.SyncTodoDecisions = &v
	}
	return out
}
