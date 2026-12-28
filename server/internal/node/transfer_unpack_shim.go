package node

import (
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
)

// The pure zip-unpack core (entry-name validation, bounded staging, collision
// validation, exclusive placement and merge) converged into node/workspace in
// W8-1a (#33387). These lowercase shims keep the upload write path and the
// white-box writeguard tests on the original root names; finishUnpack stays
// here because it owns the *uploads / *upload state and retirement closure.

// finishUnpack unpacks a folder's zip (an upload begun with unpack) under the upload's name in its folder, by its
// conflict policy. Like publish it is the commit point: an abort that came first wins, one that comes later changes
// nothing.
func (u *uploads) finishUnpack(id string, up *upload) (proto.UploadedFile, error) {
	part := up.f.Name()
	dir := filepath.Dir(part)
	staging, files, skipped, err := workspace.UnpackStaging(part, dir)
	if err != nil {
		return proto.UploadedFile{}, err
	}
	defer os.RemoveAll(staging) // gone once placed; left only by a failure (or what a merge did not take)
	up.mu.Lock()
	defer up.mu.Unlock()
	if up.retired {
		return proto.UploadedFile{}, errUploadRetired
	}
	placed, err := workspace.PlaceUnpacked(staging, dir, up.name, up.conflict, up.check)
	if err != nil {
		return proto.UploadedFile{}, err
	}
	u.retireLocked(id, up)
	return proto.UploadedFile{Path: filepath.Join(up.shown, filepath.Base(placed)), Size: up.size, Files: files, Skipped: skipped}, nil
}
