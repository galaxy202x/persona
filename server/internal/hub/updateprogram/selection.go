package updateprogram

import "github.com/nwverse/persona/server/internal/update"

// Selection is the release one update installs, as a private copy: a later check or view that replaces or refreshes
// the offered release cannot change what is being installed. The zero Selection holds no release.
type Selection struct{ release *update.Published }

// Release is the private copy. Prepare completes it when the files are made on this computer: their names and sums, and
// where they are. That holds after a failure too, for the caller to remove them.
func (s Selection) Release() *update.Published { return s.release }

// NewSelection copies r, which must have a manifest.
func NewSelection(r *update.Published) Selection {
	release, manifest := *r, *r.Manifest
	release.Manifest = &manifest
	if r.Development != nil {
		development := *r.Development
		release.Development = &development
	}
	return Selection{&release}
}
