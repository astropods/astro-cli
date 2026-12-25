package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"
	"github.com/fatih/color"
	"github.com/spf13/cobra"

	"github.com/astropods/astro-cli/internal/buildinfo"
	"github.com/astropods/astro-cli/internal/theme"
)

const agentLogsDefaultWindow = 15 * time.Minute

// agentLogsDefaultLines is how many recent lines `ast agent logs` prints by
// default. The server defaults to 200, which is a few seconds of a debug-level sidecar.
const agentLogsDefaultLines = 500

const agentLogsMaxLines = 50000

// agentLogsPageLines is astro-server's loki.MaxPageSize.
const agentLogsPageLines = 5000

const agentLogsMCPLimit = agentLogsPageLines

func agentLogsLimitCap() int {
	if runningUnderMCP() {
		return agentLogsMCPLimit
	}
	return agentLogsMaxLines
}

// agentServerURLOverride is set in tests to redirect API calls to a test server.
var agentServerURLOverride string

func agentBaseURL() string {
	if agentServerURLOverride != "" {
		return strings.TrimSuffix(agentServerURLOverride, "/")
	}
	return strings.TrimSuffix(buildinfo.DefaultServerURL, "/")
}

var agentCmd = &cobra.Command{
	Use:     "agent",
	Aliases: []string{"agents"},
	Short:   "Manage agents and their deployments",
}

var agentListCmd = &cobra.Command{
	Use:   "list",
	Short: "List agents in the active account",
	RunE:  runAgentList,
}

var agentGetCmd = &cobra.Command{
	Use:   "get",
	Short: "Get details for a deployed agent",
	Args:  agentTargetArgs,
	RunE:  runAgentGet,
}

var agentPauseCmd = &cobra.Command{
	Use:   "pause",
	Short: "Pause a running agent",
	Args:  agentTargetArgs,
	RunE:  runAgentPause,
}

var agentResumeCmd = &cobra.Command{
	Use:   "resume",
	Short: "Resume a paused agent",
	Args:  agentTargetArgs,
	RunE:  runAgentResume,
}

var agentDeleteCmd = &cobra.Command{
	Use:   "delete",
	Short: "Delete a deployed agent",
	Args:  agentTargetArgs,
	RunE:  runAgentDelete,
}

var agentHistoryCmd = &cobra.Command{
	Use:   "history",
	Short: "List deployment history for an agent",
	Args:  agentTargetArgs,
	RunE:  runAgentHistory,
}

var agentRestartCmd = &cobra.Command{
	Use:   "restart",
	Short: "Restart a running agent",
	Args:  agentTargetArgs,
	RunE:  runAgentRestart,
}

var agentLogsCmd = &cobra.Command{
	Use:   "logs",
	Short: "Fetch logs for a deployed agent",
	Args:  agentTargetArgs,
	RunE:  runAgentLogs,
}

func init() {
	rootCmd.AddCommand(agentCmd)
	agentCmd.AddCommand(agentListCmd)
	agentCmd.AddCommand(agentGetCmd)
	agentCmd.AddCommand(agentPauseCmd)
	agentCmd.AddCommand(agentResumeCmd)
	agentCmd.AddCommand(agentDeleteCmd)
	agentCmd.AddCommand(agentHistoryCmd)
	agentCmd.AddCommand(agentRestartCmd)
	agentCmd.AddCommand(agentLogsCmd)
	agentCmd.AddCommand(agentTriggerCmd)

	agentListCmd.Flags().Bool("json", false, "Print raw JSON output")
	agentGetCmd.Flags().Bool("json", false, "Print raw JSON output")
	registerAgentTargetFlags(agentGetCmd)
	registerAgentTargetFlags(agentPauseCmd)
	registerAgentTargetFlags(agentResumeCmd)
	registerAgentTargetFlags(agentDeleteCmd)
	registerAgentTargetFlags(agentHistoryCmd)
	registerAgentTargetFlags(agentRestartCmd)
	registerAgentTargetFlags(agentLogsCmd)
	registerAgentTargetFlags(agentTriggerCmd)
	agentDeleteCmd.Flags().String("confirm", "", "Skip prompt by passing the agent name or ID as confirmation")
	agentHistoryCmd.Flags().Bool("json", false, "Print raw JSON output")
	agentRestartCmd.Flags().String("component", "", "Component to restart (agent)")
	agentRestartCmd.MarkFlagRequired("component") //nolint:errcheck,gosec
	agentLogsCmd.Flags().String("workload", "", "Workload to read logs from, optionally with a container suffix (workload[/container]). Workload accepts the full name (e.g. my-agent-knowledge-vectors), an entry-name suffix (e.g. vectors), or a component (agent, messaging, collector). Container picks a specific container in the pod (e.g. agent/messaging); omitting it reads logs from all containers in the workload. Defaults to the agent workload.")
	since := logTimeFlag{name: "since", ago: daysDuration(agentLogsDefaultWindow)}
	agentLogsCmd.Flags().Var(&since, "since", "How far back to read: a duration ago, such as 2h or 7d, or an RFC3339 timestamp. With --until alone, counts back from --until. Returns at most the newest --limit lines in that window")
	// String keeps Go's format so Set can re-parse it; only the displayed default is shortened.
	agentLogsCmd.Flags().Lookup("since").DefValue = formatLogWindow(agentLogsDefaultWindow)
	agentLogsCmd.Flags().Int("limit", agentLogsDefaultLines, msgLogsLimitUsage(agentLogsMaxLines))
	agentLogsCmd.Flags().Var(&logTimeFlag{name: "until"}, "until", "Read up to, but not including, this time: a duration ago or an RFC3339 timestamp")
	agentLogsCmd.Flags().BoolP("tail", "t", false, "Stream logs in real time, starting from now. Cannot be combined with --since, --until, or --limit")
}

type agentDeployment struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	DisplayName     string `json:"display_name,omitempty"`
	BuildID         string `json:"build_id"`
	Namespace       string `json:"namespace"`
	Status          string `json:"status"`
	CreatedAt       string `json:"created_at"`
	EnvironmentID   string `json:"environment_id,omitempty"`
	EnvironmentName string `json:"environment_name,omitempty"`
}

type listDeploymentsResponse struct {
	Deployments []agentDeployment `json:"deployments"`
	Count       int               `json:"count"`
}

type containerStatus struct {
	Name string `json:"name"`
}

type workloadDetail struct {
	Name       string            `json:"name"`
	Kind       string            `json:"kind"`
	Component  string            `json:"component"`
	Schedule   string            `json:"schedule"`
	Containers []containerStatus `json:"containers"`
}

type deploymentDetail struct {
	ID        string           `json:"id"`
	Workloads []workloadDetail `json:"workloads"`
}

// resolveWorkloadTarget picks a workload (and optional container) from the
// deployment detail based on a user-supplied identifier of the form
// "workload[/container]". The workload portion may be:
//   - empty: defaults to the "agent" component
//   - an exact workload name (e.g. "my-agent-knowledge-vectors")
//   - an entry-name suffix (e.g. "vectors" — matches "*-knowledge-vectors",
//     "*-ingestion-vectors", etc.)
//   - a component label (e.g. "agent", "messaging", "knowledge", "collector")
//
// When the identifier could match multiple workloads (e.g. component "knowledge"
// with several entries), the error message lists the candidates. The optional
// container suffix is validated against the resolved workload's container list
// when that list is known; otherwise it is passed through for the server to
// validate.
func resolveWorkloadTarget(workloads []workloadDetail, requested string) (string, string, error) {
	workloadReq, container, _ := strings.Cut(requested, "/")
	available := workloadNames(workloads)

	var resolved *workloadDetail
	if workloadReq == "" {
		for i, wl := range workloads {
			if wl.Component == "agent" {
				resolved = &workloads[i]
				break
			}
		}
		if resolved == nil {
			return "", "", errNoAgentWorkload(available)
		}
	} else {
		// Exact name match.
		for i, wl := range workloads {
			if wl.Name == workloadReq {
				resolved = &workloads[i]
				break
			}
		}
		if resolved == nil {
			// Match by component or by entry-name suffix.
			matches := []workloadDetail{}
			for _, wl := range workloads {
				if wl.Component == workloadReq || strings.HasSuffix(wl.Name, "-"+workloadReq) {
					matches = append(matches, wl)
				}
			}
			switch len(matches) {
			case 1:
				resolved = &matches[0]
			case 0:
				return "", "", errWorkloadNotFound(workloadReq, available)
			default:
				names := make([]string, 0, len(matches))
				for _, wl := range matches {
					names = append(names, wl.Name)
				}
				return "", "", errWorkloadAmbiguous(workloadReq, names)
			}
		}
	}

	if container != "" && len(resolved.Containers) > 0 {
		found := false
		names := make([]string, 0, len(resolved.Containers))
		for _, c := range resolved.Containers {
			names = append(names, c.Name)
			if c.Name == container {
				found = true
			}
		}
		if !found {
			return "", "", errContainerNotInWorkload(container, resolved.Name, names)
		}
	}

	return resolved.Name, container, nil
}

func workloadNames(workloads []workloadDetail) []string {
	parts := make([]string, 0, len(workloads))
	for _, wl := range workloads {
		parts = append(parts, wl.Name)
	}
	return parts
}

type deploymentDetailResponse struct {
	Deployment deploymentDetail `json:"deployment"`
}

func getDeploymentDetail(cmd *cobra.Command, id string, at AccountToken, verbose bool) (*deploymentDetail, error) {
	u := fmt.Sprintf("%s/api/v1/deployments/%s", agentBaseURL(), url.PathEscape(id))
	var result deploymentDetailResponse
	if _, err := apiCall(cmd.Context(), http.MethodGet, u, nil, at.Token, verbose, &result); err != nil {
		return nil, err
	}
	return &result.Deployment, nil
}

type deploymentHistoryRecord struct {
	ID         string `json:"id"`
	AgentName  string `json:"agent_name"`
	Revision   int    `json:"revision"`
	BuildID    string `json:"build_id"`
	Status     string `json:"status"`
	DeployedAt string `json:"deployed_at"`
}

type deploymentHistoryResponse struct {
	Deployments []deploymentHistoryRecord `json:"deployments"`
	Count       int                       `json:"count"`
}

func runAgentGet(cmd *cobra.Command, args []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}

	dep, err := resolveAgentTarget(cmd, at, verbose)
	if err != nil {
		return err
	}

	full, fullErr := getAgentDeploymentFull(cmd.Context(), dep.ID, at, verbose)

	var workloads []workloadDetail
	if fullErr == nil {
		workloads = full.Workloads
	} else if legacy, legacyErr := getDeploymentDetail(cmd, dep.ID, at, verbose); legacyErr == nil {
		workloads = legacy.Workloads
	}

	// A failed read drops its own section instead of failing the command.
	status, _ := getDeploymentStatus(cmd.Context(), dep.ID, at, verbose)
	runtime, _ := getDeploymentRuntime(cmd.Context(), dep.ID, at, verbose)
	alerts, _ := getDeploymentAlerts(cmd.Context(), dep.ID, workloadComponents(workloads), at, verbose)

	w := cmd.OutOrStdout()

	if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
		if fullErr == nil {
			return writeJSON(w, agentGetOutput{
				agentDeploymentFull: *full,
				Status:              status,
				Runtime:             runtime,
				Alerts:              alerts,
			})
		}
		return writeJSON(w, dep)
	}

	bold := lipgloss.NewStyle().Bold(true)
	dim := lipgloss.NewStyle().Faint(true)
	accent := lipgloss.NewStyle().Foreground(theme.Primary)

	deployed := dep.CreatedAt

	statusStyle := dim
	switch dep.Status {
	case "active":
		statusStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	case "failed":
		statusStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	}

	fmt.Fprintln(w, bold.Render(deploymentLabel(dep))+"  "+dim.Render(at.Account)) //nolint:errcheck,gosec
	fmt.Fprintf(w, "  Status:     %s\n", statusStyle.Render(dep.Status))           //nolint:errcheck,gosec
	printStatusDetail(w, status)
	if dep.EnvironmentName != "" {
		fmt.Fprintf(w, "  Environment: %s\n", dep.EnvironmentName) //nolint:errcheck,gosec
	}
	fmt.Fprintf(w, "  Build:      %s\n", accent.Render(dep.BuildID)) //nolint:errcheck,gosec
	fmt.Fprintf(w, "  Deployed:   %s\n", deployed)                   //nolint:errcheck,gosec
	fmt.Fprintf(w, "  Namespace:  %s\n", dep.Namespace)              //nolint:errcheck,gosec
	fmt.Fprintf(w, "  ID:         %s\n", dim.Render(dep.ID))         //nolint:errcheck,gosec

	if fullErr == nil {
		if messaging := messagingEndpoint(full.ExternalURLs); messaging != nil && messaging.URL != "" {
			fmt.Fprintf(w, "  %s\n", msgLaunchURLLine(messaging.URL)) //nolint:errcheck,gosec
			if messaging.Ready {
				fmt.Fprintf(w, "  %s\n", msgLaunchURLReady()) //nolint:errcheck,gosec
			} else {
				fmt.Fprintf(w, "  %s\n", msgLaunchURLPending(messaging.Message)) //nolint:errcheck,gosec
			}
		}
	}

	if len(workloads) > 0 {
		fmt.Fprintf(w, "  Components:\n") //nolint:errcheck,gosec
		for _, wl := range workloads {
			component := wl.Component
			if component == "" {
				component = wl.Name
			}
			// Show workload name alongside component so users can pass it to
			// `agent logs --workload <name>` for non-agent components.
			suffix := ""
			if wl.Name != "" && wl.Name != component {
				suffix = " " + dim.Render("("+wl.Name+")")
			}
			if wl.Schedule != "" {
				suffix += "  " + accent.Render(wl.Schedule)
			}
			fmt.Fprintf(w, "    %s%s\n", dim.Render(component), suffix) //nolint:errcheck,gosec
			printContainerStates(w, wl.Name, runtime)
		}
	}
	printAlerts(w, alerts)
	return nil
}

// runAgentDeploymentList prints deployments only.
func runAgentDeploymentList(cmd *cobra.Command, _ []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}

	result, err := listAccountDeployments(cmd.Context(), at, verbose)
	if err != nil {
		return err
	}

	w := cmd.OutOrStdout()

	if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
		return writeJSON(w, result)
	}

	if result.Count == 0 {
		fmt.Fprintf(w, "%sNo deployments found in account %s%s\n", colorDim, at.Account, colorReset) //nolint:errcheck,gosec
		return nil
	}

	cyan := color.New(theme.PrimaryFatihAttr)
	dim := color.New(color.Faint)

	// compute dynamic column widths from data
	statusW := len("Status")
	blueprintW := len("Blueprint")
	envW := len("Environment")
	for _, d := range result.Deployments {
		if n := len(d.Status); n > statusW {
			statusW = n
		}
		if n := min(len(d.Name), 20); n > blueprintW {
			blueprintW = n
		}
		if n := min(len(d.EnvironmentName), 20); n > envW {
			envW = n
		}
	}

	const tableIDWidth = 11
	dim.Fprintf(w, "%-*s  %-*s  %-*s  %-*s  %-*s  %-*s  %s\n", tableTimeWidth, "Deployed", tableBuildWidth, "Build", statusW, "Status", blueprintW, "Blueprint", envW, "Environment", tableIDWidth, "ID", "Name") //nolint:errcheck,gosec

	for _, d := range result.Deployments {
		deployed := truncate(d.CreatedAt, tableTimeWidth)
		buildID := truncate(d.BuildID, tableBuildWidth)
		blueprint := truncate(d.Name, blueprintW)

		dim.Fprintf(w, "%-*s  %-*s  ", tableTimeWidth, deployed, tableBuildWidth, buildID) //nolint:errcheck,gosec

		deploymentStatusColor(d.Status).Fprintf(w, "%-*s  ", statusW, d.Status) //nolint:errcheck,gosec

		environment := truncate(d.EnvironmentName, envW)
		if environment == "" {
			environment = "—"
		}
		dim.Fprintf(w, "%-*s  %-*s  %-*s  ", blueprintW, blueprint, envW, environment, tableIDWidth, d.ID) //nolint:errcheck,gosec
		cyan.Fprintf(w, "%s\n", d.DisplayName)                                                             //nolint:errcheck,gosec
	}
	return nil
}

// externalAgent is one external agent in agent list. Status is waiting
// (no trace yet), active (a trace in the last day) or idle, as on the web
// app's agent card. Only the table shows it: the JSON gives last_trace_at,
// so a script does not depend on this machine's clock.
type externalAgent struct {
	Name        string     `json:"name"`
	Status      string     `json:"-"`
	LastTraceAt *time.Time `json:"last_trace_at,omitempty"`
}

const (
	externalStatusWaiting = "waiting"
	externalStatusActive  = "active"
	externalStatusIdle    = "idle"
)

// externalAgentActiveWindow matches the web app's agent card: an agent with a
// trace in the last day is active, and idle after that.
const externalAgentActiveWindow = 24 * time.Hour

func externalAgentStatus(lastTraceAt *time.Time, now time.Time) string {
	switch {
	case lastTraceAt == nil:
		return externalStatusWaiting
	case now.Sub(*lastTraceAt) < externalAgentActiveWindow:
		return externalStatusActive
	default:
		return externalStatusIdle
	}
}

// externalAgentStatusLabel is the Status cell of an external agent: when its
// last trace came, or that it waits for the first one.
func externalAgentStatusLabel(a externalAgent, now time.Time) string {
	if a.LastTraceAt == nil {
		return msgExternalAgentWaiting
	}
	return msgExternalAgentLastTrace(lastUsedLabel(a.LastTraceAt, now))
}

func externalStatusColor(status string) *color.Color {
	switch status {
	case externalStatusActive:
		return color.New(color.FgGreen)
	case externalStatusWaiting:
		return color.New(color.FgYellow)
	default:
		return color.New(color.Faint)
	}
}

type agentListResponse struct {
	Deployments []agentDeployment `json:"deployments"`
	Count       int               `json:"count"`
	// ExternalAgents keeps the names for scripts that read them;
	// ExternalAgentDetails adds each one's last trace.
	ExternalAgents       []string        `json:"external_agents"`
	ExternalAgentDetails []externalAgent `json:"external_agent_details"`
	// NotDeployedAgents are hosted agents with no deployment in the account.
	NotDeployedAgents []notDeployedAgent `json:"not_deployed_agents"`
}

// agentStatusNotDeployed is the agent list status of a hosted agent that has
// no deployment.
const agentStatusNotDeployed = "not deployed"

// notDeployedAgent is a hosted agent with no deployment. BuildID is its
// newest build, empty for a draft, which has none.
type notDeployedAgent struct {
	Name    string `json:"name"`
	BuildID string `json:"build_id,omitempty"`
}

// listNotDeployedAgents returns the hosted agents in listed that have no
// deployment, a draft included.
func listNotDeployedAgents(listed []blueprintItem, deployments []agentDeployment) []notDeployedAgent {
	agents := []notDeployedAgent{}
	for _, a := range listed {
		if a.external() || hasDeployment(deployments, a.Name) {
			continue
		}
		agent := notDeployedAgent{Name: a.Name}
		if v := blueprintLatestVersion(a.Versions); v != nil {
			agent.BuildID = v.BuildID
		}
		agents = append(agents, agent)
	}
	return agents
}

// hasDeployment reports whether the account runs a deployment of the agent.
// A deployment's name is the name of its agent.
func hasDeployment(deployments []agentDeployment, name string) bool {
	return slices.ContainsFunc(deployments, func(d agentDeployment) bool { return d.Name == name })
}

// agentListPageSize is the largest page GET /api/v1/agents/:account sends
// (maxBlueprintListLimit in astro-server handlers/list_filters.go).
const agentListPageSize = 100

// listAccountAgents reads every page of the account's agents from baseURL:
// the archived ones when archived is set, else the active ones. The server
// sends 50 a page when no limit is given, so one read can miss agents.
//
// The offset counts the rows read so far. If an agent is added or archived
// while it pages, a row can move across a page edge: a name read twice is
// kept once, and a row that moves back past the offset is missed.
func listAccountAgents(ctx context.Context, baseURL string, at AccountToken, verbose, archived bool) ([]blueprintItem, error) {
	all := []blueprintItem{}
	seen := map[string]bool{}
	for offset := 0; ; {
		q := url.Values{}
		if archived {
			q.Set("archived", "true")
		}
		q.Set("limit", strconv.Itoa(agentListPageSize))
		q.Set("offset", strconv.Itoa(offset))
		var page listBlueprintsResponse
		if _, err := apiCall(ctx, http.MethodGet, apiPath(baseURL, at.Account, "agents")+"?"+q.Encode(), nil, at.Token, verbose, &page); err != nil {
			return nil, err
		}
		offset += len(page.Agents)
		for _, a := range page.Agents {
			if !seen[a.Name] {
				seen[a.Name] = true
				all = append(all, a)
			}
		}
		if len(page.Agents) == 0 || offset >= page.Count {
			return all, nil
		}
	}
}

// listExternalAgents returns the external agents in listed, from the
// agent_type and last_trace_at of the agent list.
func listExternalAgents(listed []blueprintItem, now time.Time) []externalAgent {
	agents := []externalAgent{}
	for _, a := range listed {
		if a.external() {
			agents = append(agents, externalAgent{Name: a.Name, Status: externalAgentStatus(a.LastTraceAt, now), LastTraceAt: a.LastTraceAt})
		}
	}
	return agents
}

// runAgentList prints every agent: each deployment of a hosted agent, then
// the external agents, which have no blueprint or deployment.
func runAgentList(cmd *cobra.Command, _ []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}
	deployments, err := listAccountDeployments(cmd.Context(), at, verbose)
	if err != nil {
		return err
	}
	listed, err := listAccountAgents(cmd.Context(), agentBaseURL(), at, verbose, false)
	if err != nil {
		return err
	}
	now := time.Now()
	external := listExternalAgents(listed, now)
	notDeployed := listNotDeployedAgents(listed, deployments.Deployments)

	w := cmd.OutOrStdout()
	if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
		names := make([]string, 0, len(external))
		for _, a := range external {
			names = append(names, a.Name)
		}
		return writeJSON(w, agentListResponse{Deployments: deployments.Deployments, Count: deployments.Count, ExternalAgents: names, ExternalAgentDetails: external, NotDeployedAgents: notDeployed})
	}
	if deployments.Count == 0 && len(external) == 0 && len(notDeployed) == 0 {
		fmt.Fprintf(w, "%sNo agents found in account %s%s\n", colorDim, at.Account, colorReset) //nolint:errcheck,gosec
		return nil
	}

	cyan := color.New(theme.PrimaryFatihAttr)
	dim := color.New(color.Faint)
	const tableIDWidth = 11
	statusW, blueprintW, envW := len("Status"), len("Blueprint"), len("Environment")
	for _, d := range deployments.Deployments {
		statusW = max(statusW, len(d.Status))
		blueprintW = max(blueprintW, min(len(d.Name), 20))
		envW = max(envW, min(len(d.EnvironmentName), 20))
	}
	for _, a := range external {
		statusW = max(statusW, len(externalAgentStatusLabel(a, now)))
	}
	if len(notDeployed) > 0 {
		statusW = max(statusW, len(agentStatusNotDeployed))
	}
	for _, a := range notDeployed {
		blueprintW = max(blueprintW, min(len(a.Name), 20))
	}
	const typeW = len("external")
	dim.Fprintf(w, "%-*s  %-*s  %-*s  %-*s  %-*s  %-*s  %-*s  %s\n", tableTimeWidth, "Deployed", tableBuildWidth, "Build", statusW, "Status", typeW, "Type", blueprintW, "Blueprint", envW, "Environment", tableIDWidth, "ID", "Name") //nolint:errcheck,gosec
	for _, d := range deployments.Deployments {
		dim.Fprintf(w, "%-*s  %-*s  ", tableTimeWidth, truncate(d.CreatedAt, tableTimeWidth), tableBuildWidth, truncate(d.BuildID, tableBuildWidth)) //nolint:errcheck,gosec
		deploymentStatusColor(d.Status).Fprintf(w, "%-*s  ", statusW, d.Status)                                                                      //nolint:errcheck,gosec
		environment := truncate(d.EnvironmentName, envW)
		if environment == "" {
			environment = "—"
		}
		dim.Fprintf(w, "%-*s  %-*s  %-*s  %-*s  ", typeW, "hosted", blueprintW, truncate(d.Name, blueprintW), envW, environment, tableIDWidth, d.ID) //nolint:errcheck,gosec
		cyan.Fprintf(w, "%s\n", d.DisplayName)                                                                                                       //nolint:errcheck,gosec
	}
	// A hosted agent that is not deployed has no deployment time, environment
	// or deployment ID. A draft has no build either.
	for _, a := range notDeployed {
		dim.Fprintf(w, "%-*s  %-*s  %-*s  %-*s  %-*s  %-*s  %-*s  ", tableTimeWidth, "—", tableBuildWidth, truncate(cmp.Or(a.BuildID, "—"), tableBuildWidth), statusW, agentStatusNotDeployed, typeW, "hosted", blueprintW, truncate(a.Name, blueprintW), envW, "—", tableIDWidth, "—") //nolint:errcheck,gosec
		cyan.Fprintf(w, "%s\n", a.Name)                                                                                                                                                                                                                                                 //nolint:errcheck,gosec
	}
	// An external agent has no deployment, build, blueprint, environment or
	// deployment ID.
	for _, a := range external {
		dim.Fprintf(w, "%-*s  %-*s  ", tableTimeWidth, "—", tableBuildWidth, "—")                                    //nolint:errcheck,gosec
		externalStatusColor(a.Status).Fprintf(w, "%-*s  ", statusW, externalAgentStatusLabel(a, now))                //nolint:errcheck,gosec
		dim.Fprintf(w, "%-*s  %-*s  %-*s  %-*s  ", typeW, "external", blueprintW, "—", envW, "—", tableIDWidth, "—") //nolint:errcheck,gosec
		cyan.Fprintf(w, "%s\n", a.Name)                                                                              //nolint:errcheck,gosec
	}
	return nil
}

// deploymentStatusColor takes both the list's display labels (Running,
// error) and the stored statuses that history returns (active, failed).
func deploymentStatusColor(status string) *color.Color {
	switch status {
	case "Running", "active":
		return color.New(color.FgGreen)
	case "error", "failed":
		return color.New(color.FgRed)
	default:
		return color.New(color.Faint)
	}
}

// confirmDelete passes when --confirm names one of accepted, and otherwise
// prompts. It prints why it stopped when it returns false.
func confirmDelete(cmd *cobra.Command, title, description string, accepted ...string) bool {
	w := cmd.OutOrStdout()
	confirm, _ := cmd.Flags().GetString("confirm")
	if slices.Contains(accepted, confirm) {
		return true
	}
	if confirm != "" {
		fmt.Fprintf(w, "%sCanceled. Confirmation does not match.%s\n", colorDim, colorReset) //nolint:errcheck,gosec
		return false
	}
	var confirmed bool
	form := huh.NewForm(huh.NewGroup(huh.NewConfirm().Title(title).Description(description).Value(&confirmed)))
	if err := runForm(form); err != nil || !confirmed {
		printCanceled(w)
		return false
	}
	return true
}

func listAccountDeployments(ctx context.Context, at AccountToken, verbose bool) (*listDeploymentsResponse, error) {
	u := agentBaseURL() + "/api/v1/deployments?account=" + url.QueryEscape(at.Account)
	var result listDeploymentsResponse
	if _, err := apiCall(ctx, http.MethodGet, u, nil, at.Token, verbose, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func runAgentPause(cmd *cobra.Command, args []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}

	dep, err := resolveAgentTarget(cmd, at, verbose)
	if err != nil {
		return err
	}
	label := deploymentLabel(dep)

	w := cmd.OutOrStdout()
	fmt.Fprintf(w, "%s→%s Pausing %s%s%s\n", colorCyan, colorReset, colorBold, label, colorReset) //nolint:errcheck,gosec

	u := fmt.Sprintf("%s/api/v1/deployments/%s/stop", agentBaseURL(), url.PathEscape(dep.ID))
	status, err := apiCall(cmd.Context(), http.MethodPost, u, nil, at.Token, verbose, nil)
	if isNotFound(status, err) {
		return errAgentDeploymentNotFound(label)
	}
	if err != nil {
		return err
	}

	fmt.Fprintf(w, "  %s✓%s %s%s%s paused\n", colorGreen, colorReset, colorBold, label, colorReset) //nolint:errcheck,gosec
	return nil
}

func runAgentResume(cmd *cobra.Command, args []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}

	dep, err := resolveAgentTarget(cmd, at, verbose)
	if err != nil {
		return err
	}
	label := deploymentLabel(dep)

	w := cmd.OutOrStdout()
	fmt.Fprintf(w, "%s→%s Resuming %s%s%s\n", colorCyan, colorReset, colorBold, label, colorReset) //nolint:errcheck,gosec

	u := fmt.Sprintf("%s/api/v1/deployments/%s/wakeup", agentBaseURL(), url.PathEscape(dep.ID))
	status, err := apiCall(cmd.Context(), http.MethodPost, u, nil, at.Token, verbose, nil)
	if isNotFound(status, err) {
		return errAgentDeploymentNotFound(label)
	}
	if err != nil {
		return err
	}

	fmt.Fprintf(w, "  %s✓%s %s%s%s resumed\n", colorGreen, colorReset, colorBold, label, colorReset) //nolint:errcheck,gosec
	return nil
}

func runAgentDelete(cmd *cobra.Command, args []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}

	dep, err := resolveAgentTarget(cmd, at, verbose)
	if err != nil {
		return err
	}
	label := deploymentLabel(dep)

	if !confirmDelete(cmd,
		fmt.Sprintf("Delete agent %q?", label),
		"This will permanently remove the deployment and cannot be undone.",
		label, dep.ID) {
		return nil
	}

	w := cmd.OutOrStdout()
	fmt.Fprintf(w, "%s→%s Deleting %s%s%s\n", colorCyan, colorReset, colorBold, label, colorReset) //nolint:errcheck,gosec

	u := agentBaseURL() + "/api/v1/undeploy"
	status, err := apiCall(cmd.Context(), http.MethodPost, u, map[string]any{"deployment_id": dep.ID}, at.Token, verbose, nil)
	if isNotFound(status, err) {
		return errAgentDeploymentNotFound(label)
	}
	if err != nil {
		return err
	}

	fmt.Fprintf(w, "  %s✓%s %s%s%s deleted\n", colorGreen, colorReset, colorBold, label, colorReset) //nolint:errcheck,gosec
	return nil
}

func runAgentHistory(cmd *cobra.Command, args []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}

	dep, err := resolveAgentTarget(cmd, at, verbose)
	if err != nil {
		return err
	}
	label := deploymentLabel(dep)

	u := apiPath(agentBaseURL(), at.Account, "agents", dep.Name, "deployment", "history")
	var result deploymentHistoryResponse
	if _, err := apiCall(cmd.Context(), http.MethodGet, u, nil, at.Token, verbose, &result); err != nil {
		return err
	}

	w := cmd.OutOrStdout()

	if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
		return writeJSON(w, result)
	}

	if result.Count == 0 {
		fmt.Fprintf(w, "%sNo deployment history found for %s%s\n", colorDim, label, colorReset) //nolint:errcheck,gosec
		return nil
	}

	dim := color.New(color.Faint)

	dim.Fprintf(w, "%-*s  %-*s  %-4s  %s\n", tableTimeWidth, "Deployed", tableBuildWidth, "Build", "Rev", "Status") //nolint:errcheck,gosec

	for _, d := range result.Deployments {
		deployed := truncate(d.DeployedAt, tableTimeWidth)
		buildID := truncate(d.BuildID, tableBuildWidth)

		dim.Fprintf(w, "%-*s  %-*s  %-4d  ", tableTimeWidth, deployed, tableBuildWidth, buildID, d.Revision) //nolint:errcheck,gosec

		deploymentStatusColor(d.Status).Fprintf(w, "%s\n", d.Status) //nolint:errcheck,gosec
	}
	return nil
}

func runAgentRestart(cmd *cobra.Command, args []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}

	dep, err := resolveAgentTarget(cmd, at, verbose)
	if err != nil {
		return err
	}
	label := deploymentLabel(dep)

	component, _ := cmd.Flags().GetString("component")

	w := cmd.OutOrStdout()

	if component != "agent" {
		return errAgentUnknownRestartComponent(component)
	}

	detail, err := getDeploymentDetail(cmd, dep.ID, at, verbose)
	if err != nil {
		return fmt.Errorf("fetching deployment detail: %w", err)
	}
	// The record has no pod names; the runtime endpoint reports them by workload name.
	workloadName := ""
	for _, wl := range detail.Workloads {
		if wl.Component == component {
			workloadName = wl.Name
			break
		}
	}
	if workloadName == "" {
		return errAgentNoComponent(component, label)
	}
	runtime, err := getDeploymentRuntime(cmd.Context(), dep.ID, at, verbose)
	if err != nil {
		return fmt.Errorf("fetching deployment runtime: %w", err)
	}
	wl := runtime.workload(workloadName)
	if wl == nil || wl.PodName == "" {
		return errAgentNoRunningPod(component, label)
	}
	podName := wl.PodName

	fmt.Fprintf(w, "%s→%s Restarting %s%s%s component of %s%s%s\n", colorCyan, colorReset, colorBold, component, colorReset, colorBold, label, colorReset) //nolint:errcheck,gosec
	u := fmt.Sprintf("%s/api/v1/deployments/%s/pods/%s/restart", agentBaseURL(), url.PathEscape(dep.ID), url.PathEscape(podName))

	status, err := apiCall(cmd.Context(), http.MethodPost, u, nil, at.Token, verbose, nil)
	if isNotFound(status, err) {
		return errAgentDeploymentNotFound(label)
	}
	if err != nil {
		return err
	}

	fmt.Fprintf(w, "  %s✓%s %s component restarted\n", colorGreen, colorReset, component) //nolint:errcheck,gosec
	return nil
}

func runAgentLogs(cmd *cobra.Command, args []string) error {
	tail, _ := cmd.Flags().GetBool("tail")
	sinceSet, untilSet := cmd.Flags().Changed("since"), cmd.Flags().Changed("until")
	if tail {
		switch {
		case sinceSet:
			return errLogsSinceWithTail()
		case untilSet:
			return errLogsUntilWithTail()
		case cmd.Flags().Changed("limit"):
			return errLogsLimitWithTail()
		}
	}
	limit, _ := cmd.Flags().GetInt("limit")
	if maxLines := agentLogsLimitCap(); limit <= 0 || limit > maxLines {
		return errLogsLimitOutOfRange(limit, maxLines)
	}
	window, err := resolveLogWindow(cmd.Flags().Lookup("since").Value.(*logTimeFlag), cmd.Flags().Lookup("until").Value.(*logTimeFlag), sinceSet, untilSet, time.Now())
	if err != nil {
		return err
	}

	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}

	dep, err := resolveAgentTarget(cmd, at, verbose)
	if err != nil {
		return err
	}
	label := deploymentLabel(dep)

	detail, err := getDeploymentDetail(cmd, dep.ID, at, verbose)
	if err != nil {
		return fmt.Errorf("fetching deployment detail: %w", err)
	}
	requested, _ := cmd.Flags().GetString("workload")
	workload, container, err := resolveWorkloadTarget(detail.Workloads, requested)
	if err != nil {
		return err
	}

	w := cmd.OutOrStdout()

	warnIfRestarting(cmd.ErrOrStderr(), cmd, at, verbose, dep.ID, workload, container)

	if tail {
		q := url.Values{}
		q.Set("workload", workload)
		q.Set("container", container)
		q.Set("since", time.Now().UTC().Format(time.RFC3339))
		streamURL := fmt.Sprintf("%s/api/v1/deployments/%s/logs/stream?%s", agentBaseURL(), url.PathEscape(dep.ID), q.Encode())

		for {
			httpStatus, body, err := apiStream(cmd.Context(), streamURL, at.Token, verbose)
			if isNotFound(httpStatus, err) {
				return errAgentDeploymentNotFound(label)
			}
			if err != nil {
				return err
			}
			err = readSSE(body, func(ev sseEvent) error {
				// Named events (ready/status/heartbeat/error) carry control
				// payloads, not log entries.
				if ev.Event != "" {
					return nil
				}
				var e logEntry
				if json.Unmarshal([]byte(ev.Data), &e) != nil {
					return nil
				}
				ts, level, msg := e.parts()
				if ts != "" {
					fmt.Fprintf(w, "%s %s %s\n", ts, level, msg) //nolint:errcheck,gosec
				} else {
					fmt.Fprintf(w, "%s %s\n", level, msg) //nolint:errcheck,gosec
				}
				return nil
			})
			body.Close() //nolint:errcheck,gosec
			if err != nil {
				return err
			}
			select {
			case <-cmd.Context().Done():
				return nil
			case <-time.After(time.Second):
			}
		}
	}

	fetch := func(cursor string, n int) (logsReply, error) {
		q := url.Values{}
		q.Set("workload", workload)
		q.Set("container", container)
		q.Set("paged", "true")
		if cursor != "" {
			q.Set("cursor", cursor)
		} else {
			q.Set("since", formatLogTime(window.Start))
			if !window.End.IsZero() {
				q.Set("until", formatLogTime(window.End))
			}
		}
		// Older servers ignore paged; backward keeps their reply the newest lines.
		q.Set("direction", "backward")
		q.Set("tailLines", strconv.Itoa(n))
		pageURL := fmt.Sprintf("%s/api/v1/deployments/%s/logs?%s", agentBaseURL(), url.PathEscape(dep.ID), q.Encode())

		var raw json.RawMessage
		httpStatus, err := apiCall(cmd.Context(), http.MethodGet, pageURL, nil, at.Token, verbose, &raw)
		if isNotFound(httpStatus, err) {
			return logsReply{}, errAgentDeploymentNotFound(label)
		}
		if err != nil {
			return logsReply{}, err
		}
		return decodeLogsReply(raw)
	}
	pages, err := readLogs(fetch, window, limit, agentLogsPageLines)
	entries := pages.Entries
	printLogs(w, entries)
	errOut := cmd.ErrOrStderr()
	for _, at := range pages.Skipped {
		fmt.Fprintln(errOut, msgLogsInstantSkipped(at)) //nolint:errcheck,gosec
	}
	if err != nil {
		if len(entries) > 0 {
			return errLogsStoppedEarly(len(entries), err)
		}
		return err
	}

	if note := logsNote(pages.Outcome, len(entries), window, pages.Kubernetes, limit >= agentLogsLimitCap()); note != "" {
		fmt.Fprintln(errOut, note) //nolint:errcheck,gosec
	}
	return nil
}
