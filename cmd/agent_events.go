package cmd

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

var agentEventsCmd = &cobra.Command{
	Use:   "events",
	Short: "List an agent's recent Kubernetes events",
	Args:  agentTargetArgs,
	RunE:  runAgentEvents,
}

var agentAlertsCmd = &cobra.Command{
	Use:   "alerts",
	Short: "List the alerts that fired on an agent",
	Long:  "Lists the alerts that fired on any of the agent's workloads in the window, newest first. An alert that still fires shows as firing.",
	Args:  agentTargetArgs,
	RunE:  runAgentAlerts,
}

const (
	agentAlertsDefaultWindow = 7 * 24 * time.Hour
	// agentAlertsMaxWindow is the longest window the alert history endpoint accepts.
	agentAlertsMaxWindow = 30 * 24 * time.Hour
)

func init() {
	agentCmd.AddCommand(agentEventsCmd)
	registerAgentTargetFlags(agentEventsCmd)
	agentEventsCmd.Flags().Bool("json", false, "Print raw JSON output")

	agentCmd.AddCommand(agentAlertsCmd)
	registerAgentTargetFlags(agentAlertsCmd)
	window := daysDuration(agentAlertsDefaultWindow)
	agentAlertsCmd.Flags().Var(&window, "window", "How far back to look, such as 24h or 7d (at most 30d)")
	agentAlertsCmd.Flags().Bool("json", false, "Print raw JSON output")
}

type deploymentEvent struct {
	Type           string `json:"type"`
	Reason         string `json:"reason"`
	Message        string `json:"message"`
	ObjectKind     string `json:"object_kind"`
	ObjectName     string `json:"object_name"`
	Count          int32  `json:"count"`
	FirstTimestamp string `json:"first_timestamp"`
	LastTimestamp  string `json:"last_timestamp"`
	Title          string `json:"title,omitempty"`
	Guidance       string `json:"guidance,omitempty"`
	Severity       string `json:"severity,omitempty"`
}

type deploymentEventsResponse struct {
	Events []deploymentEvent `json:"events"`
}

type deploymentAlertEpisode struct {
	Name       string  `json:"name"`
	Title      string  `json:"title"`
	Severity   string  `json:"severity"`
	Workload   string  `json:"workload"`
	FiredAt    string  `json:"firedAt"`
	ResolvedAt *string `json:"resolvedAt"`
}

type deploymentAlertHistoryResponse struct {
	Episodes []deploymentAlertEpisode `json:"episodes"`
}

func runAgentEvents(cmd *cobra.Command, _ []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}
	dep, err := resolveAgentTarget(cmd, at, verbose)
	if err != nil {
		return err
	}
	label := deploymentLabel(dep)

	u := fmt.Sprintf("%s/api/v1/deployments/%s/events", agentBaseURL(), url.PathEscape(dep.ID))
	var result deploymentEventsResponse
	status, err := apiCall(cmd.Context(), http.MethodGet, u, nil, at.Token, verbose, &result)
	if isNotFound(status, err) {
		return errAgentDeploymentNotFound(label)
	}
	if err != nil {
		return err
	}

	w := cmd.OutOrStdout()
	if flagBool(cmd, "json") {
		return writeJSON(w, result)
	}
	if len(result.Events) == 0 {
		fmt.Fprintln(w, msgAgentNoEvents(label)) //nolint:errcheck,gosec
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "LAST SEEN\tTYPE\tREASON\tOBJECT\tCOUNT\tMESSAGE") //nolint:errcheck,gosec
	for _, e := range result.Events {
		message := e.Message
		if e.Title != "" {
			message = e.Title
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", //nolint:errcheck,gosec
			e.LastTimestamp, e.Type, e.Reason, e.ObjectKind+"/"+e.ObjectName, strconv.Itoa(int(e.Count)), message)
	}
	return tw.Flush()
}

func runAgentAlerts(cmd *cobra.Command, _ []string) error {
	window, _ := cmd.Flags().GetDuration("window")
	if window <= 0 || window > agentAlertsMaxWindow {
		return errAgentAlertsWindowOutOfRange(formatLogWindow(window))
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

	q := url.Values{}
	q.Set("window", window.String())
	u := fmt.Sprintf("%s/api/v1/deployments/%s/alerts/history?%s", agentBaseURL(), url.PathEscape(dep.ID), q.Encode())
	var result deploymentAlertHistoryResponse
	status, err := apiCall(cmd.Context(), http.MethodGet, u, nil, at.Token, verbose, &result)
	if isNotFound(status, err) {
		return errAgentDeploymentNotFound(label)
	}
	if err != nil {
		return err
	}

	w := cmd.OutOrStdout()
	if flagBool(cmd, "json") {
		return writeJSON(w, result)
	}
	if len(result.Episodes) == 0 {
		fmt.Fprintln(w, msgAgentNoAlerts(label, window)) //nolint:errcheck,gosec
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "FIRED\tRESOLVED\tSEVERITY\tWORKLOAD\tALERT") //nolint:errcheck,gosec
	for _, e := range result.Episodes {
		resolved := "firing"
		if e.ResolvedAt != nil {
			resolved = *e.ResolvedAt
		}
		title := e.Title
		if title == "" {
			title = e.Name
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", e.FiredAt, resolved, e.Severity, e.Workload, title) //nolint:errcheck,gosec
	}
	return tw.Flush()
}
