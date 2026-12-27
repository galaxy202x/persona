package nodekit

import (
	"context"

	"golang.org/x/sync/singleflight"
)

// LauncherScanTicket captures the cache generation and started-scan sequence visible
// when a launcher discovery request arrives.
type LauncherScanTicket struct {
	generation uint64
	scanSeq    uint64
}

// LauncherRefreshGate tracks scan start sequences so a forced refresh never accepts
// a scan that had already started before the refresh request arrived.
// Callers must hold their cache lock around all methods.
type LauncherRefreshGate struct {
	scanStarted   uint64
	publishedScan uint64
}

// Observe snapshots the current cache generation and latest started scan sequence.
func (g *LauncherRefreshGate) Observe(generation uint64) LauncherScanTicket {
	return LauncherScanTicket{generation: generation, scanSeq: g.scanStarted}
}

// BeginScan marks the linearization point immediately before starting a real scan.
// Any forced refresh arriving after this point observes a higher ScanSeq and will
// not accept this scan's output.
func (g *LauncherRefreshGate) BeginScan() uint64 {
	g.scanStarted++
	return g.scanStarted
}

// MarkPublished records the scan sequence whose output is currently cached.
func (g *LauncherRefreshGate) MarkPublished(scanSeq uint64) {
	g.publishedScan = scanSeq
}

// PublishedScan returns the scan sequence backing the currently cached list.
func (g *LauncherRefreshGate) PublishedScan() uint64 {
	return g.publishedScan
}

// Accepts reports whether a published discovery satisfies a caller that arrived with
// ticket. Ordinary callers accept any published discovery; forced refreshes require
// both a newer generation and a scan started strictly after the caller arrived.
func (LauncherRefreshGate) Accepts(ticket LauncherScanTicket, forced bool, generation, scanSeq uint64) bool {
	if !forced {
		return true
	}
	return generation != ticket.generation && scanSeq > ticket.scanSeq
}

// WaitSingleflightRefresh drives the shared singleflight discovery loop while
// honoring caller cancellation and coalescing retries for callers whose refresh
// requires a newer scan.
func WaitSingleflightRefresh[T any](
	ctx context.Context,
	group *singleflight.Group,
	key string,
	observer func(),
	read func() (any, error),
	handleErr func(error) (T, error, bool),
	accept func(any) (T, bool),
) (T, error) {
	var zero T
	for {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		result := group.DoChan(key, read)
		if observer != nil {
			observer()
			observer = nil
		}
		var shared singleflight.Result
		select {
		case shared = <-result:
		case <-ctx.Done():
			return zero, ctx.Err()
		}
		if err := shared.Err; err != nil {
			if canceled := ctx.Err(); canceled != nil {
				return zero, canceled
			}
			if err == context.Canceled || err == context.DeadlineExceeded {
				// The group's leader was canceled before starting a scan. A live caller can still start one.
				continue
			}
			val, outErr, retry := handleErr(err)
			if retry {
				continue
			}
			return val, outErr
		}
		if val, ok := accept(shared.Val); ok {
			return val, nil
		}
	}
}
