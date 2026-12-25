package cmd

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/astropods/astro-cli/internal/buildinfo"
)

func executeRoot(t *testing.T, args ...string) error {
	t.Helper()
	var stdout, stderr bytes.Buffer
	rootCmd.SetOut(&stdout)
	rootCmd.SetErr(&stderr)
	rootCmd.SetArgs(args)
	t.Cleanup(func() {
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		rootCmd.SetArgs(nil)
	})
	return rootCmd.Execute()
}

func TestParentCmdsRejectUnknownSubcommands(t *testing.T) {
	setupVersionCheckTest(t, nil)
	buildinfo.BuildType = buildinfo.BuildTypeDev // no upgrade hint, no request
	bin := buildinfo.BinaryName
	cases := []struct {
		args  []string
		group string
		want  []string
	}{
		{args: []string{"bp", "validate"}, group: bin + " blueprint"}, // validate moved to `spec`
		{args: []string{"spec", "foo-not-real"}, group: bin + " spec"},
		{args: []string{"frobnicate"}, group: bin},
		{args: []string{"agnt"}, group: bin, want: []string{"agent"}},
		// agent, agent keys, eval and dataset printed their help and exited 0, so a
		// command from a newer release looked like a missing feature.
		{args: []string{"agent", "frobnicate"}, group: bin + " agent"},
		{args: []string{"agent", "lst"}, group: bin + " agent", want: []string{"get", "list"}},
		{args: []string{"agent", "keys", "frobnicate"}, group: bin + " agent keys"},
		{args: []string{"eval", "frobnicate"}, group: bin + " eval"},
		{args: []string{"dataset", "frobnicate"}, group: bin + " dataset"},
	}

	for _, tc := range cases {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			err := executeRoot(t, tc.args...)

			require.Error(t, err)
			assert.Equal(t, errUnknownCommand(tc.group, tc.args[len(tc.args)-1], tc.want, "").Error(), err.Error())
		})
	}
}

func TestParentCmdsShowHelpWithNoSubcommand(t *testing.T) {
	setupVersionCheckTest(t, nil)
	buildinfo.BuildType = buildinfo.BuildTypeDev
	for _, args := range [][]string{{"agent"}, {"agent", "keys"}, {"eval"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			require.NoError(t, executeRoot(t, args...))
		})
	}
}

// Every command group that takes no arguments of its own, also one added later,
// must use subcommandArgs, or an unknown subcommand prints help and exits 0 or
// gets no upgrade hint. A group such as `gateway policy <provider>` takes an
// argument and keeps its own Args.
func TestEveryCommandGroupRejectsUnknownSubcommands(t *testing.T) {
	want := reflect.ValueOf(subcommandArgs).Pointer()
	noArgs := reflect.ValueOf(cobra.NoArgs).Pointer()
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			walk(sub)
		}
		if !c.HasSubCommands() || c.Name() == "help" {
			return
		}
		require.NotNil(t, c.Args, "%s has no Args", c.CommandPath())
		got := reflect.ValueOf(c.Args).Pointer()
		assert.NotEqual(t, noArgs, got, "%s must use subcommandArgs, not cobra.NoArgs", c.CommandPath())
		if got == want {
			assert.NotNil(t, c.RunE, "%s must use runGroupHelp", c.CommandPath())
		}
	}
	walk(rootCmd)
}

func TestUnknownCommandSuggestsUpgradeWhenNewerReleaseExists(t *testing.T) {
	srv := httptest.NewServer(versionHandler(t, "9.9.9"))
	defer srv.Close()
	setupVersionCheckTest(t, srv)
	buildinfo.Version = "0.41.0"

	err := executeRoot(t, "agent", "frobnicate")

	require.Error(t, err)
	assert.Equal(t, errUnknownCommand(buildinfo.BinaryName+" agent", "frobnicate", nil, "9.9.9").Error(), err.Error())
}

func TestUnknownCommandSkipsUpgradeWhenCurrent(t *testing.T) {
	srv := httptest.NewServer(versionHandler(t, "0.41.0"))
	defer srv.Close()
	setupVersionCheckTest(t, srv)
	buildinfo.Version = "0.41.0"

	err := executeRoot(t, "agent", "frobnicate")

	require.Error(t, err)
	assert.Equal(t, errUnknownCommand(buildinfo.BinaryName+" agent", "frobnicate", nil, "").Error(), err.Error())
}

func TestUnknownCommandSkipsUpgradeWhenOffline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	setupVersionCheckTest(t, srv)
	buildinfo.Version = "0.41.0"

	err := executeRoot(t, "agent", "frobnicate")

	require.Error(t, err)
	assert.Equal(t, errUnknownCommand(buildinfo.BinaryName+" agent", "frobnicate", nil, "").Error(), err.Error())
}

// A --non-interactive run (CI, ast mcp) must not wait on the network: it uses
// the cache, at any age, and makes no request.
func TestUnknownCommandNonInteractiveMakesNoRequest(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		_, _ = w.Write([]byte("9.9.9"))
	}))
	defer srv.Close()
	setupVersionCheckTest(t, srv)
	buildinfo.Version = "0.41.0"
	require.NoError(t, rootCmd.PersistentFlags().Set(nonInteractiveFlag, "true"))
	t.Cleanup(func() { _ = rootCmd.PersistentFlags().Set(nonInteractiveFlag, "false") })

	err := executeRoot(t, "agent", "frobnicate")
	require.Error(t, err)
	assert.Equal(t, errUnknownCommand(buildinfo.BinaryName+" agent", "frobnicate", nil, "").Error(), err.Error())

	saveVersionCache(&versionCache{LastChecked: time.Now().Add(-48 * time.Hour), LatestVersion: "9.9.9"})
	err = executeRoot(t, "agent", "frobnicate")
	require.Error(t, err)
	assert.Equal(t, errUnknownCommand(buildinfo.BinaryName+" agent", "frobnicate", nil, "9.9.9").Error(), err.Error())
	assert.Zero(t, requests)
}

func TestErrUnknownCommand(t *testing.T) {
	origVersion := buildinfo.Version
	buildinfo.Version = "0.41.0"
	t.Cleanup(func() { buildinfo.Version = origVersion })
	bin := buildinfo.BinaryName

	cases := []struct {
		name        string
		suggestions []string
		latest      string
		want        string
	}{
		{
			name: "no suggestion, up to date",
			want: `Unknown command "frob" for "` + bin + ` agent". Run ` + "`" + bin + ` agent --help` + "`" + ` to see its commands.`,
		},
		{
			name:        "suggestions, up to date",
			suggestions: []string{"list", "get"},
			want:        `Unknown command "frob" for "` + bin + ` agent". Did you mean ` + "`" + bin + " agent list` or `" + bin + " agent get`?",
		},
		{
			name:   "newer release",
			latest: "0.42.0",
			want: `Unknown command "frob" for "` + bin + ` agent". This CLI is 0.41.0 and 0.42.0 is out, so the command can be in the newer release. ` +
				"Run `" + bin + " upgrade`, then run the command again.",
		},
		{
			name:        "suggestion and newer release",
			suggestions: []string{"list"},
			latest:      "0.42.0",
			want: `Unknown command "frob" for "` + bin + ` agent". This CLI is 0.41.0 and 0.42.0 is out, so the command can be in the newer release. ` +
				"Did you mean `" + bin + " agent list`? If not, run `" + bin + " upgrade`, then run the command again.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := errUnknownCommand(bin+" agent", "frob", tc.suggestions, tc.latest)
			assert.Equal(t, tc.want, e.Error())
			// Telemetry counts an unknown command as a user error, as it did
			// when Cobra's own "unknown command" error reached it.
			assert.True(t, e.UserError())
		})
	}
}
