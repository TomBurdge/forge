package azuredevops

import (
	"context"
	"io"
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

	_, _, err = unpackCommentID(5)
	require.Error(t, err)
	_, err = packCommentID(0, 1)
	require.Error(t, err)
	_, err = packCommentID(1, 1<<31)
	require.Error(t, err)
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
