//persona:layer application
package placement

import (
	"context"
	"time"
)

type PhysicalLink func(context.Context, string) (online, reachable, known bool)

func Resolve(ctx context.Context, primary string, backups []string, link PhysicalLink, ready func(context.Context, string) bool) string {
	if primary == "" || len(backups) == 0 {
		return primary
	}
	online, reachable, known := link(ctx, primary)
	if !known || online || reachable {
		return primary
	}
	for _, machine := range backups {
		select {
		case <-ctx.Done():
			return primary
		default:
		}
		if machine == primary || machine == "" {
			continue
		}
		if online, _, known := link(ctx, machine); !known || !online {
			continue
		}
		probe, cancel := context.WithTimeout(ctx, 5*time.Second)
		available := ready(probe, machine) && probe.Err() == nil
		cancel()
		if available {
			return machine
		}
	}
	return primary
}
