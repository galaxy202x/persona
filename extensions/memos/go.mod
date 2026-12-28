module github.com/nwverse/persona-extensions/extensions/memos

go 1.27.1

require (
	github.com/nwverse/persona-extensions/pluginkit v0.0.0
	github.com/nwverse/persona/sdk/go v0.0.0
	github.com/yuin/goldmark v1.8.5
	pgregory.net/rapid v1.3.0
)

replace github.com/nwverse/persona/sdk/go => ../../sdk/go

replace github.com/nwverse/persona-extensions/pluginkit => ../../pluginkit
