package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"

	"github.com/astropods/astro-cli/internal/auth"
	"github.com/astropods/astro-cli/internal/buildinfo"
	"github.com/astropods/astro-cli/internal/envvar"
	"github.com/astropods/astro-cli/internal/telemetry"
)

func fullVersion() string {
	if buildinfo.Commit != "" {
		return buildinfo.BinaryName + "/" + buildinfo.Version + " (" + buildinfo.Commit + ") BETA"
	}
	return buildinfo.BinaryName + "/" + buildinfo.Version + " BETA"
}

var rootCmd = &cobra.Command{
	Use:   buildinfo.BinaryName,
	Short: "Astropods CLI - Build, push, and develop AI agents",
	Long: astroBanner() + `

Build, push, and develop AI agents.`,
	Version:       "placeholder",
	Args:          subcommandArgs,
	RunE:          runGroupHelp,
	SilenceUsage:  true,
	SilenceErrors: true,
}

// subcommandArgs is the Args of every command group. Cobra rejects an unknown
// subcommand only at the root: a group with no Args takes it as an argument and
// prints its help with exit code 0. A command the docs list that is newer than
// this CLI then looks like a missing feature.
//
// A --non-interactive run (CI, a script, a command ast mcp runs) reads the
// version cache only and makes no request, as notifyIfUpdateAvailable does.
// The version-check debug lines stay out of the error output.
func subcommandArgs(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	offline, _ := cmd.Root().PersistentFlags().GetBool(nonInteractiveFlag)
	return errUnknownCommand(cmd.CommandPath(), args[0], commandSuggestions(cmd, args[0]), newerRelease(false, !offline))
}

// commandSuggestions returns the subcommands of cmd whose names are near name,
// sorted. SuggestionsFor has no default distance: Cobra sets the field to 2 in
// its unexported findSuggestions, so this sets it the same way.
func commandSuggestions(cmd *cobra.Command, name string) []string {
	if cmd.DisableSuggestions {
		return nil
	}
	if cmd.SuggestionsMinimumDistance <= 0 {
		cmd.SuggestionsMinimumDistance = 2
	}
	suggestions := cmd.SuggestionsFor(name)
	slices.Sort(suggestions)
	return suggestions
}

// runGroupHelp is the RunE of every command group.
func runGroupHelp(cmd *cobra.Command, _ []string) error { return cmd.Help() }

func Execute() {
	if err := buildinfo.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	// Identify the subcommand before executing so we can skip the version
	// check for commands that manage the CLI itself.
	invoked, _, _ := rootCmd.Find(os.Args[1:])

	printFirstRunNotice(os.Stderr)

	start := time.Now()
	execErr := rootCmd.Execute()

	// Send telemetry — skip noise commands (help, version, completion, telemetry config)
	cmdName := resolveCommandName(invoked, os.Args[1:])
	if telemetry.IsEnabled(buildinfo.BinaryName) && !isNoiseCommand(cmdName) {
		tc := buildTelemetryClient()
		if tc != nil {
			tc.TrackCommand(cmdName, os.Getenv(envvar.Via), time.Since(start), execErr)
			tc.Shutdown()
		}
	}

	if execErr != nil {
		printExecutionError(os.Stderr, execErr)
		os.Exit(exitCodeFor(execErr))
	}

	if invoked == nil || invoked.Name() != "upgrade" {
		notifyIfUpdateAvailable()
	}
}

// resolveCommandName returns a command name like "deploy" or "configure.set".
// Detects --version / --help flags that Cobra handles on the root command.
func resolveCommandName(cmd *cobra.Command, args []string) string {
	// Detect --version flag (Cobra runs it on root, no subcommand)
	for _, a := range args {
		if a == "--version" || a == "-V" {
			return "version"
		}
		if a == "--help" || a == "-h" {
			return "help"
		}
		if a == "--" {
			break
		}
	}

	if cmd == nil {
		return "unknown"
	}
	var parts []string
	for c := cmd; c != nil && c != rootCmd; c = c.Parent() {
		parts = append([]string{c.Name()}, parts...)
	}
	if len(parts) == 0 {
		return "root"
	}
	return strings.Join(parts, ".")
}

// isNoiseCommand returns true for commands that don't provide useful analytics signal.
func isNoiseCommand(name string) bool {
	switch name {
	case "help", "version", "settings.update":
		return true
	}
	switch name {
	case "settings.bash", "settings.zsh", "settings.fish", "settings.powershell":
		return true
	}
	return false
}

// printFirstRunNotice prints the telemetry notice once per install. A child of ast mcp skips it
// without marking it shown, because its stderr reaches the MCP client, not the person.
func printFirstRunNotice(w io.Writer) {
	if runningUnderMCP() || !telemetry.EnsureNoticed(buildinfo.BinaryName) {
		return
	}
	fmt.Fprintln(w, msgTelemetryNotice(buildinfo.BinaryName)) //nolint:errcheck,gosec
}

// buildTelemetryClient creates a one-shot telemetry client.
// User identity enrichment happens on the web client — CLI just needs the same UserID.
func buildTelemetryClient() *telemetry.Client {
	userID := ""
	storage := auth.NewStorage(buildinfo.BinaryName)
	if profile, err := storage.GetCurrentProfile(); err == nil && profile.User != nil {
		userID = profile.User.ID
	}
	deviceID := telemetry.GetDeviceID(buildinfo.BinaryName)

	return telemetry.NewClient(userID, deviceID, buildinfo.Version)
}

func init() {
	rootCmd.Version = fullVersion()
	rootCmd.SetVersionTemplate("{{.Version}}\n")
	rootCmd.PersistentFlags().BoolP("verbose", "v", false, "Verbose output")
	rootCmd.PersistentFlags().BoolP("quiet", "q", false, "Minimal output")
	rootCmd.PersistentFlags().Bool(nonInteractiveFlag, false, "Never prompt; fail instead")
	cobra.OnInitialize(configureDependencyLogging)
}

func configureDependencyLogging() {
	verbose, _ := rootCmd.PersistentFlags().GetBool("verbose")
	if verbose {
		logrus.SetLevel(logrus.InfoLevel)
		return
	}
	logrus.SetLevel(logrus.ErrorLevel)
}

// SpecFileAliases are filenames checked in order when the user does not pass --file.
var SpecFileAliases = []string{"astropods.yml", "astropods.yaml", "astroai.yml", "astro.yml"}

// resolveSpecPath returns the path to the spec file. If specFile is non-empty
// it is used directly (relative paths are joined with workingDir). Otherwise
// the first existing file from SpecFileAliases in workingDir is returned.
func resolveSpecPath(specFile, workingDir string) (string, error) {
	if specFile != "" {
		if filepath.IsAbs(specFile) {
			return specFile, nil
		}
		return filepath.Join(workingDir, specFile), nil
	}
	for _, name := range SpecFileAliases {
		path := filepath.Join(workingDir, name)
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}
	return "", errNoSpecFile()
}

// resolveSpecPathAndCwd resolves the spec path and also returns the working directory.
func resolveSpecPathAndCwd(specFile string) (specPath, workingDir string, err error) {
	workingDir, err = os.Getwd()
	if err != nil {
		return "", "", fmt.Errorf("failed to get working directory: %w", err)
	}
	specPath, err = resolveSpecPath(specFile, workingDir)
	return
}

// resolveSpecPathFromCwd resolves the spec path using the current working directory.
func resolveSpecPathFromCwd(specFile string) (string, error) {
	specPath, _, err := resolveSpecPathAndCwd(specFile)
	return specPath, err
}

// resolveBlueprintName returns name when set, otherwise the name in the
// current directory's spec.
func resolveBlueprintName(name string) (string, error) {
	if name != "" {
		return name, nil
	}
	specPath, err := resolveSpecPathFromCwd("")
	if err != nil {
		return "", errBlueprintRequired()
	}
	return specFileBlueprintName(specPath)
}

// exitCodeFor maps an error to the process exit code. A billing suspension gets
// its own, because a script that retries on failure has to be able to tell a
// transient server problem from an account that cannot run anything until
// someone pays. Every other failure keeps 1.
func exitCodeFor(err error) int {
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.isBillingSuspended() {
		return exitCodeBillingSuspended
	}
	return 1
}
