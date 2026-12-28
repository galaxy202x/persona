package curate

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
)

func TestCurationConcurrencyConfigAndWorkers(t *testing.T) {
	cases := []struct {
		raw  string
		want int
	}{
		{"", model.LimitConcurrent},
		{`{"curation_concurrency":1}`, 1},
		{`{"curation_concurrency":2}`, 2},
		{`{"curation_concurrency":0}`, 1},
		{`{"curation_concurrency":99}`, model.LimitConcurrent},
	}
	for _, tc := range cases {
		cfg, err := ParseConfig([]byte(tc.raw))
		if err != nil {
			t.Fatalf("ParseConfig(%s): %v", tc.raw, err)
		}
		if cfg.CurationConcurrency != tc.want {
			t.Fatalf("ParseConfig(%s) concurrency = %d, want %d", tc.raw, cfg.CurationConcurrency, tc.want)
		}
		c := &Curator{}
		c.SetWorkers(cfg.CurationConcurrency)
		if got := c.workers(); got != tc.want {
			t.Fatalf("concurrency %d workers = %d, want %d", cfg.CurationConcurrency, got, tc.want)
		}
	}

	cfg := Defaults()
	c := &Curator{Cfg: cfg, Workers: 2}
	if got := c.workers(); got != 2 {
		t.Fatalf("explicit Workers override = %d, want 2", got)
	}
	c.Workers = 8
	if got := c.workers(); got != model.LimitConcurrent {
		t.Fatalf("Workers above the model limit = %d, want %d", got, model.LimitConcurrent)
	}
}
