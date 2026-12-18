package platform

import (
	"testing"
	"uuid"

	"github.com/stretchr/testify/assert"
)

func TestRepositoryIdentityValidUUIDProviders(t *testing.T) {
	assert := assert.New(t)
	id := RepositoryUUIDKey(uuid.MustParse("11111111-2222-3333-4444-555555555555"))
	n := RepositoryIDKey(42)
	assert.True(RepositoryIdentity{Provider: "azuredevops", PlatformHost: "dev.azure.com", Key: id}.Valid())
	assert.False(RepositoryIdentity{Provider: "azuredevops", PlatformHost: "dev.azure.com", Key: n}.Valid())
	assert.True(RepositoryIdentity{Provider: "bitbucket", PlatformHost: "bitbucket.org", Key: id}.Valid())
	assert.True(RepositoryIdentity{Provider: "bitbucket", PlatformHost: "bitbucket.example.com", Key: n}.Valid())
	assert.False(RepositoryIdentity{Provider: "github", PlatformHost: "github.com", Key: id}.Valid())
	assert.True(UsesUUIDRepositoryKey("azuredevops", "dev.azure.com"))
	assert.False(UsesUUIDRepositoryKey("bitbucket", "bitbucket.example.com"))
}
