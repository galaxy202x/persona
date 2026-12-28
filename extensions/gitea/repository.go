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

// Gitea as a source of repositories (the repository_providers extension point): Persona asks about addresses,
// repositories and links on the instance in the settings, the only host the extension claims. Addresses are read from
// their text alone; only repo.check, repo.describe and repo.pr_status ask Gitea.

const repositoryID = "gitea"

func (a *app) repository() ext.Handler {
	return ext.Methods{
		"parse":     ext.Method(a.parseRepository),
		"check":     ext.Method(a.checkRepository),
		"link":      ext.Method(a.linkRepository),
		"describe":  ext.Method(a.describeLink),
		"pr_status": ext.Method(a.pullRequestStatus),
	}.For(repositoryID)
}

func repoError(code, message string) error { return &ext.Error{Code: code, Message: message} }

func refused(message string) error { return repoError(wire.RepoErrorCodeRefused, message) }

func (a *app) current() *client {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client
}

// webHost and webOrigin are where a web address is served, over https: its host, and its port unless it is the
// scheme's own.
func webHost(u *url.URL) string { return strings.ToLower(strings.TrimSuffix(u.Hostname(), ".")) }

func webOrigin(u *url.URL) string {
	origin := "https://" + webHost(u)
	if port := u.Port(); port != "" && !(u.Scheme == "https" && port == "443") && !(u.Scheme == "http" && port == "80") {
		origin += ":" + port
	}
	return origin
}

// repository is one repository of the instance: owner/name, under the path the instance is served at (root).
type repository struct{ origin, root, owner, name string }

func (r repository) path() string {
	path := r.owner + "/" + r.name
	if r.root != "" {
		path = r.root + "/" + path
	}
	return path
}

func (r repository) canonicalURL() string { return r.origin + "/" + r.path() }

var errAddress = refused("this is not the address of a Gitea repository")

// A name Gitea gives an owner or a repository, and the first segments of its own pages, which are no owner.
var repositorySegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

var ownPages = []string{"admin", "api", "assets", "attachments", "avatars", "explore", "issues", "login", "milestones",
	"notifications", "org", "pulls", "repo", "repo-avatars", "user", "v2"}

// repositoryAt reads a web, clone or ssh address: the repository it is on, what follows it (its page) and whether it is
// an ssh address.
func (a *app) repositoryAt(raw string) (r repository, page []string, ssh bool, err error) {
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, " \t\r\n\\") {
		return r, nil, false, errAddress
	}
	if rest, ok := strings.CutPrefix(raw, "git@"); ok && !strings.Contains(raw, "://") {
		host, path, ok := strings.Cut(rest, ":")
		if !ok {
			return r, nil, false, errAddress
		}
		raw = "ssh://git@" + host + "/" + strings.TrimPrefix(path, "/")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Hostname() == "" || hasDotSegment(u.Path) {
		return r, nil, false, errAddress
	}
	if ssh = u.Scheme == "ssh"; !ssh && (u.Scheme != "https" && u.Scheme != "http" || u.User != nil) {
		return r, nil, false, errAddress
	}
	set, err := url.Parse(a.current().base)
	// An ssh port says nothing about the web address; another web port is another service.
	if err != nil || set.Scheme != "https" || webHost(set) != webHost(u) || !ssh && webOrigin(set) != webOrigin(u) {
		return r, nil, ssh, refused("this address is not on the Gitea instance in the extension's settings")
	}
	r.origin, r.root = webOrigin(set), strings.ToLower(strings.Trim(set.Path, "/"))
	parts := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	if !ssh && r.root != "" { // over ssh a repository's path has no such prefix
		root := strings.Split(r.root, "/")
		if len(parts) <= len(root) || !strings.EqualFold(strings.Join(parts[:len(root)], "/"), r.root) {
			return r, nil, ssh, errAddress
		}
		parts = parts[len(root):]
	}
	if len(parts) < 2 || ssh && len(parts) != 2 || slices.Contains(ownPages, strings.ToLower(parts[0])) {
		return r, nil, ssh, errAddress
	}
	name := trimGit(parts[1])
	if !repositorySegment.MatchString(parts[0]) || !repositorySegment.MatchString(name) || strings.HasSuffix(strings.ToLower(name), ".git") {
		return r, nil, ssh, errAddress
	}
	r.owner, r.name = strings.ToLower(parts[0]), strings.ToLower(name) // Gitea finds both in any case
	return r, parts[2:], ssh, nil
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

func (a *app) parseRepository(_ context.Context, in wire.RepoParseParams) (wire.RepoParseResult, error) {
	r, _, ssh, err := a.repositoryAt(in.URL)
	if err != nil {
		return wire.RepoParseResult{}, err
	}
	out := wire.RepoParseResult{InstanceURL: r.origin, Path: r.path(), CanonicalURL: r.canonicalURL(), DisplayName: r.name}
	if ssh { // the user clones it over ssh: a private repository has no other way without a password
		out.CloneURL = in.URL
	}
	return out, nil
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
		return repoError(wire.RepoErrorCodeNotFound, "Gitea has no such repository or link, or this account cannot see it")
	}
	return repoError(wire.RepoErrorCodeFailed, err.Error())
}

func (a *app) signedIn() (*client, error) {
	c := a.current()
	if c.token == "" {
		return nil, repoError(wire.RepoErrorCodeNotSignedIn, "set the Gitea personal access token in the extension's settings")
	}
	return c, nil
}

func (a *app) checkRepository(ctx context.Context, in wire.RepoCheckParams) (wire.Empty, error) {
	r, _, _, err := a.repositoryAt(in.CanonicalURL)
	if err != nil {
		return wire.Empty{}, err
	}
	c, err := a.signedIn()
	if err != nil {
		return wire.Empty{}, err
	}
	found, err := c.repository(ctx, r.owner, r.name)
	if err = a.answered(err); err != nil {
		return wire.Empty{}, err
	}
	if found.ID <= 0 || !strings.EqualFold(found.FullName, r.owner+"/"+r.name) {
		return wire.Empty{}, repoError(wire.RepoErrorCodeNotFound, "Gitea answered for another repository: it may have moved")
	}
	return wire.Empty{}, nil
}

// link is one issue or pull request of a repository.
type link struct {
	repository
	kind   string
	number int64
}

func (l link) canonicalURL() string {
	segment := "issues"
	if l.kind == wire.RepositoryLinkKindPullRequest {
		segment = "pulls"
	}
	return l.repository.canonicalURL() + "/" + segment + "/" + strconv.FormatInt(l.number, 10)
}

var linkNumber = regexp.MustCompile(`^[1-9][0-9]{0,17}$`)

// linkOf is r's link of this kind and number. A tab of a pull request (…/7/files) is the pull request.
func linkOf(r repository, kind, number string) (link, error) {
	if kind != wire.RepositoryLinkKindIssue && kind != wire.RepositoryLinkKindPullRequest || !linkNumber.MatchString(number) {
		return link{}, refused("this is not the address of a Gitea issue or pull request")
	}
	n, err := strconv.ParseInt(number, 10, 64)
	return link{repository: r, kind: kind, number: n}, err
}

func (a *app) linkAt(raw string) (link, error) {
	r, page, _, err := a.repositoryAt(raw)
	if err != nil {
		return link{}, err
	}
	if len(page) < 2 {
		return linkOf(r, "", "")
	}
	kind := map[string]string{"issues": wire.RepositoryLinkKindIssue, "pulls": wire.RepositoryLinkKindPullRequest}[page[0]]
	return linkOf(r, kind, page[1])
}

func (a *app) linkRepository(_ context.Context, in wire.RepoLinkParams) (wire.RepoLinkResult, error) {
	r, _, _, err := a.repositoryAt(in.Repo.CanonicalURL)
	if err != nil {
		return wire.RepoLinkResult{}, err
	}
	var l link
	if in.URL != "" {
		if l, err = a.linkAt(in.URL); err == nil && l.repository != r {
			err = refused("this link is in another Gitea repository")
		}
	} else {
		l, err = linkOf(r, in.Kind, in.Number)
	}
	if err != nil {
		return wire.RepoLinkResult{}, err
	}
	return wire.RepoLinkResult{Kind: l.kind, Number: strconv.FormatInt(l.number, 10), CanonicalURL: l.canonicalURL()}, nil
}

var errOther = repoError(wire.RepoErrorCodeFailed, "Gitea answered for another link")

func (a *app) describeLink(ctx context.Context, in wire.RepoDescribeParams) (wire.RepoDescribeResult, error) {
	l, err := a.linkAt(in.CanonicalURL)
	if err != nil {
		return wire.RepoDescribeResult{}, err
	}
	if l.kind == wire.RepositoryLinkKindPullRequest {
		pr, err := a.pullRequestAt(ctx, l)
		return wire.RepoDescribeResult{Title: pr.Title, State: pullState(pr)}, err
	}
	c, err := a.signedIn()
	if err != nil {
		return wire.RepoDescribeResult{}, err
	}
	item, err := c.issue(ctx, l.owner, l.name, l.number)
	if err = a.answered(err); err != nil {
		return wire.RepoDescribeResult{}, err
	}
	if item.Number != l.number {
		return wire.RepoDescribeResult{}, errOther
	}
	return wire.RepoDescribeResult{Title: item.Title, State: openOrClosed(item.State)}, nil
}

func (a *app) pullRequestAt(ctx context.Context, l link) (pullRequest, error) {
	c, err := a.signedIn()
	if err != nil {
		return pullRequest{}, err
	}
	pr, err := c.pullRequest(ctx, l.owner, l.name, l.number)
	if err = a.answered(err); err != nil {
		return pullRequest{}, err
	}
	if pr.Number != l.number {
		return pullRequest{}, errOther
	}
	return pr, nil
}

func openOrClosed(state string) string {
	if state == "open" || state == "closed" {
		return state
	}
	return ""
}

// pullState is a pull request's state in the protocol's words: Gitea calls a merged one closed and says merged beside.
func pullState(pr pullRequest) string {
	if pr.Merged {
		return "merged"
	}
	return openOrClosed(pr.State)
}

func (a *app) pullRequestStatus(ctx context.Context, in wire.RepoPRStatusParams) (wire.RepoPRStatusResult, error) {
	l, err := a.linkAt(in.CanonicalURL)
	if err == nil && l.kind != wire.RepositoryLinkKindPullRequest {
		err = refused("this is a Gitea issue, not a pull request")
	}
	if err != nil {
		return wire.RepoPRStatusResult{}, err
	}
	pr, err := a.pullRequestAt(ctx, l)
	if err != nil {
		return wire.RepoPRStatusResult{}, err
	}
	out := wire.RepoPRStatusResult{State: pullState(pr), HeadSha: pr.Head.SHA, HeadRef: pr.Head.Ref, BaseRef: pr.Base.Ref, Author: pr.User.Login}
	switch out.State {
	case "open":
		if pr.Draft != nil { // else this Gitea does not say
			out.Readiness = wire.RepoPRReadinessReady
			if *pr.Draft {
				out.Readiness = wire.RepoPRReadinessDraft
			}
		}
	case "merged":
		out.MergeCommit = pr.MergeCommitSHA
		if pr.MergedAt != nil {
			out.MergedAt = pr.MergedAt.Format(time.RFC3339Nano)
		}
	case "":
		return out, repoError(wire.RepoErrorCodeFailed, "Gitea answered with a state Persona does not know")
	}
	return out, nil
}
