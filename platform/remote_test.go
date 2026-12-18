package platform

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBitbucketDataCenterRemoteIdentity(t *testing.T) {
	ref := RepoRef{Platform: KindBitbucket, Host: "code.example.test:8443", Owner: "PROJECT", Name: "repo"}
	for _, remote := range []string{"https://code.example.test:8443/scm/PROJECT/repo.git", "ssh://git@code.example.test:7999/PROJECT/repo.git"} {
		require.NoError(t, ValidateRemoteIdentity(ref, remote))
		require.Equal(t, "PROJECT/repo", RemoteRepoPath(ref.Platform, ref.Host, remote))
	}
	for _, remote := range []string{"https://code.example.test:9443/scm/PROJECT/repo.git", "ssh://git@other.example.test:7999/PROJECT/repo.git", "https://code.example.test:8443/scm/OTHER/repo.git"} {
		require.Error(t, ValidateRemoteIdentity(ref, remote))
	}
	require.Error(t, ValidateRemoteIdentity(RepoRef{Platform: KindBitbucket, Host: DefaultBitbucketHost, Owner: "PROJECT", Name: "repo"}, "https://bitbucket.org/scm/PROJECT/repo.git"))
}

func TestDefaultCloneURLUsesEachProvidersHTTPRoute(t *testing.T) {
	tests := map[string]struct {
		kind     Kind
		host     string
		repoPath string
		want     string
	}{
		"github":               {KindGitHub, "github.com", "acme/widget", "https://github.com/acme/widget.git"},
		"gitlab nested":        {KindGitLab, "gitlab.example.com", "group/sub/widget", "https://gitlab.example.com/group/sub/widget.git"},
		"bitbucket cloud":      {KindBitbucket, DefaultBitbucketHost, "team/widget", "https://bitbucket.org/team/widget.git"},
		"bitbucket datacenter": {KindBitbucket, "bitbucket.example.com", "PROJ/widget", "https://bitbucket.example.com/scm/PROJ/widget.git"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got := DefaultCloneURL(tt.kind, tt.host, tt.repoPath)

			require.Equal(t, tt.want, got)
			require.Equal(t, tt.repoPath, RemoteRepoPath(tt.kind, tt.host, got))
		})
	}
}

func TestAzureDevOpsRemotes(t *testing.T) {
	ref := RepoRef{Platform: KindAzureDevOps, Host: DefaultAzureDevOpsHost, Owner: "example-org/Example Project", Name: "widgets"}
	for _, remote := range []string{
		"https://example-org@dev.azure.com/example-org/Example%20Project/_git/widgets",
		"https://dev.azure.com/example-org/Example%20Project/_git/widgets",
		"git@ssh.dev.azure.com:v3/example-org/Example%20Project/widgets",
		"ssh://git@ssh.dev.azure.com/v3/example-org/Example%20Project/widgets",
		"https://DEV.AZURE.COM/example-org/Example%20Project/_git/widgets",
	} {
		t.Run(remote, func(t *testing.T) {
			require.Equal(t, "example-org/Example Project/widgets", RemoteRepoPath(KindAzureDevOps, DefaultAzureDevOpsHost, remote))
			require.NoError(t, ValidateRemoteHost(KindAzureDevOps, DefaultAzureDevOpsHost, remote))
			require.NoError(t, ValidateRemoteIdentity(ref, remote))
		})
	}
	require.Error(t, ValidateRemoteIdentity(ref, "https://dev.azure.com/example-org/Other/_git/widgets"))
	require.Equal(t, "https://dev.azure.com/example-org/Example%20Project/_git/widgets",
		DefaultCloneURL(KindAzureDevOps, DefaultAzureDevOpsHost, "example-org/Example Project/widgets"))
}

func TestAzureDevOpsRemotesRejectForeignHosts(t *testing.T) {
	ref := RepoRef{Platform: KindAzureDevOps, Host: DefaultAzureDevOpsHost, Owner: "example-org/Example Project", Name: "widgets"}
	for _, remote := range []string{
		"https://github.com/example-org/Example%20Project/_git/widgets",
		"https://evil.example/dev.azure.com/example-org/Example%20Project/_git/widgets",
		"git@ssh.github.com:v3/example-org/Example%20Project/widgets",
	} {
		t.Run(remote, func(t *testing.T) {
			require.Error(t, ValidateRemoteHost(KindAzureDevOps, DefaultAzureDevOpsHost, remote))
			require.Error(t, ValidateRemoteIdentity(ref, remote))
		})
	}
}

func TestAzureDevOpsRemotesRejectAuthorityChanges(t *testing.T) {
	ref := RepoRef{Platform: KindAzureDevOps, Host: DefaultAzureDevOpsHost, Owner: "example-org/Example Project", Name: "widgets"}
	for _, remote := range []string{
		"https://dev.azure.com:8443/example-org/Example%20Project/_git/widgets",
		"https://dev.azure.com/example-org/Example%20Project/_git/widgets#x",
	} {
		t.Run(remote, func(t *testing.T) {
			require.Error(t, ValidateRemoteHost(KindAzureDevOps, DefaultAzureDevOpsHost, remote))
			require.Error(t, ValidateRemoteIdentity(ref, remote))
		})
	}
}
