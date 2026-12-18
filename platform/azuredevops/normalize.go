package azuredevops

import (
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/forge/platform"
)

// packCommentID folds a thread and comment id into one stable event ID. Azure
// numbers comments from 1 within each thread, so the comment id alone collides.
func packCommentID(threadID, commentID int64) (int64, error) {
	if threadID < 1 || commentID < 1 || threadID > math.MaxInt32 || commentID > math.MaxInt32 {
		return 0, &platform.Error{Code: platform.ErrCodeInvalidArgument, Field: "comment_id"}
	}
	return threadID<<32 | commentID, nil
}

func unpackCommentID(id int64) (threadID, commentID int64, err error) {
	threadID, commentID = id>>32, id&math.MaxInt32
	if id < 0 || threadID < 1 || commentID < 1 {
		return 0, 0, &platform.Error{Code: platform.ErrCodeInvalidArgument, Field: "comment_id"}
	}
	return threadID, commentID, nil
}

type identity struct {
	UniqueName  string `json:"uniqueName"`
	DisplayName string `json:"displayName"`
}

type commitRef struct {
	CommitID string `json:"commitId"`
}

type pullRequest struct {
	ID          int       `json:"pullRequestId"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Status      string    `json:"status"`
	IsDraft     bool      `json:"isDraft"`
	MergeStatus string    `json:"mergeStatus"`
	CreatedBy   identity  `json:"createdBy"`
	ClosedBy    identity  `json:"closedBy"`
	Created     time.Time `json:"creationDate"`
	Closed      time.Time `json:"closedDate"`
	SourceRef   string    `json:"sourceRefName"`
	TargetRef   string    `json:"targetRefName"`
	SourceHead  commitRef `json:"lastMergeSourceCommit"`
	TargetHead  commitRef `json:"lastMergeTargetCommit"`
	MergeCommit commitRef `json:"lastMergeCommit"`
	Reviewers   []struct {
		UniqueName string `json:"uniqueName"`
		Vote       int    `json:"vote"`
	} `json:"reviewers"`
	Repository struct {
		RemoteURL string `json:"remoteUrl"`
		WebURL    string `json:"webUrl"`
		Project   struct {
			ID string `json:"id"`
		} `json:"project"`
	} `json:"repository"`
}

func (p pullRequest) normalize(ref platform.RepoRef) platform.MergeRequest {
	mr := platform.MergeRequest{
		Repo: ref, PlatformID: int64(p.ID), PlatformExternalID: strconv.Itoa(p.ID), Number: p.ID,
		URL: p.Repository.WebURL + "/pullrequest/" + strconv.Itoa(p.ID), Title: p.Title, Body: p.Description,
		Author: p.CreatedBy.UniqueName, AuthorDisplayName: p.CreatedBy.DisplayName, IsDraft: p.IsDraft,
		HeadBranch: strings.TrimPrefix(p.SourceRef, "refs/heads/"), BaseBranch: strings.TrimPrefix(p.TargetRef, "refs/heads/"),
		HeadSHA: p.SourceHead.CommitID, BaseSHA: p.TargetHead.CommitID, HeadRepoCloneURL: cleanCloneURL(p.Repository.RemoteURL),
		CreatedAt: p.Created.UTC(), UpdatedAt: p.Created.UTC(), LastActivityAt: p.Created.UTC(),
		RequestedReviewers: []string{}, State: "open", MergeableState: "unknown",
	}
	decision := ""
	for _, r := range p.Reviewers {
		mr.RequestedReviewers = append(mr.RequestedReviewers, r.UniqueName)
		// Waiting for the author (-5) or rejected (-10) outranks any approval.
		if r.Vote <= -5 {
			decision = "CHANGES_REQUESTED"
		} else if r.Vote >= 5 && decision == "" {
			decision = "APPROVED"
		}
	}
	mr.ReviewDecision = decision
	switch p.MergeStatus {
	case "succeeded":
		mr.MergeableState = "clean"
	case "conflicts":
		mr.MergeableState = "dirty"
	}
	closed := func() {
		if !p.Closed.IsZero() {
			mr.ClosedAt = new(p.Closed.UTC())
			mr.UpdatedAt, mr.LastActivityAt = p.Closed.UTC(), p.Closed.UTC()
		}
	}
	switch p.Status {
	case "completed":
		mr.State, mr.MergeCommitSHA, mr.MergedBy = "merged", p.MergeCommit.CommitID, p.ClosedBy.UniqueName
		closed()
		mr.MergedAt = mr.ClosedAt
	case "abandoned":
		mr.State = "closed"
		closed()
	}
	return mr
}

func cleanCloneURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.User = nil
	return u.String()
}

// Shared with the review-thread reader.
type thread struct {
	ID        int64     `json:"id"`
	IsDeleted bool      `json:"isDeleted"`
	Comments  []comment `json:"comments"`
}

type comment struct {
	ID          int64     `json:"id"`
	Content     string    `json:"content"`
	CommentType string    `json:"commentType"`
	IsDeleted   bool      `json:"isDeleted"`
	Author      identity  `json:"author"`
	Published   time.Time `json:"publishedDate"`
}

func (c *Client) normalizeEvent(ref platform.RepoRef, webURL string, number int, t thread, cm comment) (platform.MergeRequestEvent, error) {
	id, err := packCommentID(t.ID, cm.ID)
	if err != nil {
		return platform.MergeRequestEvent{}, platform.ProviderContract(c.Platform(), c.host, "comment id", err)
	}
	ext := strconv.FormatInt(id, 10)
	return platform.MergeRequestEvent{
		Repo: ref, PlatformID: id, PlatformExternalID: ext, MergeRequestNumber: number, EventType: "comment",
		Author: cm.Author.UniqueName, Body: cm.Content, CreatedAt: cm.Published.UTC(), DedupeKey: "comment:" + ext,
		ThreadID: strconv.FormatInt(t.ID, 10),
		// unverified: the discussionId deep link is not in the REST reference
		DirectURL: webURL + "/pullrequest/" + strconv.Itoa(number) + "?discussionId=" + strconv.FormatInt(t.ID, 10),
	}, nil
}

// rollUp reduces Azure status and policy states to the shared CI vocabulary.
func rollUp(states []string) string {
	out := ""
	for _, s := range states {
		switch s {
		case "failed", "rejected", "error":
			return "failure"
		case "pending", "queued", "running":
			out = "pending"
		case "succeeded", "approved":
			if out == "" {
				out = "success"
			}
		}
	}
	return out
}

type commitStatus struct {
	ID      int64  `json:"id"`
	State   string `json:"state"`
	Context struct {
		Name  string `json:"name"`
		Genre string `json:"genre"`
	} `json:"context"`
	TargetURL string    `json:"targetUrl"`
	Created   time.Time `json:"creationDate"`
}

func (s commitStatus) check(ref platform.RepoRef) platform.CICheck {
	name := s.Context.Name
	if s.Context.Genre != "" {
		name = s.Context.Genre + "/" + name
	}
	check := platform.CICheck{Repo: ref, PlatformID: s.ID, PlatformExternalID: strconv.FormatInt(s.ID, 10), Name: name, URL: s.TargetURL, App: "Azure DevOps", Status: "queued"}
	if !s.Created.IsZero() {
		check.StartedAt = new(s.Created.UTC())
	}
	switch s.State {
	case "pending":
		check.Status = "in_progress"
	case "succeeded":
		check.Status, check.Conclusion = "completed", "success"
	case "failed", "error":
		check.Status, check.Conclusion = "completed", "failure"
	case "notApplicable":
		check.Status, check.Conclusion = "completed", "skipped"
	}
	return check
}
