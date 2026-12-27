// Command lark runs the Lark extension on its own, over the Persona extension protocol.
//
//persona:layer application
package main

import (
	"github.com/nwverse/persona/sdk/go/ext"
	larkext "github.com/nwverse/persona/server/extensions/lark"
)

func main() { ext.Main(larkext.Program()) }
