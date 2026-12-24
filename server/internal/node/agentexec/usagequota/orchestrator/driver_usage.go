package orchestrator

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

const driverUsageReadTimeout = 5 * time.Second

// CollectDriverUsage reads the usage advertised by registered runtime drivers. Each driver is
// bounded independently, and every account is confined to that driver's source namespace so a
// remote response cannot replace a built-in collector's account.
func CollectDriverUsage(
	ctx context.Context,
	registry *agentexec.Registry,
	launchers []proto.Launcher,
	disabledProviders []string,
	now time.Time,
) map[string]proto.UsageNodeAccount {
	return collectDriverUsage(ctx, registry, launchers, disabledProviders, now, driverUsageReadTimeout)
}

func collectDriverUsage(
	ctx context.Context,
	registry *agentexec.Registry,
	launchers []proto.Launcher,
	disabledProviders []string,
	now time.Time,
	readTimeout time.Duration,
) map[string]proto.UsageNodeAccount {
	if registry == nil || ctx.Err() != nil {
		return nil
	}
	disabled := usagequota.NormalizeProviderNames(disabledProviders)
	out := make(map[string]proto.UsageNodeAccount)
	for _, key := range registry.UsageReaders.Keys() {
		if ctx.Err() != nil {
			break
		}
		family := strings.TrimSpace(string(key.Family))
		familyName := strings.ToLower(family)
		if family == "" || slices.Contains(disabled, familyName) {
			continue
		}
		reader, ok := registry.UsageReaders.Lookup(key)
		if !ok {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, readTimeout)
		accounts, err := reader.ReadUsage(readCtx, driverUsageLauncher(launchers, family))
		cancel()
		if err != nil {
			continue
		}
		prefix := "driver:" + family + ":"
		external := strings.HasPrefix(familyName, "ext.")
		for i, account := range accounts {
			account.Windows = usagequota.LiveWindows(account.Windows, now)
			if len(account.Windows) == 0 && strings.TrimSpace(account.Plan) == "" {
				continue
			}
			provider := strings.ToLower(strings.TrimSpace(account.Provider))
			if external && (provider == "" || reservedDriverUsageProvider(provider)) {
				account.Provider = family
				provider = familyName
			}
			if slices.Contains(disabled, provider) {
				continue
			}
			account.SourceKey = driverUsageSourceKey(account.SourceKey, prefix, account.Name, i)
			out[account.SourceKey] = account
		}
	}
	return out
}

func driverUsageLauncher(launchers []proto.Launcher, family string) proto.Launcher {
	for _, launcher := range launchers {
		if strings.EqualFold(strings.TrimSpace(launcher.Source), family) ||
			strings.EqualFold(strings.TrimSpace(launcher.Agent), family) {
			return launcher
		}
	}
	return proto.Launcher{Name: family, Source: family, Agent: family}
}

func reservedDriverUsageProvider(provider string) bool {
	switch agentexec.Family(provider) {
	case agentexec.FamilyClaude, agentexec.FamilyCodex, agentexec.FamilyAgy,
		agentexec.FamilyCursor, agentexec.FamilyTraex, agentexec.FamilyPi, agentexec.FamilyOmp:
		return true
	}
	return usagequota.IsAgyUsageProvider(provider)
}

func driverUsageSourceKey(sourceKey, prefix, name string, index int) string {
	sourceKey = strings.TrimSpace(sourceKey)
	if !strings.HasPrefix(sourceKey, prefix) {
		sourceKey = prefix + sourceKey
	}
	if strings.TrimSpace(strings.TrimPrefix(sourceKey, prefix)) != "" {
		return sourceKey
	}
	if name = strings.TrimSpace(name); name != "" {
		return prefix + name
	}
	return prefix + "account-" + strconv.Itoa(index+1)
}
