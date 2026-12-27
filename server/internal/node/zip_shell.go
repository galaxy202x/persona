package node

import (
	"context"

	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
)

// zipPaths delegates archive construction to machineops/local ZipEngine; the
// node keeps the fileZipped wire shape and the operation reporter adapter.
func (n *Node) zipPaths(ctx context.Context, paths []string, cwd, dir, name string, report *filelocal.OperationReporter) (*fileZipped, error) {
	z, err := n.zipEng.ZipPaths(ctx, paths, cwd, dir, name, copyProgressReporter{r: report, afterWrite: n.fileOps.afterWrite})
	if err != nil {
		return nil, err
	}
	return &fileZipped{Path: z.Path, Name: z.Name, Size: z.Size, Files: z.Files}, nil
}

func cleanOldZips(base string) { filelocal.CleanOldZips(base) }
