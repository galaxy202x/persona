package updateprogram

import (
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// SwitchPlan is how the staged files take the place of the running programs on this computer. What it depends on can
// change while the update waits for idle, so every try makes its own. The zero SwitchPlan plans nothing.
type SwitchPlan struct {
	artifacts Artifacts
	policy    SourcePolicy
	target    string                     // the installed personad
	cutover   installupgrade.CutoverPlan // the databases to migrate while the hub is stopped; empty when there are none
	backup    *update.DevelopmentBackup  // the snapshot made for this update, if any
}

// PlanSwitch plans one try to put the files of a in place. cutover is the result of the last check of this computer.
func PlanSwitch(a Artifacts, target string, cutover installupgrade.CutoverPlan, backup *update.DevelopmentBackup) SwitchPlan {
	return SwitchPlan{artifacts: a, policy: PolicyFor(a.selection), target: target, cutover: cutover, backup: backup}
}

func (p SwitchPlan) release() *update.Published { return p.artifacts.selection.release }

// controlled: the switch stops the hub to migrate its databases.
func (p SwitchPlan) controlled() bool { return !p.cutover.Empty() }

// legacyTools: the version to switch to reads only the older layout of the extensions' tools.
func (p SwitchPlan) legacyTools() bool { return NeedsLegacyReusedTools(p.release()) }

// pausesWriters: the hub takes no writes from before the first program is replaced. Its clients may not be able to
// talk to the new version, or its files change under the ones that write.
func (p SwitchPlan) pausesWriters() bool {
	m := p.release().Manifest
	clientChange := m.Protocol != proto.Protocol || m.MinClientProtocol != proto.MinClientProtocol || m.MinAppBuild != proto.MinAppBuild
	return p.controlled() || clientChange || p.legacyTools()
}

// record is the recovery record of this try before any program is saved. from has what the plan does not know: the
// running hub and how the update was started.
func (p SwitchPlan) record(from update.Pending) update.Pending {
	r := p.release()
	from.ToVersion, from.ToBuild, from.HubPreflight, from.Development = r.Manifest.Version, r.Manifest.Build, r.Manifest.HubPreflight, r.Development
	from.Target, from.Nodes, from.Backup = p.target, p.artifacts.nodes, p.backup
	from.PID, from.Args = os.Getpid(), os.Args
	return from
}

// programs are the programs beside personad to save, in the order they are replaced. A controlled switch saves all of
// them, also those the release does not have.
func (p SwitchPlan) programs() []update.Swapped {
	var out []update.Swapped
	for _, name := range update.ProgramNames {
		if p.artifacts.programs[name] != "" || p.controlled() {
			out = append(out, update.Swapped{Target: filepath.Join(filepath.Dir(p.target), name)})
		}
	}
	return out
}
