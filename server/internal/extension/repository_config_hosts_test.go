package extension

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// selfHosted makes id a provider that takes a host from its instance_url setting, beside hosts of its own.
func selfHosted(id string, hosts ...string) func(map[string]any) {
	return func(m map[string]any) {
		m["id"] = id
		repositoryContrib(repositoryItem(id, append(hosts, "config:instance_url")...))(m)
		m["configuration"] = map[string]any{"type": "object", "properties": map[string]any{
			"instance_url": map[string]any{"type": "string", "title": "Instance address", "format": "uri"},
			"note":         map[string]any{"type": "string", "title": "Note"},
		}}
		m["secrets"] = []any{map[string]any{"name": "access_token", "title": "Token", "required": true}}
		m["permissions"] = map[string]any{"network": []any{"config:instance_url"}}
	}
}

func previewWith(t *testing.T, r *Registry, upgrade string, change func(map[string]any)) (*Preview, error) {
	t.Helper()
	dir := t.TempDir()
	writePackage(t, dir, change)
	return r.Preview(t.Context(), "dir:"+dir, upgrade)
}

func installWith(t *testing.T, r *Registry, change func(map[string]any)) {
	t.Helper()
	pv, err := previewWith(t, r, "", change)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Install(t.Context(), pv.ID, pv.Digest, "test"); err != nil {
		t.Fatal(err)
	}
}

func address(url string) json.RawMessage {
	if url == "" {
		return json.RawMessage(`{}`)
	}
	raw, _ := json.Marshal(map[string]string{"instance_url": url})
	return raw
}

func mustSave(t *testing.T, r *Registry, id, url string) []string {
	t.Helper()
	cleared, err := r.SetConfigClearing(t.Context(), id, address(url), "test")
	if err != nil {
		t.Fatalf("%s: %v", url, err)
	}
	return cleared
}

func claimedBy(r *Registry, host string) string {
	p, _ := r.RepositoryProviderForHost(host)
	return p.Extension
}

// A host taken from a setting names a user's own address: a uri without a default that the extension also asks to reach.
func TestRepositoryHostSettingDeclaration(t *testing.T) {
	field := func(m map[string]any) map[string]any {
		return m["configuration"].(map[string]any)["properties"].(map[string]any)["instance_url"].(map[string]any)
	}
	hosts := func(h ...any) func(map[string]any) {
		return func(m map[string]any) {
			m["contributes"].(map[string]any)["repository_providers"].([]map[string]any)[0]["hosts"] = h
		}
	}
	for _, c := range []struct {
		name       string
		change     func(map[string]any)
		ok, schema bool
	}{
		{"the setting", func(map[string]any) {}, true, true},
		{"beside a host", hosts("code.acme.test", "config:instance_url"), true, true},
		{"twice", hosts("config:instance_url", "config:instance_url"), false, false},
		{"http too", hosts("config:instance_url:http"), false, false},
		{"an entry list", hosts("config:list[].instance_url"), false, false},
		{"no field", hosts("config:"), false, false},
		{"an unknown field", hosts("config:other"), false, true},
		{"not a uri", func(m map[string]any) { delete(field(m), "format") }, false, true},
		{"a default", func(m map[string]any) { field(m)["default"] = "https://code.acme.test" }, false, true},
		{"not asked to reach", func(m map[string]any) { m["permissions"] = map[string]any{"network": []any{"code.acme.test"}} }, false, true},
	} {
		raw := with(t, func(m map[string]any) { selfHosted("acme-code")(m); c.change(m) })
		if _, err := Parse(raw); (err == nil) != c.ok {
			t.Errorf("%s: want valid=%v, got %v", c.name, c.ok, err)
		}
		if err := wire.ValidateJSON("Manifest", raw); (err == nil) != c.schema {
			t.Errorf("%s: schema: want valid=%v, got %v", c.name, c.schema, err)
		}
	}
}

// The install page and an upgrade name the setting and the host in it now; the digest holds the reference, so that the
// address itself never makes an upgrade ask again.
func TestRepositoryHostSettingConsent(t *testing.T) {
	m, err := Parse(with(t, selfHosted("acme-code", "code.acme.test")))
	if err != nil {
		t.Fatal(err)
	}
	old, err := Parse(with(t, func(m map[string]any) {
		selfHosted("acme-code")(m)
		repositoryContrib(repositoryItem("acme-code", "code.acme.test"))(m)
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sortedRepositoryHosts(m), []string{"code.acme.test", "config:instance_url"}) || Digest(m) == Digest(old) {
		t.Fatalf("the reference is agreed to: %v", sortedRepositoryHosts(m))
	}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for config, want := range map[string]string{`{}`: i18n.T(l, "extension-permissions.network_config_unset"),
			`{"instance_url":"https://Git.Example.Test:8443/code"}`: "git.example.test"} {
			for _, lines := range [][]PermissionLine{ExplainWith(l, m, json.RawMessage(config)), AddedWith(l, old, m, json.RawMessage(config))} {
				i := slices.IndexFunc(lines, func(x PermissionLine) bool { return x.Key == "repository_provider" })
				if i < 0 || !strings.Contains(lines[i].Detail, "Instance address") || !strings.Contains(lines[i].Detail, want) ||
					strings.Contains(lines[i].Detail, "config:") {
					t.Errorf("%s %s: %+v", l, config, lines)
				}
			}
		}
	}
}

// Two platforms use the setting side by side: what each claims follows its address, exact hosts only.
func TestRepositoryHostSettingClaims(t *testing.T) {
	r, _, _ := newTestRegistry(t)
	installWith(t, r, selfHosted("acme-lab", "lab.acme.test"))
	installWith(t, r, selfHosted("acme-tea"))
	if p, ok := r.RepositoryProviderOf("acme-tea", "acme-tea"); !ok || p.Hosts == nil || len(p.Hosts) != 0 {
		t.Fatalf("no address yet, no host: %+v", p)
	}
	for _, c := range []struct{ url, host string }{
		{"https://git.example.test", "git.example.test"},
		{"https://GIT.Example.test:8443/code/", "git.example.test"},
		{"http://127.0.0.1:3000", ""},
		{"http://localhost:3000", ""},
		{"http://git.example.test", ""},
		{"https://192.0.2.1", ""},
		{"https://[2001:db8::1]", ""},
		{"https://user@git.example.test", ""},
		{"https://*.example.test", ""},
		{"", ""},
	} {
		if err := r.SetConfig(t.Context(), "acme-tea", address(c.url), "test"); err != nil {
			if c.host == "" {
				continue // refused as a uri: it claims nothing either
			}
			t.Fatalf("%s: %v", c.url, err)
		}
		p, _ := r.RepositoryProviderOf("acme-tea", "acme-tea")
		if c.host == "" && len(p.Hosts) != 0 || c.host != "" && !slices.Equal(p.Hosts, []string{c.host}) {
			t.Errorf("%q claims %v, want %q", c.url, p.Hosts, c.host)
		}
	}
	mustSave(t, r, "acme-lab", "https://lab.example.test")
	mustSave(t, r, "acme-tea", "https://tea.example.test")
	if claimedBy(r, "lab.acme.test") != "acme-lab" || claimedBy(r, "lab.example.test") != "acme-lab" || claimedBy(r, "tea.example.test") != "acme-tea" ||
		claimedBy(r, "example.test") != "" || claimedBy(r, "sub.tea.example.test") != "" {
		t.Error("each address goes to its own provider, and only that host")
	}
}

// An address on a host Persona reads itself, or that another extension claims (from its manifest or its own settings, on
// or off), is refused on its field and nothing changes.
func TestRepositoryHostSettingRefusesTakenHosts(t *testing.T) {
	r, _, _ := newTestRegistry(t)
	installWith(t, r, selfHosted("acme-lab", "lab.acme.test"))
	installWith(t, r, selfHosted("acme-tea"))
	mustSave(t, r, "acme-lab", "https://lab.example.test")
	mustSave(t, r, "acme-tea", "https://tea.example.test")
	if err := r.SetSecret(t.Context(), "acme-tea", "access_token", "synthetic", "test"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetEnabled(t.Context(), "acme-lab", false, "test"); err != nil {
		t.Fatal(err)
	}
	refused := []string{"https://lab.acme.test", "https://lab.example.test:8443/x", "https://GitHub.com", "https://github.com."}
	for _, h := range ReservedRepositoryHosts {
		refused = append(refused, "https://"+h)
	}
	for _, url := range refused {
		_, err := r.SetConfigClearing(t.Context(), "acme-tea", address(url), "test")
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Path != "instance_url" {
			t.Errorf("%s: %v", url, err)
		}
	}
	p := r.Get("acme-tea")
	if !p.Record.Enabled || claimedBy(r, "tea.example.test") != "acme-tea" || !r.SecretsSet(t.Context(), p)["access_token"] {
		t.Errorf("a refused address changed something: %+v", p.Record)
	}
}

// A package whose manifest names a host that another extension holds through its settings is refused at preview, and at
// the commit when the address was saved in between. An upgrade is held to its own saved address too.
func TestRepositoryHostSettingClashesWithPackages(t *testing.T) {
	r, _, _ := newTestRegistry(t)
	static := func(id, host string) func(map[string]any) {
		return func(m map[string]any) { m["id"] = id; repositoryContrib(repositoryItem(id, host))(m) }
	}
	installWith(t, r, selfHosted("acme-tea"))
	early, err := previewWith(t, r, "", static("acme-late", "tea.example.test"))
	if err != nil {
		t.Fatal(err)
	}
	mustSave(t, r, "acme-tea", "https://tea.example.test")
	if _, err := r.Install(t.Context(), early.ID, early.Digest, "test"); err == nil || !strings.Contains(err.Error(), "already extension acme-tea's") {
		t.Errorf("commit: %v", err)
	}
	if _, err := previewWith(t, r, "", static("acme-late", "tea.example.test")); err == nil || !strings.Contains(err.Error(), "already extension acme-tea's") {
		t.Errorf("preview: %v", err)
	}
	// acme-old asks for no host yet, but its saved address is acme-tea's: the version that would claim it is refused.
	installWith(t, r, func(m map[string]any) {
		selfHosted("acme-old")(m)
		repositoryContrib(repositoryItem("acme-old", "old.acme.test"))(m)
	})
	mustSave(t, r, "acme-old", "https://tea.example.test")
	if _, err := previewWith(t, r, "acme-old", func(m map[string]any) { selfHosted("acme-old")(m); m["version"] = "9.0.0" }); err == nil ||
		!strings.Contains(err.Error(), `"tea.example.test" is already extension acme-tea's`) {
		t.Errorf("upgrade: %v", err)
	}
}

// Another address deletes the secrets of the old one and switches the extension off in the same write. Turning it on is
// the new agreement, and nothing but the address asks for one.
func TestRepositoryHostSettingMoveAsksAgain(t *testing.T) {
	ctx := t.Context()
	r, store, changes := newTestRegistry(t)
	installWith(t, r, selfHosted("acme-tea"))
	secret := func() bool { return r.SecretsSet(ctx, r.Get("acme-tea"))["access_token"] }
	setSecret := func() {
		t.Helper()
		if err := r.SetSecret(ctx, "acme-tea", "access_token", "synthetic", "test"); err != nil {
			t.Fatal(err)
		}
	}
	// The first address is what the install page asked about: it moves nothing, and no program had the secret before.
	setSecret()
	if cleared := mustSave(t, r, "acme-tea", "https://one.example.test"); len(cleared) != 0 || !secret() || !r.Get("acme-tea").Record.Enabled {
		t.Fatalf("the first address: %v", cleared)
	}
	for _, same := range []string{"https://one.example.test/", "https://ONE.example.test:443/code"} {
		if cleared := mustSave(t, r, "acme-tea", same); len(cleared) != 0 || !secret() || !r.Get("acme-tea").Record.Enabled {
			t.Errorf("%s is the same address: %v", same, cleared)
		}
	}
	for _, next := range []string{"https://two.example.test", "https://two.example.test:8443", ""} {
		if !r.RepositoryAddressMoves(ctx, r.Get("acme-tea"), address(next)) {
			t.Errorf("%q: not said beforehand", next)
		}
		*changes = nil
		cleared := mustSave(t, r, "acme-tea", next)
		if !slices.Equal(cleared, []string{"access_token"}) || secret() || r.Get("acme-tea").Record.Enabled {
			t.Fatalf("%q: cleared %v, secret %v, on %v", next, cleared, secret(), r.Get("acme-tea").Record.Enabled)
		}
		if row := store.rows["acme-tea"]; row.Enabled || len(store.secrets["acme-tea"]) != 0 || !sameJSON(row.Config, address(next)) {
			t.Errorf("%q: kept %+v", next, row)
		}
		if !slices.ContainsFunc(*changes, func(c Change) bool { return c.Kind == "disabled" }) {
			t.Errorf("%q: the runtime was not told: %+v", next, *changes)
		}
		if p, _ := r.RepositoryProviderOf("acme-tea", "acme-tea"); p.On {
			t.Errorf("%q: it answers before the user agreed", next)
		}
		// Neither the secret nor a restart is the agreement.
		setSecret()
		again := NewRegistry(r.dir, store, rot13{}, 202611100000)
		if err := again.Load(ctx); err != nil || r.Get("acme-tea").Record.Enabled || again.Get("acme-tea").Record.Enabled {
			t.Errorf("%q: on by itself: %v", next, err)
		}
		if err := r.SetEnabled(ctx, "acme-tea", true, "test"); err != nil {
			t.Fatal(err)
		}
		if next != "" && !r.Get("acme-tea").Record.Enabled {
			t.Fatal("not on")
		}
	}
	// Other settings ask nothing.
	if cleared, err := r.SetConfigClearing(ctx, "acme-tea", json.RawMessage(`{"note":"x"}`), "test"); err != nil || len(cleared) != 0 || !secret() ||
		!r.Get("acme-tea").Record.Enabled {
		t.Errorf("another setting: %v %v", cleared, err)
	}
}

// An extension with hosts of its own used its secret there: its first address clears that one too.
func TestRepositoryHostSettingFirstAddressBesideOwnHosts(t *testing.T) {
	ctx := t.Context()
	for _, withSecret := range []bool{true, false} {
		r, _, _ := newTestRegistry(t)
		installWith(t, r, selfHosted("acme-lab", "lab.acme.test"))
		if withSecret {
			if err := r.SetSecret(ctx, "acme-lab", "access_token", "synthetic", "test"); err != nil {
				t.Fatal(err)
			}
		}
		if got := r.RepositoryAddressMoves(ctx, r.Get("acme-lab"), address("https://one.example.test")); got != withSecret {
			t.Errorf("secret %v: said beforehand %v", withSecret, got)
		}
		cleared := mustSave(t, r, "acme-lab", "https://one.example.test")
		if p := r.Get("acme-lab"); (len(cleared) == 1) != withSecret || p.Record.Enabled == withSecret || r.SecretsSet(ctx, p)["access_token"] {
			t.Errorf("secret %v: cleared %v, on %v", withSecret, cleared, p.Record.Enabled)
		}
	}
}

// No way of saving goes around it: settings_check never gets the old secret with the new address, a save that also
// enables does not agree for the user, and the runtime path refuses.
func TestRepositoryHostSettingMoveHasNoWayAround(t *testing.T) {
	ctx := t.Context()
	r, _, _ := newTestRegistry(t)
	installWith(t, r, func(m map[string]any) { selfHosted("acme-tea")(m); m["settings_check"] = true })
	mustSave(t, r, "acme-tea", "https://one.example.test")
	if err := r.SetSecret(ctx, "acme-tea", "access_token", "synthetic", "test"); err != nil {
		t.Fatal(err)
	}
	revision := func() string { _, rev := r.ConfigSnapshot(r.Get("acme-tea")); return rev }
	if _, err := r.SaveRuntimeConfig(ctx, "acme-tea", address("https://two.example.test"), revision()); !errors.Is(err, ErrSettingsMoved) {
		t.Errorf("runtime: %v", err)
	}
	var seen []map[string]string
	r.SettingsCheck = func(_ context.Context, _ *Extension, _ json.RawMessage, secrets map[string]string) error {
		seen = append(seen, secrets)
		return nil
	}
	if err := r.SetEnabled(ctx, "acme-tea", false, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SaveConfigAndEnable(ctx, "acme-tea", address("https://two.example.test"), "hub", revision()); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || len(seen[0]) != 0 {
		t.Errorf("settings_check saw %v", seen)
	}
	if r.Get("acme-tea").Record.Enabled {
		t.Error("enabled with the new address")
	}
}

// A stored address this hub would refuse (saved while the extension declared no host) claims nothing.
func TestRepositoryHostSettingStoredReservedHost(t *testing.T) {
	r, store, _ := newTestRegistry(t)
	installWith(t, r, selfHosted("acme-tea"))
	row := store.rows["acme-tea"]
	row.Config = address("https://github.com")
	store.rows["acme-tea"] = row
	again := NewRegistry(r.dir, store, rot13{}, 202611100000)
	if err := again.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := claimedBy(again, "github.com"); got != "" {
		t.Errorf("claimed by %s", got)
	}
}
