package azuredevops_test

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

const prRepo = `"repository":{"id":"05fb47b8-fcd5-419c-9a5a-12c645fbe387","name":"widgets","remoteUrl":"https://example-org@dev.azure.com/example-org/Example%20Project/_git/widgets","webUrl":"https://dev.azure.com/example-org/Example%20Project/_git/widgets","project":{"id":"7dafe3e6-d3db-489f-8a09-4967df8053fb","name":"Example Project"}}`

func prJSON(id, votes string) string {
	return `{"pullRequestId":` + id + `,"title":"Add widget","description":"body","status":"active","isDraft":true,"mergeStatus":"succeeded",
	"createdBy":{"uniqueName":"ada@example.com","displayName":"Ada"},"creationDate":"2026-01-02T03:04:05Z",
	"sourceRefName":"refs/heads/feature/x","targetRefName":"refs/heads/main",
	"lastMergeSourceCommit":{"commitId":"aaa"},"lastMergeTargetCommit":{"commitId":"bbb"},
	"reviewers":[` + votes + `],` + prRepo + `}`
}

func reviewers(votes ...string) string {
	var out []string
	for i, v := range votes {
		out = append(out, `{"uniqueName":"r`+strconv.Itoa(i)+`@example.com","vote":`+v+`}`)
	}
	return strings.Join(out, ",")
}

// router answers by path suffix; unmatched paths return 404.
func router(routes map[string]fake) func(*http.Request) fake {
	return func(r *http.Request) fake {
		for suffix, f := range routes {
			if strings.HasSuffix(r.URL.Path, suffix) {
				return f
			}
		}
		return fake{status: 404, body: `{"message":"no route ` + r.URL.Path + `"}`}
	}
}

func TestGetMergeRequestNormalizes(t *testing.T) {
	c := newClient(t, &credential{tokens: []string{"p"}}, router(map[string]fake{
		"/pullrequests/7": {status: 200, body: prJSON("7", reviewers("10", "0"))},
	}))
	mr, err := c.GetMergeRequest(t.Context(), ref, 7)
	require.NoError(t, err)
	assert.Equal(t, 7, mr.Number)
	assert.Equal(t, int64(7), mr.PlatformID)
	assert.Equal(t, "open", mr.State)
	assert.Equal(t, "APPROVED", mr.ReviewDecision)
	assert.True(t, mr.IsDraft)
	assert.Equal(t, "clean", mr.MergeableState)
	assert.Equal(t, "aaa", mr.HeadSHA)
	assert.Equal(t, "bbb", mr.BaseSHA)
	assert.Equal(t, "feature/x", mr.HeadBranch)
	assert.Equal(t, "main", mr.BaseBranch)
	assert.Equal(t, "ada@example.com", mr.Author)
	assert.Equal(t, "Ada", mr.AuthorDisplayName)
	assert.Equal(t, []string{"r0@example.com", "r1@example.com"}, mr.RequestedReviewers)
	assert.Equal(t, "https://dev.azure.com/example-org/Example%20Project/_git/widgets", mr.HeadRepoCloneURL)
	assert.Equal(t, "https://dev.azure.com/example-org/Example%20Project/_git/widgets/pullrequest/7", mr.URL)
}

func TestMergeRequestStates(t *testing.T) {
	merged := strings.Replace(prJSON("8", ""), `"status":"active"`, `"status":"completed","closedDate":"2026-01-03T00:00:00Z","closedBy":{"uniqueName":"bob@example.com"},"lastMergeCommit":{"commitId":"ccc"}`, 1)
	merged = strings.Replace(merged, `"succeeded"`, `"conflicts"`, 1)
	c := newClient(t, &credential{tokens: []string{"p"}}, router(map[string]fake{"/pullrequests/8": {status: 200, body: merged}}))
	mr, err := c.GetMergeRequest(t.Context(), ref, 8)
	require.NoError(t, err)
	assert.Equal(t, "merged", mr.State)
	assert.Equal(t, "ccc", mr.MergeCommitSHA)
	assert.Equal(t, "dirty", mr.MergeableState)
	assert.Equal(t, "bob@example.com", mr.MergedBy)
	require.NotNil(t, mr.MergedAt)
	assert.Empty(t, mr.RequestedReviewers)
	assert.NotNil(t, mr.RequestedReviewers)
}

func TestReviewDecisionWaitingForAuthorWins(t *testing.T) {
	c := newClient(t, &credential{tokens: []string{"p"}}, router(map[string]fake{
		"/pullrequests/7": {status: 200, body: prJSON("7", reviewers("10", "-5"))},
	}))
	mr, err := c.GetMergeRequest(t.Context(), ref, 7)
	require.NoError(t, err)
	assert.Equal(t, "CHANGES_REQUESTED", mr.ReviewDecision)
}

func TestListOpenMergeRequestsPages(t *testing.T) {
	page := func(from, n int) string {
		var rows []string
		for i := range n {
			rows = append(rows, prJSON(strconv.Itoa(from+i), ""))
		}
		return `{"value":[` + strings.Join(rows, ",") + `]}`
	}
	fail := false
	c := newClient(t, &credential{tokens: []string{"p"}}, func(r *http.Request) fake {
		if strings.HasSuffix(r.URL.Path, "/pullrequests") {
			assert.Equal(t, "active", r.URL.Query().Get("searchCriteria.status"))
			if r.URL.Query().Get("$skip") == "0" {
				return fake{status: 200, body: page(1, 100)}
			}
			if fail {
				return fake{status: 500, body: `{"message":"down"}`}
			}
			return fake{status: 200, body: page(101, 2)}
		}
		return fake{status: 200, body: `{"value":[]}`}
	})
	mrs, err := c.ListOpenMergeRequests(t.Context(), ref)
	require.NoError(t, err)
	assert.Len(t, mrs, 102)
	fail = true
	_, err = c.ListOpenMergeRequests(t.Context(), ref)
	require.Error(t, err)
}

func TestListMergeRequestEventsSkipsSystemAndDeleted(t *testing.T) {
	c := newClient(t, &credential{tokens: []string{"p"}}, router(map[string]fake{"/pullRequests/7/threads": {status: 200, body: `{"value":[
	 {"id":408,"comments":[
	   {"id":1,"commentType":"text","content":"hello","author":{"uniqueName":"ada@example.com"},"publishedDate":"2026-01-02T03:04:05Z"},
	   {"id":2,"commentType":"text","isDeleted":true,"content":"gone","author":{"uniqueName":"ada@example.com"}},
	   {"id":3,"commentType":"system","content":"updated","author":{"uniqueName":"ada@example.com"}}]},
	 {"id":409,"isDeleted":true,"comments":[{"id":1,"commentType":"text","content":"deleted thread"}]},
	 {"id":410,"comments":[{"id":1,"commentType":"text","content":"reply","author":{"uniqueName":"bob@example.com"},"publishedDate":"2026-01-02T03:04:06Z"}]}]}`}}))
	events, err := c.ListMergeRequestEvents(t.Context(), ref, 7)
	require.NoError(t, err)
	require.Len(t, events, 2)
	assert.Equal(t, "issue_comment", events[0].EventType)
	assert.Equal(t, "408", events[0].ThreadID)
	assert.Equal(t, "hello", events[0].Body)
	assert.Equal(t, "ada@example.com", events[0].Author)
	assert.Equal(t, int64(1)<<32|408, events[0].PlatformID)
	assert.Equal(t, int64(1)<<32|410, events[1].PlatformID)
	assert.NotEqual(t, events[0].DedupeKey, events[1].DedupeKey)
	assert.Equal(t, 7, events[0].MergeRequestNumber)
}

const connectionJSON = `{"authenticatedUser":{"id":"11111111-1111-4111-8111-111111111111","properties":{"Account":{"$type":"System.String","$value":"ada@example.com"}}}}`

func TestAuthenticatedUserFromConnectionData(t *testing.T) {
	n := 0
	c := newClient(t, &credential{tokens: []string{"p"}}, func(r *http.Request) fake {
		n++
		assert.Equal(t, "/example-org/_apis/connectionData", r.URL.Path)
		assert.NotContains(t, r.URL.RawQuery, "api-version")
		return fake{status: 200, body: connectionJSON}
	})
	user, err := c.AuthenticatedUser(t.Context(), ref)
	require.NoError(t, err)
	assert.Equal(t, "ada@example.com", user)
	assert.Equal(t, 1, n)
}

func TestListCIChecksCommitStatuses(t *testing.T) {
	// Only the commit's statuses: any other request is unrouted and fails.
	c := newClient(t, &credential{tokens: []string{"p"}}, router(map[string]fake{
		"/commits/aaa/statuses": {status: 200, body: `{"value":[
	 {"id":1,"state":"succeeded","description":"ok","context":{"name":"lint","genre":"ci"},"targetUrl":"https://ci.example.com/1","creationDate":"2026-01-02T03:04:05Z"},
	 {"id":2,"state":"failed","context":{"name":"test"}},
	 {"id":3,"state":"pending","context":{"name":"deploy"}}]}`},
	}))
	checks, err := c.ListCIChecks(t.Context(), ref, "aaa")
	require.NoError(t, err)
	require.Len(t, checks, 3)
	assert.Equal(t, "ci/lint", checks[0].Name)
	assert.Equal(t, "completed", checks[0].Status)
	assert.Equal(t, "success", checks[0].Conclusion)
	assert.Equal(t, "failure", checks[1].Conclusion)
	assert.Equal(t, "in_progress", checks[2].Status)
	assert.Equal(t, ref, checks[0].Repo)
}

// sharedHeadCI serves PRs 7 and 8, both with source head aaa, whose Build
// validations disagree: PR 7's is rejected and PR 8's is approved.
func sharedHeadCI(t *testing.T, policyURLs *[]string) func(*http.Request) fake {
	t.Helper()
	return func(r *http.Request) fake {
		switch {
		case strings.HasSuffix(r.URL.Path, "/statuses") && strings.Contains(r.URL.Path, "/commits/"):
			return fake{status: 200, body: `{"value":[{"id":1,"state":"succeeded","context":{"name":"lint"}}]}`}
		case strings.HasSuffix(r.URL.Path, "/pullRequests/7"):
			return fake{status: 200, body: prJSON("7", "")}
		case strings.HasSuffix(r.URL.Path, "/pullRequests/8"):
			return fake{status: 200, body: prJSON("8", "")}
		case strings.HasSuffix(r.URL.Path, "/pullRequests/7/statuses"):
			return fake{status: 200, body: `{"value":[
			 {"id":10,"state":"pending","context":{"name":"scan","genre":"sec"}},
			 {"id":11,"state":"succeeded","context":{"name":"scan","genre":"sec"}}]}`}
		case strings.HasSuffix(r.URL.Path, "/pullRequests/8/statuses"):
			return fake{status: 200, body: `{"value":[]}`}
		case strings.HasSuffix(r.URL.Path, "/policy/evaluations"):
			*policyURLs = append(*policyURLs, r.URL.String())
			if strings.HasSuffix(r.URL.Query().Get("artifactId"), "/8") {
				return fake{status: 200, body: `{"value":[{"evaluationId":"e8","status":"approved","configuration":{"isBlocking":true,"type":{"id":"0609b952-1397-4640-95ec-e00a01b2c241"},"settings":{"displayName":"CI build"}}}]}`}
			}
			return fake{status: 200, body: `{"value":[
			 {"evaluationId":"e1","status":"rejected","configuration":{"isBlocking":true,"type":{"id":"0609b952-1397-4640-95ec-e00a01b2c241","displayName":"Build"},"settings":{"displayName":"CI build"}}},
			 {"evaluationId":"e2","status":"broken","configuration":{"isBlocking":false,"type":{"id":"0609b952-1397-4640-95ec-e00a01b2c241","displayName":"Build"}}},
			 {"evaluationId":"e3","status":"rejected","configuration":{"isBlocking":true,"type":{"id":"fa4e907d-c16b-4a4c-9dfa-4906e5d171dd","displayName":"Minimum number of reviewers"}}}]}`}
		}
		assert.Fail(t, "unexpected request", r.URL.Path)
		return fake{status: 404, body: `{}`}
	}
}

func TestListMergeRequestCIChecksKeepsEachPullRequestsOwnChecks(t *testing.T) {
	var policyURLs []string
	c := newClient(t, &credential{tokens: []string{"p"}}, sharedHeadCI(t, &policyURLs))

	checks, err := c.ListMergeRequestCIChecks(t.Context(), ref, 7, "aaa")
	require.NoError(t, err)
	require.Len(t, checks, 4, "commit status, deduplicated PR status, two Build policies; non-Build policy ignored")
	assert.Equal(t, "lint", checks[0].Name)
	assert.Equal(t, "sec/scan", checks[1].Name)
	assert.Equal(t, "success", checks[1].Conclusion)
	assert.Equal(t, "CI build", checks[2].Name)
	assert.Equal(t, "failure", checks[2].Conclusion)
	assert.True(t, checks[2].Required)
	assert.Equal(t, "failure", checks[3].Conclusion, "broken counts as failure")
	assert.False(t, checks[3].Required)
	require.Len(t, policyURLs, 1)
	assert.Contains(t, policyURLs[0], "artifactId=vstfs%3A%2F%2F%2FCodeReview%2FCodeReviewId%2F7dafe3e6-d3db-489f-8a09-4967df8053fb%2F7")
	assert.Contains(t, policyURLs[0], "api-version=7.1-preview.1")

	// PR 8 shares the head but sees only its own passing build.
	checks, err = c.ListMergeRequestCIChecks(t.Context(), ref, 8, "aaa")
	require.NoError(t, err)
	require.Len(t, checks, 2)
	assert.Equal(t, "lint", checks[0].Name)
	assert.Equal(t, "CI build", checks[1].Name)
	assert.Equal(t, "success", checks[1].Conclusion)
}

func TestListMergeRequestCIChecksHeadMismatchReturnsCommitStatusesOnly(t *testing.T) {
	var policyURLs []string
	c := newClient(t, &credential{tokens: []string{"p"}}, sharedHeadCI(t, &policyURLs))
	checks, err := c.ListMergeRequestCIChecks(t.Context(), ref, 7, "bbb")
	require.NoError(t, err)
	require.Len(t, checks, 1)
	assert.Equal(t, "lint", checks[0].Name)
	assert.Empty(t, policyURLs)
}

func TestReadsLeaveCIStatusEmpty(t *testing.T) {
	c := newClient(t, &credential{tokens: []string{"p"}}, router(map[string]fake{
		"/pullrequests/7":         {status: 200, body: prJSON("7", "")},
		"/pullRequests/7/threads": {status: 200, body: `{"value":[]}`},
	}))
	mr, err := c.GetMergeRequest(t.Context(), ref, 7)
	require.NoError(t, err)
	assert.Empty(t, mr.CIStatus)
}

func TestActivityFromThreads(t *testing.T) {
	routes := map[string]fake{
		"/pullrequests/7":         {status: 200, body: prJSON("7", "")},
		"/pullRequests/7/threads": {status: 200, body: `{"value":[{"id":1,"lastUpdatedDate":"2026-03-04T05:06:07Z","comments":[]},{"id":2,"lastUpdatedDate":"2026-02-01T00:00:00Z","comments":[]}]}`},
	}
	c := newClient(t, &credential{tokens: []string{"p"}}, router(routes))
	mr, err := c.GetMergeRequest(t.Context(), ref, 7)
	require.NoError(t, err)
	want := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	assert.Equal(t, want, mr.UpdatedAt)
	assert.Equal(t, want, mr.LastActivityAt)

	routes["/pullRequests/7/threads"] = fake{status: 500, body: `{"message":"down"}`}
	mr, err = c.GetMergeRequest(t.Context(), ref, 7)
	require.NoError(t, err)
	assert.Equal(t, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), mr.UpdatedAt, "falls back to creationDate")
}

func TestListFetchesFullDescriptionOnlyWhenTruncated(t *testing.T) {
	long := strings.Repeat("x", 400)
	full := long + " and the rest"
	// 199 emoji (2 UTF-16 units each) + 2 letters = 400 units but only 201 runes.
	emoji := strings.Repeat("\U0001F600", 199) + "ab"
	listBody := strings.Replace(prJSON("1", ""), `"description":"body"`, `"description":"`+long+`"`, 1) + "," + prJSON("2", "") + "," +
		strings.Replace(prJSON("3", ""), `"description":"body"`, `"description":"`+emoji+`"`, 1)
	var singles []string
	c := newClient(t, &credential{tokens: []string{"p"}}, func(r *http.Request) fake {
		switch {
		case strings.HasSuffix(r.URL.Path, "/pullrequests"):
			return fake{status: 200, body: `{"value":[` + listBody + `]}`}
		case strings.HasSuffix(r.URL.Path, "/pullrequests/1"):
			singles = append(singles, r.URL.Path)
			return fake{status: 200, body: strings.Replace(prJSON("1", ""), `"description":"body"`, `"description":"`+full+`"`, 1)}
		case strings.HasSuffix(r.URL.Path, "/pullrequests/3"):
			singles = append(singles, r.URL.Path)
			return fake{status: 200, body: strings.Replace(prJSON("3", ""), `"description":"body"`, `"description":"`+emoji+`FULL"`, 1)}
		case strings.HasSuffix(r.URL.Path, "/threads"):
			return fake{status: 200, body: `{"value":[]}`}
		}
		return fake{status: 404, body: `{}`}
	})
	mrs, err := c.ListOpenMergeRequests(t.Context(), ref)
	require.NoError(t, err)
	require.Len(t, mrs, 3)
	assert.Equal(t, emoji+"FULL", mrs[2].Body, "truncation counts UTF-16 units")
	assert.Equal(t, full, mrs[0].Body)
	assert.Equal(t, "body", mrs[1].Body)
	assert.Len(t, singles, 2)
}

func TestAbandonedIsClosed(t *testing.T) {
	body := strings.Replace(prJSON("5", ""), `"status":"active"`, `"status":"abandoned","closedDate":"2026-01-03T00:00:00Z"`, 1)
	c := newClient(t, &credential{tokens: []string{"p"}}, router(map[string]fake{"/pullrequests/5": {status: 200, body: body}, "/threads": {status: 200, body: `{"value":[]}`}}))
	mr, err := c.GetMergeRequest(t.Context(), ref, 5)
	require.NoError(t, err)
	assert.Equal(t, "closed", mr.State)
	require.NotNil(t, mr.ClosedAt)
	assert.Nil(t, mr.MergedAt)
}

func TestListStopsOnCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	c := newClient(t, &credential{tokens: []string{"p"}}, func(r *http.Request) fake {
		if strings.HasSuffix(r.URL.Path, "/pullrequests") {
			cancel()
			return fake{status: 200, body: `{"value":[` + prJSON("1", "") + `]}`}
		}
		return fake{status: 200, body: `{"value":[]}`}
	})
	_, err := c.ListOpenMergeRequests(ctx, ref)
	require.ErrorIs(t, err, context.Canceled)
}

func TestServerErrorCarriesProviderAndMessage(t *testing.T) {
	c := newClient(t, &credential{tokens: []string{"p"}}, func(*http.Request) fake { return fake{status: 503, body: `{"message":"try later"}`} })
	_, err := c.GetRepository(t.Context(), ref)
	var perr *platform.Error
	require.ErrorAs(t, err, &perr)
	assert.Equal(t, platform.KindAzureDevOps, perr.Provider)
	assert.Equal(t, "dev.azure.com", perr.PlatformHost)
	assert.ErrorContains(t, err, "try later")
}
