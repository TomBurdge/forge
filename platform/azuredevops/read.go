package azuredevops

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"uuid"

	"go.kenn.io/forge/platform"
)

type repository struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	DefaultBranch string `json:"defaultBranch"`
	IsDisabled    bool   `json:"isDisabled"`
	RemoteURL     string `json:"remoteUrl"`
	WebURL        string `json:"webUrl"`
	Project       struct {
		Name       string `json:"name"`
		Visibility string `json:"visibility"`
	} `json:"project"`
}

func (r repository) normalize(host, org string) (platform.Repository, error) {
	id, err := uuid.Parse(r.ID)
	if err != nil || r.Name == "" || r.Project.Name == "" {
		return platform.Repository{}, platform.ProviderContract(platform.KindAzureDevOps, host, "repository", errors.New("missing repository identity"))
	}
	owner := org + "/" + r.Project.Name
	branch := strings.TrimPrefix(r.DefaultBranch, "refs/heads/")
	clone := ""
	if u, err := url.Parse(r.RemoteURL); err == nil {
		u.User = nil
		clone = u.String()
	}
	var private *bool
	switch r.Project.Visibility {
	case "private":
		private = new(true)
	case "public":
		private = new(false)
	}
	ref := platform.RepoRef{Platform: platform.KindAzureDevOps, Host: host, Owner: owner, Name: r.Name, RepoPath: owner + "/" + r.Name, Key: platform.RepositoryUUIDKey(id), WebURL: r.WebURL, CloneURL: clone, DefaultBranch: branch}
	return platform.Repository{Ref: ref, Private: private, Archived: r.IsDisabled, DefaultBranch: branch, WebURL: r.WebURL, CloneURL: clone, Features: platform.RepositoryFeatures{IssuesEnabled: new(false), MergeRequestsEnabled: new(true)}}, nil
}

func (c *Client) GetRepository(ctx context.Context, ref platform.RepoRef) (platform.Repository, error) {
	u, err := c.repoURL(ref)
	if err != nil {
		return platform.Repository{}, err
	}
	row, err := request[repository](ctx, c, http.MethodGet, u, nil)
	if err != nil {
		return platform.Repository{}, err
	}
	org, _, _ := strings.Cut(ref.Owner, "/")
	repo, err := row.normalize(c.host, org)
	if err != nil {
		return repo, err
	}
	if want, ok := ref.Key.UUID(); ok {
		if got, _ := repo.Ref.Key.UUID(); got != want {
			return platform.Repository{}, platform.ProviderContract(c.Platform(), c.host, "repository identity", errors.New("repository identity changed"))
		}
	}
	if repo.DefaultBranch != "" {
		repo.MergeSettings = c.mergeSettings(ctx, ref, row.ID, repo.DefaultBranch)
	}
	return repo, nil
}

// mergeStrategyPolicyTypeID is Azure's "Require a merge strategy" (Limit merge
// types) branch policy type, as used by the az devops extension.
const mergeStrategyPolicyTypeID = "fa4e907d-c16b-4a4c-9dfa-4916e5d171ab"

// mergeSettings reads the merge types the default branch's policies allow.
// Every applicable policy is enforced, so the allowed set is their
// intersection; no policy allows all. A failed read returns nil: the settings
// are optional and Azure enforces the policy on merge anyway.
func (c *Client) mergeSettings(ctx context.Context, ref platform.RepoRef, repoID, branch string) *platform.RepositoryMergeSettings {
	project, err := c.projectURL(ref)
	if err != nil {
		return nil
	}
	q := url.Values{"repositoryId": {repoID}, "refName": {"refs/heads/" + branch}, "policyType": {mergeStrategyPolicyTypeID}}
	// shortcut: reads the first page only; filtered by type it holds every
	// merge-types policy a branch can have, follow continuationToken if not.
	rows, err := request[listPage[struct {
		IsEnabled bool `json:"isEnabled"`
		IsDeleted bool `json:"isDeleted"`
		Type      struct {
			ID string `json:"id"`
		} `json:"type"`
		Settings struct {
			AllowNoFastForward bool `json:"allowNoFastForward"`
			AllowSquash        bool `json:"allowSquash"`
			AllowRebase        bool `json:"allowRebase"`
		} `json:"settings"`
	}]](ctx, c, http.MethodGet, project+"/git/policy/configurations?"+q.Encode(), nil)
	if err != nil {
		return nil
	}
	all := platform.RepositoryMergeSettings{AllowMergeCommit: true, AllowSquashMerge: true, AllowRebaseMerge: true}
	s := all
	for _, p := range rows.Value {
		if !p.IsEnabled || p.IsDeleted || p.Type.ID != mergeStrategyPolicyTypeID {
			continue
		}
		s.AllowMergeCommit = s.AllowMergeCommit && p.Settings.AllowNoFastForward
		s.AllowSquashMerge = s.AllowSquashMerge && p.Settings.AllowSquash
		s.AllowRebaseMerge = s.AllowRebaseMerge && p.Settings.AllowRebase
	}
	// Policies that allow none of Forge's methods (legacy useSquashMerge, or
	// semi-linear only) report no restriction; Azure enforces them on
	// completion. Not nil: nil keeps the previously stored settings.
	if !s.AllowMergeCommit && !s.AllowSquashMerge && !s.AllowRebaseMerge {
		return &all
	}
	return &s
}

// ListRepositories lists one project's repositories; owner is "org/project".
// Azure returns the list unpaged, so Offset and Limit apply locally.
func (c *Client) ListRepositories(ctx context.Context, owner string, opts platform.RepositoryListOptions) ([]platform.Repository, error) {
	if opts.Offset < 0 || opts.Limit < 0 {
		return nil, &platform.Error{Code: platform.ErrCodeInvalidArgument}
	}
	u, err := c.projectURL(platform.RepoRef{Platform: c.Platform(), Host: c.host, Owner: owner})
	if err != nil {
		return nil, err
	}
	list, err := request[listPage[repository]](ctx, c, http.MethodGet, u+"/git/repositories", nil)
	if err != nil {
		return nil, err
	}
	org, _, _ := strings.Cut(owner, "/")
	repos := []platform.Repository{}
	for _, r := range list.Value {
		if r.IsDisabled {
			continue
		}
		v, err := r.normalize(c.host, org)
		if err != nil {
			return nil, err
		}
		repos = append(repos, v)
	}
	if opts.Offset >= len(repos) {
		return []platform.Repository{}, nil
	}
	repos = repos[opts.Offset:]
	if opts.Limit > 0 && len(repos) > opts.Limit {
		repos = repos[:opts.Limit]
	}
	return repos, nil
}

// activity is the newest of creation, closing, and any thread update: Azure
// PRs have no updated timestamp, but pushes, votes, and comments all write
// threads. A failed threads read falls back to creation/closing and warns
// once per call (warned); the next cycle self-heals.
func (c *Client) activity(ctx context.Context, prURL string, p pullRequest, warned *bool) (time.Time, error) {
	latest := p.Created
	if p.Closed.After(latest) {
		latest = p.Closed
	}
	threads, err := request[listPage[thread]](ctx, c, http.MethodGet, prURL+"/threads", nil)
	if err != nil {
		if ctx.Err() != nil {
			return latest, ctx.Err()
		}
		if !*warned {
			*warned = true
			slog.Warn("azure devops: read pull request threads for activity", "pr", p.ID, "err", err)
		}
		return latest, nil
	}
	for _, t := range threads.Value {
		if t.LastUpdated.After(latest) {
			latest = t.LastUpdated
		}
	}
	return latest, nil
}

func (c *Client) mergeRequest(ctx context.Context, ref platform.RepoRef, prURL string, p pullRequest, warned *bool) (platform.MergeRequest, error) {
	mr := p.normalize(ref)
	at, err := c.activity(ctx, prURL, p, warned)
	if err != nil {
		return mr, err
	}
	mr.UpdatedAt, mr.LastActivityAt = at.UTC(), at.UTC()
	return mr, nil
}

func (c *Client) GetMergeRequest(ctx context.Context, ref platform.RepoRef, number int) (platform.MergeRequest, error) {
	u, err := c.repoURL(ref)
	if err != nil {
		return platform.MergeRequest{}, err
	}
	p, err := request[pullRequest](ctx, c, http.MethodGet, u+"/pullrequests/"+strconv.Itoa(number), nil)
	if err != nil {
		return platform.MergeRequest{}, err
	}
	return c.mergeRequest(ctx, ref, u+"/pullRequests/"+strconv.Itoa(number), p, new(bool))
}

// utf16Len counts UTF-16 code units, which is what the .NET service truncates by (unverified).
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// listDescriptionLimit is where Azure truncates descriptions in list results.
const listDescriptionLimit = 400

func (c *Client) ListOpenMergeRequests(ctx context.Context, ref platform.RepoRef) ([]platform.MergeRequest, error) {
	u, err := c.repoURL(ref)
	if err != nil {
		return nil, err
	}
	rows, err := pages[pullRequest](ctx, c, u+"/pullrequests?searchCriteria.status=active")
	if err != nil {
		return nil, err
	}
	mrs := make([]platform.MergeRequest, 0, len(rows))
	warned := false
	for _, p := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if utf16Len(p.Description) >= listDescriptionLimit {
			full, err := request[pullRequest](ctx, c, http.MethodGet, u+"/pullrequests/"+strconv.Itoa(p.ID), nil)
			if err != nil {
				return nil, err
			}
			p.Description = full.Description
		}
		mr, err := c.mergeRequest(ctx, ref, u+"/pullRequests/"+strconv.Itoa(p.ID), p, &warned)
		if err != nil {
			return nil, err
		}
		mrs = append(mrs, mr)
	}
	return mrs, nil
}

// webURL is the repository's web page, built from a validated ref.
func webURL(ref platform.RepoRef) string {
	org, project, _ := strings.Cut(ref.Owner, "/")
	return "https://" + ref.Host + "/" + url.PathEscape(org) + "/" + url.PathEscape(project) + "/_git/" + url.PathEscape(ref.Name)
}

func (c *Client) ListMergeRequestEvents(ctx context.Context, ref platform.RepoRef, number int) ([]platform.MergeRequestEvent, error) {
	u, err := c.repoURL(ref)
	if err != nil {
		return nil, err
	}
	threads, err := request[listPage[thread]](ctx, c, http.MethodGet, u+"/pullRequests/"+strconv.Itoa(number)+"/threads", nil)
	if err != nil {
		return nil, err
	}
	web := webURL(ref)
	events := []platform.MergeRequestEvent{}
	for _, t := range threads.Value {
		// Inline threads are review comments (ListMergeRequestReviewThreads).
		if _, inline := t.inlineRange(); t.IsDeleted || inline {
			continue
		}
		for _, cm := range t.Comments {
			if cm.IsDeleted || cm.CommentType != "text" {
				continue
			}
			ev, err := c.normalizeEvent(ref, web, number, t, cm)
			if err != nil {
				return nil, err
			}
			events = append(events, ev)
		}
	}
	return events, nil
}

// ListCIChecks returns the commit's own statuses. Azure reports build
// validation and pull request statuses on the pull request, so callers that
// know it use ListMergeRequestCIChecks.
func (c *Client) ListCIChecks(ctx context.Context, ref platform.RepoRef, sha string) ([]platform.CICheck, error) {
	u, err := c.repoURL(ref)
	if err != nil {
		return nil, err
	}
	return c.commitChecks(ctx, ref, u, sha)
}

func (c *Client) commitChecks(ctx context.Context, ref platform.RepoRef, repoURL, sha string) ([]platform.CICheck, error) {
	rows, err := request[listPage[commitStatus]](ctx, c, http.MethodGet, repoURL+"/commits/"+url.PathEscape(sha)+"/statuses?latestOnly=true", nil)
	if err != nil {
		return nil, err
	}
	checks := make([]platform.CICheck, 0, len(rows.Value))
	for _, s := range rows.Value {
		checks = append(checks, s.check(ref))
	}
	return checks, nil
}

// ListMergeRequestCIChecks is the commit's statuses plus the pull request's
// latest status per context and its Build policy evaluations. The pull
// request's checks describe its current source head, so they are added only
// while that head is sha.
func (c *Client) ListMergeRequestCIChecks(ctx context.Context, ref platform.RepoRef, number int, sha string) ([]platform.CICheck, error) {
	u, err := c.repoURL(ref)
	if err != nil {
		return nil, err
	}
	checks, err := c.commitChecks(ctx, ref, u, sha)
	if err != nil {
		return nil, err
	}
	prURL := u + "/pullRequests/" + strconv.Itoa(number)
	p, err := request[pullRequest](ctx, c, http.MethodGet, prURL, nil)
	if err != nil {
		return nil, err
	}
	if p.SourceHead.CommitID != sha {
		return checks, nil
	}
	statuses, err := request[listPage[commitStatus]](ctx, c, http.MethodGet, prURL+"/statuses", nil)
	if err != nil {
		return nil, err
	}
	for _, s := range latestStatuses(statuses.Value) {
		checks = append(checks, s.check(ref))
	}
	project, err := c.projectURL(ref)
	if err != nil {
		return nil, err
	}
	artifact := "vstfs:///CodeReview/CodeReviewId/" + p.Repository.Project.ID + "/" + strconv.Itoa(p.ID)
	evals, err := request[listPage[evaluation]](ctx, c, http.MethodGet, project+"/policy/evaluations?api-version=7.1-preview.1&artifactId="+url.QueryEscape(artifact), nil)
	if err != nil {
		return nil, err
	}
	for _, e := range evals.Value {
		if e.Configuration.Type.ID == buildPolicyTypeID {
			checks = append(checks, e.check(ref))
		}
	}
	return checks, nil
}

type viewer struct{ id, account string }

// connectionData reads the signed-in identity. It is not cached: the token
// source owns credential lifetime and a cache would outlive a credential change.
func (c *Client) connectionData(ctx context.Context, org string) (viewer, error) {
	data, err := send[struct {
		AuthenticatedUser struct {
			ID         string `json:"id"`
			Properties struct {
				Account struct {
					Value string `json:"$value"`
				} `json:"Account"`
			} `json:"properties"`
		} `json:"authenticatedUser"`
	}](ctx, c, http.MethodGet, c.orgURL(org)+"/connectionData", nil, false)
	if err != nil {
		return viewer{}, err
	}
	v := viewer{id: data.AuthenticatedUser.ID, account: data.AuthenticatedUser.Properties.Account.Value}
	if v.id == "" || v.account == "" {
		return viewer{}, platform.ProviderContract(c.Platform(), c.host, "connectionData", errors.New("missing authenticated user"))
	}
	return v, nil
}

// viewerID is the signed-in user's Azure identity id, used to match review votes.
func (c *Client) viewerID(ctx context.Context, org string) (string, error) {
	v, err := c.connectionData(ctx, org)
	return v.id, err
}

func (c *Client) AuthenticatedUser(ctx context.Context, ref platform.RepoRef) (string, error) {
	if err := platform.ValidateCanonicalRepoRef(ref); err != nil {
		return "", err
	}
	if _, err := c.projectURL(ref); err != nil {
		return "", err
	}
	org, _, _ := strings.Cut(ref.Owner, "/")
	v, err := c.connectionData(ctx, org)
	return v.account, err
}

var (
	_ platform.MergeRequestReader        = (*Client)(nil)
	_ platform.AuthenticatedUserResolver = (*Client)(nil)
	_ platform.CIReader                  = (*Client)(nil)
	_ platform.MergeRequestCIReader      = (*Client)(nil)
)
