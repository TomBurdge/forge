package platform

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCloneRepoIdentity(t *testing.T) {
	assert := assert.New(t)

	assert.Equal(
		"github/github.com/fork/widget",
		CloneRepoIdentity("github", "", " git@GitHub.com:Fork/Widget.git "),
	)
	assert.Equal(
		"github/github.com/fork/widget",
		CloneRepoIdentity("github", "", "https://token@github.com/Fork/Widget/"),
	)
	assert.Equal(
		"github/github.com/fork/widget",
		CloneRepoIdentity("github", "", "ssh://git@github.com:22/Fork/Widget.git"),
	)
	assert.Equal(
		"github/ghe.example.com:8443/fork/widget",
		CloneRepoIdentity("github", "", "https://ghe.example.com:8443/Fork/Widget.git"),
	)
	assert.Equal(
		"gitlab/gitlab.com/group/subgroup/project",
		CloneRepoIdentity("gitlab", "", "https://gitlab.com/Group/Subgroup/Project.git"),
	)
	assert.Equal(
		"gitlab/gitlab.com/group/subgroup/project",
		CloneRepoIdentity("gitlab", "", "git@gitlab.com:Group/Subgroup/Project.git"),
	)
	assert.NotEqual(
		CloneRepoIdentity("github", "", "https://forge.example/acme/widget.git"),
		CloneRepoIdentity("gitlab", "", "https://forge.example/acme/widget.git"),
	)
	assert.Empty(CloneRepoIdentity("github", "", "/tmp/workspace/remote.git"))
	assert.Empty(CloneRepoIdentity("github", "", "not a clone url"))
}

func TestPlatformHostIdentity(t *testing.T) {
	assert := assert.New(t)

	assert.Equal("ghe.example.com:8443", PlatformHostIdentity("GHE.example.com:8443"))
	assert.Equal("ghe.example.com", PlatformHostIdentity("ghe.example.com:443"))
	assert.Equal("ghe.example.com", PlatformHostIdentity("ghe.example.com"))
}

func TestAzureDevOpsHeadRepo(t *testing.T) {
	const owner, name = "example-org/Example Project", "widgets"
	for _, same := range []string{
		"https://example-org@dev.azure.com/example-org/Example%20Project/_git/widgets",
		"git@ssh.dev.azure.com:v3/example-org/Example%20Project/widgets",
	} {
		assert.Nil(t, HeadRepo("azuredevops", "dev.azure.com", owner, name, same), same)
		assert.Equal(t, HeadRepoKindSameRepo, ClassifyHeadRepo("azuredevops", "dev.azure.com", owner, name, same), same)
	}
	for _, fork := range []string{
		"https://dev.azure.com/example-org/Example%20Project/_git/widgets-fork",
		"https://dev.azure.com/example-org/Other/_git/widgets",
	} {
		got := HeadRepo("azuredevops", "dev.azure.com", owner, name, fork)
		if assert.NotNil(t, got, fork) {
			assert.Equal(t, fork, *got)
		}
		assert.Equal(t, HeadRepoKindFork, ClassifyHeadRepo("azuredevops", "dev.azure.com", owner, name, fork), fork)
	}
	assert.Equal(t, HeadRepoKindUnknown, ClassifyHeadRepo("azuredevops", "dev.azure.com", owner, name, "https://other.example.com/o/p/_git/widgets"))
}
