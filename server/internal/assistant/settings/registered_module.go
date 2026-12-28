package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// RegisteredSettingKeys returns the loaded module settings that carry a self-description (Setting.Meta), in the
// kernel's fixed registration order. These are the keys the core stores as one settings-table row each instead of a
// profile field. The five legacy profile-backed keys have a nil Meta and stay on their central path.
func RegisteredSettingKeys(k *kernel.Kernel) []string {
	if k == nil {
		return nil
	}
	var keys []string
	for _, s := range k.Settings() {
		if s.Meta != nil {
			keys = append(keys, s.Key)
		}
	}
	return keys
}

// RegisteredCatalogEntry builds the manager catalog entry for a self-described module setting from its single
// registration. The same Meta feeds RegisteredMetadata, so the catalog and the metadata sidecar never describe a
// registered key twice.
func RegisteredCatalogEntry(s modapi.Setting, actions []string) assistantwire.Setting {
	entry := assistantwire.Setting{Key: s.Key, Actions: slices.Clone(actions)}
	if s.Meta != nil {
		entry.Title = s.Meta.Title
		entry.About = s.Meta.About
		entry.Value = s.Meta.Value
	}
	return entry
}

// RegisteredMetadata builds the settings-metadata sidecar entry for a self-described module setting.
func RegisteredMetadata(s modapi.Setting) assistantwire.SettingMetadata {
	md := assistantwire.SettingMetadata{Key: assistantwire.SettingKey(s.Key)}
	if s.Meta != nil {
		md.Scope = s.Meta.Scope
		md.Exposure = s.Meta.Exposure
		md.Default = s.Meta.Default
		md.Risk = s.Meta.Risk
		md.Impact = s.Meta.About
	}
	return md
}

// EntryFor resolves the catalog entry for a bound key: a registered Meta entry when the loaded kernel owns it,
// otherwise the frozen central catalog entry for the legacy keys.
func EntryFor(k *kernel.Kernel, key string, actions []string) assistantwire.Setting {
	if s, ok := k.Setting(key); ok && s.Meta != nil {
		return RegisteredCatalogEntry(s, actions)
	}
	return ManagerEntry(key, actions)
}

// RegisteredSettingUnavailable reports whether key is a setting a compiled module declares but whose module is not
// loaded in this generation (switched off or rejected). The stored row is left untouched; the caller answers with the
// same "module is off" error the legacy module settings use. It returns nil for a key no compiled module declares.
func RegisteredSettingUnavailable(k *kernel.Kernel, key string) error {
	if k == nil {
		return nil
	}
	if _, loaded := k.Setting(key); loaded {
		return nil
	}
	for _, info := range k.Manifests() {
		if slices.Contains(info.Settings, key) {
			return UnavailableModuleSetting(key)
		}
	}
	return nil
}

// readRegisteredRaw reads one module-registered setting's raw JSON from the settings table. A missing row, an empty
// value or JSON null all mean "never set" (nil), so the module's Value supplies its default.
func readRegisteredRaw(ctx context.Context, st storeReader, key string) (json.RawMessage, error) {
	if st == nil {
		return nil, nil
	}
	var raw json.RawMessage
	found, err := st.Setting(ctx, key, &raw)
	if err != nil || !found {
		return nil, err
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	return raw, nil
}

// storeReader is the subset of platform.Store the registered path reads and writes.
type storeReader interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// SaveRegistered persists one module-registered setting as a single settings-table row. JSON null is stored as null so
// the module's Value reads it back as its default. A nil store is an error because the row is the only storage.
func SaveRegistered(ctx context.Context, st storeReader, key string, value json.RawMessage) error {
	if st == nil {
		return errors.New("no database on this hub")
	}
	return st.PutSetting(ctx, key, value)
}

// CardTitleFunc returns the localized card-title callback for a registered key, or nil for a legacy key that keeps
// its central CardTitleKeys mapping.
func CardTitleFunc(k *kernel.Kernel, key string) func(i18n.Lang) string {
	s, ok := k.Setting(key)
	if !ok || s.Meta == nil {
		return nil
	}
	return func(l i18n.Lang) string { return RegisteredCardTitle(s, l) }
}

// RegisteredCardTitle returns the localized approval-card title for a registered setting. The module supplies it
// through Meta.CardTitle (its Prompts().Translate), so the card title follows the card language like the value line.
func RegisteredCardTitle(s modapi.Setting, lang i18n.Lang) string {
	if s.Meta != nil && s.Meta.CardTitle != nil {
		return s.Meta.CardTitle(string(lang))
	}
	if s.Meta != nil {
		return s.Meta.Title
	}
	return s.Key
}

// RegisteredChangeText renders the before → after approval line for a registered setting. The title is the localized
// card title from the same Meta; the two values are the module's own Describe lines in the card language.
func RegisteredChangeText(lang i18n.Lang, s modapi.Setting, before, after json.RawMessage) string {
	return i18n.T(lang, "assistant-settings_tool.change_module_registered", i18n.Args{
		"title":  RegisteredCardTitle(s, lang),
		"before": s.Describe(before, string(lang)),
		"after":  s.Describe(after, string(lang)),
	})
}
