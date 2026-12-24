package hub

import (
	"net/http"
	"net/url"

	"github.com/nwverse/persona/server/internal/hub/updateprogram"
)

// The hub's update source (docs/operations/hub-update.md "Update source", #4522): where it reads latest.json and
// downloads releases from, and through which proxy. The build says where (-X main.updateURL); hub.json's update.url
// says otherwise without a new build, and update.proxy sends these requests alone through a proxy: the rest of what
// the hub talks to never goes through it.

const officialReleaseUpdateURL = updateprogram.OfficialReleaseUpdateURL

// Where the update source came from (updateView.UpdateFrom).
const (
	updateFromConfig = updateprogram.UpdateFromConfig
	updateFromBuild  = updateprogram.UpdateFromBuild
)

// updateSource is the effective release source and where it came from. Resolution and fields live in updateprogram;
// the root keeps this short alias for its channel selection and tests.
type updateSource = updateprogram.Source

// updateSource is read again at every use: the tests give the hub its build after it was made.
func (h *Hub) updateSource() updateSource {
	in := updateprogram.SourceInput{
		Build: h.build, Version: h.version,
		PrivateOnly: h.cfg != nil && h.cfg.Security.PrivateNetworkOnly,
		HasConfig:   h.cfg != nil,
	}
	if h.cfg != nil {
		in.ConfiguredURL, in.ConfiguredProxy = h.cfg.Update.URL, h.cfg.Update.Proxy
	}
	return updateprogram.ResolveSource(in)
}

// updateURL is where this hub looks for releases, or empty when there is no source.
func (h *Hub) updateURL() string { return h.updateSource().URL }

// selfUpdates is Build.SelfUpdates with the update source hub.json may give.
func (h *Hub) selfUpdates() bool {
	b := h.build
	b.UpdateURL = h.updateURL()
	return b.SelfUpdates()
}

// proxyFor is the update client's Proxy: update.proxy for every request; one that does not read fails the request;
// none, the environment's as before.
func (u *updater) proxyFor(r *http.Request) (*url.URL, error) {
	return updateprogram.ProxyFor(u.h.updateSource(), r)
}

// logSource says at the start what hub.json's update section changes, and what in it does not read.
func (u *updater) logSource() {
	updateprogram.LogSource(u.h.updateSource(), u.h.logf)
}
