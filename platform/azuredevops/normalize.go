package azuredevops

import (
	"cmp"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/forge/platform"
)

// packCommentID folds a thread and comment id into one stable event ID. Azure
// numbers comments from 1 within each thread, so the comment id alone collides.
// The comment id takes the high bits and is capped below 2^21 so the packed id
// stays under 2^53, the browser's safe-integer limit, even for the large
// organization-wide thread ids.
func packCommentID(threadID, commentID int64) (int64, error) {
	if threadID < 1 || commentID < 1 || threadID > math.MaxInt32 || commentID >= 1<<21 {
		return 0, &platform.Error{Code: platform.ErrCodeInvalidArgument, Field: "comment_id"}
	}
	return commentID<<32 | threadID, nil
}

func unpackCommentID(id int64) (threadID, commentID int64, err error) {
	threadID, commentID = id&0xFFFFFFFF, id>>32
	if threadID < 1 || commentID < 1 || threadID > math.MaxInt32 || commentID >= 1<<21 {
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
		ID         string `json:"id"`
		UniqueName string `json:"uniqueName"`
		Vote       int    `json:"vote"`
	} `json:"reviewers"`
	// Set only when the source branch lives in a fork.
	ForkSource struct {
		Repository struct {
			RemoteURL string `json:"remoteUrl"`
		} `json:"repository"`
	} `json:"forkSource"`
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
		URL: cmp.Or(p.Repository.WebURL, ref.WebURL, webURL(ref)) + "/pullrequest/" + strconv.Itoa(p.ID), Title: p.Title, Body: p.Description,
		Author: p.CreatedBy.UniqueName, AuthorDisplayName: p.CreatedBy.DisplayName, IsDraft: p.IsDraft,
		HeadBranch: strings.TrimPrefix(p.SourceRef, "refs/heads/"), BaseBranch: strings.TrimPrefix(p.TargetRef, "refs/heads/"),
		HeadSHA: p.SourceHead.CommitID, BaseSHA: p.TargetHead.CommitID, HeadRepoCloneURL: cleanCloneURL(cmp.Or(p.ForkSource.Repository.RemoteURL, p.Repository.RemoteURL)),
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

// vote is the identity's current vote; 0 when it is not a reviewer.
func (p pullRequest) vote(id string) int {
	for _, r := range p.Reviewers {
		if strings.EqualFold(r.ID, id) {
			return r.Vote
		}
	}
	return 0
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
	ID            int64          `json:"id"`
	Status        string         `json:"status"`
	IsDeleted     bool           `json:"isDeleted"`
	LastUpdated   time.Time      `json:"lastUpdatedDate"`
	ThreadContext *threadContext `json:"threadContext,omitzero"`
	Comments      []comment      `json:"comments"`
}

// threadContext anchors a thread to file lines; absent on PR-level threads.
// Lines are 1-based; paths start with "/".
type threadContext struct {
	FilePath       string   `json:"filePath"`
	LeftFileStart  *filePos `json:"leftFileStart,omitzero"`
	LeftFileEnd    *filePos `json:"leftFileEnd,omitzero"`
	RightFileStart *filePos `json:"rightFileStart,omitzero"`
	RightFileEnd   *filePos `json:"rightFileEnd,omitzero"`
}

type filePos struct {
	Line   int `json:"line"`
	Offset int `json:"offset"`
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
		Repo: ref, PlatformID: id, PlatformExternalID: ext, MergeRequestNumber: number, EventType: "issue_comment",
		Author: cm.Author.UniqueName, Body: cm.Content, CreatedAt: cm.Published.UTC(), DedupeKey: "comment:" + ext,
		ThreadID: strconv.FormatInt(t.ID, 10),
		// unverified: the discussionId deep link is not in the REST reference
		DirectURL: webURL + "/pullrequest/" + strconv.Itoa(number) + "?discussionId=" + strconv.FormatInt(t.ID, 10),
	}, nil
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

// latestStatuses keeps the newest (highest id) status per genre/name context:
// Azure services supersede a status by posting another one.
func latestStatuses(all []commitStatus) []commitStatus {
	latest := map[string]commitStatus{}
	order := []string{}
	for _, s := range all {
		key := s.Context.Genre + "/" + s.Context.Name
		old, seen := latest[key]
		if !seen {
			order = append(order, key)
		}
		if !seen || s.ID > old.ID {
			latest[key] = s
		}
	}
	out := make([]commitStatus, 0, len(order))
	for _, k := range order {
		out = append(out, latest[k])
	}
	return out
}

// buildPolicyTypeID is Azure's built-in Build validation policy type.
const buildPolicyTypeID = "0609b952-1397-4640-95ec-e00a01b2c241"

type evaluation struct {
	ID            string `json:"evaluationId"`
	Status        string `json:"status"`
	Configuration struct {
		IsBlocking bool `json:"isBlocking"`
		Type       struct {
			ID          string `json:"id"`
			DisplayName string `json:"displayName"`
		} `json:"type"`
		Settings struct {
			DisplayName string `json:"displayName"`
		} `json:"settings"`
	} `json:"configuration"`
}

func (e evaluation) check(ref platform.RepoRef) platform.CICheck {
	name := e.Configuration.Settings.DisplayName
	if name == "" {
		name = e.Configuration.Type.DisplayName
	}
	check := platform.CICheck{Repo: ref, PlatformExternalID: e.ID, Name: name, App: "Azure DevOps", Status: "queued", Required: e.Configuration.IsBlocking}
	switch e.Status {
	case "running":
		check.Status = "in_progress"
	case "approved":
		check.Status, check.Conclusion = "completed", "success"
	case "rejected", "broken":
		check.Status, check.Conclusion = "completed", "failure"
	case "notApplicable":
		check.Status, check.Conclusion = "completed", "skipped"
	}
	return check
}
