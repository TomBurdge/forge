package azuredevops

import (
	"context"
	"errors"
	"net/http"
	"net/url"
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
	u, err := c.repoURL(platform.RepoRef{Platform: c.Platform(), Host: c.host, Owner: owner, Name: "placeholder"})
	if err != nil {
		return nil, err
	}
	list, err := request[listPage[repository]](ctx, c, http.MethodGet, strings.TrimSuffix(u, "/placeholder"), nil)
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
