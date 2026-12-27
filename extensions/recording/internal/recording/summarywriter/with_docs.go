package summarywriter

import (
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/kbport"
)

// NewWithDocs is the writer of uploads and the writer of minutes and recaps over one store, connected: both go by the
// owner's zone and language, an upload that replaces a day's text repairs the recap made of the old one, a final
// transcript has the minutes made again, and a change of the speakers is saved with the minutes that name them.
func NewWithDocs(store kbport.Store, model ModelCompleter, docOpts []docwriter.Option, opts ...Option) (*docwriter.Service, *Service) {
	s := New(store, model, opts...)
	return docwriter.New(store, append([]docwriter.Option{
		docwriter.WithZoneFrom(func() *time.Location { return s.owner().Zone }), docwriter.WithDayRepair(s.RepairDay),
		docwriter.WithMinutesRemake(remakeQuiet), docwriter.WithLanguageFrom(func() string { return s.owner().Language }),
		docwriter.WithMinutesUpdate(s.updateSpeakers),
	}, docOpts...)...), s
}
