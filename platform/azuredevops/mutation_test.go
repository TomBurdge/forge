package azuredevops_test

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

const (
	prPath      = "/example-org/Example Project/_apis/git/repositories/widgets/pullRequests/7"
	viewerID    = "11111111-1111-4111-8111-111111111111"
	reviewerOut = `{"id":"` + viewerID + `","uniqueName":"ada@example.com","vote":10}`
	threadOut   = `{"id":408,"comments":[` + commentJSON + `]}`
)

// movedPR is PR 7 after a push moved its head from aaa to ccc.
var movedPR = strings.Replace(prJSON("7", ""), `"commitId":"aaa"`, `"commitId":"ccc"`, 1)

// writes keeps the non-GET requests: the ones that change the pull request.
func writes(calls []seen) []seen {
	var out []seen
	for _, c := range calls {
		if c.method != http.MethodGet {
			out = append(out, c)
		}
	}
	return out
}

// iterationsJSON lists PR 7's iterations: the reviewed head aaa is iteration
// 2, and a later push made iteration 3.
const iterationsJSON = `{"count":3,"value":[{"id":1,"sourceRefCommit":{"commitId":"zzz"}},{"id":3,"sourceRefCommit":{"commitId":"ccc"}},{"id":2,"sourceRefCommit":{"commitId":"aaa"}}]}`

// changesPage answers iteration 2's change list in two pages.
func changesPage(r *http.Request) fake {
	if r.URL.Query().Get("$top") != "2000" {
		return fake{status: 400, body: `{"message":"unexpected $top"}`}
	}
	if r.URL.Query().Get("$skip") == "1" {
		return fake{status: 200, body: `{"changeEntries":[{"changeTrackingId":5,"changeId":2,"item":{"path":"/src/widget.go"},"changeType":"edit"}],"nextSkip":0,"nextTop":0}`}
	}
	return fake{status: 200, body: `{"changeEntries":[{"changeTrackingId":4,"changeId":1,"item":{"path":"/docs/readme.md"},"changeType":"add"}],"nextSkip":1,"nextTop":1}`}
}

// reviewHandler answers a PR read with prs in turn (the last repeats), the
// viewer read, votes, thread creation, iterations, and iteration 2's changes.
func reviewHandler(prs ...string) func(*http.Request) fake {
	return func(r *http.Request) fake {
		switch {
		case strings.HasSuffix(r.URL.Path, "/connectionData"):
			return fake{status: 200, body: connectionJSON}
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pullRequests/7"):
			pr := prs[0]
			if len(prs) > 1 {
				prs = prs[1:]
			}
			return fake{status: 200, body: pr}
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/reviewers/"):
			return fake{status: 200, body: reviewerOut}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/threads"):
			return fake{status: 200, body: threadOut}
		case strings.HasSuffix(r.URL.Path, "/iterations"):
			return fake{status: 200, body: iterationsJSON}
		case strings.HasSuffix(r.URL.Path, "/iterations/2/changes"):
			return changesPage(r)
		}
		return fake{status: 404, body: `{"message":"no route"}`}
	}
}

func TestApproveRevokesWhenHeadMoves(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reads := 0
	var revokeCtxErr error
	handle := reviewHandler(prJSON("7", ""), movedPR)
	c, calls := recorder(t, func(r *http.Request) fake {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pullRequests/7") {
			if reads++; reads == 2 {
				cancel() // the caller gives up while the approval is being verified
			}
		}
		if r.Method == http.MethodPut && reads == 2 {
			revokeCtxErr = r.Context().Err()
		}
		return handle(r)
	})
	_, err := c.ApproveMergeRequest(ctx, ref, 7, "", "aaa")
	require.ErrorIs(t, err, platform.ErrStaleState)
	var pe *platform.Error
	require.ErrorAs(t, err, &pe)
	assert.Equal(t, "succeeded", pe.Details["revocation"])

	w := writes(*calls)
	require.Len(t, w, 2)
	assert.Equal(t, prPath+"/reviewers/"+viewerID, w[0].path)
	assert.EqualValues(t, 10, w[0].body["vote"])
	assert.Equal(t, prPath+"/reviewers/"+viewerID, w[1].path)
	assert.EqualValues(t, 0, w[1].body["vote"])
	assert.NoError(t, revokeCtxErr, "revocation must outlive the caller's context")
}

func TestApproveWithdrawalRestoresPriorVote(t *testing.T) {
	for _, tc := range []struct {
		name         string
		prior, after int
	}{
		{"waiting for author comes back", -5, -5},
		{"rejected comes back", -10, -10},
		// A policy may have reset votes on the push; restoring 10 would approve an unseen head.
		{"an earlier approval is never re-applied", 10, 0},
		{"an earlier approval with suggestions is never re-applied", 5, 0},
	} {
		earlier := prJSON("7", `{"id":"`+viewerID+`","uniqueName":"ada@example.com","vote":`+strconv.Itoa(tc.prior)+`},{"id":"22222222-2222-4222-8222-222222222222","vote":10}`)
		c, calls := recorder(t, reviewHandler(earlier, movedPR))
		_, err := c.ApproveMergeRequest(t.Context(), ref, 7, "", "aaa")
		require.ErrorIs(t, err, platform.ErrStaleState, tc.name)
		w := writes(*calls)
		require.Len(t, w, 2, tc.name)
		assert.EqualValues(t, 10, w[0].body["vote"], tc.name)
		assert.EqualValues(t, tc.after, w[1].body["vote"], tc.name)
	}
}

func TestApproveStaleBeforeVote(t *testing.T) {
	c, calls := recorder(t, reviewHandler(movedPR))
	_, err := c.ApproveMergeRequest(t.Context(), ref, 7, "looks good", "aaa")
	require.ErrorIs(t, err, platform.ErrStaleState)
	assert.Empty(t, writes(*calls))
}

func TestApprovePostsBodyFirst(t *testing.T) {
	c, calls := recorder(t, reviewHandler(prJSON("7", "")))
	ev, err := c.ApproveMergeRequest(t.Context(), ref, 7, "looks good", "aaa")
	require.NoError(t, err)
	w := writes(*calls)
	require.Len(t, w, 2)
	assert.Equal(t, prPath+"/threads", w[0].path)
	assert.Equal(t, "looks good", w[0].body["comments"].([]any)[0].(map[string]any)["content"])
	assert.NotContains(t, w[0].body, "threadContext")
	assert.Equal(t, prPath+"/reviewers/"+viewerID, w[1].path)
	assert.EqualValues(t, 10, w[1].body["vote"])
	assert.Equal(t, "review", ev.EventType)
	assert.Equal(t, "approved", ev.Summary)
	assert.Equal(t, "ada@example.com", ev.Author)
	assert.Equal(t, ev.DedupeKey, ev.PlatformExternalID)
}

func TestRequestChangesVotesWaitingForAuthor(t *testing.T) {
	c, calls := recorder(t, reviewHandler(prJSON("7", "")))
	require.NoError(t, c.RequestChanges(t.Context(), ref, 7, "please fix", "aaa"))
	w := writes(*calls)
	require.Len(t, w, 2)
	assert.Equal(t, prPath+"/threads", w[0].path)
	assert.Equal(t, http.MethodPut, w[1].method)
	assert.Equal(t, prPath+"/reviewers/"+viewerID, w[1].path)
	assert.EqualValues(t, -5, w[1].body["vote"])
}

const completedPR = `{"pullRequestId":7,"status":"completed","lastMergeSourceCommit":{"commitId":"aaa"},"lastMergeCommit":{"commitId":"mmm"}}`

func TestMergeSendsPinAndStrategy(t *testing.T) {
	for method, strategy := range map[string]string{"squash": "squash", "merge": "noFastForward", "rebase": "rebase"} {
		c, calls := recorder(t, func(*http.Request) fake { return fake{status: 200, body: completedPR} })
		res, err := c.MergeMergeRequest(t.Context(), ref, 7, "Add widget", "Details here\n", method, "aaa", true)
		require.NoError(t, err, method)
		assert.Equal(t, platform.MergeResult{Merged: true, SHA: "mmm"}, res, method)
		require.Len(t, *calls, 1, method)
		got := (*calls)[0]
		assert.Equal(t, http.MethodPatch, got.method)
		assert.Equal(t, prPath, got.path)
		assert.Equal(t, "completed", got.body["status"])
		assert.Equal(t, "aaa", got.body["lastMergeSourceCommit"].(map[string]any)["commitId"])
		opts := got.body["completionOptions"].(map[string]any)
		assert.Equal(t, strategy, opts["mergeStrategy"], method)
		assert.Equal(t, "Add widget\n\nDetails here", opts["mergeCommitMessage"])
		assert.NotContains(t, opts, "bypassPolicy")
	}
}

func TestMergeReportsUncompletedPR(t *testing.T) {
	c, _ := recorder(t, func(*http.Request) fake { return fake{status: 200, body: prJSON("7", "")} })
	res, err := c.MergeMergeRequest(t.Context(), ref, 7, "t", "", "merge", "aaa", false)
	require.NoError(t, err)
	assert.False(t, res.Merged)
}

func TestMergeStaleConflict(t *testing.T) {
	c, _ := recorder(t, func(*http.Request) fake {
		return fake{status: 409, body: `{"typeKey":"GitPullRequestStaleException","message":"TF401192: The source branch has been modified since the last merge attempt."}`}
	})
	_, err := c.MergeMergeRequest(t.Context(), ref, 7, "t", "", "squash", "aaa", false)
	require.ErrorIs(t, err, platform.ErrStaleState)
}

func TestMergeRejectsUnknownMethodAndEmptyPin(t *testing.T) {
	c, calls := recorder(t, func(*http.Request) fake { return fake{status: 200, body: completedPR} })
	_, err := c.MergeMergeRequest(t.Context(), ref, 7, "t", "", "fast-forward", "aaa", false)
	require.ErrorIs(t, err, platform.ErrInvalidArgument)
	_, err = c.MergeMergeRequest(t.Context(), ref, 7, "t", "", "squash", "", false)
	require.ErrorIs(t, err, platform.ErrInvalidArgument)
	assert.Empty(t, *calls)
}

func draftComment(id int64, side string, line int) platform.LocalDiffReviewDraftComment {
	return platform.LocalDiffReviewDraftComment{ID: id, Body: "note", Range: platform.DiffReviewLineRange{Path: "src/widget.go", Side: side, Line: line, DiffHeadSHA: "aaa"}}
}

func TestPublishDraftPartialFailure(t *testing.T) {
	posts := 0
	handle := reviewHandler(prJSON("7", ""))
	c, calls := recorder(t, func(r *http.Request) fake {
		if r.Method == http.MethodPost {
			if posts++; posts == 2 {
				return fake{status: 400, body: `{"message":"bad position"}`}
			}
		}
		return handle(r)
	})
	review, err := c.PublishDiffReviewDraft(t.Context(), ref, 7, platform.PublishDiffReviewDraftInput{
		Body: "summary", Action: platform.ReviewActionApprove, HeadSHA: "aaa",
		Comments: []platform.LocalDiffReviewDraftComment{draftComment(101, "right", 12), draftComment(102, "left", 4), draftComment(103, "right", 20)},
	})
	partial, ok := errors.AsType[*platform.DiffReviewPublishPartialError](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, []int64{101}, partial.PublishedCommentIDs)
	require.ErrorIs(t, err, platform.ErrInvalidArgument)
	require.NotNil(t, review)
	assert.Equal(t, "408", review.ProviderReviewID)

	w := writes(*calls)
	require.Len(t, w, 2, "nothing is written after the failed comment")
	first := w[0].body
	tc := first["threadContext"].(map[string]any)
	assert.Equal(t, "/src/widget.go", tc["filePath"])
	assert.Equal(t, map[string]any{"line": float64(12), "offset": float64(1)}, tc["rightFileStart"])
	assert.Equal(t, map[string]any{"line": float64(12), "offset": float64(1)}, tc["rightFileEnd"])
	assert.NotContains(t, tc, "leftFileStart")
	prc := first["pullRequestThreadContext"].(map[string]any)
	assert.EqualValues(t, 5, prc["changeTrackingId"], "the tracking id from the second changes page")
	iter := prc["iterationContext"].(map[string]any)
	// Both sides name the reviewed iteration: LEFT then means the common commit.
	assert.EqualValues(t, 2, iter["firstComparingIteration"])
	assert.EqualValues(t, 2, iter["secondComparingIteration"])
	left := w[1].body["threadContext"].(map[string]any)
	assert.Equal(t, map[string]any{"line": float64(4), "offset": float64(1)}, left["leftFileStart"])
	assert.NotContains(t, left, "rightFileStart")
}

func TestPublishDraftCommentsThenSummaryThenVote(t *testing.T) {
	c, calls := recorder(t, reviewHandler(prJSON("7", "")))
	review, err := c.PublishDiffReviewDraft(t.Context(), ref, 7, platform.PublishDiffReviewDraftInput{
		Body: "summary", Action: platform.ReviewActionRequestChanges, HeadSHA: "aaa",
		Comments: []platform.LocalDiffReviewDraftComment{draftComment(101, "right", 12)},
	})
	require.NoError(t, err)
	assert.Equal(t, "408", review.ProviderReviewID)
	w := writes(*calls)
	require.Len(t, w, 3)
	assert.Contains(t, w[0].body, "threadContext")
	assert.NotContains(t, w[1].body, "threadContext")
	assert.Equal(t, "summary", w[1].body["comments"].([]any)[0].(map[string]any)["content"])
	assert.Equal(t, prPath+"/reviewers/"+viewerID, w[2].path)
	assert.EqualValues(t, -5, w[2].body["vote"])
}

func TestPublishDraftRejectsBeforeAnyWrite(t *testing.T) {
	noReviewedIteration := func(r *http.Request) fake {
		if strings.HasSuffix(r.URL.Path, "/iterations") {
			return fake{status: 200, body: `{"value":[{"id":1,"sourceRefCommit":{"commitId":"zzz"}}]}`}
		}
		return reviewHandler(prJSON("7", ""))(r)
	}
	unknownPath := draftComment(102, "right", 3)
	unknownPath.Range.Path = "src/other.go"
	for _, tc := range []struct {
		name     string
		handle   func(*http.Request) fake
		comments []platform.LocalDiffReviewDraftComment
		want     error
	}{
		{"head moved", reviewHandler(movedPR), []platform.LocalDiffReviewDraftComment{draftComment(101, "right", 12)}, platform.ErrStaleState},
		{"no iteration has the reviewed head", noReviewedIteration, []platform.LocalDiffReviewDraftComment{draftComment(101, "right", 12)}, platform.ErrStaleState},
		{"path not in the iteration's changes", reviewHandler(prJSON("7", "")), []platform.LocalDiffReviewDraftComment{draftComment(101, "right", 12), unknownPath}, platform.ErrInvalidArgument},
	} {
		c, calls := recorder(t, tc.handle)
		_, err := c.PublishDiffReviewDraft(t.Context(), ref, 7, platform.PublishDiffReviewDraftInput{
			Body: "summary", Action: platform.ReviewActionApprove, HeadSHA: "aaa", Comments: tc.comments,
		})
		require.ErrorIs(t, err, tc.want, tc.name)
		_, partial := errors.AsType[*platform.DiffReviewPublishPartialError](err)
		assert.False(t, partial, tc.name)
		assert.Empty(t, writes(*calls), tc.name)
	}
}

func TestPublishDraftApproveRevokedWhenHeadMovesAfterVote(t *testing.T) {
	c, calls := recorder(t, reviewHandler(prJSON("7", ""), movedPR))
	review, err := c.PublishDiffReviewDraft(t.Context(), ref, 7, platform.PublishDiffReviewDraftInput{
		Action: platform.ReviewActionApprove, HeadSHA: "aaa", Comments: []platform.LocalDiffReviewDraftComment{draftComment(101, "right", 12)},
	})
	partial, ok := errors.AsType[*platform.DiffReviewPublishPartialError](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, []int64{101}, partial.PublishedCommentIDs)
	require.ErrorIs(t, err, platform.ErrStaleState)
	pe, ok := errors.AsType[*platform.Error](err)
	require.True(t, ok)
	assert.Equal(t, "succeeded", pe.Details["revocation"])
	require.NotNil(t, review)
	assert.Equal(t, "408", review.ProviderReviewID)
	w := writes(*calls)
	require.Len(t, w, 3)
	assert.Equal(t, prPath+"/threads", w[0].path)
	assert.EqualValues(t, 10, w[1].body["vote"])
	assert.EqualValues(t, 0, w[2].body["vote"])
}

func TestPublishSummaryOnly(t *testing.T) {
	c, calls := recorder(t, reviewHandler(prJSON("7", "")))
	review, err := c.PublishDiffReviewDraft(t.Context(), ref, 7, platform.PublishDiffReviewDraftInput{
		Body: "summary", Action: platform.ReviewActionComment, HeadSHA: "aaa",
	})
	require.NoError(t, err)
	assert.Equal(t, "408", review.ProviderReviewID)
	for _, call := range *calls {
		assert.NotContains(t, call.path, "/iterations")
	}
	w := writes(*calls)
	require.Len(t, w, 1)
	assert.NotContains(t, w[0].body, "threadContext")
	assert.NotContains(t, w[0].body, "pullRequestThreadContext")
}

func TestMergeSettingsFromPolicy(t *testing.T) {
	const policyPath = "/example-org/Example Project/_apis/git/policy/configurations"
	policy := func(enabled bool, typeID, settings string) string {
		e := "false"
		if enabled {
			e = "true"
		}
		return `{"id":1,"isEnabled":` + e + `,"isBlocking":true,"type":{"id":"` + typeID + `"},"settings":` + settings + `}`
	}
	const mergeTypes = "fa4e907d-c16b-4a4c-9dfa-4916e5d171ab"
	for _, tc := range []struct {
		name     string
		policies fake
		want     *platform.RepositoryMergeSettings
	}{
		{"squash only", fake{status: 200, body: `{"value":[` +
			policy(true, mergeTypes, `{"allowSquash":true,"allowNoFastForward":false,"allowRebase":false}`) + `,` +
			policy(false, mergeTypes, `{"allowSquash":true,"allowNoFastForward":true,"allowRebase":true}`) + `,` +
			policy(true, "0609b952-1397-4640-95ec-e00a01b2c241", `{}`) + `]}`}, &platform.RepositoryMergeSettings{AllowSquashMerge: true}},
		{"no policy", fake{status: 200, body: `{"value":[]}`}, &platform.RepositoryMergeSettings{AllowSquashMerge: true, AllowMergeCommit: true, AllowRebaseMerge: true}},
		// Neither policy allows a method Forge offers: report no restriction (nil
		// would keep an older stored restriction); Azure enforces it on completion.
		{"legacy squash setting only", fake{status: 200, body: `{"value":[` + policy(true, mergeTypes, `{"useSquashMerge":true}`) + `]}`}, &platform.RepositoryMergeSettings{AllowSquashMerge: true, AllowMergeCommit: true, AllowRebaseMerge: true}},
		{"semi-linear only", fake{status: 200, body: `{"value":[` + policy(true, mergeTypes, `{"allowRebaseMerge":true}`) + `]}`}, &platform.RepositoryMergeSettings{AllowSquashMerge: true, AllowMergeCommit: true, AllowRebaseMerge: true}},
		{"failed read", fake{status: 403, body: `{}`}, nil},
	} {
		var query map[string][]string
		c := newClient(t, &credential{tokens: []string{"p"}}, func(r *http.Request) fake {
			if r.URL.Path == policyPath {
				query = r.URL.Query()
				return tc.policies
			}
			return fake{status: 200, body: repoJSON}
		})
		repo, err := c.GetRepository(t.Context(), ref)
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.want, repo.MergeSettings, tc.name)
		assert.Equal(t, []string{"05fb47b8-fcd5-419c-9a5a-12c645fbe387"}, query["repositoryId"], tc.name)
		assert.Equal(t, []string{"refs/heads/main"}, query["refName"], tc.name)
		assert.Equal(t, []string{mergeTypes}, query["policyType"], tc.name)
	}
}

func TestReviewAndMergeCapabilities(t *testing.T) {
	caps := newClient(t, &credential{tokens: []string{"p"}}, router(nil)).Capabilities()
	assert.Equal(t, platform.Capabilities{
		ReadRepositories: true, ReadMergeRequests: true, ReadComments: true, ReadCI: true, ReadAuthenticatedUser: true,
		CommentMutation: true, ThreadReply: true, ReadReviewThreads: true, ReviewThreadResolution: true,
		ReviewMutation: true, ReviewDraftMutation: true, MergeMutation: true, MutationHeadBinding: true,
		SupportedReviewActions: []platform.ReviewAction{platform.ReviewActionComment, platform.ReviewActionApprove, platform.ReviewActionRequestChanges},
	}, caps)
}
