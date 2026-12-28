package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
)

const maxResponseBytes = 4 << 20

var (
	errBadToken       = errors.New("GitLab personal access token contains whitespace or control characters; re-copy it in extension settings")
	errToken          = errors.New("GitLab rejected the personal access token or its scope; check it in extension settings")
	errUnavailable    = errors.New("GitLab could not be reached; try again later")
	errNotFound       = errors.New("GitLab could not find that merge request or project")
	errRateLimited    = errors.New("GitLab rate limit reached; try again later")
	errRedirect       = errors.New("GitLab answered with a redirect, which is refused so the personal access token stays on the configured instance")
	errBlockedAddress = errors.New("GitLab request target resolved to a blocked network address")
)

type client struct {
	base    string
	baseURL *url.URL
	token   string
	http    *http.Client
	err     error
	secrets []string
}

func newClient(base, token string) *client {
	cleanBase := strings.TrimRight(strings.TrimSpace(base), "/")
	cleanToken := strings.TrimSpace(token)
	c := &client{
		base:  cleanBase,
		token: cleanToken,
		http:  ext.NewSafeHTTPClient(20*time.Second, ext.WithTransport(newSafeTransport())),
	}
	if cleanBase != "" {
		if u, err := url.Parse(cleanBase); err == nil && u.Host != "" && u.Hostname() != "" && (u.Scheme == "https" || u.Scheme == "http") && u.User == nil {
			c.baseURL = u
		} else {
			c.err = errors.New("GitLab instance URL must be a clean absolute address")
		}
	}
	if cleanToken != "" {
		appendSecrets(&c.secrets, cleanToken, url.QueryEscape(cleanToken), url.PathEscape(cleanToken), base64.StdEncoding.EncodeToString([]byte(cleanToken+":")))
		if err := validAccessToken(cleanToken); err != nil && c.err == nil {
			c.err = err
		}
	}
	if c.baseURL != nil {
		if envProxy, err := http.ProxyFromEnvironment(&http.Request{URL: c.baseURL}); err == nil && envProxy != nil {
			addProxySecrets(&c.secrets, envProxy)
		}
	}
	addEnvProxySecrets(&c.secrets)
	slices.SortFunc(c.secrets, func(a, b string) int { return len(b) - len(a) })
	return c
}

func newSafeTransport() *http.Transport {
	var tr *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		tr = base.Clone()
	} else {
		tr = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			IdleConnTimeout:       90 * time.Second,
			MaxIdleConns:          100,
		}
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		return safeDialContext(ctx, dialer, network, address)
	}
	return tr
}

func safeDialContext(ctx context.Context, dialer *net.Dialer, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errors.New("invalid network address")
	}
	if addr, perr := netip.ParseAddr(host); perr == nil {
		if addr.Zone() != "" || isBlockedNetworkAddr(addr) {
			return nil, errBlockedAddress
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(addr.Unmap().String(), port))
	}
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, errors.New("host resolved to no IP addresses")
	}
	for _, addr := range addrs {
		if addr.Zone() != "" || isBlockedNetworkAddr(addr) {
			return nil, errBlockedAddress
		}
	}
	var lastErr error
	for _, addr := range addrs {
		conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(addr.Unmap().String(), port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, lastErr
}

func isBlockedNetworkAddr(addr netip.Addr) bool {
	a := addr.Unmap()
	return !a.IsValid() || a.IsUnspecified() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsMulticast()
}

func validAccessToken(token string) error {
	if !utf8.ValidString(token) {
		return errBadToken
	}
	for _, r := range token {
		if r < 0x21 || r > 0x7e || isBiDiControl(r) {
			return errBadToken
		}
	}
	return nil
}

func appendSecrets(dst *[]string, values ...string) {
	for _, v := range values {
		if v == "" || slices.Contains(*dst, v) {
			continue
		}
		*dst = append(*dst, v)
	}
}

func addProxySecrets(dst *[]string, p *url.URL) {
	if p == nil || p.User == nil {
		return
	}
	user := p.User.Username()
	pw, hasPW := p.User.Password()
	appendSecrets(dst, p.User.String())
	if hasPW && pw != "" {
		appendSecrets(dst,
			pw,
			url.PathEscape(pw),
			url.QueryEscape(pw),
			user+":"+pw,
			base64.StdEncoding.EncodeToString([]byte(user+":"+pw)),
		)
		if user != "" {
			appendSecrets(dst, user+":", url.PathEscape(user)+":")
		}
		return
	}
	if user != "" {
		appendSecrets(dst,
			user,
			url.PathEscape(user),
			url.QueryEscape(user),
			base64.StdEncoding.EncodeToString([]byte(user+":")),
		)
	}
}

func addEnvProxySecrets(dst *[]string) {
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		raw := strings.TrimSpace(os.Getenv(name))
		if raw == "" {
			continue
		}
		if !strings.Contains(raw, "://") {
			raw = "http://" + raw
		}
		if u, err := url.Parse(raw); err == nil && u != nil {
			addProxySecrets(dst, u)
		}
	}
}

func (c *client) close() {
	if c == nil || c.http == nil {
		return
	}
	if tr, ok := c.http.Transport.(*http.Transport); ok && tr != nil {
		tr.CloseIdleConnections()
	}
}

func (c *client) ready() error {
	if c == nil || c.token == "" || c.base == "" {
		return errors.New("GitLab personal access token is not configured")
	}
	if c.err != nil {
		return c.err
	}
	if c.baseURL == nil {
		return errors.New("GitLab instance URL must be a clean absolute address")
	}
	return nil
}

func (c *client) redact(text string) string {
	if text == "" {
		return ""
	}
	out := scrubURLUserinfo(text)
	var extra []string
	if c != nil {
		extra = append(extra, c.secrets...)
		if c.baseURL != nil {
			if envProxy, err := http.ProxyFromEnvironment(&http.Request{URL: c.baseURL}); err == nil && envProxy != nil {
				addProxySecrets(&extra, envProxy)
			}
		}
	}
	addEnvProxySecrets(&extra)
	slices.SortFunc(extra, func(a, b string) int { return len(b) - len(a) })
	for _, s := range extra {
		if s != "" {
			out = strings.ReplaceAll(out, s, "[redacted]")
		}
	}
	return out
}

func scrubURLUserinfo(text string) string {
	var b strings.Builder
	i := 0
	for i < len(text) {
		idx := strings.Index(text[i:], "://")
		if idx < 0 {
			b.WriteString(text[i:])
			break
		}
		schemeEnd := i + idx + 3
		b.WriteString(text[i:schemeEnd])
		authEnd := schemeEnd
		for authEnd < len(text) {
			ch := text[authEnd]
			if ch == '/' || ch == '?' || ch == '#' || ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' || ch == '"' || ch == '\'' || ch == ')' || ch == ']' {
				break
			}
			authEnd++
		}
		authority := text[schemeEnd:authEnd]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			b.WriteString("[redacted]@")
			b.WriteString(authority[at+1:])
		} else {
			b.WriteString(authority)
		}
		i = authEnd
	}
	return b.String()
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, in, out any) (http.Header, error) {
	if err := c.ready(); err != nil {
		return nil, err
	}
	target, err := url.Parse(c.base + path)
	if err != nil || !ext.SameOrigin(target, c.baseURL) || target.User != nil {
		return nil, errors.New("refusing to send GitLab credentials to an unexpected address")
	}
	if query != nil {
		target.RawQuery = query.Encode()
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return nil, errors.New("invalid GitLab request")
	}
	req.Header.Set("PRIVATE-TOKEN", c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		if res != nil && res.Body != nil {
			_ = res.Body.Close()
		}
		if errors.Is(err, errBlockedAddress) {
			return nil, errBlockedAddress
		}
		if cerr := ctx.Err(); cerr != nil {
			return nil, fmt.Errorf("%w: %w", errUnavailable, cerr)
		}
		if errors.Is(err, context.Canceled) {
			return nil, fmt.Errorf("%w: %w", errUnavailable, context.Canceled)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		return nil, fmt.Errorf("%w: %s", errUnavailable, clipText(c.redact(err.Error()), 300))
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		return nil, errRedirect
	}
	data, err := ext.ReadBounded(res.Body, maxResponseBytes)
	if err != nil {
		if errors.Is(err, ext.ErrResponseTooLarge) {
			return nil, errors.New("GitLab returned an oversized response")
		}
		if cerr := ctx.Err(); cerr != nil {
			return nil, fmt.Errorf("%w: %w", errUnavailable, cerr)
		}
		if errors.Is(err, context.Canceled) {
			return nil, fmt.Errorf("%w: %w", errUnavailable, context.Canceled)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w: %w", errUnavailable, context.DeadlineExceeded)
		}
		return nil, errUnavailable
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		if out == nil || len(data) == 0 {
			return res.Header, nil
		}
		if err := json.Unmarshal(data, out); err != nil {
			return nil, errors.New("GitLab returned invalid JSON")
		}
		return res.Header, nil
	case http.StatusNoContent:
		return res.Header, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, errToken
	case http.StatusNotFound:
		return nil, errNotFound
	case http.StatusTooManyRequests:
		return nil, errRateLimited
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return nil, errors.New("GitLab rejected the operation; check permissions and the merge request's current state")
	default:
		return nil, fmt.Errorf("GitLab returned HTTP %d", res.StatusCode)
	}
}

func validProjectID(project string) error {
	if len(project) == 0 || len(project) > 255 || strings.TrimSpace(project) != project || !utf8.ValidString(project) {
		return errors.New("project must be a numeric ID or full namespace path")
	}
	allDigits := true
	for i := 0; i < len(project); i++ {
		if project[i] < '0' || project[i] > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		n, err := strconv.ParseInt(project, 10, 64)
		if err != nil || n <= 0 {
			return errors.New("project must be a numeric ID or full namespace path")
		}
		return nil
	}
	segments := strings.Split(project, "/")
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." || seg[0] == '-' || seg[len(seg)-1] == '.' {
			return errors.New("project must be a numeric ID or full namespace path")
		}
		for i := 0; i < len(seg); i++ {
			b := seg[i]
			ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-' || b == '.' || b == '+'
			if !ok {
				return errors.New("project must be a numeric ID or full namespace path")
			}
		}
	}
	return nil
}

func projectPath(project string) string { return url.PathEscape(project) }

func parseNextPage(raw string, current int) (string, int, bool) {
	next := strings.TrimSpace(raw)
	if next == "" {
		return "", 0, false
	}
	n, err := strconv.Atoi(next)
	if err != nil || n <= current || strconv.Itoa(n) != next {
		return "", 0, false
	}
	return next, n, true
}

func (c *client) project(ctx context.Context, path string) (projectInfo, error) {
	var out projectInfo
	_, err := c.do(ctx, http.MethodGet, "/projects/"+projectPath(path), nil, nil, &out)
	return out, err
}

func (c *client) issue(ctx context.Context, project string, iid int64) (issue, error) {
	var out issue
	_, err := c.do(ctx, http.MethodGet, "/projects/"+projectPath(project)+"/issues/"+strconv.FormatInt(iid, 10), nil, nil, &out)
	return out, err
}

func (c *client) mergeRequests(ctx context.Context, scope, search string, page int) (mrPage, error) {
	if page < 1 {
		return mrPage{}, errors.New("pagination page must be positive")
	}
	if scope != "assigned_to_me" && scope != "reviews_for_me" {
		return mrPage{}, errors.New("unsupported merge request scope")
	}
	if err := validSearch(search); err != nil {
		return mrPage{}, err
	}
	q := url.Values{"scope": {scope}, "state": {"opened"}, "per_page": {"50"}, "page": {strconv.Itoa(page)}}
	if search != "" {
		q.Set("search", search)
		q.Set("in", "title")
	}
	var out []mergeRequest
	header, err := c.do(ctx, http.MethodGet, "/merge_requests", q, nil, &out)
	if err != nil {
		return mrPage{}, err
	}
	next, _, _ := parseNextPage(header.Get("X-Next-Page"), page)
	return mrPage{Items: out, Next: next}, nil
}

func mrResource(project string, iid int64) (string, error) {
	if err := validProjectID(project); err != nil {
		return "", err
	}
	if iid <= 0 {
		return "", errors.New("merge request IID must be positive")
	}
	return "/projects/" + projectPath(project) + "/merge_requests/" + strconv.FormatInt(iid, 10), nil
}

func (c *client) mergeRequest(ctx context.Context, project string, iid int64) (mergeRequest, error) {
	resource, err := mrResource(project, iid)
	if err != nil {
		return mergeRequest{}, err
	}
	var out mergeRequest
	_, err = c.do(ctx, http.MethodGet, resource, nil, nil, &out)
	return out, err
}

// notes returns every note up to maxNotePages pages, and the next page number when that bound leaves more.
func (c *client) notes(ctx context.Context, project string, iid int64) ([]note, string, error) {
	resource, err := mrResource(project, iid)
	if err != nil {
		return nil, "", err
	}
	const maxNotePages = 5
	q := url.Values{"per_page": {"100"}, "sort": {"asc"}, "order_by": {"created_at"}}
	var out []note
	curPage := 1
	for attempt := 1; attempt <= maxNotePages; attempt++ {
		var batch []note
		header, err := c.do(ctx, http.MethodGet, resource+"/notes", q, nil, &batch)
		if err != nil {
			return nil, "", err
		}
		out = append(out, batch...)
		rawNext := strings.TrimSpace(header.Get("X-Next-Page"))
		if rawNext == "" {
			return out, "", nil
		}
		next, n, ok := parseNextPage(rawNext, curPage)
		if !ok {
			return nil, "", fmt.Errorf("GitLab returned an invalid next notes page %q", clipText(sanitizeSingleLine(rawNext), 64))
		}
		if attempt == maxNotePages {
			return out, next, nil
		}
		curPage = n
		q.Set("page", next)
	}
	return out, "", nil
}

func (c *client) approve(ctx context.Context, project string, iid int64) error {
	resource, err := mrResource(project, iid)
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodPost, resource+"/approve", nil, nil, nil)
	return err
}

func (c *client) unapprove(ctx context.Context, project string, iid int64) error {
	resource, err := mrResource(project, iid)
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodPost, resource+"/unapprove", nil, nil, nil)
	return err
}

func (c *client) comment(ctx context.Context, project string, iid int64, body string) error {
	resource, err := mrResource(project, iid)
	if err != nil {
		return err
	}
	if err := validComment(body); err != nil {
		return err
	}
	payload := struct {
		Body string `json:"body"`
	}{Body: body}
	_, err = c.do(ctx, http.MethodPost, resource+"/notes", nil, payload, nil)
	return err
}

func clipText(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	r := []rune(text)
	if len(r) > limit {
		return string(r[:max(0, limit-1)]) + "…"
	}
	return text
}
