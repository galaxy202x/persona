package nodecmd

import (
	"errors"
	"io"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyprocs"
)

func agyProcesses(args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: node agy-processes <the program that Antigravity is started with>")
	}
	return agyprocs.Write(out, args[0])
}
