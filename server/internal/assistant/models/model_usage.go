package models

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/spendcap"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// modelUsageDays: Settings › Models shows each purpose's calls of the last 7 UTC days, today's included
// (docs/assistant/model-config.md "Counting").
const modelUsageDays = 7

// modelUsageStore keeps the purposes' model calls added up by day (db.DB); without it they are only logged.
type modelUsageStore interface {
	AddModelCall(ctx context.Context, at time.Time, c db.ModelCall) error
	ModelUsageByPurpose(ctx context.Context, now time.Time, days int) (map[string]db.ModelUsage, error)
}

func (c *Component) ModelUsageStore() modelUsageStore {
	st, _ := c.host.Store().(modelUsageStore)
	return st
}

// CountedClient is c's client, reporting each finished call of purpose on provider: a model_usage log line, and the
// call added to the day's counts. A call that never ran (paused, nothing configured) or was stopped by its caller
// (shutdown, an abandoned request; as kbCountedModel does) is neither.
func (s *Component) CountedClient(purpose, operation, provider string, c ai.Config) *ai.Client {
	return s.countedClientWithHealth(purpose, operation, provider, c,
		PurposeHealthKey{Purpose: purpose, Provider: provider, Model: c.Model}, false, 0, false)
}

func (s *Component) countedClientWithHealth(purpose, operation, provider string, c ai.Config, healthKey PurposeHealthKey, isProbe bool, probeToken uint64, degradedPassthrough bool) *ai.Client {
	route := "api"
	if c.RunLauncher != "" {
		route = "cli"
	} else if c.ViaMachine != "" {
		route = "api_via_node"
	}
	client := s.AiClient(c)
	if purpose != "" {
		client = client.WithSpendSource("purpose:" + purpose)
	}
	if isProbe {
		client = client.WithPanicCleanup(func() {
			s.purposeHealth.ReleaseProbe(healthKey, probeToken)
		})
	}
	return client.WithCallResult(func(reply ai.Reply, err error, shortBudget bool) {
		u := reply.Usage
		var cliQuota *ModelQuotaError
		var cliRateLimit *modelRateLimitError
		cliRan := errors.As(err, &cliQuota) || errors.As(err, &cliRateLimit)
		paused, _ := modelPaused(err)
		if u == (ai.Usage{}) && ((paused && !cliRan) || ai.IsNotConfigured(err) || spendcap.IsExceeded(err) || errors.Is(err, context.Canceled)) {
			if isProbe {
				s.purposeHealth.ReleaseProbe(healthKey, probeToken)
			}
			return
		}
		// Best-effort calls with a short timeout budget (< ai.MinNormalTimeoutBudget) have a
		// fallback on deadline expiry: log them distinctly as timeout_fallback without counting
		// toward model_usage.failures or purpose_circuit trips (mirroring ai/limit.go).
		bestEffortTimeout := shortBudget && errors.Is(err, context.DeadlineExceeded)
		if bestEffortTimeout {
			if isProbe {
				s.purposeHealth.ReleaseProbe(healthKey, probeToken)
			}
		} else {
			s.purposeHealth.Record(healthKey, err, isProbe, probeToken, degradedPassthrough, s.host.Logf)
		}
		result := "ok"
		if bestEffortTimeout {
			result = "timeout_fallback"
		} else if err != nil {
			result = "error"
		}
		model := cmp.Or(reply.Model, c.Model)
		s.host.Logf("model_usage purpose=%q operation=%q route=%s provider=%q model=%q result=%s usage_reported=%t input_tokens=%d output_tokens=%d cache_read_input_tokens=%d cache_creation_input_tokens=%d%s",
			purpose, operation, route, provider, model, result, u != (ai.Usage{}),
			u.InputTokens, u.OutputTokens, u.CacheReadInputTokens, u.CacheCreationInputTokens, modelUsageError(err))
		if bestEffortTimeout && u == (ai.Usage{}) {
			return
		}
		st := s.ModelUsageStore()
		if st == nil {
			return
		}
		at := time.Now()
		call := db.ModelCall{Purpose: purpose, Route: route, Provider: provider, Model: model,
			Failed: err != nil && !bestEffortTimeout, InputTokens: int64(u.InputTokens), OutputTokens: int64(u.OutputTokens),
			CacheReadInputTokens: int64(u.CacheReadInputTokens), CacheCreationInputTokens: int64(u.CacheCreationInputTokens)}
		s.host.StartEventWrite(func() {
			ctx, cancel := context.WithTimeout(s.host.RunCtx(), db.BackgroundWriteTimeout)
			defer cancel()
			if err := st.AddModelCall(ctx, at, call); err != nil {
				s.host.Logf("model_usage: count: %v", err)
			}
		})
	})
}

// modelUsageError is a failed call's reason as the model_usage line ends with it: ` error="…"`, the error's words on
// one line, "" for an answered call. A failed call used to say result=error and nothing else, so a model that declined
// its input read the same as an upstream that was down (#18444). A failed HTTP answer says its status and the
// gateway's error code, never its body (ai.LogReason): the line is shared by every purpose, and a body can echo the
// request, which Agent naming's failure logs promise never to show (#7337, #18514).
func modelUsageError(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprintf(" error=%q", textfmt.Clip(textfmt.OneLine(ai.LogReason(err)), 300))
}

// addModelUsage gives each listed purpose what its calls of the last modelUsageDays added up to: its own, and those of
// the uses under it that are not listed themselves (Information processing's titles, translation…). A purpose without
// calls gets none.
func (c *Component) addModelUsage(ctx context.Context, purposes []ModelPurpose) {
	st := c.ModelUsageStore()
	if st == nil {
		return
	}
	byPurpose, err := st.ModelUsageByPurpose(ctx, time.Now(), modelUsageDays)
	if err != nil {
		c.host.Logf("model_usage: read: %v", err)
		return
	}
	at := map[string]int{}
	for i, p := range purposes {
		at[p.ID] = i
	}
	for id, u := range byPurpose {
		i, ok := at[id]
		if !ok {
			i, ok = at[ModelCategoryID(id)]
		}
		if !ok || u.Calls == 0 {
			continue
		}
		sum := purposes[i].Usage
		if sum == nil {
			sum = &db.ModelUsage{}
			purposes[i].Usage = sum
		}
		sum.Calls += u.Calls
		sum.Failures += u.Failures
		sum.InputTokens += u.InputTokens
		sum.OutputTokens += u.OutputTokens
		sum.CacheReadInputTokens += u.CacheReadInputTokens
		sum.CacheCreationInputTokens += u.CacheCreationInputTokens
	}
}
