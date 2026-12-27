//go:build !linux

package kb

// Without synchronous filesystem invalidation use the ordinary verified walk.
func newSearchWatch(string) *searchWatch        { return nil }
func (*searchWatch) add(string, string) bool    { return false }
func (*searchWatch) drain(map[string]bool) bool { return false }
