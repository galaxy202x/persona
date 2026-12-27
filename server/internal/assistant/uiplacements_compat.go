package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/navprefs"
	"github.com/nwverse/persona/server/internal/assistant/navprefs/navprefshttp"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementshttp"
	"github.com/nwverse/persona/server/internal/extmgr"
)

const navigationKey = navprefshttp.Key

type navigationChangedEvent struct {
	Type string `json:"type"`
	navprefs.Record
}

func (s *Service) navigationRoutes() {
	navprefshttp.Routes(s.handle, func() navprefshttp.Store { return s.store() }, &s.navMu, func(ctx context.Context, changed navprefs.Record) {
		s.broadcastEvent(ctx, navigationChangedEvent{Type: "navigation", Record: changed})
	})
}

// Older clients automatically add unrecognized cards and sidebar pages. A declaration marked default-hidden belongs
// only to the placement contract, regardless of which client reads these original feeds.
func legacyUIPlacementFeed(places []extmgr.UIPlace) []extmgr.UIPlace {
	return slices.DeleteFunc(places, func(place extmgr.UIPlace) bool {
		return place.DefaultHidden && (place.Placement == "overview_card" || place.Placement == "nav_page")
	})
}

// showInSidebar puts keys in the navigation record's shown (and takes them out of hidden), and tells the apps
// (views/pages_events.go's showPagesInSidebar). Keys there already change nothing; the owner's later arrangement is
// theirs.
func (s *Service) showInSidebar(ctx context.Context, keys []string) error {
	st := s.store()
	if st == nil {
		return errors.New("the sidebar's arrangement needs a database")
	}
	s.navMu.Lock()
	defer s.navMu.Unlock()
	var n navprefs.Record
	if _, err := st.Setting(ctx, navigationKey, &n); err != nil {
		return err
	}
	pages := navprefs.Pages{Order: []string{}, Shown: []string{}, Hidden: []string{}}
	if n.Pages != nil {
		pages = *n.Pages
	}
	shown := slices.Clone(pages.Shown)
	for _, k := range keys {
		if !slices.Contains(shown, k) {
			shown = append(shown, k)
		}
	}
	hidden := slices.DeleteFunc(slices.Clone(pages.Hidden), func(k string) bool { return slices.Contains(keys, k) })
	if len(shown) == len(pages.Shown) && len(hidden) == len(pages.Hidden) {
		return nil
	}
	pages.Shown, pages.Hidden = shown, hidden
	if pages.Order == nil {
		pages.Order = []string{}
	}
	if pages.Hidden == nil {
		pages.Hidden = []string{}
	}
	if err := pages.Check(); err != nil {
		return err
	}
	n.Pages = &pages
	if err := st.PutSetting(ctx, navigationKey, n); err != nil {
		return err
	}
	s.broadcastEvent(ctx, navigationChangedEvent{Type: "navigation", Record: navprefs.Record{Pages: n.Pages}})
	return nil
}

func (s *Service) resolvedMainBackgroundFolded(ctx context.Context, profileFold bool) bool {
	return uiplacementshttp.ResolveLegacyFoldFor(ctx, s.hello(ctx), s.managerIdentity(), s.uiPlacementsStore(), profileFold)
}

func (s *Service) applyLegacyBackgroundFold(ctx context.Context, v *Settings, write settings.ProfileEdit, target *bool) (func(context.Context), error) {
	return uiplacementshttp.ApplyProfileLegacyFold(ctx, s.hello(ctx), s.managerIdentity(), settings.GuardedReader(write), write.Stage, s.publishPlacements, &v.MainBackgroundFolded, target)
}

func (s *Service) setMainBackgroundFolded(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	saved, autoSwitch := s.settings(ctx), s.reversibleSettingsEnabled(ctx)
	auto := autoSwitch || s.hello(ctx).Assistant.InternalFleetAutonomy
	prep, batchEdit, err := settings.PrepareBackgroundFoldSetting[Settings, storedSettings](ctx, raw, auto, autoSwitch, s.mainBackgroundFolded, reversibleSettingJSON(saved.MainBackgroundFolded), func(v Settings) json.RawMessage { return reversibleSettingJSON(v.MainBackgroundFolded) }, func(v *Settings, on bool) { v.MainBackgroundFolded = &on }, s.autoApproveReversibleSettings, func() bool { return s.store() != nil }, uiplacementshttp.BackgroundFoldLoader(s.hello(ctx), s.managerIdentity(), s.uiPlacementsStore(), s.publishPlacements, quietOn(saved.MainBackgroundFolded), raw, auto, settings.NewAdoptedFoldInput), func(ctx context.Context, fn func(*Settings, settings.ProfileEdit) error, check func(Settings) error) error {
		_, err := s.updateProfile(ctx, fn, profileEditOptions{check: check})
		return err
	}, func(ctx context.Context, v *Settings, write settings.ProfileEdit, target *bool, expectedRaw json.RawMessage, fixedRev string, staleErr error) (func(context.Context), error) {
		return uiplacementshttp.ApplyProfileLegacyFoldWithRevision(ctx, s.hello(ctx), s.managerIdentity(), settings.GuardedReader(write), write.Stage, s.publishPlacements, &v.MainBackgroundFolded, target, expectedRaw, fixedRev, staleErr)
	}, s.settingsChanged)
	if err != nil {
		return nil, err
	}
	ch := s.preparedOwnChange(ctx, prep)
	ch.batchEdit = batchEdit
	return ch, nil
}
