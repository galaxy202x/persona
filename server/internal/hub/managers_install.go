package hub

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// How a new manager is installed (docs/assistant/managers.md, "Install commands"): the app shows the commands that come with its install
// code. `curl -fsSL <hub>/i/<code> | sh` gets a script from the hub that finds or downloads personad, trades the code
// (`personad manager join … --install`) and installs the manager as a service of that computer; `docker run …` runs
// it as a container of the hub's image. GET /i/<code> needs no credential (the code is it) and does not use the code
// up: only the join does. Unknown or used codes count towards the source's limit, as at the join.
//
// The route handlers and the script templates/rendering moved to hub/federation; this file keeps the hub address,
// command and release adapters they are wired to, plus the thin forwarders white-box tests use.

// managerAddress is the hub as a manager installed from request r reaches it, with fp the hub's TLS pin when that is
// its own TLS port (its self-signed certificate), else "".
//
//   - Straight from the app: the address r came to (it reached the hub from where the command runs), https when it
//     came over TLS or through a proxy that says so, pinned when it came to the hub's own TLS port. An https
//     public_url goes first: the address the user set up for the world (a reverse proxy, a subpath). An http one does
//     not: every hub writes one for its host name (docs/operations/config.md), only for the private network.
//   - Through a member hub (the Host is the mesh's, "peer", which no computer reaches): this hub's own addresses
//     (ownAddress).
func (h *Hub) managerAddress(r *http.Request) (base, fp string) {
	if _, forwarded := forwardedOf(r); forwarded {
		if base, fp, ok := h.ownAddress(); ok {
			return base, fp
		}
	} else if base, fp, ok := h.addressOf(h.cfg.PublicURL); ok && strings.HasPrefix(base, "https://") {
		return base, fp
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") || h.managerProxyHTTPS(r) {
		scheme = "https"
	}
	if r.TLS != nil {
		_, fp = h.tlsPin()
	}
	host := r.Host
	if host == "" {
		return strings.TrimRight(h.cfg.PublicURL, "/"), ""
	}
	return scheme + "://" + host, fp
}

// ownAddress is this hub as computers reach it, from its own configuration, most secure first: its endpoints on its
// own TLS port (pinned), an https public_url, its other https endpoints, an http public_url, then any other endpoint.
func (h *Hub) ownAddress() (base, fp string, ok bool) {
	port, _ := h.tlsPin()
	eps := h.endpointList()
	pub := h.cfg.PublicURL
	pubTLS := strings.HasPrefix(strings.ToLower(strings.TrimSpace(pub)), "https://")
	var urls []string
	for _, e := range eps {
		if e.Scheme == "https" && port > 0 && e.Port == port {
			urls = append(urls, e.URL)
		}
	}
	if pubTLS {
		urls = append(urls, pub)
	}
	for _, e := range eps {
		if e.Scheme == "https" {
			urls = append(urls, e.URL)
		}
	}
	if !pubTLS {
		urls = append(urls, pub)
	}
	for _, e := range eps {
		urls = append(urls, e.URL)
	}
	for _, raw := range urls {
		if base, fp, ok := h.addressOf(raw); ok {
			return base, fp, true
		}
	}
	return "", "", false
}

// addressOf is raw (an http(s) URL of the hub's configuration) as the commands' hub address: its path kept (a reverse
// proxy's subpath, docs/operations/network.md), with the hub's TLS pin when it is https to the hub's own TLS port.
func (h *Hub) addressOf(raw string) (base, fp string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", "", false
	}
	if u.Scheme == "https" {
		port, pin := h.tlsPin()
		p := u.Port()
		if p == "" {
			p = "443"
		}
		if port > 0 && p == strconv.Itoa(port) {
			fp = pin
		}
	}
	return u.Scheme + "://" + u.Host + strings.TrimRight(u.EscapedPath(), "/"), fp, true
}

// managerCommands are the commands that install manager id with code, from where r came: service (a computer, the
// hub's own included), join (one that has personad already), docker (when the hub knows its image: the script that
// starts the manager and its own Postgres, two containers).
func (h *Hub) managerCommands(r *http.Request, id, code string) map[string]string {
	base, fp := h.managerAddress(r)
	curl := "curl -fsSL"
	join := fmt.Sprintf("personad manager join %s %s --install", shellWord(base), code)
	if fp != "" {
		curl += " -k --pinnedpubkey " + shellWord("sha256//"+curlPin(fp))
		join += " --fingerprint " + fp
	}
	out := map[string]string{
		"service": fmt.Sprintf("%s %s | sh", curl, shellWord(base+federation.InstallScriptPath+code)),
		"join":    join,
	}
	if h.managerImage() != "" {
		out["docker"] = fmt.Sprintf("%s %s | sh", curl, shellWord(base+federation.InstallScriptPath+code+"/docker"))
	}
	return out
}

// managerImage is the image a manager's container runs: the one this Docker hub runs, else the one it was built as;
// "" when neither is known.
func (h *Hub) managerImage() string {
	if image := identity.Getenv("PERSONA_IMAGE"); image != "" {
		return image
	}
	return h.build.Image
}

// releaseSums are the published release's version and its downloads' sha256s by archive name, as the hub last read
// latest.json; "" and nil before it did (or for a build that does not update itself).
func (h *Hub) releaseSums() (string, map[string]string) {
	if h.upd == nil {
		return "", nil
	}
	r := h.upd.Offered()
	if r == nil || r.Development != nil || r.Manifest == nil || len(r.Manifest.Files) == 0 {
		return "", nil
	}
	sums := map[string]string{}
	for _, f := range r.Manifest.Files {
		if f.Name != "" && f.SHA256 != "" {
			sums[f.Name] = f.SHA256
		}
	}
	return r.Manifest.Version, sums
}

// managerReleaseSums refreshes the release read the install script embeds and returns its version and sums.
func (h *Hub) managerReleaseSums(ctx context.Context) (string, map[string]string) {
	h.upd.freshRelease(ctx) // the sums of the release the download will be
	return h.releaseSums()
}

// managerBuild reports the edition and hub version the install script is rendered with.
func (h *Hub) managerBuild() (nodeproto.Edition, string) {
	return h.build.Edition, h.build.Version
}

// managerInstallScript renders the script; the root forwards for the white-box script tests.
func managerInstallScript(m federation.ManagerScript) string {
	return federation.ManagerInstallScript(m)
}

// shellWord quotes sh words; the root forwards for the proxy test and the command builder.
func shellWord(s string) string { return federation.ShellWord(s) }

// curlPin converts the hub fingerprint for curl's --pinnedpubkey.
func curlPin(fp string) string { return federation.CurlPin(fp) }
