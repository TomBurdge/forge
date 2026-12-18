package azuredevops

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/forge/platform"
)

// Reviewer votes (IdentityRefWithVote.vote).
const (
	voteApproved         = 10
	voteNone             = 0
	voteWaitingForAuthor = -5
)

type reviewer struct {
	ID         string `json:"id"`
	UniqueName string `json:"uniqueName"`
}

// prThreadContext is pullRequestThreadContext: the file (changeTrackingId)
// and the diff (iterations) an inline comment was written against.
type prThreadContext struct {
	ChangeTrackingID int `json:"changeTrackingId"`
	IterationContext struct {
		First  int `json:"firstComparingIteration"`
		Second int `json:"secondComparingIteration"`
	} `json:"iterationContext"`
}

func (c *Client) stale() error {
	return &platform.Error{Code: platform.ErrCodeStaleState, Provider: c.Platform(), PlatformHost: c.host}
}

func (c *Client) readPR(ctx context.Context, prURL string) (pullRequest, error) {
	return request[pullRequest](ctx, c, http.MethodGet, prURL, nil)
}

func (c *Client) setVote(ctx context.Context, prURL, viewer string, vote int) (reviewer, error) {
	return request[reviewer](ctx, c, http.MethodPut, prURL+"/reviewers/"+url.PathEscape(viewer), struct {
		Vote int `json:"vote"`
	}{vote})
}

// castVote sets the viewer's vote. Azure votes carry no commit, so an
// approval pinned to expected is re-read afterwards and withdrawn, back to the
// viewer's prior waiting-for-author or rejected vote, if the head moved or
// cannot be read.
func (c *Client) castVote(ctx context.Context, prURL, viewer string, vote int, expected string, prior int) (reviewer, error) {
	r, err := c.setVote(ctx, prURL, viewer, vote)
	if err != nil || vote != voteApproved || expected == "" {
		return r, err
	}
	p, err := c.readPR(ctx, prURL)
	if err == nil && p.SourceHead.CommitID == expected {
		return r, nil
	}
	// The withdrawal must run even if the caller has gone. An earlier approval
	// is not put back: a policy may have reset it on the push that moved the head.
	_, revokeErr := c.setVote(context.WithoutCancel(ctx), prURL, viewer, min(prior, voteNone))
	revocation := "succeeded"
	if revokeErr != nil {
		revocation = "failed"
	}
	return reviewer{}, &platform.Error{Code: platform.ErrCodeStaleState, Provider: c.Platform(), PlatformHost: c.host, Details: map[string]string{"revocation": revocation}, Err: err}
}

func (c *Client) ApproveMergeRequest(ctx context.Context, ref platform.RepoRef, number int, body, expected string) (platform.MergeRequestEvent, error) {
	u, err := c.prURL(ref, number)
	if err != nil {
		return platform.MergeRequestEvent{}, err
	}
	p, err := c.readPR(ctx, u)
	if err != nil {
		return platform.MergeRequestEvent{}, err
	}
	head := p.SourceHead.CommitID
	if expected != "" && head != expected {
		return platform.MergeRequestEvent{}, c.stale()
	}
	org, _, _ := strings.Cut(ref.Owner, "/")
	viewer, err := c.viewerID(ctx, org)
	if err != nil {
		return platform.MergeRequestEvent{}, err
	}
	if strings.TrimSpace(body) != "" {
		if _, err := c.createThread(ctx, ref, number, body, nil, nil); err != nil {
			return platform.MergeRequestEvent{}, err
		}
	}
	r, err := c.castVote(ctx, u, viewer, voteApproved, expected, p.vote(viewer))
	if err != nil {
		return platform.MergeRequestEvent{}, err
	}
	// Votes have no event id; one approval per viewer and head commit.
	id := "approval:" + viewer + ":" + head
	return platform.MergeRequestEvent{Repo: ref, MergeRequestNumber: number, PlatformExternalID: id, DedupeKey: id, EventType: "review", Author: r.UniqueName, Summary: "approved", CreatedAt: time.Now().UTC()}, nil
}

// RequestChanges votes "waiting for author". Per RequestChangesMutator it adds
// no head verification: Azure votes cannot be pinned to a commit.
func (c *Client) RequestChanges(ctx context.Context, ref platform.RepoRef, number int, body, _ string) error {
	u, err := c.prURL(ref, number)
	if err != nil {
		return err
	}
	org, _, _ := strings.Cut(ref.Owner, "/")
	viewer, err := c.viewerID(ctx, org)
	if err != nil {
		return err
	}
	if strings.TrimSpace(body) != "" {
		if _, err := c.createThread(ctx, ref, number, body, nil, nil); err != nil {
			return err
		}
	}
	_, err = c.setVote(ctx, u, viewer, voteWaitingForAuthor)
	return err
}

// PublishDiffReviewDraft posts one thread per draft comment, then the summary,
// then the vote. Azure has no batch review, so a failure after the first write
// is a partial publish.
func (c *Client) PublishDiffReviewDraft(ctx context.Context, ref platform.RepoRef, number int, in platform.PublishDiffReviewDraftInput) (*platform.PublishedDiffReview, error) {
	u, err := c.prURL(ref, number)
	if err != nil {
		return nil, err
	}
	vote := voteNone
	switch in.Action {
	case platform.ReviewActionComment:
	case platform.ReviewActionApprove:
		vote = voteApproved
	case platform.ReviewActionRequestChanges:
		vote = voteWaitingForAuthor
	default:
		return nil, &platform.Error{Code: platform.ErrCodeInvalidArgument, Field: "action"}
	}
	p, err := c.readPR(ctx, u)
	if err != nil {
		return nil, err
	}
	if p.SourceHead.CommitID != in.HeadSHA {
		return nil, c.stale()
	}
	// Every read happens before the first write.
	var viewer string
	if vote != voteNone {
		org, _, _ := strings.Cut(ref.Owner, "/")
		if viewer, err = c.viewerID(ctx, org); err != nil {
			return nil, err
		}
	}
	var iteration int
	var tracking map[string]int
	if len(in.Comments) > 0 {
		if iteration, tracking, err = c.reviewedIteration(ctx, u, in.HeadSHA); err != nil {
			return nil, err
		}
		for _, cm := range in.Comments {
			if _, ok := tracking[azurePath(cm.Range.Path)]; !ok {
				err := fmt.Errorf("%s is not changed in pull request iteration %d", cm.Range.Path, iteration)
				return nil, &platform.Error{Code: platform.ErrCodeInvalidArgument, Provider: c.Platform(), PlatformHost: c.host, Field: "path", Err: err}
			}
		}
	}

	review := &platform.PublishedDiffReview{SubmittedAt: time.Now().UTC()}
	published := []int64{}
	fail := func(err error) (*platform.PublishedDiffReview, error) {
		if review.ProviderReviewID == "" {
			return nil, err
		}
		return review, &platform.DiffReviewPublishPartialError{Err: err, PublishedCommentIDs: published}
	}
	post := func(body string, tc *threadContext, ic *prThreadContext) error {
		t, err := c.createThread(ctx, ref, number, body, tc, ic)
		if err == nil && review.ProviderReviewID == "" {
			review.ProviderReviewID = strconv.FormatInt(t.ID, 10)
		}
		return err
	}
	for _, cm := range in.Comments {
		// Both sides name the reviewed iteration, so the left side is the
		// common commit that Forge's diff and LEFT line numbers refer to.
		ic := &prThreadContext{ChangeTrackingID: tracking[azurePath(cm.Range.Path)]}
		ic.IterationContext.First, ic.IterationContext.Second = iteration, iteration
		if err := post(cm.Body, draftThreadContext(cm.Range), ic); err != nil {
			return fail(err)
		}
		published = append(published, cm.ID)
	}
	if strings.TrimSpace(in.Body) != "" {
		if err := post(in.Body, nil, nil); err != nil {
			return fail(err)
		}
	}
	if vote != voteNone {
		if _, err := c.castVote(ctx, u, viewer, vote, in.HeadSHA, p.vote(viewer)); err != nil {
			return fail(err)
		}
	}
	return review, nil
}

// reviewedIteration finds the iteration whose source commit is head (the last
// one, if a force-push returned to it) and maps each path it changes, compared
// with the common commit, to Azure's changeTrackingId. No such iteration means
// the reviewed head is not the pull request's.
func (c *Client) reviewedIteration(ctx context.Context, prURL, head string) (int, map[string]int, error) {
	its, err := request[listPage[struct {
		ID     int       `json:"id"`
		Source commitRef `json:"sourceRefCommit"`
	}]](ctx, c, http.MethodGet, prURL+"/iterations", nil)
	if err != nil {
		return 0, nil, err
	}
	id := 0
	for _, it := range its.Value {
		if it.Source.CommitID == head {
			id = max(id, it.ID)
		}
	}
	if id == 0 {
		return 0, nil, c.stale()
	}
	tracking := map[string]int{}
	skip := 0
	for range maxPages {
		page, err := request[struct {
			ChangeEntries []struct {
				ChangeTrackingID int `json:"changeTrackingId"`
				Item             struct {
					Path string `json:"path"`
				} `json:"item"`
			} `json:"changeEntries"`
			NextSkip int `json:"nextSkip"`
		}](ctx, c, http.MethodGet, prURL+"/iterations/"+strconv.Itoa(id)+"/changes?$top=2000&$skip="+strconv.Itoa(skip), nil)
		if err != nil {
			return 0, nil, err
		}
		for _, e := range page.ChangeEntries {
			tracking[e.Item.Path] = e.ChangeTrackingID
		}
		if page.NextSkip == 0 {
			return id, tracking, nil
		}
		skip = page.NextSkip
	}
	return 0, nil, &platform.Error{Code: platform.ErrCodePageLimit, Provider: c.Platform(), PlatformHost: c.host}
}

// azurePath is a repository path in Azure's form, with a leading "/".
func azurePath(p string) string { return "/" + strings.TrimPrefix(p, "/") }

// draftThreadContext anchors a single-line draft comment.
func draftThreadContext(r platform.DiffReviewLineRange) *threadContext {
	pos := &filePos{Line: r.Line, Offset: 1}
	tc := &threadContext{FilePath: azurePath(r.Path)}
	if strings.EqualFold(r.Side, "left") {
		tc.LeftFileStart, tc.LeftFileEnd = pos, pos
	} else {
		tc.RightFileStart, tc.RightFileEnd = pos, pos
	}
	return tc
}

var mergeStrategies = map[string]string{"merge": "noFastForward", "squash": "squash", "rebase": "rebase"}

// MergeMergeRequest completes the pull request. lastMergeSourceCommit pins the
// head: Azure rejects a moved head with 409 GitPullRequestStaleException.
// bypassRules is ignored; Forge never sends bypassPolicy.
func (c *Client) MergeMergeRequest(ctx context.Context, ref platform.RepoRef, number int, title, message, method, expected string, _ bool) (platform.MergeResult, error) {
	strategy, ok := mergeStrategies[method]
	if !ok {
		return platform.MergeResult{}, &platform.Error{Code: platform.ErrCodeInvalidArgument, Provider: c.Platform(), Field: "method"}
	}
	if expected == "" {
		return platform.MergeResult{}, &platform.Error{Code: platform.ErrCodeInvalidArgument, Provider: c.Platform(), Field: "expected_head_sha"}
	}
	u, err := c.prURL(ref, number)
	if err != nil {
		return platform.MergeResult{}, err
	}
	p, err := request[pullRequest](ctx, c, http.MethodPatch, u, map[string]any{
		"status":                "completed",
		"lastMergeSourceCommit": commitRef{CommitID: expected},
		"completionOptions":     map[string]string{"mergeStrategy": strategy, "mergeCommitMessage": strings.TrimSpace(title + "\n\n" + message)},
	})
	if err != nil {
		return platform.MergeResult{}, err
	}
	return platform.MergeResult{Merged: p.Status == "completed", SHA: p.MergeCommit.CommitID}, nil
}

var (
	_ platform.ReviewMutator          = (*Client)(nil)
	_ platform.RequestChangesMutator  = (*Client)(nil)
	_ platform.DiffReviewDraftMutator = (*Client)(nil)
	_ platform.MergeMutator           = (*Client)(nil)
)
