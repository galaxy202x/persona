package api_test

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/dingtalk/internal/dingtalk/api"
	"github.com/nwverse/persona-extensions/extensions/dingtalk/internal/dingtalk/api/apitest"
)

// A caller that allows the largest possible download bound still receives the bytes rather than an empty body
// from an overflowing internal limit.
func TestDownloadLargestBoundReturnsPayload(t *testing.T) {
	f := apitest.New(t)
	c := client(t, f, apitest.ClientSecret)
	f.Files["code-max"] = []byte("synthetic payload")
	data, err := c.Download(context.Background(), "code-max", math.MaxInt64)
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if string(data) != "synthetic payload" {
		t.Fatalf("Download with the largest bound returned %q, want the payload", data)
	}
	if _, err := c.Download(context.Background(), "code-max", 4); !errors.Is(err, api.ErrTooLarge) {
		t.Fatalf("Download over a small bound = %v, want ErrTooLarge", err)
	}
}
