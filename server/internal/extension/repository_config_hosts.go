package extension

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Repository hosts the user writes (docs/extensions/repository-providers.md "Hosts from a setting"): a
// repository_providers host "config:<field>" is the host of the address in that configuration field now, for a platform
// people run themselves. The manifest and the permission digest hold the reference; what the extension claims is worked
// out from its saved configuration here, wherever a host is looked up or compared.

// repositoryHostField is a field name a "config:<field>" host may carry, as manifest.schema.json has it.
var repositoryHostField = lazyre.New(`^[a-z_][a-z0-9_]{0,63}$`)

// repositoryHostSetting is the configuration field a declared host refers to; false for a host name.
func repositoryHostSetting(declared string) (string, bool) {
	field, ok := strings.CutPrefix(declared, ConfigNetworkPrefix)
	return field, ok && repositoryHostField.MatchString(field)
}

// repositoryHostSettings are the configuration fields m's repository_providers take a host from.
func (m *Manifest) repositoryHostSettings() []string {
	var out []string
	for _, h := range m.RepositoryHosts() {
		if field, ok := repositoryHostSetting(h); ok && !slices.Contains(out, field) {
			out = append(out, field)
		}
	}
	return out
}

// checkRepositoryHostSettings holds each referenced field to what makes it the user's own address: a string of format
// uri without a default. The extension must also ask to reach it (permissions.network), so that the user agrees to
// both together and the program can answer for the host it claims.
func (m *Manifest) checkRepositoryHostSettings() []error {
	fields := m.repositoryHostSettings()
	if len(fields) == 0 {
		return nil
	}
	var errs []error
	schema, _ := ParseSchema(m.Configuration)
	for _, name := range fields {
		var field *Field
		if schema != nil {
			field = fieldOf(schema.Fields, name)
		}
		switch {
		case field == nil:
			errs = append(errs, fmt.Errorf("repository_providers: configuration has no field %q", name))
		case field.Type != "string" || field.Format != "uri" || field.Default != nil:
			errs = append(errs, fmt.Errorf("repository_providers: configuration.%s: the address a host is taken from is a string of format uri without a default", name))
		case !slices.Contains(m.Permissions.Network, ConfigNetworkPrefix+name):
			errs = append(errs, fmt.Errorf("repository_providers: the host %q needs the same entry in permissions.network", ConfigNetworkPrefix+name))
		}
	}
	return errs
}

func fieldOf(fields []Field, name string) *Field {
	if i := slices.IndexFunc(fields, func(f Field) bool { return f.Name == name }); i >= 0 {
		return &fields[i]
	}
	return nil
}

// settingAddress is the address config holds in field, "" when it has none.
func settingAddress(config json.RawMessage, field string) string {
	var values map[string]json.RawMessage
	_ = json.Unmarshal(config, &values)
	var raw string
	_ = json.Unmarshal(values[field], &raw)
	return strings.TrimSpace(raw)
}

// addressHost is the exact host an address names a repository source by, "" when it cannot be one: anything but a
// plain https address (an address on this machine is http), or a host that is an IP address or not a host name.
func addressHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if !exactHost(host) {
		return ""
	}
	return host
}

// hostsWith are the exact hosts p claims while its extension's configuration is config. A reserved host is never
// claimed through a setting: the official package that owns it names it in its manifest.
func hostsWith(p RepositoryProviderItem, config json.RawMessage) []string {
	out := []string{} // a provider whose address is not set yet lists none, never null
	for _, declared := range p.Hosts {
		host := declared
		if field, ok := repositoryHostSetting(declared); ok {
			host = addressHost(settingAddress(config, field))
			if host == "" || reservedRepositoryHostOwner(host) != "" {
				continue
			}
		}
		if !slices.Contains(out, host) {
			out = append(out, host)
		}
	}
	return out
}

// repositoryHostsWith are the exact hosts all of m's contributions claim while its configuration is config.
func (m *Manifest) repositoryHostsWith(config json.RawMessage) []string {
	var out []string
	for _, p := range m.RepositoryProviders() {
		out = append(out, hostsWith(p, config)...)
	}
	return out
}

// repositoryHostsOf are the exact hosts each of extensions claims now, on or off.
func repositoryHostsOf(extensions map[string]*Extension) map[string][]string {
	out := make(map[string][]string, len(extensions))
	for id, p := range extensions {
		if p != nil && p.Full != nil {
			out[id] = p.Full.repositoryHostsWith(p.Record.Config)
		}
	}
	return out
}

// repositoryHostClash is the first of hosts that an extension other than id holds already, and which.
func repositoryHostClash(id string, hosts []string, held map[string][]string) (host, owner string, clash bool) {
	for _, host := range hosts {
		for _, other := range slices.Sorted(maps.Keys(held)) {
			if other != id && slices.Contains(held[other], host) {
				return host, other, true
			}
		}
	}
	return "", "", false
}

// checkRepositoryHostClash refuses m with configuration config while another extension holds one of its hosts.
func checkRepositoryHostClash(m *Manifest, config json.RawMessage, held map[string][]string) error {
	if host, owner, clash := repositoryHostClash(m.ID, m.repositoryHostsWith(config), held); clash {
		return fmt.Errorf("repository_providers: the host %q is already extension %s's", host, owner)
	}
	return nil
}

// repositoryAddressMove is what saving another configuration does to the address an extension claims a host from.
type repositoryAddressMove struct {
	// secrets are the extension's fixed secrets: they were for the address it had.
	secrets []string
	// replaced: an address the user agreed to gives way to another, or to none.
	replaced bool
}

// repositoryAddressMoveOf compares the referenced addresses in p's saved configuration and in next by the host and port
// they reach, so that a path or a trailing slash moves nothing. Filling the field in for the first time moves the
// extension only when it already had hosts of its own (gitlab.com until an instance is set): its secrets were for those.
func repositoryAddressMoveOf(p *Extension, next json.RawMessage) repositoryAddressMove {
	var move repositoryAddressMove
	if p == nil || p.Full == nil {
		return move
	}
	moved := false
	for _, item := range p.Full.RepositoryProviders() {
		for _, declared := range item.Hosts {
			field, ok := repositoryHostSetting(declared)
			if !ok {
				continue
			}
			was, now := settingAddress(p.Record.Config, field), settingAddress(next, field)
			switch {
			case sameAddress(was, now):
			case was != "":
				moved, move.replaced = true, true
			default:
				moved = moved || slices.ContainsFunc(item.Hosts, func(h string) bool { _, ref := repositoryHostSetting(h); return !ref })
			}
		}
	}
	if moved {
		for _, s := range p.Full.Secrets {
			move.secrets = append(move.secrets, s.Name)
		}
	}
	return move
}

func sameAddress(a, b string) bool {
	if a == b {
		return true
	}
	was, _ := configuredTargetValue(ConfiguredNetwork{}, a)
	now, _ := configuredTargetValue(ConfiguredNetwork{}, b)
	return was.Host != "" && was == now
}

// checkRepositoryAddresses refuses an address in next that would take a host from its owner: one Persona reads itself,
// unless the extension names it in its manifest, or one another extension claims, on or off. An address p has already
// is not asked about again, so that its other settings can still be saved. Called with r.mu held.
func (r *Registry) checkRepositoryAddresses(p *Extension, next json.RawMessage) error {
	fields := p.Full.repositoryHostSettings()
	if len(fields) == 0 {
		return nil
	}
	held := repositoryHostsOf(r.extensions)
	for _, field := range fields {
		address := settingAddress(next, field)
		host := addressHost(address)
		if host == "" || sameAddress(settingAddress(p.Record.Config, field), address) {
			continue
		}
		if reservedRepositoryHostOwner(host) != "" && !slices.Contains(p.Full.RepositoryHosts(), host) {
			return fieldError(field, i18n.Err("extension-status.repository_address_reserved", i18n.Args{"host": host}))
		}
		if _, owner, clash := repositoryHostClash(p.Record.ID, []string{host}, held); clash {
			return fieldError(field, i18n.Err("extension-status.repository_address_claimed", i18n.Args{"host": host, "id": owner}))
		}
	}
	return nil
}

// RepositoryAddressMoves says whether saving next takes p to another repository address, which deletes its secrets and,
// when it is on, switches it off until the user turns it on again (saveConfig decides the same way).
func (r *Registry) RepositoryAddressMoves(ctx context.Context, p *Extension, next json.RawMessage) bool {
	move := repositoryAddressMoveOf(p, next)
	if move.replaced || len(move.secrets) == 0 {
		return move.replaced
	}
	set := r.SecretsSet(ctx, p)
	return slices.ContainsFunc(move.secrets, func(name string) bool { return set[name] })
}

// repositoryHostTexts are declared hosts as the user reads them: a reference by its setting's title and the host there
// now.
func repositoryHostTexts(l i18n.Lang, m *Manifest, hosts []string, config json.RawMessage) []string {
	schema, _ := ParseSchema(m.Configuration)
	out := make([]string, len(hosts))
	for i, declared := range hosts {
		out[i] = declared
		name, ok := repositoryHostSetting(declared)
		if !ok {
			continue
		}
		title := name
		if schema != nil {
			if f := fieldOf(schema.Fields, name); f != nil && f.Title != "" {
				title = f.Title
			}
		}
		now := addressHost(settingAddress(config, name))
		if now == "" {
			now = permissionText(l, "network_config_unset")
		}
		out[i] = permissionText(l, "repository_provider_setting", i18n.Args{"field": title, "host": now})
	}
	return out
}
