package agentexec

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/agentdesc"
	"github.com/nwverse/persona/server/internal/proto"
)

// RegisterBuiltins adds every built-in descriptor to r's Descriptors table
// under its canonical family/preferred protocol key. Registration is
// assembly-time and fails on a duplicate key, matching the other tables.
func RegisterBuiltins(r *Registry) error {
	if r == nil {
		return fmt.Errorf("agentexec: cannot register descriptors into a nil registry")
	}
	for _, d := range agentdesc.Descriptors() {
		key := AdapterKey{Family: d.Identity.Family, Protocol: d.Identity.Protocol}
		if err := r.Descriptors.Register(key, d); err != nil {
			return err
		}
	}
	return nil
}

// DescriptorByFamily resolves a canonical family id or any of its aliases from
// the registered descriptor table. The match is normalization-based and the
// returned descriptor keeps its canonical Family. A nil table, nil registry or
// unknown family returns the zero descriptor and false.
func DescriptorByFamily(table *Table[DriverDescriptor], family string) (DriverDescriptor, bool) {
	if table == nil {
		return DriverDescriptor{}, false
	}
	// Scan in the table's deterministic key order. Lookup takes the table
	// lock and returns a deep copy, so the dynamic table is safe to read while
	// another connection registers or revokes.
	for _, key := range table.Keys() {
		d, ok := table.Lookup(key)
		if ok && (d.MatchesFamily(family) || matchesRuntimeID(d, family)) {
			return d, true
		}
	}
	return DriverDescriptor{}, false
}

// matchesRuntimeID also resolves a descriptor whose canonical family stays an
// inner name while its runtime identity is the namespaced peer id. Runtime ids
// and launcher sources both come from the same verified hello value, so a
// trimmed case-insensitive equality is sufficient.
func matchesRuntimeID(d DriverDescriptor, id string) bool {
	want := strings.TrimSpace(id)
	runtimeID := strings.TrimSpace(string(d.Identity.RuntimeID))
	return want != "" && runtimeID != "" && strings.EqualFold(runtimeID, want)
}

// DescriptorByFamily resolves a family/alias from the registry's descriptor
// table. A nil registry or unknown family returns false rather than an error.
func (r *Registry) DescriptorByFamily(family string) (DriverDescriptor, bool) {
	if r == nil {
		return DriverDescriptor{}, false
	}
	return DescriptorByFamily(&r.Descriptors, family)
}

// WireForLauncher projects the descriptor for one launcher from the live
// registry. A runtime launcher's source is its verified runtime id and is
// tried first, so a plugin whose agent name collides with a built-in still
// gets its own presentation. The agent/name lookup also serves shell and
// managed launchers whose agent names a dynamic driver. Built-in entries keep
// their priority because a built-in key can never be replaced dynamically.
// When the registry is nil or has no match, the static built-in projection is
// used. The Codex first-message bit is refined from this launcher's own
// PromptOptional fact exactly as agentdesc.WireForLauncher does.
func (r *Registry) WireForLauncher(l proto.Launcher) *proto.DriverDescriptorWire {
	if r != nil {
		var d DriverDescriptor
		var ok bool
		if isRuntimeLauncherSource(l.Source) {
			d, ok = r.DescriptorByFamily(l.Source)
		}
		if !ok {
			d, ok = r.DescriptorByFamily(cmp.Or(l.Agent, l.Name))
		}
		if ok {
			w := d.ToWire()
			if w.Behaviors != nil && w.Family == proto.DriverFamilyCodex && !l.PromptOptional {
				w.Behaviors.FirstMessageDirectStart = false
			}
			return &w
		}
	}
	return agentdesc.WireForLauncher(l)
}

// FamilyForDeclaration resolves an explicit agent declaration against the
// closed family set and, when the registry is available, its registered
// descriptors and runtime ids (including aliases such as "claude-code"). An
// empty declaration falls back to the name heuristic, whose Claude result is
// the legacy compatibility policy for shell rows without an agent field. An
// unknown explicit declaration is a typed miss and never becomes Claude.
func (r *Registry) FamilyForDeclaration(declared, name string) (Family, error) {
	declared = strings.TrimSpace(declared)
	if declared == "" {
		return FamilyForName(name), nil
	}
	if family, err := ParseFamily(declared); err == nil {
		return family, nil
	}
	if r != nil {
		if d, ok := r.DescriptorByFamily(declared); ok {
			return d.Identity.Family, nil
		}
	}
	return "", &UnknownFamilyError{Agent: declared}
}

// DescriptorFact reads a boolean capability fact for a family through the
// live registry, falling back to the built-in table when no registry is
// injected. The fact predicate is the only family-specific input; a missing
// descriptor yields false.
func DescriptorFact(r *Registry, family string, fact func(DriverDescriptor) bool) bool {
	if r != nil {
		if d, ok := r.DescriptorByFamily(family); ok {
			return fact(d)
		}
	}
	if d, ok := agentdesc.DescriptorForFamily(family); ok {
		return fact(d)
	}
	return false
}

// isRuntimeLauncherSource reports whether Source names the connected runtime
// that advertised the launcher. Discovery surfaces and app integrations use
// their own fixed source ids, which must not be mistaken for runtime ids.
func isRuntimeLauncherSource(source string) bool {
	source = strings.TrimSpace(source)
	switch source {
	case "", "zshrc", "path", "persona", "claude_desktop", "codex_app", "agy-profile", proto.ExternalLauncherSource, "builtin":
		return false
	}
	return !strings.HasPrefix(source, proto.AgyProfileSource+":")
}
