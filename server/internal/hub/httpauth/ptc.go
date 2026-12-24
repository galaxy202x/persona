// ptc.go: the hub's part of ptc_ credentials of project-scoped integration to-dos: which token is one, asking the
// managers whose it is (the manager decides), the only routes it reaches (assistantwire.ProjectTodoRoutes), and
// relaying only to the manager that vouched for it. The relay headers are rebuilt from the verdict alone
// (assistantwire.ProjectTodoAuthorized.RelayHeaders). The hub root keeps only the call sites.
package httpauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
)

// PTCRole is a ptc_ credential's role.
const PTCRole = assistantwire.ProjectTodoRole

// PTCVerdict is a manager's verdict on a ptc_ credential.
type PTCVerdict = assistantwire.ProjectTodoAuthorized

// errPTCUnsure: a manager could not answer, which says nothing of the token (a retryable failure, not a refusal).
var errPTCUnsure = errors.New("project todo credential: a manager did not answer")

// hashHex is the lowercase sha256 hex of a token, as the manager stores it.
func hashHex(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

// IsPTCToken says whether tok is a ptc_ credential.
func IsPTCToken(tok string) bool { return strings.HasPrefix(tok, "ptc_") }

// PTCRouteAllowed says whether a ptc_ principal may reach pattern: the integration routes only.
func PTCRouteAllowed(pattern string) bool {
	return slices.Contains(assistantwire.ProjectTodoRoutes, pattern)
}

// PTCRouteRefused says whether r, sent with a ptc_ credential, goes to a route outside the integration routes on mux.
func PTCRouteRefused(mux *http.ServeMux, r *http.Request) bool {
	pattern := ""
	if mux != nil {
		_, pattern = mux.Handler(r)
	}
	return !PTCRouteAllowed(pattern)
}

// PTCAsk asks each manager on the bus (conn: nil when not connected, which is not asked) whether sha256(tok) is one of
// its live ptc_ credentials: the verdict and the manager that gave it; nil and no error when every manager asked said
// no; nil and an error when one could not answer (offline says so of a call error) and none said yes.
func PTCAsk[C interface {
	buswire.Caller
	comparable
}](ctx context.Context, tok string, managers func(context.Context) []string, conn func(string) C, offline func(error) bool) (*PTCVerdict, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	q := assistantwire.ProjectTodoAuthorize{Hash: hashHex(tok)}
	sure := true
	for _, id := range managers(ctx) {
		var none C
		c := conn(id)
		if c == none {
			continue
		}
		v, err := buswire.Call(ctx, c, assistantwire.ProjectTodoAuthorizeMethod, q)
		switch {
		case err != nil:
			sure = sure && offline(err)
		case v.OK:
			return &v, id, nil
		}
	}
	if !sure {
		return nil, "", errPTCUnsure
	}
	return nil, "", nil
}

// PTCOnly relays the integration routes only for a ptc_ principal (manager reports its vouching manager), only to that
// manager.
func PTCOnly(manager func(*http.Request) (string, bool), forward func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if id, ok := manager(r); ok && id != "" {
			forward(w, r, id)
			return
		}
		apierr.WriteCode(w, http.StatusForbidden, "route_forbidden", errors.New("this route takes only a project to-do credential"))
	}
}
