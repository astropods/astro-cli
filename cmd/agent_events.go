package cmd

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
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
	Long: `Lists the alerts that fired in the window, newest first: the health alerts of the
deployment's workloads, and the runs of the alert policies on the agent. An alert that
still fires shows as firing. For an external agent, only its policy runs show, because
Astropods runs no workloads for it.`,
	Args: agentTargetArgs,
	RunE: runAgentAlerts,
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

// agentPolicyFiring is one run of an alert policy on the agent or one of its deployments.
type agentPolicyFiring struct {
	AutomationID   string `json:"automation_id"`
	AutomationName string `json:"automation_name"`
	EntityID       string `json:"entity_id"`
	Subject        string `json:"subject,omitempty"`
	Status         string `json:"status"`
	ErrorMessage   string `json:"error_message,omitempty"`
	FiredAt        string `json:"fired_at"`
	EndedAt        string `json:"ended_at,omitempty"`
}

type agentDeploymentAlertHistory struct {
	DeploymentID string                   `json:"deployment_id"`
	Episodes     []deploymentAlertEpisode `json:"episodes"`
}

// agentAlertHistoryResponse is the body of GET /agents/:account/:name/alerts/history.
type agentAlertHistoryResponse struct {
	Firings     []agentPolicyFiring           `json:"firings"`
	Deployments []agentDeploymentAlertHistory `json:"deployments"`
}

// forDeployment keeps what fired on one deployment: its health episodes, and
// the policy runs on it or on the agent as a whole (agentUID).
func (r agentAlertHistoryResponse) forDeployment(deploymentID, agentUID string) agentAlertHistoryResponse {
	out := agentAlertHistoryResponse{Firings: []agentPolicyFiring{}, Deployments: []agentDeploymentAlertHistory{}}
	for _, f := range r.Firings {
		if f.EntityID == deploymentID || (agentUID != "" && f.EntityID == agentUID) {
			out.Firings = append(out.Firings, f)
		}
	}
	for _, d := range r.Deployments {
		if d.DeploymentID == deploymentID {
			out.Deployments = append(out.Deployments, d)
		}
	}
	return out
}

// alertRow is one line of agent alerts: a health episode or a policy run.
type alertRow struct {
	fired, ended, status, kind, severity, source, title string
}

// rows lists the health episodes and policy runs newest first, as the web
// app's Alerts page does.
func (r agentAlertHistoryResponse) rows() []alertRow {
	var rows []alertRow
	for _, d := range r.Deployments {
		for _, e := range d.Episodes {
			row := alertRow{fired: e.FiredAt, ended: "-", status: "firing", kind: "health", severity: e.Severity, source: e.Workload, title: e.Title}
			if e.ResolvedAt != nil {
				row.ended, row.status = *e.ResolvedAt, "resolved"
			}
			if row.title == "" {
				row.title = e.Name
			}
			rows = append(rows, row)
		}
	}
	for _, f := range r.Firings {
		row := alertRow{fired: f.FiredAt, ended: "-", status: f.Status, kind: "policy", severity: "-", source: f.AutomationName, title: f.Subject}
		if f.EndedAt != "" {
			row.ended = f.EndedAt
		}
		if row.title == "" {
			row.title = f.AutomationName
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].fired > rows[j].fired })
	return rows
}

// deploymentAlertHistory reads GET /deployments/:id/alerts/history: the
// deployment's health episodes, without policy runs.
func deploymentAlertHistory(cmd *cobra.Command, deploymentID string, q url.Values, at AccountToken, verbose bool) (agentAlertHistoryResponse, int, error) {
	u := fmt.Sprintf("%s/api/v1/deployments/%s/alerts/history?%s", agentBaseURL(), url.PathEscape(deploymentID), q.Encode())
	var body struct {
		Episodes []deploymentAlertEpisode `json:"episodes"`
	}
	status, err := apiCall(cmd.Context(), http.MethodGet, u, nil, at.Token, verbose, &body)
	return agentAlertHistoryResponse{
		Firings:     []agentPolicyFiring{},
		Deployments: []agentDeploymentAlertHistory{{DeploymentID: deploymentID, Episodes: body.Episodes}},
	}, status, err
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
	target, err := resolveAgentOrDeployment(cmd, at, verbose)
	if err != nil {
		return err
	}

	q := url.Values{}
	q.Set("window", window.String())
	u := apiPath(agentBaseURL(), at.Account, "agents", url.PathEscape(target.Name), "alerts", "history") + "?" + q.Encode()
	var result agentAlertHistoryResponse
	status, err := apiCall(cmd.Context(), http.MethodGet, u, nil, at.Token, verbose, &result)
	fromAgent := true
	if isNotFound(status, err) && !target.external() {
		// A deployment of another account's agent has no agent record in this
		// account. Its own route still has its health alerts.
		result, status, err = deploymentAlertHistory(cmd, target.DeploymentID, q, at, verbose)
		fromAgent = false
	}
	if isNotFound(status, err) {
		return target.notFound(at.Account)
	}
	if err != nil {
		return err
	}
	// The agent route serves the whole agent. A hosted target is one deployment.
	if fromAgent && !target.external() {
		uid := ""
		var agent agentRecord
		if _, err := apiCall(cmd.Context(), http.MethodGet, apiPath(agentBaseURL(), at.Account, "agents", url.PathEscape(target.Name)), nil, at.Token, verbose, &agent); err == nil {
			uid = agent.UID
		}
		result = result.forDeployment(target.DeploymentID, uid)
	}

	w := cmd.OutOrStdout()
	if flagBool(cmd, "json") {
		return writeJSON(w, result)
	}
	rows := result.rows()
	if len(rows) == 0 {
		fmt.Fprintln(w, msgAgentNoAlerts(target.Label, window)) //nolint:errcheck,gosec
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "FIRED\tENDED\tSTATUS\tTYPE\tSEVERITY\tSOURCE\tALERT") //nolint:errcheck,gosec
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.fired, r.ended, r.status, r.kind, r.severity, r.source, r.title) //nolint:errcheck,gosec
	}
	return tw.Flush()
}
