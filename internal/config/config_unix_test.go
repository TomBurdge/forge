//go:build !windows

package config

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/tokenauth"
)

func fakeCLIPath(dir, name string) string {
	return filepath.Join(dir, name)
}

func fakeGHCLIScript(t *testing.T, opts fakeGHCLIOptions) string {
	t.Helper()
	script := "#!/bin/sh\n"
	script += "printf '%s\\n' \"$*\" >> \"$FAKE_GH_ARGV\"\n"
	if opts.SleepSeconds > 0 {
		// exec replaces the shell so there's no orphaned child
		// holding stdout open after the parent gets SIGKILL'd by
		// CommandContext; without exec, cmd.Output() blocks for
		// the full sleep duration even after the shell is dead.
		// SleepSeconds is therefore terminal in the script: any
		// stderr/stdout/exit configured below is unreachable when
		// SleepSeconds > 0, by design (the test stops the helper
		// via context timeout, not by letting the fake finish).
		sleepBin := resolveSleepBinary(t)
		script += fmt.Sprintf("exec %s %d\n", sleepBin, opts.SleepSeconds)
	}
	if opts.Stderr != "" {
		script += "printf '%s\\n' " + shellSingleQuote(opts.Stderr) + " 1>&2\n"
	}
	if opts.Stdout != "" {
		script += "printf '%s\\n' " + shellSingleQuote(opts.Stdout) + "\n"
	}
	script += fmt.Sprintf("exit %d\n", opts.ExitCode)
	return script
}

func fakeGHCLIRejectHostnameThenBareScript() string {
	return `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_GH_ARGV"
case "$*" in
*--hostname*)
	printf 'unknown flag: --hostname\n' 1>&2
	exit 2
	;;
*)
	printf 'gh-secret-bare\n'
	exit 0
	;;
esac
`
}

func fakeGHCLIRejectHostnameScript() string {
	return `#!/bin/sh
printf '%s\n' "$*" >> "$FAKE_GH_ARGV"
printf 'unknown flag: --hostname\n' 1>&2
exit 2
`
}

func resolveSleepBinary(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("sleep")
	if err != nil {
		t.Skipf("sleep binary not found: %v", err)
	}
	return shellSingleQuote(path)
}

// shellSingleQuote escapes s for safe inclusion inside single quotes
// in a /bin/sh script.
func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// setFakeAzCLI installs a fake `az` that records argv and the
// AZURE_CORE_ONLY_SHOW_ERRORS value, then prints stdout and exits with code.
func setFakeAzCLI(t *testing.T, stdout string, code int) (argvPath string) {
	t.Helper()
	dir := t.TempDir()
	argvPath = filepath.Join(dir, "argv")
	script := "#!/bin/sh\n" +
		"printf '%s|%s\\n' \"$*\" \"$AZURE_CORE_ONLY_SHOW_ERRORS\" > " + shellSingleQuote(argvPath) + "\n" +
		"printf '%s' " + shellSingleQuote(stdout) + "\n" +
		fmt.Sprintf("exit %d\n", code)
	writeFakeCLI(t, dir, "az", script)
	return argvPath
}

func TestAzureCLITokenForHost(t *testing.T) {
	cand := tokenauth.Candidate{Kind: tokenauth.SourceKindAzureCLI, Host: "dev.azure.com"}

	t.Run("valid json", func(t *testing.T) {
		argvPath := setFakeAzCLI(t,
			`{"accessToken":"eyJ.a.b","expires_on":1797588557,"tokenType":"Bearer"}`, 0)
		token, exp, err := AzureCLITokenForHost(t.Context(), cand)
		require.NoError(t, err)
		assert.Equal(t, "eyJ.a.b", token)
		assert.True(t, time.Unix(1797588557, 0).Equal(exp))
		argv, err := os.ReadFile(argvPath)
		require.NoError(t, err)
		assert.Equal(t,
			"account get-access-token --resource 499b84ac-1321-427f-aa17-267ca6975798 -o json|true\n",
			string(argv))
	})
	t.Run("exit status 1", func(t *testing.T) {
		setFakeAzCLI(t, `{"accessToken":"eyJ.a.b","expires_on":1797588557}`, 1)
		token, exp, err := AzureCLITokenForHost(t.Context(), cand)
		require.NoError(t, err)
		assert.Empty(t, token)
		assert.True(t, exp.IsZero())
	})
	t.Run("not json", func(t *testing.T) {
		setFakeAzCLI(t, "please log in", 0)
		token, exp, err := AzureCLITokenForHost(t.Context(), cand)
		require.NoError(t, err)
		assert.Empty(t, token)
		assert.True(t, exp.IsZero())
	})
	t.Run("foreign host runs nothing", func(t *testing.T) {
		argvPath := setFakeAzCLI(t, `{"accessToken":"eyJ.a.b","expires_on":1797588557}`, 0)
		token, exp, err := AzureCLITokenForHost(t.Context(),
			tokenauth.Candidate{Kind: tokenauth.SourceKindAzureCLI, Host: "example.com"})
		require.NoError(t, err)
		assert.Empty(t, token)
		assert.True(t, exp.IsZero())
		assert.NoFileExists(t, argvPath)
	})
}

func TestAzureCLITokenForHostIsBoundedByTimeout(t *testing.T) {
	// Like the real az wrapper, the script keeps a child holding stdout open
	// after it is killed; without WaitDelay Output() would wait for that child.
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	writeFakeCLI(t, dir, "az", "#!/bin/sh\n: > "+shellSingleQuote(started)+"\n"+resolveSleepBinary(t)+" 30\n")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		token, exp, err := AzureCLITokenForHost(ctx,
			tokenauth.Candidate{Kind: tokenauth.SourceKindAzureCLI, Host: "dev.azure.com"})
		assert.NoError(t, err)
		assert.Empty(t, token)
		assert.True(t, exp.IsZero())
	}()
	require.Eventually(t, func() bool { _, err := os.Stat(started); return err == nil },
		5*time.Second, 10*time.Millisecond)
	cancel()
	require.Eventually(t, func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}, 5*time.Second, 10*time.Millisecond, "AzureCLITokenForHost was not bounded by context cancellation")
}
