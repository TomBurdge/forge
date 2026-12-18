package azuredevops_test

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/azuredevops"
)

type seen struct {
	method, path string
	body         map[string]any
}

// recorder records each request's method, path, and JSON body, then answers with handle.
func recorder(t *testing.T, handle func(*http.Request) fake) (*azuredevops.Client, *[]seen) {
	t.Helper()
	var calls []seen
	c := newClient(t, &credential{tokens: []string{"p"}}, func(r *http.Request) fake {
		s := seen{method: r.Method, path: r.URL.Path}
		if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
			require.NoError(t, json.Unmarshal(raw, &s.body))
		}
		calls = append(calls, s)
		return handle(r)
	})
	return c, &calls
}

func record(t *testing.T, status int, body string) (*azuredevops.Client, *[]seen) {
	t.Helper()
	return recorder(t, func(r *http.Request) fake {
		if r.Method == http.MethodGet && body != "" {
			return fake{status: 200, body: `{"id":12,"comments":[{"id":1,"content":"root"},{"id":2,"content":"r"}]}`}
		}
		return fake{status: status, body: body}
	})
}

const commentJSON = `{"id":3,"commentType":"text","content":"hi","author":{"uniqueName":"ada@example.com"},"publishedDate":"2026-01-02T03:04:05Z"}`

func TestEditCommentTargetsThread(t *testing.T) {
	c, calls := record(t, 200, commentJSON)
	ev, err := c.EditMergeRequestComment(t.Context(), ref, 7, 3<<32|12, "new")
	require.NoError(t, err)
	got := (*calls)[len(*calls)-1]
	assert.Equal(t, http.MethodPatch, got.method)
	assert.Equal(t, "/example-org/Example Project/_apis/git/repositories/widgets/pullRequests/7/threads/12/comments/3", got.path)
	assert.Equal(t, "new", got.body["content"])
	assert.Equal(t, int64(3<<32|12), ev.PlatformID)
	assert.Equal(t, "12", ev.ThreadID)

	require.NoError(t, c.DeleteMergeRequestComment(t.Context(), ref, 7, 3<<32|12))
	got = (*calls)[len(*calls)-1]
	assert.Equal(t, http.MethodDelete, got.method)
	assert.Equal(t, "/example-org/Example Project/_apis/git/repositories/widgets/pullRequests/7/threads/12/comments/3", got.path)
}

// Azure answers a comment DELETE with 200 and no body; a non-JSON body is
// still a failure.
func TestDeleteCommentAcceptsEmptyOK(t *testing.T) {
	c, calls := record(t, 200, "")
	require.NoError(t, c.DeleteMergeRequestComment(t.Context(), ref, 7, 3<<32|12))
	assert.Equal(t, http.MethodDelete, (*calls)[0].method)

	c, _ = record(t, 200, "<html>sign in</html>")
	require.Error(t, c.DeleteMergeRequestComment(t.Context(), ref, 7, 3<<32|12))
}

func TestCreateCommentStartsThread(t *testing.T) {
	c, calls := record(t, 200, `{"id":408,"comments":[`+commentJSON[:6]+`1`+commentJSON[7:]+`]}`)
	ev, err := c.CreateMergeRequestComment(t.Context(), ref, 7, "hi")
	require.NoError(t, err)
	got := (*calls)[0]
	assert.Equal(t, http.MethodPost, got.method)
	assert.Equal(t, "/example-org/Example Project/_apis/git/repositories/widgets/pullRequests/7/threads", got.path)
	assert.Equal(t, "active", got.body["status"])
	assert.NotContains(t, got.body, "threadContext")
	first := got.body["comments"].([]any)[0].(map[string]any)
	assert.Equal(t, "hi", first["content"])
	assert.EqualValues(t, 0, first["parentCommentId"])
	assert.EqualValues(t, 1, first["commentType"])
	assert.Equal(t, int64(1<<32|408), ev.PlatformID)
}

func TestReplyUsesRootComment(t *testing.T) {
	c, calls := record(t, 200, commentJSON)
	ev, err := c.ReplyToThread(t.Context(), ref, 7, "12", "re")
	require.NoError(t, err)
	require.Len(t, *calls, 2)
	assert.Equal(t, http.MethodGet, (*calls)[0].method)
	post := (*calls)[1]
	assert.Equal(t, http.MethodPost, post.method)
	assert.Equal(t, "/example-org/Example Project/_apis/git/repositories/widgets/pullRequests/7/threads/12/comments", post.path)
	assert.EqualValues(t, 1, post.body["parentCommentId"])
	assert.Equal(t, "12", ev.ThreadID)
	_, err = c.ReplyToThread(t.Context(), ref, 7, "x", "re")
	require.Error(t, err)
}

func TestResolveSetsFixedAndUnresolveSetsActive(t *testing.T) {
	c, calls := record(t, 200, `{"id":12}`)
	require.NoError(t, c.ResolveDiffReviewThread(t.Context(), ref, 7, "12"))
	require.NoError(t, c.UnresolveDiffReviewThread(t.Context(), ref, 7, "12"))
	assert.Equal(t, "/example-org/Example Project/_apis/git/repositories/widgets/pullRequests/7/threads/12", (*calls)[0].path)
	assert.Equal(t, http.MethodPatch, (*calls)[0].method)
	assert.Equal(t, "fixed", (*calls)[0].body["status"])
	assert.Equal(t, "active", (*calls)[1].body["status"])
}

func TestReviewThreadsMapRightAndLeftRanges(t *testing.T) {
	c := newClient(t, &credential{tokens: []string{"p"}}, router(map[string]fake{"/pullRequests/7/threads": {status: 200, body: `{"value":[
	 {"id":1,"status":"active","lastUpdatedDate":"2026-01-02T03:04:06Z","threadContext":{"filePath":"/src/a.go","rightFileStart":{"line":10,"offset":1},"rightFileEnd":{"line":12,"offset":5}},
	  "comments":[{"id":1,"commentType":"text","content":"range","author":{"uniqueName":"ada@example.com"},"publishedDate":"2026-01-02T03:04:05Z"}]},
	 {"id":2,"status":"wontFix","threadContext":{"filePath":"/src/b.go","leftFileStart":{"line":4,"offset":1},"leftFileEnd":{"line":4,"offset":9}},
	  "comments":[{"id":1,"commentType":"text","content":"left","author":{"uniqueName":"bob@example.com"}}]},
	 {"id":3,"comments":[{"id":1,"commentType":"text","content":"pr level"}]},
	 {"id":5,"status":"unknown","threadContext":{"filePath":"/d.go","rightFileStart":{"line":2},"rightFileEnd":{"line":2}},
	  "comments":[{"id":1,"commentType":"system","content":"sys"},{"id":2,"commentType":"text","isDeleted":true,"content":"gone"},{"id":3,"commentType":"text","content":"real","author":{"uniqueName":"cy@example.com"}}]},
	 {"id":6,"threadContext":{"filePath":"/e.go","rightFileStart":{"line":2},"rightFileEnd":{"line":2}},"comments":[{"id":1,"commentType":"text","isDeleted":true,"content":"gone"}]},
	 {"id":4,"isDeleted":true,"threadContext":{"filePath":"/c.go","rightFileStart":{"line":1},"rightFileEnd":{"line":1}},"comments":[{"id":1,"content":"x"}]}]}`}}))
	threads, err := c.ListMergeRequestReviewThreads(t.Context(), ref, 7)
	require.NoError(t, err)
	require.Len(t, threads, 3)
	assert.Equal(t, "real", threads[2].Body)
	assert.Equal(t, strconv.FormatInt(3<<32|5, 10), threads[2].ProviderCommentID)
	assert.Equal(t, "cy@example.com", threads[2].AuthorLogin)
	assert.False(t, threads[2].Resolved, "unknown status is unresolved")
	r := threads[0].Range
	assert.Equal(t, "src/a.go", r.Path)
	assert.Equal(t, "RIGHT", r.Side)
	assert.Equal(t, 12, r.Line)
	require.NotNil(t, r.StartLine)
	assert.Equal(t, 10, *r.StartLine)
	assert.False(t, threads[0].Resolved)
	assert.Equal(t, "1", threads[0].ProviderThreadID)
	assert.Equal(t, strconv.FormatInt(1<<32|1, 10), threads[0].ProviderCommentID)
	assert.Equal(t, "range", threads[0].Body)
	l := threads[1].Range
	assert.Equal(t, "LEFT", l.Side)
	assert.Equal(t, 4, l.Line)
	assert.Nil(t, l.StartLine)
	assert.True(t, threads[1].Resolved)
}

// Two inline threads, one with a reply, and a PR-level thread. Azure numbers
// comments from 1 in every thread.
const mixedThreadsJSON = `{"value":[
 {"id":21,"status":"active","threadContext":{"filePath":"/src/a.go","rightFileStart":{"line":3,"offset":1},"rightFileEnd":{"line":3,"offset":1}},
  "comments":[{"id":1,"commentType":"text","content":"root a","author":{"uniqueName":"ada@example.com"},"publishedDate":"2026-01-02T03:04:05Z"},
              {"id":2,"parentCommentId":1,"commentType":"text","content":"reply a","author":{"uniqueName":"bob@example.com"},"publishedDate":"2026-01-02T03:05:05Z"}]},
 {"id":22,"status":"active","threadContext":{"filePath":"/src/b.go","leftFileStart":{"line":8,"offset":1},"leftFileEnd":{"line":8,"offset":1}},
  "comments":[{"id":1,"commentType":"text","content":"root b","author":{"uniqueName":"ada@example.com"}}]},
 {"id":23,"comments":[{"id":1,"commentType":"text","content":"pr level","author":{"uniqueName":"cy@example.com"}}]}]}`

func TestReviewThreadsKeepEveryInlineCommentOnce(t *testing.T) {
	c := newClient(t, &credential{tokens: []string{"p"}}, router(map[string]fake{"/pullRequests/7/threads": {status: 200, body: mixedThreadsJSON}}))
	threads, err := c.ListMergeRequestReviewThreads(t.Context(), ref, 7)
	require.NoError(t, err)
	require.Len(t, threads, 3)
	ids := map[string]bool{}
	for _, th := range threads {
		ids[th.ProviderCommentID] = true
	}
	assert.Len(t, ids, 3, "comment ids must be unique across threads")
	assert.Equal(t, strconv.FormatInt(1<<32|21, 10), threads[0].ProviderCommentID)
	assert.Equal(t, strconv.FormatInt(1<<32|22, 10), threads[2].ProviderCommentID)

	reply := threads[1]
	assert.Equal(t, "21", reply.ProviderThreadID)
	assert.Equal(t, strconv.FormatInt(2<<32|21, 10), reply.ProviderCommentID)
	assert.Equal(t, "reply a", reply.Body)
	assert.Equal(t, "bob@example.com", reply.AuthorLogin)
	assert.Equal(t, threads[0].Range, reply.Range, "a reply sits on its thread's lines")

	events, err := c.ListMergeRequestEvents(t.Context(), ref, 7)
	require.NoError(t, err)
	require.Len(t, events, 1, "inline comments are review comments, not timeline comments")
	assert.Equal(t, "pr level", events[0].Body)
	assert.Equal(t, "23", events[0].ThreadID)
}

func TestIssueCommentsUnsupported(t *testing.T) {
	c := newClient(t, &credential{tokens: []string{"p"}}, router(nil))
	_, err := c.CreateIssueComment(t.Context(), ref, 1, "x")
	require.ErrorIs(t, err, platform.ErrUnsupportedCapability)
	_, err = c.EditIssueComment(t.Context(), ref, 1, 1, "x")
	require.ErrorIs(t, err, platform.ErrUnsupportedCapability)
	require.ErrorIs(t, c.DeleteIssueComment(t.Context(), ref, 1, 1), platform.ErrUnsupportedCapability)
	assert.True(t, c.Capabilities().CommentMutation && c.Capabilities().ThreadReply && c.Capabilities().ReadReviewThreads && c.Capabilities().ReviewThreadResolution)
}
