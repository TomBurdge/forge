package azuredevops

import (
	"context"
	"encoding/json/v2"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

type staticToken string

func (s staticToken) Token(context.Context) (string, error) { return string(s), nil }
func (staticToken) Invalidate(string)                       {}

func TestPackCommentIDRoundTrip(t *testing.T) {
	id, err := packCommentID(408, 1)
	require.NoError(t, err)
	thread, comment, err := unpackCommentID(id)
	require.NoError(t, err)
	assert.Equal(t, int64(408), thread)
	assert.Equal(t, int64(1), comment)

	other, err := packCommentID(409, 1)
	require.NoError(t, err)
	assert.NotEqual(t, id, other)

	// Thread ids are organization-wide; the packed id must stay a JS safe integer.
	big, err := packCommentID(3_000_000, 1)
	require.NoError(t, err)
	assert.Less(t, big, int64(1)<<53)
	thread, comment, err = unpackCommentID(big)
	require.NoError(t, err)
	assert.Equal(t, int64(3_000_000), thread)
	assert.Equal(t, int64(1), comment)
	largest, err := packCommentID(math.MaxInt32, 1<<21-1)
	require.NoError(t, err)
	assert.Less(t, largest, int64(1)<<53)

	_, _, err = unpackCommentID(1<<32 | 1<<31 | 1) // thread half has bit 31 set
	require.Error(t, err)
	_, _, err = unpackCommentID(5) // no comment half
	require.Error(t, err)
	_, _, err = unpackCommentID(1<<53 | 1) // comment half at 2^21
	require.Error(t, err)
	_, err = packCommentID(0, 1)
	require.Error(t, err)
	_, err = packCommentID(1<<31, 1)
	require.Error(t, err)
	_, err = packCommentID(1, 1<<21)
	require.Error(t, err)
}

// A pull request whose embedded repository omits webUrl still links absolutely.
func TestPullRequestURLWithoutRepositoryWebURL(t *testing.T) {
	var p pullRequest
	require.NoError(t, json.Unmarshal([]byte(`{"pullRequestId":7}`), &p))
	r := platform.RepoRef{Platform: platform.KindAzureDevOps, Host: "dev.azure.com", Owner: "example-org/Example Project", Name: "widgets"}
	assert.Equal(t, "https://dev.azure.com/example-org/Example%20Project/_git/widgets/pullrequest/7", p.normalize(r).URL)
	r.WebURL = "https://dev.azure.com/example-org/Example%20Project/_git/widgets-web"
	assert.Equal(t, r.WebURL+"/pullrequest/7", p.normalize(r).URL)
}

func TestPagesStopsOnShortPageAndFailsOnLaterError(t *testing.T) {
	rows := func(n int) string {
		return `{"value":[` + strings.TrimSuffix(strings.Repeat(`1,`, n), ",") + `]}`
	}
	var skips []string
	c, err := NewClient("dev.azure.com", staticToken("p"), platform.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		skip := r.URL.Query().Get("$skip")
		skips = append(skips, skip)
		status, body := 200, rows(100)
		switch skip {
		case "100":
			if strings.Contains(r.URL.Path, "failing") {
				status, body = 500, `{"message":"boom"}`
			}
		case "200":
			body = rows(3)
		}
		return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}), nil)
	require.NoError(t, err)

	got, err := pages[int](t.Context(), c, "https://dev.azure.com/o/_apis/ok?x=1")
	require.NoError(t, err)
	assert.Len(t, got, 203)
	assert.Equal(t, []string{"0", "100", "200"}, skips)

	_, err = pages[int](t.Context(), c, "https://dev.azure.com/o/_apis/failing")
	require.ErrorContains(t, err, "boom")
}

func TestRepoURLRequiresOrgAndProject(t *testing.T) {
	c, err := NewClient("dev.azure.com", staticToken("p"), platform.RoundTripFunc(func(*http.Request) (*http.Response, error) { return nil, nil }), nil)
	require.NoError(t, err)
	_, err = c.repoURL(platform.RepoRef{Platform: platform.KindAzureDevOps, Host: "dev.azure.com", Owner: "example-org/Example Project/extra", Name: "widgets"})
	require.ErrorIs(t, err, platform.ErrInvalidRepoRef)
	u, err := c.projectURL(platform.RepoRef{Platform: platform.KindAzureDevOps, Host: "dev.azure.com", Owner: "example-org/Example Project"})
	require.NoError(t, err)
	assert.Equal(t, "https://dev.azure.com/example-org/Example%20Project/_apis", u)
}

func TestViewerIDReturnsAuthenticatedUserID(t *testing.T) {
	c, err := NewClient("dev.azure.com", staticToken("p"), platform.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `{"authenticatedUser":{"id":"11111111-1111-4111-8111-111111111111","properties":{"Account":{"$value":"ada@example.com"}}}}`
		return &http.Response{StatusCode: http.StatusOK, Status: "OK", Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}), nil)
	require.NoError(t, err)
	id, err := c.viewerID(t.Context(), "example-org")
	require.NoError(t, err)
	assert.Equal(t, "11111111-1111-4111-8111-111111111111", id)
}

func TestForkPullRequestUsesForkRemoteURL(t *testing.T) {
	const target = `"repository":{"remoteUrl":"https://example-org@dev.azure.com/example-org/Example%20Project/_git/widgets","webUrl":"https://dev.azure.com/example-org/Example%20Project/_git/widgets"}`
	var p pullRequest
	require.NoError(t, json.Unmarshal([]byte(`{"pullRequestId":7,`+target+`,"forkSource":{"repository":{"remoteUrl":"https://fork-user@dev.azure.com/example-org/Example%20Project/_git/widgets-fork"}}}`), &p))
	assert.Equal(t, "https://dev.azure.com/example-org/Example%20Project/_git/widgets-fork", p.normalize(platform.RepoRef{}).HeadRepoCloneURL)
	var same pullRequest
	require.NoError(t, json.Unmarshal([]byte(`{"pullRequestId":7,`+target+`}`), &same))
	assert.Equal(t, "https://dev.azure.com/example-org/Example%20Project/_git/widgets", same.normalize(platform.RepoRef{}).HeadRepoCloneURL)
}
