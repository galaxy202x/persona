package updateprogram

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/updatelayers"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// Activity is the work on this hub and its computers that a switch would interrupt. Nothing here is called with the
// updater's lock held: every answer takes the locks of the computers it asks about.
type Activity interface {
	Busy() []BusyItem
	// RefusalBusy is what to show for a computer that refused, nil when refusal is not one's.
	RefusalBusy(refusal error, shown []BusyItem) []BusyItem
	// CheckIdle asks every computer. reserve: they take no new work once they have agreed.
	CheckIdle(reserve bool) error
	// CheckAssistantIdle asks the built-in assistant's own computers, right before the update stops it.
	CheckAssistantIdle() error
	OnlineNodes() []string
	// NodeConnection is how a computer is connected now; false when it is no longer in the configuration.
	NodeConnection(id string) (NodeConnection, bool)
}

// Writers are what writes to the hub's data. Nothing here is called with the updater's lock held.
type Writers interface {
	PauseForSwitch(context.Context) error
	PauseAll(context.Context) error // before a snapshot
	Resume()
}

// SettingsStore keeps the updater's settings and history. It is called with the updater's lock held.
type SettingsStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// Notifier tells the apps and the owner's phones. Broadcast is called without the updater's lock.
type Notifier interface {
	Broadcast(StatusView)
	Push(title, body string)
}

// hubConfig is the part of hub.json the updater reads. Without a configuration it is empty and not Present.
type hubConfig struct {
	DatabaseConfig
	Present                      bool
	Listen                       string
	PrivateOnly, AutoUpdateNodes bool
	Development                  *update.DevelopmentConfig
}

// HubConfig is what HubPorts.Config answers.
type HubConfig = hubConfig

// Topology is how the hub runs its assistant.
func (c databaseConfig) Topology() AssistantTopologyConfig {
	return AssistantTopologyConfig{External: c.AssistantExternal, StartsBuiltin: c.AssistantStartsBuiltin, ServiceBound: c.AssistantServiceBound}
}

// hubPorts is what the updater needs from the hub it runs in. The functions are asked at every use, because the hub
// gets its store, its Edge slot and its language after the updater was made. Store, Config, Version, Build, Logf, Lang,
// Process, Source, SelfUpdates and Requester are also asked with the updater's lock held, so they must not call back into it.
type hubPorts struct {
	Activity Activity
	Writers  Writers
	Notifier Notifier
	Clients  ClientInventory

	Store   func() SettingsStore // nil: nothing is kept
	Config  func() HubConfig
	Version func() string
	Build   func() update.Build
	Logf    func(string, ...any)
	Lang    func() i18n.Lang // the owner's

	RequestLang func(*http.Request) i18n.Lang
	Requester   func(context.Context) Requester // who made the request
	// CheckObjectKeys refuses a JSON body that names a key twice.
	CheckObjectKeys func(body []byte) error
	Lifetime        func() context.Context // ends with the hub
	Process         func(now time.Time) ProcessView
	// Layers are the managers and computers of the status layers. It takes their locks, so not with the updater's held.
	Layers      func() ([]updatelayers.ManagerInput, []updatelayers.NodeInput)
	Source      func() Source
	SelfUpdates func() bool
	Admission   func() installupgrade.HubPolicy // the rules clients are admitted by now

	// The platforms a development build is made for: the managers' (it reads the database) and the computers'.
	ManagerPlatforms  func(context.Context) ([]string, error)
	ComputerPlatforms func(allOwners bool) []string

	Slot        func() *hubedge.Slot      // nil without an Edge
	ControlPath func() string             // the Edge's socket
	Stopping    func(*update.Pending)     // the controlled update this process stops for, nil when it does not after all
	Stop        func() context.CancelFunc // stops this process without an Edge; nil when it cannot

	// The rules of a controlled update.
	CutoverRegistry      func() installupgrade.Registry
	CutoverPolicy        func() (json.RawMessage, error)
	CutoverCompatibility func(db.MigrationTrack) db.CompatibilityPolicy

	// The confirmation of an update.
	ManagerReady func(version string) bool
	ChildStep    func(generation int64, deadline time.Time, databaseOK bool) (confirmed bool, rollback string)
	ChildFailed  func(waiting bool) <-chan struct{} // nil unless waiting

	MirrorSent func(context.Context) error // writes the delivered pushes where an older build reads them
	NodesDue   func(update bool)           // sends the computers' configuration again, and updates them
	// ReloadLocalNode makes the resident node of this computer drain and start again on want.
	ReloadLocalNode func(ctx context.Context, home string, services Finder, want *update.Manifest) error
}

// HubPorts connects the updater to its hub.
type HubPorts = hubPorts
