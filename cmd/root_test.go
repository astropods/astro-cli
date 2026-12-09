package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/astropods/astro-cli/internal/auth"
	"github.com/astropods/astro-cli/internal/buildinfo"
	"github.com/astropods/astro-cli/internal/envvar"
	"github.com/astropods/astro-cli/internal/telemetry"
)

func TestPrintExecutionErrorFormatsDirtyPushFailure(t *testing.T) {
	var output bytes.Buffer
	printExecutionError(&output, fmt.Errorf("collect metadata: %w", errDirtyWorkingTree))

	require.Equal(t,
		"✗ "+msgDirtyPushBlockedHeadline()+"\n"+
			"→ "+msgDirtyPushBlockedRemediation()+"\n",
		stripANSI(output.String()),
	)
	plain := stripANSI(output.String())
	assert.Equal(t, 1, strings.Count(plain, "Push blocked"), "the failure must be printed exactly once")
}

func TestPrintExecutionErrorKeepsTheTextOfAnUnexplainedFailure(t *testing.T) {
	var output bytes.Buffer
	printExecutionError(&output, errors.New("ordinary failure"))
	assert.Equal(t, "✗ ordinary failure\n", stripANSI(output.String()))
}

func TestResolveSpecPathFromCwd(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(t *testing.T) (cmd *cobra.Command, dir string)
		want    string
		wantErr bool
	}{
		{
			name: "explicit -f uses that path",
			setup: func(t *testing.T) (*cobra.Command, string) {
				dir := t.TempDir()
				_ = touch(filepath.Join(dir, "my-spec.yml"))
				chdirInto(t, dir)
				cmd := runCobra(t, []string{"child", "-f", "my-spec.yml"})
				return cmd, dir
			},
			want: "my-spec.yml",
		},
		{
			name: "default finds first alias",
			setup: func(t *testing.T) (*cobra.Command, string) {
				dir := t.TempDir()
				_ = touch(filepath.Join(dir, "astroai.yml"))
				chdirInto(t, dir)
				cmd := runCobra(t, []string{"child"})
				return cmd, dir
			},
			want: "astroai.yml",
		},
		{
			name: "explicit -f absolute path returns as-is",
			setup: func(t *testing.T) (*cobra.Command, string) {
				absPath := filepath.Join(t.TempDir(), "abs-spec.yml")
				_ = touch(absPath)
				cmd := runCobra(t, []string{"child", "-f", absPath})
				return cmd, absPath
			},
			want: "",
		},
		{
			name: "prefers astropods over astroai over astro",
			setup: func(t *testing.T) (*cobra.Command, string) {
				dir := t.TempDir()
				_ = touch(filepath.Join(dir, "astropods.yml"))
				_ = touch(filepath.Join(dir, "astroai.yml"))
				_ = touch(filepath.Join(dir, "astro.yml"))
				chdirInto(t, dir)
				cmd := runCobra(t, []string{"child"})
				return cmd, dir
			},
			want: "astropods.yml",
		},
		{
			name: "no spec file returns error",
			setup: func(t *testing.T) (*cobra.Command, string) {
				dir := t.TempDir()
				chdirInto(t, dir)
				cmd := runCobra(t, []string{"child"})
				return cmd, dir
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd, dir := tt.setup(t)
			got, err := resolveSpecPathFromCwd(flagString(cmd, "file"))
			if tt.wantErr {
				if err == nil {
					t.Error("expected error, got nil")
				}
				if err != nil && len(SpecFileAliases) > 0 && !strings.Contains(err.Error(), SpecFileAliases[0]) {
					t.Errorf("error should mention aliases; got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			wantPath := tt.want
			if wantPath == "" {
				wantPath = dir
			} else {
				wantPath = filepath.Join(dir, tt.want)
			}
			if !pathsEqual(t, got, wantPath) {
				t.Errorf("got %v, want %v", got, wantPath)
			}
		})
	}
}

func chdirInto(t *testing.T, dir string) {
	t.Helper()
	orig, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })
}

func runCobra(t *testing.T, args []string) *cobra.Command {
	t.Helper()
	root := &cobra.Command{Use: "test"}
	child := &cobra.Command{Use: "child", RunE: func(*cobra.Command, []string) error { return nil }}
	child.Flags().StringP("file", "f", "", "")
	root.AddCommand(child)
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	return child
}

func pathsEqual(t *testing.T, got, want string) bool {
	t.Helper()
	gotCanon, _ := filepath.EvalSymlinks(got)
	wantCanon, _ := filepath.EvalSymlinks(want)
	return gotCanon == wantCanon
}

func touch(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	return f.Close()
}

func TestPrintExecutionErrorTellsAnAppWhenTheCommandNeedsAPerson(t *testing.T) {
	memberOnly := newAPIError(http.StatusForbidden, []byte(`{"error":"this endpoint requires a signed-in member"}`))
	scopeDenied := newAPIError(http.StatusForbidden, []byte(`{"error":"permission denied","code":"AUTHORIZATION_DENIED","action":"deployment:read"}`))
	tests := []struct {
		name     string
		machine  bool
		err      error
		wantHint bool
	}{
		{"app on a member-only route", true, memberOnly, true},
		{"app refused a scope it lacks", true, scopeDenied, false},
		{"person on a member-only route", false, memberOnly, false},
		{"app with a non-auth failure", true, errors.New("ordinary failure"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.machine {
				auth.SetMachineCredentialsOverride("client_01", "secret")
			} else {
				auth.SetMachineCredentialsOverride("", "")
			}
			t.Cleanup(func() { auth.SetMachineCredentialsOverride("", "") })

			var output bytes.Buffer
			printExecutionError(&output, tt.err)

			assert.Equal(t, tt.wantHint, strings.Contains(output.String(), msgMachineCommandUnsupported()),
				"an app gets the needs-a-person hint only when the server refuses it as a non-person: %s", output.String())
		})
	}
}

func TestFirstRunNoticeWaitsForAPersonWhenRunUnderMCP(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	t.Setenv(envvar.Via, "mcp")
	var mcpChild bytes.Buffer
	printFirstRunNotice(&mcpChild)
	assert.Empty(t, mcpChild.String(), "an MCP child's stderr reaches the client, not the person")
	assert.False(t, telemetry.LoadConfig(buildinfo.BinaryName).Noticed, "the notice stays unshown for the person's next run")

	t.Setenv(envvar.Via, "")
	var first, second bytes.Buffer
	printFirstRunNotice(&first)
	printFirstRunNotice(&second)
	assert.Equal(t, msgTelemetryNotice(buildinfo.BinaryName)+"\n", first.String())
	assert.Empty(t, second.String(), "the notice prints once per install")
}
