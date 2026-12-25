package cmd

import (
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/lipgloss"
	"github.com/fatih/color"
	"github.com/spf13/cobra"

	"github.com/astropods/astro-cli/internal/auth"
	"github.com/astropods/astro-cli/internal/buildinfo"
	"github.com/astropods/astro-cli/internal/theme"
	spec "github.com/astropods/astro-spec"
)

// blueprintServerURLOverride is set in tests to redirect API calls to a test server.
var blueprintServerURLOverride string

func exactValidAgentName(cmd *cobra.Command, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("this command expected exactly one argument <blueprint name>, but got %d", len(args))
	}
	if err := spec.ValidateName(args[0]); err != nil {
		return fmt.Errorf("blueprint name %q: %w", args[0], err)
	}
	return nil
}

func optionalValidAgentName(_ *cobra.Command, args []string) error {
	if len(args) > 1 {
		return fmt.Errorf("expected at most one argument (blueprint name), but got %d", len(args))
	}
	if len(args) == 1 {
		if err := spec.ValidateName(args[0]); err != nil {
			return fmt.Errorf("blueprint name %q: %w", args[0], err)
		}
	}
	return nil
}

var accountNameRegex = regexp.MustCompile(`^[a-z][a-z0-9-]*[a-z0-9]$`)

// Accepts @<account>/<name> too, the form astropods.yml uses.
func splitBlueprintRef(ref string) (account, name string) {
	if account, name, ok := strings.Cut(strings.TrimPrefix(ref, "@"), "/"); ok {
		return account, name
	}
	return "", ref
}

func optionalBlueprintRef(cmd *cobra.Command, args []string) error {
	if len(args) != 1 {
		return optionalValidAgentName(cmd, args)
	}
	account, name := splitBlueprintRef(args[0])
	if strings.Contains(args[0], "/") && !accountNameRegex.MatchString(account) {
		return errInvalidBlueprintAccount(args[0])
	}
	return optionalValidAgentName(cmd, []string{name})
}

// Visibility is the access-control level of an agent blueprint.
type Visibility string

const (
	VisibilityUnset   Visibility = "" // preserve existing; only meaningful in push context
	VisibilityPublic  Visibility = "public"
	VisibilityPrivate Visibility = "private"
)

// ParseVisibility reads the --visibility flag from cmd and converts it to a Visibility.
// Empty string maps to VisibilityUnset (preserve existing); non-empty must be "public" or "private".
func ParseVisibility(cmd *cobra.Command) (Visibility, error) {
	s, _ := cmd.Flags().GetString("visibility")
	switch s {
	case "":
		if cmd.Flags().Changed("visibility") {
			return "", fmt.Errorf("--visibility must be 'public' or 'private', got %q", s)
		}
		return VisibilityUnset, nil
	case "public":
		return VisibilityPublic, nil
	case "private":
		return VisibilityPrivate, nil
	default:
		return "", fmt.Errorf("--visibility must be 'public' or 'private', got %q", s)
	}
}

var blueprintCmd = &cobra.Command{
	Use:     "blueprint",
	Aliases: []string{"bp"},
	Short:   "Manage the blueprints of hosted agents",
	Long:    "A blueprint is the versioned build definition of a hosted agent. Each agent has at most one blueprint. An external agent has none.",
	Args:    cobra.NoArgs,
	RunE:    func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
}

var blueprintListCmd = &cobra.Command{
	Use:   "list",
	Short: "List blueprints in the active account",
	Args:  cobra.NoArgs,
	RunE:  runBlueprintList,
}

var blueprintCreateCmd = &cobra.Command{
	Use:    "create <name>",
	Short:  "Register a new blueprint on the server",
	Args:   exactValidAgentName,
	RunE:   runBlueprintCreate,
	Hidden: true,
}

var blueprintGetCmd = &cobra.Command{
	Use:   "get <name>",
	Short: "Get blueprint metadata and config",
	Args:  exactValidAgentName,
	RunE:  runBlueprintGet,
}

var blueprintPushCmd = &cobra.Command{
	Use:   "push [name]",
	Short: "Push blueprint image to registry",
	Long:  "Push blueprint image to registry. If the blueprint does not yet exist it will be created automatically.",
	Args:  optionalValidAgentName,
	RunE:  runBlueprintPush,
}

var blueprintArchiveCmd = &cobra.Command{
	Use:   "archive <name>",
	Short: "Archive a blueprint",
	Args:  exactValidAgentName,
	RunE:  runBlueprintArchive,
}

var blueprintBuildCmd = &cobra.Command{
	Use:   "build [name]",
	Short: "Build blueprint image",
	Long:  "Build the agent blueprint image. Use 'blueprint push' to push it to the registry.",
	Args:  optionalValidAgentName,
	RunE:  runBlueprintBuild,
}

var blueprintSetCmd = &cobra.Command{
	Use:   "set <name>",
	Short: "Update blueprint settings",
	Args:  exactValidAgentName,
	RunE:  runBlueprintSet,
}

// registerPushFlags adds push flags to any command that invokes runPush.
func registerPushFlags(cmd *cobra.Command) {
	cmd.Flags().StringP("file", "f", "", "Path to spec file (default: astropods.yml)")
	cmd.Flags().Bool("no-build", false, "Skip building the image before pushing")
	cmd.Flags().Bool("allow-dirty", false, "Push even when blueprint is built from uncommitted changes")
	cmd.Flags().StringP("visibility", "V", "", "Set visibility: public or private")
	cmd.Flags().BoolP("yes", "y", false, "Skip confirmation prompts, including pushing over an existing blueprint")
	cmd.Flags().Bool("allow-account-override", false, "Allow push when the account prefix in the spec differs from the current account")
	cmd.Flags().Bool("json", false, "Print the build ID and blueprint as JSON on success; progress moves to stderr")
	cmd.Flags().StringP("message", "m", "", "Describe this push; replaces the Git commit message shown on the build")
}

func init() {
	rootCmd.AddCommand(blueprintCmd)
	blueprintCmd.AddCommand(blueprintListCmd)
	blueprintCmd.AddCommand(blueprintCreateCmd)
	blueprintCmd.AddCommand(blueprintGetCmd)
	blueprintCmd.AddCommand(blueprintBuildCmd)
	blueprintCmd.AddCommand(blueprintPushCmd)
	blueprintCmd.AddCommand(blueprintArchiveCmd)
	blueprintCmd.AddCommand(blueprintSetCmd)
	blueprintListCmd.Flags().Bool("json", false, "Print raw JSON output")
	blueprintListCmd.Flags().Bool("archived", false, "List archived blueprints instead of active ones")
	blueprintGetCmd.Flags().Bool("json", false, "Print raw JSON output")
	blueprintGetCmd.Flags().Bool("card", false, "Show agent description")
	blueprintGetCmd.Flags().Bool("template", false, "Show deployment variables and secrets")

	blueprintCreateCmd.Flags().StringP("visibility", "V", string(VisibilityPrivate), "Set visibility: public or private")
	// A bool, with --repo carrying the repository: cobra's NoOptDefVal would
	// accept only --connect=<url> and read the space form's URL as an argument.
	blueprintCreateCmd.Flags().Bool("connect", false, "Connect a GitHub repository so pushes build the blueprint")
	registerConnectFlags(blueprintCreateCmd)
	blueprintSetCmd.Flags().StringP("visibility", "V", "", "Set visibility: public or private")
	registerPushFlags(blueprintPushCmd)
	blueprintBuildCmd.Flags().StringP("file", "f", "", "Path to spec file (default: astropods.yml)")

	// Top-level aliases
	topLevelBuildCmd := &cobra.Command{
		Use:   "build [name]",
		Short: blueprintBuildCmd.Short,
		Long:  blueprintBuildCmd.Long,
		Args:  optionalValidAgentName,
		RunE:  runBlueprintBuild,
	}
	topLevelBuildCmd.Flags().StringP("file", "f", "", "Path to spec file (default: astropods.yml)")
	rootCmd.AddCommand(topLevelBuildCmd)

	topLevelPushCmd := &cobra.Command{
		Use:   "push [name]",
		Short: blueprintPushCmd.Short,
		Long:  blueprintPushCmd.Long,
		Args:  optionalValidAgentName,
		RunE:  runBlueprintPush,
	}
	rootCmd.AddCommand(topLevelPushCmd)
	registerPushFlags(topLevelPushCmd)
}

// resolveSpecAndName resolves the spec path, validates it, and returns the agent
// name and the agent's declared runtime. The name comes from args[0] if
// provided, otherwise from the spec's name field.
func resolveSpecAndName(cmd *cobra.Command, args []string) (specPath, name, runtime string, err error) {
	specPath, err = resolveSpecPathFromCwd(flagString(cmd, "file"))
	if err != nil {
		return
	}
	astroSpec, err := validateSpecFile(specPath)
	if err != nil {
		return
	}
	_, name = spec.SplitAgentName(astroSpec.Name)
	if len(args) > 0 {
		name = args[0]
	}
	runtime = astroSpec.Agent.Runtime()
	return
}

func runBlueprintBuild(cmd *cobra.Command, args []string) error {
	specPath, name, runtime, err := resolveSpecAndName(cmd, args)
	if err != nil {
		return err
	}
	verbose, _ := cmd.Root().PersistentFlags().GetBool("verbose")
	platform, _ := resolveBuildPlatform(buildinfo.DefaultServerURL, runtime)
	return runBuild(cmd.Context(), specPath, name, generateBuildID(), []string{platform}, false, verbose, false)
}

func runBlueprintPush(cmd *cobra.Command, args []string) error {
	vis, err := ParseVisibility(cmd)
	if err != nil {
		return err
	}
	specPath, err := resolveSpecPathFromCwd(flagString(cmd, "file"))
	if err != nil {
		return err
	}
	astroSpec, err := validateSpecFile(specPath)
	if err != nil {
		return err
	}
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}

	// Resolve name: arg overrides spec; account always comes from the login token.
	specAccount, agentName := spec.SplitAgentName(astroSpec.Name)

	// --json keeps stdout to the result object alone, so the override warnings
	// have to go to stderr with the rest of the human output.
	jsonOut, _ := cmd.Flags().GetBool("json")
	warnW := cmd.OutOrStdout()
	if jsonOut {
		warnW = cmd.ErrOrStderr()
	}

	allowAccountOverride, _ := cmd.Flags().GetBool("allow-account-override")
	if specAccount != "" && !strings.EqualFold(specAccount, at.Account) {
		if !allowAccountOverride {
			return errAccountMismatch(specAccount, at.Account)
		}
		fmt.Fprintf(warnW, "%s⚠%s  spec account %q overridden to current account %q\n", colorYellow, colorReset, specAccount, at.Account) //nolint:errcheck
	}

	if len(args) > 0 {
		if args[0] != agentName {
			fmt.Fprintf(warnW, "%s⚠%s  spec name %q overridden to %q\n", colorYellow, colorReset, agentName, args[0]) //nolint:errcheck
		}
		agentName = args[0]
	}

	noBuild, _ := cmd.Flags().GetBool("no-build")
	yes, _ := cmd.Flags().GetBool("yes")
	allowDirty, _ := cmd.Flags().GetBool("allow-dirty")
	message, _ := cmd.Flags().GetString("message")

	personalAccount := ""
	if !auth.UsesMachineCredentials() {
		personalAccount, err = accountNewStorage().GetPersonalAccount()
		if err != nil {
			return err
		}
	}
	agentName, err = resolvePushName(cmd.Context(), warnW, pushBaseURL(), at, agentName, personalAccount, specPath, yes, verbose)
	if err != nil {
		return err
	}

	platform, skipPush := resolveBuildPlatform(pushBaseURL(), astroSpec.Agent.Runtime())
	return runPush(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), at, PushPipelineConfig{
		SpecPath:   specPath,
		AgentName:  agentName,
		SkipBuild:  noBuild,
		SkipPush:   skipPush,
		AllowDirty: allowDirty,
		Platform:   platform,
		Visibility: vis,
		Yes:        yes,
		Verbose:    verbose,
		JSON:       jsonOut,
		Message:    strings.TrimSpace(message),
	})
}

// blueprintLatestVersion returns the version with the most recent PublishedAt, or nil if there are none.
func blueprintLatestVersion(versions []blueprintVersionSummary) *blueprintVersionSummary {
	var latest *blueprintVersionSummary
	for i := range versions {
		if latest == nil || versions[i].PublishedAt > latest.PublishedAt {
			latest = &versions[i]
		}
	}
	return latest
}

func blueprintBaseURL() string {
	if blueprintServerURLOverride != "" {
		return strings.TrimSuffix(blueprintServerURLOverride, "/")
	}
	return strings.TrimSuffix(buildinfo.DefaultServerURL, "/")
}

// Response types

type blueprintCard struct {
	Body string `json:"body"`
}

type blueprintVersionSummary struct {
	BuildID     string         `json:"build_id"`
	PublishedAt string         `json:"published_at"`
	Readme      string         `json:"readme,omitempty"`
	AgentCard   *blueprintCard `json:"agent_card,omitempty"`
}

type blueprintMetrics struct {
	LifetimeMessages int64 `json:"lifetime_messages"`
	DeployCount      int64 `json:"deploy_count"`
}

type blueprintItem struct {
	UID        string                    `json:"uid,omitempty"`
	Account    string                    `json:"account"`
	Name       string                    `json:"name"`
	Visibility string                    `json:"visibility"`
	ArchivedAt *time.Time                `json:"archived_at,omitempty"`
	Versions   []blueprintVersionSummary `json:"versions"`
	Metrics    *blueprintMetrics         `json:"metrics"`
	DraftCard  *blueprintCard            `json:"draft_card,omitempty"`
	// AgentType is hosted or external. LastTraceAt is when the agent's ingest
	// keys last sent traces; the server sends it to account members only.
	AgentType   string     `json:"agent_type,omitempty"`
	LastTraceAt *time.Time `json:"last_trace_at,omitempty"`
}

// external reports whether the agent runs outside Astropods. A server that
// sends no agent_type is older than the field, so an agent with no build
// counts as external there, as it did before.
func (bp blueprintItem) external() bool {
	if bp.AgentType != "" {
		return bp.AgentType == agentTypeExternal
	}
	return len(bp.Versions) == 0
}

const agentTypeExternal = "external"

// blueprintEffectiveBody mirrors the client's getBlueprintReadme priority:
// latest version's agent_card.body > draft_card.body > latest version's readme.
func blueprintEffectiveBody(bp blueprintItem) string {
	latest := blueprintLatestVersion(bp.Versions)
	if latest != nil && latest.AgentCard != nil && latest.AgentCard.Body != "" {
		return latest.AgentCard.Body
	}
	if bp.DraftCard != nil && bp.DraftCard.Body != "" {
		return bp.DraftCard.Body
	}
	if latest != nil && latest.Readme != "" {
		return latest.Readme
	}
	return ""
}

type listBlueprintsResponse struct {
	Agents []blueprintItem `json:"agents"`
	Count  int             `json:"count"`
}

type templateVariable struct {
	Targets     []string `json:"targets"`
	Secret      bool     `json:"secret"`
	Optional    bool     `json:"optional"`
	Default     string   `json:"default,omitempty"`
	Label       string   `json:"label,omitempty"`
	Description string   `json:"description,omitempty"`
}

type deploymentTemplateResponse struct {
	Variables map[string]templateVariable `json:"variables"`
}

// --- handlers ---

func runBlueprintList(cmd *cobra.Command, _ []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}

	archived, _ := cmd.Flags().GetBool("archived")
	u := apiPath(blueprintBaseURL(), at.Account, "agents")
	if archived {
		u += "?archived=true"
	}
	var result listBlueprintsResponse
	if _, err := apiCall(cmd.Context(), http.MethodGet, u, nil, at.Token, verbose, &result); err != nil {
		return err
	}

	// An external agent has no blueprint, so the list leaves it out. Only the
	// server's agent_type says so: without it a draft looks the same, and
	// main shows drafts as pending.
	listed := len(result.Agents)
	result.Agents = slices.DeleteFunc(result.Agents, func(bp blueprintItem) bool { return bp.AgentType == agentTypeExternal })
	result.Count -= listed - len(result.Agents)

	w := cmd.OutOrStdout()

	if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
		return writeJSON(w, result)
	}

	if len(result.Agents) == 0 {
		if archived {
			fmt.Fprintf(w, "%sNo archived blueprints found in account %s%s\n", colorDim, at.Account, colorReset) //nolint:errcheck,gosec
		} else {
			fmt.Fprintf(w, "%sNo blueprints found in account %s%s\n", colorDim, at.Account, colorReset) //nolint:errcheck,gosec
		}
		return nil
	}

	cyan := color.New(theme.PrimaryFatihAttr)
	dim := color.New(color.Faint)

	if archived {
		dim.Fprintf(w, "%-*s  %-*s  %-10s  %-7s  %-*s  %s\n", tableTimeWidth, "Published", tableBuildWidth, "Build", "Visibility", "Deploys", tableTimeWidth, "Archived", "Name") //nolint:errcheck,gosec
	} else {
		dim.Fprintf(w, "%-*s  %-*s  %-10s  %-7s  %s\n", tableTimeWidth, "Published", tableBuildWidth, "Build", "Visibility", "Deploys", "Name") //nolint:errcheck,gosec
	}
	for _, bp := range result.Agents {
		latest := blueprintLatestVersion(bp.Versions)
		published, buildID := "pending", ""
		if latest != nil {
			published = truncate(latest.PublishedAt, tableTimeWidth)
			buildID = latest.BuildID
		}
		deploys := ""
		if bp.Metrics != nil {
			deploys = fmt.Sprintf("%d", bp.Metrics.DeployCount)
		}
		dim.Fprintf(w, "%-*s  %-*s  %-10s  %-7s  ", tableTimeWidth, published, tableBuildWidth, buildID, bp.Visibility, deploys) //nolint:errcheck,gosec
		if archived {
			archivedAt := ""
			if bp.ArchivedAt != nil {
				archivedAt = truncate(bp.ArchivedAt.Format(time.RFC3339), tableTimeWidth)
			}
			dim.Fprintf(w, "%-*s  ", tableTimeWidth, archivedAt) //nolint:errcheck,gosec
		}
		cyan.Fprintf(w, "%s\n", bp.Name) //nolint:errcheck,gosec
	}
	return nil
}

func printBlueprintNextSteps(w io.Writer) {
	boldPrimary := lipgloss.NewStyle().Bold(true).Foreground(theme.Primary)
	dim := lipgloss.NewStyle().Faint(true)

	var lines []string
	lines = append(lines, boldPrimary.Render("Waiting for first push..."))
	lines = append(lines, "")
	lines = append(lines, fmt.Sprintf("  %s   %s", boldPrimary.Render(buildinfo.BinaryName+" blueprint push"), dim.Render("push your agent image")))

	box := theme.Box(lines)

	fmt.Fprintln(w)      //nolint:errcheck,gosec
	fmt.Fprintln(w, box) //nolint:errcheck,gosec
	fmt.Fprintln(w)      //nolint:errcheck,gosec
}

func runBlueprintCreate(cmd *cobra.Command, args []string) error {
	name := args[0]
	opts := connectOptionsFromFlags(cmd)
	// --repo implies --connect: naming a repository and not connecting it would
	// mean nothing here.
	connecting := flagBool(cmd, "connect") || opts.Repo != ""
	var target connectTarget
	if connecting {
		_, specDir, err := resolveConnectBlueprint(cmd, args)
		if err != nil {
			return err
		}
		if target, err = resolveConnectTarget(opts, specDir); err != nil {
			return err
		}
	}

	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}

	vis, err := ParseVisibility(cmd)
	if err != nil {
		return err
	}
	visibility := string(vis)

	w := cmd.OutOrStdout()
	body := map[string]any{"name": name, "visibility": visibility}
	var prepared preparedConnection
	if connecting {
		if prepared, err = prepareConnection(cmd.Context(), at, target, opts.NoBrowser, verbose, w); err != nil {
			return err
		}
		// Scan only looks for the subdirectory's astropods.yml, but link refuses a
		// subdirectory the branch doesn't have, which would leave a blueprint
		// behind that can't be connected.
		if prepared.SubPath != "" && !prepared.SpecFound {
			return errConnectSubdirNotOnGitHub(prepared.Base, prepared.SubPath, prepared.Branch)
		}
		if err := checkRepoNotConnected(cmd.Context(), at, prepared, verbose); err != nil {
			return err
		}
		// The server sets up the push webhook before it creates the blueprint,
		// so a repository it can't build from leaves no blueprint behind.
		body["github"] = map[string]string{"repo_full_name": prepared.Base}
	}

	fmt.Fprintf(w, "%s→%s Creating blueprint %s%s%s\n", colorCyan, colorReset, colorBold, name, colorReset) //nolint:errcheck,gosec

	u := apiPath(blueprintBaseURL(), at.Account, "agents")
	var created struct {
		Account string `json:"account"`
		Name    string `json:"name"`
	}
	status, err := apiCall(cmd.Context(), http.MethodPost, u, body, at.Token, verbose, &created)
	if status == http.StatusConflict {
		return fmt.Errorf("blueprint %q already exists in account %q", name, at.Account)
	}
	if err != nil {
		if connecting {
			return explainGitHubError(err, prepared.Base)
		}
		return err
	}

	if connecting {
		if _, err := finishConnection(cmd.Context(), at, name, prepared, opts.NoBuild, verbose, w); err != nil {
			// The blueprint exists now, and an archived name stays taken, so the
			// way forward is connecting it, not creating it again.
			return errConnectCreatedNotConnected(name, prepared.repoFullName(), msgConnectRetryCommand(name, opts), explainError(err))
		}
		return nil
	}
	printBlueprintNextSteps(w)
	return nil
}

func runBlueprintGet(cmd *cobra.Command, args []string) error {
	name := args[0]
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}

	u := apiPath(blueprintBaseURL(), at.Account, "agents", name)
	var bp blueprintItem
	status, err := apiCall(cmd.Context(), http.MethodGet, u, nil, at.Token, verbose, &bp)
	if isNotFound(status, err) {
		return fmt.Errorf("blueprint %q not found in account %q", name, at.Account)
	}
	if err != nil {
		return err
	}

	w := cmd.OutOrStdout()

	if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
		return writeJSON(w, bp)
	}

	bold := lipgloss.NewStyle().Bold(true)
	dim := lipgloss.NewStyle().Faint(true)
	accent := lipgloss.NewStyle().Foreground(theme.Primary)

	fmt.Fprintln(w, bold.Render(bp.Name)+"  "+dim.Render(bp.Account))   //nolint:errcheck,gosec
	fmt.Fprintf(w, "  Visibility:  %s\n", accent.Render(bp.Visibility)) //nolint:errcheck,gosec
	if bp.Metrics != nil {
		fmt.Fprintf(w, "  Deploys:     %d\n", bp.Metrics.DeployCount) //nolint:errcheck,gosec
	}
	if bp.ArchivedAt != nil {
		fmt.Fprintf(w, "  Archived:    %s\n", bp.ArchivedAt.Format(time.RFC3339)) //nolint:errcheck,gosec
	}
	if len(bp.Versions) == 0 {
		printBlueprintNextSteps(w)
	} else {
		fmt.Fprintln(w)                         //nolint:errcheck,gosec
		fmt.Fprintln(w, dim.Render("Versions")) //nolint:errcheck,gosec
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, v := range bp.Versions {
			fmt.Fprintf(tw, "  %s\t%s\n", v.BuildID, v.PublishedAt) //nolint:errcheck,gosec
		}
		tw.Flush() //nolint:errcheck,gosec
	}

	if showTemplate, _ := cmd.Flags().GetBool("template"); showTemplate {
		tu := apiPath(blueprintBaseURL(), at.Account, "agents", name, "deployment-template")
		var tmpl deploymentTemplateResponse
		if _, err := apiCall(cmd.Context(), http.MethodPost, tu, map[string]any{}, at.Token, verbose, &tmpl); err != nil {
			return err
		}
		printDeploymentTemplate(w, tmpl, dim)
	}

	if showCard, _ := cmd.Flags().GetBool("card"); showCard {
		if body := blueprintEffectiveBody(bp); body != "" {
			rendered, err := glamour.Render(body, "auto")
			if err != nil {
				rendered = body
			}
			fmt.Fprintln(w)         //nolint:errcheck,gosec
			fmt.Fprint(w, rendered) //nolint:errcheck,gosec
		}
	}

	return nil
}

const varDescMaxLen = 60

func printDeploymentTemplate(w io.Writer, tmpl deploymentTemplateResponse, dim lipgloss.Style) {
	fmt.Fprintln(w)                                                            //nolint:errcheck,gosec
	fmt.Fprintln(w, dim.Render("Variables and secrets needed for deployment")) //nolint:errcheck,gosec

	// Sort variables: required first, then optional; alphabetical within each group.
	var required, optional []string
	for k, v := range tmpl.Variables {
		if v.Optional {
			optional = append(optional, k)
		} else {
			required = append(required, k)
		}
	}
	sort.Strings(required)
	sort.Strings(optional)

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	writeVarRows(tw, required, tmpl.Variables, false)
	writeVarRows(tw, optional, tmpl.Variables, true)
	tw.Flush() //nolint:errcheck,gosec
}

func writeVarRows(tw *tabwriter.Writer, keys []string, vars map[string]templateVariable, isOptional bool) {
	for _, k := range keys {
		v := vars[k]
		var notes []string
		if v.Secret {
			notes = append(notes, "secret")
		}
		if isOptional {
			if v.Default != "" {
				notes = append(notes, "default: "+v.Default)
			} else {
				notes = append(notes, "optional")
			}
		}
		suffix := ""
		if len(notes) > 0 {
			suffix = "(" + strings.Join(notes, ", ") + ")"
		}
		desc := v.Description
		if v.Label != "" && v.Label != k {
			desc = v.Label
			if v.Description != "" {
				desc += " — " + v.Description
			}
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", k, truncate(desc, varDescMaxLen), suffix) //nolint:errcheck,gosec
	}
}

func runBlueprintArchive(cmd *cobra.Command, args []string) error {
	name := args[0]
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}

	w := cmd.OutOrStdout()
	fmt.Fprintf(w, "%s→%s Archiving blueprint %s%s%s\n", colorCyan, colorReset, colorBold, name, colorReset) //nolint:errcheck,gosec

	u := apiPath(blueprintBaseURL(), at.Account, "agents", name, "archive")
	status, err := apiCall(cmd.Context(), http.MethodPost, u, nil, at.Token, verbose, nil)
	if isNotFound(status, err) {
		return fmt.Errorf("blueprint %q not found in account %q", name, at.Account)
	}
	if err != nil {
		return err
	}

	fmt.Fprintf(w, "  %s✓%s %s%s%s archived\n", colorGreen, colorReset, colorBold, name, colorReset) //nolint:errcheck,gosec
	return nil
}

func runBlueprintSet(cmd *cobra.Command, args []string) error {
	name := args[0]

	vis, err := ParseVisibility(cmd)
	if err != nil {
		return err
	}
	if vis == VisibilityUnset {
		return fmt.Errorf("nothing to update — specify --visibility public or --visibility private")
	}
	visibility := string(vis)

	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}

	w := cmd.OutOrStdout()
	fmt.Fprintf(w, "%s→%s Setting %s%s%s to %s\n", colorCyan, colorReset, colorBold, name, colorReset, visibility) //nolint:errcheck,gosec

	u := apiPath(blueprintBaseURL(), at.Account, "agents", name, "visibility")
	status, err := apiCall(cmd.Context(), http.MethodPut, u, map[string]string{
		"visibility": visibility,
	}, at.Token, verbose, nil)
	if isNotFound(status, err) {
		return fmt.Errorf("blueprint %q not found in account %q", name, at.Account)
	}
	if err != nil {
		return err
	}

	if vis == VisibilityPrivate {
		fmt.Fprintf(w, "  %s⚠%s  %s\n", colorYellow, colorReset, msgPrivateVisibilityExistingDeploymentsWarning()) //nolint:errcheck,gosec
	}
	fmt.Fprintf(w, "  %s✓%s %s%s%s is now %s\n", colorGreen, colorReset, colorBold, name, colorReset, visibility) //nolint:errcheck,gosec
	return nil
}
