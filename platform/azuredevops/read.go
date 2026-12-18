package azuredevops

import (
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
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
	return repo, nil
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

func (c *Client) mergeRequest(ctx context.Context, ref platform.RepoRef, prURL string, p pullRequest) platform.MergeRequest {
	mr := p.normalize(ref)
	mr.CIStatus = c.ciStatus(ctx, ref, prURL, p)
	return mr
}

// ciStatus is best effort: a failed CI read leaves the status unknown rather
// than failing the pull request read.
func (c *Client) ciStatus(ctx context.Context, ref platform.RepoRef, prURL string, p pullRequest) string {
	project, err := c.projectURL(ref)
	if err != nil {
		return ""
	}
	statuses, err := request[listPage[commitStatus]](ctx, c, http.MethodGet, prURL+"/statuses", nil)
	if err != nil {
		slog.Warn("azure devops: read pull request statuses", "pr", p.ID, "err", err)
		return ""
	}
	states := make([]string, 0, len(statuses.Value))
	for _, s := range statuses.Value {
		states = append(states, s.State)
	}
	artifact := "vstfs:///CodeReview/CodeReviewId/" + p.Repository.Project.ID + "/" + strconv.Itoa(p.ID)
	evals, err := request[listPage[struct {
		Status        string `json:"status"`
		Configuration struct {
			Type struct {
				DisplayName string `json:"displayName"`
			} `json:"type"`
		} `json:"configuration"`
	}]](ctx, c, http.MethodGet, project+"/policy/evaluations?api-version=7.1-preview.1&artifactId="+url.QueryEscape(artifact), nil)
	if err != nil {
		slog.Warn("azure devops: read policy evaluations", "pr", p.ID, "err", err)
		return ""
	}
	for _, e := range evals.Value {
		if e.Configuration.Type.DisplayName == "Build" {
			states = append(states, e.Status)
		}
	}
	return rollUp(states)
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
	return c.mergeRequest(ctx, ref, u+"/pullRequests/"+strconv.Itoa(number), p), nil
}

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
	for _, p := range rows {
		mrs = append(mrs, c.mergeRequest(ctx, ref, u+"/pullRequests/"+strconv.Itoa(p.ID), p))
	}
	return mrs, nil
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
	org, project, _ := strings.Cut(ref.Owner, "/")
	webURL := "https://" + c.host + "/" + url.PathEscape(org) + "/" + url.PathEscape(project) + "/_git/" + url.PathEscape(ref.Name)
	events := []platform.MergeRequestEvent{}
	for _, t := range threads.Value {
		if t.IsDeleted {
			continue
		}
		for _, cm := range t.Comments {
			if cm.IsDeleted || cm.CommentType != "text" {
				continue
			}
			ev, err := c.normalizeEvent(ref, webURL, number, t, cm)
			if err != nil {
				return nil, err
			}
			events = append(events, ev)
		}
	}
	return events, nil
}

func (c *Client) ListCIChecks(ctx context.Context, ref platform.RepoRef, sha string) ([]platform.CICheck, error) {
	u, err := c.repoURL(ref)
	if err != nil {
		return nil, err
	}
	rows, err := request[listPage[commitStatus]](ctx, c, http.MethodGet, u+"/commits/"+url.PathEscape(sha)+"/statuses?latestOnly=true", nil)
	if err != nil {
		return nil, err
	}
	checks := make([]platform.CICheck, 0, len(rows.Value))
	for _, s := range rows.Value {
		checks = append(checks, s.check(ref))
	}
	return checks, nil
}

type viewerKey struct {
	org   string
	token [sha256.Size]byte
}

type viewer struct{ id, account string }

// connectionData reads the signed-in identity once per org and token, so a
// credential change never serves the previous user's identity.
func (c *Client) connectionData(ctx context.Context, org string) (viewer, error) {
	if c.source == nil {
		return viewer{}, &platform.Error{Code: platform.ErrCodeMissingToken, Provider: c.Platform(), PlatformHost: c.host}
	}
	token, err := c.source.Token(ctx)
	if err != nil {
		return viewer{}, err
	}
	key := viewerKey{org: org, token: sha256.Sum256([]byte(token))}
	c.viewerMu.Lock()
	defer c.viewerMu.Unlock()
	if v, ok := c.viewers[key]; ok {
		return v, nil
	}
	data, err := request[struct {
		AuthenticatedUser struct {
			ID         string `json:"id"`
			Properties struct {
				Account struct {
					Value string `json:"$value"`
				} `json:"Account"`
			} `json:"properties"`
		} `json:"authenticatedUser"`
	}](ctx, c, http.MethodGet, c.orgURL(org)+"/connectionData", nil)
	if err != nil {
		return viewer{}, err
	}
	v := viewer{id: data.AuthenticatedUser.ID, account: data.AuthenticatedUser.Properties.Account.Value}
	if v.id == "" || v.account == "" {
		return viewer{}, platform.ProviderContract(c.Platform(), c.host, "connectionData", errors.New("missing authenticated user"))
	}
	if c.viewers == nil {
		c.viewers = map[viewerKey]viewer{}
	}
	c.viewers[key] = v
	return v, nil
}

// viewerID is the signed-in user's Azure identity id, used to match review votes.
//
//nolint:unused // used by the review actions in a later change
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
)
