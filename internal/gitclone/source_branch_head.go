package gitclone

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"go.kenn.io/forge/platform"
)

// FetchSourceBranchMergeRequestHead fetches and checks the head observed by the
// API for providers without a fetchable PR head ref (Bitbucket, Azure DevOps).
// Bitbucket Data Center's private PR ref is only an optimization: missing or
// stale refs fall back to the source branch. Other hosts require the source branch.
func (m *Manager) FetchSourceBranchMergeRequestHead(
	ctx context.Context, platformName, host, owner, name string, number int,
	sourceURL, branch, expectedSHA string,
) error {
	if number <= 0 || expectedSHA == "" {
		return errors.New("pull request number and expected head are required")
	}
	dir, err := m.clonePathForContext(ctx, platformName, host, owner, name)
	if err != nil {
		return err
	}
	destination := "refs/forge/" + platformName + "/pull-requests/" + strconv.Itoa(number) + "/head"
	verify := func() error {
		out, err := m.git(ctx, dir, "rev-parse", "--verify", destination+"^{commit}")
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(out)) != expectedSHA {
			return fmt.Errorf("%w: fetched source branch head differs from API snapshot", platform.ErrStaleState)
		}
		return nil
	}
	if platformName == string(platform.KindBitbucket) && host != platform.DefaultBitbucketHost {
		ref := "refs/pull-requests/" + strconv.Itoa(number) + "/from"
		_, err = withFetchLock(ctx, dir, func(ctx context.Context) ([]byte, error) {
			return m.RunGitForRepo(ctx, platformName, host, owner, name, dir, "fetch", "--no-tags", "--recurse-submodules=no", "origin", "+"+ref+":"+destination)
		})
		if err == nil && verify() == nil {
			m.maybeRunMaintenance(ctx, dir)
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if branch == "" {
		return errors.New("source branch is unavailable")
	}
	ref := "refs/heads/" + branch
	if _, err := m.git(ctx, dir, "check-ref-format", ref); err != nil {
		return fmt.Errorf("invalid source branch: %w", err)
	}
	args := []string{"fetch", "--no-tags", "--recurse-submodules=no"}
	if sourceURL == "" {
		_, err = withFetchLock(ctx, dir, func(ctx context.Context) ([]byte, error) {
			return m.RunGitForRepo(ctx, platformName, host, owner, name, dir, append(args, "origin", "+"+ref+":"+destination)...)
		})
	} else {
		_, err = withFetchLock(ctx, dir, func(ctx context.Context) ([]byte, error) {
			return m.RunGitForRemote(ctx, platformName, host, sourceURL, dir, append(args, sourceURL, "+"+ref+":"+destination)...)
		})
	}
	if err != nil {
		return fmt.Errorf("fetch source branch: %w", err)
	}
	if err := verify(); err != nil {
		return err
	}
	m.maybeRunMaintenance(ctx, dir)
	return nil
}
