package routes

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
)

// ItemWindow keeps an item's group resident through serialization and scope
// checks. Missing rows go to the original handler for its family-specific 404.
func ItemWindow(pin func() func(), load func(context.Context) error, ensure func(context.Context, string) error, unavailable error) func(http.HandlerFunc) http.HandlerFunc {
	return func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			defer pin()()
			ctx := r.Context()
			err := load(ctx)
			if err == nil {
				err = ensure(ctx, r.PathValue("id"))
			}
			if err != nil {
				apierr.Write(w, http.StatusServiceUnavailable, unavailable)
				return
			}
			next(w, r)
		}
	}
}
