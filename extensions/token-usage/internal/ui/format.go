package ui

import (
	"fmt"
	"math"
	"math/bits"
	"strconv"
)

// satAddInt64 adds two signed 64-bit counts, clamping at the range instead of wrapping.
func satAddInt64(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	return a + b
}

// satAddInt adds two signed counts, clamping at the int range instead of wrapping.
func satAddInt(a, b int) int {
	if b > 0 && a > math.MaxInt-b {
		return math.MaxInt
	}
	if b < 0 && a < math.MinInt-b {
		return math.MinInt
	}
	return a + b
}

// formatTokens follows spec/fixtures/token-count. Counts below 1,000 stay as is.
// A count that rounds to 1,000 of a unit steps up to the next unit (999,500 is 1M).
func formatTokens(n int64) string {
	if n < 0 {
		return "-" + formatPositive(uint64(-(n+1))+1)
	}
	return formatPositive(uint64(n))
}

// formatPositive formats a non-negative count. Each step returns when the number is below the following unit, so a
// value that rounds to 1,000 of one unit falls through to the next.
func formatPositive(n uint64) string {
	switch {
	case n < 1_000:
		return strconv.FormatUint(n, 10)
	case n < 999_500:
		return digits(n, 1_000) + "K"
	case n < 999_500_000:
		return digits(n, 1_000_000) + "M"
	case n < 999_500_000_000:
		return digits(n, 1_000_000_000) + "B"
	default:
		return digits(n, 1_000_000_000_000) + "T"
	}
}

// digits rounds n/unit to three significant digits and drops only fractional trailing zeros.
func digits(n, unit uint64) string {
	x := float64(n) / float64(unit)
	pow := 100.0
	switch {
	case x >= 100:
		pow = 1
	case x >= 10:
		pow = 10
	}
	return strconv.FormatFloat(math.Round(x*pow)/pow, 'f', -1, 64)
}

// formatChange writes the change of now against before as a signed percent. A before of zero has no percent.
func formatChange(now, before int64) (text, tone string) {
	return formatChangeFor(now, before, zhTexts)
}

func formatChangeFor(now, before int64, tr *texts) (text, tone string) {
	if before <= 0 {
		if now > 0 {
			return tr.noPrior, "neutral"
		}
		return tr.flat, "neutral"
	}
	pct := (float64(now) - float64(before)) / float64(before) * 100
	switch {
	case pct > 0.5:
		return fmt.Sprintf("+%.0f%%", pct), "caution"
	case pct < -0.5:
		return fmt.Sprintf("%.0f%%", pct), "positive"
	default:
		return tr.flat, "neutral"
	}
}

// formatRatio writes a budget's used share.
func formatRatio(used, limit int64) (text, tone string) {
	if limit <= 0 {
		return "—", "neutral"
	}
	pct := float64(used) / float64(limit) * 100
	tone = "positive"
	switch {
	case used >= limit:
		tone = "danger"
	case used >= 0 && crossedFourFifths(used, limit):
		tone = "caution"
	}
	return fmt.Sprintf("%.0f%%", math.Min(pct, 999)), tone
}

func crossedFourFifths(used, limit int64) bool {
	uhi, ulo := bits.Mul64(uint64(used), 5)
	lhi, llo := bits.Mul64(uint64(limit), 4)
	return uhi > lhi || (uhi == lhi && ulo >= llo)
}

// launcherName is how a launcher with no name is shown: a session opened straight from a terminal (the skill's
// reading), kept apart from 其他, which is the rest of a ranking past its top entries.
func launcherName(name string) string {
	return launcherNameFor(name, zhTexts)
}

func launcherNameFor(name string, tr *texts) string {
	if name == "" {
		return tr.launcherDirect
	}
	return name
}

// modelName is how a model with no name is shown.
func modelName(name string) string {
	return modelNameFor(name, zhTexts)
}

func modelNameFor(name string, tr *texts) string {
	if name == "" {
		return tr.unnamedModel
	}
	return name
}
