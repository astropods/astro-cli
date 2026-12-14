package cmd

import (
	"fmt"
	"net/http"
	"net/url"

	"github.com/spf13/cobra"
)

var agentCancelCmd = &cobra.Command{
	Use:   "cancel",
	Short: "Cancel an agent's deploy that is still in progress",
	Long: `Cancels the agent's deploy that is still in progress and marks it failed.
An agent that is not deploying is left as it is.`,
	Args: agentTargetArgs,
	RunE: runAgentCancel,
}

func init() {
	agentDeploymentCmd.AddCommand(agentCancelCmd)
	registerAgentTargetFlags(agentCancelCmd)
}

func runAgentCancel(cmd *cobra.Command, _ []string) error {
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
	fmt.Fprintf(w, "%s→%s %s\n", colorCyan, colorReset, msgAgentCanceling(label)) //nolint:errcheck,gosec

	u := fmt.Sprintf("%s/api/v1/deployments/%s/cancel", agentBaseURL(), url.PathEscape(dep.ID))
	status, err := apiCall(cmd.Context(), http.MethodPost, u, nil, at.Token, verbose, nil)
	if status == http.StatusBadRequest {
		return errAgentNothingDeploying(label)
	}
	if isNotFound(status, err) {
		return errAgentDeploymentNotFound(label)
	}
	if err != nil {
		return err
	}

	fmt.Fprintf(w, "  %s✓%s %s\n", colorGreen, colorReset, msgAgentCanceled(label)) //nolint:errcheck,gosec
	return nil
}
