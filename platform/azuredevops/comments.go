package azuredevops

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"go.kenn.io/forge/platform"
)

func (c *Client) prURL(ref platform.RepoRef, number int) (string, error) {
	u, err := c.repoURL(ref)
	if err != nil {
		return "", err
	}
	return u + "/pullRequests/" + strconv.Itoa(number), nil
}

func parseThreadID(id string) (int64, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n < 1 {
		return 0, &platform.Error{Code: platform.ErrCodeInvalidArgument, Field: "thread_id"}
	}
	return n, nil
}

type newComment struct {
	ParentCommentID int64  `json:"parentCommentId"`
	Content         string `json:"content"`
	CommentType     int    `json:"commentType,omitzero"` // 1 = text
}

// createThread starts a thread; tc nil makes a PR-level comment. ic anchors an
// inline comment to the file and diff it was written against.
func (c *Client) createThread(ctx context.Context, ref platform.RepoRef, number int, body string, tc *threadContext, ic *prThreadContext) (thread, error) {
	u, err := c.prURL(ref, number)
	if err != nil {
		return thread{}, err
	}
	t, err := request[thread](ctx, c, http.MethodPost, u+"/threads", struct {
		Comments           []newComment     `json:"comments"`
		Status             string           `json:"status"`
		ThreadContext      *threadContext   `json:"threadContext,omitzero"`
		PullRequestContext *prThreadContext `json:"pullRequestThreadContext,omitzero"`
	}{[]newComment{{Content: body, CommentType: 1}}, "active", tc, ic})
	if err != nil {
		return t, err
	}
	if len(t.Comments) == 0 {
		return t, platform.ProviderContract(c.Platform(), c.host, "thread", errNoComment)
	}
	return t, nil
}

func (c *Client) CreateMergeRequestComment(ctx context.Context, ref platform.RepoRef, number int, body string) (platform.MergeRequestEvent, error) {
	t, err := c.createThread(ctx, ref, number, body, nil, nil)
	if err != nil {
		return platform.MergeRequestEvent{}, err
	}
	return c.normalizeEvent(ref, c.webURL(ref), number, t, t.Comments[0])
}

func (c *Client) commentURL(ref platform.RepoRef, number int, id int64) (string, thread, error) {
	u, err := c.prURL(ref, number)
	if err != nil {
		return "", thread{}, err
	}
	threadID, commentID, err := unpackCommentID(id)
	if err != nil {
		return "", thread{}, err
	}
	return u + "/threads/" + strconv.FormatInt(threadID, 10) + "/comments/" + strconv.FormatInt(commentID, 10), thread{ID: threadID}, nil
}

func (c *Client) EditMergeRequestComment(ctx context.Context, ref platform.RepoRef, number int, id int64, body string) (platform.MergeRequestEvent, error) {
	u, t, err := c.commentURL(ref, number, id)
	if err != nil {
		return platform.MergeRequestEvent{}, err
	}
	cm, err := request[comment](ctx, c, http.MethodPatch, u, struct {
		Content string `json:"content"`
	}{body})
	if err != nil {
		return platform.MergeRequestEvent{}, err
	}
	return c.normalizeEvent(ref, c.webURL(ref), number, t, cm)
}

func (c *Client) DeleteMergeRequestComment(ctx context.Context, ref platform.RepoRef, number int, id int64) error {
	u, _, err := c.commentURL(ref, number, id)
	if err != nil {
		return err
	}
	_, err = request[struct{}](ctx, c, http.MethodDelete, u, nil)
	return err
}

// ReplyToThread replies under the thread's first comment; Azure threads are flat.
func (c *Client) ReplyToThread(ctx context.Context, ref platform.RepoRef, number int, threadID, body string) (platform.MergeRequestEvent, error) {
	id, err := parseThreadID(threadID)
	if err != nil {
		return platform.MergeRequestEvent{}, err
	}
	u, err := c.prURL(ref, number)
	if err != nil {
		return platform.MergeRequestEvent{}, err
	}
	u += "/threads/" + strconv.FormatInt(id, 10)
	t, err := request[thread](ctx, c, http.MethodGet, u, nil)
	if err != nil {
		return platform.MergeRequestEvent{}, err
	}
	if len(t.Comments) == 0 {
		return platform.MergeRequestEvent{}, platform.ProviderContract(c.Platform(), c.host, "thread", errNoComment)
	}
	cm, err := request[comment](ctx, c, http.MethodPost, u+"/comments", newComment{ParentCommentID: t.Comments[0].ID, Content: body, CommentType: 1})
	if err != nil {
		return platform.MergeRequestEvent{}, err
	}
	return c.normalizeEvent(ref, c.webURL(ref), number, thread{ID: id}, cm)
}

func (c *Client) setThreadStatus(ctx context.Context, ref platform.RepoRef, number int, threadID, status string) error {
	id, err := parseThreadID(threadID)
	if err != nil {
		return err
	}
	u, err := c.prURL(ref, number)
	if err != nil {
		return err
	}
	_, err = request[thread](ctx, c, http.MethodPatch, u+"/threads/"+strconv.FormatInt(id, 10), struct {
		Status string `json:"status"`
	}{status})
	return err
}

func (c *Client) ResolveDiffReviewThread(ctx context.Context, ref platform.RepoRef, number int, threadID string) error {
	return c.setThreadStatus(ctx, ref, number, threadID, "fixed")
}

func (c *Client) UnresolveDiffReviewThread(ctx context.Context, ref platform.RepoRef, number int, threadID string) error {
	return c.setThreadStatus(ctx, ref, number, threadID, "active")
}

func (c *Client) ListMergeRequestReviewThreads(ctx context.Context, ref platform.RepoRef, number int) ([]platform.MergeRequestReviewThread, error) {
	u, err := c.prURL(ref, number)
	if err != nil {
		return nil, err
	}
	rows, err := request[listPage[thread]](ctx, c, http.MethodGet, u+"/threads", nil)
	if err != nil {
		return nil, err
	}
	web := c.webURL(ref)
	out := []platform.MergeRequestReviewThread{}
	// One row per comment, replies included, all on the thread's lines (as Bitbucket does).
	for _, t := range rows.Value {
		r, ok := t.inlineRange()
		if !ok {
			continue
		}
		id := strconv.FormatInt(t.ID, 10)
		for _, cm := range t.Comments {
			if cm.IsDeleted || cm.CommentType != "text" {
				continue
			}
			packed, err := packCommentID(t.ID, cm.ID)
			if err != nil {
				return nil, platform.ProviderContract(c.Platform(), c.host, "comment id", err)
			}
			out = append(out, platform.MergeRequestReviewThread{
				Repo: ref, MergeRequestNumber: number, ProviderThreadID: id, ProviderCommentID: strconv.FormatInt(packed, 10),
				Body: cm.Content, AuthorLogin: cm.Author.UniqueName, Range: r, CreatedAt: cm.Published.UTC(), UpdatedAt: t.LastUpdated.UTC(),
				// unverified: the discussionId deep link is not in the REST reference
				DirectURL: web + "/pullrequest/" + strconv.Itoa(number) + "?discussionId=" + url.QueryEscape(id),
				Resolved:  resolvedStatuses[t.Status],
			})
		}
	}
	return out, nil
}

// inlineRange is the lines a live thread is anchored to; PR-level and
// file-level threads have none and stay timeline comments.
func (t thread) inlineRange() (platform.DiffReviewLineRange, bool) {
	if t.IsDeleted || t.ThreadContext == nil {
		return platform.DiffReviewLineRange{}, false
	}
	return t.ThreadContext.lineRange()
}

var resolvedStatuses = map[string]bool{"fixed": true, "wontFix": true, "closed": true, "byDesign": true}

// lineRange prefers the right (new) side; a left-only anchor is a LEFT thread.
func (tc threadContext) lineRange() (platform.DiffReviewLineRange, bool) {
	start, end, side := tc.RightFileStart, tc.RightFileEnd, "RIGHT"
	if start == nil || end == nil {
		start, end, side = tc.LeftFileStart, tc.LeftFileEnd, "LEFT"
	}
	if start == nil || end == nil {
		return platform.DiffReviewLineRange{}, false
	}
	r := platform.DiffReviewLineRange{Path: strings.TrimPrefix(tc.FilePath, "/"), Side: side, Line: end.Line}
	if side == "RIGHT" {
		r.NewLine = &end.Line
	} else {
		r.OldLine = &end.Line
	}
	if start.Line != end.Line {
		r.StartLine = &start.Line
	}
	return r, true
}

func (*Client) CreateIssueComment(context.Context, platform.RepoRef, int, string) (platform.IssueEvent, error) {
	return platform.IssueEvent{}, &platform.Error{Code: platform.ErrCodeUnsupportedCapability}
}

func (*Client) EditIssueComment(context.Context, platform.RepoRef, int, int64, string) (platform.IssueEvent, error) {
	return platform.IssueEvent{}, &platform.Error{Code: platform.ErrCodeUnsupportedCapability}
}

func (*Client) DeleteIssueComment(context.Context, platform.RepoRef, int, int64) error {
	return &platform.Error{Code: platform.ErrCodeUnsupportedCapability}
}

var (
	_ platform.CommentMutator                 = (*Client)(nil)
	_ platform.ThreadReplier                  = (*Client)(nil)
	_ platform.DiffReviewThreadResolver       = (*Client)(nil)
	_ platform.MergeRequestReviewThreadReader = (*Client)(nil)
)

var errNoComment = errors.New("thread has no comments")
