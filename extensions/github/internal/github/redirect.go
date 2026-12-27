package github

import (
	"net/http"

	"github.com/nwverse/persona/sdk/go/ext"
)

// checkGitHubRedirect preserves GitHub's signed download redirects without letting a credential, cookie or device-code
// form follow a redirect across origins. It only follows read-only requests, never downgrades HTTPS to plaintext and
// rejects URLs that embed credentials in userinfo. A 307 or 308 must never repeat a write, even on the same origin.
//
// The policy is the shared ext redirect primitive configured for GitHub's cross-origin signed-download hosts: GET may
// follow to another origin (credentials stripped), HEAD may not. Every rejection returns http.ErrUseLastResponse so the
// caller receives the 3xx response instead of a transport error.
var checkGitHubRedirect = ext.NewRedirectCheck(ext.RedirectPolicy{
	MaxRedirects:         10,
	AllowCrossOrigin:     true,
	AllowCrossOriginHead: false,
	ErrorOnTooMany:       http.ErrUseLastResponse,
	ErrorOnReject:        http.ErrUseLastResponse,
})
