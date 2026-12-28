// Command hub-backup runs the Hub Backup extension over the hub's stdio protocol.
//
//persona:layer application
package main

import "github.com/nwverse/persona/sdk/go/ext"

func main() {
	ext.Main(Program())
}
