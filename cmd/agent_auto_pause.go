package cmd

import (
	"fmt"
	"net/http"
	"net/url"

	"github.com/spf13/cobra"
)

var agentAutoPauseCmd = &cobra.Command{
	Use:   "auto-pause",
	Short: "Show or set whether an idle agent pauses on its own",
	Args:  cobra.NoArgs,
	RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
}

var agentAutoPauseGetCmd = &cobra.Command{
	Use:   "get",
	Short: "Print on or off: whether the agent pauses after it sits idle",
	Args:  agentTargetArgs,
	RunE:  runAgentAutoPauseGet,
}

var agentAutoPauseSetCmd = &cobra.Command{
	Use:   "set on|off",
	Short: "Set whether the agent pauses after it sits idle",
	Long: `Sets whether the agent pauses after it sits idle.
on lets it pause when idle. off marks the agent in use, so it keeps running while idle.`,
	Example:   `  ast agent auto-pause set off --name support-bot`,
	Args:      cobra.ExactArgs(1),
	ValidArgs: []string{"on", "off"},
	RunE:      runAgentAutoPauseSet,
}

func init() {
	agentCmd.AddCommand(agentAutoPauseCmd)
	agentAutoPauseCmd.AddCommand(agentAutoPauseGetCmd)
	agentAutoPauseCmd.AddCommand(agentAutoPauseSetCmd)

	registerAgentTargetFlags(agentAutoPauseGetCmd)
	agentAutoPauseGetCmd.Flags().Bool("json", false, "Print the setting as JSON")
	registerAgentTargetFlags(agentAutoPauseSetCmd)
}

// deploymentSizing is the body of GET and PUT /deployments/:id/sizing. An agent
// marked in use is never paused for idling, so auto-pause is its inverse.
type deploymentSizing struct {
	InUse bool `json:"inUse"`
}

func (s deploymentSizing) autoPause() string {
	if s.InUse {
		return "off"
	}
	return "on"
}

func runAgentAutoPauseGet(cmd *cobra.Command, _ []string) error {
	at, verbose, err := cmdAuth(cmd)
	if err != nil {
		return err
	}
	dep, err := resolveAgentTarget(cmd, at, verbose)
	if err != nil {
		return err
	}

	u := fmt.Sprintf("%s/api/v1/deployments/%s/sizing", agentBaseURL(), url.PathEscape(dep.ID))
	var sizing deploymentSizing
	status, err := apiCall(cmd.Context(), http.MethodGet, u, nil, at.Token, verbose, &sizing)
	if isNotFound(status, err) {
		return errAgentDeploymentNotFound(deploymentLabel(dep))
	}
	if err != nil {
		return err
	}

	w := cmd.OutOrStdout()
	if flagBool(cmd, "json") {
		return writeJSON(w, map[string]string{"auto_pause": sizing.autoPause()})
	}
	fmt.Fprintln(w, sizing.autoPause()) //nolint:errcheck,gosec
	return nil
}

func runAgentAutoPauseSet(cmd *cobra.Command, args []string) error {
	value := args[0]
	if value != "on" && value != "off" {
		return errAgentAutoPauseValue(value)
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

	u := fmt.Sprintf("%s/api/v1/deployments/%s/sizing", agentBaseURL(), url.PathEscape(dep.ID))
	var saved deploymentSizing
	status, err := apiCall(cmd.Context(), http.MethodPut, u, deploymentSizing{InUse: value == "off"}, at.Token, verbose, &saved)
	if isNotFound(status, err) {
		return errAgentDeploymentNotFound(label)
	}
	if err != nil {
		return err
	}

	fmt.Fprintf(cmd.OutOrStdout(), "  %s✓%s %s\n", colorGreen, colorReset, msgAgentAutoPauseSet(label, saved.autoPause())) //nolint:errcheck,gosec
	return nil
}
