package github

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona-extensions/extensions/github/internal/readtools"
)

// The token can be refreshed by other connector activity, even while no
// account name is cached. Bind every step after the first identity lookup
// to that credential and generation. Never persist them in the result.
func (c *Connector) compareMyReview(ctx context.Context, args json.RawMessage, catalog bool) (string, error) {
	generation := c.authGeneration()
	if expected, ok := ctx.Value(authEpochContextKey{}).(uint64); ok && expected != generation {
		return "", ErrAccountChanged
	}
	ctx = WithAuthEpoch(ctx, generation)
	var session readSession
	changed := func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return generation != c.authGen || session.token != "" && c.token != session.token
	}
	request := readtools.Request(func(ctx context.Context, method, path string, h http.Header, out any) (int, http.Header, error) {
		if method != http.MethodGet || changed() {
			return 0, nil, ErrAccountChanged
		}
		code, headers, err := c.requestInSession(ctx, method, path, h, nil, out, &session)
		if changed() {
			return 0, nil, ErrAccountChanged
		}
		return code, headers, err
	})
	var result string
	var err error
	if catalog {
		var raw json.RawMessage
		raw, _, err = request.CallJSON(ctx, readtools.ReviewChangesTool, args, ValidRepo)
		result = string(raw)
	} else {
		result, err = request.Call(ctx, readtools.ReviewChangesTool, args, ValidRepo)
	}
	if changed() {
		return "", ErrAccountChanged
	}
	return result, err
}
