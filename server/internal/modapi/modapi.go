// Package modapi is the module contract of Persona Core (docs/architecture/core-and-modules.md): what a built-in
// feature module declares about itself (Info, the manifest of schema/module.schema.json), what it is (Module), and the
// one way it reaches the core (Host). It holds types, constants, the list of client-only module ids and the list of
// modules installed extensions may supply, imports nothing but the standard library and other contract packages
// (internal/wireids and internal/assistantwire among them), and is a contract package
// (internal/archguard/testdata/contracts.txt): the core (internal/assistant/kernel serves Host) and the modules
// (internal/modules/<id>) both import it, never each other.
package modapi

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// API is the version of this contract the host serves. A module whose Info.API differs is not loaded: a change that
// breaks a module bumps it.
const API = 1

// Origin says where a module comes from. Built-in modules are compiled into the manager (internal/modules/all);
// extensions are installed at run time (docs/extensions/extensions.md) and will share this registry shape.
type Origin string

const (
	OriginBuiltin   Origin = "builtin"
	OriginExtension Origin = "extension"
)

// Default says whether a module is loaded when the modules setting names it in neither enabled nor disabled
// (omitted means on).
type Default string

const (
	DefaultOn  Default = "on"
	DefaultOff Default = "off"
)

// Valid reports whether d is a valid manifest default value (omitted, DefaultOn, or DefaultOff).
func (d Default) Valid() bool {
	return d == "" || d == DefaultOn || d == DefaultOff
}

// ModuleTier is the module's presentation tier in the capability catalog.
type ModuleTier string

const (
	TierFeatured ModuleTier = "featured"
	TierAdvanced ModuleTier = "advanced"
)

// HostTargetKind is a kind of existing catalog resource a built-in module can belong to.
type HostTargetKind string

const (
	HostTargetService   HostTargetKind = "service"
	HostTargetExtension HostTargetKind = "extension"
	HostTargetConnector HostTargetKind = "connector"
)

// HostResourceID is the id of a catalog resource within its host target kind.
type HostResourceID string

// HostTarget identifies the catalog resource the host associates with a built-in module.
type HostTarget struct {
	Kind HostTargetKind `json:"kind"`
	ID   HostResourceID `json:"id"`
}

// Info is a module's manifest: the fields of schema/module.schema.json with the same names on every platform
// (#13430, section 4). Each list names what the module adds through one kind of slot; a module adds nothing it does
// not declare, and the host refuses a contribution that is not declared. Slots the server does not serve yet are
// declared here so manifests can be written against the whole contract; a module that fills one is not loaded until
// the host serves it (docs/architecture/core-and-modules.md "Slots").
type Info struct {
	// ID is the module's id: lower case, words joined by "-" (briefing, voice, screen-share).
	ID string `json:"id"`
	// API is the contract version the module was written for (API).
	API    int    `json:"api"`
	Origin Origin `json:"origin"`
	// Default says whether the module is loaded when the modules setting names it in neither enabled nor disabled
	// (omitted means on).
	Default Default `json:"default,omitempty"`
	// Title is a short English label for logs and settings ("Daily briefing"); clients localize by id.
	Title string `json:"title,omitempty"`
	// Categories are open catalog slugs, with the primary category first.
	Categories []string   `json:"categories,omitempty"`
	Tier       ModuleTier `json:"tier,omitempty"`
	// HostTarget is set by the host for a built-in module that belongs to an existing catalog resource.
	HostTarget *HostTarget `json:"host_target,omitempty"`
	// HotReload declares that the running manager can apply changes to this module. It defaults to false.
	HotReload bool `json:"hot_reload,omitempty"`
	// Needs are module ids that must be loaded for this one to load (it may import them); Wants are ones it uses
	// when they are, through the kernel only: a wanted module may be left out of the build.
	Needs []string `json:"needs,omitempty"`
	Wants []string `json:"wants,omitempty"`
	// Feature is the wire feature flag module.<id> announced while the module is loaded ("" for none). A publishing
	// manager also announces the reserved modules marker, including when every module is absent.
	Feature string `json:"feature,omitempty"`

	HubRoutes       []string `json:"hub_routes,omitempty"`       // "METHOD /api/v1/…" patterns
	MCPTools        []string `json:"mcp_tools,omitempty"`        // assistant tool names
	PromptSections  []string `json:"prompt_sections,omitempty"`  // prompt template names
	Settings        []string `json:"settings,omitempty"`         // persona_settings keys
	ShellPlaces     []string `json:"shell_places,omitempty"`     // client navigation places
	ChatCardKinds   []string `json:"chat_card_kinds,omitempty"`  // chat item / card kinds
	ComposerActions []string `json:"composer_actions,omitempty"` // composer buttons and sources
	ChatAccessories []string `json:"chat_accessories,omitempty"` // views around the chat
	BackgroundJobs  []string `json:"background_jobs,omitempty"`  // loops the module runs
	Schedules       []string `json:"schedules,omitempty"`        // scheduler contributions (#13402)
	Events          []string `json:"events,omitempty"`           // internal event sources the module subscribes to
	DBMigrations    []string `json:"db_migrations,omitempty"`    // migration file names the module owns
	I18nNamespaces  []string `json:"i18n_namespaces,omitempty"`  // localization namespaces
	NodePrograms    []string `json:"node_programs,omitempty"`    // programs the node runs for it
	ChannelKinds    []string `json:"channel_kinds,omitempty"`    // channel kinds it adds
	FrameHandlers   []string `json:"frame_handlers,omitempty"`   // hub frame / hello hooks
	PushCategories  []string `json:"push_categories,omitempty"`  // notification categories

	// RecordCollections are the exact structured-record collections this module may use through Host.Records.
	// An omitted list gives no access; the host validates and snapshots it when the module loads.
	RecordCollections []string `json:"record_collections,omitempty"`
}

// DefaultOff reports whether the manifest declares the module opt-in ("default": "off").
func (i Info) DefaultOff() bool {
	return i.Default == DefaultOff
}

// Module is a built-in feature module: its manifest and its registration. The manager registers a compiled-in
// module when it is first eligible to load and keeps its successful registration for the life of the manager.
// Everything the module adds goes through h during Register. A module that returns an error is left out whole.
type Module interface {
	Info() Info
	Register(h Host) error
}

// Host is everything a module may use of the core. It grows one method per slot as the server learns to serve the
// slot (docs/architecture/core-and-modules.md "Slots"), and narrow read/write ports for the ledgers a module acts on;
// a module never reaches the core any other way.
type Host interface {
	// Logf writes to the manager's log, prefixed with the module's id.
	Logf(format string, args ...any)
	// AddSetting serves one of Info.Settings.
	AddSetting(Setting) error
	// AddHubRoute serves one declared "METHOD /api/v1/…" route while the module is loaded.
	AddHubRoute(pattern string, handler http.HandlerFunc) error
	// AddMCPTool serves one declared assistant tool (Info.MCPTools names it) while the module is loaded.
	// The tool is built with Tool (typed arguments, decoded strictly) or as an MCPTool value (tool.go).
	AddMCPTool(MCPTool) error
	// AddBackgroundJob runs one declared loop under the Service Run context while the module is loaded.
	AddBackgroundJob(name string, run func(context.Context) error) error

	// Narrow core ports a module uses at run time (each may be nil in registration-only tests).
	Tasks() TaskPort
	Todos() TodoPort
	Prompts() PromptPort
	// OwnerUtterances is the queue of the owner's own words and its triage (owner_utterances.go): built-in modules only.
	OwnerUtterances() OwnerUtterancePort
	// Schedules serves the declared built-in schedules slot for this module:
	// live consumer registration and manager/owner-scoped owned tasks.
	Schedules() SchedulePort
	// Events subscribes the module to declared internal event sources. The
	// manager delivers a typed event only to a live registration.
	Events() EventPort
	// Records is the module's isolated structured-record store. It is always safe to call; every collection must
	// be declared in Info.RecordCollections, and calls fail with ErrRecordCollectionDenied when none are declared.
	Records() RecordsPort
}

// FullDeviceRequest reports whether the hub relayed a request with full device credentials.
func FullDeviceRequest(r *http.Request) bool {
	return r.Header.Get(assistantwire.RoleHeader) == "full" && assistantwire.DeviceRequest(r)
}

// BackgroundJob is a loop registered by the host under its owning module. Run inherits the manager's lifetime
// and is canceled when Owner is unloaded.
type BackgroundJob struct {
	Owner string
	Name  string
	Run   func(context.Context) error
}

// Setting is a module's value in persona_settings. The core keeps the stored value (also while the module is off,
// when the key is hidden), shows it, and asks the owner to approve a change; the module says what it means.
type Setting struct {
	// Key is the persona_settings key, one of Info.Settings.
	Key string
	// Value is the value in force for what is stored (nil: never set), as persona_settings shows it.
	Value func(stored json.RawMessage) json.RawMessage
	// Check reads a proposed value: the value to store, nil for JSON null (back to the default), or an error that
	// tells the model what is allowed.
	Check func(proposed json.RawMessage) (json.RawMessage, error)
	// Describe is a value in force (Value's) on one line, for the before / after approval card, in lang: the language
	// the card is shown in, an i18n code (en, zh-Hans, ja). A module words it through its Host's Prompts().Translate.
	Describe func(value json.RawMessage, lang string) string
	// Meta carries the catalog, metadata and card description for a setting the module owns and the core stores in
	// its own settings-table row. Nil marks one of the legacy profile-backed keys, which keep their central catalog,
	// metadata and profile storage. A non-nil Meta must describe the setting completely; AddSetting rejects a partial
	// one so a new key cannot reach the tool without the text and risk metadata the owner sees.
	Meta *SettingMeta
}

// SettingMeta is the owner-facing description of a module-registered setting. Title is the English source shown to
// the model in the catalog; CardTitle localizes the approval-card title in the card language, the same way Setting
// Describe localizes the before/after line (a module words it through its Host's Prompts().Translate). The remaining
// fields feed the manager catalog (About, Value) and the settings metadata sidecar (Default, Scope, Exposure, Risk).
// The sidecar view is opt-in and no product process enables it yet, so those metadata fields take effect only when a
// caller wires settingsmeta.NewWithRegistered.
type SettingMeta struct {
	// Title is the English catalog title, a short noun phrase, shown to the model.
	Title string
	// CardTitle returns the localized approval-card title for lang (en, zh-Hans, ja). Required; a module supplies it
	// through its Host's Prompts().Translate, like Setting.Describe.
	CardTitle func(lang string) string
	// About is the one-paragraph English explanation of what the setting does and its default.
	About string
	// Value tells the model the accepted JSON shape and range, e.g. "true or false (default false)".
	Value string
	// Default is the shipped baseline id the metadata sidecar fingerprints, e.g. "bool:false", "int:15",
	// "choice:off". It describes the unconfigured default, not a saved value.
	Default assistantwire.SettingDefaultID
	// Scope says whether the setting is account-wide, per device or follows the account with a device override.
	Scope assistantwire.SettingScope
	// Exposure says where the setting is shown (basic, advanced, experimental).
	Exposure assistantwire.SettingExposure
	// Risk says how sensitive a change is (low, medium, high).
	Risk assistantwire.SettingRisk
}

// Complete reports whether Meta carries every field the catalog, card and metadata sidecar require.
func (m *SettingMeta) Complete() bool {
	return m != nil && m.Title != "" && m.CardTitle != nil && m.About != "" && m.Value != "" &&
		m.Default != "" && m.Scope != "" && m.Exposure != "" && m.Risk != ""
}

// ClientModules are the ids of the feature modules that live only in the clients (web, iOS, Android): the server has
// no module of that id, so no manifest announces their flag. The manager announces module.<id> for each of them beside
// the built-in modules' flags unless the modules setting switches it off, so a client that gates one on the hello
// (docs/architecture/core-and-modules.md "Hub flags") keeps it on by default and the owner can turn it off from the
// hub. An id leaves this list in the PR that gives the module a server half with its own feature
// (internal/modules/all checks that no built-in module is listed), and joins it when its server half moves to a module
// of another id: knowledge-ui, the knowledge pages Android gates, whose history import is knowledge-history (#16266).
func ClientModules() []string {
	return []string{"glasses", "knowledge-ui"}
}

// FullEditionClientModules are the client-only modules (ClientModules) whose flag Persona Core alone
// (persona_core_only) does not announce, as it never did while a built-in module announced it: knowledge-ui, whose
// flag came from the history import module until #16266. Whether the knowledge pages are core on every client is a
// separate decision; until it is made, a core-only hub's hello is what it was.
func FullEditionClientModules() []string {
	return []string{"knowledge-ui"}
}

// ImpliedOff are, by module id, the modules the modules setting switches off with it: one whose server half moved to a
// module of its own id keeps switching that half off, so an owner's disabled list written before the move means what
// it meant (knowledge-ui and its history import, #16266). Only the host adds to it.
func ImpliedOff() map[string][]string {
	return map[string][]string{"knowledge-ui": {"knowledge-history"}}
}

// WithImpliedOff is off with every module ImpliedOff switches off with one of it added after off's own, each id once.
func WithImpliedOff(off []string) []string {
	out := make([]string, 0, len(off))
	for _, id := range off {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	implied := ImpliedOff()
	for _, id := range off {
		for _, also := range implied[id] {
			if !slices.Contains(out, also) {
				out = append(out, also)
			}
		}
	}
	return out
}

// OptInModules are the ids of the built-in modules that are off until the owner turns them on: the modules setting
// loads one only while its enabled list names it (docs/architecture/core-and-modules.md "The switch"). Every other
// module is on until the setting's disabled list names it. Each id here matches a built-in manifest with
// "default": "off" (kept in sync by internal/modules/all and scripts/test/test_module_schema.py), and stays listed
// here so core-only builds still know the opt-in ids. Only the host adds to this list.
func OptInModules() []string {
	return []string{"execution-pools", "health", "personal-todos", "recording", "task-workspace"}
}

// OptInUpgradePreserveModules lists the opt-in built-in modules that were previously default-on before
// becoming opt-in ("default": "off"). Existing deployments upgrading without an explicit owner choice
// inherit enabled once so prior workflows are not silently disabled, while fresh installations stay off.
// Every id here must be in OptInModules (kept in sync by internal/modules/all).
func OptInUpgradePreserveModules() []string {
	return []string{"health", "recording"}
}

// TasksExperimentModules lists the opt-in modules that require the Tasks Kernel setting at manager startup.
func TasksExperimentModules() []string { return []string{"personal-todos", "task-workspace"} }

// ExtensionModule is a module an approved installed extension may supply (docs/architecture/core-and-modules.md
// "Modules from extensions"): the extension of the same id, installed from the official market and signed by an
// official key, announces module.<ID> while it is enabled, every one of Contributions ("<point>/<id>") is on and the
// modules setting has not switched ID off. Where the built-in module of that id is loaded too, the installed one
// decides the flag.
type ExtensionModule struct {
	ID            ModuleID
	Contributions []string
	RequiresHTTP  bool
}

// ExtensionAliases are the existing settings switches backed directly by an
// installation. Unlike ExtensionModules they have no independent module flag.
// Keep the host's required contributions available on builds without the programs.
func ExtensionAliases() []ExtensionModule {
	return []ExtensionModule{
		{ID: "weekly-review", Contributions: []string{"ui/reviews"}, RequiresHTTP: true},
		{ID: "cache-monitor", Contributions: []string{"ui/cache", "ui/summary"}},
		{ID: "second-opinion", Contributions: []string{"mcp_tools/secondopinion_review"}, RequiresHTTP: true},
		{ID: "web-publishing", Contributions: []string{"mcp_tools/webpublishing_publish", "mcp_tools/webpublishing_shares_list", "mcp_tools/webpublishing_comments_get"}, RequiresHTTP: true},
		{ID: "knowledge-history", Contributions: []string{"api/knowledge-history"}, RequiresHTTP: true},
		{ID: "briefing", Contributions: []string{"api/briefing"}, RequiresHTTP: true},
	}
}

// ModuleID is a module's id (Info.ID's form) where a contract names a module by it.
type ModuleID string

// ExtensionModules is the host-owned list of the modules installed extensions may supply (#16254). Only the host adds
// to it: a package never names the module it claims, and one whose id is not here announces no module flag.
func ExtensionModules() []ExtensionModule {
	return []ExtensionModule{
		{ID: "volc", Contributions: []string{"transcription/volc", "speech/volc"}},
		// Only the call contribution: switching meeting transcription off (transcription/gpt-live) keeps voice calls.
		{ID: "voice", Contributions: []string{"voice/voice"}},
		// #16271: the Messages connector of the official imessage package (connectors/imessage); the node's built-in
		// Messages reader follows this flag once the package takes the id over.
		{ID: "imessage", Contributions: []string{"connectors/imessage"}},
		{ID: "office", Contributions: []string{"skills/persona-office"}},
		// Wave C7 (#36339): once installed from the official market, the standalone recording extension announces
		// module.recording while its api/recording contribution is on and withdraws it when disabled or uninstalled.
		{ID: "recording", Contributions: []string{"api/recording"}, RequiresHTTP: true},
	}
}
