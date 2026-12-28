package federation

import "context"

// ttlContextKey carries the peer hop budget parsed from the authenticated peer header for the life of
// the request. The root peer listener sets it; federation forwarding reads it.
type ttlContextKey struct{}

// WithTTL attaches the hop budget to ctx.
func WithTTL(ctx context.Context, ttl int) context.Context {
	return context.WithValue(ctx, ttlContextKey{}, ttl)
}

// TTL returns the attached hop budget, or the default when absent (for example in unit calls).
func TTL(ctx context.Context) int {
	if n, ok := ctx.Value(ttlContextKey{}).(int); ok && n > 0 {
		return n
	}
	return meshTTL
}
