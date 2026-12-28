package main

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// GitLab as a source of repositories (the repository_providers extension point): Persona asks about addresses,
// projects and links on gitlab.com and on the instance in the settings. Addresses are read from their text alone, the way Persona's built-in GitLab rules
// read them, so that one project has one identity whoever reads it. Only repo.check, repo.describe and repo.pr_status
// ask GitLab, and only the instance the token was given for.

const repositoryID = "gitlab"

const publicHost, publicSSHHost = "gitlab.com", "altssh.gitlab.com"

func (a *app) repository() ext.Handler {
	return ext.Methods{
		"parse":     ext.Method(a.parseRepository),
		"check":     ext.Method(a.checkRepository),
		"link":      ext.Method(a.linkRepository),
		"describe":  ext.Method(a.describeLink),
		"pr_status": ext.Method(a.mergeRequestStatus),
	}.For(repositoryID)
}

func repoError(code, message string) error { return &ext.Error{Code: code, Message: message} }

func refused(message string) error { return repoError(wire.RepoErrorCodeRefused, message) }

// instance is one GitLab: its web address, and the path it is served under when it is not at the root.
type instance struct {
	origin string // https://gitlab.example.com:8443
	host   string // gitlab.example.com
	root   string // "" or "gitlab"
}

var publicInstance = instance{origin: "https://" + publicHost, host: publicHost}

// instanceOf is the instance behind an API base (instanceURL's answer); false for one Persona never asks about, on this
// machine over http.
func instanceOf(apiBase string) (instance, bool) {
	u, err := url.Parse(strings.TrimSuffix(apiBase, "/api/v4"))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return instance{}, false
	}
	return instance{origin: webOrigin(u), host: webHost(u), root: strings.ToLower(strings.Trim(u.Path, "/"))}, true
}

func webHost(u *url.URL) string { return strings.ToLower(strings.TrimSuffix(u.Hostname(), ".")) }

// webOrigin is where a web address is served, over https: its host, and its port unless it is the scheme's own.
func webOrigin(u *url.URL) string {
	origin := "https://" + webHost(u)
	if port := u.Port(); port != "" && !(u.Scheme == "https" && port == "443") && !(u.Scheme == "http" && port == "80") {
		origin += ":" + port
	}
	return origin
}

// project is a GitLab project on an instance. path is its full path as the API takes it, subgroups included.
type project struct {
	instance
	path string
}

func (p project) webPath() string {
	if p.root == "" {
		return p.path
	}
	return p.root + "/" + p.path
}

func (p project) canonicalURL() string { return p.origin + "/" + p.webPath() }

// instanceFor is the instance an address on host is on. Every address on gitlab.com is one instance's, whether or not
// the settings name another.
func (a *app) instanceFor(host string) (instance, bool) {
	if host == publicHost {
		return publicInstance, true
	}
	c, _, _ := a.deps()
	set, ok := instanceOf(c.base)
	return set, ok && set.host == host
}

var errAddress = refused("this is not the address of a GitLab project")

// projectSegment is a name GitLab gives a group or a project: it starts with a letter, a digit or _.
var projectSegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// projectAt reads a web, clone or ssh address: the project it is on, what follows the project (its page) and whether it
// is an ssh address.
func (a *app) projectAt(raw string) (p project, page []string, ssh bool, err error) {
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, " \t\r\n\\") {
		return p, nil, false, errAddress
	}
	if rest, ok := strings.CutPrefix(raw, "git@"); ok && !strings.Contains(raw, "://") {
		host, path, ok := strings.Cut(rest, ":")
		if !ok {
			return p, nil, false, errAddress
		}
		raw = "ssh://git@" + host + "/" + strings.TrimPrefix(path, "/")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Hostname() == "" || hasDotSegment(u.Path) {
		return p, nil, false, errAddress
	}
	host := webHost(u)
	switch ssh = u.Scheme == "ssh"; {
	case ssh && host == publicSSHHost:
		host = publicHost
	case ssh:
	case u.Scheme != "https" && u.Scheme != "http" || u.User != nil || host == publicSSHHost:
		return p, nil, false, errAddress
	}
	in, ok := a.instanceFor(host)
	if !ok {
		return p, nil, ssh, refused("this address is not on the GitLab instance in the extension's settings")
	}
	if !ssh && webOrigin(u) != in.origin { // another port is another service; an ssh port says nothing about the web's
		return p, nil, ssh, refused("this port is not the GitLab instance in the extension's settings")
	}
	parts := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	if !ssh && in.root != "" { // over ssh a project's path has no such prefix
		root := strings.Split(in.root, "/")
		if len(parts) <= len(root) || !strings.EqualFold(strings.Join(parts[:len(root)], "/"), in.root) {
			return p, nil, ssh, errAddress
		}
		parts = parts[len(root):]
	}
	if !ssh {
		parts, page = splitPage(parts)
	}
	if len(parts) < 2 || len(parts) > 20 {
		return p, nil, ssh, errAddress
	}
	last := len(parts) - 1
	parts[last] = trimGit(parts[last])
	for _, part := range parts {
		if !projectSegment.MatchString(part) || strings.HasSuffix(strings.ToLower(part), ".git") {
			return p, nil, ssh, errAddress
		}
	}
	return project{instance: in, path: strings.ToLower(strings.Join(parts, "/"))}, page, ssh, nil
}

// hasDotSegment says whether a segment of a decoded path is . or .., so that an encoded one counts too. It is asked of
// the whole path, before the page is cut off: a browser resolves such an address to another page than its text says.
func hasDotSegment(path string) bool {
	return slices.ContainsFunc(strings.Split(path, "/"), func(part string) bool { return part == "." || part == ".." })
}

// trimGit takes the .git suffix off a clone address's last segment, in any case, as Persona's own rules do.
func trimGit(name string) string {
	if n := len(name) - len(".git"); n >= 0 && strings.EqualFold(name[n:], ".git") {
		return name[:n]
	}
	return name
}

// splitPage cuts the page off a web path: what follows /-/, or an older link's /merge_requests/<n> and /issues/<n>.
func splitPage(parts []string) (path, page []string) {
	if i := slices.Index(parts, "-"); i >= 0 {
		return parts[:i], parts[i+1:]
	}
	if n := len(parts); n >= 4 && linkKind(parts[n-2]) != "" && linkNumber.MatchString(parts[n-1]) {
		return parts[:n-2], parts[n-2:]
	}
	return parts, nil
}

var linkNumber = regexp.MustCompile(`^[1-9][0-9]{0,17}$`)

func linkKind(segment string) string {
	switch segment {
	case "merge_requests":
		return wire.RepositoryLinkKindPullRequest
	case "issues":
		return wire.RepositoryLinkKindIssue
	}
	return ""
}

func (a *app) parseRepository(_ context.Context, in wire.RepoParseParams) (wire.RepoParseResult, error) {
	p, _, ssh, err := a.projectAt(in.URL)
	if err != nil {
		return wire.RepoParseResult{}, err
	}
	out := wire.RepoParseResult{InstanceURL: p.origin, Path: p.webPath(), CanonicalURL: p.canonicalURL(),
		DisplayName: p.path[strings.LastIndex(p.path, "/")+1:]}
	if ssh { // the user clones it over ssh: a private project has no other way without a password
		out.CloneURL = in.URL
	}
	return out, nil
}

// clientFor is the API client for p's instance. The token goes to the instance it was given for and to no other.
func (a *app) clientFor(p project) (*client, error) {
	c, _, _ := a.deps()
	if set, ok := instanceOf(c.base); ok && set.origin != p.origin {
		return nil, refused("the extension is set to another GitLab instance; its token is not used for this one")
	}
	if c.token == "" || c.base == "" {
		return nil, repoError(wire.RepoErrorCodeNotSignedIn, "set the GitLab personal access token in the extension's settings")
	}
	return c, nil
}

// answered records what a call says about the connection and gives its error the protocol's code.
func (a *app) answered(err error) error {
	switch {
	case err == nil:
		a.record(nil)
		return nil
	case errors.Is(err, errToken):
		a.record(err)
		return repoError(wire.RepoErrorCodeNotSignedIn, err.Error())
	case errors.Is(err, errNotFound):
		return repoError(wire.RepoErrorCodeNotFound, "GitLab has no such project or link, or this account cannot see it")
	}
	return repoError(wire.RepoErrorCodeFailed, err.Error())
}

func (a *app) checkRepository(ctx context.Context, in wire.RepoCheckParams) (wire.Empty, error) {
	p, _, _, err := a.projectAt(in.CanonicalURL)
	if err != nil {
		return wire.Empty{}, err
	}
	c, err := a.clientFor(p)
	if err != nil {
		return wire.Empty{}, err
	}
	found, err := c.project(ctx, p.path)
	if err = a.answered(err); err != nil {
		return wire.Empty{}, err
	}
	if found.ID <= 0 || !strings.EqualFold(found.PathWithNamespace, p.path) {
		return wire.Empty{}, repoError(wire.RepoErrorCodeNotFound, "GitLab answered for another project: it may have moved")
	}
	return wire.Empty{}, nil
}

// link is one issue or merge request of a project.
type link struct {
	project
	kind   string
	number int64
}

func (l link) canonicalURL() string {
	segment := "issues"
	if l.kind == wire.RepositoryLinkKindPullRequest {
		segment = "merge_requests"
	}
	return l.project.canonicalURL() + "/-/" + segment + "/" + strconv.FormatInt(l.number, 10)
}

// linkOf is p's link of this kind and number. A tab of a merge request (…/7/diffs) is the merge request.
func linkOf(p project, kind, number string) (link, error) {
	if kind != wire.RepositoryLinkKindIssue && kind != wire.RepositoryLinkKindPullRequest || !linkNumber.MatchString(number) {
		return link{}, refused("this is not the address of a GitLab issue or merge request")
	}
	n, err := strconv.ParseInt(number, 10, 64)
	return link{project: p, kind: kind, number: n}, err
}

func (a *app) linkAt(raw string) (link, error) {
	p, page, _, err := a.projectAt(raw)
	if err != nil {
		return link{}, err
	}
	if len(page) < 2 {
		return linkOf(p, "", "")
	}
	return linkOf(p, linkKind(page[0]), page[1])
}

func (a *app) linkRepository(_ context.Context, in wire.RepoLinkParams) (wire.RepoLinkResult, error) {
	repo, _, _, err := a.projectAt(in.Repo.CanonicalURL)
	if err != nil {
		return wire.RepoLinkResult{}, err
	}
	var l link
	if in.URL != "" {
		if l, err = a.linkAt(in.URL); err == nil && l.project != repo {
			err = refused("this link is in another GitLab project")
		}
	} else {
		l, err = linkOf(repo, in.Kind, in.Number)
	}
	if err != nil {
		return wire.RepoLinkResult{}, err
	}
	return wire.RepoLinkResult{Kind: l.kind, Number: strconv.FormatInt(l.number, 10), CanonicalURL: l.canonicalURL()}, nil
}

func (a *app) describeLink(ctx context.Context, in wire.RepoDescribeParams) (wire.RepoDescribeResult, error) {
	l, err := a.linkAt(in.CanonicalURL)
	if err != nil {
		return wire.RepoDescribeResult{}, err
	}
	c, err := a.clientFor(l.project)
	if err != nil {
		return wire.RepoDescribeResult{}, err
	}
	var title, state string
	var iid int64
	if l.kind == wire.RepositoryLinkKindIssue {
		item, callErr := c.issue(ctx, l.path, l.number)
		title, state, iid, err = item.Title, item.State, item.IID, callErr
	} else {
		item, callErr := c.mergeRequest(ctx, l.path, l.number)
		title, state, iid, err = item.Title, item.State, item.IID, callErr
	}
	if err = a.answered(err); err != nil {
		return wire.RepoDescribeResult{}, err
	}
	if iid != l.number {
		return wire.RepoDescribeResult{}, errOther
	}
	return wire.RepoDescribeResult{Title: title, State: linkState(state)}, nil
}

var errOther = repoError(wire.RepoErrorCodeFailed, "GitLab answered for another link")

// linkState is GitLab's state in the protocol's words, "" for one it does not have. locked is a merge under way.
func linkState(state string) string {
	switch state {
	case "opened", "locked":
		return "open"
	case "closed":
		return "closed"
	case "merged":
		return "merged"
	}
	return ""
}

func (a *app) mergeRequestStatus(ctx context.Context, in wire.RepoPRStatusParams) (wire.RepoPRStatusResult, error) {
	l, err := a.linkAt(in.CanonicalURL)
	if err == nil && l.kind != wire.RepositoryLinkKindPullRequest {
		err = refused("this is a GitLab issue, not a merge request")
	}
	if err != nil {
		return wire.RepoPRStatusResult{}, err
	}
	c, err := a.clientFor(l.project)
	if err != nil {
		return wire.RepoPRStatusResult{}, err
	}
	mr, err := c.mergeRequest(ctx, l.path, l.number)
	if err = a.answered(err); err != nil {
		return wire.RepoPRStatusResult{}, err
	}
	if mr.IID != l.number {
		return wire.RepoPRStatusResult{}, errOther
	}
	out := wire.RepoPRStatusResult{State: linkState(mr.State), HeadSha: mr.SHA, HeadRef: mr.SourceBranch, BaseRef: mr.TargetBranch,
		Author: mr.Author.Username}
	switch mr.State {
	case "opened":
		draft := mr.Draft
		if draft == nil {
			draft = mr.WorkInProgress // an older GitLab
		}
		if draft != nil { // else GitLab does not say
			out.Readiness = wire.RepoPRReadinessReady
			if *draft {
				out.Readiness = wire.RepoPRReadinessDraft
			}
		}
	case "merged":
		if out.MergeCommit = mr.MergeCommitSHA; out.MergeCommit == "" {
			out.MergeCommit = mr.SquashCommitSHA // a squash merged by fast-forward has no merge commit
		}
		if mr.MergedAt != nil {
			out.MergedAt = mr.MergedAt.Format(time.RFC3339Nano)
		}
	}
	if out.State == "" {
		return out, repoError(wire.RepoErrorCodeFailed, "GitLab answered with a state Persona does not know")
	}
	return out, nil
}
