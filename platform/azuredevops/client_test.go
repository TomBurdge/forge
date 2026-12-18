package azuredevops_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/azuredevops"
)

type credential struct {
	mu          sync.Mutex
	tokens      []string
	invalidated []string
}

func (c *credential) Token(context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.tokens[0]
	if len(c.tokens) > 1 {
		c.tokens = c.tokens[1:]
	}
	return t, nil
}

func (c *credential) Invalidate(t string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.invalidated = append(c.invalidated, t)
}

type fake struct {
	status int
	header http.Header
	body   string
}

func newClient(t *testing.T, cred *credential, handler func(*http.Request) fake) *azuredevops.Client {
	t.Helper()
	return newClientWithRate(t, nil, handler, cred)
}

func newClientWithRate(t *testing.T, rate platform.RateObserver, handler func(*http.Request) fake, creds ...*credential) *azuredevops.Client {
	t.Helper()
	cred := &credential{tokens: []string{"p"}}
	if len(creds) > 0 {
		cred = creds[0]
	}
	c, err := azuredevops.NewClient("dev.azure.com", cred, platform.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		f := handler(r)
		h := f.header
		if h == nil {
			h = make(http.Header)
		}
		return &http.Response{StatusCode: f.status, Status: http.StatusText(f.status), Header: h, Body: io.NopCloser(strings.NewReader(f.body)), Request: r}, nil
	}), rate)
	require.NoError(t, err)
	return c
}

const repoJSON = `{"id":"05fb47b8-fcd5-419c-9a5a-12c645fbe387","name":"widgets","defaultBranch":"refs/heads/main","isDisabled":false,"project":{"id":"7dafe3e6-d3db-489f-8a09-4967df8053fb","name":"Example Project","visibility":"private"},"remoteUrl":"https://example-org@dev.azure.com/example-org/Example%20Project/_git/widgets","webUrl":"https://dev.azure.com/example-org/Example%20Project/_git/widgets"}`

var ref = platform.RepoRef{Platform: platform.KindAzureDevOps, Host: "dev.azure.com", Owner: "example-org/Example Project", Name: "widgets"}

func TestNewClientRejectsOtherHosts(t *testing.T) {
	rt := platform.RoundTripFunc(func(*http.Request) (*http.Response, error) { return nil, nil })
	_, err := azuredevops.NewClient("example.com", &credential{tokens: []string{"x"}}, rt, nil)
	require.ErrorIs(t, err, platform.ErrInvalidArgument)
	_, err = azuredevops.NewClient("dev.azure.com", &credential{tokens: []string{"x"}}, nil, nil)
	require.ErrorIs(t, err, platform.ErrInvalidArgument)
}

func TestBearerForJWTAndBasicForPAT(t *testing.T) {
	var got *http.Request
	h := func(r *http.Request) fake { got = r; return fake{status: 200, body: repoJSON} }
	_, err := newClient(t, &credential{tokens: []string{"eyJ.a.b"}}, h).GetRepository(t.Context(), ref)
	require.NoError(t, err)
	assert.Equal(t, "Bearer eyJ.a.b", got.Header.Get("Authorization"))
	_, err = newClient(t, &credential{tokens: []string{"examplepat"}}, h).GetRepository(t.Context(), ref)
	require.NoError(t, err)
	user, pass, ok := got.BasicAuth()
	assert.True(t, ok)
	assert.Empty(t, user)
	assert.Equal(t, "examplepat", pass)
}

func TestEveryRequestSuppressesSignInRedirect(t *testing.T) {
	c := newClient(t, &credential{tokens: []string{"p"}}, func(r *http.Request) fake {
		assert.Equal(t, "Suppress", r.Header.Get("X-TFS-FedAuthRedirect"))
		return fake{status: 200, body: `{"value":[]}`}
	})
	_, err := c.GetRepository(t.Context(), ref)
	require.Error(t, err) // body has no repository identity; the header check ran
	_, err = c.ListRepositories(t.Context(), ref.Owner, platform.RepositoryListOptions{})
	require.NoError(t, err)
}

func TestRedirectIsPermissionDenied(t *testing.T) {
	n := 0
	c := newClient(t, &credential{tokens: []string{"p"}}, func(*http.Request) fake {
		n++
		return fake{status: 302, header: http.Header{"Location": {"https://spsprod.example/_signin"}}, body: "<html>sign in</html>"}
	})
	_, err := c.GetRepository(t.Context(), ref)
	require.ErrorIs(t, err, platform.ErrPermissionDenied)
	assert.Equal(t, 1, n)
}

func TestUnauthorizedRetriesOnceWithFreshToken(t *testing.T) {
	cred := &credential{tokens: []string{"old", "new"}}
	var auth []string
	c := newClient(t, cred, func(r *http.Request) fake {
		if strings.HasSuffix(r.URL.Path, "/policy/configurations") {
			return fake{status: 200, body: `{"value":[]}`}
		}
		_, p, _ := r.BasicAuth()
		auth = append(auth, p)
		if len(auth) == 1 {
			return fake{status: 401, body: `{"message":"expired"}`}
		}
		return fake{status: 200, body: repoJSON}
	})
	_, err := c.GetRepository(t.Context(), ref)
	require.NoError(t, err)
	assert.Equal(t, []string{"old", "new"}, auth)
	assert.Equal(t, []string{"old"}, cred.invalidated)
}

func TestErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   error
	}{
		{400, `{}`, platform.ErrInvalidArgument},
		{403, `{}`, platform.ErrPermissionDenied},
		{404, `{}`, platform.ErrNotFound},
		{409, `{"typeKey":"GitPullRequestStaleException","message":"stale"}`, platform.ErrStaleState},
		{409, `{"typeKey":"Other"}`, &platform.Error{Code: platform.ErrCodeConflict}},
		{429, `{}`, platform.ErrRateLimited},
	} {
		c := newClient(t, &credential{tokens: []string{"p"}}, func(*http.Request) fake { return fake{status: tc.status, body: tc.body} })
		_, err := c.GetRepository(t.Context(), ref)
		require.ErrorIs(t, err, tc.want, tc.status)
	}
	c := newClient(t, &credential{tokens: []string{"p"}}, func(*http.Request) fake { return fake{status: 404, body: `{"message":"no such repo"}`} })
	_, err := c.GetRepository(t.Context(), ref)
	assert.ErrorContains(t, err, "no such repo")
}

func TestGetRepositoryNormalizes(t *testing.T) {
	c := newClient(t, &credential{tokens: []string{"p"}}, func(r *http.Request) fake {
		if strings.HasSuffix(r.URL.Path, "/policy/configurations") {
			return fake{status: 200, body: `{"value":[]}`}
		}
		assert.Equal(t, "dev.azure.com", r.URL.Host)
		assert.Equal(t, "/example-org/Example%20Project/_apis/git/repositories/widgets", r.URL.EscapedPath())
		assert.Equal(t, "7.1", r.URL.Query().Get("api-version"))
		return fake{status: 200, body: repoJSON}
	})
	repo, err := c.GetRepository(t.Context(), ref)
	require.NoError(t, err)
	assert.Equal(t, platform.RepositoryUUIDKey(uuid.MustParse("05fb47b8-fcd5-419c-9a5a-12c645fbe387")), repo.Ref.Key)
	assert.Equal(t, "example-org/Example Project", repo.Ref.Owner)
	assert.Equal(t, "widgets", repo.Ref.Name)
	assert.Equal(t, "main", repo.DefaultBranch)
	require.NotNil(t, repo.Private)
	assert.True(t, *repo.Private)
	assert.Equal(t, "https://dev.azure.com/example-org/Example%20Project/_git/widgets", repo.CloneURL)

	moved := ref
	moved.Key = platform.RepositoryUUIDKey(uuid.MustParse("11111111-1111-4111-8111-111111111111"))
	_, err = c.GetRepository(t.Context(), moved)
	require.ErrorIs(t, err, platform.ErrProviderContract)
}

func TestListRepositoriesSkipsDisabled(t *testing.T) {
	disabled := strings.Replace(repoJSON, `"isDisabled":false`, `"isDisabled":true`, 1)
	c := newClient(t, &credential{tokens: []string{"p"}}, func(r *http.Request) fake {
		assert.Equal(t, "/example-org/Example%20Project/_apis/git/repositories", r.URL.EscapedPath())
		return fake{status: 200, body: `{"count":2,"value":[` + repoJSON + `,` + disabled + `]}`}
	})
	repos, err := c.ListRepositories(t.Context(), ref.Owner, platform.RepositoryListOptions{})
	require.NoError(t, err)
	assert.Len(t, repos, 1)
}
