package cmd

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

var agentConnectionsCmd = &cobra.Command{
	Use:   "connections",
	Short: "Show and change which of your connections an agent can use",
	Args:  cobra.NoArgs,
	RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
}

var agentConnectionsListCmd = &cobra.Command{
	Use:   "list",
	Short: "List the connections an agent asks for and whether you allowed each",
	Args:  agentTargetArgs,
	RunE:  runAgentConnectionsList,
}

var agentConnectionsAllowedCmd = &cobra.Command{
	Use:   "allowed",
	Short: "List every agent you allowed to use your connections",
	Args:  cobra.NoArgs,
	RunE:  runAgentConnectionsAllowed,
}

var agentConnectionsAllowCmd = &cobra.Command{
	Use:   "allow <provider>...",
	Short: "Allow an agent to act with your connections to the providers you name",
	Long: `Allows the agent to act as you with your connections to the providers you name,
using the scopes the agent asks for. Without --for, access lasts until you revoke it.`,
	Example: `  ast agent connections allow github --name support-bot --for 7d`,
	Args:    cobra.MinimumNArgs(1),
	RunE:    runAgentConnectionsAllow,
}

var agentConnectionsRevokeCmd = &cobra.Command{
	Use:     "revoke <provider>",
	Short:   "Stop an agent from using your connection to a provider",
	Example: `  ast agent connections revoke github --name support-bot`,
	Args:    cobra.ExactArgs(1),
	RunE:    runAgentConnectionsRevoke,
}

func init() {
	agentCmd.AddCommand(agentConnectionsCmd)
	agentConnectionsCmd.AddCommand(agentConnectionsListCmd)
	agentConnectionsCmd.AddCommand(agentConnectionsAllowedCmd)
	agentConnectionsCmd.AddCommand(agentConnectionsAllowCmd)
	agentConnectionsCmd.AddCommand(agentConnectionsRevokeCmd)

	registerAgentTargetFlags(agentConnectionsListCmd)
	agentConnectionsListCmd.Flags().Bool("json", false, "Print raw JSON output")
	agentConnectionsAllowedCmd.Flags().Bool("json", false, "Print raw JSON output")
	registerAgentTargetFlags(agentConnectionsAllowCmd)
	agentConnectionsAllowCmd.Flags().String("for", "", "How long access lasts: 24h, 7d or 30d (default: until you revoke it)")
	registerAgentTargetFlags(agentConnectionsRevokeCmd)
}

type deploymentConnection struct {
	Provider         string     `json:"provider"`
	Required         bool       `json:"required"`
	Reason           string     `json:"reason"`
	Scopes           []string   `json:"scopes"`
	Connection       string     `json:"connection"`
	Consent          string     `json:"consent"`
	ConsentExpiresAt *time.Time `json:"consent_expires_at,omitempty"`
	ConsentCount     int        `json:"consent_count"`
}

type deploymentConnectionsResponse struct {
	PersonalAccount string                 `json:"personal_account"`
	Connections     []deploymentConnection `json:"connections"`
}

type connectionConsent struct {
	DeploymentID string     `json:"deployment_id"`
	AgentName    string     `json:"agent_name"`
	DisplayName  string     `json:"display_name"`
	Account      string     `json:"account"`
	Provider     string     `json:"provider"`
	Scopes       []string   `json:"scopes"`
	CreatedAt    time.Time  `json:"created_at"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
}

type connectionConsentsResponse struct {
	Consents []connectionConsent `json:"consents"`
}

func getDeploymentConnections(cmd *cobra.Command, at AccountToken, verbose bool, dep *agentDeployment) (*deploymentConnectionsResponse, error) {
	u := fmt.Sprintf("%s/api/v1/deployments/%s/connections", agentBaseURL(), url.PathEscape(dep.ID))
	var result deploymentConnectionsResponse
	status, err := apiCall(cmd.Context(), http.MethodGet, u, nil, at.Token, verbose, &result)
	if isNotFound(status, err) {
		return nil, errAgentDeploymentNotFound(deploymentLabel(dep))
	}
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func formatConsentExpiry(t *time.Time) string {
	if t == nil {
		return "until revoked"
	}
	return t.Local().Format(time.DateTime)
}

func runAgentConnectionsList(cmd *cobra.Command, _ []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}
	dep, err := resolveAgentTarget(cmd, at, verbose)
	if err != nil {
		return err
	}
	result, err := getDeploymentConnections(cmd, at, verbose, dep)
	if err != nil {
		return err
	}

	w := cmd.OutOrStdout()
	if flagBool(cmd, "json") {
		return writeJSON(w, result)
	}
	if len(result.Connections) == 0 {
		fmt.Fprintln(w, msgAgentNoConnections(deploymentLabel(dep))) //nolint:errcheck,gosec
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PROVIDER\tREQUIRED\tCONNECTION\tYOUR CONSENT\tSCOPES\tREASON") //nolint:errcheck,gosec
	for _, c := range result.Connections {
		required := "no"
		if c.Required {
			required = "yes"
		}
		consent := c.Consent
		if c.Consent == "granted" {
			consent = "granted, " + formatConsentExpiry(c.ConsentExpiresAt)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", //nolint:errcheck,gosec
			c.Provider, required, c.Connection, consent, strings.Join(c.Scopes, ","), c.Reason)
	}
	return tw.Flush()
}

func runAgentConnectionsAllowed(cmd *cobra.Command, _ []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}
	u := agentBaseURL() + "/api/v1/me/connections/consents"
	var result connectionConsentsResponse
	if _, err := apiCall(cmd.Context(), http.MethodGet, u, nil, at.Token, verbose, &result); err != nil {
		return err
	}

	w := cmd.OutOrStdout()
	if flagBool(cmd, "json") {
		return writeJSON(w, result)
	}
	if len(result.Consents) == 0 {
		fmt.Fprintln(w, msgAgentNoConsents()) //nolint:errcheck,gosec
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "AGENT\tACCOUNT\tPROVIDER\tSCOPES\tEXPIRES\tDEPLOYMENT ID") //nolint:errcheck,gosec
	for _, c := range result.Consents {
		agent := c.DisplayName
		if agent == "" {
			agent = c.AgentName
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", //nolint:errcheck,gosec
			agent, c.Account, c.Provider, strings.Join(c.Scopes, ","), formatConsentExpiry(c.ExpiresAt), c.DeploymentID)
	}
	return tw.Flush()
}

func runAgentConnectionsAllow(cmd *cobra.Command, args []string) error {
	forFlag := flagString(cmd, "for")
	if _, ok := consentDurationWords[forFlag]; forFlag != "" && !ok {
		return errAgentConnectionForInvalid(forFlag)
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

	// The grant's response is empty, so the scopes and reason it prints come
	// from the agent's requirements, read before anything is granted.
	asked, err := getDeploymentConnections(cmd, at, verbose, dep)
	if err != nil {
		return err
	}

	body := map[string]any{"providers": args}
	if forFlag != "" {
		body["expires_in"] = forFlag
	}
	u := fmt.Sprintf("%s/api/v1/deployments/%s/connections/consent", agentBaseURL(), url.PathEscape(dep.ID))
	status, err := apiCall(cmd.Context(), http.MethodPut, u, body, at.Token, verbose, nil)
	if status == http.StatusConflict {
		return errAgentConnectionNoPersonalAccount()
	}
	if isNotFound(status, err) {
		return errAgentDeploymentNotFound(label)
	}
	if err != nil {
		return err
	}

	w := cmd.OutOrStdout()
	for _, provider := range args {
		var scopes []string
		reason := ""
		for _, c := range asked.Connections {
			if c.Provider == provider {
				scopes, reason = c.Scopes, c.Reason
				break
			}
		}
		fmt.Fprintf(w, "  %s✓%s %s\n", colorGreen, colorReset, msgAgentConnectionAllowed(label, provider, scopes, reason)) //nolint:errcheck,gosec
	}
	if forFlag != "" {
		fmt.Fprintln(w, msgAgentConnectionAllowedFor(forFlag)) //nolint:errcheck,gosec
	} else {
		fmt.Fprintln(w, msgAgentConnectionAllowedUntilRevoked()) //nolint:errcheck,gosec
	}
	return nil
}

func runAgentConnectionsRevoke(cmd *cobra.Command, args []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}
	dep, err := resolveAgentTarget(cmd, at, verbose)
	if err != nil {
		return err
	}
	label := deploymentLabel(dep)
	provider := args[0]

	u := fmt.Sprintf("%s/api/v1/deployments/%s/connections/consent/%s", agentBaseURL(), url.PathEscape(dep.ID), url.PathEscape(provider))
	status, err := apiCall(cmd.Context(), http.MethodDelete, u, nil, at.Token, verbose, nil)
	if isNotFound(status, err) {
		return errAgentConnectionNothingToRevoke(label, provider)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "  %s✓%s %s\n", colorGreen, colorReset, msgAgentConnectionRevoked(label, provider)) //nolint:errcheck,gosec
	return nil
}
