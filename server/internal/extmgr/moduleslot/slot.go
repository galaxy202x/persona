// Package moduleslot holds the rules for an extension package that supplies one of the host's modules: whether its
// manifest is complete, and whether it may be installed while the module is off. The caller names the module.
//
//persona:layer library
package moduleslot

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/extension"
)

type contract struct {
	// ID is the extension's id, and its module's.
	ID string
	// Prefix is the API prefix of the routes it serves.
	Prefix string
	// Routes are all of them, as "METHOD /api/v1/<prefix>/…".
	Routes []string
	// Hub are the most hub scopes it may ask for.
	Hub []string
}

// Contract is what a package must declare to serve a module's HTTP API.
type Contract = contract

// Complete reports whether m can serve the module: a local HTTP and RPC program with exactly the contract's routes and
// no permission beyond its hub scopes.
func (c contract) Complete(m *extension.Manifest) bool {
	if m == nil || m.ID != c.ID || m.Runtime == nil || !m.Runtime.HTTP || !m.Runtime.SpeaksRPC() || m.Runtime.IsDeno() || m.Node != nil {
		return false
	}
	allowed := extension.Permissions{Hub: c.Hub}
	if !allowed.Covers(m.Permissions) || m.Permissions.HubAPI || len(m.Permissions.Network) != 0 ||
		len(m.Secrets) != 0 || len(m.HostIntegrations) != 0 || len(m.Tools) != 0 || m.Auth != nil {
		return false
	}
	declared := map[string]bool{}
	for _, api := range m.APIs() {
		if api.Prefix != c.Prefix {
			continue
		}
		for _, route := range api.Routes {
			method, path, ok := strings.Cut(route, " ")
			if ok {
				declared[method+" "+c.base()+strings.TrimPrefix(path, "/")] = true
			}
		}
	}
	for _, route := range c.Routes {
		if !declared[route] {
			return false
		}
	}
	return len(declared) == len(c.Routes)
}

// Claims reports whether m takes the module's slot or its routes.
func (c contract) Claims(m *extension.Manifest) bool {
	return m != nil && (m.ID == c.ID || slices.ContainsFunc(m.APIs(), func(api extension.APIItem) bool { return api.Prefix == c.Prefix }))
}

// ItemID is the single id segment of path /api/v1/<prefix>/{id}, "" for any other path.
func (c contract) ItemID(path string) string {
	id, ok := strings.CutPrefix(path, c.base())
	if !ok || strings.Contains(id, "/") {
		return ""
	}
	return id
}

func (c contract) base() string { return "/api/v1/" + c.Prefix + "/" }

type installFacts struct {
	// ModuleOn: the module is on, so the ordinary install rules decide.
	ModuleOn bool
	// Compiled: this build has the built-in program.
	Compiled bool
	// SwitchedOff: the owner turned the module off. False when it is only off by default.
	SwitchedOff bool
	// Official: the package is Complete and the official market signed it.
	Official bool
}

// InstallFacts are what InstallRefusal decides from.
type InstallFacts = installFacts

// InstallRefusal says why the package may not be installed, nil when it may; turnOn is the reason that tells the owner to
// turn the module on first. Confirming the official package on a build without the built-in program is the owner's choice
// to use the module, so one that is only off by default does not stop it: the caller turns it on with the install.
func InstallRefusal(f InstallFacts, turnOn error) error {
	switch {
	case f.ModuleOn:
		return nil
	case !f.Official:
		return extension.ErrIdentity
	case f.Compiled || f.SwitchedOff:
		return turnOn
	}
	return nil
}
