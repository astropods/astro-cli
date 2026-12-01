package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/huh/spinner"
	"github.com/charmbracelet/lipgloss"
	composeTypes "github.com/compose-spec/compose-go/v2/types"
	"github.com/docker/compose/v5/pkg/api"
	"github.com/spf13/cobra"

	"github.com/astropods/astro-cli/internal/buildinfo"
	composeBuilder "github.com/astropods/astro-cli/internal/compose"
	"github.com/astropods/astro-cli/internal/config"
	"github.com/astropods/astro-cli/internal/theme"
	"github.com/astropods/astro-cli/internal/utils"
	spec "github.com/astropods/astro-spec"
)

var devCmd = &cobra.Command{
	Use:     "project",
	Aliases: []string{"dev"},
	Short:   "Manage local project development environment",
	Args:    cobra.NoArgs,
	RunE:    runDevStart,
}

var devStartCmd = &cobra.Command{
	Use:   "start",
	Short: "Start project containers",
	Args:  cobra.NoArgs,
	RunE:  runDevStart,
}

var devLogsCmd = &cobra.Command{
	Use:   "logs [service]",
	Short: "Tail container logs",
	Long: `Tail logs from the running project containers.

Defaults to the agent container. Use --all to tail all services.
Optionally specify a service name (e.g. astro-messaging) to tail a specific container.`,
	Args: cobra.MaximumNArgs(1),
	RunE: runDevLogs,
}

var devStopCmd = &cobra.Command{
	Use:   "stop",
	Short: "Stop project containers",
	Long:  `Stop and remove the running projects containers.`,
	Args:  cobra.NoArgs,
	RunE:  runDevStop,
}

var devTriggerCmd = &cobra.Command{
	Use:   "trigger <name>",
	Short: "Run a job now",
	Long: `Run a job now, without waiting for its explicit trigger.

Omit the job name to list the available jobs for this project. Like 'start', it stops if astropods.yml fails validation.`,
	Args: cobra.MaximumNArgs(1),
	RunE: runDevTrigger,
}

func init() {
	rootCmd.AddCommand(devCmd)
	devCmd.AddCommand(devStartCmd)
	devCmd.AddCommand(devLogsCmd)
	devCmd.AddCommand(devStopCmd)
	devCmd.AddCommand(devTriggerCmd)

	devStartCmd.Long = `Start the local development environment with Docker containers.

First checks astropods.yml the way 'ast spec validate' does, and stops if it
finds errors.

By default, tails the agent service's logs in the foreground and stops
containers on Ctrl+C. A job (ingestion container) that runs while the agent is
up, such as one started by 'project trigger', is tailed too. Sidecar logs
(models, knowledge stores, integrations, messaging) are suppressed. Use
'project logs <service>' to view them on demand, or --all-logs to tail every
service.

Jobs with a startup trigger run once after the services start. Use
--skip-startup to start without running them.

Use -b/--background to start in the background and exit immediately.`

	addEnvFileFlags(devTriggerCmd)
	devTriggerCmd.Flags().StringP("file", "f", "", "Path to the agent spec (default: astropods.yml in the current directory)")
	devTriggerCmd.Flags().Bool("rebuild", false, "Rebuild the job's container without cache before running it")

	// Flags on both devCmd and devStartCmd
	for _, cmd := range []*cobra.Command{devCmd, devStartCmd} {
		addEnvFileFlags(cmd)
		cmd.Flags().Bool("rebuild", false, "Force rebuild all containers without cache")
		cmd.Flags().Bool("no-pull", false, "Skip pulling images (use only locally built images)")
		cmd.Flags().BoolP("background", "b", false, "Start containers in the background and exit (use 'project logs' / 'project stop' to manage)")
		cmd.Flags().Bool("all-logs", false, "Tail logs from every service instead of just the agent and jobs")
		cmd.Flags().Bool("skip-startup", false, "Start without running jobs that have a startup trigger")
	}

	devLogsCmd.Flags().Bool("all", false, "Tail logs from all services (not just agent)")
}

// checkDockerRunning verifies the Docker daemon is accessible. No platform
// gate: build_runner, push_streaming and pipeline all reach newDockerClient
// without one, and it already probes per-platform, so letting it answer
// reports what is actually wrong instead of refusing the OS.
func checkDockerRunning() error {
	_, err := newDockerClient()
	return err
}

// devStatePath returns the path to the dev-environment marker file.
func devStatePath() (string, error) {
	workingDir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to get working directory: %w", err)
	}
	return filepath.Join(workingDir, buildinfo.AppDirName, ".running"), nil
}

// readDevProjectName returns the compose project name stored in the .running
// marker file. The returned value is always normalized through
// composeBuilder.ProjectNameFromSpecName so legacy state files containing
// scoped spec names (e.g. "@org/my-agent") still map to the live project
// ("my-agent") used by Up — avoiding mismatched Down/Logs/stop calls.
// Falls back to spec parsing if the file is empty (older format).
func readDevProjectName(statePath string, cmd *cobra.Command) (string, error) {
	data, err := os.ReadFile(statePath) //nolint:gosec // path is constructed from os.Getwd() + hardcoded suffix
	if err != nil {
		return "", fmt.Errorf("failed to read dev state: %w", err)
	}
	if name := strings.TrimSpace(string(data)); name != "" {
		return composeBuilder.ProjectNameFromSpecName(name), nil
	}
	// Fallback: parse spec for the project name
	workingDir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to get working directory: %w", err)
	}
	specPath, err := resolveSpecPath(flagString(cmd, "file"), workingDir)
	if err != nil {
		return "", err
	}
	astroSpec, err := spec.ParseSpec(specPath)
	if err != nil {
		return "", fmt.Errorf("failed to parse spec: %w", err)
	}
	return composeBuilder.ProjectName(astroSpec), nil
}

// devEnvStage names a source assembleDevEnv has finished reading, so a caller
// can narrate progress in the order the work happens.
type devEnvStage int

const (
	devEnvStageFile  devEnvStage = iota // the env file
	devEnvStageStore                    // the stored project vars
)

type devEnvCounts struct {
	FromFile  int
	FileFound bool
	FilePath  string
	FromStore int
}

type devEnvOptions struct {
	Spec        *spec.AstroSpec
	WorkingDir  string
	EnvFile     string
	EnvExplicit bool
	Verbose     bool
	Export      bool
	OnStage     func(devEnvStage, devEnvCounts)
}

const (
	envFileFlag           = "env-file"
	deprecatedEnvFileFlag = "env"
	envFileFlagUsage      = "Environment file for integration credentials, absolute or relative to the current directory; must exist when set"
)

func addEnvFileFlags(cmd *cobra.Command) {
	cmd.Flags().String(envFileFlag, utils.DefaultEnvFile, envFileFlagUsage)
	cmd.Flags().String(deprecatedEnvFileFlag, utils.DefaultEnvFile, envFileFlagUsage)
	_ = cmd.Flags().MarkDeprecated(deprecatedEnvFileFlag, "use --"+envFileFlag+" instead")
}

func devEnvFileFlag(cmd *cobra.Command, workingDir string) (string, bool, error) {
	envFile := flagString(cmd, envFileFlag)
	explicit := cmd.Flags().Changed(envFileFlag)
	if !explicit && cmd.Flags().Changed(deprecatedEnvFileFlag) {
		envFile = flagString(cmd, deprecatedEnvFileFlag)
		explicit = true
	}
	if explicit {
		if err := utils.CheckEnvFile(workingDir, envFile); err != nil {
			return "", false, errEnvFileNotFound(utils.ResolveEnvPath(workingDir, envFile))
		}
	}
	return envFile, explicit, nil
}

func loadDevEnvFile(workingDir, envFile string, explicit bool) (map[string]string, error) {
	envVars, err := utils.LoadEnvFile(workingDir, envFile, explicit)
	if errors.Is(err, utils.ErrEnvFileNotFound) {
		return nil, errEnvFileNotFound(utils.ResolveEnvPath(workingDir, envFile))
	}
	if err != nil {
		return nil, errEnvFileUnreadable(utils.ResolveEnvPath(workingDir, envFile), err)
	}
	return envVars, nil
}

func printDevEnvStage(w io.Writer, stage devEnvStage, c devEnvCounts) {
	switch {
	case stage == devEnvStageFile && c.FileFound:
		fmt.Fprint(w, msgDevEnvFileLoaded(c.FromFile, c.FilePath)) //nolint:errcheck,gosec
	case stage == devEnvStageStore && c.FromStore > 0:
		fmt.Fprint(w, msgDevEnvStoreLoaded(c.FromStore)) //nolint:errcheck,gosec
	}
}

// assembleDevEnv builds the env a dev container runs with: the env file, the
// stored project vars layered over it, the AI Gateway dev key when the spec
// uses the gateway, and a sandbox session token when one is asked for. Stored
// project vars win over the env file.
//
// This is the canonical ordering for both dev paths. Extracted so a test can
// assert the gateway key is present without driving a command past its
// state-file and compose dependencies.
func assembleDevEnv(
	ctx context.Context,
	w io.Writer,
	opts devEnvOptions,
) (map[string]string, devEnvCounts, error) {
	var counts devEnvCounts

	envVars, err := loadDevEnvFile(opts.WorkingDir, opts.EnvFile, opts.EnvExplicit)
	if err != nil {
		return nil, counts, err
	}
	counts.FileFound = envVars != nil
	counts.FilePath = utils.ResolveEnvPath(opts.WorkingDir, opts.EnvFile)
	if envVars == nil {
		envVars = make(map[string]string)
	}
	counts.FromFile = len(envVars)

	if opts.Export {
		if err := exportEnv(envVars); err != nil {
			return nil, counts, err
		}
	}
	if opts.OnStage != nil {
		opts.OnStage(devEnvStageFile, counts)
	}

	// Stored project vars take priority over the env file.
	storedVars := config.GetProjectVars(buildinfo.BinaryName, opts.WorkingDir)
	counts.FromStore = len(storedVars)
	for k, v := range storedVars {
		envVars[k] = v
	}
	if opts.Export {
		if err := exportEnv(storedVars); err != nil {
			return nil, counts, err
		}
	}
	if opts.OnStage != nil {
		opts.OnStage(devEnvStageStore, counts)
	}

	// An ingestion job reaches the gateway through the same env the agent does.
	if err := injectAIGatewayDevKey(ctx, w, opts.Spec, envVars, opts.Verbose); err != nil {
		return nil, counts, err
	}

	if err := injectDevSessionToken(
		ctx, w, specAgentName(opts.Spec), envVars, sandboxDeclaration(opts.Spec), declaresConnections(opts.Spec), opts.Verbose,
	); err != nil {
		return nil, counts, err
	}
	return envVars, counts, nil
}

func specAgentName(s *spec.AstroSpec) string {
	if s == nil {
		return ""
	}
	return s.Name
}

func exportEnv(vars map[string]string) error {
	for k, v := range vars {
		if err := os.Setenv(k, v); err != nil {
			return fmt.Errorf("failed to set env var %s: %w", k, err)
		}
	}
	return nil
}

// loadProjectSpec reads the spec for the commands that run the project. It runs
// the same checks as push, so a spec that runs locally does not fail on the
// first push.
func loadProjectSpec(specPath string) (*spec.AstroSpec, error) {
	return checkSpecFile(specPath)
}

func runDevStart(cmd *cobra.Command, args []string) error {
	rebuild := flagBool(cmd, "rebuild")
	noPull := flagBool(cmd, "no-pull")
	background := flagBool(cmd, "background")
	allLogs := flagBool(cmd, "all-logs")
	skipStartup := flagBool(cmd, "skip-startup")

	workingDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("failed to get working directory: %w", err)
	}

	envFile, envExplicit, err := devEnvFileFlag(cmd, workingDir)
	if err != nil {
		return err
	}

	if err := checkDockerRunning(); err != nil {
		return err
	}

	verbose, _ := cmd.Root().PersistentFlags().GetBool("verbose")

	specPath, err := resolveSpecPathFromCwd(flagString(cmd, "file"))
	if err != nil {
		return err
	}

	printBanner()
	fmt.Printf("%s→%s Loading spec: %s\n", colorCyan, colorReset, filepath.Base(specPath))

	// Parse Astro spec
	astroSpec, err := loadProjectSpec(specPath)
	if err != nil {
		return err
	}
	warnDeprecatedMetaFields(specPath, workingDir)
	for _, w := range spec.DeprecationWarnings(astroSpec) {
		fmt.Printf("  %s⚠%s %s\n", colorYellow, colorReset, w)
	}

	fmt.Printf("%s→%s Agent: %s%s%s\n", colorCyan, colorReset, colorBold, astroSpec.Name, colorReset)

	w := cmd.OutOrStdout()
	envVars, counts, err := assembleDevEnv(cmd.Context(), w, devEnvOptions{
		Spec:        astroSpec,
		WorkingDir:  workingDir,
		EnvFile:     envFile,
		EnvExplicit: envExplicit,
		Verbose:     verbose,
		Export:      true,
		OnStage: func(stage devEnvStage, c devEnvCounts) {
			printDevEnvStage(w, stage, c)
		},
	})
	if err != nil {
		return err
	}
	if counts.FromStore == 0 && len(envVars) == 0 {
		fmt.Fprintf(w, "%s→%s %sNo credentials found. Run '%s project configure' to set up.%s\n", colorCyan, colorReset, colorDim, buildinfo.BinaryName, colorReset) //nolint:errcheck,gosec
	}
	// Build Docker Compose project
	project, err := composeBuilder.BuildProject(astroSpec, workingDir, envVars, composeBuilder.WithWarnings(w))
	if err != nil {
		return fmt.Errorf("failed to build compose project: %w", err)
	}

	astDir := filepath.Join(workingDir, buildinfo.AppDirName)
	if err := os.MkdirAll(astDir, 0755); err != nil { //nolint:gosec
		return fmt.Errorf("failed to create %s directory: %w", buildinfo.AppDirName, err)
	}

	// Log services before building
	serviceNames, ingestionNames := groupStartupServices(project, astroSpec)
	fmt.Printf("%s→%s Services: %s\n", colorCyan, colorReset, strings.Join(serviceNames, ", "))
	if len(ingestionNames) > 0 {
		fmt.Printf("%s→%s Ingestion: %s\n", colorCyan, colorReset, strings.Join(ingestionNames, ", "))
	}

	svc, err := newComposeService(verbose)
	if err != nil {
		return fmt.Errorf("failed to init compose service: %w", err)
	}

	// Build all services upfront — including profiled ingestion containers — so
	// startup ingestions don't get built lazily after everything else is running.
	// Activate the "ingestion" profile so the SDK resolves profiled services by name.
	buildTitle := "Building services..."
	if rebuild {
		buildTitle = "Building services (no cache)..."
	}
	if err := withSpinner(buildTitle, "Build complete", verbose, func() error {
		return buildWithIngestionProfile(svc, project, api.BuildOptions{
			NoCache:  rebuild,
			Quiet:    !verbose,
			Services: allServiceNames(project),
		})
	}); err != nil {
		return fmt.Errorf("failed to build services: %w", err)
	}

	// Tear down leftover containers from a previous run (e.g. force-killed with Ctrl+C).
	// This is fast and idempotent when nothing is running. Must match the
	// project name produced by BuildProject (via composeBuilder.ProjectName),
	// otherwise compose finds no resources labeled with the raw spec name
	// and prints "No resource found to remove" for scoped agents.
	projectName := composeBuilder.ProjectName(astroSpec)
	_ = svc.Down(context.Background(), projectName, api.DownOptions{RemoveOrphans: true})

	hasWebInterface := slices.Contains(astroSpec.Dev.MessagingAdapters(), "web")

	// After Down, so this project's previous containers do not count as busy.
	if moved := releaseBusyHostPorts(project, hostPortBusy); len(moved) > 0 {
		fmt.Fprint(w, msgDevPortsMoved(moved)) //nolint:errcheck,gosec
	}

	up := func() error {
		upProject := projectForUp(project)
		if noPull {
			for name, svc := range upProject.Services {
				svc.PullPolicy = composeTypes.PullPolicyNever
				upProject.Services[name] = svc
			}
		}
		return svc.Up(context.Background(), upProject, api.UpOptions{
			Create: api.CreateOptions{
				Build:         nil,  // --no-build (already built above)
				RemoveOrphans: true, // remove stale containers from previous runs
			},
			Start: api.StartOptions{Project: upProject}, // pass project to skip container label lookup
		})
	}
	err = withSpinner("Starting services...", "Services started", verbose, up)
	if isPortAllocatedErr(err) {
		// Another process took a port between the check and the bind.
		_ = svc.Down(context.Background(), projectName, api.DownOptions{RemoveOrphans: true})
		fmt.Fprint(w, msgDevPortsMoved(releaseBusyHostPorts(project, hostPortBusy))) //nolint:errcheck,gosec
		err = withSpinner("Starting services...", "Services started", verbose, up)
	}
	if err != nil {
		return fmt.Errorf("failed to start services: %w", err)
	}

	// Write marker so subcommands (logs, stop, trigger) know dev is running.
	// The file contains the compose project name so subcommands can avoid
	// re-parsing the spec and match the project used by Up.
	if err := os.WriteFile(filepath.Join(astDir, ".running"), []byte(projectName), 0644); err != nil { //nolint:gosec
		return fmt.Errorf("failed to write dev state: %w", err)
	}

	hostPorts, err := lookupHostPorts(cmd.Context(), projectName)
	if err != nil {
		return errDevPortLookup(err)
	}

	if astroSpec.Agent.Runtime() == spec.AgentCoreRuntime {
		agentCorePort := hostPorts.host("agent", composeBuilder.AgentCorePort)
		if agentCorePort == "" {
			return errAgentCoreNoPort()
		}
		if err := waitForAgentCorePing(cmd.Context(), agentCorePort, agentCoreReadyWait); err != nil {
			return err
		}
	}

	fmt.Println()

	// Serve the chat UI from the CLI, proxying to the local messaging
	// sidecar. Runs as a detached worker so it survives background mode;
	// in foreground it stops on teardown, in background it outlives the CLI.
	chatAddr := ""
	if hasWebInterface {
		if port := hostPorts.host("astro-messaging", composeBuilder.MessagingWebPort); port != "" {
			chatAddr = startChatUIOnFreePort(astDir, publishedHostPorts(project), "http://127.0.0.1:"+port, astroSpec.Name, !background)
		} else {
			fmt.Fprint(w, msgDevChatUINotStarted("the messaging sidecar publishes no web port")) //nolint:errcheck,gosec
		}
	}

	// Run startup ingestions before printing the ready block so output isn't interleaved
	if skipStartup {
		if names := startupIngestionNames(astroSpec); len(names) > 0 {
			fmt.Fprintf(w, "%s→%s %s%s%s\n", colorCyan, colorReset, colorDim, msgStartupJobsSkipped(names), colorReset) //nolint:errcheck,gosec
		}
	} else {
		runStartupIngestions(astroSpec, project, verbose)
	}

	printReadyBlock(astroSpec, readyURLsFor(astroSpec, hostPorts, chatAddr), background)

	if background {
		return nil
	}
	var logServices []string
	if !allLogs {
		logServices = foregroundLogServices(astroSpec)
	}
	err = runForeground(projectName, astDir, logServices)
	// A sandbox outliving `ast dev` bills for compute nobody is using, so the
	// session goes when the containers do. Background mode leaves it, because
	// the containers keep running and `project stop` is what ends the session.
	if declaresSandbox(astroSpec) || declaresConnections(astroSpec) {
		closeSandboxDevSession(cmd.Context(), w, astroSpec.Name, verbose)
	}
	return err
}

// runForeground tails the logs of services and blocks until Ctrl+C, then
// stops. An empty services tails every service.
func runForeground(projectName, astDir string, services []string) error {
	logsSvc, err := newComposeService(false)
	if err != nil {
		return fmt.Errorf("failed to init compose service: %w", err)
	}

	logsCtx, logsCancel := context.WithCancel(context.Background())
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigChan
		logsCancel()
	}()

	logOpts := api.LogOptions{Follow: true, Services: services}
	_ = logsSvc.Logs(logsCtx, projectName, &stdoutLogConsumer{out: os.Stdout, err: os.Stderr}, logOpts)
	logsCancel()
	signal.Stop(sigChan)

	fmt.Println()
	fmt.Printf("%s→%s Stopping containers...\n", colorCyan, colorReset)
	stopSvc, err := newComposeService(false)
	if err != nil {
		return fmt.Errorf("failed to init compose service: %w", err)
	}
	_ = stopSvc.Down(context.Background(), projectName, api.DownOptions{RemoveOrphans: true})
	stopChatUI(astDir)
	_ = os.Remove(filepath.Join(astDir, ".running"))
	fmt.Printf("%s→%s Stopped\n", colorCyan, colorReset)
	return nil
}

func runDevLogs(cmd *cobra.Command, args []string) error {
	statePath, err := devStatePath()
	if err != nil {
		return err
	}

	if _, err := os.Stat(statePath); os.IsNotExist(err) {
		return fmt.Errorf("no dev environment running. Run '%s project start' first", buildinfo.BinaryName)
	}

	allLogs := flagBool(cmd, "all")
	service := "agent"
	if len(args) > 0 {
		service = args[0]
		allLogs = false // explicit service arg overrides --all
	}

	projectName, err := readDevProjectName(statePath, cmd)
	if err != nil {
		return err
	}

	logsSvc, err := newComposeService(false)
	if err != nil {
		return fmt.Errorf("failed to init compose service: %w", err)
	}

	logsCtx, logsCancel := context.WithCancel(context.Background())
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigChan
		logsCancel()
	}()

	logOpts := api.LogOptions{Follow: true}
	if !allLogs {
		logOpts.Services = []string{service}
	}
	err = logsSvc.Logs(logsCtx, projectName, &stdoutLogConsumer{out: os.Stdout, err: os.Stderr}, logOpts)
	logsCancel()
	if logsCtx.Err() != nil {
		return nil // canceled by signal — not an error
	}
	return err
}

func runDevStop(cmd *cobra.Command, args []string) error {
	statePath, err := devStatePath()
	if err != nil {
		return err
	}

	if _, err := os.Stat(statePath); os.IsNotExist(err) {
		return fmt.Errorf("no dev environment running. Run '%s project start' first", buildinfo.BinaryName)
	}

	fmt.Println("🛑 Stopping dev containers...")
	projectName, err := readDevProjectName(statePath, cmd)
	if err != nil {
		return err
	}

	stopSvc, err := newComposeService(false)
	if err != nil {
		return fmt.Errorf("failed to init compose service: %w", err)
	}
	err = withSpinner("Stopping services...", "Services stopped", false, func() error {
		return stopSvc.Down(context.Background(), projectName, api.DownOptions{RemoveOrphans: true})
	})
	stopChatUI(filepath.Dir(statePath))
	// Unconditional, and quiet when there is nothing to close: `project stop`
	// is what ends a session started in background mode, and it does not know
	// whether one was asked for.
	closeSandboxSessionForProject(cmd)
	_ = os.Remove(statePath) // always remove — containers may be gone even on error
	if err != nil {
		return fmt.Errorf("failed to stop services: %w", err)
	}

	fmt.Printf("%s→%s Containers stopped\n", colorCyan, colorReset)
	return nil
}

func runDevTrigger(cmd *cobra.Command, args []string) error {
	workingDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("failed to get working directory: %w", err)
	}

	envFile, envExplicit, err := devEnvFileFlag(cmd, workingDir)
	if err != nil {
		return err
	}

	if err := checkDockerRunning(); err != nil {
		return err
	}

	specPath, err := resolveSpecPathFromCwd(flagString(cmd, "file"))
	if err != nil {
		return err
	}

	astroSpec, err := loadProjectSpec(specPath)
	if err != nil {
		return err
	}

	// No name given — list available jobs and exit
	if len(args) == 0 {
		if len(astroSpec.Ingestion) == 0 {
			return fmt.Errorf("no jobs defined in %s", filepath.Base(specPath))
		}
		fmt.Println("Available jobs:")
		fmt.Println()
		for name, ing := range astroSpec.Ingestion {
			fmt.Printf("  %s%s%s  %s(%s)%s\n", colorBold, name, colorReset, colorDim, ing.Trigger.Type, colorReset)
		}
		fmt.Println()
		fmt.Printf("Run %s%s project trigger <name>%s to trigger one.\n", colorBold, buildinfo.BinaryName, colorReset)
		return nil
	}

	name := args[0]

	// Validate the name exists in the spec
	if _, ok := astroSpec.Ingestion[name]; !ok {
		fmt.Fprintf(os.Stderr, "Unknown job %q. Available:\n\n", name)
		for n := range astroSpec.Ingestion {
			fmt.Fprintf(os.Stderr, "  %s\n", n)
		}
		fmt.Fprintln(os.Stderr)
		return fmt.Errorf("job %q not found in %s", name, filepath.Base(specPath))
	}

	statePath, err := devStatePath()
	if err != nil {
		return err
	}

	if _, err := os.Stat(statePath); os.IsNotExist(err) {
		return fmt.Errorf("no dev environment running. Run '%s project start' first", buildinfo.BinaryName)
	}

	w := cmd.OutOrStdout()
	fmt.Fprintf(w, "🔄 %s\n", msgTriggeringJob(name)) //nolint:errcheck,gosec
	triggerVerbose, _ := cmd.Root().PersistentFlags().GetBool("verbose")
	envVars, _, err := assembleDevEnv(cmd.Context(), w, devEnvOptions{
		Spec:        astroSpec,
		WorkingDir:  workingDir,
		EnvFile:     envFile,
		EnvExplicit: envExplicit,
		Verbose:     triggerVerbose,
		OnStage: func(stage devEnvStage, c devEnvCounts) {
			printDevEnvStage(w, stage, c)
		},
	})
	if err != nil {
		return err
	}
	ingProject, err := composeBuilder.BuildProject(astroSpec, workingDir, envVars, composeBuilder.WithWarnings(w))
	if err != nil {
		return fmt.Errorf("failed to build compose project: %w", err)
	}
	// The run creates the running services again; a port moved at start must stay moved.
	projectName, err := readDevProjectName(statePath, cmd)
	if err != nil {
		return err
	}
	running, err := lookupHostPorts(cmd.Context(), projectName)
	if err != nil {
		return errDevTriggerPortLookup(err)
	}
	matchRunningHostPorts(ingProject, running)

	triggerService := fmt.Sprintf("ingestion-%s", name)
	if flagBool(cmd, "rebuild") {
		triggerSvc, err := newComposeService(false)
		if err != nil {
			return fmt.Errorf("failed to init compose service: %w", err)
		}
		if err := withSpinner(fmt.Sprintf("Building %s (no cache)...", triggerService), "Build complete", triggerVerbose, func() error {
			return buildWithIngestionProfile(triggerSvc, ingProject, api.BuildOptions{
				NoCache:  true,
				Quiet:    !triggerVerbose,
				Services: []string{triggerService},
			})
		}); err != nil {
			return fmt.Errorf("failed to build %s: %w", triggerService, err)
		}
	}
	jobSvc, err := newJobComposeService(w, cmd.ErrOrStderr(), triggerVerbose)
	if err != nil {
		return fmt.Errorf("failed to init compose service: %w", err)
	}
	exitCode, err := jobSvc.RunOneOffContainer(cmd.Context(), projectForRun(ingProject, triggerService), api.RunOptions{
		Service:    triggerService,
		AutoRemove: true,
		NoDeps:     true,
	})
	if err != nil {
		return fmt.Errorf("job '%s' failed: %w", name, err)
	}
	if exitCode != 0 {
		return fmt.Errorf("job '%s' exited with code %d", name, exitCode)
	}
	fmt.Fprintf(w, "✅ %s\n", msgJobCompleted(name)) //nolint:errcheck,gosec
	return nil
}

// runStartupIngestions runs each startup-type ingestion synchronously before the CLI exits.
func runStartupIngestions(s *spec.AstroSpec, project *composeTypes.Project, verbose bool) {
	for _, name := range startupIngestionNames(s) {
		startupSvc, err := newComposeService(verbose)
		if err != nil {
			fmt.Printf("❌ Failed to init compose service for ingestion '%s': %v\n", name, err)
			continue
		}
		startupService := fmt.Sprintf("ingestion-%s", name)
		var exitCode int
		if err := withSpinner(fmt.Sprintf("Running ingestion: %s...", name), fmt.Sprintf("Ingestion %s complete", name), verbose, func() error {
			var runErr error
			exitCode, runErr = startupSvc.RunOneOffContainer(context.Background(), projectForRun(project, startupService), api.RunOptions{
				Service:    startupService,
				AutoRemove: true,
				NoDeps:     true,
			})
			return runErr
		}); err != nil {
			fmt.Fprintf(os.Stderr, "❌ Startup ingestion '%s' failed: %v\n", name, err)
		} else if exitCode != 0 {
			fmt.Fprintf(os.Stderr, "❌ Startup ingestion '%s' exited with code %d\n", name, exitCode)
		}
	}
}

type readyURLs struct {
	Frontend string
	Chat     string
	Webhooks map[string]string // ingestion name to URL
	Ports    map[string]string // agent port name to host address
}

func readyURLsFor(s *spec.AstroSpec, ports devHostPorts, chatAddr string) readyURLs {
	urls := readyURLs{Webhooks: map[string]string{}, Ports: map[string]string{}}
	if s.Agent.HasFrontend() {
		if port := ports.host("agent", composeBuilder.FrontendTargetPort(s)); port != "" {
			urls.Frontend = "http://localhost:" + port
		}
	}
	frontendName := s.Agent.FrontendPortName()
	for name, p := range s.Agent.ResolvedPorts() {
		if name == frontendName {
			continue
		}
		if port := ports.host("agent", uint32(p.Port)); port != "" { //nolint:gosec
			urls.Ports[name] = "localhost:" + port
		}
	}
	if chatAddr != "" {
		urls.Chat = chatURLForAddr(chatAddr)
	}
	for name, ingestion := range s.Ingestion {
		if ingestion.Trigger.Type != "webhook" {
			continue
		}
		target := uint32(3001)
		if p := ingestion.Container.Port; p > 0 && p <= 65535 {
			target = uint32(p)
		}
		if port := ports.host("ingestion-"+name, target); port != "" {
			urls.Webhooks[name] = "http://localhost:" + port
		}
	}
	return urls
}

// printReadyBlock renders the post-start summary using lipgloss.
func printReadyBlock(s *spec.AstroSpec, urls readyURLs, background bool) {
	primary := lipgloss.NewStyle().Foreground(theme.Primary)
	bold := lipgloss.NewStyle().Bold(true)
	boldPrimary := lipgloss.NewStyle().Bold(true).Foreground(theme.Primary)
	dim := lipgloss.NewStyle().Faint(true)

	var lines []string
	lines = append(lines, "✨ "+bold.Render(s.Name)+" is ready")
	lines = append(lines, "")

	if urls.Frontend != "" {
		lines = append(lines, primary.Render("➜")+"  "+boldPrimary.Render(urls.Frontend)+"  "+dim.Render("(frontend)"))
	}

	if urls.Chat != "" {
		lines = append(lines, primary.Render("➜")+"  "+boldPrimary.Render(urls.Chat)+"  "+dim.Render("(chat)"))
	}

	for _, name := range sortedKeys(urls.Ports) {
		lines = append(lines, primary.Render("➜")+"  "+boldPrimary.Render(urls.Ports[name])+"  "+dim.Render("("+name+" port)"))
	}

	// Webhook endpoints
	names := make([]string, 0, len(urls.Webhooks))
	for name := range urls.Webhooks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		lines = append(lines, dim.Render(fmt.Sprintf("   %s  (%s webhook)", urls.Webhooks[name], name)))
	}

	lines = append(lines, "")
	if background {
		lines = append(lines, bold.Render(buildinfo.BinaryName+" project logs")+"  — tail logs")
		lines = append(lines, bold.Render(buildinfo.BinaryName+" project stop")+"  — stop")
	} else {
		lines = append(lines, dim.Render("Ctrl+C to stop"))
	}

	box := theme.Box(lines)

	fmt.Println()
	fmt.Println(box)
	fmt.Println()
}

// withSpinner runs fn with an animated spinner in non-verbose mode, or prints
// the title and runs fn directly in verbose mode.
func withSpinner(title, doneMsg string, verbose bool, fn func() error) error {
	if verbose {
		fmt.Println(title)
		if err := fn(); err != nil {
			return err
		}
		fmt.Printf("✅ %s\n", doneMsg)
		return nil
	}
	err := spinner.New().
		Title(" " + title + " (this may take a moment, use -v for verbose)").
		ActionWithErr(func(_ context.Context) error {
			return fn()
		}).
		Run()
	if err == nil {
		fmt.Printf("✅ %s\n", doneMsg)
	}
	return err
}

// agentCoreReadyWait bounds the wait for an agentcore agent to bind the contract port.
const agentCoreReadyWait = 30 * time.Second

// waitForAgentCorePing polls the published contract port until GET /ping answers.
func waitForAgentCorePing(ctx context.Context, port string, wait time.Duration) error {
	url := fmt.Sprintf("http://localhost:%s/ping", port)
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(wait)

	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return errAgentCoreNotServing(port, wait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
