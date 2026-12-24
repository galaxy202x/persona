package dayaudio

import (
	"testing"
	"time"
)

func TestParseTTL(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want time.Duration
	}{
		{name: "unset keeps the original default", raw: "", want: 36 * time.Hour},
		{name: "blank keeps the original default", raw: "   ", want: 36 * time.Hour},
		{name: "invalid keeps the original default", raw: "thirty-six hours", want: 36 * time.Hour},
		{name: "valid duration", raw: "72h", want: 72 * time.Hour},
		{name: "surrounding whitespace is ignored", raw: " 72h\n", want: 72 * time.Hour},
		{name: "minimum is accepted", raw: "1h", want: time.Hour},
		{name: "maximum is accepted", raw: "168h", want: 168 * time.Hour},
		{name: "below minimum is clamped", raw: "59m", want: time.Hour},
		{name: "zero is clamped", raw: "0s", want: time.Hour},
		{name: "negative is clamped", raw: "-2h", want: time.Hour},
		{name: "above maximum is clamped", raw: "169h", want: 168 * time.Hour},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParseTTL(tc.raw); got != tc.want {
				t.Fatalf("ParseTTL(%q) = %s, want %s", tc.raw, got, tc.want)
			}
		})
	}
}

func TestConfiguredTTLReadsEnvironment(t *testing.T) {
	t.Setenv(ttlEnv, "72h")
	if got := ConfiguredTTL(); got != 72*time.Hour {
		t.Fatalf("ConfiguredTTL() = %s, want 72h", got)
	}
	t.Setenv(ttlEnv, "not-a-duration")
	if got := ConfiguredTTL(); got != defaultTTL {
		t.Fatalf("invalid environment value produced %s, want default %s", got, defaultTTL)
	}
}
