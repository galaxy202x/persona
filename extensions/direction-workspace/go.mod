module github.com/nwverse/persona-extensions/extensions/direction-workspace

go 1.27.1

replace github.com/nwverse/persona-extensions/pluginkit => ../../pluginkit

replace github.com/nwverse/persona/sdk/go => ../../sdk/go

require (
	github.com/nwverse/persona-extensions/pluginkit v0.0.0
	github.com/nwverse/persona/sdk/go v0.0.0
	pgregory.net/rapid v1.3.0
)
