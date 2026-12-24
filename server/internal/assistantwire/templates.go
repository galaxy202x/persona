package assistantwire

// RouteTemplateSettings applies the settings part of a template (#16772, docs/protocol/protocol.md "Templates"):
// the default manager checks and writes each persona_settings key with its own setter; the hub relays it like Routes.
const RouteTemplateSettings = "POST /api/v1/templates/settings"

var templateRoutes = []string{
	RouteTemplateSettings,
}

func init() { Routes = append(Routes, templateRoutes...) }
