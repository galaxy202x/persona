module github.com/nwverse/persona/server/extensions/lark

go 1.25.0

require (
	github.com/nwverse/persona/sdk/go v0.0.0
	github.com/yuin/goldmark v1.8.5
	golang.org/x/sync v0.22.0
)

replace github.com/nwverse/persona/sdk/go => ../../../sdk/go
