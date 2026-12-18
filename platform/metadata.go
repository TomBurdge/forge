package platform

import (
	"fmt"
	"regexp"
	"strings"
)

type Metadata struct {
	Kind               Kind
	Label              string
	DefaultHost        string
	AllowNestedOwner   bool
	LowercaseRepoNames bool
	// AllowSpacesInPath permits interior U+0020 in owner and name segments.
	AllowSpacesInPath bool
	// OwnerDepth fixes the owner segment count; 0 is unrestricted.
	OwnerDepth int
}

var validKindRe = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

var builtInMetadata = map[Kind]Metadata{
	KindBitbucket: {Kind: KindBitbucket, Label: "Bitbucket", DefaultHost: DefaultBitbucketHost},
	KindAzureDevOps: {
		Kind:              KindAzureDevOps,
		Label:             "Azure DevOps",
		DefaultHost:       DefaultAzureDevOpsHost,
		AllowNestedOwner:  true,
		AllowSpacesInPath: true,
		OwnerDepth:        2,
	},
	KindGitHub: {
		Kind:               KindGitHub,
		Label:              "GitHub",
		DefaultHost:        DefaultGitHubHost,
		AllowNestedOwner:   false,
		LowercaseRepoNames: true,
	},
	KindGitLab: {
		Kind:             KindGitLab,
		Label:            "GitLab",
		DefaultHost:      DefaultGitLabHost,
		AllowNestedOwner: true,
	},
	KindForgejo: {
		Kind:             KindForgejo,
		Label:            "Forgejo",
		DefaultHost:      DefaultForgejoHost,
		AllowNestedOwner: false,
	},
	KindGitea: {
		Kind:             KindGitea,
		Label:            "Gitea",
		DefaultHost:      DefaultGiteaHost,
		AllowNestedOwner: false,
	},
}

func NormalizeKind(raw string) (Kind, error) {
	kind := Kind(strings.ToLower(strings.TrimSpace(raw)))
	if kind == "" {
		return KindGitHub, nil
	}
	switch kind {
	case "gh":
		return KindGitHub, nil
	case "gl":
		return KindGitLab, nil
	case "fj":
		return KindForgejo, nil
	case "tea":
		return KindGitea, nil
	case "ado":
		return KindAzureDevOps, nil
	case KindGitHub, KindGitLab, KindForgejo, KindGitea, KindBitbucket, KindAzureDevOps:
		return kind, nil
	}
	if !validKindRe.MatchString(string(kind)) {
		return "", fmt.Errorf("unsupported platform %q", raw)
	}
	return kind, nil
}

func MetadataFor(kind Kind) (Metadata, bool) {
	kind, err := NormalizeKind(string(kind))
	if err != nil {
		return Metadata{}, false
	}
	meta, ok := builtInMetadata[kind]
	return meta, ok
}

func DefaultHost(kind Kind) (string, bool) {
	meta, ok := MetadataFor(kind)
	if !ok || meta.DefaultHost == "" {
		return "", false
	}
	return meta.DefaultHost, true
}

func HostOrDefault(kind Kind, host string) (string, bool) {
	host = strings.TrimSpace(host)
	if host != "" {
		return host, true
	}
	return DefaultHost(kind)
}

func AllowsNestedOwner(kind Kind) bool {
	meta, ok := MetadataFor(kind)
	if !ok {
		return true
	}
	return meta.AllowNestedOwner
}

func LowercaseRepoNames(kind Kind) bool {
	meta, ok := MetadataFor(kind)
	return ok && meta.LowercaseRepoNames
}

// UsesSourceBranchHeadRef reports whether the provider has no server-side
// ref for a merge request head, so a local ref is filled from the source branch.
func UsesSourceBranchHeadRef(kind Kind) bool {
	normalized, err := NormalizeKind(string(kind))
	return err == nil && (normalized == KindBitbucket || normalized == KindAzureDevOps)
}

// MergeRequestHeadRef returns the ref used to store a merge request's
// head commit on the given platform: GitLab serves
// refs/merge-requests/<n>/head, while GitHub, Forgejo, and Gitea serve
// refs/pull/<n>/head. Bitbucket and Azure DevOps use a local ref populated
// from the source branch. Unknown platforms fall back to the refs/pull form.
func MergeRequestHeadRef(kind Kind, number int) string {
	if normalized, err := NormalizeKind(string(kind)); err == nil && normalized == KindGitLab {
		return fmt.Sprintf("refs/merge-requests/%d/head", number)
	}
	if UsesSourceBranchHeadRef(kind) {
		return fmt.Sprintf("refs/pull-requests/%d/from", number)
	}
	return fmt.Sprintf("refs/pull/%d/head", number)
}
